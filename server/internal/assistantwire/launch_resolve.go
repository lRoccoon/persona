package assistantwire

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// LaunchDraftInput is the wire-level draft input passed from any dispatch entry point into launchadapt.
type LaunchDraftInput struct {
	Machine              string `json:"machine,omitempty"`
	Pool                 string `json:"pool,omitempty"`
	Workdir              string `json:"workdir,omitempty"`
	Branch               string `json:"branch,omitempty"`
	Host                 string `json:"host,omitempty"`
	Preset               string `json:"preset,omitempty"`
	Runtime              string `json:"runtime,omitempty"`
	Channel              string `json:"channel,omitempty"`
	Launcher             string `json:"launcher,omitempty"`
	Model                string `json:"model,omitempty"`
	Effort               string `json:"effort,omitempty"`
	Speed                string `json:"speed,omitempty"`
	Capability           string `json:"capability,omitempty"`
	LegacyPermissionMode string `json:"legacy_permission_mode,omitempty"`
	Outbound             string `json:"outbound,omitempty"`
	PlanThen             string `json:"plan_then,omitempty"`
	ReadonlyWork         bool   `json:"readonly_work,omitempty"`
	Todo                 string `json:"todo_id,omitempty"`
}

// LaunchDefaultsInput carries one defaults layer (SpaceDefault, ModelConfig, or parent Custody) into launchadapt.Facts.
type LaunchDefaultsInput struct {
	Machine    string `json:"machine,omitempty"`
	Pool       string `json:"pool,omitempty"`
	Workdir    string `json:"workdir,omitempty"`
	Host       string `json:"host,omitempty"`
	Runtime    string `json:"runtime,omitempty"`
	Channel    string `json:"channel,omitempty"`
	Launcher   string `json:"launcher,omitempty"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	Speed      string `json:"speed,omitempty"`
	Capability string `json:"capability,omitempty"`
}

// LaunchPresetInput carries one configured preset (tier) candidate into launchadapt.Facts.
type LaunchPresetInput struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Runtime     string `json:"runtime,omitempty"`
	Channel     string `json:"channel,omitempty"`
	Launcher    string `json:"launcher,omitempty"`
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	Speed       string `json:"speed,omitempty"`
	Capability  string `json:"capability,omitempty"`
	Host        string `json:"host,omitempty"`
}

// LaunchCallerInput carries the caller's authority boundary into launchadapt.Facts.
type LaunchCallerInput struct {
	Ceiling        string `json:"ceiling"`
	ParentMachine  string `json:"parent_machine,omitempty"`
	ParentSession  string `json:"parent_session,omitempty"`
	Outbound       string `json:"outbound,omitempty"`
	PromptReadonly bool   `json:"prompt_readonly,omitempty"`
}

// LaunchNoticeWire is the wire representation of one launch.ResolutionNotice.
type LaunchNoticeWire struct {
	Kind           LaunchNoticeKind `json:"kind"`
	Original       string           `json:"original,omitempty"`
	Replacement    string           `json:"replacement,omitempty"`
	DroppedEffort  string           `json:"dropped_effort,omitempty"`
	SkippedRuntime string           `json:"skipped_runtime,omitempty"`
	SkippedChannel string           `json:"skipped_channel,omitempty"`
	Text           string           `json:"text,omitempty"`
}

// LaunchNoticeKind names a non-blocking resolution notice: one of launch.NoticeKind's words, a launcher swapped for a
// stand-in, or a free-text note.
type LaunchNoticeKind string

const (
	LaunchNoticeModelUnverified        LaunchNoticeKind = "model_unverified"
	LaunchNoticeDefaultModelReplaced   LaunchNoticeKind = "default_model_replaced"
	LaunchNoticeDefaultEffortDropped   LaunchNoticeKind = "default_effort_dropped"
	LaunchNoticeDefaultSpeedDowngraded LaunchNoticeKind = "default_speed_downgraded"
	LaunchNoticeCapabilityClamped      LaunchNoticeKind = "capability_clamped"
	LaunchNoticeBridgedExperimental    LaunchNoticeKind = "bridged_experimental"
	LaunchNoticePairSwitchedReadonly   LaunchNoticeKind = "pair_switched_readonly"
	LaunchNoticePairSwitchedUnhealthy  LaunchNoticeKind = "pair_switched_unhealthy"
	LaunchNoticeLauncherSwapped        LaunchNoticeKind = "launcher_swapped"
	LaunchNoticeNote                   LaunchNoticeKind = "note"
)

// LaunchSwapNoteKind says which launcher swap a LaunchSwapNoteInput describes: the desktop's default, a missing default,
// a stand-in for a launcher that cannot start, or text already written.
type LaunchSwapNoteKind string

const (
	LaunchSwapNoteDesktop LaunchSwapNoteKind = "desktop"
	LaunchSwapNoteDefault LaunchSwapNoteKind = "default"
	LaunchSwapNoteStandIn LaunchSwapNoteKind = "stand_in"
	LaunchSwapNoteText    LaunchSwapNoteKind = "text"
)

// LaunchSourcesWire records which configuration layer won each resolved dimension.
type LaunchSourcesWire struct {
	Runtime    string `json:"runtime,omitempty"`
	Channel    string `json:"channel,omitempty"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	Speed      string `json:"speed,omitempty"`
	Capability string `json:"capability,omitempty"`
}

