package settingsmeta

import (
	"cmp"
	"slices"
	"strconv"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// Sidecar is disabled at its zero value. An adopter must explicitly enable it at the read boundary.
type Sidecar struct {
	enabled bool
	extra   []assistantwire.SettingMetadata
}

func New(enabled bool) Sidecar { return Sidecar{enabled: enabled} }

// NewWithRegistered enables the sidecar and appends metadata entries derived from module-registered settings. The
// entries come from the same modapi.Setting.Meta the manager catalog uses, so a registered key is described once.
func NewWithRegistered(enabled bool, registered []assistantwire.SettingMetadata) Sidecar {
	return Sidecar{enabled: enabled, extra: slices.Clone(registered)}
}

// mergedCatalog returns the static catalog with the registered entries appended, sorted and rehashed. View and
// Compare must use the same merged set so a client comparing a View's own keys and hash sees no drift.
func (s Sidecar) mergedCatalog() assistantwire.SettingsMetadataCatalog {
	view := catalog()
	if len(s.extra) > 0 {
		view.Entries = append(slices.Clone(view.Entries), s.extra...)
		slices.SortFunc(view.Entries, func(a, b assistantwire.SettingMetadata) int { return cmp.Compare(a.Key, b.Key) })
		view.CatalogHash = schemaHash(view.Entries)
	}
	return view
}

// View returns a detached copy of the catalog, or no view when disabled.
func (s Sidecar) View() (assistantwire.SettingsMetadataCatalog, bool) {
	if !s.enabled {
		return assistantwire.SettingsMetadataCatalog{}, false
	}
	view := s.mergedCatalog()
	view.Entries = slices.Clone(view.Entries)
	return view, true
}

const (
	account       = assistantwire.SettingScopeAccount
	device        = assistantwire.SettingScopeDevice
	followAccount = assistantwire.SettingScopeFollowAccount
	basic         = assistantwire.SettingExposureBasic
	advanced      = assistantwire.SettingExposureAdvanced
	experimental  = assistantwire.SettingExposureExperimental
	low           = assistantwire.SettingRiskLow
	medium        = assistantwire.SettingRiskMedium
	high          = assistantwire.SettingRiskHigh

	off = "bool:false"
	on  = "bool:true"
)

// These groups describe the shipped baseline (Guided unless noted), not saved or effective values.
// Tests compare their key set with the private manager registry.
var catalog = sync.OnceValue(func() assistantwire.SettingsMetadataCatalog {
	entries := settings.Described() // the settings their own packages describe
	add := func(scope assistantwire.SettingScope, exposure assistantwire.SettingExposure, risk assistantwire.SettingRisk, baseline assistantwire.SettingDefaultID, keys ...assistantwire.SettingKey) {
		for _, key := range keys {
			entries = append(entries, assistantwire.SettingMetadata{
				Key: key, Scope: scope, Exposure: exposure, Risk: risk, Default: baseline,
				Impact: settings.ManagerEntry(string(key), nil).About,
			})
		}
	}
	assistant := func(exposure assistantwire.SettingExposure, risk assistantwire.SettingRisk, baseline assistantwire.SettingDefaultID, names ...string) {
		for _, name := range names {
			add(account, exposure, risk, baseline, assistantwire.SettingKey("assistant."+name))
		}
	}

	add(followAccount, basic, low, "choice:default", settings.UIPlacementsKey, "web.fonts.sans", "web.fonts.mono")
	add(account, basic, low, off, settings.HideDispatchedAgentsKey)
	add(account, basic, low, off, settings.MemoryTurnDisplayKey)
	add(account, advanced, medium, on, settings.EmptyTurnNudgeKey)
	add(account, advanced, medium, "int:2", settings.EmptyTurnNudgeMaxAttemptsKey)
	add(followAccount, advanced, medium, "empty:list", settings.UIPlacementsUsageKey)
	assistant(experimental, medium, off,
		"wait_until", "conversation_topics_context", "conversation_topics_auto", "prioritize_owner_requests", "main_background_holds_turn", "agent_tasks", "task_lessons", "accept_goal_landing_check", "accept_unlanded_followup_required", "handoff_requires_structure", "supervision_triage", "pr_events_route_to_agent", "urgent_relay", "relay_no_interrupt_owner_turn", "dashboards",
	)
	add(account, experimental, medium, on,
		settings.PromptRuntimeSlimKey, settings.PromptContextDedupKey,
	)
	add(account, experimental, medium, off,
		settings.PromptDirectKey, settings.PromptWorkerSlimKey,
		modapi.OwnerWordsTriageEnabledKey,
		settings.ScheduleConclusionRelayKey, settings.ScheduleLauncherFallbackKey,
		settings.ExternalDeployVerifiersKey,
	)
	assistant(advanced, high, off, "agent_communication", "agent_cards_to_owner", "inbox_signals")
	add(account, advanced, high, off,
		settings.AgentNotesDispatchKey, settings.AgentBackgroundSearchKey, settings.AgentMemorySearchKey, settings.CrossSpaceBorrowKey,
		settings.DoneNeedsDeliveryKey, settings.ParkWatchAutoApproveKey, settings.VisualEvidenceAnyPathKey,
	)
	add(account, advanced, medium, assistantwire.SettingDefaultID("int:"+strconv.Itoa(settings.AgentNotesDispatchBudget(nil))),
		settings.AgentNotesDispatchBytesKey,
	)
	add(account, advanced, medium, assistantwire.SettingDefaultID("int:"+strconv.Itoa(settings.ToolStartupBudget(nil))),
		settings.ToolStartupBudgetBytesKey,
	)
	add(account, advanced, medium, assistantwire.SettingDefaultID("int:"+strconv.Itoa(settings.ToolDiscoveryBudget(nil))),
		settings.ToolDiscoveryBudgetBytesKey,
	)
	add(account, advanced, medium, assistantwire.SettingDefaultID("int:"+strconv.Itoa(settings.PinnedSkillSummaryBudget(nil))),
		settings.PinnedSkillSummaryBytesKey,
	)
	add(account, advanced, medium, assistantwire.SettingDefaultID("int:"+strconv.Itoa(settings.PinnedSkillSummaryItemBudget(nil))),
		settings.PinnedSkillSummaryItemBytesKey,
	)
	assistant(experimental, high, off,
		"space_local_review_enabled", "approval_plain_explain", "autopull_idle_directions", "autopull_replenish_idle_directions", "memory_dreaming", "memory_dreaming_leaders", "chat_reply_relay", "memory_entity_non_main", "memory_applicability", "memory_handoff_standing",
	)
	add(account, experimental, high, off, "inbox.todo_forward.enabled")
	add(account, advanced, medium, off, "tasks.require_owner_acceptance")
	add(account, advanced, medium, "int:10", "inbox.triage_cooldown_minutes")
	add(account, advanced, medium, "int:60", "inbox.recheck_minutes")
	assistant(advanced, high, "choice:rules_and_model", "outbound_privacy")
	assistant(advanced, high, "choice:bot", "outbound_identity")
	assistant(advanced, high, on, "outbound_user_confirm")
	assistant(advanced, high, "choice:off", "outbound_voice_gate")
	assistant(advanced, high, "choice:off", "outbound_compose_mode")
	assistant(advanced, high, "choice:off", "outbound_doc_brief_mode")
	add(account, advanced, medium, "policy:compiled_non_opt_in_modules", "modules")
	assistant(advanced, high, "empty:list", "standing_authorizations", "factbooks", "machine_fallbacks", "daemon_alert_targets")
	assistant(basic, medium, "empty:text", "notes", "todos_v2_quiet_hours")
	add(account, experimental, medium, "choice:inline", settings.ExtensionInstructionsModeKey)
	add(account, advanced, medium, "choice:default", settings.CompactInstructionsModeKey)
	add(account, advanced, medium, "empty:text", settings.CompactInstructionsCustomKey)
	assistant(basic, medium, on, "main_tasks_quiet", "approval_mirror_main")
	assistant(advanced, medium, on,
		"promise_check", "kb_topics", "auto_supervision_messages", "stale_todo_enabled",
	)
	assistant(advanced, high, on, "start_requested_tasks")
	assistant(basic, medium, off, "supervised_tasks_quiet_unread", "fold_routine_relay_replies", "main_background_to_notifications")
	assistant(advanced, medium, "int:0",
		"supervision_batch_minutes", "relay_queue_alert_minutes",
	)
	assistant(advanced, medium, "int:10", "machine_fallback_minutes")
	assistant(advanced, high, "choice:sandbox", "readonly_mode")
	add(account, advanced, high, "choice:default", settings.PermissionTierKey)
	add(account, advanced, high, off, settings.LarkxGuestFullSessionUnrestrictedKey)
	assistant(advanced, high, "choice:guided", "orchestration_policy")
	add(account, advanced, medium, "empty:overrides", settings.CapabilityPinningKey)
	add(account, advanced, low, "none", settings.CapabilityUsageKey)
	assistant(advanced, medium, "int:2", "max_rework_rounds")
	add(account, advanced, high, "int:3", settings.RelayMaxHopsKey)
	add(account, experimental, medium, "empty:object", settings.ReworkEscalationKey)
	add(account, advanced, medium, "empty:object", settings.TerminalCooldownKey, settings.KBRewritePacingKey)
	add(account, advanced, medium, "empty:object", settings.ReportLinesKey)
	add(account, advanced, medium, "empty:object", settings.QuotaRoutingKey)
	assistant(advanced, medium, "choice:prefer-existing", "task_workspace_preference")
	assistant(advanced, medium, "choice:immediate", "agent_reply_wake_default")
	assistant(basic, high, "int:14", "recording_audio_days")
	add(account, basic, high, off, settings.RecordingDayAudioUploadKey)
	assistant(basic, high, "int:0", "recording_text_days", "minutes_days")
	assistant(advanced, high, "int:14", "recording_days")
	assistant(basic, low, on, "main_background_folded", "todos_v2_fold_children")
	assistant(advanced, medium, "int:400000", "main_compact_window")
	assistant(basic, low, off, "recent_task_chats")
	assistant(experimental, low, off, "sidebar_derived_nav")
	assistant(basic, medium, "choice:off", "meeting_attendance_default")
	assistant(basic, high, "choice:device", "meeting_transcription_default")
	add(account, basic, medium, off, settings.MeetingLiveExplainerKey)
	add(account, basic, low, "empty:text", settings.MeetingLiveExplainerContextKey)
	add(account, basic, low, on, settings.MeetingPrivateAskEnabledKey)
	add(account, basic, medium, "choice:direct", settings.MeetingPrivateAskModeKey)
	add(account, advanced, high, "choice:merged", settings.DeliveryGateKey)
	assistant(advanced, medium, "int:100", "review_sample_percent")
	assistant(advanced, medium, "empty:list", "leaders", "limit_fallbacks", "rulebooks")
	add(account, advanced, low, "policy:supervision_thresholds", settings.BriefingWaitsKey)
	add(account, basic, medium, "policy:off_friday_1700_all_sources", settings.WeeklyReviewKey)
	assistant(basic, medium, "int:2", "progress_away_hours")
	add(account, advanced, medium, "int:15", modapi.OwnerWordsTriageEveryKey)
	assistant(advanced, medium, off,
		"background_supervisor_keeps_context", "main_handoff_skips_background", "switch_reference_handoff",
	)
	assistant(advanced, high, "choice:main_only", "agent_card_supervision")
	assistant(advanced, medium, "choice:all", "auto_supervision_mode")
	assistant(advanced, low, on, "main_supervises_own_tasks")
	assistant(advanced, medium, "int:1440", "stale_todo_after_minutes")
	add(account, advanced, medium, "int:360", settings.StaleTodoUnstartedAfterMinutesKey)
	assistant(advanced, medium, "int:4320", "stale_todo_brief_after_minutes")
	assistant(advanced, medium, "int:10080", "stale_todo_owner_after_minutes")
	assistant(advanced, high, "int:0", "question_timeout_minutes")
	assistant(basic, medium, "policy:main_chat_launcher_fallback", "launcher")
	add(account, advanced, high, "policy:profile_binding_inheritance", "model_profiles.bindings")
	add(account, advanced, high, "policy:live_role_defaults", "model_profiles.tiers")
	add(device, advanced, high, off, settings.DiscoveredOptInKey)
	add(account, advanced, high, "empty:list", settings.LaunchersHiddenKey)
	add(followAccount, advanced, high, "policy:platform_admission_limits", "assistant.admission")
	assistant(basic, low, "choice:all_autonomous", "todos_v2_auto_seen")
	assistant(advanced, medium, "int:24", "todos_v2_pending_review_sla_hours")
	assistant(advanced, medium, "int:48", "todos_v2_can_wait_sla_hours")
	assistant(basic, medium, "int:0", "todos_v2_digest_window_minutes")
	assistant(advanced, medium, "int:4096", "memory_extension_standing_bytes")
	add(account, basic, medium, off, settings.UrgentCallOncallEnabledKey)
	add(account, basic, high, off, settings.UrgentCallOncallP0BreakQuietKey)
	add(account, basic, low, "int:3", settings.UrgentCallOncallPushWindowKey)
	add(account, basic, medium, "choice:p1", settings.UrgentCallOncallMinSeverityKey)
	add(account, basic, high, "empty:list", settings.UrgentCallOncallTrustedSendersKey)
	add(account, advanced, medium, "empty:list", settings.UrgentCallOncallTrustedChatsKey)
	add(account, basic, medium, "empty:list", settings.UrgentCallAutoTighteningsKey)
	add(account, advanced, medium, "choice:stable", settings.FeatureChannelKey)
	add(account, basic, medium, "empty:text", settings.TimezoneKey)
	add(account, basic, medium, "empty:list", settings.OwnerAliasesKey)
	add(account, basic, medium, off, settings.NextSuggestionsKey)
	add(account, basic, medium, on, settings.WorkGuideKey, settings.AgentAutoNamingKey)
	add(account, advanced, high, off, settings.RestartAutoResumeKey, settings.SchedulesPausedKey)
	add(account, advanced, high, on, settings.ApprovalInlinePreviewKey)
	add(account, advanced, high, "int:8000", settings.ApprovalInlinePreviewMaxCharsKey)
	add(account, advanced, high, on, settings.InboxTriageEnabledKey, settings.InboxTranslateEnabledKey)
	add(account, advanced, medium, off, settings.SupervisionDigestEnabledKey, settings.SupervisionDirectionDenoiseKey)
	add(account, advanced, high, "policy:disabled_spending_cap", settings.SpendingCapSettingToolKey)
	add(account, advanced, high, "policy:shadow_workflow_budget", settings.WorkflowBudgetSettingToolKey)

	slices.SortFunc(entries, func(a, b assistantwire.SettingMetadata) int { return cmp.Compare(a.Key, b.Key) })
	return assistantwire.SettingsMetadataCatalog{
		Schema: assistantwire.SettingsMetadataSchemaVersion, CatalogHash: schemaHash(entries), Entries: entries,
	}
})
