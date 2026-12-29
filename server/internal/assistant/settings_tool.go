package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/instprep"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/missingreply"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/reportline"
	"github.com/nwverse/persona/server/internal/assistant/rulebooks"
	"github.com/nwverse/persona/server/internal/assistant/settingcard"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/dispatchcatalog"
	"github.com/nwverse/persona/server/internal/assistant/settings/doneclose"
	"github.com/nwverse/persona/server/internal/assistant/settings/idlecompact"
	"github.com/nwverse/persona/server/internal/assistant/settings/processpolicy"
	"github.com/nwverse/persona/server/internal/assistant/settings/prvalidation"
	"github.com/nwverse/persona/server/internal/assistant/spacereview"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementshttp"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/assistant/webfonts"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

// persona_settings routes reads and changes to their owner. Manager writes use an approval card
// or an audited reversible change. The hub's settings app handles its own approvals.

// personaSettingsInput is the complete built-in call, shared by direct and exact-batch execution.
// It is the contract wire shape aliased so existing call sites keep their field literals.
type personaSettingsInput = settings.ToolInput

// ownSetting is one of the assistant's own settings persona_settings offers.
type ownSetting struct {
	Setting
	catalogValue func(Settings) string
	get          func(ctx context.Context) (string, error)
	set          func(ctx context.Context, v json.RawMessage) (*ownChange, error)
	// cardTitle localizes a dynamic setting's title (direction.<id>.prompt); static keys use settings.CardTitleKey instead.
	cardTitle func(l i18n.Lang) string
	// toolName is the managed wrapper's card name; empty is persona_settings.
	toolName string
	// change is a setting's other actions (a list's add and remove: tasks.trust), in place of set.
	change func(ctx context.Context, action string, v json.RawMessage) (*ownChange, error)
}

// ownChange is a change waiting for the phone: what the card says and how it is made (none: nothing to change).
type ownChange struct {
	// Batch edits only describe changes to a private snapshot. They never call apply.
	batchProfile *reversibleSetting
	batchEdit    func(context.Context, *Settings, settings.ProfileEdit) (func(context.Context), error)
	stage        func(*settings.BatchRows) error
	summary      string                   // for the assistant: the change made nothing to do
	cardText     func(l i18n.Lang) string // what the card says, in the user's language
	apply        func(ctx context.Context) (string, error)
	// Exact batches advance the captured revision once per preceding modelProfileWrite.
	// An external write still conflicts.
	revision          *int64
	modelProfileWrite bool
	profileAfter      map[string]models.ModelProfile
	// Rebuilding an apply that checks its own approved revision would hide a conflict.
	applyChecksProposal bool
	// reversible is present only on the audited, exactly restorable settings. Its raw before-image distinguishes an
	// unset pointer from an explicitly saved default; applyAutomatic checks it again under the settings write lock.
	reversible    *reversibleSetting
	layoutRestore json.RawMessage
	// decisionClass optionally overrides proto.SettingDecisionClass when a setting's decision class depends on its
	// payload (e.g. standing authorizations adding an outward message or spending grant).
	decisionClass proto.DecisionClass
	// preview carries the full, non-sensitive before/after values for line-level diff preview and full-content
	// inspection on approval cards. Sensitive settings leave preview nil or set redacted: true.
	preview  *settingChangePreview
	cardDiff func(i18n.Lang) *settings.CardDiff
	// proposalDigest is an exact SHA-256 fingerprint of the complete before/after state captured when the card
	// was prepared, so concurrent edits beyond clipped summary text cannot slip past stale-write checks.
	proposalDigest string
}

// settingChangePreview holds the complete before/after representation for a non-sensitive setting approval card.
type settingChangePreview struct {
	before   string
	after    string
	note     string
	redacted bool
	details  json.RawMessage
}

// mainChat is the main conversation and the computer it is routed to, as the settings name them.
func (s *Service) mainChat(ctx context.Context) (machine, session string) {
	cfg := s.settings(ctx)
	return cfg.mainRouteMachine(), cfg.Main
}

// zoneName is the user's time zone by the settings' name ("" while it is not known).
func (s *Service) zoneName(ctx context.Context) string { return s.settings(ctx).Timezone }

// dashboardsSetting: the owner turned Dashboards on (Settings › Assistant, `dashboards`; off until then).
func (s *Service) dashboardsSetting(ctx context.Context) bool {
	on := s.settings(ctx).Dashboards
	return on != nil && *on
}

func (s *Service) timelineHighlightsEnabled(ctx context.Context) bool {
	v, _ := s.settingsLastGood(ctx)
	return v.on(featurechannel.FeatureTimelineHighlights())
}

// timelineImportancePurposeModel is the model the timeline's importance judge runs on (its purpose's).
func (s *Service) timelineImportancePurposeModel() *ai.Client {
	return s.models().PurposeModel(models.PurposeTimelineImportance)
}

// timelineImportanceFingerprint is the timeline importance purpose's model fingerprint (judgments are cached by it).
func (s *Service) timelineImportanceFingerprint(ctx context.Context) (string, error) {
	return s.models().ModelFingerprint(ctx, models.PurposeTimelineImportance)
}

func settingProposalDigest(key, action, before, after string) string {
	return settings.ProposalDigest(key, action, before, after)
}

func (c *ownChange) effectiveDigest(key, action, cardText string) string {
	if c == nil {
		return ""
	}
	if c.preview != nil {
		return settings.EffectiveProposalDigest(key, action, c.proposalDigest, true, c.preview.before, c.preview.after, cardText)
	}
	return settings.EffectiveProposalDigest(key, action, c.proposalDigest, false, "", "", cardText)
}

func isSensitiveSettingKey(key string) bool { return settings.SensitiveKey(key) }

func (c *ownChange) approvalPreview(l i18n.Lang, title, footer string, sensitive bool) *settings.Preview {
	if sensitive {
		return nil
	}
	var before, after, note string
	var details json.RawMessage
	if c.preview != nil {
		before, after, note, details = c.preview.before, c.preview.after, c.preview.note, c.preview.details
	}
	var diff *settings.CardDiff
	if c.cardDiff != nil {
		diff = c.cardDiff(l)
	}
	return settings.BuildApprovalPreview(l, title, footer, false, c.preview != nil, before, after, note, details, diff)
}

const autoApproveReversibleSettingsKey = settings.AutoApproveReversibleSettingsKey

func reversibleSettingAutoApproved(key string) bool {
	return settings.ReversibleSettingAutoApproved(key)
}

type reversibleSetting struct {
	menu        *settings.MenuIntent
	before      json.RawMessage
	after       json.RawMessage
	checkRaw    json.RawMessage
	current     func(Settings) json.RawMessage
	assign      func(*Settings) error
	applied     string
	customSave  func(context.Context) (string, error)
	afterSave   func(context.Context)
	toolName    string
	operation   string
	restoreTool string
	restoreArgs json.RawMessage
}

func (s *Service) settingsReversible(ctx context.Context, beforeVal, afterVal any, current func(Settings) any, assign func(*Settings) error, applied string, afterSave func(context.Context)) *reversibleSetting {
	saved := s.settings(ctx)
	return &reversibleSetting{
		before:    reversibleSettingJSON(beforeVal),
		after:     reversibleSettingJSON(afterVal),
		checkRaw:  reversibleSettingJSON(current(saved)),
		current:   func(v Settings) json.RawMessage { return reversibleSettingJSON(current(v)) },
		assign:    assign,
		applied:   applied,
		afterSave: afterSave,
	}
}

func reversibleSettingJSON(v any) json.RawMessage { return settings.SettingJSON(v) }

func (s *Service) updatePreparedSetting(ctx context.Context, assign func(*Settings) error) error {
	_, err := s.updateSettings(ctx, assign)
	return err
}

func (s *Service) preparedOwnChange(ctx context.Context, prepared settings.PreparedChange[Settings]) *ownChange {
	apply := prepared.ApplyFunc()
	if apply == nil {
		return &ownChange{summary: prepared.Summary()}
	}
	r := prepared.ReversibleImage()
	var reversible *reversibleSetting
	if r.HasRaw() {
		rawCurrent := r.RawCurrent()
		reversible = &reversibleSetting{
			before: r.RawBefore(), after: r.RawAfter(), checkRaw: r.RawCheck(),
			current: func(v Settings) json.RawMessage { return rawCurrent(v) },
			assign:  r.Assign(), applied: r.Applied(), customSave: r.CustomSave(), afterSave: r.AfterSave(),
		}
	} else {
		reversible = s.settingsReversible(ctx, r.Before(), r.After(),
			r.Current(), r.Assign(), r.Applied(), r.AfterSave())
		reversible.customSave = r.CustomSave()
	}
	if restoreArgs := r.RestoreArgs(); len(restoreArgs) > 0 {
		reversible.restoreArgs = restoreArgs
	}
	return &ownChange{cardText: prepared.CardText(), apply: apply, reversible: reversible,
		applyChecksProposal: prepared.ApplyChecksProposal(), layoutRestore: prepared.LayoutRestore(), stage: prepared.StageFunc()}
}

// card is what the approval card says in l.
func (c *ownChange) card(l i18n.Lang) string {
	if c.cardText != nil {
		return c.cardText(l)
	}
	return c.summary
}

func (s *Service) ownSettings(ctx context.Context) []ownSetting {
	values := moduleValues(s, ctx)
	return slices.DeleteFunc(s.allOwnSettings(ctx), func(o ownSetting) bool {
		return values.Hidden(ctx, o.Key)
	})
}

func moduleValues(service *Service, ctx context.Context) settings.ModuleValues {
	return settings.NewModuleValues(service.moduleKernel(ctx), weeklySettings{service.weeklyReviews()}, settingsHost{service, service})
}

func (s *Service) moduleSettingGet(key string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) { return moduleValues(s, ctx).Get(ctx, key) }
}

func bindModuleSetting(service *Service, ctx context.Context, key string) ownSetting {
	return ownSetting{Setting: settings.EntryFor(service.moduleKernel(ctx), key, []string{"get", "set"}), cardTitle: settings.CardTitleFunc(service.moduleKernel(ctx), key), get: service.moduleSettingGet(key),
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			proposal, summary, err := moduleValues(service, ctx).Prepare(ctx, key, raw)
			if err != nil {
				return nil, err
			}
			if proposal == nil {
				return &ownChange{summary: summary}, nil
			}
			before, after := proposal.Images()
			oldView, newView := proposal.Preview()
			change := &ownChange{cardText: proposal.CardText, apply: proposal.Apply,
				preview:        &settingChangePreview{before: oldView, after: newView},
				proposalDigest: settingProposalDigest(key, "set", string(before), string(after))}
			if proposal.ChecksRevision() {
				change.applyChecksProposal = true
				change.reversible = &reversibleSetting{before: before, after: after, customSave: proposal.Apply}
			} else if reversibleSettingAutoApproved(key) || settings.InternalFleetAutoApproved(key) {
				change.reversible = &reversibleSetting{before: before, after: after, applied: proposal.AppliedText(),
					current: func(profile Settings) json.RawMessage { return reversibleSettingJSON(moduleStored(profile, key)) },
					assign:  func(profile *Settings) error { return proposal.Assign(moduleField(profile, key)) }}
			}
			return change, nil
		}}
}

func (s *Service) setModuleSwitch(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	host := settingsHost{s, s}
	replacement, summary, err := s.moduleChanges.PrepareSwitch(ctx, host, raw)
	if err != nil {
		return nil, err
	}
	if replacement == nil {
		return &ownChange{summary: summary}, nil
	}
	before, after := replacement.ApprovalImages()
	details, _ := json.Marshal(map[string]json.RawMessage{"before": before, "after": after})
	return &ownChange{
		applyChecksProposal: true, cardText: replacement.CardText, cardDiff: replacement.CardDiff,
		preview:        &settingChangePreview{details: details},
		proposalDigest: settingProposalDigest(modulesKey, "set", string(before), string(after)),
		apply: func(ctx context.Context) (string, error) {
			return s.moduleChanges.ApplySwitch(ctx, host, *replacement)
		},
	}, nil
}

func (s *Service) layoutSetting() uiplacementshttp.Setting {
	return uiplacementshttp.NewBackgroundLinkedSetting(s.managerIdentity(), s.hello, s.uiPlacementsStore, s.publishPlacements, s.settingsChanged).WithBots(s.listsBot)
}