// ResolvedLaunchWire is the single persisted and preflight-reused snapshot of launch.ResolvedLaunch.
type ResolvedLaunchWire struct {
	Machine        wireids.MachineID  `json:"machine_id"`
	Runtime        string             `json:"runtime"`
	Channel        string             `json:"channel"`
	Model          string             `json:"model,omitempty"`
	Effort         string             `json:"effort,omitempty"`
	WireModel      string             `json:"wire_model,omitempty"`
	WireEffort     string             `json:"wire_effort,omitempty"`
	Folded         bool               `json:"folded,omitempty"`
	Tier           proto.EdgeTier     `json:"tier,omitempty"`
	Speed          string             `json:"speed,omitempty"`
	Host           string             `json:"host,omitempty"`
	Workdir        string             `json:"workdir,omitempty"`
	Branch         string             `json:"branch,omitempty"`
	Capability     string             `json:"capability"`
	Outbound       string             `json:"outbound"`
	PlanThen       string             `json:"plan_then,omitempty"`
	LegacyLauncher string             `json:"legacy_launcher,omitempty"`
	LegacyMode     string             `json:"legacy_mode"`
	ConfiguredMode string             `json:"configured_mode,omitempty"`
	ParentMachine  wireids.MachineID  `json:"parent_machine,omitempty"`
	ParentSession  wireids.SessionID  `json:"parent_session,omitempty"`
	Todo           string             `json:"todo_id,omitempty"`
	Preset         string             `json:"preset,omitempty"`
	Sources        LaunchSourcesWire  `json:"sources"`
	Notices        []LaunchNoticeWire `json:"notices,omitempty"`
}

// SwappedLauncher reports whether launch resolution replaced the requested or default launcher with another one.
func (r ResolvedLaunchWire) SwappedLauncher() bool {
	return slices.ContainsFunc(r.Notices, func(n LaunchNoticeWire) bool {
		return n.Kind == LaunchNoticeLauncherSwapped || n.Kind == LaunchNoticeNote ||
			n.Kind == LaunchNoticePairSwitchedReadonly || n.Kind == LaunchNoticePairSwitchedUnhealthy
	})
}

// EffectiveModel returns the resolved canonical model when explicitly chosen or configured,
// and empty when the launcher/channel runs its own default.
func (r ResolvedLaunchWire) EffectiveModel() string {
	if r.Sources.Model == "launcher_default" {
		return ""
	}
	return r.Model
}

