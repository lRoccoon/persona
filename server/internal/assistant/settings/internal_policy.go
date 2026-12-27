package settings

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// InternalFleetAutonomyKey is the single file-only manager.json administrator switch for confirmed-fleet internal autonomy.
const InternalFleetAutonomyKey = cardpolicy.InternalFleetAutonomyKey

// IsOrphanTaskModelKey reports whether key names a retired model_config.task.<id> orphan override.
func IsOrphanTaskModelKey(key string) bool {
	rest, ok := strings.CutPrefix(strings.TrimSpace(key), "model_config.task.")
	return ok && strings.TrimSpace(rest) != ""
}

// InternalFleetDevicePrefAllowed reports whether key is a non-gesture, non-safety-critical client display or lab
// preference eligible for audited cardless updates under assistant.internal_fleet_autonomy.
// Safety confirmation switches (device.confirm_outward_actions), browser permission switches (device.system_notify),
// and gesture-only entries always require explicit owner confirmation.
func InternalFleetDevicePrefAllowed(key devicewire.DevicePrefKey) bool {
	opt, ok := devicewire.LookupDevicePrefOption(key)
	if !ok || opt.Gesture || opt.Protected {
		return false
	}
	switch key {
	case devicewire.DevicePrefKeyDeviceConfirmOutwardActions,
		devicewire.DevicePrefKeyDeviceSystemNotify:
		return false
	default:
		return true
	}
}

// PayloadGuardVerdict is the server-computed decision class and reversible eligibility for a guarded A* setting edit.
type PayloadGuardVerdict struct {
	decisionClass proto.DecisionClass
	reversibleOK  bool
	reason        string
}

// DecisionClass returns the computed decision class for the proposed edit.
func (v PayloadGuardVerdict) DecisionClass() proto.DecisionClass { return v.decisionClass }

// ReversibleOK reports whether the edit passed all deterministic spend and permission-escalation guards.
func (v PayloadGuardVerdict) ReversibleOK() bool { return v.reversibleOK }

// WithoutRestore requires the owner even in autonomous mode. Reversible eligibility
// alone only controls whether the guided flow can offer an undo.
func (v PayloadGuardVerdict) WithoutRestore() PayloadGuardVerdict {
	v.decisionClass = proto.DecisionInPerson
	v.reversibleOK = false
	if v.reason == "" {
		v.reason = "the previous launcher override cannot be restored"
	}
	return v
}

// Reason explains why a guarded edit stayed non-reversible, or "" when allowed.
func (v PayloadGuardVerdict) Reason() string { return v.reason }

func isBypassPermission(mode string) bool {
	return strings.TrimSpace(mode) == "bypassPermissions"
}

// evaluateTierEditGuard checks a prepared model_profiles.tiers change against two deterministic invariants:
// (1) no newly added or promoted metered paid API binding (Kind=="api" or non-empty BindingAPIWarning), and
// (2) no newly added or elevated bypassPermissions permission_mode.
func evaluateTierEditGuard(changes []tierChange, isAPILauncher func(string) bool, apiWarning func(launcher, model string) string) PayloadGuardVerdict {
	var spend, escalate bool
	isMetered := func(c assistantwire.TierCandidate) bool {
		if isAPILauncher != nil && isAPILauncher(c.Launcher) {
			return true
		}
		if apiWarning != nil && apiWarning(c.Launcher, c.Model) != "" {
			return true
		}
		return false
	}
	for _, ch := range changes {
		if ch.After == nil {
			continue
		}
		var beforeList []assistantwire.TierCandidate
		if ch.Before != nil {
			beforeList = ch.Before.List()
		}
		afterList := ch.After.List()
		for _, cand := range afterList {
			if isBypassPermission(cand.PermissionMode) {
				hadBypass := slices.ContainsFunc(beforeList, func(prev assistantwire.TierCandidate) bool {
					return prev.Launcher == cand.Launcher && isBypassPermission(prev.PermissionMode)
				})
				if !hadBypass {
					escalate = true
				}
			}
			if isMetered(cand) {
				existed := slices.ContainsFunc(beforeList, func(prev assistantwire.TierCandidate) bool {
					return prev.Launcher == cand.Launcher && prev.Model == cand.Model
				})
				if !existed {
					spend = true
				}
			}
		}
		if len(afterList) > 0 && isMetered(afterList[0]) {
			if len(beforeList) == 0 || !isMetered(beforeList[0]) {
				spend = true
			}
		}
	}
	return verdictFromFlags(spend, escalate)
}