func (s *Service) allOwnSettings(ctx context.Context) []ownSetting {
	getSet := []string{"get", "set"}
	communicationSetting := ownSetting{Setting: settings.ManagerEntry(agentCommunicationKey, getSet),
		get: func(ctx context.Context) (string, error) {
			v, err := s.agentCommunicationEnabled(ctx)
			return fmt.Sprint(v), err
		}, set: s.setAgentCommunication}
	own := []ownSetting{
		{Setting: settings.ManagerEntry(outboundPrivacyKey, getSet),
			get: s.outboundPrivacyMode, set: s.setOutboundPrivacy,
			cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-outbound.privacy_title") }},
		{Setting: settings.ManagerEntry(outboundIdentityKey, getSet),
			get: s.outboundIdentity, set: s.setOutboundIdentity},
		{Setting: settings.ManagerEntry(outboundVoiceGateKey, getSet),
			get: func(ctx context.Context) (string, error) { return string(outboundVoiceGateMode(s, ctx)), nil },
			set: s.setOutboundVoiceGate},
		{Setting: settings.ManagerEntry(outboundComposeModeKey, getSet),
			get: func(ctx context.Context) (string, error) { return outboundComposeMode(s, ctx).String(), nil },
			set: s.setOutboundComposeMode},
		{Setting: settings.ManagerEntry(outboundDocBriefModeKey, getSet),
			get: func(ctx context.Context) (string, error) { return outboundDocBriefMode(s, ctx).String(), nil },
			set: s.setOutboundDocBriefMode},
		s.hiddenDirSetting(),
		s.blockedHerdrSessionsSetting(),
		{Setting: settings.ManagerEntry(settings.HideDispatchedAgentsKey, getSet), get: settings.HideDispatchedAgentsGet(s.agentPrefs), set: settings.HideDispatchedAgentsSet(s.agentPrefs, adaptSettingsChange)},
		{Setting: settings.ManagerEntry(modulesKey, getSet),
			get: func(ctx context.Context) (string, error) { return s.moduleChanges.JSON(ctx, s.store()) }, set: s.setModuleSwitch},
		{Setting: settings.ManagerEntry(standingAuthorizationsKey, getSet),
			get: s.getStandingAuthorizations, set: s.setStandingAuthorizations},
		{Setting: settings.ManagerEntry("assistant.notes", getSet),
			get: func(ctx context.Context) (string, error) { return orNone(s.notes(ctx)), nil },
			set: s.setNotes},
		s.offByDefaultBoolSetting("assistant.switch_reference_handoff", "assistant-settings_tool.change_switch_reference_handoff", getSet, func(v *Settings) **bool { return &v.SwitchReferenceHandoff }),
		s.offByDefaultBoolSetting("assistant.wait_until", "assistant-settings_tool.change_wait_until", getSet,
			func(v *Settings) **bool { return &v.WaitUntil }),
		s.offByDefaultBoolSetting(settings.LarkxGuestFullSessionUnrestrictedKey, settings.LarkxGuestFullSessionUnrestrictedChangeKey, getSet, func(v *Settings) **bool { return &v.LarkxGuestFullSessionUnrestricted }),
		s.offByDefaultBoolSetting(dispatchcatalog.UsageTaskOutcomesKey, "assistant-settings_tool.change_usage_task_outcomes", getSet, func(v *Settings) **bool { return &v.UsageTaskOutcomes }),
		s.offByDefaultBoolSetting(settings.AgentNotesDispatchKey, "assistant-settings_tool.change_agent_notes_dispatch", getSet,
			func(v *Settings) **bool { return &v.AgentNotesDispatch }),
		{Setting: settings.ManagerEntry(settings.AgentNotesDispatchBytesKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.settings(ctx).NotesBudget()), nil },
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				return s.setIntSetting(ctx, raw, settings.ValidAgentNotesDispatchBytes,
					"assistant-settings_tool.bad_agent_notes_dispatch_bytes", s.settings(ctx).NotesBudget(), true,
					"assistant-settings_tool.unchanged_agent_notes_dispatch_bytes", "assistant-settings_tool.change_agent_notes_dispatch_bytes", false,
					func(v *Settings) **int { return &v.AgentNotesDispatchBytes }, "assistant-settings_tool.saved_agent_notes_dispatch_bytes")
			}},
		s.offByDefaultBoolSetting(settings.AgentBackgroundSearchKey, "assistant-settings_tool.change_agent_background_search", getSet,
			func(v *Settings) **bool { return &v.AgentBackgroundSearch }),
		s.offByDefaultBoolSetting(settings.AgentMemorySearchKey, "assistant-settings_tool.change_agent_memory_search", getSet,
			func(v *Settings) **bool { return &v.AgentMemorySearch }),
		s.offByDefaultBoolSetting(spacereview.SettingKey, "assistant-settings_tool.change_space_local_review", getSet,
			func(v *Settings) **bool { return &v.SpaceLocalReview }),
		s.promptSlimSetting(settings.PromptRuntimeSlimKey, "assistant-settings_tool.change_prompt_runtime_slim", getSet,
			func(v *Settings) **bool { return &v.PromptRuntimeSlim }, true),
		{Setting: settings.ManagerEntry(settings.ExtensionInstructionsModeKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return instprep.NormalizeExtensionInstructionsMode(s.settings(ctx).ExtensionInstructionsMode), nil
			},
			set: s.setExtensionInstructionsMode},
		s.compactSetting(settings.CompactInstructionsModeKey, func(c prompts.CompactInstructionsConfig) string { return c.Mode }),
		s.compactSetting(settings.CompactInstructionsCustomKey, func(c prompts.CompactInstructionsConfig) string { return c.Custom }),
		s.offByDefaultBoolSetting("assistant.conversation_topics_context", "assistant-settings_tool.change_conversation_topics_context", getSet,
			func(v *Settings) **bool { return &v.ConversationTopicsContext }),
		s.offByDefaultBoolSetting("assistant.conversation_topics_auto", "assistant-settings_tool.change_conversation_topics_auto", getSet,
			func(v *Settings) **bool { return &v.ConversationTopicsAuto }),
		{Setting: settings.ManagerEntry("assistant.main_tasks_quiet", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainTasksQuiet(ctx)), nil },
			set: s.setMainTasksQuiet},
		{Setting: settings.ManagerEntry(daemonalert.SettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return daemonalert.FormatTargets(s.settings(ctx).DaemonAlertTargets), nil
			},
			set: s.setDaemonAlertTargets},
		{Setting: settings.ManagerEntry("assistant.promise_check", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.promiseCheckEnabled(ctx)), nil },
			set: s.setPromiseCheck},
		{Setting: settings.ManagerEntry("assistant.approval_mirror_main", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.approvalMirrorMain(ctx)), nil },
			set: s.setApprovalMirrorMain},
		s.offByDefaultBoolSetting(approvalPlainExplainKey, "assistant-settings_tool.change_approval_plain_explain", getSet,
			func(v *Settings) **bool { return &v.ApprovalPlainExplain }),
		s.offByDefaultBoolSetting("assistant.cross_space_borrow_enabled", "assistant-settings_tool.change_cross_space_borrow", getSet,
			func(v *Settings) **bool { return &v.CrossSpaceBorrow }),
		s.offByDefaultBoolSetting(settings.RequireOwnerAcceptanceKey, "assistant-settings_tool.change_require_owner_acceptance", getSet, func(v *Settings) **bool { return &v.RequireOwnerAcceptance }),
		sidebarDerivedNavSetting(s, getSet),
		// New key is absent from autonomy's autonomousOn map, so offByDefault stays off even under autonomous.
		s.offByDefaultBoolSetting(settings.VisualEvidenceAnyPathKey, "assistant-settings_tool.change_visual_evidence_any_path", getSet,
			func(v *Settings) **bool { return &v.VisualEvidenceAnyPath }),
		s.promptSlimSetting(settings.PromptWorkerSlimKey, "assistant-settings_tool.change_prompt_worker_slim", getSet,
			func(v *Settings) **bool { return &v.PromptWorkerSlim }, false),
		s.promptDirectSetting(getSet),
		{Setting: settings.ManagerEntry("assistant.start_requested_tasks", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.startRequestedTasks(ctx)), nil },
			set: s.setStartRequestedTasks},
		{Setting: settings.ManagerEntry("assistant.supervised_tasks_quiet_unread", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.supervisedTasksQuietUnread(ctx)), nil },
			set: s.setSupervisedTasksQuietUnread},
		{Setting: settings.ManagerEntry("assistant.idle_auto_compact", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).IdleCompact.On(idlecompact.OnKey)), nil
			},
			set: s.setIdleAutoCompact},
		{Setting: settings.ManagerEntry("assistant."+idlecompact.MainLeadsOnlyKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).IdleCompact.On(idlecompact.MainLeadsOnlyKey)), nil
			},
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
					return nil, errors.New("value must be true or false")
				}
				return s.setIdleCompactSwitch(ctx, raw, idlecompact.MainLeadsOnlyKey, "assistant."+idlecompact.MainLeadsOnlyKey+" is unchanged", "assistant."+idlecompact.MainLeadsOnlyKey+" is %v.")
			}},
		s.autoFreshSegmentSetting(getSet),
		s.idleCompactNumber(idlecompact.MinutesKey, getSet),
		s.idleCompactNumber(idlecompact.TokensKey, getSet),
		{Setting: settings.ManagerEntry("assistant.main_auto_compact_tokens", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).MainCompact.Tokens()), nil
			},
			set: s.setMainAutoCompactTokens},
		{Setting: settings.ManagerEntry("assistant.main_auto_compact_turn_end", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).MainCompact.TurnEnd()), nil
			},
			set: s.setMainAutoCompactTurnEnd},
		{Setting: settings.ManagerEntry("assistant.agy_idle_auto_compact", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).IdleCompact.On(idlecompact.AgyOnKey)), nil
			},
			set: s.setAgyIdleAutoCompact},
		s.idleCompactNumber(idlecompact.AgyMinutesKey, getSet),
		s.idleCompactNumber(idlecompact.AgyTokensKey, getSet),
		s.idleCompactNumber(idlecompact.ReleaseKey, getSet),
		{Setting: settings.ManagerEntry(readonlyModeKey, getSet),
			get: func(ctx context.Context) (string, error) { return readonlyModeOf(s.settings(ctx)), nil },
			set: s.setReadonlyMode},
		{Setting: settings.ManagerEntry(settings.PermissionTierKey, getSet),
			get: func(ctx context.Context) (string, error) { return permissionTierOf(s.settings(ctx)), nil },
			set: s.setPermissionTier},
		{Setting: settings.ManagerEntry(orchestrationPolicyKey, getSet),
			get: func(ctx context.Context) (string, error) { return orchestrationPolicyOf(s.settings(ctx)), nil },
			set: s.setOrchestrationPolicy},
		{Setting: settings.ManagerEntry(settings.CapabilityPinningKey, getSet), set: s.setCapabilityPinning,
			cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-capabilities.pinning_title") },
			get: func(ctx context.Context) (string, error) {
				p, err := s.fleet.telemetry.Pinning(ctx)
				return string(reversibleSettingJSON(p)), err
			}},
		{Setting: settings.ManagerEntry(settings.CapabilityUsageKey, []string{"get"}), get: func(ctx context.Context) (string, error) {
			return s.fleet.telemetry.WeeklyUsageForSettings(ctx, func() tooltelemetry.Catalog { return s.capabilityCatalog(ctx) }, s.capabilitySensitivity)
		}},
		{Setting: settings.ManagerEntry(settings.ToolSurfaceKey, getSet), get: func(ctx context.Context) (string, error) {
			return string(reversibleSettingJSON(s.ToolSurfaceStatus(ctx))), nil
		}, set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			return adaptSettingsChange(toolscope.SetToolSurface(ctx, raw, s))
		}, cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-capabilities.tool_surface_title") }},
		s.supervisionPromptSetting(leaderAcceptancePromptKey, "Lead acceptance guidance",
			"how direction leads divide verification work; acceptance and delivery requirements still apply",
			"assistant-settings_tool.effect_leader_acceptance_prompt", getSet,
			func(v *Settings) *string { return &v.LeaderAcceptancePrompt }),
		s.supervisionPromptSetting(autoReviewFocusPromptKey, "Automatic code review focus",
			"what automatic code reviewers should pay extra attention to when reviewing the task's changes",
			"assistant-settings_tool.effect_auto_review_focus_prompt", getSet,
			func(v *Settings) *string { return &v.AutoReviewFocusPrompt }),
		{Setting: settings.ManagerEntry(maxReworkRoundsKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.maxReworkRounds(ctx)), nil },
			set: s.setMaxReworkRounds},
		{Setting: dispatchcatalog.ManagerEntry(dispatchcatalog.DispatchSamplesKey, []string{"get"}), get: func(ctx context.Context) (string, error) { return dc.Samples(ctx, s.store()) }},
		{Setting: dispatchcatalog.ManagerEntry(dispatchcatalog.DispatchModeKey, getSet), get: s.getDispatchMode, set: s.setDispatchMode},
		{Setting: settings.ManagerEntry(settings.ReworkEscalationKey, getSet),
			get: s.getReworkEscalation,
			set: s.setReworkEscalation},
		{Setting: settings.ManagerEntry(settings.TerminalCooldownKey, getSet),
			get: s.getTerminalCooldown,
			set: s.setTerminalCooldown},
		{Setting: settings.ManagerEntry(settings.ReportLinesKey, getSet),
			get: func(ctx context.Context) (string, error) { return reportline.Document(ctx, s.store()) },
			set: func(ctx context.Context, v json.RawMessage) (*ownChange, error) {
				return adaptSettingsChange(reportline.Set(ctx, s.store(), v))
			}},
		{Setting: settings.ManagerEntry(settings.QuotaRoutingKey, getSet), get: s.models().QuotaRoutingDocument, set: s.setQuotaRouting},
		{Setting: settings.ManagerEntry(autopullIdleDirectionsKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(autopullIdleDirectionsOf(s.settings(ctx))), nil
			},
			set: s.setAutopullIdleDirections},
		{Setting: settings.ManagerEntry(autopullReplenishIdleDirectionsKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(autopullReplenishIdleDirectionsOf(s.settings(ctx))), nil
			},
			set: s.setAutopullReplenishIdleDirections},
		{Setting: settings.ManagerEntry(settings.PrioritizeOwnerRequestsKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(prioritizeOwnerRequestsOf(s.settings(ctx))), nil
			},
			set: s.setPrioritizeOwnerRequests},
		{Setting: settings.ManagerEntry("assistant.task_workspace_preference", getSet),
			get: func(ctx context.Context) (string, error) { return s.taskWorkspacePreference(ctx), nil },
			set: s.setTaskWorkspacePreference},
		{Setting: settings.ManagerEntry(settings.AgentReplyWakeKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return settings.FormatAgentReplyWakeDefault(s.settings(ctx).AgentReplyWakeDefault), nil
			},
			set: s.setAgentReplyWakeDefault},
		{Setting: settings.ManagerEntry("assistant.recording_audio_days", getSet),
			get: func(ctx context.Context) (string, error) {
				return minutesDaysLabel(s.lang(ctx), s.recordingAudioDays(ctx)), nil
			},
			set: s.setRecordingAudioDays},
		{Setting: settings.ManagerEntry("assistant.recording_text_days", getSet),
			get: func(ctx context.Context) (string, error) {
				return minutesDaysLabel(s.lang(ctx), s.recordingTextDays(ctx)), nil
			},
			set: s.setRecordingTextDays},
		{Setting: settings.ManagerEntry("assistant.recording_days", getSet),
			get: func(ctx context.Context) (string, error) {
				return minutesDaysLabel(s.lang(ctx), s.recordingAudioDays(ctx)), nil
			},
			set: s.setRecordingAudioDays},
		{Setting: settings.ManagerEntry("assistant.minutes_days", getSet),
			get: func(ctx context.Context) (string, error) {
				return minutesDaysLabel(s.lang(ctx), s.minutesDays(ctx)), nil
			},
			set: s.setMinutesDays},
		{Setting: settings.ManagerEntry("assistant.kb_topics", getSet), set: s.setKBTopics,
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.kbTopics(ctx)), nil }},
		{Setting: settings.ManagerEntry(settings.KBRewritePacingKey, getSet), get: settings.KBRewritePacingGet(s.Store), set: settings.KBRewritePacingSet(s.Store, adaptSettingsChange)},
		{Setting: settings.ManagerEntry("assistant.main_background_folded", getSet), get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainBackgroundFolded(ctx)), nil }, set: s.setMainBackgroundFolded},
		{Setting: settings.ManagerEntry("assistant.fold_routine_relay_replies", getSet), get: func(ctx context.Context) (string, error) {
			return fmt.Sprint(s.settings(ctx).foldRoutineRelayReplies()), nil
		}, set: s.setFoldRoutineRelayReplies},
		s.boolSettingRow("assistant.main_background_holds_turn", "change_main_background_holds_turn", func(v *Settings) **bool { return &v.MainBackgroundHoldsTurn }, "assistant.main_background_holds_turn is %v: background messages into the main conversation wait for the owner's own next message there instead of starting a round."),
		s.boolSettingRow("assistant.main_background_to_notifications", "change_main_background_to_notifications", func(v *Settings) **bool { return &v.MainBackgroundToNotifications }, "assistant.main_background_to_notifications is %v: routine background updates and scheduled conclusions stay in Scheduled tasks and Background activity."),
		{Setting: settings.ManagerEntry("assistant.main_compact_window", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(mainCompactWindowOf(s.settings(ctx))), nil
			},
			set: s.setMainCompactWindow},
		{Setting: settings.ManagerEntry("assistant.recent_task_chats", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.recentTaskChats(ctx)), nil },
			set: s.setRecentTaskChats},
		{Setting: settings.ManagerEntry("assistant.meeting_attendance_default", getSet),
			get: func(ctx context.Context) (string, error) { return s.meetingAttendanceDefault(ctx), nil },
			set: s.setMeetingAttendanceDefault},
		{Setting: settings.ManagerEntry("assistant.meeting_transcription_default", getSet),
			get: s.getMeetingTranscriptionDefault, set: s.setMeetingTranscriptionDefault},
		{Setting: settings.ManagerEntry(settings.DeliveryGateKey, getSet),
			get: func(ctx context.Context) (string, error) { return s.deliveryGate(ctx), nil },
			set: s.setDeliveryGate},
		s.offByDefaultBoolSetting(settings.ExternalDeployVerifiersKey, "assistant-settings_tool.change_external_deploy_verifiers", getSet, func(v *Settings) **bool { return &v.ExternalDeployVerifiers }),
		{Setting: settings.ManagerEntry(settings.DoneNeedsDeliveryKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.doneNeedsDelivery(ctx)), nil },
			set: s.setDoneNeedsDelivery},
		{Setting: settings.ManagerEntry("assistant.review_sample_percent", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.reviewSamplePercent(ctx)), nil },
			set: s.setReviewSamplePercent},
		{Setting: settings.ManagerEntry("assistant.leaders", getSet),
			get: s.getLeaders,
			set: s.setLeaders},
		{Setting: settings.ManagerEntry("assistant.interject_background", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).Process.On(processpolicy.InterjectKey)), nil
			},
			set: s.setProcessSwitch(processpolicy.InterjectKey, "assistant.interject_background is %v from the next message on.")},
		{Setting: settings.ManagerEntry("assistant.claude_interactive", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).Process.On(processpolicy.InteractiveKey)), nil
			},
			set: s.setProcessSwitch(processpolicy.InteractiveKey, "assistant.claude_interactive is %v from each conversation's next start on.")},
		{Setting: settings.ManagerEntry("assistant.tui_submit_confirm", getSet), get: func(ctx context.Context) (string, error) {
			return fmt.Sprint(s.settings(ctx).Process.On(processpolicy.SubmitConfirmKey)), nil
		}, set: s.setProcessSwitch(processpolicy.SubmitConfirmKey, "assistant."+processpolicy.SubmitConfirmKey+" is %v from the next interactive message.")},
		{Setting: settings.ManagerEntry(prvalidation.CatalogRequireDeliveryPRKey, getSet), get: func(ctx context.Context) (string, error) {
			return fmt.Sprint(s.settings(ctx).PRValidation.RequireDeliveryPR()), nil
		}, set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			return adaptSettingsChange(prvalidation.SetRequireDeliveryPR(ctx, raw, s.prValidationHost()))
		}},
		{Setting: settings.ManagerEntry(prvalidation.CatalogPRURLPrefixesKey, getSet), get: func(ctx context.Context) (string, error) {
			return prvalidation.FormatPrefixes(s.settings(ctx).PRValidation.Prefixes()), nil
		}, set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			return adaptSettingsChange(prvalidation.SetPRURLPrefixes(ctx, raw, s.prValidationHost()))
		}},
		{Setting: settings.ManagerEntry("assistant.follow_defaults_across_agents", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.followAcrossAgents(ctx)), nil },
			set: s.setFollowAcrossAgents},
		{Setting: settings.ManagerEntry("assistant.load_all_tools", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.ToolSettings(ctx).LoadsAll()), nil },
			set: s.setLoadAllTools},
		{Setting: settings.ManagerEntry("assistant.tool_folding", getSet), get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.ToolSettings(ctx).Folds()), nil }, set: s.setToolFolding},
		{Setting: settings.ManagerEntry("assistant.tool_folding_sensitive", getSet), get: func(ctx context.Context) (string, error) { return s.ToolSettings(ctx).SensitiveMode(), nil }, set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			return adaptSettingsChange(toolscope.SetToolFoldingSensitive(ctx, raw, s))
		}},
		{Setting: settings.ManagerEntry("assistant.agent_tasks", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agentTasks(ctx)), nil },
			set: s.setAgentTasks},
		{Setting: settings.ManagerEntry("assistant.task_lessons", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.taskLessons(ctx)), nil },
			set: s.setTaskLessons},
		s.offByDefaultBoolSetting("assistant.accept_goal_landing_check", "assistant-settings_tool.change_accept_goal_landing_check", getSet, func(v *Settings) **bool { return &v.AcceptGoalLandingCheck }),
		s.offByDefaultBoolSetting("assistant.accept_unlanded_followup_required", "assistant-settings_tool.change_accept_unlanded_followup_required", getSet, func(v *Settings) **bool { return &v.AcceptUnlandedFollowupRequired }),
		s.offByDefaultBoolSetting("assistant.handoff_requires_structure", "assistant-settings_tool.change_handoff_requires_structure", getSet, func(v *Settings) **bool { return &v.HandoffRequiresStructure }),
		{Setting: settings.ManagerEntry("assistant.memory_dreaming", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.memoryDreamingOn(ctx, s.settings(ctx))), nil
			},
			set: s.setMemoryDreaming},
		s.offByDefaultBoolSetting(settings.MemoryTurnDisplayKey, "assistant-settings_tool.change_memory_turn_display", getSet, func(v *Settings) **bool { return &v.MemoryTurnDisplay }),
		{Setting: settings.ManagerEntry("assistant.close_ended_terminals", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.closeEndedTerminals(ctx)), nil },
			set: s.setCloseEndedTerminals},
		{Setting: settings.ManagerEntry("assistant.agent_card_supervision", getSet),
			get: func(ctx context.Context) (string, error) { return s.agentCardSupervision(ctx), nil },
			set: s.setAgentCardSupervision},
		{Setting: settings.ManagerEntry("assistant.agent_cards_to_owner", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agentCardsToOwner(ctx)), nil },
			set: s.setAgentCardsToOwner},
		{Setting: settings.ManagerEntry("assistant.inbox_signals", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.inboxSignalsOn(ctx)), nil },
			set: s.setInboxSignals},
		{Setting: settings.ManagerEntry("assistant.auto_supervision_mode", getSet),
			get: func(ctx context.Context) (string, error) { return s.supervisionMode(ctx), nil },
			set: s.setAutoSupervisionMode},
		{Setting: settings.ManagerEntry(supervisionTriageSettingKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.supervisionTriageOn(ctx)), nil },
			set: s.setSupervisionTriage},
		s.promptSlimSetting(settings.PromptContextDedupKey, "assistant-settings_tool.change_prompt_context_dedup", getSet,
			func(v *Settings) **bool { return &v.PromptContextDedup }, true),
		s.promptSlimSetting(settings.ScheduleConclusionRelayKey, "assistant-settings_tool.change_schedule_conclusion_relay", getSet,
			func(v *Settings) **bool { return &v.ScheduleConclusionRelay }, false),
		s.promptSlimSetting(settings.ScheduleLauncherFallbackKey, "assistant-settings_tool.change_schedule_launcher_fallback", getSet,
			func(v *Settings) **bool { return &v.ScheduleLauncherFallback }, false),
		{Setting: settings.ManagerEntry("assistant.auto_supervision_messages", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.autoSupervisionOn(ctx)), nil },
			set: s.setAutoSupervisionMessages},
		{Setting: settings.ManagerEntry("inbox.todo_forward.enabled", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.inboxTodoForwardOn(ctx)), nil },
			set: s.setInboxTodoForward},
		{Setting: settings.ManagerEntry("assistant.pr_events_route_to_agent", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.prEventsRouteToAgentOn(ctx)), nil },
			set: s.setPREventsRouteToAgent},
		{Setting: settings.ManagerEntry("assistant.main_supervises_own_tasks", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainSupervisesOwnTasks(ctx)), nil },
			set: s.setMainSupervisesOwnTasks},
		{Setting: settings.ManagerEntry("assistant.supervision_batch_minutes", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(supervisionBatchMinutesOf(s.settings(ctx))), nil
			},
			set: s.setSupervisionBatchMinutes},
		{Setting: settings.ManagerEntry("assistant.question_timeout_minutes", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(questionTimeoutMinutesOf(s.settings(ctx))), nil
			},
			set: s.setQuestionTimeoutMinutes},
		{Setting: settings.ManagerEntry("assistant.park_watch_auto_approve", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(parkWatchAutoApproveOn(s.settings(ctx))), nil
			},
			set: s.setParkWatchAutoApprove},
		{Setting: settings.ManagerEntry("assistant.background_supervisor_keeps_context", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(backgroundKeepsContext(s.settings(ctx))), nil
			},
			set: s.setBackgroundSupervisorKeepsContext},
		{Setting: settings.ManagerEntry("assistant.main_handoff_skips_background", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).MainHandoffSkipsBackground), nil
			},
			set: s.setMainHandoffSkipsBackground},
		{Setting: settings.ManagerEntry("assistant.urgent_relay", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.settings(ctx).UrgentRelay), nil },
			set: s.setUrgentRelay},
		s.offByDefaultBoolSetting("assistant.relay_no_interrupt_owner_turn", "assistant-settings_tool.change_relay_no_interrupt_owner_turn", getSet, func(v *Settings) **bool { return &v.RelayNoInterruptOwnerTurn }),
		{Setting: settings.ManagerEntry(settings.RelayMaxHopsKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.settings(ctx).relayHopLimit()), nil },
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				profile := s.settings(ctx)
				prepared, err := settings.PrepareRelayMaxHops(raw, profile.RelayMaxHops, autonomy.RelayMaxHops(profile.OrchestrationPolicy, relayMaxHops), s.store() != nil,
					func(profile *Settings) *int { return &profile.RelayMaxHops }, s.updatePreparedSetting, s.settingsChanged)
				return s.preparedOwnChange(ctx, prepared), err
			}},
		{Setting: settings.ManagerEntry("assistant.relay_queue_alert_minutes", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(relaypriority.AlertMinutesOf(s.settings(ctx).RelayQueueAlertMinutes)), nil
			},
			set: s.setRelayQueueAlertMinutes},
		{Setting: settings.ManagerEntry("assistant.chat_reply_relay", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(relaypriority.ChatReplyRelayOn(s.settings(ctx).ChatReplyRelay)), nil
			},
			set: s.setChatReplyRelay},
		s.chatReplyMutedChatsSetting(),
		{Setting: settings.ManagerEntry("assistant.launcher", getSet), get: s.getLauncher, set: s.setLauncher},
		{Setting: settings.ManagerEntry("assistant.limit_fallbacks", getSet), get: s.getLimitFallbacks, set: s.setLimitFallbacks},
		{Setting: settings.ManagerEntry("assistant.rulebooks", getSet), get: s.rulebooks().GetRulebooks, set: s.setRulebooks},
		{Setting: settings.ManagerEntry("assistant.factbooks", getSet), get: s.rulebooks().GetFactbooks, set: s.setFactbooks},
		{Setting: settings.ManagerEntry("assistant.machine_fallbacks", getSet), get: s.getMachineFallbacks, set: s.setMachineFallbacks},
		{Setting: settings.ManagerEntry("assistant.machine_fallback_minutes", getSet), get: func(ctx context.Context) (string, error) {
			return fmt.Sprint(machineFallbackMinutesOf(s.settings(ctx))), nil
		},
			set: s.setMachineFallbackMinutes},
		{Setting: settings.ManagerEntry(modelProfileBindingsKey, getSet), get: s.getModelProfileBindings, set: s.setModelProfileBindings},
		{Setting: settings.ManagerEntry("model_profiles.tiers", getSet), get: s.getModelTiers, set: s.setModelTiers},
		{Setting: settings.ManagerEntry(models.DiscoveredOptInKey, getSet), get: s.models().GetDiscoveredOptInSetting,
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				p, err := s.models().PrepareDiscoveredOptInSetting(ctx, raw)
				if err != nil {
					return nil, err
				}
				if p.ApplyFunc() == nil {
					return &ownChange{summary: p.Summary()}, nil
				}
				return &ownChange{cardText: p.CardText, apply: p.ApplyFunc(), cardDiff: p.CardDiff, preview: &settingChangePreview{before: p.PreviewBefore(), after: p.PreviewAfter(), note: p.PreviewNote()}}, nil
			}},
		{Setting: settings.ManagerEntry(settings.LaunchersHiddenKey, []string{"get", "add", "remove"}), get: s.models().GetLaunchersHiddenSetting,
			change: func(ctx context.Context, action string, raw json.RawMessage) (*ownChange, error) {
				p, err := s.models().PrepareLaunchersHiddenSetting(ctx, action, raw)
				if err != nil {
					return nil, err
				}
				if p.ApplyFunc() == nil {
					return &ownChange{summary: p.Summary()}, nil
				}
				return &ownChange{summary: p.Summary(), apply: p.ApplyFunc(), preview: &settingChangePreview{before: p.PreviewBefore(), after: p.PreviewAfter()}}, nil
			}},
		{Setting: settings.ManagerEntry(admissionSettingsKey, getSet), get: s.getAdmission, set: s.setAdmission},
		// Dashboards (#15017, views/pages_tool.go): read only. The owner turns it on in Settings › Assistant; a change here would be a phone card the card ledger counts as a bug.
		{Setting: settings.ManagerEntry(dashboardsSettingKey, []string{"get"}),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.viewsComp().DashboardsOn(ctx)), nil }},
		{Setting: settings.ManagerEntry(todosV2AutoSeenSettingKey, getSet),
			get: func(ctx context.Context) (string, error) { return s.settings(ctx).todosV2AutoSeenMode(), nil },
			set: s.setTodosV2AutoSeen},
		{Setting: settings.ManagerEntry(todosV2PendingReviewSLASettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).todosV2PendingReviewSLAHours()), nil
			},
			set: s.setTodosV2PendingReviewSLAHours},
		{Setting: settings.ManagerEntry(todosV2CanWaitSLASettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).todosV2CanWaitSLAHours()), nil
			},
			set: s.setTodosV2CanWaitSLAHours},
		{Setting: settings.ManagerEntry(todosV2FoldChildrenSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).todosV2FoldChildrenOn()), nil
			},
			set: s.setTodosV2FoldChildren},
		{Setting: settings.ManagerEntry(todosV2QuietHoursSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return s.settings(ctx).todosV2QuietHours(), nil
			},
			set: s.setTodosV2QuietHours},
		{Setting: settings.ManagerEntry(todosV2DigestWindowMinutesSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).todosV2DigestWindowMinutes()), nil
			},
			set: s.setTodosV2DigestWindowMinutes},
		{Setting: settings.ManagerEntry(memoryExtensionStandingSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).memoryExtensionStandingBytes()), nil
			},
			set: s.setMemoryExtensionStandingBytes},
		{Setting: settings.ManagerEntry(memoryEntityNonMainSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.memoryEntityNonMainOn(ctx)), nil
			},
			set: s.setMemoryEntityNonMain},
		{Setting: settings.ManagerEntry(memoryApplicabilitySettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.memoryApplicabilityOn(ctx)), nil
			},
			set: s.setMemoryApplicability},
		{Setting: settings.ManagerEntry(memoryHandoffStandingSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.memoryHandoffStandingOn(ctx)), nil
			},
			set: s.setMemoryHandoffStanding},
		s.trustSetting(),
	}
	for _, key := range settings.ModuleSettingKeys {
		own = append(own, bindModuleSetting(s, ctx, key))
	}
	for _, key := range settings.RegisteredSettingKeys(s.moduleKernel(ctx)) {
		own = append(own, bindModuleSetting(s, ctx, key))
	}
	own = append(own, ownSetting{Setting: settings.ManagerEntry(settings.RecordingDayAudioUploadKey, getSet), get: settings.RecordingDayAudioUploadGet(s.Store), set: settings.RecordingDayAudioUploadSet(s.Store, adaptSettingsChange, s.settingsChanged)}, ownSetting{Setting: settings.ManagerEntry(settings.MemoryDreamLeadersKey, getSet), get: settings.MemoryDreamLeadersGet(s.Store), set: settings.MemoryDreamLeadersSet(s.Store, adaptSettingsChange, s.settingsChanged)})
	for _, key := range settings.MeetingCompanionSettingKeys() {
		own = append(own, ownSetting{Setting: settings.ManagerEntry(key, getSet), get: settings.MeetingCompanionSettingGetOf(key, s.settings, func(v Settings) settings.MeetingCompanionSettings { return v.MeetingCompanionSettings }), set: settings.MeetingCompanionSettingSetBatch(key, s.settings, func(v Settings) settings.MeetingCompanionSettings { return v.MeetingCompanionSettings }, func(v *Settings) *settings.MeetingCompanionSettings { return &v.MeetingCompanionSettings }, func() bool { return s.store() != nil }, s.updateSettings, s.settingsChanged, func(ctx context.Context, sum string, card func(i18n.Lang) string, apply func(context.Context) (string, error), before, after any, cur func(Settings) any, assign func(*Settings) error, applied string, err error) (*ownChange, error) {
			ch, err := adaptSettingsChange(sum, card, apply, err)
			if err == nil && ch != nil && assign != nil {
				ch.reversible = s.settingsReversible(ctx, before, after, cur, assign, applied, nil)
			}
			return ch, err
		})})
	}
	own = append(own, s.inboxRunSettings()...)
	if layout := s.layoutSetting(); layout.UsageAvailable(ctx) {
		own = append(own, ownSetting{Setting: settings.ManagerEntry(settings.UIPlacementsUsageKey, []string{"get"})})
	}
	if layout := s.layoutSetting(); layout.Available(ctx) {
		own = append(own, ownSetting{Setting: settings.ManagerEntry(settings.UIPlacementsKey, []string{"get", "set", "reset"}), get: layout.Get,
			change: func(ctx context.Context, action string, v json.RawMessage) (*ownChange, error) {
				batch, lk := settings.BatchFrom[Settings, storedSettings](ctx), layout.StorageKey(ctx)
				edit, err := layout.PrepareInBatch(ctx, action, v, batch.InitialRaw(lk), batch.CurrentRaw(lk), batch.StagedFold(), batch.LayoutScopes())
				if err != nil || edit == nil {
					return &ownChange{summary: settings.UIPlacementsKey + " is unchanged"}, err
				}
				before, after, undo := edit.Audit()
				return &ownChange{applyChecksProposal: true, cardText: edit.Card, apply: edit.Apply, proposalDigest: edit.Digest(), layoutRestore: undo,
					stage: func(b *settings.BatchRows) error {
						folded, sync := edit.BackgroundFold()
						return batch.StageLayout(b, edit.Publish, edit.ScopeStrings(), sync, func(v *Settings) error { v.MainBackgroundFolded = &folded; return nil }, func(r func(string, json.RawMessage, json.RawMessage) error) error { return edit.Stage(ctx, r) })
					},
					reversible: &reversibleSetting{before: before, after: after, restoreArgs: undo, customSave: edit.Apply}}, nil
			}})
	}
	own = append(own, urgentCallOwnSettings(s)...)
	own = append(own, s.labsOwnSettings()...)
	if s.managerIdentity() == assistantwire.AssistantID {
		own = append(own, s.webFontSetting("sans"), s.webFontSetting("mono"))
	}
	own = append(own, s.staleTodoOwnSettings()...)
	own = append(own, s.idleAutoRotateSettings(getSet)...)
	own = append(own, s.watchStallSettings(getSet)...)
	own = append(own, append([]ownSetting{boolSettingWith(s, settings.EmptyTurnNudgeKey, "assistant-settings_tool.change_empty_turn_nudge", getSet, func(ctx context.Context) bool { return missingreply.EmptyOn(s.settings(ctx).EmptyTurnNudge) }, func(v *Settings) **bool { return &v.EmptyTurnNudge })}, intOwnSettings(s, getSet, missingreply.IntNames, missingreply.CatalogKey, missingreply.Bounds, missingreply.Messages, func(v Settings, _ string) int { return missingreply.EmptyMax(v.EmptyTurnNudgeMaxAttempts) }, func(v *Settings, _ string) **int { return &v.EmptyTurnNudgeMaxAttempts })...)...)
	own = append(own, intOwnSettingsWith(s, getSet, []string{"done_close_minutes"}, doneclose.CatalogKey, doneclose.Bounds, doneclose.Messages,
		func(v Settings, _ string) int { return int(v.Closing.DoneAfter() / time.Minute) }, func(v Settings, _ string) any { return v.Closing.DoneMinutesImage() },
		func(v *Settings, _ string, n int) { v.Closing.SetDoneMinutes(n) })...)
	own = append(own, intOwnSettings(s, getSet, triagepace.IntNames, triagepace.CatalogKey, triagepace.IntRange, triagepace.IntKeys,
		func(v Settings, name string) int { return triagepace.IntValue(v.InboxPaceSettings, name) },
		func(v *Settings, name string) **int { return triagepace.Field(&v.InboxPaceSettings, name) })...) // the Inbox's pacing
	own = append(own, intOwnSettings(s, getSet, settings.BudgetIntNames, settings.BudgetCatalogKey, settings.BudgetIntRange, settings.BudgetIntKeys,
		func(v Settings, name string) int { return settings.BudgetIntValue(v.ToolBudgets, name) },
		func(v *Settings, name string) **int { return settings.BudgetIntField(&v.ToolBudgets, name) })...) // compact tool and pinned skill budgets
	return append(own, ownSetting{Setting: settings.ManagerEntry("assistant.code_mode", getSet),
		get: func(ctx context.Context) (string, error) { return string(s.ToolSettings(ctx).CodeMode()), nil },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			return adaptSettingsChange(toolscope.SetCodeMode(ctx, raw, s))
		}}, communicationSetting)
}