// PreserveFinePermission restores fine-grained legacy permission_mode (e.g. acceptEdits, auto, default, dontAsk)
// from the winning non-readonly layer when Capability mapped it to "workspace" or "full".
func (r *ResolvedLaunchWire) PreserveFinePermission(readonly bool, explicit, preset, space, modelDefault string) {
	if cfg := cmp.Or(preset, space, modelDefault); cfg != "" {
		r.ConfiguredMode = cfg
	}
	if readonly || r.Capability == "readonly" || r.Sources.Capability == "launcher_default" {
		return
	}
	var raw string
	switch r.Sources.Capability {
	case "explicit":
		raw = explicit
	case "preset":
		raw = preset
	case "space_default":
		raw = space
	case "model_config":
		raw = modelDefault
	}
	switch raw {
	case "default", "acceptEdits", "auto", "dontAsk", "bypassPermissions", "plan":
		r.LegacyMode = raw
	}
}

// EffectiveLegacyMode returns the resolved legacy permission mode when explicitly chosen or configured,
// and empty when the capability fell through to launcher default.
func (r ResolvedLaunchWire) EffectiveLegacyMode() string {
	if r.Sources.Capability == "launcher_default" {
		return ""
	}
	return r.LegacyMode
}

// ConfiguredLegacyMode returns the legacy permission mode when it came from a preset, space default, or model config
// (neither caller-explicit nor launcher default).
func (r ResolvedLaunchWire) ConfiguredLegacyMode() string {
	if r.ConfiguredMode != "" {
		return r.ConfiguredMode
	}
	if r.Sources.Capability == "explicit" || r.Sources.Capability == "launcher_default" {
		return ""
	}
	return r.LegacyMode
}

// ExecSpec projects r onto the four-dimensional proto.ExecutionSpec sent on the wire.
func (r ResolvedLaunchWire) ExecSpec() proto.ExecutionSpec {
	wireModel := r.WireModel
	if r.Sources.Model == "launcher_default" {
		wireModel = ""
	}
	return proto.ExecutionSpec{
		Runtime: r.Runtime,
		Channel: r.Channel,
		Model:   wireModel,
		Effort:  r.WireEffort,
	}
}

// DefaultsInput converts a persisted ResolvedLaunchWire into a LaunchDefaultsInput layer for child launches.
func (r ResolvedLaunchWire) DefaultsInput() LaunchDefaultsInput {
	return LaunchDefaultsInput{
		Machine:    string(r.Machine),
		Workdir:    r.Workdir,
		Host:       r.Host,
		Runtime:    r.Runtime,
		Channel:    r.Channel,
		Launcher:   r.LegacyLauncher,
		Model:      r.Model,
		Effort:     r.Effort,
		Speed:      r.Speed,
		Capability: r.Capability,
	}
}

// SameExplicitChoices reports whether r and other agree on every dimension explicitly requested by the caller.
func (r ResolvedLaunchWire) SameExplicitChoices(other ResolvedLaunchWire) bool {
	sameLegacy := r.LegacyLauncher != "" && r.LegacyLauncher == other.LegacyLauncher
	if r.Sources.Runtime == "explicit" && r.Runtime != other.Runtime && !(sameLegacy && (r.Runtime == "unknown" || other.Runtime == "unknown")) {
		return false
	}
	standIn := r.Runtime == other.Runtime && slices.ContainsFunc(other.Notices, func(n LaunchNoticeWire) bool {
		return n.Kind == LaunchNoticeLauncherSwapped && n.Original != "" && n.Original == r.LegacyLauncher
	})
	if r.Sources.Channel == "explicit" && r.Channel != other.Channel && !standIn && !(sameLegacy && (r.Runtime == "unknown" || other.Runtime == "unknown")) {
		return false
	}
	if r.Sources.Model == "explicit" && r.Model != other.Model {
		return false
	}
	if r.Sources.Effort == "explicit" && r.Effort != other.Effort {
		return false
	}
	if r.Sources.Speed == "explicit" && r.Speed != other.Speed {
		return false
	}
	return true
}

