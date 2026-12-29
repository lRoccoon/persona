package launchadapt

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const refusalModelCap = 8

// LocalizeCatalog decorates a projected catalog with localized experimental-bridge and overflow labels.
func LocalizeCatalog(machines []assistantwire.LaunchCatalogMachine, lang string) []assistantwire.LaunchCatalogMachine {
	l := i18n.Lang(lang)
	bridgeLabel := i18n.T(l, "assistant-execution.bridge_experimental_label")
	for mi := range machines {
		for ri := range machines[mi].Runtimes {
			for ci := range machines[mi].Runtimes[ri].Channels {
				ch := &machines[mi].Runtimes[ri].Channels[ci]
				if ch.MoreModels > 0 {
					ch.MoreNote = i18n.T(l, "assistant-execution.catalog_more_models", i18n.Args{"count": ch.MoreModels})
				}
				for ki := range ch.Models {
					if ch.Models[ki].Tier == proto.EdgeBridgedExperimental {
						ch.Models[ki].BridgeNote = bridgeLabel
					}
				}
			}
		}
	}
	return machines
}

// FormatRefusalModels renders at most 8 available models with efforts, bridge labels, and overflow hint.
func FormatRefusalModels(ch assistantwire.LaunchCatalogChannel, lang string) assistantwire.LaunchFormattedText {
	return assistantwire.LaunchFormattedText{Text: formatRefusalModelsText(ch.Models, ch.MoreModels, i18n.Lang(lang))}
}

// FormatRefusalFromCatalog renders the available model list for one (machine, runtime, channel) entry from a catalog.
func FormatRefusalFromCatalog(catalog []assistantwire.LaunchCatalogMachine, machine, runtime, channel, lang string) assistantwire.LaunchFormattedText {
	for _, mc := range catalog {
		if string(mc.Machine) != machine {
			continue
		}
		for _, rt := range mc.Runtimes {
			if rt.Runtime != runtime {
				continue
			}
			for _, ch := range rt.Channels {
				if ch.Channel == channel {
					return FormatRefusalModels(ch, lang)
				}
			}
		}
	}
	return assistantwire.LaunchFormattedText{Text: "—"}
}

func formatRefusalModelsText(models []assistantwire.LaunchCatalogModel, overflow int, lang i18n.Lang) string {
	if len(models) == 0 && overflow <= 0 {
		return "—"
	}
	shown := models
	more := overflow
	if len(shown) > refusalModelCap {
		more += len(shown) - refusalModelCap
		shown = shown[:refusalModelCap]
	}
	bridgeLabel := i18n.T(lang, "assistant-execution.bridge_experimental_label")
	parts := make([]string, 0, len(shown)+1)
	for _, m := range shown {
		label := m.Canonical
		var tags []string
		if len(m.Efforts) > 0 {
			tags = append(tags, strings.Join(m.Efforts, "/"))
		}
		if m.Tier == proto.EdgeBridgedExperimental {
			tags = append(tags, cmp.Or(m.BridgeNote, bridgeLabel))
		}
		if len(tags) > 0 {
			label += " (" + strings.Join(tags, "; ") + ")"
		}
		parts = append(parts, label)
	}
	if more > 0 {
		parts = append(parts, i18n.T(lang, "assistant-execution.refusal_more_models", i18n.Args{"count": more}))
	}
	return strings.Join(parts, ", ")
}

type invalidPartVisitor struct{ code, part string }

func (v *invalidPartVisitor) VisitInvalid(c fail.Code, p fail.Part) {
	if v.part == "" {
		v.code, v.part = c.Wire(), p.Wire()
	}
}

func (v *invalidPartVisitor) VisitRefused(c fail.Code) { v.code = c.Wire() }

func (v *invalidPartVisitor) VisitMissing(fail.Code) {}

func (v *invalidPartVisitor) VisitConflict(fail.Code) {}

func clipFailureInput(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= 80 {
		return string(r)
	}
	return string(r[:80])
}

// FormatFailure renders any launch.Fail into a localized refusal error with capped model list and up to 3 alternatives.
func FormatFailure(f launch.Fail, langCode string) error {
	return FormatFailureForModel(f, langCode, "")
}

type localizedLaunchError struct {
	*assistantwire.LaunchRefusalError
}

func (e localizedLaunchError) Text(l i18n.Lang) string {
	var m *i18n.Message
	if errors.As(e.Cause, &m) {
		return m.Text(l)
	}
	return e.Error()
}