// intOwnSettings binds a component's bounded whole-number settings by short name: their catalog key, the range they
// take, their messages (bad, unchanged, change, saved), the value in effect and the stored field.
func intOwnSettings(s *Service, a, names []string, key func(string) string, bounds func(string) (int, int),
	msgs func(string) (string, string, string, string), value func(Settings, string) int, field func(*Settings, string) **int) []ownSetting {
	return intOwnSettingsWith(s, a, names, key, bounds, msgs, value, func(v Settings, name string) any { return *field(&v, name) },
		func(v *Settings, name string, n int) { *field(v, name) = &n })
}

// intOwnSettingsWith is intOwnSettings for settings their own package keeps.
func intOwnSettingsWith(s *Service, a, names []string, key func(string) string, bounds func(string) (int, int),
	msgs func(string) (string, string, string, string), value func(Settings, string) int, read func(Settings, string) any, write func(*Settings, string, int)) []ownSetting {
	out := make([]ownSetting, 0, len(names))
	for _, name := range names {
		lo, hi := bounds(name)
		bad, same, ch, sv := msgs(name)
		out = append(out, ownSetting{Setting: settings.ManagerEntry(key(name), a),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(value(s.settings(ctx), name)), nil },
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				return s.setIntSettingWith(ctx, raw, func(n int) bool { return n >= lo && n <= hi }, bad, value(s.settings(ctx), name), true, same, ch, false,
					func(v Settings) any { return read(v, name) }, func(v *Settings, n int) { write(v, name, n) }, sv)
			}})
	}
	return out
}

func (s *Service) watchStallSettings(a []string) []ownSetting {
	guardOn := func(ctx context.Context) bool { return watchstall.GuardOn(s.settings(ctx).WatchStall) }
	guard := ownSetting{Setting: settings.ManagerEntry(watchstall.CatalogKey(watchstall.GuardName), a),
		get: func(ctx context.Context) (string, error) { return fmt.Sprint(guardOn(ctx)), nil },
		set: func(ctx context.Context, r json.RawMessage) (*ownChange, error) {
			return s.setBoolSettingWith(ctx, r, guardOn, watchstall.GuardUnchanged, func(l i18n.Lang, b, x string) string {
				return i18n.T(l, watchstall.GuardChangeKey, i18n.Args{"before": b, "after": x})
			}, func(v Settings) any { return v.WatchStall.GuardImage() }, func(v *Settings, on bool) { v.WatchStall.SetGuard(on) }, watchstall.GuardApplied)
		}}
	return append([]ownSetting{guard}, intOwnSettingsWith(s, a, watchstall.IntNames, watchstall.CatalogKey, watchstall.IntRange, watchstall.IntKeys,
		func(v Settings, name string) int { return watchstall.IntValue(v.WatchStall, name) },
		func(v Settings, name string) any { return v.WatchStall.IntImage(name) },
		func(v *Settings, name string, n int) { v.WatchStall.SetInt(name, n) })...)
}

func (s *Service) labsOwnSettings() []ownSetting {
	return settings.BindAllLabsAndExtra(settings.NewLabCatalog(s.settingsLastGood, s.savedSettings, s.autoApproveReversibleSettings, s.prepareLabsChange, errAssistantSettingsUnread),
		func(v *Settings) *assistantwire.UILabs { return &v.UILabs },
		func(k string, v *Settings) **bool {
			return map[string]**bool{"timeline_highlights": &v.TimelineHighlights, "agents_highlights": &v.AgentsHighlights, "intelligent_ui_v1": &v.IntelligentUIV1, "visual_answers_lane2b": &v.VisualAnswersLane2B, "workspace_checkpoint_rewind": &v.WorkspaceCheckpointRewind, "collaboration_roles": &v.CollaborationRoles, "worktree_build_cache": &v.WorktreeBuildCache, "readable_work_rows": &v.ReadableWorkRows, "covered_by_task": &v.CoveredByTask, "health_strength_atlas": &v.HealthStrengthAtlas, "auto_approve_reversible_settings": &v.AutoApproveReversibleSettings, "timezone_picked": &v.TimezonePicked, "next_suggestions": &v.NextSuggestions, "work_guide": &v.WorkGuide, "restart_auto_resume": &v.RestartAutoResume, "approval_inline_preview": &v.ApprovalInlinePreview, "agent_auto_naming": &v.AgentAutoNaming, "inbox_triage_enabled": &v.InboxTriageEnabled, "inbox_translate_enabled": &v.InboxTranslateEnabled, "schedules_paused": &v.SchedulesPaused, "rule_suggestions_enabled": &v.RuleSuggestionsEnabled, "supervision_digest_enabled": &v.SupervisionDigestEnabled, "supervision_direction_denoise": &v.SupervisionDirectionDenoise}[k]
		},
		func(k string, v *Settings) *string {
			return map[string]*string{"visual_answers_density": &v.VisualAnswersDensity, "feature_channel": &v.FeatureChannel, "timezone": &v.Timezone}[k]
		}, func(v *Settings) *[]string { return &v.OwnerAliases },
		func(k string, v *Settings) **int {
			return map[string]**int{"stale_todo_unstarted_after_minutes": &v.StaleTodoUnstartedAfterMinutes, "approval_inline_preview_max_chars": &v.ApprovalInlinePreviewMaxChars}[k]
		},
		map[string]settings.OwnedField[Settings, int]{
			"idle_close_hours":        settings.NewOwnedField(func(v Settings) json.RawMessage { return v.Closing.IdleHoursImage() }, func(v *Settings, n int) { v.Closing.SetIdleHours(n) }),
			"archive_closed_days":     settings.NewOwnedField(func(v Settings) json.RawMessage { return v.Archiving.ClosedDaysImage() }, func(v *Settings, n int) { v.Archiving.SetClosedDays(n) }),
			"archive_merged_pr_hours": settings.NewOwnedField(func(v Settings) json.RawMessage { return v.Archiving.MergedHoursImage() }, func(v *Settings, n int) { v.Archiving.SetMergedHours(n) }),
		},
		map[string]settings.OwnedField[Settings, bool]{
			"keep_open_pr_sessions": settings.NewOwnedField(func(v Settings) json.RawMessage { return v.Archiving.KeepOpenPRsImage() }, func(v *Settings, on bool) { v.Archiving.KeepOpenPRs(on) }),
		},
		s.Store, func() *workflowbudget.Controller { return budgetCtrl(s) }, adaptSettingsChange,
		func(spec assistantwire.Setting, title func(i18n.Lang) string, value func(Settings) string, get func(context.Context) (string, error), set func(context.Context, json.RawMessage) (*ownChange, error)) ownSetting {
			return ownSetting{Setting: spec, cardTitle: title, catalogValue: value, get: get, set: set}
		})
}

