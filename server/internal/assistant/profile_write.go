package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// putSettings applies the partial profile update for PUT and PATCH /api/v1/assistant.
func (s *Service) putSettings(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change settings"))
		return
	}
	ctx := r.Context()
	var in struct {
		Settings
		ConversationTagFilters       json.RawMessage `json:"conversation_tag_filters"`
		LeaderOrder                  *[]string       `json:"leader_order"`
		ExpectedWorkGuide            *bool           `json:"expected_work_guide"`
		ExpectedTodosV2              *bool           `json:"expected_todos_v2"`
		ExpectedIntegrationsV2       *bool           `json:"expected_integrations_v2"`
		ExpectedAgentsHighlights     *bool           `json:"expected_agents_highlights"`
		ExpectedTimelineHighlights   *bool           `json:"expected_timeline_highlights"`
		ExpectedVisualAnswersDensity *string         `json:"expected_visual_answers_density"`
		ExpectedIntelligentUIV1      *bool           `json:"expected_intelligent_ui_v1"`
		ExpectedVisualAnswersLane2B  *bool           `json:"expected_visual_answers_lane2b"`
		VisualAnswersDensityRaw      json.RawMessage `json:"visual_answers_density"`
		WorkspaceRulesPatch          json.RawMessage `json:"workspace_rules"`
		Permission                   json.RawMessage `json:"default_permission_mode"`
		Readonly                     json.RawMessage `json:"readonly_mode"`
		OrchestrationPolicyRaw       json.RawMessage `json:"orchestration_policy"`
		OwnerWordsTriagePatch        json.RawMessage `json:"owner_words_triage_enabled"`
		// Supervision prompts are saved only after the persona_settings approval. Keep ignoring these keys here.
		LeaderAcceptancePromptIgnored json.RawMessage `json:"leader_acceptance_prompt"`
		AutoReviewFocusPromptIgnored  json.RawMessage `json:"auto_review_focus_prompt"`
		MinutesRetention              json.RawMessage `json:"minutes_days"`
		TranscriptionMode             json.RawMessage `json:"meeting_transcription_default"`
		Glossary                      json.RawMessage `json:"meeting_glossary"`
		TranscriptionExtension        json.RawMessage `json:"meeting_transcription_extension"`
		DictationMode                 json.RawMessage `json:"dictation_transcription_mode"`
		DictationExtension            json.RawMessage `json:"dictation_transcription_extension"`
		TodosV2QuietHoursPatch        json.RawMessage `json:"todos_v2_quiet_hours"`
	}
	var raw json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.OwnerWordsTriagePatch != nil {
		setting, ok := s.modules.Setting(modapi.OwnerWordsTriageEnabledKey)
		if !ok {
			apierr.Write(w, http.StatusBadRequest, unavailableModuleSetting(modapi.OwnerWordsTriageEnabledKey))
			return
		}
		value, err := setting.Check(in.OwnerWordsTriagePatch)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		in.OwnerWordsTriageEnabled = moduleValue(value)
	}
	labsSeen, err := settings.NormalizeLabsSeen(in.LabsSeen)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.LabsSeen != nil {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil && len(fields) == 1 {
			if err := settings.PutLabsSeen(ctx, settingsHost{s, s}, labsSeen); err != nil {
				writeSettingsSaveError(w, err)
			} else {
				apierr.WriteJSON(w, s.view(ctx, false))
			}
			return
		}
	}
	if in.Permission != nil {
		if err := json.Unmarshal(in.Permission, &in.DefaultPermissionMode); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if in.Permission != nil && !slices.Contains(proto.PermissionModes, in.DefaultPermissionMode) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-schedule.bad_permission_mode", i18n.Args{"mode": strconv.Quote(in.DefaultPermissionMode)}))
		return
	}
	tasksKernelTouched := in.TasksKernel.isSet() || jsonHasKey(raw, "tasks_kernel")
	if (in.Permission != nil || in.WorkGuide != nil || in.PromptRuntimeSlim != nil || in.ConversationTopicsContext != nil || in.ConversationTopicsAuto != nil ||
		in.TodosV2 != nil || in.RestartAutoResume != nil || tasksKernelTouched || in.SettingsV2.isSet() ||
		in.TodosV2AutoSeen != "" || in.TodosV2PendingReviewSLAHours != nil ||
		in.TodosV2CanWaitSLAHours != nil || in.TodosV2FoldChildren != nil ||
		in.TodosV2QuietHoursPatch != nil || in.TodosV2DigestWindowMinutes != nil ||
		in.IntegrationsV2 != nil || in.AgentsHighlights != nil || in.TimelineHighlights != nil || in.MemoryExtensionStandingBytes != nil ||
		settings.VisualAnswersTouched(in.VisualAnswersDensityRaw, in.IntelligentUIV1, in.VisualAnswersLane2B) ||
		in.MemoryDreaming != nil || in.ApprovalPlainExplain != nil || in.PromptWorkerSlim != nil) && !s.explicitSettingsTarget(w, r) {
		return
	}
	if err := settings.ValidateVisualAnswers(in.VisualAnswersDensityRaw, in.ExpectedVisualAnswersDensity, &in.VisualAnswersDensity); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.Readonly != nil {
		if err := json.Unmarshal(in.Readonly, &in.ReadonlyMode); err != nil || !validReadonlyMode(in.ReadonlyMode) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_readonly_mode"))
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	if in.OrchestrationPolicyRaw != nil {
		if err := json.Unmarshal(in.OrchestrationPolicyRaw, &in.OrchestrationPolicy); err != nil || !validOrchestrationPolicy(in.OrchestrationPolicy) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_orchestration_policy"))
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	if in.MaxReworkRounds != nil || jsonHasKey(raw, "max_rework_rounds") {
		if in.MaxReworkRounds == nil || !validMaxReworkRounds(*in.MaxReworkRounds) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_max_rework_rounds", i18n.Args{"max": maxTotalReworkRounds}))
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	if in.AutopullIdleDirections != nil || jsonHasKey(raw, "autopull_idle_directions") {
		if in.AutopullIdleDirections == nil {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_autopull_idle_directions"))
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	if in.AutopullReplenishIdleDirections != nil || jsonHasKey(raw, "autopull_replenish_idle_directions") {
		if in.AutopullReplenishIdleDirections == nil {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_autopull_replenish_idle_directions"))
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	if in.TaskWorkspacePreference != "" && !validWorkspacePreference(in.TaskWorkspacePreference) {
		apierr.Write(w, http.StatusBadRequest, errors.New("task_workspace_preference must be prefer-existing or prefer-new"))
		return
	}
	if len(in.WorkspaceRulesPatch) > 0 {
		if !s.explicitSettingsTarget(w, r) {
			return
		}
		if _, err := workspacenaming.Patch(workspacenaming.Rules{}, in.WorkspaceRulesPatch); err != nil {
			namingError(w, err)
			return
		}
	}
	if in.DispatchPolicy != nil && len(in.DispatchPolicy.Rules) > 0 {
		if err := in.DispatchPolicy.validate(true, time.Now().UTC()); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if in.StartDefaults != nil && len(in.StartDefaults.Rules) > 0 {
		if err := in.StartDefaults.validate(true, time.Now().UTC()); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		in.StartDefaults.By = "owner" // this route is full credentials only
	}
	before, readable := s.settingsLastGood(ctx)
	before = s.effective(ctx, before)
	before.LabsSeen, err = settings.MergeLabsSeen(before.LabsSeen, labsSeen)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	machine := before.MachineID
	if in.MachineID != "" {
		if _, ok := s.device(ctx, in.MachineID); !ok {
			apierr.Write(w, http.StatusBadRequest, errors.New("unknown machine"))
			return
		}
		machine = in.MachineID
	}
	if in.Launcher != "" {
		if err := s.checkLauncher(ctx, machine, in.Launcher); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if d := in.RecordingDays; d != nil && !recordingDaysValid(d, true) {
		apierr.Write(w, http.StatusBadRequest, errors.New("recording_days must be 1–3650"))
		return
	}
	for _, d := range []*int{in.RecordingAudioDays, in.RecordingTextDays} {
		if d != nil && !recordingDaysValid(d, false) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_recording_days"))
			return
		}
	}
	var conversationTagFilters []string
	tagFiltersWritten := len(in.ConversationTagFilters) > 0
	if tagFiltersWritten && !bytes.Equal(bytes.TrimSpace(in.ConversationTagFilters), []byte("null")) {
		if err := json.Unmarshal(in.ConversationTagFilters, &conversationTagFilters); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		var err error
		conversationTagFilters, err = normalizeConversationTagFilters(conversationTagFilters)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	conversationOrder, orderErr := normalizeConversationOrder(in.ConversationOrder)
	if orderErr != nil {
		apierr.Write(w, http.StatusBadRequest, orderErr)
		return
	}
	var leaderOrder []string
	if in.LeaderOrder != nil {
		var leaderOrderErr error
		leaderOrder, leaderOrderErr = normalizeLeaderOrder(*in.LeaderOrder)
		if leaderOrderErr != nil {
			apierr.Write(w, http.StatusBadRequest, leaderOrderErr)
			return
		}
	}
	if in.CacheKeepaliveMinutes != nil && (*in.CacheKeepaliveMinutes < 1 || *in.CacheKeepaliveMinutes > 55) || in.CacheKeepaliveMax != nil && (*in.CacheKeepaliveMax < 1 || *in.CacheKeepaliveMax > 144) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_cache_keepalive"))
		return
	}
	if m := in.IdleAutoCompactMinutes; m != nil && (*m < minIdleAutoCompactMinutes || *m > maxIdleAutoCompactMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_idle_auto_compact_minutes"))
		return
	}
	if err := validateIdleAutoRotate(in.Settings); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if m := in.SupervisionBatchMinutes; m != nil && (*m < 0 || *m > maxSupervisionBatchMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_supervision_batch_minutes"))
		return
	}
	if !validSupervisionDigestMinutes(in.SupervisionTodoIntervalMinutes) || !validSupervisionDigestMinutes(in.SupervisionDedupWindowMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_supervision_digest_minutes"))
		return
	}
	if m := in.QuestionTimeoutMinutes; m != nil && (*m < 0 || *m > maxQuestionTimeoutMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_question_timeout_minutes"))
		return
	}
	if n := in.IdleAutoCompactTokens; n != nil && (*n < minIdleAutoCompactTokens || *n > maxIdleAutoCompactTokens) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_idle_auto_compact_tokens"))
		return
	}
	if n := in.MainAutoCompactTokens; n != nil && !validMainAutoCompactTokens(*n) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_main_auto_compact_tokens"))
		return
	}
	if m := in.AgyIdleAutoCompactMinutes; m != nil && !assistantwire.AgyIdleMinutesValid(*m) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_agy_idle_auto_compact_minutes"))
		return
	}
	if n := in.AgyIdleAutoCompactTokens; n != nil && !assistantwire.AgyIdleTokensValid(*n) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_agy_idle_auto_compact_tokens"))
		return
	}
	if m := in.IdleReleaseMinutes; m != nil && (*m < minIdleReleaseMinutes || *m > maxIdleReleaseMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_idle_release_minutes"))
		return
	}
	if in.MinutesRetention != nil {
		if err := json.Unmarshal(in.MinutesRetention, &in.MinutesDays); err != nil || in.MinutesDays == nil ||
			*in.MinutesDays < minMinutesDays || *in.MinutesDays > maxMinutesDays {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_minutes_days"))
			return
		}
	}
	if m := in.MeetingAttendanceDefault; m != nil && !slices.Contains(meetingRoles, *m) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-meeting.bad_default_role"))
		return
	}
	if err := checkMeetingGuard(in.Settings); err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, codeBadMeetingGuard, err)
		return
	}
	if err := settings.ValidateOptions(
		settings.OptionalString(in.DeliveryGate, deliveryGates, "delivery_gate must be off, merged or live"),
		settings.StringOption(in.AutoSupervisionMode, supervisionModes, "auto_supervision_mode must be all, outcomes or off"),
		settings.StringOption(in.AgentCardSupervision, agentCardSupervisionScopes, "agent_card_supervision must be off, main_only, supervised or all"),
		settings.StringOption(in.TodosV2AutoSeen, todosV2AutoSeenModes, "todos_v2_auto_seen must be off, subtasks or all_autonomous"),
		settings.IntOption(in.TodosV2PendingReviewSLAHours, todosV2PendingReviewSLAOptions, "todos_v2_pending_review_sla_hours must be 0, 12, 24 or 48"),
		settings.IntOption(in.TodosV2CanWaitSLAHours, todosV2CanWaitSLAOptions, "todos_v2_can_wait_sla_hours must be 0, 24, 48 or 72"),
		settings.IntOption(in.TodosV2DigestWindowMinutes, todosV2DigestWindowOptions, "todos_v2_digest_window_minutes must be 0, 30, 60 or 120"),
		settings.IntOption(in.MemoryExtensionStandingBytes, memoryExtensionStandingOptions, memoryExtensionStandingBytesInvalid)); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	var todosV2QuietHours string
	if in.TodosV2QuietHoursPatch != nil {
		var qh *string
		if err := json.Unmarshal(in.TodosV2QuietHoursPatch, &qh); err != nil || qh == nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)"))
			return
		}
		todosV2QuietHours = strings.TrimSpace(*qh)
		if todosV2QuietHours != "" {
			if _, ok := parseTodosV2QuietHours(todosV2QuietHours); !ok {
				apierr.Write(w, http.StatusBadRequest, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)"))
				return
			}
		}
	}
	if code := s.readMeetingTranscriptionSettings(&in.Settings, in.TranscriptionMode, in.Glossary, in.TranscriptionExtension); code != "" {
		apierr.WriteCode(w, http.StatusBadRequest, code, i18n.Err("assistant-meeting."+code))
		return
	}
	if code := s.readDictationSettings(&in.Settings, in.DictationMode, in.DictationExtension); code != "" {
		apierr.WriteCode(w, http.StatusBadRequest, code, errors.New(code))
		return
	}
	if p := in.ReviewSamplePercent; p != nil && (*p < 0 || *p > 100) {
		apierr.Write(w, http.StatusBadRequest, errors.New("review_sample_percent must be 0–100"))
		return
	}
	if p := in.MainCompactWindow; p != nil && !validMainCompactWindow(*p) {
		apierr.Write(w, http.StatusBadRequest, errors.New("main_compact_window must be 0 or 100000–10000000"))
		return
	}
	if d := in.IdleCloseHours; d != nil && (*d < 0 || *d > maxIdleCloseHours) {
		apierr.Write(w, http.StatusBadRequest, errors.New("idle_close_hours must be 0–8760"))
		return
	}
	if d := in.ArchiveClosedDays; d != nil && (*d < 0 || *d > maxArchiveClosedDays) {
		apierr.Write(w, http.StatusBadRequest, errors.New("archive_closed_days must be 0–3650"))
		return
	}
	if err := validateAgentNamingSettings(in.Settings); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.OwnerApprovalPhrases != nil {
		if _, err := ownerApprovalPhrases(Settings{OwnerApprovalPhrases: in.OwnerApprovalPhrases}); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if (in.AgentAutoNaming != nil || in.AgentAutoNamingMax != nil || in.AgentAutoNamingIntervalHours != nil) && !s.explicitSettingsTarget(w, r) {
		return
	}
	if in.Timezone != "" {
		if _, err := time.LoadLocation(in.Timezone); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if !acceptIntegrationsV2Write(w, in.IntegrationsV2, in.ExpectedIntegrationsV2) {
		return
	}
	if !readable {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	if in.Launcher != "" {
		rec, err := s.models().ModelRecord(ctx, "assistant")
		if err == nil {
			rec.Binding = models.MergeModel(rec.Binding, ModelBinding{Provider: "launcher." + in.Launcher})
			err = s.models().SaveModel(ctx, "assistant", rec)
		}
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
	}
	if in.Main != "" && in.Main != "-" {
		// The user's from now on, as a main conversation started as one (startMain): no extension keeps its mode.
		if err := s.originMadeMain(ctx, in.Main); err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
	}
	launcher := s.launcherNow(ctx)
	var mainMachine string
	if in.Main != "" && in.Main != "-" && in.Main != before.Main {
		mainMachine = s.confirmedMainMachine(ctx, Settings{Main: in.Main, MachineID: machine})
	} else if (in.MachineID != "" || in.Main != "") && in.Main != "-" {
		mainMachine = s.confirmedMainMachine(ctx, before)
		if mainMachine == "" && before.Main != "" && in.MachineID != "" {
			// Keep the legacy route while its inventory is missing. This is a
			// routing hint only; the node must still attest actual execution.
			mainMachine = before.MachineID
		}
	}
	var labsSeenChanged bool
	var leadersReordered bool
	var beforeTodoSettings Settings
	var save func(context.Context, Store, Settings) error
	if in.TodosV2DigestWindowMinutes != nil && s.store() != nil {
		save = saveSettingsWithAttentionDigest
	}
	saved, err := s.updateSettingsSave(ctx, func(v *Settings) error {
		beforeTodoSettings = *v
		if in.OwnerWordsTriagePatch != nil {
			v.OwnerWordsTriageEnabled = in.OwnerWordsTriageEnabled
		}
		seen, err := settings.MergeLabsSeen(v.LabsSeen, labsSeen)
		if err != nil {
			return err
		}
		labsSeenChanged = len(seen) > len(v.LabsSeen)
		v.LabsSeen = seen
		if err := settings.CheckLabsConflicts(in.VisualAnswersDensityRaw, in.ExpectedVisualAnswersDensity, v.VisualAnswersDensity,
			settings.BoolLock("work guide", in.WorkGuide, in.ExpectedWorkGuide, v.workGuideOn()),
			settings.BoolLock("todos_v2", in.TodosV2, in.ExpectedTodosV2, v.todosV2On()),
			settings.BoolLock("agents_highlights", in.AgentsHighlights, in.ExpectedAgentsHighlights, v.agentsHighlightsOn()),
			settings.BoolLock("timeline_highlights", in.TimelineHighlights, in.ExpectedTimelineHighlights, v.timelineHighlightsOn()),
			settings.BoolLock("intelligent_ui_v1", in.IntelligentUIV1, in.ExpectedIntelligentUIV1, settings.BoolOn(v.IntelligentUIV1)),
			settings.BoolLock("visual_answers_lane2b", in.VisualAnswersLane2B, in.ExpectedVisualAnswersLane2B, settings.BoolOn(v.VisualAnswersLane2B))); err != nil {
			return err
		}
		if len(in.WorkspaceRulesPatch) > 0 {
			rules, err := workspacenaming.Patch(v.WorkspaceRules, in.WorkspaceRulesPatch)
			if err != nil {
				return err
			}
			v.WorkspaceRules = rules
		}
		*v = s.effective(ctx, *v) // saved as they are in effect, as the hub saved them
		v.MachineID, v.Launcher = machine, launcher
		if in.Launcher != "" {
			v.Launcher = in.Launcher
		}
		if in.Main == "-" {
			v.Main, v.MainMachineID = "", ""
			v.MainRotatedFrom = nil
		} else if in.Main != "" && in.Main != before.Main {
			v.Main, v.MainMachineID = in.Main, mainMachine
			v.MainRotatedFrom = nil
		} else if v.Main == before.Main && v.MainMachineID == "" {
			v.MainMachineID = mainMachine
		}
		v.Timezone = zoneWritten(*v, in.Timezone, in.TimezonePicked)
		if in.TimezonePicked != nil {
			v.TimezonePicked = in.TimezonePicked
		}
		if in.Notes != nil {
			v.Notes = in.Notes
		}
		if in.OwnerAliases != nil {
			v.OwnerAliases = knowledge.OwnerAliases(in.OwnerAliases)
		}
		if in.MainTasksQuiet != nil {
			v.MainTasksQuiet = in.MainTasksQuiet
		}
		if in.SupervisedTasksQuietUnread != nil {
			v.SupervisedTasksQuietUnread = in.SupervisedTasksQuietUnread
		}
		if in.ApprovalPlainExplain != nil {
			v.ApprovalPlainExplain = in.ApprovalPlainExplain
		}
		if in.PromptWorkerSlim != nil {
			v.PromptWorkerSlim = in.PromptWorkerSlim
		}
		if in.ApprovalMirrorMain != nil {
			v.ApprovalMirrorMain = in.ApprovalMirrorMain
		}
		if in.ApprovalMirrorTools != nil {
			tools := cleanApprovalMirrorTools(*in.ApprovalMirrorTools)
			v.ApprovalMirrorTools = &tools
		}
		if in.CacheKeepalive != nil {
			v.CacheKeepalive = in.CacheKeepalive
		}
		if in.CacheKeepaliveMinutes != nil {
			v.CacheKeepaliveMinutes = in.CacheKeepaliveMinutes
		}
		if in.CacheKeepaliveMax != nil {
			v.CacheKeepaliveMax = in.CacheKeepaliveMax
		}
		if in.IdleAutoCompact != nil {
			v.IdleAutoCompact = in.IdleAutoCompact
		}
		if in.IdleAutoCompactMinutes != nil {
			v.IdleAutoCompactMinutes = in.IdleAutoCompactMinutes
		}
		if in.IdleAutoCompactTokens != nil {
			v.IdleAutoCompactTokens = in.IdleAutoCompactTokens
		}
		if in.MainAutoCompactTokens != nil {
			if *in.MainAutoCompactTokens == 0 {
				v.MainAutoCompactTokens = nil
			} else {
				n := *in.MainAutoCompactTokens
				v.MainAutoCompactTokens = &n
			}
		}
		applyIdleAutoRotate(v, in.Settings)
		if in.AgyIdleAutoCompact != nil {
			v.AgyIdleAutoCompact = in.AgyIdleAutoCompact
		}
		if in.AgyIdleAutoCompactMinutes != nil {
			v.AgyIdleAutoCompactMinutes = in.AgyIdleAutoCompactMinutes
		}
		if in.AgyIdleAutoCompactTokens != nil {
			v.AgyIdleAutoCompactTokens = in.AgyIdleAutoCompactTokens
		}
		if in.IdleReleaseMinutes != nil {
			v.IdleReleaseMinutes = in.IdleReleaseMinutes
		}
		if in.StartRequestedTasks != nil {
			v.StartRequestedTasks = in.StartRequestedTasks
		}
		if in.TaskWorkspacePreference != "" {
			v.TaskWorkspacePreference = in.TaskWorkspacePreference
		}
		if in.Readonly != nil {
			v.ReadonlyMode = in.ReadonlyMode
		}
		if in.OrchestrationPolicyRaw != nil {
			v.OrchestrationPolicy = in.OrchestrationPolicy
		}
		if in.MaxReworkRounds != nil {
			n := *in.MaxReworkRounds
			v.MaxReworkRounds = &n
		}
		if in.SentinelRecovery != nil {
			b := *in.SentinelRecovery
			v.SentinelRecovery = &b
		}
		if in.SentinelRecoveryMaxNudges != nil {
			n := *in.SentinelRecoveryMaxNudges
			if n < 1 {
				n = 1
			}
			if n > 3 {
				n = 3
			}
			v.SentinelRecoveryMaxNudges = &n
		}
		if in.AutopullIdleDirections != nil {
			b := *in.AutopullIdleDirections
			v.AutopullIdleDirections = &b
		}
		if in.AutopullReplenishIdleDirections != nil {
			b := *in.AutopullReplenishIdleDirections
			v.AutopullReplenishIdleDirections = &b
		}
		if in.RecordingDays != nil { // the old name: a client from before #16412 sets the audio's days
			v.RecordingAudioDays = in.RecordingDays
		}
		if in.RecordingAudioDays != nil {
			v.RecordingAudioDays = in.RecordingAudioDays
		}
		if in.RecordingTextDays != nil {
			v.RecordingTextDays = in.RecordingTextDays
		}
		if in.MinutesDays != nil {
			v.MinutesDays = in.MinutesDays
		}
		if in.KBTopics != nil {
			v.KBTopics = in.KBTopics
		}
		if in.Dashboards != nil {
			v.Dashboards = in.Dashboards
		}
		if in.MainBackgroundFolded != nil {
			v.MainBackgroundFolded = in.MainBackgroundFolded
		}
		if in.FoldRoutineRelayReplies != nil {
			v.FoldRoutineRelayReplies = in.FoldRoutineRelayReplies
		}
		if in.MainCompactWindow != nil {
			v.MainCompactWindow = in.MainCompactWindow
		}
		if in.WorkGuide != nil {
			v.WorkGuide = in.WorkGuide
		}
		if in.PromptRuntimeSlim != nil {
			v.PromptRuntimeSlim = in.PromptRuntimeSlim
		}
		if in.ConversationTopicsContext != nil {
			v.ConversationTopicsContext = in.ConversationTopicsContext
		}
		if in.ConversationTopicsAuto != nil {
			v.ConversationTopicsAuto = in.ConversationTopicsAuto
		}
		if tasksKernelTouched {
			v.TasksKernel = in.TasksKernel
		}
		if in.SettingsV2.isSet() {
			v.SettingsV2 = in.SettingsV2
		}
		if in.TodosV2 != nil {
			v.TodosV2 = in.TodosV2
		}
		if in.RestartAutoResume != nil {
			v.RestartAutoResume = in.RestartAutoResume
		}
		if in.TodosV2AutoSeen != "" {
			v.TodosV2AutoSeen = in.TodosV2AutoSeen
		}
		if in.TodosV2PendingReviewSLAHours != nil {
			v.TodosV2PendingReviewSLAHours = in.TodosV2PendingReviewSLAHours
		}
		if in.TodosV2CanWaitSLAHours != nil {
			v.TodosV2CanWaitSLAHours = in.TodosV2CanWaitSLAHours
		}
		if in.TodosV2FoldChildren != nil {
			v.TodosV2FoldChildren = in.TodosV2FoldChildren
		}
		if in.TodosV2QuietHoursPatch != nil {
			v.TodosV2QuietHours = todosV2QuietHours
		}
		if in.TodosV2DigestWindowMinutes != nil {
			v.setAttentionDigest(*in.TodosV2DigestWindowMinutes, false)
		}
		if in.AgentsHighlights != nil {
			v.AgentsHighlights = in.AgentsHighlights
		}
		if in.TimelineHighlights != nil {
			v.TimelineHighlights = in.TimelineHighlights
		}
		settings.ApplyVisualAnswers(&v.VisualAnswersDensity, &v.IntelligentUIV1, &v.VisualAnswersLane2B, in.VisualAnswersDensityRaw, in.VisualAnswersDensity, in.IntelligentUIV1, in.VisualAnswersLane2B)
		if in.MemoryExtensionStandingBytes != nil {
			v.MemoryExtensionStandingBytes = in.MemoryExtensionStandingBytes
		}
		if in.RecentTaskChats != nil {
			v.RecentTaskChats = in.RecentTaskChats
		}
		if in.ConversationOrder != nil {
			v.ConversationOrder = conversationOrder
		}
		if in.LeaderOrder != nil {
			reordered := reorderLeaders(v.Leaders, leaderOrder)
			if !slices.Equal(v.Leaders, reordered) {
				v.Leaders = reordered
				leadersReordered = true
			}
		}
		if tagFiltersWritten {
			v.ConversationTagFilters = conversationTagFilters
		}
		if in.MeetingAttendanceDefault != nil {
			v.MeetingAttendanceDefault = in.MeetingAttendanceDefault
		}
		if in.MeetingTranscriptionDefault != nil {
			v.MeetingTranscriptionDefault = in.MeetingTranscriptionDefault
		}
		if in.MeetingGlossary != nil {
			v.MeetingGlossary = in.MeetingGlossary
		}
		putMeetingGuard(v, in.Settings)
		if in.MeetingTranscriptionExtension != nil {
			v.MeetingTranscriptionExtension = in.MeetingTranscriptionExtension
			v.MeetingTranscriptionInstall = in.MeetingTranscriptionInstall // readMeetingTranscriptionSettings's, never the body's
		}
		if in.DictationTranscriptionMode != nil {
			v.DictationTranscriptionMode = in.DictationTranscriptionMode
		}
		if in.DictationTranscriptionExtension != nil {
			v.DictationTranscriptionExtension = in.DictationTranscriptionExtension
			v.DictationTranscriptionInstall = in.DictationTranscriptionInstall
		}
		if in.IdleCloseHours != nil {
			v.IdleCloseHours = in.IdleCloseHours
		}
		if in.ArchiveClosedDays != nil {
			v.ArchiveClosedDays = in.ArchiveClosedDays
		}
		if in.DeliveryGate != nil {
			v.DeliveryGate = in.DeliveryGate
			v.DoneNeedsDelivery = nil
		} else if in.DoneNeedsDelivery != nil {
			v.DoneNeedsDelivery = in.DoneNeedsDelivery
			v.DeliveryGate = nil
		}
		if in.ReviewSamplePercent != nil {
			v.ReviewSamplePercent = in.ReviewSamplePercent
		}
		if in.InterjectBackground != nil {
			v.InterjectBackground = in.InterjectBackground
		}
		if in.ClaudeInteractive != nil {
			v.ClaudeInteractive = in.ClaudeInteractive
		}
		if in.OwnerReplyApproval != nil {
			v.OwnerReplyApproval = in.OwnerReplyApproval
		}
		if in.PersistentOwnerActionCards != nil {
			v.PersistentOwnerActionCards = in.PersistentOwnerActionCards
		}
		if in.OwnerApprovalPhrases != nil {
			v.OwnerApprovalPhrases = in.OwnerApprovalPhrases
		}
		if in.AgentTasks != nil {
			v.AgentTasks = in.AgentTasks
		}
		if in.TaskLessons != nil {
			v.TaskLessons = in.TaskLessons
		}
		if in.MemoryDreaming != nil {
			v.MemoryDreaming = in.MemoryDreaming
		}
		if in.CloseEndedTerminals != nil {
			v.CloseEndedTerminals = in.CloseEndedTerminals
		}
		if in.AgentCardSupervision != "" {
			// The scope wins over the older switch in the same body, and keeps it in step for older readers.
			toOwner := in.AgentCardSupervision == agentCardSupervisionOff
			v.AgentCardSupervision, v.AgentCardsToOwner = in.AgentCardSupervision, &toOwner
		} else if in.AgentCardsToOwner != nil {
			v.AgentCardsToOwner = in.AgentCardsToOwner
			v.AgentCardSupervision = agentCardSupervisionMainOnly
			if *in.AgentCardsToOwner {
				v.AgentCardSupervision = agentCardSupervisionOff
			}
		}
		if in.AgentAutoNaming != nil {
			v.AgentAutoNaming = in.AgentAutoNaming
		}
		if in.AgentAutoNamingMax != nil {
			v.AgentAutoNamingMax = in.AgentAutoNamingMax
		}
		if in.AgentAutoNamingIntervalHours != nil {
			v.AgentAutoNamingIntervalHours = in.AgentAutoNamingIntervalHours
		}
		if in.InboxSignals != nil {
			v.InboxSignals = in.InboxSignals
		}
		if in.InboxTodoForward != nil {
			v.InboxTodoForward = in.InboxTodoForward
		}
		if in.PREventsRouteToAgent != nil {
			v.PREventsRouteToAgent = in.PREventsRouteToAgent
		}
		if in.InboxPost != nil {
			v.InboxPost = in.InboxPost
		}
		if in.NextSuggestions != nil {
			v.NextSuggestions = in.NextSuggestions
		}
		if in.MainSupervisesOwnTasks != nil {
			v.MainSupervisesOwnTasks = in.MainSupervisesOwnTasks
		}
		if in.SupervisionBatchMinutes != nil {
			v.SupervisionBatchMinutes = in.SupervisionBatchMinutes
		}
		if in.SupervisionDigestEnabled != nil {
			v.SupervisionDigestEnabled = in.SupervisionDigestEnabled
		}
		if in.SupervisionTodoIntervalMinutes != nil {
			v.SupervisionTodoIntervalMinutes = in.SupervisionTodoIntervalMinutes
		}
		if in.SupervisionDedupWindowMinutes != nil {
			v.SupervisionDedupWindowMinutes = in.SupervisionDedupWindowMinutes
		}
		if in.QuestionTimeoutMinutes != nil {
			v.QuestionTimeoutMinutes = in.QuestionTimeoutMinutes
		}
		if in.SupervisionTriage != nil {
			v.SupervisionTriage = in.SupervisionTriage
		}
		if in.PromptContextDedup != nil {
			v.PromptContextDedup = in.PromptContextDedup
		}
		if in.AutoSupervisionMode != "" {
			// The mode wins over the older switch in the same body, and keeps it in step for older readers.
			on := in.AutoSupervisionMode != supervisionModeOff
			v.AutoSupervisionMode, v.AutoSupervisionMessages = in.AutoSupervisionMode, &on
		} else if in.AutoSupervisionMessages != nil {
			v.AutoSupervisionMessages = in.AutoSupervisionMessages
			v.AutoSupervisionMode = supervisionModeOff
			if *in.AutoSupervisionMessages {
				v.AutoSupervisionMode = supervisionModeAll
			}
		}
		if in.DefaultPermissionMode != "" {
			v.DefaultPermissionMode = in.DefaultPermissionMode
		}
		if in.DispatchPolicy != nil {
			// A non-empty policy was validated above before any other change; empty rules clear it.
			if len(in.DispatchPolicy.Rules) == 0 {
				v.DispatchPolicy = nil
			} else {
				v.DispatchPolicy = in.DispatchPolicy
			}
		}
		if in.StartDefaults != nil { // the same for the start defaults (start_defaults.go)
			if len(in.StartDefaults.Rules) == 0 {
				v.StartDefaults = nil
			} else {
				v.StartDefaults = in.StartDefaults
			}
		}
		return nil
	}, save)
	if err != nil {
		if errors.Is(err, settings.ErrLabsConflict) {
			apierr.WriteCode(w, http.StatusConflict, "configuration_conflict", err)
			return
		}
		writeSettingsSaveError(w, err)
		return
	}
	if labsSeenChanged {
		settings.PublishLabsSeen(ctx, settingsHost{s, s}, saved.LabsSeen)
	}
	settingsV2Changed := saved.settingsV2On() != beforeTodoSettings.settingsV2On()
	todoProjectionChanged := todoRevisionPrefsOf(saved) != todoRevisionPrefsOf(beforeTodoSettings)
	if todoProjectionChanged {
		s.todoRevisionChanged()
	}
	if todoProjectionChanged || leadersReordered || saved.todosV2AutoSeenMode() != beforeTodoSettings.todosV2AutoSeenMode() ||
		saved.todosV2QuietHours() != beforeTodoSettings.todosV2QuietHours() ||
		saved.todosV2DigestWindowMinutes() != beforeTodoSettings.todosV2DigestWindowMinutes() ||
		saved.tasksKernelOn() != beforeTodoSettings.tasksKernelOn() ||
		settingsV2Changed ||
		saved.agentsHighlightsOn() != beforeTodoSettings.agentsHighlightsOn() ||
		saved.timelineHighlightsOn() != beforeTodoSettings.timelineHighlightsOn() ||
		settings.VisualAnswersChanged(beforeTodoSettings.VisualAnswersDensity, saved.VisualAnswersDensity, beforeTodoSettings.IntelligentUIV1, saved.IntelligentUIV1, beforeTodoSettings.VisualAnswersLane2B, saved.VisualAnswersLane2B) ||
		saved.supervisedTasksQuietUnreadOn() != beforeTodoSettings.supervisedTasksQuietUnreadOn() {
		s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{
			Type: assistantwire.SettingsChangedEventType, Manager: assistantwire.ManagerID(s.managerIdentity()),
		})
	}
	if agyIdleAutoCompactOf(beforeTodoSettings) != agyIdleAutoCompactOf(saved) {
		s.logf("assistant: agy_idle_auto_compact changed: %v -> %v (route=PUT /api/v1/assistant client=%q)", agyIdleAutoCompactOf(beforeTodoSettings), agyIdleAutoCompactOf(saved), r.Header.Get("X-Persona-Client"))
	}
	s.settingsChanged(ctx)
	if leadersReordered {
		s.directionTreeSoon()
	}
	// Revoke already captured requests as part of a policy edit. Forwarding stays
	// available; only a subsequent genuine request can rearm the snapshot.
	cacheBefore, cacheAfter := cacheKeepaliveOf(before), cacheKeepaliveOf(saved)
	if (in.CacheKeepalive != nil || in.CacheKeepaliveMinutes != nil || in.CacheKeepaliveMax != nil) && cacheBefore != cacheAfter {
		clearCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		for _, ref := range s.cacheKeepaliveRefs(ctx, before) {
			_ = s.call(clearCtx, ref.MachineID, "assistant.cache_clear", map[string]any{"session_id": ref.SessionID, "cache_keepalive_enabled": cacheAfter.Enabled}, nil)
		}
	}
	if in.SupervisionBatchMinutes != nil && supervisionBatchMinutesOf(s.settings(ctx)) != supervisionBatchMinutesOf(before) ||
		in.SupervisionDigestEnabled != nil || in.SupervisionTodoIntervalMinutes != nil || in.SupervisionDedupWindowMinutes != nil {
		s.rescheduleSupervision()
	}
	if in.MeetingTranscriptionExtension != nil || in.DictationTranscriptionExtension != nil {
		s.transcriptionReadinessChanged() // named again: probed again (the answer stands meanwhile)
	}
	if after := s.settings(ctx).Dashboards; in.Dashboards != nil && (before.Dashboards != nil && *before.Dashboards) != (after != nil && *after) {
		s.viewsComp().PagesListChanged(ctx) // the sidebar's Dashboards come or go (views/pages_events.go)
	}
	if in.Main != "" && in.Main != "-" && in.Main != before.Main {
		if before.Main != "" {
			s.handOverMainTasks(context.WithoutCancel(ctx), before.Main, in.Main)  // its open tasks follow the main conversation (main_handover.go)
			s.handOverMainAlways(context.WithoutCancel(ctx), before.Main, in.Main) // its Always-allow grants follow once (#16158)
		} else {
			s.handOverFormerMainTasks(context.WithoutCancel(ctx)) // after newMain / clearMain, old main sits in Former
			if len(before.Former) > 0 && before.Former[0].SessionID != "" && before.Former[0].SessionID != in.Main {
				s.handOverMainAlways(context.WithoutCancel(ctx), before.Former[0].SessionID, in.Main)
			}
		}
	}
	apierr.WriteJSON(w, s.view(ctx, false))
}

// checkLauncher: the assistant runs Claude Code (claude -p), Codex (codex app-server) or an agent runtime that says it
// can (its launcher has assistant: docs/integrations/runtimes.md "Assistant"); anything else would fail every message. One that can't
// be probed now goes.
func (s *Service) checkLauncher(ctx context.Context, machine, launcher string) error {
	if proto.IsExternalLauncher(launcher) {
		return i18n.Err("external-adapter.purpose_unsupported")
	}
	if launcher == "claude" {
		return nil
	}
	if _, ok := s.device(ctx, machine); !ok || s.runtimeAssistantLauncher(ctx, machine, launcher) {
		return nil
	}
	var res struct {
		Detail proto.LauncherDetail `json:"detail"`
	}
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err := s.call(pctx, machine, DeviceLaunchersProbe, map[string]any{"name": launcher}, &res)
	cancel()
	if err == nil && res.Detail.Agent != "" && res.Detail.Agent != "claude" && res.Detail.Agent != "codex" {
		return i18n.Err("assistant-profile.launcher_agent", i18n.Args{"launcher": launcher, "agent": res.Detail.Agent})
	}
	return nil
}

// runtimeAssistantLauncher: launcher is one an agent runtime on machine offers to run the assistant (the node's
// launchers.list says assistant), not a login-shell launcher to probe.
func (s *Service) runtimeAssistantLauncher(ctx context.Context, machine, launcher string) bool {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var res struct {
		Launchers []proto.Launcher `json:"launchers"`
	}
	if err := s.models().CachedLauncherList(ctx, machine, launcherlist.ReadIn(""), &res); err != nil {
		return false
	}
	return slices.ContainsFunc(res.Launchers, func(l proto.Launcher) bool { return l.Name == launcher && l.Assistant })
}

// zoneWritten is the zone a settings write leaves (#1855): one the user picked (`timezone_picked` true) or a device's
// own once the user goes back to following the devices (false); without `timezone_picked` the write is a device syncing
// its zone, as apps did before picking was kept, and it lands only while no zone was picked. An empty zone changes nothing.
func zoneWritten(saved Settings, zone string, picked *bool) string {
	if zone == "" || (picked == nil && saved.TimezonePicked != nil && *saved.TimezonePicked) {
		return saved.Timezone
	}
	return zone
}

func writeSettingsSaveError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, settings.ErrLabsSeenLimit):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, errAssistantSettingsUnread):
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}
