package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settingcard"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// persona_settings: Persona changes its own settings for the user (docs/assistant/assistant.md "Current structure", the
// "Control Persona itself" row). The assistant's own ("About me", its launcher, "notify tasks the main chat starts only
// in the main chat") are its to read and change; the hub's (the inbox's rules, the blocked Claude config directories,
// mail accounts…) are the hub's settings app's, which asks the user itself (app.tool persona_settings). Reads are free;
// every change is a card on the phone that says what changes (before → after) and is applied only when approved, except
// the exact reversible-setting allowlist when the administrator's manager.json switch is on.

// personaSettingsInput is the complete built-in call, shared by direct and exact-batch execution.
type personaSettingsInput struct {
	Action string          `json:"action"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
	ID     string          `json:"id"` // remove's, as the hub's own settings take it
	// Reason and UserQuote are what the approval card shows besides the change (settingcard): why the
	// assistant asks, and the owner's own words that asked for it. Optional; never the setting's value.
	Reason    string `json:"reason,omitempty"`
	UserQuote string `json:"user_quote,omitempty"`
}

// ownSetting is one of the assistant's own settings persona_settings offers.
type ownSetting struct {
	Setting
	get func(ctx context.Context) (string, error)
	set func(ctx context.Context, v json.RawMessage) (*ownChange, error)
	// cardTitle localizes a dynamic setting's title (direction.<id>.prompt); static keys use settingTitles instead.
	cardTitle func(l i18n.Lang) string
	// toolName is the managed wrapper's card name; empty is persona_settings.
	toolName string
	// change is a setting's other actions (a list's add and remove: tasks.trust), in place of set.
	change func(ctx context.Context, action string, v json.RawMessage) (*ownChange, error)
}

// ownChange is a change waiting for the phone: what the card says and how it is made (none: nothing to change).
type ownChange struct {
	summary  string                   // for the assistant: the change made nothing to do
	cardText func(l i18n.Lang) string // what the card says, in the user's language
	apply    func(ctx context.Context) (string, error)
	// revision is the state revision captured for an exact owner-action batch,
	// when this setter has one. modelProfileWrite marks one catalog increment;
	// later items in that same batch expect the revision advanced by their own
	// predecessors, while an external write still conflicts.
	revision          *int64
	modelProfileWrite bool
	profileAfter      map[string]models.ModelProfile
	// applyChecksProposal marks an apply that re-reads current state and
	// atomically checks the exact card revision itself. Rebuilding such an
	// operation would move its revision baseline forward and hide a conflict.
	applyChecksProposal bool
	// reversible is present only on the audited, exactly restorable settings. Its raw before-image distinguishes an
	// unset pointer from an explicitly saved default; applyAutomatic checks it again under the settings write lock.
	reversible *reversibleSetting
	// decisionClass optionally overrides proto.SettingDecisionClass when a setting's decision class depends on its
	// payload (e.g. standing authorizations adding an outward message or spending grant).
	decisionClass proto.DecisionClass
	// preview carries the full, non-sensitive before/after values for line-level diff preview and full-content
	// inspection on approval cards. Sensitive settings leave preview nil or set redacted: true.
	preview *settingChangePreview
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
}

func settingProposalDigest(key, action, before, after string) string {
	return settings.ProposalDigest(key, action, before, after)
}

func (c *ownChange) effectiveDigest(key, action, cardText string) string {
	if c == nil {
		return ""
	}
	if c.proposalDigest != "" {
		return c.proposalDigest
	}
	if c.preview != nil {
		return settingProposalDigest(key, action, c.preview.before, c.preview.after)
	}
	return settingProposalDigest(key, action, cardText, "")
}

func isSensitiveSettingKey(key string) bool { return settings.SensitiveKey(key) }
func changedExcerpt(before, after string) (string, string) {
	return settings.ChangedExcerpt(before, after)
}
func redactJSONForPreview(raw json.RawMessage) string { return settings.RedactJSONForPreview(raw) }
func redactSensitiveSummary(title, action string) string {
	return settings.RedactSensitiveSummary(title, action)
}

func settingCardToolInput(toolName, key, title, action string, value json.RawMessage, preview *settingChangePreview, sensitive bool) json.RawMessage {
	var p *settings.Preview
	if preview != nil {
		p = settings.NewPreview(preview.before, preview.after, preview.note)
	}
	return settings.CardToolInput(toolName, key, title, action, value, p, sensitive)
}

const autoApproveReversibleSettingsKey = settings.AutoApproveReversibleSettingsKey

func reversibleSettingAutoApproved(key string) bool {
	return settings.ReversibleSettingAutoApproved(key)
}

type reversibleSetting struct {
	before  json.RawMessage
	after   json.RawMessage
	current func(Settings) json.RawMessage
	assign  func(*Settings)
	applied string
}

// reversibleSettingJSON cannot fail for the Boolean pointers and raw module values in the allowlist.
func reversibleSettingJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// card is what the approval card says in l.
func (c *ownChange) card(l i18n.Lang) string {
	if c.cardText != nil {
		return c.cardText(l)
	}
	return c.summary
}

func (s *Service) ownSettings() []ownSetting {
	// A module's setting is listed only while its module is loaded (modules.go): its value stays stored, hidden.
	return slices.DeleteFunc(s.allOwnSettings(), func(o ownSetting) bool {
		_, loaded := s.modules.Setting(o.Key)
		return moduleSettingKeys[o.Key] && !loaded
	})
}

var moduleSettingKeys = map[string]bool{"assistant.briefing_waits": true, weeklyReviewSettingKey: true, modapi.OwnerWordsProgressAwayKey: true, modapi.OwnerWordsTriageEnabledKey: true}

func (s *Service) ownModuleSetting(key, cardKey, applied string) ownSetting {
	return ownSetting{Setting: settings.ManagerEntry(key, []string{"get", "set"}),
		get: s.moduleSettingGet(key), set: s.moduleSettingSet(key, cardKey, applied)}
}

func (s *Service) allOwnSettings() []ownSetting {
	getSet := []string{"get", "set"}
	settings := []ownSetting{
		{Setting: settings.ManagerEntry(outboundPrivacyKey, getSet),
			get: s.outboundPrivacyMode, set: s.setOutboundPrivacy,
			cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-outbound.privacy_title") }},
		{Setting: settings.ManagerEntry(outboundIdentityKey, getSet),
			get: s.outboundIdentity, set: s.setOutboundIdentity},
		s.hiddenDirSetting(),
		s.blockedHerdrSessionsSetting(),
		{Setting: settings.ManagerEntry(modulesKey, getSet),
			get: s.getModuleSwitch, set: s.setModuleSwitch},
		{Setting: settings.ManagerEntry(standingAuthorizationsKey, getSet),
			get: s.getStandingAuthorizations, set: s.setStandingAuthorizations},
		{Setting: settings.ManagerEntry("assistant.notes", getSet),
			get: func(ctx context.Context) (string, error) { return orNone(s.notes(ctx)), nil },
			set: s.setNotes},
		{Setting: settings.ManagerEntry(promptRuntimeSlimKey, getSet),
			get:       func(ctx context.Context) (string, error) { return fmt.Sprint(s.promptRuntimeSlimOn(ctx)), nil },
			set:       s.setPromptRuntimeSlim,
			cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_prompt_runtime_slim") }},
		{Setting: settings.ManagerEntry(conversationTopicsContextKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.conversationTopicsContextOn(ctx)), nil },
			set: s.setConversationTopicsContext,
			cardTitle: func(l i18n.Lang) string {
				return i18n.T(l, "assistant-settings_tool.title_conversation_topics_context")
			}},
		{Setting: settings.ManagerEntry("assistant.main_tasks_quiet", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainTasksQuiet(ctx)), nil },
			set: s.setMainTasksQuiet},
		{Setting: settings.ManagerEntry("assistant.approval_mirror_main", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.approvalMirrorMain(ctx)), nil },
			set: s.setApprovalMirrorMain},
		{Setting: settings.ManagerEntry(approvalPlainExplainKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.approvalPlainExplainOn(ctx)), nil },
			set: s.setApprovalPlainExplain},
		{Setting: settings.ManagerEntry(settings.PromptWorkerSlimKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.promptWorkerSlimOn(ctx)), nil },
			set: s.setPromptWorkerSlim},
		{Setting: settings.ManagerEntry("assistant.start_requested_tasks", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.startRequestedTasks(ctx)), nil },
			set: s.setStartRequestedTasks},
		{Setting: settings.ManagerEntry("assistant.supervised_tasks_quiet_unread", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.supervisedTasksQuietUnread(ctx)), nil },
			set: s.setSupervisedTasksQuietUnread},
		{Setting: settings.ManagerEntry("assistant.idle_auto_compact", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.idleAutoCompact(ctx)), nil },
			set: s.setIdleAutoCompact},
		{Setting: settings.ManagerEntry("assistant.idle_auto_compact_minutes", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.idleAutoCompactMinutes(ctx)), nil },
			set: s.setIdleAutoCompactMinutes},
		{Setting: settings.ManagerEntry("assistant.idle_auto_compact_tokens", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.idleAutoCompactTokens(ctx)), nil },
			set: s.setIdleAutoCompactTokens},
		{Setting: settings.ManagerEntry("assistant.main_auto_compact_tokens", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainAutoCompactTokens(ctx)), nil },
			set: s.setMainAutoCompactTokens},
		{Setting: settings.ManagerEntry("assistant.agy_idle_auto_compact", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agyIdleAutoCompact(ctx)), nil },
			set: s.setAgyIdleAutoCompact},
		{Setting: settings.ManagerEntry("assistant.agy_idle_auto_compact_minutes", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agyIdleAutoCompactMinutes(ctx)), nil },
			set: s.setAgyIdleAutoCompactMinutes},
		{Setting: settings.ManagerEntry("assistant.agy_idle_auto_compact_tokens", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agyIdleAutoCompactTokens(ctx)), nil },
			set: s.setAgyIdleAutoCompactTokens},
		{Setting: settings.ManagerEntry("assistant.idle_release_minutes", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.idleReleaseMinutes(ctx)), nil },
			set: s.setIdleReleaseMinutes},
		{Setting: settings.ManagerEntry(readonlyModeKey, getSet),
			get: func(ctx context.Context) (string, error) { return readonlyModeOf(s.settings(ctx)), nil },
			set: s.setReadonlyMode},
		{Setting: settings.ManagerEntry(orchestrationPolicyKey, getSet),
			get: func(ctx context.Context) (string, error) { return orchestrationPolicyOf(s.settings(ctx)), nil },
			set: s.setOrchestrationPolicy},
		{Setting: settings.ManagerEntry(settings.ModelLedBundleKey, []string{"get"}),
			get: func(ctx context.Context) (string, error) {
				snap, err := s.readModelLedBundleSnapshot(ctx)
				if err != nil {
					return "", err
				}
				return settings.FormatModelLedBundleToolPreview(settings.BuildModelLedBundlePreview(snap))
			}},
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
		{Setting: settings.ManagerEntry("assistant.task_workspace_preference", getSet),
			get: func(ctx context.Context) (string, error) { return s.taskWorkspacePreference(ctx), nil },
			set: s.setTaskWorkspacePreference},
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
		{Setting: settings.ManagerEntry("assistant.kb_topics", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.kbTopics(ctx)), nil },
			set: s.setKBTopics},
		{Setting: settings.ManagerEntry("assistant.main_background_folded", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainBackgroundFolded(ctx)), nil },
			set: s.setMainBackgroundFolded},
		{Setting: settings.ManagerEntry("assistant.fold_routine_relay_replies", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).foldRoutineRelayReplies()), nil
			},
			set: s.setFoldRoutineRelayReplies},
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
		{Setting: settings.ManagerEntry("assistant.delivery_gate", getSet),
			get: func(ctx context.Context) (string, error) { return s.deliveryGate(ctx), nil },
			set: s.setDeliveryGate},
		{Setting: settings.ManagerEntry("assistant.done_needs_delivery", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.doneNeedsDelivery(ctx)), nil },
			set: s.setDoneNeedsDelivery},
		{Setting: settings.ManagerEntry("assistant.review_sample_percent", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.reviewSamplePercent(ctx)), nil },
			set: s.setReviewSamplePercent},
		{Setting: settings.ManagerEntry("assistant.leaders", getSet),
			get: s.getLeaders,
			set: s.setLeaders},
		s.ownModuleSetting("assistant.briefing_waits", "change_briefing_waits", "assistant.briefing_waits updated; the next briefing's deterministic wait lists use it."),
		s.ownModuleSetting(weeklyReviewSettingKey, "change_weekly_review", weeklyReviewSettingKey+" updated; the next weekly review follows it."),
		s.ownModuleSetting(modapi.OwnerWordsProgressAwayKey, "change_progress_away", modapi.OwnerWordsProgressAwayKey+" updated."),
		s.ownModuleSetting(modapi.OwnerWordsTriageEnabledKey, "change_owner_words_triage", modapi.OwnerWordsTriageEnabledKey+" updated."),
		{Setting: settings.ManagerEntry("assistant.interject_background", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.interjectBackground(ctx)), nil },
			set: s.setInterjectBackground},
		{Setting: settings.ManagerEntry("assistant.claude_interactive", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.claudeInteractive(ctx)), nil },
			set: s.setClaudeInteractive},
		{Setting: settings.ManagerEntry("assistant.load_all_tools", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.loadAllTools(ctx)), nil },
			set: s.setLoadAllTools},
		{Setting: settings.ManagerEntry("assistant.tool_folding", getSet), get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.ToolFoldingOn(ctx)), nil }, set: s.setToolFolding},
		{Setting: settings.ManagerEntry("assistant.tool_folding_sensitive", getSet), get: func(ctx context.Context) (string, error) { return s.ToolFoldingSensitiveMode(ctx), nil }, set: s.setToolFoldingSensitive},
		{Setting: settings.ManagerEntry("assistant.agent_tasks", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agentTasks(ctx)), nil },
			set: s.setAgentTasks},
		{Setting: settings.ManagerEntry("assistant.task_lessons", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.taskLessons(ctx)), nil },
			set: s.setTaskLessons},
		{Setting: settings.ManagerEntry("assistant.memory_dreaming", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.memoryDreaming(ctx)), nil },
			set: s.setMemoryDreaming},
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
		{Setting: settings.ManagerEntry(promptContextDedupKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.promptContextDedupOn(ctx)), nil },
			set: s.setPromptContextDedup},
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
		{Setting: settings.ManagerEntry("assistant.chat_reply_relay", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(chatReplyRelayOn(s.settings(ctx))), nil
			},
			set: s.setChatReplyRelay},
		s.chatReplyMutedChatsSetting(),
		{Setting: settings.ManagerEntry("assistant.launcher", getSet),
			get: s.getLauncher,
			set: s.setLauncher},
		{Setting: settings.ManagerEntry("assistant.limit_fallbacks", getSet),
			get: s.getLimitFallbacks,
			set: s.setLimitFallbacks},
		{Setting: settings.ManagerEntry("assistant.rulebooks", getSet),
			get: s.getRulebooks,
			set: s.setRulebooks},
		{Setting: settings.ManagerEntry("assistant.factbooks", getSet),
			get: s.getFactbooks,
			set: s.setFactbooks},
		{Setting: settings.ManagerEntry("assistant.machine_fallbacks", getSet),
			get: s.getMachineFallbacks,
			set: s.setMachineFallbacks},
		{Setting: settings.ManagerEntry("assistant.machine_fallback_minutes", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(machineFallbackMinutesOf(s.settings(ctx))), nil
			},
			set: s.setMachineFallbackMinutes},
		{Setting: settings.ManagerEntry(modelProfileBindingsKey, getSet),
			get: s.getModelProfileBindings,
			set: s.setModelProfileBindings},
		{Setting: settings.ManagerEntry("model_profiles.tiers", getSet),
			get: s.getModelTiers,
			set: s.setModelTiers},
		{Setting: settings.ManagerEntry(admissionSettingsKey, getSet),
			get: s.getAdmission,
			set: s.setAdmission},
		// Dashboards (#15017, views/pages_tool.go): read only. The owner turns it on in Settings › Assistant; a change from
		// here would be a phone card the card ledger counts as a bug.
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
		s.trustSetting(),
		s.urgentRulesSetting(), // urgent_call_rules.go
	}
	return append(settings, s.idleAutoRotateSettings(getSet)...)
}

func (s *Service) managedOwnSettings(ctx context.Context) []ownSetting {
	own := append(s.ownSettings(), s.modelGroupOwnSettings()...)
	return append(own, s.directionOwnSettings(ctx)...)
}

func (s *Service) lookupManagedOwnSetting(ctx context.Context, key string) (ownSetting, bool, error) {
	for _, setting := range s.managedOwnSettings(ctx) {
		if setting.Key == key {
			return setting, true, nil
		}
	}
	return s.orphanTaskOwnSetting(ctx, key)
}

func (s *Service) checkPersonaSettingLocation(ctx context.Context, call ToolCall, a personaSettingsInput) error {
	if a.Key == standingAuthorizationsKey && a.Action == "set" && (call.SessionID == "" || call.SessionID != s.settings(ctx).Main || call.MachineID != s.settings(ctx).MachineID) {
		return errors.New("only the main conversation may change standing authorizations")
	}
	if _, ok := directionPromptSettingID(a.Key); ok && a.Action == "set" && (call.SessionID == "" || call.SessionID != s.settings(ctx).Main) {
		return errors.New("only the main conversation may change direction prompts")
	}
	if _, ok := directionAutoReviewPolicySettingID(a.Key); ok && a.Action == "set" && (call.SessionID == "" || call.SessionID != s.settings(ctx).Main) {
		return errors.New("only the main conversation may change direction auto-review policies")
	}
	return nil
}

func (s *Service) toolPersonaSettings(ctx context.Context, call ToolCall, args json.RawMessage) proto.ToolResult {
	if batchReq, isBatch, err := settings.ParseBatchRequest(args); err != nil {
		return proto.TextResult(fmt.Sprintf("invalid arguments: %v", err), true)
	} else if isBatch {
		call.Arguments = args
		return s.runBatchPersonaSettings(ctx, call, batchReq)
	}
	var a personaSettingsInput
	if err := json.Unmarshal(args, &a); err != nil {
		return proto.TextResult(fmt.Sprintf("invalid arguments: %v", err), true)
	}
	if a.Action == "remove" && len(a.Value) == 0 && a.ID != "" {
		a.Value, _ = json.Marshal(a.ID)
	}
	call.Arguments = args
	return settings.Tool(ctx, settingsHost{s, s}, call, a.Action, func() (proto.ToolResult, bool) {
		return s.managedSettingTool(ctx, call, a)
	})
}

func settingCardTitle(o ownSetting, l i18n.Lang) string {
	if o.cardTitle != nil {
		return o.cardTitle(l)
	}
	if k, ok := settingTitles[o.Key]; ok {
		return i18n.T(l, "assistant-settings_tool."+k)
	}
	return o.Title
}

func (s *Service) batchSettingsHooks(call ToolCall) settings.BatchHooks {
	return settings.NewBatchHooks(
		func(ctx context.Context) context.Context {
			s.prefs.mu.Lock()
			s.prefs.at = time.Time{}
			s.prefs.mu.Unlock()
			return models.WithOwnerProfilePlan(ctx)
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
	)
}

func (s *Service) missingManagedSettingErr(key string) error {
	if _, ok := directionPromptSettingID(key); ok {
		return errNoDirection
	}
	if _, ok := directionAutoReviewPolicySettingID(key); ok {
		return errNoDirection
	}
	if moduleSettingKeys[key] {
		return unavailableModuleSetting(key)
	}
	return nil
}

func (s *Service) prepareManagedSettingForBatch(ctx context.Context, action, key string, value json.RawMessage, l i18n.Lang) (settings.PreparedSetting, error) {
	o, found, err := s.lookupManagedOwnSetting(ctx, key)
	if err != nil {
		return settings.PreparedSetting{}, err
	}
	if !found {
		if err := s.missingManagedSettingErr(key); err != nil {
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
		if err := advanceOwnerProfilePlan(ctx, ownerBuiltinPreparation{revision: ch.revision, modelProfileWrite: true, profileAfter: ch.profileAfter}); err != nil {
			return settings.PreparedSetting{}, err
		}
	}
	proposal := ch.card(l)
	digest := ch.effectiveDigest(o.Key, action, proposal)
	sensitive := isSensitiveSettingKey(o.Key) || (ch.preview != nil && ch.preview.redacted)
	title := settingCardTitle(o, l)
	cardSummary := proposal
	if sensitive {
		cardSummary = redactSensitiveSummary(title, action)
	}
	var prev *settings.Preview
	if ch.preview != nil {
		prev = settings.NewPreview(ch.preview.before, ch.preview.after, ch.preview.note)
	}
	class := ch.decisionClass
	if !class.Valid() {
		class = proto.SettingDecisionClass(o.Key, action, false)
	}
	return settings.NewPreparedSetting(settings.NewBatchCardEntry(title, o.Key, action, cardSummary, value, prev, sensitive, digest), class, ch.applyChecksProposal, ch.apply), nil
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
	if a.Action == "set" || a.Action == "add" || a.Action == "remove" {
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
	if err := s.missingManagedSettingErr(a.Key); err != nil {
		return proto.TextResult(err.Error(), true), true
	}
	return proto.ToolResult{}, false
}

// settingCardWait is how long a change's approval card waits for the user before it expires (and changes nothing).
var settingCardWait = 15 * time.Minute

// prepareOwnSettingAction runs a setter's validation without publishing a card or writing anything.
func (s *Service) prepareOwnSettingAction(ctx context.Context, o ownSetting, action string, value json.RawMessage) (*ownChange, error) {
	switch {
	case action == "set" && o.set != nil:
		return o.set(ctx, value)
	case action != "set" && o.change != nil && slices.Contains(o.Actions, action):
		return o.change(ctx, action, value)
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
	sensitive := isSensitiveSettingKey(o.Key) || (change.preview != nil && change.preview.redacted)
	title := settingCardTitle(o, l)
	cardSummary := proposal
	if sensitive {
		cardSummary = redactSensitiveSummary(title, action)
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
	toolName := o.toolName
	if toolName == "" {
		toolName = "persona_settings"
	}
	shown := settingCardToolInput(toolName, o.Key, title, action, value, change.preview, sensitive)
	now := time.Now().UTC()
	if action == "set" && s.hello(ctx).Assistant.AutoApproveReversibleSettings && reversibleSettingAutoApproved(o.Key) && change.reversible != nil {
		return s.applyAutomaticReversibleSetting(ctx, call, o.Key, cardSummary, change.reversible)
	}
	class := change.decisionClass
	if !class.Valid() {
		class = proto.SettingDecisionClass(o.Key, action, false)
	}
	card := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: call.MachineID, SessionID: call.SessionID,
		Kind: proto.IxPermission, ToolName: toolName, Summary: cardSummary + settingcard.Text(ctx, l, title, o.Key, class, sensitive),
		ToolInput: shown, SessionTitle: "Persona",
		DecisionClass: class, CreatedAt: now, ExpiresAt: now.Add(settingCardWait)}
	replacement := call.MachineID + "\x00" + call.SessionID + "\x00setting\x00" + o.Key
	deniedText := "The user declined the change: nothing changed."
	unansweredText := prompts.RenderSettingUnanswered()
	op := approvalops.Operation{
		Replacement: replacement,
		Denied:      deniedText,
		Unanswered:  unansweredText,
		Durable:     s.buildAssistantSettingDurable(call, toolName, action, o.Key, value, l, proposal, expectedDigest, sensitive, change.applyChecksProposal, card, replacement, deniedText, unansweredText),
		Apply: func(ctx context.Context, _ proto.Resolution) (string, error) {
			if change.applyChecksProposal {
				// This apply already re-reads and compares the approved revision
				// under its state lock; do not rebase it onto a newer revision.
				return change.apply(ctx)
			}
			// Rebuild from current state: only the exact complete proposal the owner
			// approved may execute, checked against both visible summary and full-content digest.
			fresh, err := s.prepareOwnSettingAction(ctx, o, action, value)
			if err != nil {
				// The setter only rebuilds and validates a fresh operation here;
				// fresh.apply below is the first possible side effect.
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
		},
	}
	return settings.Confirm(ctx, settingsHost{s, s}, card, op)
}

// applyAutomaticReversibleSetting records through the guarded history writer and saves under the settings owner's lock.
func (s *Service) applyAutomaticReversibleSetting(ctx context.Context, call ToolCall, key, proposal string, r *reversibleSetting) (string, error) {
	writer, ok := s.fleetStore().(resolvedInteractionInserter)
	if !ok {
		return "", fmt.Errorf("%w: this store cannot record a reversible-setting decision and outcome", approvalops.ErrNotApplied)
	}
	card := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: call.MachineID, SessionID: call.SessionID,
		Private: s.justMeNow(call.MachineID, call.SessionID), Summary: proposal}
	err := settings.ApplyReversible(ctx, writer, card, key, r.before, r.after, s.logf, func(ctx context.Context) error {
		_, err := s.updateSettingsChecked(ctx, func(v *Settings) error {
			r.assign(v)
			return nil
		}, func(v Settings) error {
			if !bytes.Equal(r.current(v), r.before) {
				return fmt.Errorf("%w: %s changed concurrently", approvalops.ErrStale, key)
			}
			return nil
		})
		return err
	})
	if err != nil {
		return "", err
	}
	s.settingsChanged(ctx)
	return r.applied, nil
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（无）"
	}
	return s
}

// settingTitles supplies localized titles for approval cards.
var settingTitles = settings.CardTitleKeys

// dashboardsSettingKey is the Dashboards switch as persona_settings names it (Settings.Dashboards, `dashboards` in
// GET/PUT /api/v1/assistant).
const dashboardsSettingKey = "assistant.dashboards"

const promptContextDedupKey = "assistant.prompt_context_dedup"

const (
	todosV2AutoSeenSettingKey            = "assistant.todos_v2_auto_seen"
	todosV2PendingReviewSLASettingKey    = "assistant.todos_v2_pending_review_sla_hours"
	todosV2CanWaitSLASettingKey          = "assistant.todos_v2_can_wait_sla_hours"
	todosV2FoldChildrenSettingKey        = "assistant.todos_v2_fold_children"
	todosV2QuietHoursSettingKey          = "assistant.todos_v2_quiet_hours"
	todosV2DigestWindowMinutesSettingKey = "assistant.todos_v2_digest_window_minutes"
	memoryExtensionStandingSettingKey    = "assistant.memory_extension_standing_bytes"
	memoryEntityNonMainSettingKey        = "assistant.memory_entity_non_main"
)

// memoryExtensionStandingBytesInvalid is the refusal of a standing budget that is not one of
// memoryExtensionStandingOptions, from PUT /api/v1/assistant and persona_settings alike.
const memoryExtensionStandingBytesInvalid = "memory_extension_standing_bytes must be 4096, 8192 or 16384 (bytes: 4 KB, 8 KB or 16 KB)"

// clipped is a value as the card shows it, in l.
func clipped(l i18n.Lang, s string) string {
	return settings.ClipCardValue(l, s)
}

func (s *Service) setIdleAutoCompact(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_idle_auto_compact")
	}
	return s.setBoolSetting(ctx, raw, s.idleAutoCompact, i18n.T(s.lang(ctx), "assistant-settings_tool.idle_auto_compact_unchanged"), func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_idle_auto_compact", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.IdleAutoCompact },
		"Idle compaction setting saved (%v).")
}

func (s *Service) setIntSetting(ctx context.Context, raw json.RawMessage, valid func(int) bool, badKey string, before int, unchanged bool, unchangedKey, changeKey string, tokenFormat bool, field func(*Settings) **int, savedKey string) (*ownChange, error) {
	var value int
	if err := json.Unmarshal(raw, &value); err != nil || !valid(value) {
		return nil, i18n.Err(badKey)
	}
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
		if _, err := s.updateSettings(ctx, func(v *Settings) error { *field(v) = &value; return nil }); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return i18n.T(s.lang(ctx), savedKey), nil
	}}, nil
}

func (s *Service) setIdleAutoCompactMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, func(v int) bool { return v >= minIdleAutoCompactMinutes && v <= maxIdleAutoCompactMinutes },
		"assistant-settings_tool.bad_idle_auto_compact_minutes", s.idleAutoCompactMinutes(ctx), true, "assistant-settings_tool.idle_auto_compact_unchanged", "assistant-settings_tool.change_idle_auto_compact_minutes", false,
		func(v *Settings) **int { return &v.IdleAutoCompactMinutes }, "assistant-settings_tool.idle_auto_compact_saved")
}

func (s *Service) setIdleAutoCompactTokens(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	// Saving the default is a change while unset: a saved value is also the main chat's release-time threshold.
	return s.setIntSetting(ctx, raw, func(v int) bool { return v >= minIdleAutoCompactTokens && v <= maxIdleAutoCompactTokens },
		"assistant-settings_tool.bad_idle_auto_compact_tokens", s.idleAutoCompactTokens(ctx), s.settings(ctx).IdleAutoCompactTokens != nil, "assistant-settings_tool.idle_auto_compact_unchanged", "assistant-settings_tool.change_idle_auto_compact_tokens", true,
		func(v *Settings) **int { return &v.IdleAutoCompactTokens }, "assistant-settings_tool.idle_auto_compact_saved")
}

func (s *Service) setMainAutoCompactTokens(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var n *int
	if err := json.Unmarshal(raw, &n); err != nil || n == nil || !validMainAutoCompactTokens(*n) {
		return nil, i18n.Err("assistant-settings_tool.bad_main_auto_compact_tokens")
	}
	value := *n
	before := s.mainAutoCompactTokens(ctx)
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
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_main_auto_compact_tokens", i18n.Args{"before": label(l, before), "after": label(l, value)})
	}, apply: func(ctx context.Context) (string, error) {
		if _, err := s.updateSettings(ctx, func(v *Settings) error {
			if value == 0 {
				v.MainAutoCompactTokens = nil
			} else {
				v.MainAutoCompactTokens = &value
			}
			return nil
		}); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_tokens_saved"), nil
	}}, nil
}

func (s *Service) setAgyIdleAutoCompact(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_agy_idle_auto_compact")
	}
	before := s.agyIdleAutoCompact(ctx)
	change, err := s.setBoolSetting(ctx, raw, s.agyIdleAutoCompact, i18n.T(s.lang(ctx), "assistant-settings_tool.agy_idle_auto_compact_unchanged"), func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_agy_idle_auto_compact", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.AgyIdleAutoCompact },
		"Antigravity idle compaction setting saved (%v).")
	if err == nil && change != nil && change.apply != nil {
		orig := change.apply
		after := *value
		change.apply = func(ctx context.Context) (string, error) {
			out, aerr := orig(ctx)
			if aerr == nil && before != after {
				s.logf("assistant: agy_idle_auto_compact changed: %v -> %v (via persona_settings)", before, after)
			}
			return out, aerr
		}
	}
	return change, err
}

func (s *Service) setAgyIdleAutoCompactMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, assistantwire.AgyIdleMinutesValid,
		"assistant-settings_tool.bad_agy_idle_auto_compact_minutes", s.agyIdleAutoCompactMinutes(ctx), true, "assistant-settings_tool.agy_idle_auto_compact_unchanged", "assistant-settings_tool.change_agy_idle_auto_compact_minutes", false,
		func(v *Settings) **int { return &v.AgyIdleAutoCompactMinutes }, "assistant-settings_tool.agy_idle_auto_compact_saved")
}

func (s *Service) setAgyIdleAutoCompactTokens(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, assistantwire.AgyIdleTokensValid,
		"assistant-settings_tool.bad_agy_idle_auto_compact_tokens", s.agyIdleAutoCompactTokens(ctx), true, "assistant-settings_tool.agy_idle_auto_compact_unchanged", "assistant-settings_tool.change_agy_idle_auto_compact_tokens", true,
		func(v *Settings) **int { return &v.AgyIdleAutoCompactTokens }, "assistant-settings_tool.agy_idle_auto_compact_saved")
}

func (s *Service) setIdleReleaseMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, func(v int) bool { return v >= minIdleReleaseMinutes && v <= maxIdleReleaseMinutes },
		"assistant-settings_tool.bad_idle_release_minutes", s.idleReleaseMinutes(ctx), true, "assistant-settings_tool.idle_release_unchanged", "assistant-settings_tool.change_idle_release_minutes", false,
		func(v *Settings) **int { return &v.IdleReleaseMinutes }, "assistant-settings_tool.idle_release_saved")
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
	shownBefore, shownAfter := changedExcerpt(before, text)
	return &ownChange{
		preview:        &settingChangePreview{before: before, after: text},
		proposalDigest: settingProposalDigest("assistant.notes", "set", before, text),
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_notes", i18n.Args{"before": clipped(l, shownBefore), "after": clipped(l, shownAfter)})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettingsChecked(ctx, func(v *Settings) error {
				v.Notes = &text
				return nil
			}, func(v Settings) error {
				current := strings.TrimSpace(s.hello(ctx).OwnerNotes)
				if v.Notes != nil {
					current = strings.TrimSpace(*v.Notes)
				}
				if current != before {
					return fmt.Errorf("%w: assistant.notes changed concurrently", approvalops.ErrStale)
				}
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return "关于我 updated; new conversations read it (this one keeps what it started with).", nil
		}}, nil
}

// setBoolSetting changes one of the assistant's on/off settings: v is the new value, current reads it, unchanged is
// the summary when v is what it already is, card the approval card's text (before → after, each "on" or "off" in the
// card's language), field where Settings keeps it, and applied the tool's answer once it is (a format of the value).
func (s *Service) setBoolSetting(ctx context.Context, v json.RawMessage, current func(context.Context) bool, unchanged string,
	card func(l i18n.Lang, before, after string) string, field func(*Settings) **bool, applied string) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, current, unchanged, card, func(v *Settings, on bool) { *field(v) = &on }, applied)
}

// setBoolSettingWith is setBoolSetting for a setting kept some other way than a *bool (write stores on).
func (s *Service) setBoolSettingWith(ctx context.Context, v json.RawMessage, current func(context.Context) bool, unchanged string,
	card func(l i18n.Lang, before, after string) string, write func(v *Settings, on bool), applied string) (*ownChange, error) {
	var on bool
	if err := json.Unmarshal(v, &on); err != nil {
		return nil, errors.New("value must be true or false")
	}
	before := current(ctx)
	if on == before {
		return &ownChange{summary: unchanged}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	return &ownChange{cardText: func(l i18n.Lang) string { return card(l, i18n.T(l, word[before]), i18n.T(l, word[on])) },
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { write(v, on); return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf(applied, on), nil
		}}, nil
}

// setReversibleBoolSetting is deliberately separate from setBoolSetting: only the two display-only candidates accept
// null as raw unset, and only while the administrator switch is on. Switch-on changes compare raw state so an explicit
// default and unset remain exactly restorable even when their effective values match. Switch-off keeps the legacy
// decoder (including null as false) and effective-value no-op.
func (s *Service) setReversibleBoolSetting(ctx context.Context, v json.RawMessage, defaultValue bool,
	current func(context.Context) bool, unchanged string, card func(l i18n.Lang, before, after string) string,
	field func(*Settings) **bool, applied string) (*ownChange, error) {
	auto := s.hello(ctx).Assistant.AutoApproveReversibleSettings
	var next *bool
	if err := json.Unmarshal(v, &next); err != nil {
		return nil, errors.New("value must be true or false")
	}
	if next == nil && !auto {
		next = new(bool) // encoding/json historically decoded null into a non-pointer false for these two settings.
	}
	before := current(ctx)
	after := defaultValue
	if next != nil {
		after = *next
	}
	saved := s.settings(ctx)
	beforeRaw := reversibleSettingJSON(*field(&saved))
	if auto {
		if bytes.Equal(beforeRaw, reversibleSettingJSON(next)) {
			return &ownChange{summary: unchanged}, nil
		}
	} else if after == before {
		return &ownChange{summary: unchanged}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	return &ownChange{
		cardText: func(l i18n.Lang) string { return card(l, i18n.T(l, word[before]), i18n.T(l, word[after])) },
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { *field(v) = next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf(applied, after), nil
		},
		reversible: &reversibleSetting{
			before: beforeRaw,
			after:  reversibleSettingJSON(next),
			current: func(v Settings) json.RawMessage {
				return reversibleSettingJSON(*field(&v))
			},
			assign:  func(v *Settings) { *field(v) = next },
			applied: fmt.Sprintf(applied, after),
		},
	}, nil
}

func (s *Service) setMainTasksQuiet(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.mainTasksQuiet, "「主对话派的任务只在主对话里通知」没有变化", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_main_tasks_quiet", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MainTasksQuiet },
		"assistant.main_tasks_quiet is %v for tasks opened from now on (existing ones keep theirs).")
}

func (s *Service) setSupervisedTasksQuietUnread(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(v, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_supervised_tasks_quiet_unread")
	}
	return s.setBoolSetting(ctx, v, s.supervisedTasksQuietUnread, i18n.T(s.lang(ctx), "assistant-settings_tool.supervised_tasks_quiet_unread_unchanged"), func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_supervised_tasks_quiet_unread", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.SupervisedTasksQuietUnread },
		"assistant.supervised_tasks_quiet_unread is %v now.")
}

const promptRuntimeSlimKey = "assistant.prompt_runtime_slim"

func (s *Service) promptRuntimeSlimOn(ctx context.Context) bool {
	return settings.BoolOn(s.settings(ctx).PromptRuntimeSlim)
}

func (s *Service) setPromptRuntimeSlim(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, errors.New("value must be true or false")
	}
	return s.setBoolSetting(ctx, raw, s.promptRuntimeSlimOn, promptRuntimeSlimKey+" is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_prompt_runtime_slim", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.PromptRuntimeSlim }, promptRuntimeSlimKey+" is %v.")
}

const conversationTopicsContextKey = "assistant.conversation_topics_context"

// conversationTopicsContextOn reports whether open conversation topics are added to the model's context (#24589).
func (s *Service) conversationTopicsContextOn(ctx context.Context) bool {
	return settings.BoolOn(s.settings(ctx).ConversationTopicsContext)
}

func (s *Service) setConversationTopicsContext(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, errors.New("value must be true or false")
	}
	return s.setBoolSetting(ctx, raw, s.conversationTopicsContextOn, conversationTopicsContextKey+" is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_conversation_topics_context", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.ConversationTopicsContext }, conversationTopicsContextKey+" is %v.")
}

const approvalPlainExplainKey = "assistant.approval_plain_explain"

func (s *Service) approvalPlainExplainOn(ctx context.Context) bool {
	on := s.settings(ctx).ApprovalPlainExplain
	return on != nil && *on
}

func (s *Service) setApprovalPlainExplain(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return nil, errors.New("value must be true or false")
	}
	return s.setBoolSetting(ctx, v, s.approvalPlainExplainOn, approvalPlainExplainKey+" is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_approval_plain_explain", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.ApprovalPlainExplain }, approvalPlainExplainKey+" is %v.")
}

func (s *Service) promptWorkerSlimOn(ctx context.Context) bool {
	return settings.BoolOn(s.settings(ctx).PromptWorkerSlim)
}

func (s *Service) setPromptWorkerSlim(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(v, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_prompt_worker_slim")
	}
	return s.setBoolSetting(ctx, v, s.promptWorkerSlimOn, i18n.T(s.lang(ctx), "assistant-settings_tool.prompt_worker_slim_unchanged"), func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_prompt_worker_slim", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.PromptWorkerSlim }, settings.PromptWorkerSlimKey+" is %v for newly started task workers.")
}

func (s *Service) setApprovalMirrorMain(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.approvalMirrorMain, "assistant.approval_mirror_main is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_approval_mirror_main", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.ApprovalMirrorMain },
		"assistant.approval_mirror_main is %v for new cards.")
}

func (s *Service) setStartRequestedTasks(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.startRequestedTasks, "「我在对话里说过的，直接开始」没有变化", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_start_requested_tasks", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.StartRequestedTasks },
		"assistant.start_requested_tasks is %v for plans from now on.")
}

func (s *Service) setTaskWorkspacePreference(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !validWorkspacePreference(value) {
		return nil, fmt.Errorf("value must be prefer-existing or prefer-new")
	}
	before := s.taskWorkspacePreference(ctx)
	if before == value {
		return &ownChange{summary: "assistant.task_workspace_preference is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, fmt.Errorf("no database on this manager")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_task_workspace_preference", i18n.Args{"before": before, "after": value})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TaskWorkspacePreference = value; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return "assistant.task_workspace_preference is " + value + " for new task plans", nil
		},
	}, nil
}

func (s *Service) setMainBackgroundFolded(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setReversibleBoolSetting(ctx, v, true, s.mainBackgroundFolded, "assistant.main_background_folded is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_main_background_folded", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MainBackgroundFolded },
		"assistant.main_background_folded is %v; the apps redraw the main conversation with it.")
}

func (s *Service) setFoldRoutineRelayReplies(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return s.settings(ctx).foldRoutineRelayReplies() }, "assistant.fold_routine_relay_replies is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_fold_routine_relay_replies", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.FoldRoutineRelayReplies }, "assistant.fold_routine_relay_replies is %v for routine reports in the main conversation.")
}

func (s *Service) setRecentTaskChats(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setReversibleBoolSetting(ctx, v, false, s.recentTaskChats, "assistant.recent_task_chats is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_recent_task_chats", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.RecentTaskChats },
		"assistant.recent_task_chats is %v; the apps' sidebar Recent follows it on every device.")
}

func (s *Service) setKBTopics(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.kbTopics, "assistant.kb_topics is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_kb_topics", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.KBTopics },
		"assistant.kb_topics is %v from the knowledge base's next round on.")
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
		}}, nil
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
		}}, nil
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
		}}, nil
}

func (s *Service) setInterjectBackground(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.interjectBackground, "assistant.interject_background is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_interject_background", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.InterjectBackground },
		"assistant.interject_background is %v from the next message on.")
}

func (s *Service) setClaudeInteractive(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.claudeInteractive, "assistant.claude_interactive is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_claude_interactive", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.ClaudeInteractive },
		"assistant.claude_interactive is %v from each conversation's next start on.")
}

func (s *Service) setAgentTasks(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.agentTasks, "assistant.agent_tasks is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_agent_tasks", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.AgentTasks },
		"assistant.agent_tasks is %v from the next start, turn end and report on (to-dos made before keep what they have).")
}

func (s *Service) setTaskLessons(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.taskLessons, "assistant.task_lessons is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_task_lessons", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.TaskLessons },
		"assistant.task_lessons is %v from the next accepted task and the next new Agent on (lessons already learned stay on the project's page).")
}

func (s *Service) setMemoryDreaming(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.memoryDreaming, "assistant.memory_dreaming is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_memory_dreaming", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MemoryDreaming },
		"assistant.memory_dreaming is %v from the next idle main-chat check on (existing memory notes stay).")
}

// setMemoryEntityNonMain is the owner switch for entity-triggered memory outside the main conversation
// (memory_entity.go H6). The generic bool path refuses non-boolean values with "value must be true or false".
func (s *Service) setMemoryEntityNonMain(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.memoryEntityNonMainOn, memoryEntityNonMainSettingKey+" is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_memory_entity_non_main", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MemoryEntityNonMain },
		memoryEntityNonMainSettingKey+" is %v from the next message on (entity-mentioned memory also reaches the owner's direction leaders, space/track and ordinary non-main conversations; the main chat is unchanged).")
}

func (s *Service) setCloseEndedTerminals(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.closeEndedTerminals, "assistant.close_ended_terminals is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_close_ended_terminals", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.CloseEndedTerminals },
		"assistant.close_ended_terminals is %v for Agents that end from now on (terminals already left open stay).")
}

// setAgentCardsToOwner is the older on/off form: true is scope off, false is main_only (the default).
// A value already in effect is a no-op, so false leaves supervised or all as it is.
func (s *Service) setAgentCardsToOwner(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.agentCardsToOwner, "assistant.agent_cards_to_owner is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_agent_cards_to_owner", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool {
		v.AgentCardSupervision = "" // the saved switch decides again (agentCardSupervisionOf): true is off, false is main_only
		return &v.AgentCardsToOwner
	}, "assistant.agent_cards_to_owner is %v from the next card on (cards a supervisor held outside this scope are handed to the user now).")
}

// setAgentCardSupervision changes which ordinary Agents' cards go to a supervising conversation first (ask_owner.go).
// The older switch is kept in step (scope == off) for older readers and downgrades.
func (s *Service) setAgentCardSupervision(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var scope string
	if err := json.Unmarshal(v, &scope); err != nil || !slices.Contains(agentCardSupervisionScopes, scope) {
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
	return s.setBoolSetting(ctx, v, s.inboxSignalsOn, "assistant.inbox_signals is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_inbox_signals", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.InboxSignals },
		"assistant.inbox_signals is %v from the next new Inbox message on (signals already waiting go out only while it is on).")
}

func (s *Service) setSupervisionTriage(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.supervisionTriageOn, supervisionTriageSettingKey+" is unchanged",
		func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_supervision_triage", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.SupervisionTriage }, supervisionTriageSettingKey+" is %v.")
}

func (s *Service) promptContextDedupOn(ctx context.Context) bool {
	return s.settings(ctx).promptContextDedupOn()
}

func (s *Service) setPromptContextDedup(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.promptContextDedupOn, promptContextDedupKey+" is unchanged",
		func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_prompt_context_dedup", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.PromptContextDedup }, promptContextDedupKey+" is %v.")
}

// setAutoSupervisionMessages is the older on/off form: true is the mode all, false off. A value already in effect is a
// no-op, so true leaves outcomes as it is.
func (s *Service) setAutoSupervisionMessages(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.autoSupervisionOn, "assistant.auto_supervision_messages is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_auto_supervision_messages", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool {
		v.AutoSupervisionMode = "" // the saved switch decides again (supervisionModeOf): true is all, false off
		return &v.AutoSupervisionMessages
	}, "assistant.auto_supervision_messages is %v now (settingsChanged applies the switch at once; turning it off withdraws what waited, turning it on replays nothing).")
}

// setAutoSupervisionMode changes which automatic supervision messages are sent (supervise_switch.go). The older switch
// is kept in step (mode != off) for older readers and downgrades.
func (s *Service) setAutoSupervisionMode(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var mode string
	if err := json.Unmarshal(v, &mode); err != nil || !slices.Contains(supervisionModes, mode) {
		return nil, errors.New("value must be all, outcomes or off")
	}
	before := s.supervisionMode(ctx)
	if mode == before {
		return &ownChange{summary: "assistant.auto_supervision_mode is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	name := func(l i18n.Lang, m string) string {
		return i18n.T(l, "assistant-settings_tool.auto_supervision_mode_"+m)
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_auto_supervision_mode", i18n.Args{"before": name(l, before), "after": name(l, mode)})
	},
		apply: func(ctx context.Context) (string, error) {
			on := mode != supervisionModeOff
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.AutoSupervisionMode, v.AutoSupervisionMessages = mode, &on
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.auto_supervision_mode is %s now (applied at once; what the new mode drops is withdrawn, nothing withdrawn is replayed).", mode), nil
		}}, nil
}

func (s *Service) setInboxTodoForward(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.inboxTodoForwardOn, "inbox.todo_forward.enabled is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_inbox_todo_forward", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.InboxTodoForward },
		"inbox.todo_forward.enabled is %v from the next Inbox round on.")
}

func (s *Service) setPREventsRouteToAgent(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.prEventsRouteToAgentOn, "assistant.pr_events_route_to_agent is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_pr_events_route_to_agent", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.PREventsRouteToAgent },
		"assistant.pr_events_route_to_agent is %v from the next PR status sweep on.")
}

func (s *Service) setMainSupervisesOwnTasks(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.mainSupervisesOwnTasks, "assistant.main_supervises_own_tasks is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_main_supervises_own_tasks", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MainSupervisesOwnTasks },
		"assistant.main_supervises_own_tasks is %v for the signals raised from now on (open tasks keep running; what the "+
			"background supervisor was already sent it finishes).")
}

func (s *Service) setBackgroundSupervisorKeepsContext(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return backgroundKeepsContext(s.settings(ctx)) },
		"assistant.background_supervisor_keeps_context is unchanged", func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_background_supervisor_keeps_context", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.BackgroundSupervisorKeepsContext },
		"assistant.background_supervisor_keeps_context is %v from the background supervisor's next round (one running now "+
			"finishes as it is).")
}

func (s *Service) setMainHandoffSkipsBackground(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, func(ctx context.Context) bool { return s.settings(ctx).MainHandoffSkipsBackground },
		"assistant.main_handoff_skips_background is unchanged", func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_main_handoff_skips_background", i18n.Args{"before": before, "after": after})
		}, func(v *Settings, on bool) { v.MainHandoffSkipsBackground = on },
		"assistant.main_handoff_skips_background is %v from the next new main conversation (the current one is unchanged).")
}

func (s *Service) setChatReplyRelay(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	ch, err := s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return chatReplyRelayOn(s.settings(ctx)) },
		"assistant.chat_reply_relay is unchanged", func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_chat_reply_relay", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.ChatReplyRelay },
		"assistant.chat_reply_relay is %v from now on.")
	if err != nil || ch == nil || ch.apply == nil {
		return ch, err
	}
	apply := ch.apply
	ch.apply = func(ctx context.Context) (string, error) {
		out, err := apply(ctx)
		if err == nil && !chatReplyRelayOn(s.settings(ctx)) {
			s.dropQueuedChatReplies(ctx, "", time.Time{})
		}
		return out, err
	}
	return ch, nil
}

func (s *Service) setTodosV2AutoSeen(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var mode string
	if err := json.Unmarshal(v, &mode); err != nil {
		return nil, errors.New("todos_v2_auto_seen must be off, subtasks or all_autonomous")
	}
	mode = strings.TrimSpace(mode)
	if !slices.Contains(todosV2AutoSeenModes, mode) {
		return nil, errors.New("todos_v2_auto_seen must be off, subtasks or all_autonomous")
	}
	before := s.settings(ctx).todosV2AutoSeenMode()
	if mode == before {
		return &ownChange{summary: todosV2AutoSeenSettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %s → %s", todosV2AutoSeenSettingKey, before, mode)
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TodosV2AutoSeen = mode; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %s (applies when todos_v2 is enabled).", todosV2AutoSeenSettingKey, mode), nil
		},
	}, nil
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
			return fmt.Sprintf("%s is %d (applies when todos_v2 is enabled).", todosV2PendingReviewSLASettingKey, next), nil
		},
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
			return fmt.Sprintf("%s is %d (applies when todos_v2 is enabled).", todosV2CanWaitSLASettingKey, next), nil
		},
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
			return fmt.Sprintf("%s is %v (applies when todos_v2 is enabled).", todosV2FoldChildrenSettingKey, on), nil
		},
	}, nil
}

func (s *Service) setTodosV2QuietHours(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var rawPtr *string
	if err := json.Unmarshal(v, &rawPtr); err != nil || rawPtr == nil {
		return nil, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)")
	}
	next := strings.TrimSpace(*rawPtr)
	if next != "" {
		if _, ok := parseTodosV2QuietHours(next); !ok {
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
			return fmt.Sprintf("%s is %s (applies when todos_v2 is enabled).", todosV2QuietHoursSettingKey, display(next)), nil
		},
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
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %d → %d", todosV2DigestWindowMinutesSettingKey, before, next)
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateAttentionDigest(ctx, next, false, nil); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %d (applies when todos_v2 is enabled).", todosV2DigestWindowMinutesSettingKey, next), nil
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
	before := s.launcherNow(ctx)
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
	if name == before {
		return &ownChange{summary: "启动器没有变化"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	providers := s.models().ModelProviders(ctx)
	p, err := s.models().ModelPurpose(ctx, "assistant", providers)
	if err != nil {
		return nil, err
	}
	provider, _ := json.Marshal("launcher." + name)
	binding, err := models.PatchModel(p.Override, models.ModelPatch{Provider: provider})
	if err != nil {
		return nil, err
	}
	base, _, err := s.models().ModelBaseline(ctx, p)
	if err != nil {
		return nil, err
	}
	if err := s.models().ValidateModel(ctx, p, models.MergeModel(base, binding), providers); err != nil {
		return nil, err
	}
	rec := models.ModelRecord{Revision: p.Revision, Binding: binding}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_launcher", i18n.Args{"before": before, "after": name})
	},
		apply: func(ctx context.Context) (string, error) {
			if err := s.models().SaveModel(ctx, "assistant", rec); err != nil {
				return "", err
			}
			return "New Persona conversations start with " + name + ".", nil
		}}, nil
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
	return &ownChange{
		cardText: proposal.CardText, apply: proposal.Apply,
		revision: &revision, modelProfileWrite: true, profileAfter: after, applyChecksProposal: true,
	}, nil
}