func (e localizedLaunchError) Unwrap() error { return e.LaunchRefusalError }

// FormatFailureForModel renders a launch.Fail with optional raw model text for invalid-model messages.
func FormatFailureForModel(f launch.Fail, langCode, rawModel string) error {
	if f == nil {
		return nil
	}
	lang := i18n.Lang(langCode)
	d := InspectFailure(f)
	var text string
	switch d.Code {
	case assistantwire.LaunchFailInvalid:
		var inv invalidPartVisitor
		f.Accept(&inv)
		switch inv.part {
		case "model":
			q := strconv.Quote(clipFailureInput(rawModel))
			msg := i18n.Err("assistant-models.err_model_invalid", i18n.Args{"model": q})
			return localizedLaunchError{&assistantwire.LaunchRefusalError{
				Code:    assistantwire.LaunchFailInvalid,
				Message: fmt.Sprintf("model %s is not a model id: must start with a letter or digit (or ~ then one) and contain only letters, digits, and . _ - / : @ [ ], up to 256 characters", q),
				Cause:   msg,
			}}
		default:
			text = fmt.Sprintf("launch refused (%s)", cmp.Or(inv.code, string(d.Code)))
		}
	case assistantwire.LaunchFailModelNotFound:
		models := formatRefusalModelsText(d.Available, d.MoreModels, lang)
		text = i18n.T(lang, "assistant-execution.refusal_model_not_found", i18n.Args{"model": d.Query, "models": models})
	case assistantwire.LaunchFailModelAmbiguous:
		models := formatRefusalModelsText(d.Available, d.MoreModels, lang)
		text = i18n.T(lang, "assistant-execution.refusal_model_ambiguous", i18n.Args{
			"model": d.Query, "candidates": strings.Join(d.Candidates, ", "), "models": models,
		})
	case assistantwire.LaunchFailEffortConflict:
		text = i18n.T(lang, "assistant-execution.refusal_effort_conflict", i18n.Args{"model": d.Query, "effort": d.RequestedEffort})
	case assistantwire.LaunchFailEffortUnsupported:
		target := cmp.Or(d.Channel, d.Runtime)
		if d.Query != "" {
			target += " / " + d.Query
		}
		text = i18n.T(lang, "assistant-execution.refusal_effort_unsupported", i18n.Args{
			"runtime": target, "effort": d.RequestedEffort, "supported": cmp.Or(strings.Join(d.SupportedEfforts, ", "), "none"),
		})
	case assistantwire.LaunchFailSpeedUnsupported:
		msg := i18n.ErrEnglish("assistant-execution.refusal_speed_unsupported", i18n.Args{"runtime": d.Runtime, "speed": d.BlockReason})
		return localizedLaunchError{&assistantwire.LaunchRefusalError{Code: d.Code, Message: msg.Error(), Cause: msg}}
	case assistantwire.LaunchFailCapabilityExceeded:
		text = i18n.T(lang, "assistant-execution.refusal_capability_exceeded", i18n.Args{"requested": d.RequestedCap, "ceiling": d.CeilingCap})
	case assistantwire.LaunchFailPresetUnknown:
		text = i18n.T(lang, "assistant-execution.refusal_preset_unknown", i18n.Args{"preset": d.Query})
	case assistantwire.LaunchFailLauncherUnknown:
		text = i18n.T(lang, "assistant-execution.refusal_launcher_unknown", i18n.Args{"launcher": d.Query})
	case assistantwire.LaunchFailMachineUnavailable:
		switch d.BlockReason {
		case "unknown":
			text = i18n.T(lang, "assistant-execution.reason_machine_unknown", i18n.Args{"machine": string(d.Machine)})
		case "offline":
			text = i18n.T(lang, "assistant-execution.reason_machine_offline", i18n.Args{"machine": string(d.Machine)})
		default:
			text = i18n.T(lang, "assistant-execution.refusal_machine_no_candidate")
		}
	case assistantwire.LaunchFailRuntimeUnavailable:
		switch d.BlockReason {
		case "readonly_unsupported":
			text = i18n.T(lang, "assistant-execution.refusal_readonly_unsupported", i18n.Args{"runtime": d.Runtime, "machine": string(d.Machine)})
		case "not_installed":
			text = i18n.T(lang, "assistant-execution.reason_runtime_not_ready", i18n.Args{"runtime": d.Runtime, "machine": string(d.Machine)})
		default:
			text = i18n.T(lang, "assistant-execution.reason_runtime_unknown", i18n.Args{"runtime": d.Runtime})
		}
	case assistantwire.LaunchFailChannelUnavailable:
		switch d.BlockReason {
		case "unhealthy":
			text = i18n.T(lang, "assistant-execution.reason_channel_unhealthy", i18n.Args{"channel": d.Channel, "machine": string(d.Machine)})
		case "not_logged_in":
			text = i18n.T(lang, "assistant-execution.reason_channel_not_logged_in", i18n.Args{"runtime": cmp.Or(d.Runtime, d.Channel), "machine": string(d.Machine)})
		case "out_of_scope":
			text = i18n.T(lang, "assistant-execution.reason_channel_out_of_scope", i18n.Args{"channel": d.Channel, "machine": string(d.Machine)})
		case "not_ready":
			text = i18n.T(lang, "assistant-execution.reason_channel_not_ready", i18n.Args{"runtime": cmp.Or(d.Runtime, d.Channel), "machine": string(d.Machine)})
		case "unknown":
			if strings.TrimSpace(d.Channel) == "" {
				text = i18n.T(lang, "assistant-execution.reason_channel_unconfigured")
			} else {
				text = i18n.T(lang, "assistant-execution.reason_channel_unknown", i18n.Args{"channel": d.Channel})
			}
		default:
			text = fmt.Sprintf("launch refused (%s: %s)", d.Code, d.BlockReason)
		}
	default:
		text = fmt.Sprintf("launch refused (%s)", d.Code)
	}
	if len(d.Alternatives) > 0 {
		alts := make([]string, 0, len(d.Alternatives))
		bridgeLabel := i18n.T(lang, "assistant-execution.bridge_experimental_label")
		for _, alt := range d.Alternatives {
			entry := alt.Runtime + " / " + alt.Channel
			if alt.Tier == proto.EdgeBridgedExperimental {
				entry += " (" + bridgeLabel + ")"
			}
			alts = append(alts, entry)
		}
		text += " " + i18n.T(lang, "assistant-execution.refusal_alternatives", i18n.Args{"alternatives": strings.Join(alts, ", ")})
	}
	refusal := &assistantwire.LaunchRefusalError{Code: d.Code, Message: text}
	switch d.Code {
	case assistantwire.LaunchFailModelNotFound:
		refusal.Model = d.Query
		avail := make([]string, 0, len(d.Available))
		for _, m := range d.Available {
			if m.Canonical != "" && !slices.Contains(avail, m.Canonical) {
				avail = append(avail, m.Canonical)
			}
		}
		refusal.Available = avail
	case assistantwire.LaunchFailLauncherUnknown:
		refusal.Launcher = d.Query
	}
	return refusal
}