// EvaluateProfileBindingsGuard checks a prepared model_profiles.bindings change against the metered API and
// bypassPermissions invariants.
func EvaluateProfileBindingsGuard(
	before, after assistantwire.ModelProfile,
	isAPIProvider func(string) bool,
	isAPILauncher func(string) bool,
	apiWarning func(assistantwire.ModelBinding) string,
) PayloadGuardVerdict {
	var spend, escalate bool
	for _, id := range slices.Sorted(maps.Keys(after.Purposes)) {
		afterB := after.Purposes[id]
		beforeB := before.Purposes[id]
		if afterB == beforeB {
			continue
		}
		if isBypassPermission(afterB.PermissionMode) && !isBypassPermission(beforeB.PermissionMode) {
			escalate = true
		}
		if strings.TrimSpace(afterB.Provider) == "" {
			continue
		}
		afterWarn := apiWarning != nil && apiWarning(afterB) != ""
		beforeWarn := apiWarning != nil && beforeB.Provider != "" && apiWarning(beforeB) != ""
		if afterB.Provider != beforeB.Provider {
			if (isAPIProvider != nil && isAPIProvider(afterB.Provider)) || afterWarn {
				spend = true
			}
		} else if afterWarn && !beforeWarn {
			spend = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(after.Launchers)) {
		afterM := after.Launchers[name]
		beforeM := before.Launchers[name]
		if reflect.DeepEqual(beforeM, afterM) {
			continue
		}
		if isAPILauncher != nil && isAPILauncher(name) {
			// Only clearing fields on an API launcher is zero-spend; setting any non-empty model/effort stays money.
			if launcherModelAddsNonEmptyValue(beforeM, afterM) {
				spend = true
			}
		}
		if apiWarning != nil {
			for _, model := range launcherModelAddedValues(beforeM, afterM) {
				if apiWarning(assistantwire.ModelBinding{Provider: "launcher." + name, Model: model}) != "" {
					spend = true
				}
			}
		}
	}
	return verdictFromFlags(spend, escalate)
}

func launcherModelFieldPtrs(m assistantwire.LauncherModels) []*string {
	return []*string{m.Model, m.SmallModel, m.SubagentModel, m.OpusModel, m.SonnetModel, m.HaikuModel, m.FableModel, m.Effort}
}

func launcherModelAddsNonEmptyValue(before, after assistantwire.LauncherModels) bool {
	bf, af := launcherModelFieldPtrs(before), launcherModelFieldPtrs(after)
	for i := range af {
		av, bv := "", ""
		if af[i] != nil {
			av = strings.TrimSpace(*af[i])
		}
		if bf[i] != nil {
			bv = strings.TrimSpace(*bf[i])
		}
		if av != "" && av != bv {
			return true
		}
	}
	return false
}

func launcherModelAddedValues(before, after assistantwire.LauncherModels) []string {
	bf, af := launcherModelFieldPtrs(before), launcherModelFieldPtrs(after)
	var out []string
	// Skip the final element (Effort), checking only model ID fields.
	for i := 0; i < len(af)-1; i++ {
		av, bv := "", ""
		if af[i] != nil {
			av = strings.TrimSpace(*af[i])
		}
		if bf[i] != nil {
			bv = strings.TrimSpace(*bf[i])
		}
		if av != "" && av != bv {
			out = append(out, av)
		}
	}
	return out
}

// EvaluateModelGroupGuard checks model_config.{kb,inbox.triage,agent.delegate,translate} edits.
func EvaluateModelGroupGuard(providerKind, apiWarning string, after assistantwire.ModelBinding) PayloadGuardVerdict {
	spend := strings.TrimSpace(providerKind) == "api" || strings.TrimSpace(apiWarning) != ""
	escalate := isBypassPermission(after.PermissionMode)
	return verdictFromFlags(spend, escalate)
}

// EvaluateLauncherGuard checks assistant.launcher edits.
func EvaluateLauncherGuard(isAPILauncher bool, apiWarning, permissionMode string) PayloadGuardVerdict {
	spend := isAPILauncher || strings.TrimSpace(apiWarning) != ""
	escalate := isBypassPermission(permissionMode)
	return verdictFromFlags(spend, escalate)
}

// EvaluateLimitFallbacksGuard checks assistant.limit_fallbacks edits.
func EvaluateLimitFallbacksGuard(before, after []string, isAPILauncher func(string) bool, apiWarning func(string) string) PayloadGuardVerdict {
	isMetered := func(name string) bool {
		if isAPILauncher != nil && isAPILauncher(name) {
			return true
		}
		if apiWarning != nil && apiWarning(name) != "" {
			return true
		}
		return false
	}
	var spend bool
	for _, name := range after {
		if proto.IsAgyAccountLauncher(name) && !slices.Contains(before, name) {
			return PayloadGuardVerdict{decisionClass: proto.DecisionInPerson, reason: "allow an Antigravity account as an automatic fallback"}
		}
		if isMetered(name) && !slices.Contains(before, name) {
			spend = true
		}
	}
	if !spend && len(after) > 0 && isMetered(after[0]) && (len(before) == 0 || !isMetered(before[0])) {
		spend = true
	}
	return verdictFromFlags(spend, false)
}

func verdictFromFlags(spend, escalate bool) PayloadGuardVerdict {
	switch {
	case escalate:
		return PayloadGuardVerdict{decisionClass: proto.DecisionInPerson, reversibleOK: false, reason: "permission_mode escalation to bypassPermissions"}
	case spend:
		return PayloadGuardVerdict{decisionClass: proto.DecisionMoney, reversibleOK: false, reason: "metered API provider or API warning"}
	default:
		return PayloadGuardVerdict{decisionClass: proto.DecisionDirection, reversibleOK: true}
	}
}

// ProfileBindingsRestoreArgs builds exact persona_settings arguments to restore changed purpose/launcher fields on profile id.
func ProfileBindingsRestoreArgs(id string, changed []string, before assistantwire.ModelProfile) json.RawMessage {
	purposes := map[string]any{}
	launchers := map[string]map[string]any{}
	for _, field := range changed {
		if purpose, ok := strings.CutPrefix(field, "purposes."); ok {
			b, exists := before.Purposes[purpose]
			if !exists || b == (assistantwire.ModelBinding{}) {
				purposes[purpose] = nil
			} else {
				purposes[purpose] = struct {
					Provider       string `json:"provider,omitempty"`
					Model          string `json:"model,omitempty"`
					Effort         string `json:"effort,omitempty"`
					PermissionMode string `json:"permission_mode,omitempty"`
				}{Provider: b.Provider, Model: b.Model, Effort: b.Effort, PermissionMode: b.PermissionMode}
			}
			continue
		}
		if rest, ok := strings.CutPrefix(field, "launchers."); ok {
			dot := strings.LastIndex(rest, ".")
			if dot <= 0 {
				continue
			}
			name, fieldName := rest[:dot], rest[dot+1:]
			// A field-level null would select the launcher's default (and is invalid for model).
			// To undo a newly added override, remove the entire entry.
			if _, existed := before.Launchers[name]; !existed {
				launchers[name] = nil
				continue
			}
			if launchers[name] == nil {
				launchers[name] = map[string]any{}
			}
			launchers[name][fieldName] = launcherFieldRawValue(before.Launchers[name], fieldName)
		}
	}
	val := map[string]any{"profile": id}
	if len(purposes) > 0 {
		val["purposes"] = purposes
	}
	if len(launchers) > 0 {
		val["launchers"] = launchers
	}
	rawVal, _ := json.Marshal(val)
	args, _ := json.Marshal(struct {
		Action string          `json:"action"`
		Key    string          `json:"key"`
		Value  json.RawMessage `json:"value"`
	}{Action: "set", Key: "model_profiles.bindings", Value: rawVal})
	return args
}

func launcherFieldRawValue(m assistantwire.LauncherModels, fieldName string) any {
	var p *string
	switch fieldName {
	case "model":
		p = m.Model
	case "small_model":
		p = m.SmallModel
	case "subagent_model":
		p = m.SubagentModel
	case "opus_model":
		p = m.OpusModel
	case "sonnet_model":
		p = m.SonnetModel
	case "haiku_model":
		p = m.HaikuModel
	case "fable_model":
		p = m.FableModel
	case "effort":
		p = m.Effort
	}
	if p == nil {
		return nil
	}
	return *p
}
