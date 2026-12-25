package modelswitch

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

// EffortAuto is the launcher-default effort vocabulary token.
const EffortAuto = "auto"

// PermissionModes is the closed permission-mode vocabulary.
var PermissionModes = proto.PermissionModes

// EffortLevels is auto plus the protocol effort levels.
var EffortLevels = append([]string{EffortAuto}, proto.EffortLevels...)

// Check refuses a model that is not a model id and validates orchestrator/effort.
func (m Execution) Check(launcher string) error {
	if err := m.CheckModel(); err != nil {
		return err
	}
	if err := m.Orchestrator.Validate(); err != nil {
		return err
	}
	if !m.Orchestrator.Empty() {
		if launcher != "agy" {
			return errors.New("orchestrator settings require an Antigravity launcher")
		}
		if m.Model != "" && !proto.IsOrchestratorModelID(m.Model) {
			return errors.New("orchestrator settings require an Orchestrator model")
		}
	}
	return ValidModesFor(launcher, "", m.Effort)
}

// CheckModel validates just the model id.
func (m Execution) CheckModel() error {
	if m.Model != "" && !proto.ValidModelID(m.Model) {
		return errors.New("invalid model")
	}
	return nil
}

// ValidModes validates a generic permission mode and effort vocabulary.
func ValidModes(mode, effort string) error {
	if mode != "" && !slices.Contains(PermissionModes, mode) {
		return Refusal("bad_request", fmt.Sprintf("unknown permission mode %q", mode))
	}
	if effort != "" && !slices.Contains(EffortLevels, effort) {
		return Refusal("bad_request", fmt.Sprintf("unknown effort level %q", effort))
	}
	return nil
}

// ValidModesFor validates mode/effort against the launcher's agent family.
func ValidModesFor(launcher, mode, effort string) error {
	if mode != "" && !slices.Contains(PermissionModes, mode) {
		return fmt.Errorf("unknown permission mode %q", mode)
	}
	if !agentdesc.EffortSupported(string(agentexec.FamilyForName(launcher)), effort) {
		return fmt.Errorf("unknown effort level %q", effort)
	}
	return nil
}

// ValidEngineEffort refuses an effort the engine cannot take.
func ValidEngineEffort(to, effort string) error {
	switch to {
	case "codex":
		if effort != "" && effort != EffortAuto && !slices.Contains(CodexEffortLevels, effort) {
			return fmt.Errorf("unknown effort level %q", effort)
		}
		return nil
	case "agy":
		if effort != "" && effort != EffortAuto && !slices.Contains(proto.EffortLevels, effort) {
			return fmt.Errorf("unknown effort level %q", effort)
		}
		return nil
	default:
		return ValidModes("", effort)
	}
}

// CodexEffortLevels is the Codex effort vocabulary.
var CodexEffortLevels = codex.EffortLevels

// FingerprintFields applies the effective source and origin policy and clears
// turn-only fields for a process-key fingerprint.
func FingerprintFields(m Execution, turn bool) Execution {
	if m.Source.Role != "" {
		m.Source = m.Source.Safe()
	} else {
		m.Source = AssistantModelSource(m.IsMain, m.Strict, m.Origin)
	}
	m.Source = ProcessSource(m.Source)
	m.Origin = AssistantOriginToolPolicy(m.Origin)
	if !turn {
		m.Model, m.Effort, m.UseEffort = "", "", false
		m.Fingerprint = cmp.Or(m.ProcFingerprint, m.Fingerprint)
	}
	return m
}

// ExecutionOption returns the first option or the zero value.
func ExecutionOption(options []Execution) Execution {
	if len(options) > 0 {
		return options[0]
	}
	return Execution{}
}

// SameTurn reports whether a and b share the same turn model and effort.
func SameTurn(a, b Execution) bool {
	return a.Model == b.Model && a.UseEffort == b.UseEffort &&
		TurnEffort(a) == TurnEffort(b) && FoldedSpecEffort(a) == FoldedSpecEffort(b)
}

// TurnEffort returns the effective wire effort for a turn.
func TurnEffort(m Execution) string {
	if m.Effort == EffortAuto && FoldedSpecEffort(m) == "" {
		return ""
	}
	return m.Effort
}