func (s *Service) updateApprovedSetting(ctx context.Context, assign func(*Settings) error, check func(Settings) error, menu *settings.MenuIntent) error {
	_, err := s.updateSettingsSaveChecked(ctx, assign, profileEditOptions{check: check, menu: menu})
	if menu != nil && errors.Is(err, settings.ErrProfileConflict) {
		return approvalops.ErrStale
	}
	return err
}

func (s *Service) prepareLabsChange(lab settings.LabChange[Settings]) (*ownChange, error) {
	if summary, unchanged := lab.Unchanged(); unchanged {
		return &ownChange{summary: summary}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	before, after := lab.Preview()
	broadcast := func(ctx context.Context) { broadcastSettingsChanged(ctx, s) }
	change := &ownChange{decisionClass: proto.DecisionInPerson, applyChecksProposal: true, proposalDigest: lab.Digest(),
		preview: &settingChangePreview{before: before, after: after}, cardText: lab.CardText,
		apply:        lab.Apply(s.updateApprovedSetting, broadcast, s.settingsChanged),
		batchProfile: &reversibleSetting{assign: lab.Assign, applied: lab.Applied(), afterSave: broadcast, menu: lab.Menu()},
	}
	if before, after, current, reversible := lab.Reversible(); reversible {
		change.decisionClass = proto.DecisionOwnerKnows
		change.reversible = &reversibleSetting{before: before, after: after, current: current, assign: lab.Assign, menu: lab.Menu(),
			applied: lab.Applied(), afterSave: broadcast}
	}
	return change, nil
}

func (s *Service) webFontSetting(role string) ownSetting {
	key := "web.fonts." + role
	return ownSetting{Setting: settings.ManagerEntry(key, []string{"get", "set"}),
		get: func(ctx context.Context) (string, error) { return webfonts.Current(ctx, s.store(), key) },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			before, after, apply, err := webfonts.Prepare(ctx, func() webfonts.Store { return s.store() }, role, raw)
			if err != nil {
				return nil, err
			}
			if apply == nil {
				return &ownChange{summary: after}, nil
			}
			return &ownChange{applyChecksProposal: true, apply: apply,
				stage:        func(b *settings.BatchRows) error { b.Put(key, json.RawMessage(after)); return nil },
				batchProfile: &reversibleSetting{applied: after},
				cardText: func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool."+settings.CardTitleKey(key)) + " · " + before + " → " + after
				},
				preview: &settingChangePreview{before: before, after: after}}, nil
		}}
}

func (s *Service) managedOwnSettings(ctx context.Context) []ownSetting {
	own := append(s.ownSettings(ctx), s.modelGroupOwnSettings()...)
	return append(own, s.directionOwnSettings(ctx)...)
}

func (s *Service) lookupManagedOwnSetting(ctx context.Context, key string) (ownSetting, bool, error) {
	key = settings.ManagerKey(key)
	for _, setting := range s.managedOwnSettings(ctx) {
		if setting.Key == key {
			return setting, true, nil
		}
	}
	return s.orphanTaskOwnSetting(ctx, key)
}

func (s *Service) checkPersonaSettingLocation(ctx context.Context, call ToolCall, a personaSettingsInput) error {
	cfg := s.settings(ctx)
	return settings.CheckSettingLocation(a.Action, a.Key, call.MachineID, call.SessionID, cfg.Main, cfg.mainRouteMachine(), s.sameMachine, func(id string) bool {
		seat, ok := s.activeSupervisor(ctx, id)
		d, host := s.directionOf(id), s.directionMachine(ctx, cfg, id)
		if call.SessionID != id || !ok || !seat.IsDirection() || d == nil || d.EndedAt != nil || d.Outside != nil ||
			host != "" && !s.sameMachine(call.MachineID, host) {
			return false
		}
		inactive, err := s.inactiveDirectionLeaders(ctx, []string{id})
		return err == nil && len(inactive) == 0
	})
}

func (s *Service) toolPersonaSettings(ctx context.Context, call ToolCall, args json.RawMessage) proto.ToolResult {
	return settings.RunTool(ctx, settingsHost{s, s}, call, args, s.runBatchPersonaSettings, s.managedSettingTool)
}

func settingCardTitle(o ownSetting, l i18n.Lang) string {
	return settings.OwnSettingCardTitle(o.Key, o.Title, o.cardTitle, l)
}

func (s *Service) batchSettingsHooks(call ToolCall) settings.BatchHooks {
	return settings.NewBatchHooks(
		func(ctx context.Context, req settings.BatchRequest) (context.Context, error) {
			ctx, err := settings.BeginBatch[Settings, storedSettings](models.WithOwnerProfilePlan(ctx), req, s.store(),
				models.BatchRows(req), s.layoutSetting().StorageKey, new(map[string]*direction), s.guardBatchWrite)
			if err != nil {
				return nil, err
			}
			return ctx, s.prefs.profile.PrepareBatchProfile(ctx, req, s.store, withProfileDigest, s.logf, errAssistantSettingsUnread)
		},
		func(ctx context.Context, action, key string, value json.RawMessage) error {
			return s.checkPersonaSettingLocation(ctx, call, personaSettingsInput{Action: action, Key: key, Value: value})
		},
		func(ctx context.Context) (map[string]bool, map[string]settings.TrustHome, error) {
			if s.store() == nil {
				return nil, nil, errors.New("no database on this hub")
			}
			have, err := s.trustedKindsErr(ctx)
			if err != nil {
				return nil, nil, err
			}
			return have, toSettingsTrustHomes(s.trustHomes(ctx)), nil
		},
		func(ctx context.Context, query string) settings.TrustDevice { return s.trustDeviceLookup(ctx)(query) },
		s.machineIDs,
		s.applyTrustBatch,
		s.prepareManagedSettingForBatch,
	).WithAtomicCommit(func(ctx context.Context, trust map[string]bool) (settings.BatchCommit, error) {
		b := settings.BatchFrom[Settings, storedSettings](ctx)
		return b.Prepare(trust, func(ctx context.Context) error {
			_, err := s.updateProfile(ctx, func(v *Settings, w settings.ProfileEdit) error {
				return b.AssignWithEdit(ctx, v, w)
			}, profileEditOptions{save: b.Save})
			return err
		}, s.settingsChanged)
	})
}

// Keep the ordinary writers out of their read-modify-write sections during
// the comparison. The database checks concurrent writers on other managers.
func (s *Service) guardBatchWrite(values map[string]any, write func() error) error {
	unlock := s.models().LockBatchWrites(values)
	defer unlock()
	if values[trustSetting] != nil {
		s.tasks.trustMu.Lock()
		defer s.tasks.trustMu.Unlock()
	}
	if values[directionsKey] != nil {
		s.directions.mu.Lock()
		defer s.directions.mu.Unlock()
	}
	if err := write(); err != nil {
		return err
	}
	if values[directionsKey] != nil {
		s.directions.loaded = false
		s.directions.seats.Invalidate()
	}
	return nil
}

func (s *Service) prepareManagedSettingForBatch(ctx context.Context, action, key string, value json.RawMessage, l i18n.Lang) (settings.PreparedSetting, error) {
	o, found, err := s.lookupManagedOwnSetting(ctx, key)
	if err != nil {
		return settings.PreparedSetting{}, err
	}
	if !found {
		if err := settings.MissingManagedSettingError(s.moduleKernel(ctx), key, uiplacementshttp.ErrUnavailable, errNoDirection); err != nil {
			return settings.PreparedSetting{}, err
		}
		return settings.PreparedSetting{}, errors.New("not a managed built-in setting; use a single persona_settings call")
	}
	if o.toolName != "" && o.toolName != settings.ToolName {
		return settings.PreparedSetting{}, errors.New("must be changed in its own call")
	}
	ch, err := s.prepareOwnSettingAction(ctx, o, action, value)
	if err != nil {
		return settings.PreparedSetting{}, err
	}
	if ch == nil || ch.apply == nil {
		msg := key + " is unchanged"
		if ch != nil && strings.TrimSpace(ch.summary) != "" {
			msg = ch.summary
		}
		return settings.NewPreparedSettingNoop(msg), nil
	}
	if ch.modelProfileWrite {
		ch.stage = s.models().StageProfiles(ctx, ch.profileAfter)
	}
	// A custom single-item save can also provide a checked batch assignment.
	edit := cmp.Or(ch.batchProfile, ch.reversible, &reversibleSetting{})
	if ch.batchEdit != nil {
		settings.BatchFrom[Settings, storedSettings](ctx).StageProfileEdit(o.Key, edit.applied, ch.batchEdit)
	} else {
		settings.BatchFrom[Settings, storedSettings](ctx).Stage(o.Key, ch.stage, edit.assign, edit.applied, edit.afterSave, edit.menu != nil)
	}
	if ch.modelProfileWrite {
		if err := models.AdvanceOwnerProfilePlan(ctx, ch.revision, ch.profileAfter, false); err != nil {
			return settings.PreparedSetting{}, err
		}
	}
	proposal := ch.card(l)
	digest := ch.effectiveDigest(o.Key, action, proposal)
	if ch.revision != nil && ch.modelProfileWrite {
		digest = settingProposalDigest(o.Key, action, digest, fmt.Sprint(*ch.revision))
	}
	sensitive := settings.SensitiveKey(o.Key) || (ch.preview != nil && ch.preview.redacted)
	title := settingCardTitle(o, l)
	cardSummary := proposal
	if sensitive {
		cardSummary = settings.RedactSensitiveSummary(title, action)
	}
	prev := ch.approvalPreview(l, title, "", sensitive)
	entry := settings.NewBatchCardEntry(title, o.Key, action, cardSummary, value, prev, sensitive, digest)
	return settings.NewPreparedSetting(entry, ch.decisionClass, ch.applyChecksProposal, ch.apply).WithLayoutRestore(ch.layoutRestore), nil
}

func (s *Service) runBatchPersonaSettings(ctx context.Context, call ToolCall, req settings.BatchRequest) proto.ToolResult {
	l := s.lang(ctx)
	return settings.RunBatch(ctx, settingsHost{s, s}, call, req, l, "ix_"+randomHex(6), settingCardWait, s.batchSettingsHooks(call),
		func(card proto.Interaction, replacement, denied, unanswered string, plan *settings.BatchPlan) *approvalops.Durable {
			rawBatch, err := settings.MarshalBatchDurable(req)
			if err != nil {
				return nil
			}
			return s.buildAssistantSettingDurable(call, settings.ToolName, settings.BatchAction, "", rawBatch, l, plan.Summary(), plan.Digest(), plan.Sensitive(), false, card, replacement, denied, unanswered)
		})
}

// managedSettingTool binds the settings tool to the manager's setters and exact owner grants.
func (s *Service) managedSettingTool(ctx context.Context, call ToolCall, a personaSettingsInput) (proto.ToolResult, bool) {
	var execution *ownerActionExecution
	if a.Action == "set" || a.Action == "add" || a.Action == "remove" || a.Action == "reset" {
		var err error
		execution, err = s.consumeOwnerBuiltin(ctx, call.MachineID, call.SessionID, settings.ToolName, call.Arguments)
		if err != nil {
			return proto.TextResult(err.Error(), true), true
		}
	}
	fail := func(err error) (proto.ToolResult, bool) {
		if execution != nil {
			_, finishErr := s.finishOwnerBuiltin(ctx, *execution, "", err)
			if finishErr != nil {
				return proto.TextResult(finishErr.Error(), true), true
			}
		}
		return proto.TextResult(err.Error(), true), true
	}
	if err := s.checkPersonaSettingLocation(ctx, call, a); err != nil {
		return fail(err)
	}
	ctx = settingcard.With(ctx, a.Reason, a.UserQuote)
	setting, found, err := s.lookupManagedOwnSetting(ctx, a.Key)
	if err != nil {
		return fail(err)
	}
	if found {
		text, err := s.ownSettingActionExact(ctx, call, setting, a.Action, a.Value, execution)
		if err != nil {
			return proto.TextResult(err.Error(), true), true
		}
		return proto.TextResult(text, false), true
	}
	if execution != nil {
		return fail(fmt.Errorf("%s is no longer a managed built-in setting", a.Key))
	}
	if err := settings.MissingManagedSettingError(s.moduleKernel(ctx), a.Key, uiplacementshttp.ErrUnavailable, errNoDirection); err != nil {
		return proto.TextResult(err.Error(), true), true
	}
	return proto.ToolResult{}, false
}

// settingCardWait is how long a change's approval card waits for the user before it expires (and changes nothing).
var settingCardWait = 15 * time.Minute

// prepareOwnSettingAction runs a setter's validation without publishing a card or writing anything.
func (s *Service) prepareOwnSettingAction(ctx context.Context, o ownSetting, action string, value json.RawMessage) (*ownChange, error) {
	switch v := approvalops.ExecutionJSON(value); {
	case action == "set" && o.set != nil:
		return o.set(ctx, v)
	case o.change != nil && slices.Contains(o.Actions, action):
		return o.change(ctx, action, v)
	default:
		return nil, fmt.Errorf("%s does not take %q (it takes %s)", o.Key, action, strings.Join(o.Actions, ", "))
	}
}

// ownSettingAction reads one of the assistant's settings, or changes it once the user approves on the phone.
func (s *Service) ownSettingAction(ctx context.Context, call ToolCall, o ownSetting, action string, value json.RawMessage) (string, error) {
	return s.ownSettingActionExact(ctx, call, o, action, value, nil)
}

// ownSettingActionExact executes an optional grant already consumed by toolPersonaSettings. Consuming before setting
// resolution and validation ensures that every failure of an approved item records its position and stops later items.
// Without a grant the ordinary approval path is byte-for-byte unchanged.
func (s *Service) ownSettingActionExact(ctx context.Context, call ToolCall, o ownSetting, action string, value json.RawMessage, execution *ownerActionExecution) (string, error) {
	if action == "get" {
		if o.Key == settings.UIPlacementsUsageKey {
			return s.layoutSetting().GetUsage(ctx, value)
		}
		return o.get(ctx)
	}
	change, err := s.prepareOwnSettingAction(ctx, o, action, value)
	if err != nil {
		if execution != nil {
			return s.finishOwnerBuiltin(ctx, *execution, "", err)
		}
		return "", err
	}
	l := s.lang(ctx)
	proposal := change.card(l)
	expectedDigest := change.effectiveDigest(o.Key, action, proposal)
	sensitive := settings.SensitiveKey(o.Key) || (change.preview != nil && change.preview.redacted)
	title := settingCardTitle(o, l)
	cardSummary := proposal
	if sensitive {
		cardSummary = settings.RedactSensitiveSummary(title, action)
	}
	if execution != nil {
		if change.apply == nil || !ownerChangeMatches(change, cardSummary, expectedDigest, execution.Item) {
			return s.finishOwnerBuiltin(ctx, *execution, "", fmt.Errorf("the setting changed after the batch card was shown: %w", approvalops.ErrStale))
		}
		text, runErr := change.apply(ctx)
		return s.finishOwnerBuiltin(ctx, *execution, text, runErr)
	}
	if change.apply == nil {
		return change.summary, nil // nothing to change
	}
	class := change.decisionClass
	if !class.Valid() {
		class = proto.SettingDecisionClass(o.Key, action, false)
	}
	tier := settings.SettingRiskTier(o.Key, action, sensitive, class == proto.DecisionDirection || class == proto.DecisionOwnerKnows)
	if _, ok := s.fleetStore().(resolvedInteractionInserter); ok && change.reversible != nil && tier == settings.Tier1InternalReversible &&
		!s.autonomousOrchestration(ctx) && s.trustedInternalCaller(ctx, call.MachineID, call.SessionID) {
		source := settings.ReversibleSource(o.Key, s.reversibleSettingsEnabled(ctx), s.hello(ctx).Assistant.InternalFleetAutonomy)
		return s.applyAutomaticReversibleSetting(ctx, call, o.Key, action, source, class, cardSummary, change.reversible)
	}
	card, op := s.buildOwnSettingCardOp(ctx, call, o, action, value, change, l, proposal, expectedDigest, sensitive, cardSummary, title, class, "")
	return settings.Confirm(ctx, settingsHost{s, s}, card, op)
}