// FormatFailureWithContext translates any launch.Fail into its structured RPC/API error
// (readonly_unsupported, out_of_scope, offline, no-mode effort refusal, or LaunchRefusalError).
func FormatFailureWithContext(f launch.Fail, c assistantwire.LaunchFailureContext) error {
	if f == nil {
		return nil
	}
	err, d := FormatFailureForModel(f, c.Lang, c.RawModel), InspectFailure(f)
	if d.Code == assistantwire.LaunchFailCapabilityExceeded && c.CallerCeilingSource != "" {
		if source := CeilingSourceText(c.Lang, c.CallerCeilingSource).Text; source != "" {
			err = fmt.Errorf("%w %s", err, i18n.T(i18n.Lang(c.Lang), "assistant-execution.refusal_caller_ceiling_source", i18n.Args{"source": source}))
		}
	}
	switch {
	case d.Code == assistantwire.LaunchFailRuntimeUnavailable && d.BlockReason == "readonly_unsupported":
		ro := formatReadonlyFailure(d, c)
		data, _ := json.Marshal(map[string]string{"launcher": ro.Launcher, "launchers": ro.Launchers, "delivered": ro.Delivered})
		return &rpc.Error{Code: "readonly_unsupported", Data: data, Message: ro.Message}
	case d.Code == assistantwire.LaunchFailEffortUnsupported && len(d.SupportedEfforts) == 0 && proto.IsNoModeAgentType(d.Runtime):
		launcher := cmp.Or(strings.TrimSpace(c.Asked), d.Runtime)
		msg := fmt.Sprintf("launcher %s runs %s, which takes no effort (%s): leave effort out", launcher, d.Runtime, d.RequestedEffort)
		return &assistantwire.LaunchRefusalError{Code: d.Code, Message: msg}
	case c.EntryPoint == "task_plan" && d.Code == assistantwire.LaunchFailChannelUnavailable && (d.BlockReason == "unhealthy" || d.BlockReason == "not_logged_in"):
		// Tool failures are flattened to text. Preserve the domain code for callers.
		var reason invalidPartVisitor
		f.Accept(&reason)
		return fmt.Errorf("%s: %w", reason.code, err)
	case d.Code == assistantwire.LaunchFailChannelUnavailable && d.BlockReason == "out_of_scope":
		return &rpc.Error{Code: proto.CodeLauncherOutOfScope, Message: err.Error()}
	}
	return err
}