// FoldedSpecEffort returns the model-folded effort carried in Exec.Spec when wire effort is empty.
func FoldedSpecEffort(m Execution) string {
	if m.Exec != nil && m.Exec.WireEffort == "" {
		return m.Exec.Spec.Effort
	}
	return ""
}

// WithExec applies the turn exec's wire model, carrying the spec along.
func (m Execution) WithExec(exec *proto.ExecTurn) Execution {
	if exec == nil {
		return m
	}
	e := *exec
	m.Exec = &e
	if e.WireModel != "" {
		m.Model = e.WireModel
	}
	return m
}

// WithSupervision sets the supervision policy when non-nil.
func (m Execution) WithSupervision(policy *string) Execution {
	if policy != nil {
		m.SupervisionInstructions, m.SupervisionResolved = *policy, true
	}
	return m
}

// WithStyle applies the manager style card.
func (m Execution) WithStyle(style *string) Execution {
	if style != nil {
		m.StyleInstructions, m.StyleResolved = *style, true
	}
	return m
}

// WithSystemPrompt applies the manager-attested router system prompt layer.
func (m Execution) WithSystemPrompt(prompt *string) Execution {
	if prompt != nil {
		m.SystemPrompt, m.SystemPromptResolved = *prompt, true
	}
	return m
}

// WithSessionProfile attaches a manager-attested session profile to the execution, preserving
// unrecognized non-empty profiles so downstream resolution fails closed rather than dropping them.
func (m Execution) WithSessionProfile(profile assistantwire.SessionProfile) Execution {
	m.SessionProfile = profile
	return m
}

// IsRouter reports whether the execution targets an explicit router session profile.
func (m Execution) IsRouter() bool {
	return m.SessionProfile.IsRouter()
}

// SystemLayer is the joined supervision policy, style card, and optional router system prompt.
func (m Execution) SystemLayer() string {
	return JoinInstructionRemainderAndPolicy(
		JoinInstructionRemainderAndPolicy(m.SupervisionInstructions, m.StyleInstructions),
		m.SystemPrompt,
	)
}

// ResolveRuntimeSystemPrompt decides how a runtime applies an optional router system_prompt.
// Guests and visitors never receive it. Runtimes without caps.supervision_policy always refuse
// whenever a non-empty requested or stored system_prompt cannot be delivered (on start, resume,
// or model/runtime switch), never silently dropping it.
func ResolveRuntimeSystemPrompt(supportsPolicy, noOwnerData bool, requested, stored string) (prompt string, unsupported bool) {
	if noOwnerData {
		return "", false
	}
	prompt = requested
	if prompt == "" {
		prompt = stored
	}
	if prompt == "" {
		return "", false
	}
	if !supportsPolicy {
		return "", true
	}
	return prompt, false
}

// ResolveRouterSessionState resolves whether a conversation runs under the router profile,
// prevents changing an existing non-router session into a router session in place, and fails
// closed on any unrecognized non-empty stored or requested session profile.
func ResolveRouterSessionState(requested assistantwire.SessionProfile, stored string, existingSession bool) (bool, error) {
	storedProfile := assistantwire.SessionProfile(stored)
	if !storedProfile.Valid() {
		return false, fmt.Errorf("unknown stored session_profile %q", stored)
	}
	if !requested.Valid() {
		return false, fmt.Errorf("unknown session_profile %q", requested)
	}
	if storedProfile.IsRouter() {
		return true, nil
	}
	if requested.IsRouter() {
		if existingSession {
			return false, errors.New("existing non-router conversation cannot switch to router session_profile")
		}
		return true, nil
	}
	return false, nil
}

// ResolveRouterMode settles permission_mode for router sessions on the node: router sessions
// default to proto.ModeDefault (never bypassPermissions) and refuse explicit permission escalations.
func ResolveRouterMode(router bool, mode string, explicit bool) (string, error) {
	if !router {
		return mode, nil
	}
	if explicit && mode != "" && mode != proto.ModeDefault {
		return "", errors.New("router sessions cannot escalate permission_mode")
	}
	return proto.ModeDefault, nil
}