func (s *Service) buildOwnSettingCardOp(ctx context.Context, call ToolCall, o ownSetting, action string, value json.RawMessage, change *ownChange, l i18n.Lang, proposal, expectedDigest string, sensitive bool, cardSummary, title string, class proto.DecisionClass, cardID string) (proto.Interaction, approvalops.Operation) {
	toolName := cmp.Or(o.toolName, "persona_settings")
	now := time.Now().UTC()
	if cardID == "" {
		cardID = "ix_" + randomHex(6)
	}
	footer := settingcard.Text(ctx, l, title, o.Key, class, sensitive)
	shown := settings.CardToolInput(toolName, o.Key, title, action, value, change.approvalPreview(l, title, footer, sensitive), sensitive)
	card := proto.Interaction{ID: cardID, MachineID: call.MachineID, SessionID: call.SessionID, Kind: proto.IxPermission, ToolName: toolName, Summary: cardSummary + footer, ToolInput: shown, SessionTitle: "Persona", Private: s.meetingHooks().JustMeNow(call.MachineID, call.SessionID), DecisionClass: class, CreatedAt: now, ExpiresAt: now.Add(settingCardWait)}
	replacement := call.MachineID + "\x00" + call.SessionID + "\x00setting\x00" + o.Key
	deniedText := "The user declined the change: nothing changed."
	unansweredText := prompts.RenderSettingUnanswered()
	v := s.settings(ctx)
	op := approvalops.Operation{SettingKey: o.Key, NarrowsStanding: settings.NarrowsStandingAuthorizations(o.Key, action, value), KeepsTier: settings.KeepsPermissionTier(o.Key, action, value, v.PermissionTier, v.DefaultPermissionMode, v.OrchestrationPolicy), LayoutRestore: change.layoutRestore, Replacement: replacement, Denied: deniedText, Unanswered: unansweredText, Durable: s.buildAssistantSettingDurable(call, toolName, action, o.Key, value, l, proposal, expectedDigest, sensitive, change.applyChecksProposal, card, replacement, deniedText, unansweredText), Apply: func(ctx context.Context, _ proto.Resolution) (string, error) {
		if change.applyChecksProposal {
			return change.apply(ctx)
		}
		fresh, err := s.prepareOwnSettingAction(ctx, o, action, value)
		if err != nil {
			return "", fmt.Errorf("%w: validate the approved operation against current state: %v", approvalops.ErrNotApplied, err)
		}
		if fresh == nil || fresh.apply == nil {
			return "", approvalops.ErrStale
		}
		freshProposal := fresh.card(l)
		if freshProposal != proposal || fresh.effectiveDigest(o.Key, action, freshProposal) != expectedDigest {
			return "", approvalops.ErrStale
		}
		return fresh.apply(ctx)
	}}
	return card, op
}

func (s *Service) trustedInternalCaller(ctx context.Context, machine, session string) bool {
	caller := s.autonomousCaller(ctx, machine, session)
	return caller.CanAudit() && caller.Role() != assistantwire.AutonomousCallerTrustedSchedule && !s.sessionSpacePolicyBlocked(ctx, machine, session) && s.eligibleInternalCaller(ctx, machine, session)
}
func (s *Service) internalFleetAutonomyCallerOK(ctx context.Context, machine, session string) bool {
	return s.hello(ctx).Assistant.InternalFleetAutonomy && s.eligibleInternalCaller(ctx, machine, session)
}
func (s *Service) eligibleInternalCaller(ctx context.Context, machine, session string) bool {
	space := s.agentCallerSpace(ctx, machine, session)
	if space == "" {
		space, _ = s.selfSpace(ctx, session)
	}
	return cardpolicy.FleetCallerEligible(cardpolicy.NewFleetCallerInput(
		true, machine, session,
		s.machineTrust(ctx, machine), s.schedule().IsUnattended(ctx, machine, session),
		s.isGuest(ctx, machine, session), s.isInboxAgent(session) || s.isInboxModelCall(ctx, machine, session, ""),
		s.isAsideModelCall(ctx, machine, session, ""), s.meetingHooks().TurnNow(machine, session), space,
	))
}

func (s *Service) confirmedFleetMachine(ctx context.Context, machine string) bool {
	_, hasDevice := s.device(ctx, machine)
	return cardpolicy.ConfirmedFleetMachine(machine, s.machineTrust(ctx, machine) == nil, hasDevice, s.hello(ctx).Assistant.Machines)
}

func (s *Service) auditFleetAutonomy(ctx context.Context, machine, session, toolName, op, setting, summary string,
	before, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, class proto.DecisionClass, save func(context.Context) error) error {
	writer, ok := s.fleetStore().(resolvedInteractionInserter)
	if !ok {
		return fmt.Errorf("%w: this store cannot record a reversible decision and outcome", approvalops.ErrNotApplied)
	}
	card := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: machine, SessionID: session,
		Private: s.meetingHooks().JustMeNow(machine, session), Summary: summary}
	return settings.ApplyReversibleWith(ctx, writer, card, settings.NewReversibleAudit(
		settings.InternalFleetAutonomyKey, toolName, op, setting, before, after, restoreTool, restoreArgs, class,
	), s.logf, save)
}

// applyAutomaticReversibleSetting records through the guarded history writer and saves under the settings owner's lock.
func (s *Service) applyAutomaticReversibleSetting(ctx context.Context, call ToolCall, key, action, switchKey string, class proto.DecisionClass, proposal string, r *reversibleSetting) (string, error) {
	card := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: call.MachineID, SessionID: call.SessionID,
		Private: s.meetingHooks().JustMeNow(call.MachineID, call.SessionID), Summary: proposal}
	return settings.AutoReversible(ctx, s.fleetStore(), s.logf,
		settings.NewAutoReversibleSave(s.updateApprovedSetting, s.settingsChanged, s.autoApproveReversibleSettings),
		card, key, action, switchKey, class,
		r.toolName, r.operation, r.restoreTool, r.restoreArgs, r.before, r.after, r.checkRaw,
		r.applied, r.customSave, r.afterSave, r.assign, r.current, r.menu)
}

func (s *Service) setCapabilityPinning(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	catalog := func() tooltelemetry.Catalog { return s.capabilityCatalog(ctx) }
	edit, err := s.fleet.telemetry.PreparePinEdit(ctx, raw, s.capabilitySensitivity, catalog)
	if err != nil {
		return nil, err
	}
	before, after, restore := edit.Preview()
	if before == after {
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-capabilities.pinning_unchanged")}, nil
	}
	undo := personaSettingsInput{Action: "set", Key: settings.CapabilityPinningKey, Value: reversibleSettingJSON(restore)}
	apply := func(ctx context.Context) (string, error) {
		p, err := s.fleet.telemetry.CommitPinEdit(ctx, edit, s.capabilitySensitivity, func() tooltelemetry.Catalog { return s.capabilityCatalog(ctx) })
		if errors.Is(err, tooltelemetry.ErrPinsChanged) {
			return "", approvalops.ErrStale
		}
		if err != nil {
			return "", err
		}
		s.capabilityPinningChanged(ctx)
		return string(reversibleSettingJSON(map[string]any{"overrides": p.Overrides, "reversible": true, "restore": undo})), nil
	}
	group := func(l i18n.Lang) settings.CardDiffGroup {
		titleKey := "pinning_change"
		if edit.Reset() {
			titleKey = "pinning_reset"
		}
		return settings.CardDiffGroup{Title: i18n.T(l, "assistant-capabilities."+titleKey), Fields: edit.CardFields(l)}
	}
	return &ownChange{applyChecksProposal: true, apply: apply, preview: &settingChangePreview{before: before, after: after},
		cardDiff: func(l i18n.Lang) *settings.CardDiff {
			return settings.NewCardDiff(l, []settings.CardDiffGroup{group(l)})
		},
		cardText: func(l i18n.Lang) string {
			content := group(l)
			lines := []string{content.Title}
			for _, field := range content.Fields {
				lines = append(lines, field.Label+" · "+field.Before+" → "+*field.After)
			}
			return strings.Join(lines, "\n")
		}, reversible: &reversibleSetting{before: json.RawMessage(before), after: json.RawMessage(after), customSave: apply,
			restoreTool: settings.ToolName, restoreArgs: reversibleSettingJSON(undo)}}, nil
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（无）"
	}
	return s
}

// dashboardsSettingKey is the Dashboards switch as persona_settings names it (Settings.Dashboards, `dashboards` in
// GET/PUT /api/v1/assistant).
const dashboardsSettingKey = "assistant.dashboards"

const (
	todosV2AutoSeenSettingKey            = "assistant.todos_v2_auto_seen"
	todosV2PendingReviewSLASettingKey    = "assistant.todos_v2_pending_review_sla_hours"
	todosV2CanWaitSLASettingKey          = "assistant.todos_v2_can_wait_sla_hours"
	todosV2FoldChildrenSettingKey        = "assistant.todos_v2_fold_children"
	todosV2QuietHoursSettingKey          = "assistant.todos_v2_quiet_hours"
	todosV2DigestWindowMinutesSettingKey = "assistant.todos_v2_digest_window_minutes"
	memoryExtensionStandingSettingKey    = "assistant.memory_extension_standing_bytes"
	memoryEntityNonMainSettingKey        = "assistant.memory_entity_non_main"
	memoryApplicabilitySettingKey        = "assistant.memory_applicability"
	memoryHandoffStandingSettingKey      = "assistant.memory_handoff_standing"
)

// memoryExtensionStandingBytesInvalid is the refusal of a standing budget that is not one of
// memoryExtensionStandingOptions, from PUT /api/v1/assistant and persona_settings alike.
const memoryExtensionStandingBytesInvalid = "memory_extension_standing_bytes must be 4096, 8192, 16384 or 32768 (bytes: 4 KB, 8 KB, 16 KB or 32 KB)"

// clipped is a value as the card shows it, in l.
func clipped(l i18n.Lang, s string) string {
	return settings.ClipCardValue(l, s)
}

// setIdleCompactSwitch changes one of idlecompact's switches.
func (s *Service) setIdleCompactSwitch(ctx context.Context, raw json.RawMessage, key, unchanged, applied string) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, raw, func(ctx context.Context) bool { return s.settings(ctx).IdleCompact.On(key) }, unchanged, settings.BoolChangeCard("change_"+key),
		func(v Settings) any { return v.IdleCompact.Image(key) }, func(v *Settings, on bool) { v.IdleCompact.Turn(key, on) }, applied)
}

// idleCompactNumber binds one of idlecompact's numbers.
func (s *Service) idleCompactNumber(key string, actions []string) ownSetting {
	group := strings.TrimSuffix(strings.TrimSuffix(key, "_minutes"), "_tokens") // whose settings share the unchanged and saved texts
	return ownSetting{Setting: settings.ManagerEntry("assistant."+key, actions),
		get: func(ctx context.Context) (string, error) {
			return fmt.Sprint(s.settings(ctx).IdleCompact.Int(key)), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			saved := s.settings(ctx).IdleCompact
			// Saving the default is a change while unset: a saved token count is also the main chat's release-time threshold.
			unchanged := key != idlecompact.TokensKey || saved.Saved(key)
			return s.setIntSettingWith(ctx, raw, func(n int) bool { return idlecompact.Accepts(key, n) }, "assistant-settings_tool.bad_"+key, saved.Int(key), unchanged,
				"assistant-settings_tool."+group+"_unchanged", "assistant-settings_tool.change_"+key, strings.HasSuffix(key, "_tokens"),
				func(v Settings) any { return v.IdleCompact.Image(key) }, func(v *Settings, n int) { v.IdleCompact.SetInt(key, n) }, "assistant-settings_tool."+group+"_saved")
		}}
}

func (s *Service) setIdleAutoCompact(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_idle_auto_compact")
	}
	return s.setIdleCompactSwitch(ctx, raw, idlecompact.OnKey, i18n.T(s.lang(ctx), "assistant-settings_tool.idle_auto_compact_unchanged"), "Idle compaction setting saved (%v).")
}

func (s *Service) setIntSetting(ctx context.Context, raw json.RawMessage, valid func(int) bool, badKey string, before int, unchanged bool, unchangedKey, changeKey string, tokenFormat bool, field func(*Settings) **int, savedKey string) (*ownChange, error) {
	return s.setIntSettingWith(ctx, raw, valid, badKey, before, unchanged, unchangedKey, changeKey, tokenFormat, func(v Settings) any { return *field(&v) },
		func(v *Settings, n int) { *field(v) = &n }, savedKey)
}

// setIntSettingWith is setIntSetting for a setting its own package keeps.
func (s *Service) setIntSettingWith(ctx context.Context, raw json.RawMessage, valid func(int) bool, badKey string, before int, unchanged bool, unchangedKey, changeKey string, tokenFormat bool, read func(Settings) any, write func(*Settings, int), savedKey string) (*ownChange, error) {
	var in *int // null is no number, not zero
	if err := json.Unmarshal(raw, &in); err != nil || in == nil || !valid(*in) {
		return nil, i18n.Err(badKey)
	}
	value := *in
	if unchanged && value == before {
		return &ownChange{summary: i18n.T(s.lang(ctx), unchangedKey)}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		if tokenFormat {
			return i18n.T(l, changeKey, i18n.Args{"before": i18n.TokenCount(int64(before)), "after": i18n.TokenCount(int64(value))})
		}
		return i18n.T(l, changeKey, i18n.Args{"before": before, "after": value})
	}, apply: func(ctx context.Context) (string, error) {
		if _, err := s.updateSettings(ctx, func(v *Settings) error { write(v, value); return nil }); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return i18n.T(s.lang(ctx), savedKey), nil
	}, reversible: s.settingsReversible(ctx, before, value, read,
		func(v *Settings) error { write(v, value); return nil }, i18n.T(s.lang(ctx), savedKey), nil)}, nil
}

func (s *Service) setMainAutoCompactTokens(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var n *int
	if err := json.Unmarshal(raw, &n); err != nil || n == nil || !maincompact.ValidTokens(*n) {
		return nil, i18n.Err("assistant-settings_tool.bad_main_auto_compact_tokens")
	}
	value := *n
	before := s.settings(ctx).MainCompact.Tokens()
	if value == before {
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_tokens_unchanged")}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	label := func(l i18n.Lang, v int) string {
		if v == 0 {
			return i18n.T(l, "assistant-settings_tool.main_auto_compact_tokens_default")
		}
		return i18n.T(l, "assistant-settings_tool.main_auto_compact_tokens_value", i18n.Args{"tokens": i18n.TokenCount(int64(v))})
	}
	assign := func(v *Settings) error { v.MainCompact.SetTokens(value); return nil }
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_main_auto_compact_tokens", i18n.Args{"before": label(l, before), "after": label(l, value)})
	}, apply: func(ctx context.Context) (string, error) {
		if _, err := s.updateSettings(ctx, assign); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_tokens_saved"), nil
	}, reversible: s.settingsReversible(ctx, before, value, func(v Settings) any { return v.MainCompact.TokensImage() },
		assign, i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_tokens_saved"), nil)}, nil
}

func (s *Service) setMainAutoCompactTurnEnd(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_main_auto_compact_turn_end")
	}
	return s.setBoolSettingWith(ctx, raw, func(ctx context.Context) bool { return s.settings(ctx).MainCompact.TurnEnd() }, i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_turn_end_unchanged"), settings.BoolChangeCard("change_main_auto_compact_turn_end"), func(v Settings) any { return v.MainCompact.TurnEndImage() }, func(v *Settings, on bool) { v.MainCompact.CompactAtTurnEnd(on) }, i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_turn_end_saved"))
}

func (s *Service) setAgyIdleAutoCompact(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_agy_idle_auto_compact")
	}
	before := s.settings(ctx).IdleCompact.On(idlecompact.AgyOnKey)
	change, err := s.setIdleCompactSwitch(ctx, raw, idlecompact.AgyOnKey, i18n.T(s.lang(ctx), "assistant-settings_tool.agy_idle_auto_compact_unchanged"), "Antigravity idle compaction setting saved (%v).")
	if err == nil && change != nil && change.apply != nil {
		orig := change.apply
		after := *value
		logChange := func(context.Context) {
			if before != after {
				s.logf("assistant: agy_idle_auto_compact changed: %v -> %v (via persona_settings)", before, after)
			}
		}
		change.apply = func(ctx context.Context) (string, error) {
			out, aerr := orig(ctx)
			if aerr == nil {
				logChange(ctx)
			}
			return out, aerr
		}
		if change.reversible != nil {
			change.reversible.afterSave = logChange
		}
	}
	return change, err
}

func (s *Service) setNotes(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var text string
	if err := json.Unmarshal(v, &text); err != nil {
		return nil, errors.New("value must be a string")
	}
	text = strings.TrimSpace(text)
	before := s.notes(ctx)
	if text == before {
		return &ownChange{summary: "关于我没有变化"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	shownBefore, shownAfter := settings.ChangedExcerpt(before, text)
	assign := func(v *Settings) error {
		current := s.hello(ctx).OwnerNotes
		if v.Notes != nil {
			current = *v.Notes
		}
		if strings.TrimSpace(current) != before {
			return fmt.Errorf("%w: assistant.notes changed concurrently", approvalops.ErrStale)
		}
		v.Notes = &text
		return nil
	}
	applyFn := func(ctx context.Context) (string, error) {
		if _, err := s.updateSettings(ctx, assign); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return "关于我 updated; new conversations read it (this one keeps what it started with).", nil
	}
	return &ownChange{
		preview:        &settingChangePreview{before: before, after: text},
		proposalDigest: settingProposalDigest("assistant.notes", "set", before, text),
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_notes", i18n.Args{"before": clipped(l, shownBefore), "after": clipped(l, shownAfter)})
		},
		apply: applyFn,
		reversible: &reversibleSetting{
			before:     reversibleSettingJSON(before),
			after:      reversibleSettingJSON(text),
			assign:     assign,
			customSave: applyFn,
		},
	}, nil
}

func sidebarDerivedNavSetting(s *Service, actions []string) ownSetting {
	base := boolSettingWith(s, "assistant.sidebar_derived_nav", "assistant-settings_tool.change_sidebar_derived_nav", actions, func(ctx context.Context) bool { return settings.BoolOn(s.settings(ctx).SidebarDerivedNav) }, func(v *Settings) **bool { return &v.SidebarDerivedNav })
	origSet := base.set
	base.set = func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
		ch, err := origSet(ctx, raw)
		if err != nil || ch == nil || ch.apply == nil {
			return ch, err
		}
		origApply := ch.apply
		ch.apply = func(ctx context.Context) (string, error) {
			out, err := origApply(ctx)
			if err == nil {
				broadcastSettingsChanged(ctx, s)
			}
			return out, err
		}
		if ch.reversible != nil {
			ch.reversible.afterSave = func(ctx context.Context) { broadcastSettingsChanged(ctx, s) }
		}
		return ch, nil
	}
	return base
}

func broadcastSettingsChanged(ctx context.Context, s *Service) {
	s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{
		Type: assistantwire.SettingsChangedEventType, Manager: assistantwire.ManagerID(s.managerIdentity()),
	})
}

// setBoolSetting changes one of the assistant's on/off settings: v is the new value, current reads it, unchanged is
// the summary when v is what it already is, card the approval card's text (before → after, each "on" or "off" in the
// card's language), field where Settings keeps it, and applied the tool's answer once it is (a format of the value).
func (s *Service) setBoolSetting(ctx context.Context, v json.RawMessage, current func(context.Context) bool, unchanged string,
	card func(l i18n.Lang, before, after string) string, field func(*Settings) **bool, applied string) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, current, unchanged, card, func(v Settings) any { return *field(&v) }, func(v *Settings, on bool) { *field(v) = &on }, applied)
}