// CeilingSourceText names where a caller's dispatch ceiling came from, in the caller's language. Unknown sources
// return empty text rather than inventing an authority. The result is the wire formatted-text contract, not a raw
// adapter getter.
func CeilingSourceText(langCode, source string) assistantwire.LaunchFormattedText {
	lang := i18n.Lang(langCode)
	text := ""
	switch source {
	case "custody":
		text = i18n.T(lang, "assistant-execution.ceiling_source_custody", nil)
	case "task_plan":
		text = i18n.T(lang, "assistant-execution.ceiling_source_task_plan", nil)
	case "source_permission":
		text = i18n.T(lang, "assistant-execution.ceiling_source_source_permission", nil)
	case "legacy_dispatch":
		text = i18n.T(lang, "assistant-execution.ceiling_source_legacy_dispatch", nil)
	case "session_mode":
		text = i18n.T(lang, "assistant-execution.ceiling_source_session_mode", nil)
	case "assistant_default":
		text = i18n.T(lang, "assistant-execution.ceiling_source_assistant_default", nil)
	case "unverified":
		text = i18n.T(lang, "assistant-execution.ceiling_source_unverified", nil)
	}
	return assistantwire.LaunchFormattedText{Text: text}
}

// FormatSwapNote renders a localized launcher swap notice (desktop default, missing default, or pre-formatted text).
func FormatSwapNote(in assistantwire.LaunchSwapNoteInput) assistantwire.LaunchFormattedText {
	lang := i18n.Lang(in.Lang)
	switch in.Kind {
	case "text":
		return assistantwire.LaunchFormattedText{Text: in.Text}
	case "desktop":
		args := i18n.Args{"launcher": in.From, "machine": in.Machine, "to": in.To}
		key := "assistant-tasks.launcher_desktop_default"
		if in.Model != "" {
			args["model"], key = in.Model, "assistant-tasks.launcher_desktop_default_model"
		}
		return assistantwire.LaunchFormattedText{Text: i18n.T(lang, key, args)}
	case "default":
		if in.To == "" || in.To == in.From {
			return assistantwire.LaunchFormattedText{}
		}
		args := i18n.Args{"launcher": in.From, "machine": in.Machine, "to": in.To}
		key := "assistant-tasks.launcher_swapped"
		if in.Model != "" {
			args["model"], key = in.Model, "assistant-tasks.launcher_swapped_model"
		}
		return assistantwire.LaunchFormattedText{Text: i18n.T(lang, key, args)}
	}
	return assistantwire.LaunchFormattedText{}
}

func formatReadonlyFailure(d assistantwire.LaunchFailureDetail, c assistantwire.LaunchFailureContext) assistantwire.LaunchReadonlyErrorWire {
	alts := c.ReadonlyLaunchers
	if alts == nil {
		for _, a := range d.Alternatives {
			if a.Runtime != "" && !slices.Contains(alts, a.Runtime) {
				alts = append(alts, a.Runtime)
			}
		}
	}
	launcher := cmp.Or(strings.TrimSpace(c.Asked), d.Runtime)
	key := "assistant-tasks.readonly_launcher_unsupported"
	if c.EntryPoint != "" && c.EntryPoint != "task_plan" {
		key = "assistant-tasks.readonly_launcher_unsupported_dispatch"
	}
	if c.CollaborationRoles {
		key = "assistant-tasks.readonly_role_unsupported"
		if c.ReadonlyAliasBlocked {
			key = "assistant-tasks.readonly_role_alias_blocked"
		}
		alts = nil
	} else if c.ReadonlyAliasBlocked {
		key = "assistant-tasks.readonly_alias_blocked"
	}
	slices.Sort(alts)
	alts = slices.Compact(alts)
	launchers := strings.Join(alts, ", ")
	msg := i18n.T(i18n.Lang(c.Lang), key, i18n.Args{
		"machine": cmp.Or(string(d.Machine), "—"), "launcher": launcher,
		"agent": cmp.Or(c.AgentLabel, d.Runtime), "launchers": cmp.Or(launchers, "—"),
	})
	return assistantwire.LaunchReadonlyErrorWire{
		Launcher: launcher, Launchers: launchers, Delivered: "none", Message: msg,
	}
}