// DecodeAssistantModel decodes an assistant.model RPC reply into a launcher name and Execution.
func DecodeAssistantModel(raw json.RawMessage, resolveRuntime func(launcher, runtime string) string) (string, Execution, error) {
	var res struct {
		Source                  modelhttp.Source               `json:"model_source"`
		Launcher                string                         `json:"launcher"`
		Model                   string                         `json:"model"`
		Effort                  string                         `json:"effort"`
		ModelFingerprint        string                         `json:"model_fingerprint"`
		ProcFingerprint         string                         `json:"proc_fingerprint"`
		Runtime                 string                         `json:"runtime"`
		CacheKeepalive          *assistantwire.CacheKeepalive  `json:"cache_keepalive"`
		IsMain                  bool                           `json:"is_main"`
		IsLeader                bool                           `json:"is_leader"`
		MainCompact             int                            `json:"main_compact_window"`
		FollowsSetting          bool                           `json:"follows_setting"`
		External                *proto.ExternalExecution       `json:"external"`
		Origin                  string                         `json:"origin"`
		OriginKnown             bool                           `json:"origin_known"`
		Visitor                 bool                           `json:"visitor"`
		InboxPermissionMode     string                         `json:"inbox_permission_mode"`
		DefaultPermissionMode   string                         `json:"default_permission_mode"`
		PermissionModeExplicit  bool                           `json:"permission_mode_explicit"`
		SupervisionInstructions *string                        `json:"supervision_instructions"`
		SupervisionRole         *assistantwire.SupervisionRole `json:"supervision_role"`
		DirectLeader            bool                           `json:"direct_leader"`
		StyleInstructions       *string                        `json:"style_instructions"`
		SessionProfile          assistantwire.SessionProfile   `json:"session_profile"`
		SystemPrompt            *string                        `json:"system_prompt"`
		ClaudeInteractive       bool                           `json:"claude_interactive"`
		TUISubmitConfirm        *bool                          `json:"tui_submit_confirm"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", Execution{}, err
	}
	if !res.SessionProfile.Valid() {
		return "", Execution{}, fmt.Errorf("unknown session_profile %q", res.SessionProfile)
	}
	rt := res.Runtime
	if resolveRuntime != nil {
		rt = resolveRuntime(res.Launcher, res.Runtime)
	}
	exec := Execution{
		Source: res.Source, Model: res.Model, Effort: res.Effort,
		UseEffort: res.ModelFingerprint != "", Fingerprint: res.ModelFingerprint, ProcFingerprint: res.ProcFingerprint,
		Runtime: rt, IsMain: res.IsMain, IsLeader: res.IsLeader,
		CacheKeepalive: res.CacheKeepalive, MainCompactWindow: res.MainCompact,
		FollowsSetting: res.FollowsSetting, External: res.External,
		Origin: res.Origin, OriginKnown: res.OriginKnown, Visitor: res.Visitor,
		InboxPermissionMode: res.InboxPermissionMode, DefaultPermissionMode: res.DefaultPermissionMode,
		PermissionModeExplicit: res.PermissionModeExplicit, Interactive: res.ClaudeInteractive,
		TUISubmitConfirm: res.TUISubmitConfirm,
	}.WithSupervision(res.SupervisionInstructions).WithSupervisionRole(res.SupervisionRole).WithDirectLeader(res.DirectLeader).WithStyle(res.StyleInstructions).WithSessionProfile(res.SessionProfile).WithSystemPrompt(res.SystemPrompt)
	return res.Launcher, exec, nil
}

// WithSupervisionRole applies a valid supervision role.
func (m Execution) WithSupervisionRole(role *assistantwire.SupervisionRole) Execution {
	if role != nil && role.Valid() {
		m.SupervisionRole = *role
		m.SupervisionRoleResolved = true
	}
	return m
}

// WithDirectLeader sets the direct-leader flag.
func (m Execution) WithDirectLeader(on bool) Execution {
	m.DirectLeader = on
	return m
}

// StrictProtectedExecution identifies owner-facing conversations.
func StrictProtectedExecution(m Execution) bool {
	return m.IsMain || m.FollowsSetting || m.Source.Role == "main" || m.Source.Role == "leader"
}