// setBoolSettingWith is setBoolSetting for a setting kept some other way than a *bool (write stores on).
func (s *Service) setBoolSettingWith(ctx context.Context, v json.RawMessage, current func(context.Context) bool, unchanged string,
	card func(l i18n.Lang, before, after string) string, read func(Settings) any, write func(v *Settings, on bool), applied string) (*ownChange, error) {
	prepared, err := settings.PrepareBoolSetting[Settings](ctx, v, current, unchanged, card, read, write, applied,
		func() bool { return s.store() != nil }, s.updatePreparedSetting, s.settingsChanged)
	if err != nil {
		return nil, err
	}
	return s.preparedOwnChange(ctx, prepared), nil
}

// setReversibleBoolSetting is deliberately separate from setBoolSetting: only the two display-only candidates accept
// null as raw unset, and only while the administrator switch is on. Switch-on changes compare raw state so an explicit
// default and unset remain exactly restorable even when their effective values match. Switch-off keeps the legacy
// decoder (including null as false) and effective-value no-op.
func (s *Service) setReversibleBoolSetting(ctx context.Context, v json.RawMessage, defaultValue bool,
	current func(context.Context) bool, unchanged string, card func(l i18n.Lang, before, after string) string,
	field func(*Settings) **bool, applied string) (*ownChange, error) {
	saved := s.settings(ctx)
	prepared, err := settings.PrepareReversibleBoolSetting[Settings](ctx, v,
		s.reversibleSettingsEnabled(ctx) || s.hello(ctx).Assistant.InternalFleetAutonomy,
		defaultValue, current(ctx), reversibleSettingJSON(*field(&saved)), unchanged, card,
		func(v Settings) json.RawMessage { return reversibleSettingJSON(*field(&v)) },
		func(v *Settings, next *bool) error { *field(v) = next; return nil },
		applied, func() bool { return s.store() != nil }, s.updatePreparedSetting, s.settingsChanged)
	if err != nil {
		return nil, err
	}
	return s.preparedOwnChange(ctx, prepared), nil
}

func (s *Service) setDaemonAlertTargets(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	change, err := daemonalert.PrepareTargetsSetting(raw, s.settings(ctx).DaemonAlertTargets, s.lang(ctx))
	if err != nil {
		return nil, err
	}
	if change.Unchanged() {
		return &ownChange{summary: change.Summary()}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	targets := change.Targets()
	assign := func(v *Settings) error { v.DaemonAlertTargets = targets; return nil }
	return &ownChange{
		cardText: change.CardText,
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, assign); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return change.Applied(), nil
		},
	}, nil
}

func (s *Service) setMainTasksQuiet(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.mainTasksQuiet, "「主对话派的任务只在主对话里通知」没有变化", settings.BoolChangeCard("change_main_tasks_quiet"), func(v *Settings) **bool { return &v.MainTasksQuiet }, "assistant.main_tasks_quiet is %v for tasks opened from now on (existing ones keep theirs).")
}

func (s *Service) setSupervisedTasksQuietUnread(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(v, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_supervised_tasks_quiet_unread")
	}
	return s.setBoolSetting(ctx, v, s.supervisedTasksQuietUnread, i18n.T(s.lang(ctx), "assistant-settings_tool.supervised_tasks_quiet_unread_unchanged"), settings.BoolChangeCard("change_supervised_tasks_quiet_unread"), func(v *Settings) **bool { return &v.SupervisedTasksQuietUnread }, "assistant.supervised_tasks_quiet_unread is %v now.")
}

func (s *Service) setExtensionInstructionsMode(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	mode, err := instprep.ParseExtensionInstructionsModeSetting(raw)
	if err != nil {
		return nil, err
	}
	before := instprep.NormalizeExtensionInstructionsMode(s.settings(ctx).ExtensionInstructionsMode)
	if mode == before {
		return &ownChange{summary: settings.ExtensionInstructionsModeKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, fmt.Errorf("no database on this manager")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_extension_instructions_mode", i18n.Args{"before": before, "after": mode})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.ExtensionInstructionsMode = mode; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return settings.ExtensionInstructionsModeKey + " is " + mode, nil
		},
	}, nil
}

func (s *Service) offByDefaultBoolSetting(key, changeKey string, actions []string, field func(*Settings) **bool) ownSetting {
	return boolSettingWith(s, key, changeKey, actions, func(ctx context.Context) bool {
		v := s.settings(ctx)
		return autonomy.BoolSetting(v.OrchestrationPolicy, key, *field(&v))
	}, field)
}

func boolSettingWith(s *Service, key, changeKey string, actions []string, current func(context.Context) bool, field func(*Settings) **bool) ownSetting {
	return ownSetting{
		Setting: dispatchcatalog.ManagerEntry(key, actions),
		get:     func(ctx context.Context) (string, error) { return fmt.Sprint(current(ctx)), nil },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				return nil, errors.New("value must be true or false")
			}
			return s.setBoolSetting(ctx, raw, current, key+" is unchanged", func(l i18n.Lang, before, after string) string {
				return i18n.T(l, changeKey, i18n.Args{"before": before, "after": after})
			}, field, key+" is %v.")
		},
	}
}

// conversationTopicsContextOn reports whether open conversation topics are added to the model's context (#24589).
func (s *Service) conversationTopicsContextOn(ctx context.Context) bool {
	return settings.BoolOn(s.settings(ctx).ConversationTopicsContext)
}

func (s *Service) conversationTopicsAutoOn(ctx context.Context) bool {
	return settings.BoolOn(s.settings(ctx).ConversationTopicsAuto)
}

const approvalPlainExplainKey = "assistant.approval_plain_explain"

func (s *Service) approvalPlainExplainOn(ctx context.Context) bool {
	return settings.BoolOn(s.settings(ctx).ApprovalPlainExplain)
}

func (s *Service) promptWorkerSlimOn(ctx context.Context) bool {
	return s.settings(ctx).promptWorkerSlimOn()
}

// promptSlimSetting binds a tier-coupled prompt-slimming switch (defaultOn: true for prompt_runtime_slim and
// prompt_context_dedup, false for opt-in switches). Under autonomous it stays on; set changes only the stored value.
func (s *Service) promptSlimSetting(key, changeKey string, actions []string, field func(*Settings) **bool, defaultOn bool) ownSetting {
	status := func(ctx context.Context) string {
		v := s.settings(ctx)
		return autonomy.PromptSlimStatusFor(v.OrchestrationPolicy, *field(&v), defaultOn)
	}
	return ownSetting{
		Setting: settings.ManagerEntry(key, actions),
		get:     func(ctx context.Context) (string, error) { return status(ctx), nil },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				if key == settings.PromptWorkerSlimKey {
					return nil, i18n.Err("assistant-settings_tool.bad_prompt_worker_slim")
				}
				return nil, errors.New("value must be true or false")
			}
			stored := func(ctx context.Context) bool {
				v := s.settings(ctx)
				return autonomy.PromptSlimStored(*field(&v), defaultOn)
			}
			applied, autonomous := key+" is stored as %v.", s.autonomousOrchestration(ctx)
			if autonomous {
				applied += " It stays in effect (true) while " + orchestrationPolicyKey + " is autonomous, and the stored value applies once it is guided again."
			}
			unchanged := key + " is unchanged"
			if key == settings.PromptWorkerSlimKey {
				unchanged = i18n.T(s.lang(ctx), "assistant-settings_tool.prompt_worker_slim_unchanged")
			}
			unchanged += " (" + status(ctx) + ")"
			return s.setBoolSetting(ctx, raw, stored, unchanged, func(l i18n.Lang, before, after string) string {
				card := i18n.T(l, changeKey, i18n.Args{"before": before, "after": after})
				if autonomous {
					card += " " + i18n.T(l, "assistant-settings_tool.prompt_slim_stored_under_autonomous")
				}
				return card
			}, field, applied)
		},
	}
}

// promptDirectSetting is assistant.prompt_direct (docs/assistant/assistant.md "Prompt profiles"): its effective value is
// on under autonomous unless false is stored, and off under guided (autonomy.PromptDirectSetting); get says which. set
// works on the stored value, where unset reads as true, so storing false under guided is a real change that applies once
// the tier is autonomous.
func (s *Service) promptDirectSetting(actions []string) ownSetting {
	stored := func(ctx context.Context) bool { v := s.settings(ctx); return v.PromptDirect == nil || *v.PromptDirect }
	status := func(ctx context.Context) string {
		v := s.settings(ctx)
		return autonomy.PromptDirectStatus(v.OrchestrationPolicy, v.PromptDirect)
	}
	return ownSetting{
		Setting: settings.ManagerEntry(settings.PromptDirectKey, actions),
		get:     func(ctx context.Context) (string, error) { return status(ctx), nil },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				return nil, errors.New("value must be true or false")
			}
			applied := settings.PromptDirectKey + " is stored as %v."
			if !s.autonomousOrchestration(ctx) {
				applied += " It has no effect until " + orchestrationPolicyKey + " is autonomous."
			}
			return s.setBoolSetting(ctx, raw, stored, settings.PromptDirectKey+" is unchanged ("+status(ctx)+")",
				settings.BoolChangeCard("change_prompt_direct"), func(v *Settings) **bool { return &v.PromptDirect }, applied)
		},
	}
}

func (s *Service) setApprovalMirrorMain(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.approvalMirrorMain, "assistant.approval_mirror_main is unchanged", settings.BoolChangeCard("change_approval_mirror_main"), func(v *Settings) **bool { return &v.ApprovalMirrorMain }, "assistant.approval_mirror_main is %v for new cards.")
}

func (s *Service) setStartRequestedTasks(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.startRequestedTasks, "「我在对话里说过的，直接开始」没有变化", settings.BoolChangeCard("change_start_requested_tasks"), func(v *Settings) **bool { return &v.StartRequestedTasks }, "assistant.start_requested_tasks is %v for plans from now on.")
}

func (s *Service) setTaskWorkspacePreference(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	before := s.taskWorkspacePreference(ctx)
	prepared, err := settings.PrepareTaskWorkspacePreference[Settings](ctx, raw, before,
		func() bool { return s.store() != nil }, s.updatePreparedSetting, s.settingsChanged,
		func(v Settings) any { return v.TaskWorkspacePreference },
		func(v *Settings, value string) error {
			v.TaskWorkspacePreference = value
			return nil
		})
	if err != nil {
		return nil, err
	}
	return s.preparedOwnChange(ctx, prepared), nil
}

func (s *Service) setAgentReplyWakeDefault(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	before := settings.FormatAgentReplyWakeDefault(s.settings(ctx).AgentReplyWakeDefault)
	prepared, err := settings.SetAgentReplyWakeDefault[Settings](ctx, raw, before,
		func() bool { return s.store() != nil }, s.updatePreparedSetting, s.settingsChanged,
		func(v Settings) any { return v.AgentReplyWakeDefault },
		func(v *Settings, after string) error {
			v.AgentReplyWakeDefault = after
			return nil
		})
	if err != nil {
		return nil, err
	}
	return s.preparedOwnChange(ctx, prepared), nil
}

func (s *Service) setFoldRoutineRelayReplies(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	p, err := settings.PrepareFoldRoutineRelayReplies[Settings](ctx, v, func(ctx context.Context) bool { return s.settings(ctx).foldRoutineRelayReplies() },
		func(v Settings) any { return [2]*bool{v.FoldRoutineRelayReplies, v.RoutineRelayPushQuiet} },
		func(v *Settings) (**bool, **bool) { return &v.FoldRoutineRelayReplies, &v.RoutineRelayPushQuiet },
		func() bool { return s.store() != nil }, s.updatePreparedSetting, s.settingsChanged)
	if err != nil {
		return nil, err
	}
	return s.preparedOwnChange(ctx, p), nil
}

func (s *Service) boolSettingRow(key, cardKey string, field func(*Settings) **bool, applied string) ownSetting {
	read := func(ctx context.Context) bool { cur := s.settings(ctx); return settings.BoolOn(*field(&cur)) }
	return ownSetting{
		Setting: settings.ManagerEntry(key, []string{"get", "set"}),
		get:     func(ctx context.Context) (string, error) { return fmt.Sprint(read(ctx)), nil },
		set: func(ctx context.Context, v json.RawMessage) (*ownChange, error) {
			return s.setBoolSetting(ctx, v, read, key+" is unchanged", settings.BoolChangeCard(cardKey), field, applied)
		},
	}
}

func (s *Service) setRecentTaskChats(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setReversibleBoolSetting(ctx, v, false, s.recentTaskChats, "assistant.recent_task_chats is unchanged", settings.BoolChangeCard("change_recent_task_chats"), func(v *Settings) **bool { return &v.RecentTaskChats }, "assistant.recent_task_chats is %v; the apps' sidebar Recent follows it on every device.")
}

func (s *Service) setKBTopics(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.kbTopics, "assistant.kb_topics is unchanged", settings.BoolChangeCard("change_kb_topics"), func(v *Settings) **bool { return &v.KBTopics }, "assistant.kb_topics is %v from the knowledge base's next round on.")
}

// parseRetentionDays reads a retention value of persona_settings: 0 or "forever", or 1–3650 days.
func parseRetentionDays(v json.RawMessage) (int, bool) {
	var word string
	if json.Unmarshal(v, &word) == nil && strings.EqualFold(strings.TrimSpace(word), "forever") {
		return 0, true
	}
	var days int
	if strings.TrimSpace(string(v)) == "null" || json.Unmarshal(v, &days) != nil || !recordingDaysValid(&days, false) {
		return 0, false
	}
	return days, true
}

// setRecordingAudioDays changes recording_audio_days (also the old recording_days): the phone's window.
func (s *Service) setRecordingAudioDays(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setRecordingRetention(ctx, v, s.recordingAudioDays(ctx), "assistant.recording_audio_days",
		"change_recording_audio_days", func(v *Settings, days *int) { v.RecordingAudioDays = days },
		"the phone deletes its own recordings older than that")
}

// setRecordingTextDays changes recording_text_days: how long the knowledge base keeps a recording's text.
func (s *Service) setRecordingTextDays(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setRecordingRetention(ctx, v, s.recordingTextDays(ctx), "assistant.recording_text_days",
		"change_recording_text_days", func(v *Settings, days *int) { v.RecordingTextDays = days },
		"recording text older than that leaves the knowledge base")
}

func (s *Service) setRecordingRetention(ctx context.Context, v json.RawMessage, before int, key, card string,
	save func(*Settings, *int), effect string) (*ownChange, error) {
	days, ok := parseRetentionDays(v)
	if !ok {
		return nil, i18n.Err("assistant-profile.bad_recording_days")
	}
	if days == before {
		return &ownChange{summary: key + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool."+card, i18n.Args{"before": minutesDaysLabel(l, before), "after": minutesDaysLabel(l, days)})
	},
		batchProfile: &reversibleSetting{assign: func(v *Settings) error { save(v, &days); return nil }, afterSave: func(context.Context) { s.knowledge.Wake() }},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { save(v, &days); return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.knowledge.Wake() // a shorter retention prunes now
			if days == 0 {
				return key + " is forever: nothing is deleted for its age.", nil
			}
			return fmt.Sprintf("%s is %d days: %s.", key, days, effect), nil
		}}, nil
}

// minutesDaysLabel spells out the forever sentinel instead of showing a misleading zero-day retention.
func minutesDaysLabel(l i18n.Lang, days int) string {
	if days == 0 {
		return i18n.T(l, "assistant-settings_tool.minutes_forever")
	}
	return i18n.T(l, "assistant-settings_tool.minutes_days_value", i18n.Args{"days": days})
}

// setMinutesDays compares the saved setting, not its recording_text_days floor. A finite value below that floor is
// saved for when recording_text_days becomes shorter. Unset and 0 both mean forever; the card names the effective before/after.
func (s *Service) setMinutesDays(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var days int
	var word string
	forever := json.Unmarshal(v, &word) == nil && strings.EqualFold(strings.TrimSpace(word), "forever")
	if !forever && (strings.TrimSpace(string(v)) == "null" || json.Unmarshal(v, &days) != nil || days < minMinutesDays || days > maxMinutesDays) {
		return nil, i18n.Err("assistant-profile.bad_minutes_days")
	}
	cur := s.settings(ctx)
	saved, recording := minutesDaysSetting(cur), recordingTextDaysOf(cur)
	before, after := kb.MinutesDaysFor(saved, recording), kb.MinutesDaysFor(days, recording)
	args := func(l i18n.Lang) i18n.Args {
		return i18n.Args{"before": minutesDaysLabel(l, before), "after": minutesDaysLabel(l, after),
			"saved": minutesDaysLabel(l, days), "previous": minutesDaysLabel(l, saved)}
	}
	if days == saved {
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.minutes_unchanged", args(s.lang(ctx)))}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		if after == before {
			return i18n.T(l, "assistant-settings_tool.change_minutes_days_saved", args(l))
		}
		return i18n.T(l, "assistant-settings_tool.change_minutes_days", args(l))
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MinutesDays = &days; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.knowledge.Wake() // a shorter retention prunes now
			return i18n.T(s.lang(ctx), "assistant-settings_tool.minutes_applied", args(s.lang(ctx))), nil
		}}, nil
}

// setMeetingAttendanceDefault changes the role meeting recordings pre-select; the card names the roles in the
// user's language.
func (s *Service) setMeetingAttendanceDefault(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var role string
	if err := json.Unmarshal(v, &role); err != nil || !slices.Contains(meetingRoles, strings.TrimSpace(role)) {
		return nil, errors.New("value must be off, listener or participant")
	}
	role = strings.TrimSpace(role)
	before := s.meetingAttendanceDefault(ctx)
	if role == before {
		return &ownChange{summary: "assistant.meeting_attendance_default is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	name := func(l i18n.Lang, role string) string { return i18n.T(l, "assistant-settings_tool.meeting_role_"+role) }
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_meeting_attendance_default", i18n.Args{"before": name(l, before), "after": name(l, role)})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MeetingAttendanceDefault = &role; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.meeting_attendance_default is %s for meeting recordings started from now on.", role), nil
		}}, nil
}

func (s *Service) setDeliveryGate(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var gate string
	if err := json.Unmarshal(v, &gate); err != nil || !slices.Contains(deliveryGates, gate) {
		return nil, errors.New("value must be off, merged or live")
	}
	before := s.deliveryGate(ctx)
	if gate == before {
		return &ownChange{summary: "assistant.delivery_gate is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	name := func(l i18n.Lang, tier string) string { return i18n.T(l, "assistant-settings_tool.delivery_gate_"+tier) }
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_delivery_gate", i18n.Args{"before": name(l, before), "after": name(l, gate)})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.DeliveryGate = &gate
				v.DoneNeedsDelivery = nil
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.delivery_gate is %s from the next judgment and review on.", gate), nil
		},
		reversible: s.settingsReversible(ctx, before, gate, func(v Settings) any { return [2]any{v.DeliveryGate, v.DoneNeedsDelivery} },
			func(v *Settings) error { v.DeliveryGate = &gate; v.DoneNeedsDelivery = nil; return nil },
			fmt.Sprintf("assistant.delivery_gate is %s from the next judgment and review on.", gate), nil),
	}, nil
}