// FormatNoticesForReceipt renders non-blocking notices for user-facing cards and tool receipts,
// omitting noisy unverified-passthrough hints when a machine's catalog was unread.
func FormatNoticesForReceipt(r assistantwire.ResolvedLaunchWire, langCode string) assistantwire.LaunchFormattedText {
	if len(r.Notices) == 0 {
		return assistantwire.LaunchFormattedText{}
	}
	filtered := r
	filtered.Notices = make([]assistantwire.LaunchNoticeWire, 0, len(r.Notices))
	for _, n := range r.Notices {
		if n.Kind != "model_unverified" {
			filtered.Notices = append(filtered.Notices, n)
		}
	}
	return FormatNotices(filtered, langCode)
}

// FormatNotices renders non-blocking launch resolution notices into a localized receipt line.
func FormatNotices(r assistantwire.ResolvedLaunchWire, langCode string) assistantwire.LaunchFormattedText {
	if len(r.Notices) == 0 {
		return assistantwire.LaunchFormattedText{}
	}
	lang := i18n.Lang(langCode)
	parts := make([]string, 0, len(r.Notices))
	for _, n := range r.Notices {
		skipped := strings.TrimSpace(n.SkippedRuntime)
		if n.SkippedChannel != "" {
			if skipped != "" {
				skipped += " / " + n.SkippedChannel
			} else {
				skipped = n.SkippedChannel
			}
		}
		switch n.Kind {
		case "pair_switched_readonly":
			parts = append(parts, i18n.T(lang, "assistant-execution.notice_pair_switched_readonly", i18n.Args{
				"skipped": cmp.Or(skipped, n.Original), "runtime": r.Runtime, "channel": r.Channel,
			}))
		case "pair_switched_signed_out":
			parts = append(parts, i18n.T(lang, "assistant-execution.notice_pair_switched_signed_out", i18n.Args{"skipped": skipped, "runtime": r.Runtime, "channel": r.Channel}))
		case "pair_switched_unhealthy":
			parts = append(parts, i18n.T(lang, "assistant-execution.notice_pair_switched_unhealthy", i18n.Args{
				"skipped": skipped, "runtime": r.Runtime, "channel": r.Channel,
			}))
		case "pair_used_unhealthy":
			parts = append(parts, i18n.T(lang, "assistant-execution.notice_pair_used_unhealthy", i18n.Args{
				"runtime": r.Runtime, "channel": r.Channel,
			}))
		case "default_model_replaced":
			parts = append(parts, i18n.T(lang, "assistant-execution.notice_default_model_replaced", i18n.Args{
				"original": n.Original, "replacement": cmp.Or(n.Replacement, "default"),
			}))
		case "default_effort_dropped":
			parts = append(parts, i18n.T(lang, "assistant-execution.notice_default_effort_dropped", i18n.Args{
				"effort": n.DroppedEffort, "runtime": r.Runtime,
			}))
		case "default_speed_downgraded":
			parts = append(parts, i18n.T(lang, "assistant-execution.notice_default_speed_downgraded", i18n.Args{"runtime": r.Runtime}))
		case "capability_clamped":
			parts = append(parts, i18n.T(lang, "assistant-execution.notice_capability_clamped", i18n.Args{"capability": r.Capability}))
		case "model_unverified":
			parts = append(parts, i18n.T(lang, "assistant-execution.notice_model_unverified", i18n.Args{"model": n.Original}))
		case "bridged_experimental":
			parts = append(parts, i18n.T(lang, "assistant-execution.notice_bridged_experimental", i18n.Args{
				"runtime": r.Runtime, "channel": r.Channel,
			}))
		case "note", "launcher_swapped":
			if n.Text != "" {
				parts = append(parts, n.Text)
			}
		}
	}
	return assistantwire.LaunchFormattedText{Text: strings.Join(parts, " ")}
}