// ApplyToParams writes r onto node session.start params (exec turn + legacy compat fields)
// and returns the effective legacy launcher name for fingerprint stamping.
func (r ResolvedLaunchWire) ApplyToParams(params map[string]any, modeSupported bool) string {
	if resume, _ := params["resume_session_id"].(string); resume != "" {
		if r.Runtime != "" {
			params["exec"] = proto.ExecTurn{Spec: r.ExecSpec()}
		}
		return ""
	}
	params["launch"] = "engine"
	delete(params, "tier")
	launcher := cmp.Or(r.LegacyLauncher, r.Runtime)
	if launcher == "unknown" {
		launcher = r.LegacyLauncher
	}
	if launcher != "" {
		params["launcher"] = launcher
	}
	if r.WireModel != "" && r.Sources.Model != "launcher_default" {
		params["model"] = r.WireModel
		params["explicit_model"] = r.WireModel // single legacy-node explicit_model emission point
	} else {
		delete(params, "model")
		delete(params, "explicit_model")
	}
	if r.WireEffort != "" && !r.Folded {
		params["effort"] = r.WireEffort
	} else {
		delete(params, "effort")
	}
	if proto.FasterSpeed(r.Speed) {
		params["speed"] = r.Speed
	} else {
		delete(params, "speed")
	}
	if r.LegacyMode != "" && r.Sources.Capability != "launcher_default" && modeSupported {
		if _, set := params["permission_mode"]; !set {
			params["permission_mode"] = r.LegacyMode
		}
	}
	if r.Workdir != "" {
		if _, set := params["cwd"]; !set {
			params["cwd"] = r.Workdir
		}
	}
	if r.Host == "companion" {
		params["host"] = proto.HostAgy
	} else if r.Host == "herdr" || r.Host == "orca" || r.Host == "tern" || r.Host == "paseo" {
		params["host"] = r.Host
	}
	if r.Runtime != "" && r.Runtime != "unknown" {
		params["exec"] = proto.ExecTurn{Spec: r.ExecSpec()}
	}
	delete(params, "runtime")
	return launcher
}

// LaunchFormattedText is a localized text rendering produced by launchadapt for receipts or refusal lists.
type LaunchFormattedText struct {
	Text string `json:"text,omitempty"`
}

// LaunchRefusalError carries a structured launch failure code alongside its localized user-facing message.
type LaunchRefusalError struct {
	Code    LaunchFailureCode `json:"code"`
	Message string            `json:"message"`
	Cause   error             `json:"-"`
}

func (e *LaunchRefusalError) Error() string { return e.Message }
func (e *LaunchRefusalError) Unwrap() error { return e.Cause }

// LaunchReadonlyErrorWire carries the structured payload for a readonly_unsupported RPC refusal.
type LaunchReadonlyErrorWire struct {
	Launcher  string `json:"launcher"`
	Launchers string `json:"launchers"`
	Delivered string `json:"delivered"`
	Message   string `json:"message"`
}

// LaunchSwapNoteInput describes a non-blocking launcher swap notice formatted by launchadapt.
type LaunchSwapNoteInput struct {
	Kind    LaunchSwapNoteKind `json:"kind"`
	Text    string             `json:"text,omitempty"`
	Machine string             `json:"machine,omitempty"`
	From    string             `json:"from,omitempty"`
	To      string             `json:"to,omitempty"`
	Model   string             `json:"model,omitempty"`
	Lang    string             `json:"lang,omitempty"`
}

// LaunchFailureContext provides caller context for formatting a launch.Fail into a wire/RPC error.
type LaunchFailureContext struct {
	Lang              string   `json:"lang,omitempty"`
	Asked             string   `json:"asked,omitempty"`
	RawModel          string   `json:"raw_model,omitempty"`
	AgentLabel        string   `json:"agent_label,omitempty"`
	ReadonlyLaunchers []string `json:"readonly_launchers,omitempty"`
}

// LaunchPairCatalogInput carries one machine's hydrated (runtime, channel) supply into launchadapt.
type LaunchPairCatalogInput struct {
	Machine string              `json:"machine"`
	Runtime string              `json:"runtime"`
	Channel string              `json:"channel"`
	Known   bool                `json:"known,omitempty"`
	Supply  proto.ChannelSupply `json:"supply"`
}