func (s *Service) setDoneNeedsDelivery(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var onPtr *bool
	if err := json.Unmarshal(v, &onPtr); err != nil || onPtr == nil {
		return nil, errors.New("value must be true or false")
	}
	on := *onPtr
	target := deliveryGateOff
	if on {
		target = deliveryGateLive
	}
	beforeGate := s.deliveryGate(ctx)
	if beforeGate == target {
		return &ownChange{summary: "「上线并实测才算做完」没有变化"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	beforeBool := beforeGate == deliveryGateLive
	rev := s.settingsReversible(ctx, beforeBool, on, func(v Settings) any { return [2]any{v.DeliveryGate, v.DoneNeedsDelivery} },
		func(v *Settings) error { v.DoneNeedsDelivery = &on; v.DeliveryGate = nil; return nil },
		fmt.Sprintf("assistant.done_needs_delivery is %v from the next judgment and task on.", on), nil)
	if beforeGate == deliveryGateMerged {
		rev.restoreArgs = reversibleSettingJSON(map[string]any{"action": "set", "key": settings.DeliveryGateKey, "value": beforeGate})
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		if beforeGate == deliveryGateMerged && !on {
			return i18n.T(l, "assistant-settings_tool.change_delivery_gate", i18n.Args{
				"before": i18n.T(l, "assistant-settings_tool.delivery_gate_"+beforeGate),
				"after":  i18n.T(l, "assistant-settings_tool.delivery_gate_"+target),
			})
		}
		return i18n.T(l, "assistant-settings_tool.change_done_needs_delivery", i18n.Args{
			"before": i18n.T(l, word[beforeBool]),
			"after":  i18n.T(l, word[on]),
		})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.DoneNeedsDelivery = &on
				v.DeliveryGate = nil
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.done_needs_delivery is %v from the next judgment and task on.", on), nil
		},
		reversible: rev,
	}, nil
}

func (s *Service) setReviewSamplePercent(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var pct int
	if err := json.Unmarshal(v, &pct); err != nil || pct < 0 || pct > 100 {
		return nil, errors.New("value must be a whole number, 0–100")
	}
	before := s.reviewSamplePercent(ctx)
	if pct == before {
		return &ownChange{summary: "assistant.review_sample_percent is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_review_sample_percent", i18n.Args{"before": before, "after": pct})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.ReviewSamplePercent = &pct; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.review_sample_percent is %d from the next judgment on.", pct), nil
		},
		reversible: s.settingsReversible(ctx, before, pct, func(v Settings) any { return v.ReviewSamplePercent },
			func(v *Settings) error { v.ReviewSamplePercent = &pct; return nil },
			fmt.Sprintf("assistant.review_sample_percent is %d from the next judgment on.", pct), nil),
	}, nil
}

// setProcessSwitch changes one of processpolicy's switches.
func (s *Service) setProcessSwitch(key, applied string) func(context.Context, json.RawMessage) (*ownChange, error) {
	return func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
		return s.setBoolSettingWith(ctx, raw, func(ctx context.Context) bool { return s.settings(ctx).Process.On(key) }, "assistant."+key+" is unchanged", settings.BoolChangeCard("change_"+key),
			func(v Settings) any { return v.Process.Image(key) }, func(v *Settings, on bool) { v.Process.Turn(key, on) }, applied)
	}
}

func (s *Service) prValidationHost() prvalidation.SettingsHost {
	return prvalidation.NewFuncHost(
		func(ctx context.Context) prvalidation.Settings { return s.settings(ctx).PRValidation },
		func(ctx context.Context, fn func(*prvalidation.Settings) error) error {
			if s.store() == nil {
				return errors.New("no database on this hub")
			}
			_, err := s.updateSettings(ctx, func(v *Settings) error { return fn(&v.PRValidation) })
			if err == nil {
				s.settingsChanged(ctx)
			}
			return err
		},
	)
}

func (s *Service) setFollowAcrossAgents(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, s.followAcrossAgents, "assistant.follow_defaults_across_agents is unchanged",
		settings.BoolChangeCard("change_follow_defaults_across_agents"), func(v Settings) any { return v.Following.Image() }, func(v *Settings, on bool) { v.Following.Follow(on) },
		"assistant.follow_defaults_across_agents is %v from each conversation's next message on.")
}

func (s *Service) setAgentTasks(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.agentTasks, "assistant.agent_tasks is unchanged",
		settings.BoolChangeCard("change_agent_tasks"), func(v *Settings) **bool { return &v.AgentTasks },
		"assistant.agent_tasks is %v from the next start, turn end and report on (to-dos made before keep what they have).")
}

func (s *Service) setTaskLessons(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.taskLessons, "assistant.task_lessons is unchanged", settings.BoolChangeCard("change_task_lessons"), func(v *Settings) **bool { return &v.TaskLessons }, "assistant.task_lessons is %v from the next accepted task and the next new Agent on (lessons already learned stay on the project's page).")
}

func (s *Service) setMemoryDreaming(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return s.memoryDreamingOn(ctx, s.settings(ctx)) }, "assistant.memory_dreaming is unchanged", settings.BoolChangeCard("change_memory_dreaming"), func(v *Settings) **bool { return &v.MemoryDreaming }, "assistant.memory_dreaming is %v from the next idle main-chat check on (existing memory notes stay).")
}

func (s *Service) setOutboundChoice(ctx context.Context, v json.RawMessage, key, msgKey, errMsg, before string, parse func(string) (string, bool), save func(*Settings, string), invalidateLark bool) (*ownChange, error) {
	var raw string
	if json.Unmarshal(v, &raw) != nil {
		return nil, errors.New(errMsg)
	}
	after, ok := parse(raw)
	if !ok {
		return nil, errors.New(errMsg)
	}
	if after == before {
		return &ownChange{summary: key + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string { return i18n.T(l, msgKey, i18n.Args{"before": before, "after": after}) },
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(st *Settings) error { save(st, after); return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			if invalidateLark {
				s.mcpChanges.Notify()
				_, _ = s.invalidateAssistantLark(ctx)
			}
			return fmt.Sprintf("%s is %s from the next outbound message on.", key, after), nil
		},
	}, nil
}

func (s *Service) setOutboundVoiceGate(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setOutboundChoice(ctx, v, outboundVoiceGateKey, "assistant-settings_tool.change_outbound_voice_gate",
		"value must be off, advisory or strict", string(outboundVoiceGateMode(s, ctx)),
		func(r string) (string, bool) { m, ok := outboundvoice.ParseGateMode(r); return string(m), ok },
		func(st *Settings, val string) { m := proto.OutboundVoiceGateMode(val); st.OutboundVoiceGate = &m }, true)
}

func (s *Service) setOutboundComposeMode(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setOutboundChoice(ctx, v, outboundComposeModeKey, "assistant-settings_tool.change_outbound_compose_mode",
		"value must be off, shadow or enforce", outboundComposeMode(s, ctx).String(),
		func(r string) (string, bool) { m, ok := outboundcompose.ParseMode(r); return m.String(), ok },
		func(st *Settings, val string) { st.OutboundComposeMode = &val }, false)
}

func (s *Service) setOutboundDocBriefMode(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setOutboundChoice(ctx, v, outboundDocBriefModeKey, "assistant-settings_tool.change_outbound_doc_brief_mode",
		"value must be off, shadow or enforce", outboundDocBriefMode(s, ctx).String(),
		func(r string) (string, bool) { m, ok := outboundcompose.ParseMode(r); return m.String(), ok },
		func(st *Settings, val string) { st.OutboundDocBriefMode = &val }, true)
}

// setMemoryEntityNonMain opens entity-mentioned memory outside the main chat.
func (s *Service) setMemoryEntityNonMain(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.memoryEntityNonMainOn, memoryEntityNonMainSettingKey+" is unchanged",
		settings.BoolChangeCard("change_memory_entity_non_main"), func(v *Settings) **bool { return &v.MemoryEntityNonMain },
		memoryEntityNonMainSettingKey+" is %v from the next message on (entity-mentioned memory also reaches the owner's direction leaders, space/track and ordinary non-main conversations; the main chat is unchanged).")
}

func (s *Service) setMemoryApplicability(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.memoryApplicabilityOn, memoryApplicabilitySettingKey+" is unchanged",
		settings.BoolChangeCard("change_memory_applicability"), func(v *Settings) **bool { return &v.MemoryApplicability },
		memoryApplicabilitySettingKey+" is %v from the next message on (triple-carrying memory entries are checked against the current place, actor and time, and delivered entry ids are journaled without text).")
}

func (s *Service) setMemoryHandoffStanding(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.memoryHandoffStandingOn, memoryHandoffStandingSettingKey+" is unchanged",
		settings.BoolChangeCard("change_memory_handoff_standing"), func(v *Settings) **bool { return &v.MemoryHandoffStanding },
		memoryHandoffStandingSettingKey+" is %v from the next dispatched task on (it expands the worker's standing rules only while assistant.memory_applicability is on; fact details keep the word match and 1536-byte cap).")
}

func (s *Service) setCloseEndedTerminals(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, s.closeEndedTerminals, "assistant.close_ended_terminals is unchanged", settings.BoolChangeCard("change_close_ended_terminals"), func(v Settings) any { return v.Closing.CloseEndedImage() }, func(v *Settings, on bool) { v.Closing.CloseEnded(on) }, "assistant.close_ended_terminals is %v for Agents that end from now on (terminals already left open stay).")
}

// setAgentCardsToOwner is the older on/off form: true is scope off, false is main_only (the default).
// A value already in effect is a no-op, so false leaves supervised or all as it is.
func (s *Service) setAgentCardsToOwner(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.agentCardsToOwner, "assistant.agent_cards_to_owner is unchanged",
		settings.BoolChangeCard("change_agent_cards_to_owner"), func(v *Settings) **bool {
			v.AgentCardSupervision = "" // the saved switch decides again (agentCardSupervisionOf): true is off, false is main_only
			return &v.AgentCardsToOwner
		}, "assistant.agent_cards_to_owner is %v from the next card on (cards a supervisor held outside this scope are handed to the user now).")
}

// setAgentCardSupervision changes which ordinary Agents' cards go to a supervising conversation first (ask_owner.go).
// The older switch is kept in step (scope == off) for older readers and downgrades.
func (s *Service) setAgentCardSupervision(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var scope string
	if err := json.Unmarshal(v, &scope); err != nil || !slices.Contains(cardpolicy.SupervisionScopes(), scope) {
		return nil, errors.New("value must be off, main_only, supervised or all")
	}
	before := s.agentCardSupervision(ctx)
	if scope == before {
		return &ownChange{summary: "assistant.agent_card_supervision is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	name := func(l i18n.Lang, m string) string {
		return i18n.T(l, "assistant-settings_tool.agent_card_supervision_"+m)
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_agent_card_supervision", i18n.Args{"before": name(l, before), "after": name(l, scope)})
	},
		apply: func(ctx context.Context) (string, error) {
			toOwner := scope == agentCardSupervisionOff
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.AgentCardSupervision, v.AgentCardsToOwner = scope, &toOwner
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.agent_card_supervision is %s now (from the next card on; held cards outside this scope are handed to the user now).", scope), nil
		}}, nil
}

func (s *Service) setInboxSignals(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.inboxSignalsOn, "assistant.inbox_signals is unchanged", settings.BoolChangeCard("change_inbox_signals"), func(v *Settings) **bool { return &v.InboxSignals }, "assistant.inbox_signals is %v from the next new Inbox message on (signals already waiting go out only while it is on).")
}

func (s *Service) setSupervisionTriage(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.supervisionTriageOn, supervisionTriageSettingKey+" is unchanged",
		settings.BoolChangeCard("change_supervision_triage"), func(v *Settings) **bool { return &v.SupervisionTriage },
		supervisionTriageSettingKey+" is %v.")
}

func (s *Service) promptContextDedupOn(ctx context.Context) bool {
	return s.settings(ctx).promptContextDedupOn()
}

// setAutoSupervisionMessages is the older on/off form: true is the mode all, false off. A value already in effect is a
// no-op, so true leaves outcomes as it is.
func (s *Service) setAutoSupervisionMessages(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	prepared, err := settings.PrepareAutoSupervisionMessages[Settings](ctx, v, s.supervisionMode(ctx), s.autoSupervisionOn(ctx),
		func(v Settings) any { return [2]any{v.AutoSupervisionMode, v.AutoSupervisionMessages} },
		func(v *Settings, on bool) error {
			v.AutoSupervisionMode = "" // the saved switch decides again (supervisionModeOf): true is all, false off
			v.AutoSupervisionMessages = &on
			return nil
		},
		func() bool { return s.store() != nil }, s.updatePreparedSetting, s.settingsChanged)
	if err != nil {
		return nil, err
	}
	return s.preparedOwnChange(ctx, prepared), nil
}

// setAutoSupervisionMode changes which automatic supervision messages are sent (supervise_switch.go). The older switch
// is kept in step (mode != off) for older readers and downgrades.
func (s *Service) setAutoSupervisionMode(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	before := s.supervisionMode(ctx)
	prepared, err := settings.PrepareAutoSupervisionMode[Settings](v, before,
		func() bool { return s.store() != nil }, s.updatePreparedSetting, s.settingsChanged,
		func(v Settings) any { return [2]any{v.AutoSupervisionMode, v.AutoSupervisionMessages} },
		func(v *Settings, mode string, on bool) error {
			v.AutoSupervisionMode, v.AutoSupervisionMessages = mode, &on
			return nil
		})
	if err != nil {
		return nil, err
	}
	return s.preparedOwnChange(ctx, prepared), nil
}

func (s *Service) setInboxTodoForward(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.inboxTodoForwardOn, "inbox.todo_forward.enabled is unchanged", settings.BoolChangeCard("change_inbox_todo_forward"), func(v *Settings) **bool { return &v.InboxTodoForward }, "inbox.todo_forward.enabled is %v from the next Inbox round on.")
}

func (s *Service) setPREventsRouteToAgent(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.prEventsRouteToAgentOn, "assistant.pr_events_route_to_agent is unchanged",
		settings.BoolChangeCard("change_pr_events_route_to_agent"), func(v *Settings) **bool { return &v.PREventsRouteToAgent },
		"assistant.pr_events_route_to_agent is %v from the next PR status sweep on.")
}

func (s *Service) setMainSupervisesOwnTasks(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	if string(bytes.TrimSpace(v)) == "null" {
		return nil, errors.New("value must be true or false")
	}
	return s.setBoolSettingWith(ctx, v, s.mainSupervisesOwnTasks, "assistant.main_supervises_own_tasks is unchanged",
		settings.BoolChangeCard("change_main_supervises_own_tasks"),
		func(v Settings) any { return !s.independentSupervision(v) },
		func(v *Settings, on bool) { v.selectMainSupervision(on, time.Now().UTC()) },
		"assistant.main_supervises_own_tasks is %v. Independent review applies only to tasks Main dispatches after opting in.")
}

func (s *Service) setParkWatchAutoApprove(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return parkWatchAutoApproveOn(s.settings(ctx)) },
		"assistant.park_watch_auto_approve is unchanged", settings.BoolChangeCard("change_park_watch_auto_approve"),
		func(v *Settings) **bool { return &v.ParkWatchAutoApprove },
		"assistant.park_watch_auto_approve is %v from the next watch admission or execution on; commands Persona forbids are still refused.")
}

func (s *Service) setBackgroundSupervisorKeepsContext(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return backgroundKeepsContext(s.settings(ctx)) },
		"assistant.background_supervisor_keeps_context is unchanged", settings.BoolChangeCard("change_background_supervisor_keeps_context"),
		func(v *Settings) **bool { return &v.BackgroundSupervisorKeepsContext },
		"assistant.background_supervisor_keeps_context is %v from the background supervisor's next round (one running now "+
			"finishes as it is).")
}

func (s *Service) setMainHandoffSkipsBackground(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, func(ctx context.Context) bool { return s.settings(ctx).MainHandoffSkipsBackground },
		"assistant.main_handoff_skips_background is unchanged", settings.BoolChangeCard("change_main_handoff_skips_background"),
		func(v Settings) any { return v.MainHandoffSkipsBackground }, func(v *Settings, on bool) { v.MainHandoffSkipsBackground = on },
		"assistant.main_handoff_skips_background is %v from the next new main conversation (the current one is unchanged).")
}

func (s *Service) setUrgentRelay(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, func(ctx context.Context) bool { return s.settings(ctx).UrgentRelay },
		"assistant.urgent_relay is unchanged", settings.BoolChangeCard("change_urgent_relay"),
		func(v Settings) any { return v.UrgentRelay }, func(v *Settings, on bool) { v.UrgentRelay = on },
		"assistant.urgent_relay is %v from the next conversation_send on.")
}

func (s *Service) setRelayQueueAlertMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var input *int
	if err := json.Unmarshal(raw, &input); err != nil || input == nil || *input < 0 || *input > relaypriority.MaxQueueAlertMinutes {
		return nil, i18n.Err("assistant-settings_tool.bad_relay_queue_alert_minutes")
	}
	return s.setIntSetting(ctx, raw, func(v int) bool { return v >= 0 && v <= relaypriority.MaxQueueAlertMinutes },
		"assistant-settings_tool.bad_relay_queue_alert_minutes", relaypriority.AlertMinutesOf(s.settings(ctx).RelayQueueAlertMinutes), true,
		"assistant-settings_tool.relay_queue_alert_minutes_unchanged", "assistant-settings_tool.change_relay_queue_alert_minutes", false,
		func(v *Settings) **int { return &v.RelayQueueAlertMinutes }, "assistant-settings_tool.relay_queue_alert_minutes_saved")
}

func (s *Service) setChatReplyRelay(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	prepared, err := settings.PrepareBoolSetting[Settings](ctx, v,
		func(context.Context) bool { return relaypriority.ChatReplyRelayOn(s.settings(ctx).ChatReplyRelay) },
		"assistant.chat_reply_relay is unchanged", settings.BoolChangeCard("change_chat_reply_relay"),
		func(v Settings) any { return v.ChatReplyRelay },
		func(v *Settings, on bool) { v.ChatReplyRelay = &on },
		"assistant.chat_reply_relay is %v from now on.",
		func() bool { return s.store() != nil }, s.updatePreparedSetting, s.settingsChanged)
	if err != nil {
		return nil, err
	}
	ch := s.preparedOwnChange(ctx, prepared)
	if ch.apply == nil {
		return ch, nil
	}
	afterSave := func(ctx context.Context) {
		if !relaypriority.ChatReplyRelayOn(s.settings(ctx).ChatReplyRelay) {
			s.dropQueuedChatReplies(ctx, "", time.Time{})
		}
	}
	ch.reversible.afterSave = afterSave
	apply := ch.apply
	ch.apply = func(ctx context.Context) (string, error) {
		out, err := apply(ctx)
		if err == nil {
			afterSave(ctx)
		}
		return out, err
	}
	return ch, nil
}

func (s *Service) setTodosV2AutoSeen(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	before := s.settings(ctx).todosV2AutoSeenMode()
	prepared, err := settings.PrepareEnumSetting[Settings](v, todosV2AutoSeenSettingKey, todosV2AutoSeenModes, before,
		"todos_v2_auto_seen must be off, subtasks or all_autonomous",
		func(l i18n.Lang, old, next string) string {
			return fmt.Sprintf("Change %s: %s → %s", todosV2AutoSeenSettingKey, old, next)
		},
		func(mode string) string { return fmt.Sprintf("%s is %s.", todosV2AutoSeenSettingKey, mode) },
		func() bool { return s.store() != nil }, s.updatePreparedSetting,
		[]func(context.Context){s.settingsChanged, s.todosChanged},
		s.todosChanged,
		func(v Settings) any { return v.TodosV2AutoSeen },
		func(v *Settings, mode string) error { v.TodosV2AutoSeen = mode; return nil })
	if err != nil {
		return nil, err
	}
	return s.preparedOwnChange(ctx, prepared), nil
}

func (s *Service) setTodosV2PendingReviewSLAHours(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var hours *int
	if err := json.Unmarshal(v, &hours); err != nil || hours == nil || !slices.Contains(todosV2PendingReviewSLAOptions, *hours) {
		return nil, errors.New("todos_v2_pending_review_sla_hours must be 0, 12, 24 or 48")
	}
	next := *hours
	before := s.settings(ctx).todosV2PendingReviewSLAHours()
	if next == before {
		return &ownChange{summary: todosV2PendingReviewSLASettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %d → %d", todosV2PendingReviewSLASettingKey, before, next)
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TodosV2PendingReviewSLAHours = &next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %d.", todosV2PendingReviewSLASettingKey, next), nil
		},
		reversible: s.settingsReversible(ctx, before, next, func(v Settings) any { return v.TodosV2PendingReviewSLAHours },
			func(v *Settings) error { v.TodosV2PendingReviewSLAHours = &next; return nil },
			fmt.Sprintf("%s is %d.", todosV2PendingReviewSLASettingKey, next), s.todosChanged),
	}, nil
}

func (s *Service) setTodosV2CanWaitSLAHours(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var hours *int
	if err := json.Unmarshal(v, &hours); err != nil || hours == nil || !slices.Contains(todosV2CanWaitSLAOptions, *hours) {
		return nil, errors.New("todos_v2_can_wait_sla_hours must be 0, 24, 48 or 72")
	}
	next := *hours
	before := s.settings(ctx).todosV2CanWaitSLAHours()
	if next == before {
		return &ownChange{summary: todosV2CanWaitSLASettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %d → %d", todosV2CanWaitSLASettingKey, before, next)
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TodosV2CanWaitSLAHours = &next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %d.", todosV2CanWaitSLASettingKey, next), nil
		},
		reversible: s.settingsReversible(ctx, before, next, func(v Settings) any { return v.TodosV2CanWaitSLAHours },
			func(v *Settings) error { v.TodosV2CanWaitSLAHours = &next; return nil },
			fmt.Sprintf("%s is %d.", todosV2CanWaitSLASettingKey, next), s.todosChanged),
	}, nil
}

// setMemoryExtensionStandingBytes is persona_settings' set of assistant.memory_extension_standing_bytes: one of
// memoryExtensionStandingOptions, a JSON number; anything else is refused, never rounded or capped.
func (s *Service) setMemoryExtensionStandingBytes(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var bytes *int
	if err := json.Unmarshal(v, &bytes); err != nil || bytes == nil || !slices.Contains(memoryExtensionStandingOptions, *bytes) {
		return nil, errors.New(memoryExtensionStandingBytesInvalid)
	}
	next := *bytes
	before := s.settings(ctx).memoryExtensionStandingBytes()
	if next == before {
		return &ownChange{summary: memoryExtensionStandingSettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_memory_extension_standing_bytes", i18n.Args{"before": before / 1024, "after": next / 1024})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MemoryExtensionStandingBytes = &next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("%s is %d (bytes; applies from the next message).", memoryExtensionStandingSettingKey, next), nil
		},
		reversible: s.settingsReversible(ctx, before, next, func(v Settings) any { return v.MemoryExtensionStandingBytes },
			func(v *Settings) error { v.MemoryExtensionStandingBytes = &next; return nil },
			fmt.Sprintf("%s is %d (bytes; applies from the next message).", memoryExtensionStandingSettingKey, next), nil),
	}, nil
}

func (s *Service) setTodosV2FoldChildren(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var onPtr *bool
	if err := json.Unmarshal(v, &onPtr); err != nil || onPtr == nil {
		return nil, errors.New("value must be true or false")
	}
	on := *onPtr
	before := s.settings(ctx).todosV2FoldChildrenOn()
	if on == before {
		return &ownChange{summary: todosV2FoldChildrenSettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %v → %v", todosV2FoldChildrenSettingKey, before, on)
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TodosV2FoldChildren = &on; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %v.", todosV2FoldChildrenSettingKey, on), nil
		},
		reversible: s.settingsReversible(ctx, before, on, func(v Settings) any { return v.TodosV2FoldChildren },
			func(v *Settings) error { v.TodosV2FoldChildren = &on; return nil },
			fmt.Sprintf("%s is %v.", todosV2FoldChildrenSettingKey, on), s.todosChanged),
	}, nil
}

func (s *Service) setTodosV2QuietHours(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var rawPtr *string
	if err := json.Unmarshal(v, &rawPtr); err != nil || rawPtr == nil {
		return nil, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)")
	}
	next := strings.TrimSpace(*rawPtr)
	if next != "" {
		if _, ok := settings.ParseQuietHours(next); !ok {
			return nil, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)")
		}
	}
	before := s.settings(ctx).todosV2QuietHours()
	if next == before {
		return &ownChange{summary: todosV2QuietHoursSettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	display := func(val string) string {
		if val == "" {
			return "off"
		}
		return val
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %s → %s", todosV2QuietHoursSettingKey, display(before), display(next))
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TodosV2QuietHours = next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %s.", todosV2QuietHoursSettingKey, display(next)), nil
		},
		reversible: s.settingsReversible(ctx, before, next, func(v Settings) any { return v.TodosV2QuietHours },
			func(v *Settings) error { v.TodosV2QuietHours = next; return nil },
			fmt.Sprintf("%s is %s.", todosV2QuietHoursSettingKey, display(next)), s.todosChanged),
	}, nil
}

func (s *Service) setTodosV2DigestWindowMinutes(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var mins *int
	if err := json.Unmarshal(v, &mins); err != nil || mins == nil || !slices.Contains(todosV2DigestWindowOptions, *mins) {
		return nil, errors.New("todos_v2_digest_window_minutes must be 0, 30, 60 or 120")
	}
	next := *mins
	before := s.settings(ctx).todosV2DigestWindowMinutes()
	if next == before {
		return &ownChange{summary: todosV2DigestWindowMinutesSettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	saveDigest := func(ctx context.Context, expected *int) (string, error) {
		if _, err := s.updateAttentionDigest(ctx, next, false, expected); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		s.todosChanged(ctx)
		return fmt.Sprintf("%s is %d.", todosV2DigestWindowMinutesSettingKey, next), nil
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %d → %d", todosV2DigestWindowMinutesSettingKey, before, next)
		},
		apply: func(ctx context.Context) (string, error) { return saveDigest(ctx, nil) },
		reversible: &reversibleSetting{
			before:     reversibleSettingJSON(before),
			after:      reversibleSettingJSON(next),
			customSave: func(ctx context.Context) (string, error) { return saveDigest(ctx, &before) },
		},
	}, nil
}

// launchers are the launchers of the assistant's machine, as the apps list them.
func (s *Service) launchers(ctx context.Context) ([]proto.Launcher, error) {
	machine := s.settings(ctx).MachineID
	if _, ok := s.device(ctx, machine); !ok {
		return nil, errors.New("the assistant's machine is not configured")
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ls, err := s.models().AssistantLaunchers(cctx, machine)
	if err != nil {
		return nil, err
	}
	out := make([]proto.Launcher, 0, len(ls))
	for _, l := range ls {
		out = append(out, l.Launcher)
	}
	return out, nil
}

func (s *Service) getLauncher(ctx context.Context) (string, error) {
	now := s.launcherNow(ctx)
	ls, err := s.launchers(ctx)
	if err != nil {
		return "now: " + now + " (the machine's launchers could not be listed: " + err.Error() + ")", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "now: %s\navailable:\n", now)
	for _, l := range ls {
		fmt.Fprintf(&b, "- %s (model %s)\n", l.Name, orNone(l.Model))
	}
	return b.String(), nil
}

// setLauncher writes the launcher into Model configuration › Main chat, inheriting its own default model and effort.
func (s *Service) setLauncher(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var name string
	if err := json.Unmarshal(v, &name); err != nil || strings.TrimSpace(name) == "" {
		return nil, errors.New("value must be a launcher name")
	}
	name = strings.TrimSpace(name)
	if proto.IsExternalLauncher(name) {
		return nil, i18n.Err("external-adapter.purpose_unsupported")
	}
	ls, err := s.launchers(ctx)
	if err != nil {
		return nil, err
	}
	known := false
	for _, l := range ls {
		known = known || l.Name == name
	}
	if !known {
		return nil, fmt.Errorf("no launcher %q on the assistant's machine (get lists them): %w", name, i18n.Err("assistant-models.err_provider_unsupported"))
	}
	provider, _ := json.Marshal(models.LauncherProvider(name))
	prep, err := s.models().PrepareModelGroupPatch(ctx, "assistant", models.ModelPatch{Provider: provider}, false, false)
	if err != nil {
		return nil, err
	}
	before := strings.TrimPrefix(prep.Before().Provider, "launcher.")
	if name == before {
		return &ownChange{summary: "启动器没有变化"}, nil
	}
	verdict := prep.Guard()
	revision := prep.Revision()
	applyFn := func(ctx context.Context) (string, error) {
		if err := s.models().CommitModelGroupPatch(ctx, prep); err != nil {
			return "", err
		}
		return "New Persona conversations start with " + name + ".", nil
	}
	ch := &ownChange{
		applyChecksProposal: true, revision: &revision, proposalDigest: prep.Digest(), stage: prep.Stage,
		decisionClass: verdict.DecisionClass(),
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_launcher", i18n.Args{"before": before, "after": name})
		},
		apply: applyFn,
	}
	if verdict.ReversibleOK() && before != "" {
		ch.reversible = &reversibleSetting{
			before:     reversibleSettingJSON(before),
			after:      reversibleSettingJSON(name),
			customSave: applyFn,
		}
	}
	return ch, nil
}

func (s *Service) getModelTiers(ctx context.Context) (string, error) {
	return settings.ListModelTiers(ctx, settingsHost{s, s})
}

func (s *Service) setModelTiers(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	proposal, err := settings.PrepareTierEdit(ctx, settingsHost{s, s}, raw)
	if err != nil {
		return nil, err
	}
	if summary := proposal.Summary(); summary != "" {
		return &ownChange{summary: summary}, nil
	}
	revision := proposal.Revision()
	after := proposal.ProfilesAfter()
	for id, p := range after {
		after[id] = models.CloneModelProfile(p)
	}
	verdict := proposal.EvaluateGuard(
		func(launcher string) bool { return s.models().IsAPILauncher(ctx, launcher) },
		func(launcher, model string) string { return s.models().LauncherAPIWarning(ctx, launcher, model) },
	)
	ch := &ownChange{
		cardText: proposal.CardText, cardDiff: proposal.CardDiff, apply: proposal.Apply, decisionClass: verdict.DecisionClass(),
		revision: &revision, modelProfileWrite: !proposal.EditsLiveRoles(), profileAfter: after, applyChecksProposal: true,
	}
	if verdict.ReversibleOK() {
		ch.reversible = &reversibleSetting{
			before:      proposal.BeforeSnapshot(),
			after:       proposal.AfterSnapshot(),
			restoreArgs: proposal.RestoreArgs(),
			customSave:  proposal.Apply,
		}
	}
	return ch, nil
}

// compactSetting binds one independent-key compact setting; validation/card/apply live in settings (#32648).
func (s *Service) compactSetting(key string, get func(prompts.CompactInstructionsConfig) string) ownSetting {
	return ownSetting{Setting: settings.ManagerEntry(key, []string{"get", "set"}),
		get: func(ctx context.Context) (string, error) { return get(settings.ReadCompact(ctx, s.store())), nil },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			sum, card, apply, err := settings.CompactWrite(ctx, s.store(), key, raw, s.lang(ctx), s.settingsChanged)
			return &ownChange{summary: sum, cardText: card, apply: apply}, err
		}}
}

func (s *Service) getDispatchMode(ctx context.Context) (string, error) {
	return dc.ReadMode(ctx, s.store())
}
func (s *Service) setDispatchMode(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	mc, err := dc.PrepareModeChange(ctx, s.store(), raw)
	if err != nil {
		return nil, err
	}
	if mc.Unchanged() {
		return &ownChange{summary: "Dispatch policy unchanged"}, nil
	}
	return &ownChange{cardText: func(l i18n.Lang) string { return dc.ModeChangeCard(l, mc.Before(), mc.After()) }, preview: &settingChangePreview{before: mc.Before(), after: mc.After()}, apply: mc.Apply()}, nil
}

// The managed rulebooks' side of the root package (#7891, internal/assistant/rulebooks): the component and the
// forwarders by which the settings tool and the rest of the root read it. rulebooksRef is the Service's
// rulebooksComponent field: the rulebooks component and the tone cards (tonecards), each made at its first use.
type rulebooksRef struct {
	atomic.Pointer[rulebooks.Component]
	tone atomic.Pointer[tonecards.Component]
}

// tonecards is the Service's tone cards component (internal/assistant/tonecards), made at its first use.
func (s *Service) tonecards() *tonecards.Component {
	if c := s.rulebooksComponent.tone.Load(); c != nil {
		return c
	}
	c := assembly.NewTonecards(assembly.TonecardsPorts{
		Store:         s.tonecardSets,
		Now:           time.Now,
		Owner:         func(ctx context.Context) string { return strings.TrimSpace(s.hello(ctx).Owner) },
		AssistantName: func(ctx context.Context) string { return s.hello(ctx).AssistantName },
		Lang:          func(ctx context.Context) assistantwire.ToneLang { return assistantwire.ToneLang(s.lang(ctx)) },
		AskOwner:      s.askToneOwner,
		Proposal:      s.toneProposal,
		Changed:       func(context.Context, assistantwire.ToneRevision) {},
		InternalSources: func(ctx context.Context) []string {
			return tonecards.ExtensionSources(ctx, s.ext)
		},
		OwnerDays: func(ctx context.Context, sources []string, chat string, shape assistantwire.ToneChatShape) *int {
			return s.ownerstyle().ChatDays(ctx, sources, chat, shape)
		},
	})
	s.rulebooksComponent.tone.CompareAndSwap(nil, c)
	return s.rulebooksComponent.tone.Load()
}

// rulebooks is the Service's rulebooks component (internal/assistant/rulebooks). A Service gets it at its first use,
// a Service a test builds as a literal too, with the empty views the Service's own field had before the move (#7891).
func (s *Service) rulebooks() *rulebooks.Component {
	if c := s.rulebooksComponent.Load(); c != nil {
		return c
	}
	books := assembly.NewRulebooks(s, assembly.RulebooksPorts{
		NodeCall:       s.nodeCall,
		Running:        func() bool { return s.running.Load() != nil },
		StoreInstalled: s.storeInstalled,
		SavedRulebooks: func(ctx context.Context) []assistantwire.RulebookConfig {
			return s.settings(ctx).Rulebooks
		},
		SavedFactbooks: func(ctx context.Context) []assistantwire.FactbookConfig {
			return s.settings(ctx).Factbooks
		},
		SaveRulebooks: func(ctx context.Context, books []assistantwire.RulebookConfig) error {
			_, err := s.updateSettings(ctx, func(v *Settings) error { v.Rulebooks = books; return nil })
			return err
		},
		SaveFactbooks: func(ctx context.Context, books []assistantwire.FactbookConfig) error {
			_, err := s.updateSettings(ctx, func(v *Settings) error { v.Factbooks = books; return nil })
			return err
		},
		SettingsChanged:  s.settingsChanged,
		OwnMachine:       func(ctx context.Context) string { return s.settings(ctx).MachineID },
		MainConversation: func(ctx context.Context) string { return s.settings(ctx).Main },
		OwnerReader:      s.rulebookOwnerReader,
		IsLeader: func(ctx context.Context, id string) bool {
			return s.supervisionRoleOf(ctx, id).IsLeader()
		},
		DirectionProject:  s.rulebookDirectionProject,
		EntriesReadAccess: func(id string) (bool, bool) { return s.entries().ReadAccess(id) },
		EntriesChanged:    s.rulebookEntriesChanged,
	}).WithAdvisor(s.models(), s.directionLeadIDs, s.directionMachineNow, s.outwardReader)
	s.rulebooksComponent.CompareAndSwap(nil, books)
	return s.rulebooksComponent.Load()
}

// LoadRulebooks are the rulebooks the owner set up (rulebooks.Component.LoadRulebooks).
func (s *Service) LoadRulebooks(ctx context.Context) []assistantwire.RulebookConfig {
	return s.rulebooks().LoadRulebooks(ctx)
}

// The settings assistant.rulebooks and assistant.factbooks, as the settings tool lists them.

func (s *Service) setRulebooks(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return bookChange(s.rulebooks().SetRulebooks(ctx, raw))
}

func (s *Service) setFactbooks(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return bookChange(s.rulebooks().SetFactbooks(ctx, raw))
}

// bookChange is the settings tool's change for a change of the books' settings.
func bookChange(c *rulebooks.Change, err error) (*ownChange, error) {
	if err != nil {
		return nil, err
	}
	summary, cardText, apply := c.Parts()
	return &ownChange{summary: summary, cardText: cardText, apply: apply}, nil
}

func (s *Service) rulebookOwnerReader(ctx context.Context, machine string, session string) bool {
	_, guest, err := s.guestOf(ctx, machine, session)
	return err == nil && !guest && !isOutwardReader(ctx)
}

func (s *Service) rulebookDirectionProject(ctx context.Context, id string) (string, bool) {
	if d, ok, _ := s.directionSnapshot(ctx, id); ok {
		return d.Project, d.EndedAt == nil
	}
	return "", false
}

func (s *Service) rulebookEntriesChanged(ev assistantwire.AssistantEntriesChanged) error {
	publisher, ok := s.hub.(entriesEventPublisher)
	if !ok {
		return nil
	}
	return publisher.EntriesEvent(assistantwire.EventAssistantEntriesChanged, ev)
}