// LaunchMachineFlagInput carries a per-machine channel or pair health flag into launchadapt.
type LaunchMachineFlagInput struct {
	Machine string `json:"machine"`
	Runtime string `json:"runtime,omitempty"`
	Channel string `json:"channel"`
}

// LaunchFactsSnapshot carries all hub-gathered execution declarations and health facts into launchadapt.
type LaunchFactsSnapshot struct {
	Runtimes                  []proto.RuntimeCapability `json:"runtimes,omitempty"`
	Channels                  []proto.ChannelSupply     `json:"channels,omitempty"`
	Aliases                   []proto.LauncherAlias     `json:"aliases,omitempty"`
	Machines                  []proto.MachineReadiness  `json:"machines,omitempty"`
	NotLoggedIn               []LaunchMachineFlagInput  `json:"not_logged_in,omitempty"`
	Unhealthy                 []LaunchMachineFlagInput  `json:"unhealthy,omitempty"`
	ReadonlyUnsupported       map[string][]string       `json:"readonly_unsupported,omitempty"`
	PairCatalogs              []LaunchPairCatalogInput  `json:"pair_catalogs,omitempty"`
	Preset                    *LaunchPresetInput        `json:"preset,omitempty"`
	SpaceDefaults             LaunchDefaultsInput       `json:"space_defaults"`
	ModelDefaults             LaunchDefaultsInput       `json:"model_defaults"`
	Caller                    LaunchCallerInput         `json:"caller"`
	EffectiveHost             string                    `json:"effective_host,omitempty"`
	DeferNoModeExplicitEffort bool                      `json:"defer_no_mode_explicit_effort,omitempty"`
}

// LaunchResolveInput carries everything launchadapt.ResolveDraft needs to run launch.Resolve and wire the result.
type LaunchResolveInput struct {
	Draft      LaunchDraftInput      `json:"draft"`
	Facts      LaunchFactsSnapshot   `json:"facts"`
	SwapNotes  []LaunchSwapNoteInput `json:"swap_notes,omitempty"`
	PresetPerm string                `json:"preset_perm,omitempty"`
}

// UnknownAliasHint carries a single requested alias and its pre-resolved runtime hint for unknown-machine synthesis.
type UnknownAliasHint struct {
	Name    string `json:"name"`
	Runtime string `json:"runtime,omitempty"`
}

// UnknownTargetPatch holds channels, runtimes, and aliases synthesized for an unreadable machine.
type UnknownTargetPatch struct {
	Runtimes []proto.RuntimeCapability `json:"runtimes,omitempty"`
	Channels []proto.ChannelSupply     `json:"channels,omitempty"`
	Aliases  []proto.LauncherAlias     `json:"aliases,omitempty"`
}

// LiveLauncherInput carries one discovered launcher and its resolved runtime/channel/kind into launchadapt.
type LiveLauncherInput struct {
	Name    string            `json:"name"`
	Runtime string            `json:"runtime"`
	Channel string            `json:"channel"`
	Kind    proto.ChannelKind `json:"kind"`
	Model   string            `json:"model,omitempty"`
	Managed bool              `json:"managed,omitempty"`
}

// PresetMergeInput carries a picked tier candidate and caller overrides for launchadapt.BuildPresetInput.
type PresetMergeInput struct {
	Name, Description, Launcher, Model, Effort, Speed, PermissionMode, Host string
	CallerModel                                                             string
	IgnorePermission                                                        bool
}

// LaunchModelDefaultsAdjustInput carries model-default pruning rules for launchadapt.AdjustModelDefaults.
type LaunchModelDefaultsAdjustInput struct {
	SelectedLauncher, SelectedModel, DraftLauncher, DraftEffort, DraftHost, DefaultEngineHost string
	OmpIsNative, LauncherDefaultEffort                                                        bool
	ModelDefaults                                                                             LaunchDefaultsInput
}
