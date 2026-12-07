package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// The assistant's own settings (settings `assistant`, docs/assistant/assistant.md "Boundary with hub"): the machine its
// conversations run on, its launcher, the user's time zone, "About me", the main conversation and the ones it replaced,
// and whether tasks from the main conversation are told only there. Only the assistant reads and writes them; hub.json's
// assistant section is their default (the hub's hello). It reports what the hub's own features need of them in every
// snapshot (Profile), and serves GET / PUT /api/v1/assistant, the warm-up and the memory routes.

// settingsKey is the setting the assistant keeps them in (the hub wrote the same JSON until 2026-11-04).
const settingsKey = "assistant"

var errAssistantSettingsUnread = errors.New("the assistant's settings could not be read")

// assistantRel is this manager's assistant directory on a machine, relative to its home (node assistant.prepare):
// assistant for the built-in manager, assistant-<id> for another (identity.AssistantDirName), in the state directory. It
// is spelled with the former state directory's name (compat.StateDir), which older nodes join to HOME as it is; a
// current node resolves either spelling to the state directory it runs on (node/assistant_guest.go assistantDirOf,
// #1681), so the spelling never decides where the directory is.
func (s *Service) assistantRel() string {
	return path.Join(compat.StateDir, identity.AssistantDirName(s.id))
}

// settingsFresh is how long the settings read from the database are used before they are read again (the assistant
// writes them itself; another hub sharing the database might too).
const settingsFresh = 5 * time.Second

// modelSettings are the settings in effect as the models read them (settingsView).
func (s *Service) modelSettings(ctx context.Context) models.SettingsView {
	v := s.settings(ctx)
	return models.NewSettingsView(v.MachineID, v.Main, v.mainRouteMachine(), v.Launcher, v.DefaultPermissionMode, v.LimitFallbacks)
}

// savedLauncher is the main chat's launcher as saved ("": none); false while the settings cannot be read.
func (s *Service) savedLauncher(ctx context.Context) (string, bool) {
	v, ok := s.savedSettings(ctx)
	return v.Launcher, ok
}

// savedEffectiveLauncher is the main chat's launcher the saved settings put in effect; false while they cannot be
// read.
func (s *Service) savedEffectiveLauncher(ctx context.Context) (string, bool) {
	v, ok := s.savedSettings(ctx)
	if !ok {
		return "", false
	}
	return s.effective(ctx, v).Launcher, true
}

// Settings are the assistant's settings, as saved.
type Settings struct {
	// WorkspaceRules are used only by explicit backend preparation.
	WorkspaceRules workspacenaming.Rules `json:"workspace_rules,omitempty"`
	MachineID      string                `json:"machine_id"`
	Launcher       string                `json:"launcher"`
	// DefaultPermissionMode applies to new non-guest conversations and stopped Claude Code resumes without an explicit mode.
	// Empty selects the built-in bypassPermissions default; other agents keep legacy resume precedence, and live/explicit modes are unchanged.
	DefaultPermissionMode string `json:"default_permission_mode,omitempty"`
	// Timezone is the phone's (IANA name): routines and the snapshot read times in it, and the hub its own.
	Timezone string `json:"timezone,omitempty"`
	// TimezonePicked: the user picked Timezone by hand (#1855); while true, a device's own sync (a `timezone` written
	// without `timezone_picked`) leaves it alone. false: it follows the devices again. nil: never said (every write
	// lands, as before).
	TimezonePicked *bool `json:"timezone_picked,omitempty"`
	// Notes, once edited in the app, replace manager.json's assistant.notes.
	Notes *string `json:"notes,omitempty"`
	// OwnerAliases are the names the user explicitly adds for kb.owner; an empty list clears them.
	OwnerAliases []string `json:"owner_aliases,omitempty"`
	// Main is the main conversation (the Persona tab opens it): one long-running conversation, the others are side ones.
	Main          string `json:"main,omitempty"`
	MainMachineID string `json:"main_machine_id,omitempty"` // confirmed routing device of Main
	// MainRotatedFrom links the automatically archived predecessor of the current (or next) main chat.
	MainRotatedFrom *SessionRef `json:"main_rotated_from,omitempty"`
	// Former are the main conversations replaced since (newest first, POST /api/v1/assistant/main/new): their machine
	// keeps listing them, archived, however long they are quiet.
	Former []FormerMain `json:"former_main,omitempty"`
	// MainTasksQuiet: tasks the main conversation opens are told only there, not pushed, on the Live Activity or in
	// task badges (#1731). nil is on (the default); the view always says what is in effect.
	MainTasksQuiet *bool `json:"main_tasks_quiet,omitempty"`
	// SupervisedTasksQuietUnread is opt-in (nil is off, preserving upstream defaults): when true, assistant/leader
	// dispatched supervised task sessions (agent_start / task_plan) are treated as digested by their supervisor and
	// stay out of Unread and finished-turn pushes unless escalated (needs_you) or replied to directly by the owner.
	SupervisedTasksQuietUnread *bool `json:"supervised_tasks_quiet_unread,omitempty"`
	PromptWorkerSlim           *bool `json:"prompt_worker_slim,omitempty"`
	// ApprovalMirrorMain shows eligible non-main assistant permission cards in Main too. Nil is on;
	// changing it applies to new cards, and every existing copy still resolves with its authoritative card.
	ApprovalMirrorMain   *bool `json:"approval_mirror_main,omitempty"`
	ApprovalPlainExplain *bool `json:"approval_plain_explain,omitempty"`
	// ApprovalMirrorTools replaces the write-tool allowlist for new main-conversation and direct-bot
	// copies. Nil uses the default; an empty list disables both routes. Existing copies still finish.
	ApprovalMirrorTools    *[]string `json:"approval_mirror_tools,omitempty"`
	IdleAutoCompact        *bool     `json:"idle_auto_compact,omitempty"`
	IdleAutoCompactMinutes *int      `json:"idle_auto_compact_minutes,omitempty"`
	IdleAutoCompactTokens  *int      `json:"idle_auto_compact_tokens,omitempty"`
	// MainAutoCompactTokens: optional token threshold for post-turn auto-compaction of the main conversation
	// (main_auto_compact.go); nil or 0 uses 75% of the effective compaction window.
	MainAutoCompactTokens     *int  `json:"main_auto_compact_tokens,omitempty"`
	IdleAutoRotate            *bool `json:"idle_auto_rotate,omitempty"`
	IdleAutoRotateMinutes     *int  `json:"idle_auto_rotate_minutes,omitempty"`
	IdleAutoRotateTurns       *int  `json:"idle_auto_rotate_turns,omitempty"`
	IdleAutoRotateDays        *int  `json:"idle_auto_rotate_days,omitempty"`
	AgyIdleAutoCompact        *bool `json:"agy_idle_auto_compact,omitempty"`
	AgyIdleAutoCompactMinutes *int  `json:"agy_idle_auto_compact_minutes,omitempty"`
	AgyIdleAutoCompactTokens  *int  `json:"agy_idle_auto_compact_tokens,omitempty"`
	CacheKeepalive            *bool `json:"cache_keepalive,omitempty"`
	CacheKeepaliveMinutes     *int  `json:"cache_keepalive_minutes,omitempty"`
	CacheKeepaliveMax         *int  `json:"cache_keepalive_max,omitempty"`
	IdleReleaseMinutes        *int  `json:"idle_release_minutes,omitempty"` // #12008, idle_compact_settings.go
	// StartRequestedTasks: a task_plan task the user asked for in so many words starts without the card's "Start"
	// (#2559). nil is on (the default).
	StartRequestedTasks     *bool  `json:"start_requested_tasks,omitempty"`
	TaskWorkspacePreference string `json:"task_workspace_preference,omitempty"`
	// ReadonlyMode leaves runtime protection unchanged unless the owner opts into prompt-only task constraints.
	ReadonlyMode string `json:"readonly_mode,omitempty"`
	// OrchestrationPolicy controls how strictly Persona prescribes task workflows
	// in prompts and non-safety review/plan ceremony checks.
	// Empty / "guided" (default) keeps current step-by-step SOPs and checks.
	// "model_led" keeps all safety, ownership and anti-runaway guardrails while
	// delegating workflow tactics to the assistant model and surfacing backlog hints.
	OrchestrationPolicy string `json:"orchestration_policy,omitempty"`

	// These prompt overrides are saved through the owner-approved settings tool.
	LeaderAcceptancePrompt string `json:"leader_acceptance_prompt,omitempty"`
	AutoReviewFocusPrompt  string `json:"auto_review_focus_prompt,omitempty"`
	// MaxReworkRounds configures the stalled/low-ROI rework cap per task before
	// escalating to needs_user (and the model_led rework ROI reminder threshold).
	// Nil / <= 0 defaults to maxReworkRounds (2). Always bounded by [1, maxTotalReworkRounds].
	MaxReworkRounds *int `json:"max_rework_rounds,omitempty"`
	// SentinelRecovery enables bounded automatic resume nudges (default on) when a supervised task's turn ends on the
	// runtime "No response requested." sentinel (#18675). An explicit false restores the historical sigUnjudged stop.
	SentinelRecovery *bool `json:"sentinel_recovery,omitempty"`
	// SentinelRecoveryMaxNudges caps the automatic resume nudges per recovery episode (default 2, clamped to [1,3]).
	SentinelRecoveryMaxNudges *int `json:"sentinel_recovery_max_nudges,omitempty"`
	// AutopullIdleDirections is opt-in (nil/false by default): only when
	// orchestration_policy == "model_led" and this flag is true, Persona periodically
	// scans active directions with open capacity and quietly wakes idle direction
	// leaders that have unattended-eligible ready to-dos.
	AutopullIdleDirections *bool `json:"autopull_idle_directions,omitempty"`
	// AutopullReplenishIdleDirections is opt-in (nil/false by default): only when
	// orchestration_policy == "model_led", auto_supervision_mode == "all",
	// autopull_idle_directions == true, and this flag is true, Persona quietly wakes
	// idle repo-bound directions with zero active agents and zero unattended-eligible
	// ready to-dos (at most once per 24h per direction, with quality backoff) to run
	// a read-only repo scan and replenish 2-3 strictly internal ready engineering to-dos.
	AutopullReplenishIdleDirections *bool `json:"autopull_replenish_idle_directions,omitempty"`
	// RecordingDays is the old single retention of recordings (#3235): read as RecordingAudioDays while that is unset,
	// and a write of it sets RecordingAudioDays (#16412).
	RecordingDays *int `json:"recording_days,omitempty"`
	// RecordingAudioDays: how many days a recording's audio is kept (the phone deletes its copies, audio and text, at
	// it); 0 means forever, nil is RecordingDays or 14 (#16412).
	RecordingAudioDays *int `json:"recording_audio_days,omitempty"`
	// RecordingTextDays: how many days a recording's text (transcript, summary, live log, whoever wrote it) stays in the
	// knowledge base; nil or 0 means forever (#16412).
	RecordingTextDays *int `json:"recording_text_days,omitempty"`
	// MinutesDays: how many days a meeting's minutes stay once its transcript went with RecordingTextDays (#3780,
	// kb/recording_trim.go); nil or 0 means forever. Finite windows are never fewer than the text's (kb.MinutesDaysFor).
	MinutesDays *int `json:"minutes_days,omitempty"`
	// KBTopics: the knowledge base organizes knowledge points by topic (#3783, kb/topics.go). nil is on (the default).
	KBTopics *bool `json:"kb_topics,omitempty"`
	// Dashboards: conversations may draft pages the owner keeps in the sidebar (#15017, views/pages_ui.go). nil is off
	// (the default); only the owner changes it (a device with full access).
	Dashboards *bool `json:"dashboards,omitempty"`
	// MainBackgroundFolded: the apps fold the main conversation's background rounds (another conversation's message,
	// a scheduled task or follow-up) into one line that opens on request (#4314). nil is on (the default).
	MainBackgroundFolded *bool `json:"main_background_folded,omitempty"`
	// FoldRoutineRelayReplies opts the main chat into quiet completed relay reports when its background rounds fold.
	FoldRoutineRelayReplies *bool `json:"fold_routine_relay_replies,omitempty"`
	// MainCompactWindow: the compaction window, in tokens, the main conversation and each leader conversation are held to
	// when their launcher declares a larger one (#7314, #15318, main_compact_window.go); nil is 400000, 0 follows the
	// launcher.
	MainCompactWindow *int `json:"main_compact_window,omitempty"`
	// RecentTaskChats: the apps' sidebar Recent lists the chats a scheduled task or the background supervisor started
	// too, by last activity with the others (#8324; since #6228 they are only in All chats). Display only, one value
	// for every device. nil is off (the default).
	RecentTaskChats *bool `json:"recent_task_chats,omitempty"`
	// ConversationOrder is the user's manual order of ordinary conversation ids (#12017). Empty keeps activity-time
	// ordering. Clients append ids they do not currently hold so a limited read cannot silently discard the rest.
	ConversationOrder []string `json:"conversation_order,omitempty"`
	// ConversationTagFilters is the user's exact filter-entry order above the conversation list (#12018). Nil keeps
	// the automatic all-in-use-tag row; a non-nil empty list is a deliberately customized empty row.
	ConversationTagFilters []string `json:"conversation_tag_filters"`
	// WorkGuide enables the on-demand work guide and tools. Nil defaults to on.
	WorkGuide *bool `json:"work_guide,omitempty"`
	// PromptRuntimeSlim selects runtime-specific Assistant instructions. An unset preference is off.
	PromptRuntimeSlim *bool `json:"prompt_runtime_slim,omitempty"`
	// ConversationTopicsContext adds the conversation's open topics to <persona-context> and to compaction recovery
	// (#24589). The topic board itself does not depend on it. An unset preference is off.
	ConversationTopicsContext *bool `json:"conversation_topics_context,omitempty"`
	// TasksKernel opts this assistant into the Task Kernel experiment (#19908). The default is off.
	TasksKernel labsPreference `json:"tasks_kernel,omitzero"`
	// SettingsV2 enables the new Settings layout (#23334). An unset preference defaults to on.
	// An explicit false opts out.
	SettingsV2 labsPreference `json:"settings_v2,omitzero"`
	// TodosV2 enables the unified New To-dos & Tasks experience (#14538, #14584). An unset preference defaults to on.
	// An explicit false opts out.
	TodosV2 *bool `json:"todos_v2,omitempty"`
	// RestartAutoResume resumes only supervised sessions proven interrupted by a manager or node restart.
	// nil is off (the default). It is independent of todos_v2; when both are on this stricter path is used.
	RestartAutoResume *bool `json:"restart_auto_resume,omitempty"`
	// TodosV2AutoSeen controls whether autonomously completed to-dos auto-clear unseen badges under todos_v2=true (#16098):
	// "off", "subtasks" (part_of children only), or "all_autonomous" (default when empty).
	TodosV2AutoSeen string `json:"todos_v2_auto_seen,omitempty"`
	// TodosV2PendingReviewSLAHours controls how many hours pending_review stays quiet in working under todos_v2=true
	// before escalating to needs_you (#16098): 0 (off — immediate needs_you), 12, 24 (default when nil), or 48.
	TodosV2PendingReviewSLAHours *int `json:"todos_v2_pending_review_sla_hours,omitempty"`
	// TodosV2CanWaitSLAHours controls how many hours non-critical can_wait decisions wait under todos_v2=true
	// before aging into active needs_you (#16098): 0 (off — never auto-escalate), 24, 48 (default when nil), or 72.
	TodosV2CanWaitSLAHours *int `json:"todos_v2_can_wait_sla_hours,omitempty"`
	// TodosV2FoldChildren controls whether non-urgent child tasks fold under their top-level parent goal in board
	// projection under todos_v2=true (#16098). nil is true (the default).
	TodosV2FoldChildren *bool `json:"todos_v2_fold_children,omitempty"`
	// TodosV2QuietHours is an optional 24-hour local-time quiet window ("HH:MM-HH:MM") under todos_v2=true during
	// which routine non-card, non-P0, non-notify_user pushes downgrade to LevelP2 (#16433). Empty disables it.
	TodosV2QuietHours string `json:"todos_v2_quiet_hours,omitempty"`
	// TodosV2DigestWindowMinutes is an optional burst-coalescing window in minutes under todos_v2=true (#16433):
	// 0 (default, disabled), 30, 60, or 120.
	TodosV2DigestWindowMinutes *int `json:"todos_v2_digest_window_minutes,omitempty"`
	// attentionDigest is the effective digest override from the Manager database. Its legacy JSON field remains
	// readable until the owner saves a workspace digest.
	attentionDigest *int
	// IntegrationsV2 retains the saved Labs preference for a downgrade (#14802).
	IntegrationsV2 *bool `json:"integrations_v2,omitempty"`
	// AgentsHighlights enables the experimental Agents Highlights tab (#18803). nil is off (the default).
	AgentsHighlights *bool `json:"agents_highlights,omitempty"`
	// TimelineHighlights enables experimental important-turn markers on the chat timeline (#18813). nil is off (the default).
	TimelineHighlights   *bool  `json:"timeline_highlights,omitempty"`
	VisualAnswersDensity string `json:"visual_answers_density,omitempty"`
	IntelligentUIV1      *bool  `json:"intelligent_ui_v1,omitempty"`
	VisualAnswersLane2B  *bool  `json:"visual_answers_lane2b,omitempty"`
	// MemoryExtensionStandingBytes is how many bytes of the memory extension's standing (always-in-context) entries a
	// standing channel carries when the extension states no budget, and the most it may state above 8192
	// (memoryExtensionBatch.standingBudget, docs/assistant/health.md "Budgets"): 4096 (4 KB, the default when nil),
	// 8192 (8 KB) or 16384 (16 KB). Read on every assembly, so a change applies from the next message.
	MemoryExtensionStandingBytes *int `json:"memory_extension_standing_bytes,omitempty"`
	// MemoryEntityNonMain opens entity-mentioned memory sections (memory_entity.go) to the owner's conversations
	// outside the main chat: direction leaders, space/track conversations and ordinary non-main chats. nil/false is
	// the default and keeps the historical main-conversation-only behavior byte-for-byte; the same switch is the
	// one-step rollback. Read on every assembly, so a change applies from the next message.
	MemoryEntityNonMain *bool `json:"memory_entity_non_main,omitempty"`
	// LabsSeen is the set of experiment IDs acknowledged on any client of this assistant.
	LabsSeen []string `json:"labs_seen,omitempty"`
	// MeetingAttendanceDefault: the role a meeting recording pre-selects on the phone (off, listener, participant;
	// docs/assistant/meeting-minutes.md "Attending a meeting"); nil is off.
	MeetingAttendanceDefault *string `json:"meeting_attendance_default,omitempty"`
	// Meeting transcription stays on the device until the user chooses the hub. A nil glossary is empty;
	// a nil or empty extension reference selects the built-in transcription contribution.
	MeetingTranscriptionDefault *string   `json:"meeting_transcription_default,omitempty"`
	MeetingGlossary             *[]string `json:"meeting_glossary,omitempty"`
	// The reminders while a meeting records (#22603, meeting_guard_settings.go): after MeetingQuietMinutes with no speech
	// (nil: 20, 0: never), at MeetingLimitMinutes of recording (nil: 180, 0: never); MeetingQuietAutoEnd ends a quiet
	// meeting whose reminder nobody answered (nil: off, the owner's default).
	MeetingQuietMinutes           *int    `json:"meeting_quiet_minutes,omitempty"`
	MeetingLimitMinutes           *int    `json:"meeting_limit_minutes,omitempty"`
	MeetingQuietAutoEnd           *bool   `json:"meeting_quiet_auto_end,omitempty"`
	MeetingTranscriptionExtension *string `json:"meeting_transcription_extension,omitempty"`
	// MeetingTranscriptionInstall pins MeetingTranscriptionExtension to the installation the owner named
	// (transcribers.TranscriptionInstall): set with it on every PUT, never by the apps, never shown. Nil for the
	// built-in contribution (or a choice stored before pins were kept).
	MeetingTranscriptionInstall     *string `json:"meeting_transcription_install,omitempty"`
	DictationTranscriptionMode      *string `json:"dictation_transcription_mode,omitempty"`
	DictationTranscriptionExtension *string `json:"dictation_transcription_extension,omitempty"`
	DictationTranscriptionInstall   *string `json:"dictation_transcription_install,omitempty"`
	// DeliveryGate: three-tier closeout gate for PR/Issue tasks (off, merged, live; delivery.go). nil falls back to
	// DoneNeedsDelivery (true -> live, explicit false -> off) and otherwise defaults to merged.
	DeliveryGate *string `json:"delivery_gate,omitempty"`
	// DoneNeedsDelivery: legacy boolean toggle for live delivery gating (true -> live, false -> off; #3306,
	// delivery.go). Kept for backward compatibility alongside DeliveryGate.
	DoneNeedsDelivery *bool `json:"done_needs_delivery,omitempty"`
	// AgentTasks: every agent Persona starts is on a quiet, supervised todo (#3617, agent_tasks.go). nil is off (the
	// default).
	AgentTasks *bool `json:"agent_tasks,omitempty"`
	// TaskLessons: a supervised task accepted after friction teaches its project's next Agents what it learned
	// (#12295, task_lessons.go). nil is off (the default): no model call, no lesson written, no prompt changed.
	TaskLessons *bool `json:"task_lessons,omitempty"`
	// MemoryDreaming consolidates durable preferences and explicit corrections from the idle main chat into
	// dreaming.md (memory_dream.go). nil falls back to manager.json's assistant.memory_dreaming (default off).
	MemoryDreaming *bool `json:"memory_dreaming,omitempty"`
	// CloseEndedTerminals: when an Agent's session ends (its task is done or cancelled, it quit by itself or was told
	// to), its terminal tab is closed too, through the "Archive and close" path (#10355, agent_terminal_close.go).
	// nil is off (the default): the terminal stays, as since #4754.
	CloseEndedTerminals *bool `json:"close_ended_terminals,omitempty"`
	// AgentCardsToOwner is the older on/off form of AgentCardSupervision (#20354), read only while
	// AgentCardSupervision is unset: true resolves to "off", nil or false resolves to "main_only" (the default).
	AgentCardsToOwner *bool `json:"agent_cards_to_owner,omitempty"`
	// AgentCardSupervision controls which ordinary Agents' questions, permissions, plans and terminal dialogs go to a
	// supervising conversation first (ask_owner.go, #22285): "main_only" (default — only Agents on an open supervised
	// to-do originated by Persona's main conversation), "supervised" (any open supervised to-do), "all" (every ordinary
	// Agent, including standalone Agents' ordinary permissions), or "off" (all straight to the owner).
	AgentCardSupervision string `json:"agent_card_supervision,omitempty"`
	// AgentAutoNaming corrects recognizable placeholder names; nil is on. Manual titles are protected.
	AgentAutoNaming *bool `json:"agent_auto_naming,omitempty"`
	// AgentAutoNamingMax counts successful automatic title changes per session; nil is one.
	AgentAutoNamingMax *int `json:"agent_auto_naming_max,omitempty"`
	// AgentAutoNamingIntervalHours enables refresh after new output; nil or zero is off.
	AgentAutoNamingIntervalHours *int `json:"agent_auto_naming_interval_hours,omitempty"`
	// InboxSignals: new Inbox messages the judge links to a supervised task reach its supervisor as the signal inbox
	// (#4293, supervise_inbox.go). nil is off (the default): each one is a supervisor turn.
	InboxSignals *bool `json:"inbox_signals,omitempty"`
	// InboxTodoForward: deterministically forward PR/Issue Inbox items to the bound open to-do's Agent without LLM
	// calls (#12492, inbox_forward.go). nil is off (the default): zero automatic forwards until opted in.
	InboxTodoForward *bool `json:"inbox_todo_forward,omitempty"`
	// PREventsRouteToAgent: when true, new actionable PR events observed by pr_status on an open to-do (merge conflict,
	// current-head CI failure, or current-head changes_requested / actionable review) route directly to the bound Agent
	// (send, queue, or non-user resume), falling back to supervisor wakes when unavailable (#12607, pr_status_route.go).
	// nil is off (the default), preserving existing pr_status supervision behavior.
	PREventsRouteToAgent *bool `json:"pr_events_route_to_agent,omitempty"`
	// InboxPost: the assistant may put a conversation into the Inbox (inbox_post, a task's "put it in the Inbox when
	// done", inbox_post.go). nil is on: a row only comes from the user's own request or a task they set. The Inbox
	// Sources page's switch for it.
	InboxPost *bool `json:"inbox_post,omitempty"`
	// IdleCloseHours: an agent Persona started that has been idle this many hours with nothing going on is closed
	// (tasks_idle.go); 0 turns it off, nil is 12 (the default).
	IdleCloseHours *int `json:"idle_close_hours,omitempty"`
	// ArchiveClosedDays: a closed session idle this many days, on no to-do or only on done ones, is archived by itself
	// (agent_archive_auto.go, #3618); 0 turns it off, nil is 3 (the default).
	ArchiveClosedDays *int `json:"archive_closed_days,omitempty"`
	// ReviewSamplePercent: the share (0–100) of the finished supervised tasks that passed the judge's own check whose
	// review still goes to the main conversation (#3128, supervise_sample.go); the rest the judge closes. nil is 100:
	// every finished task waits for task_review, as before.
	ReviewSamplePercent *int `json:"review_sample_percent,omitempty"`
	// DispatchPolicy is the optional organization policy restricting which conversation classes may hand out work or
	// relay to the main or a leader conversation (dispatch_policy.go). nil or expired: every conversation behaves as
	// without it.
	DispatchPolicy *DispatchPolicy `json:"dispatch_policy,omitempty"`
	// StartDefaults is the optional policy of what task Agents start with beyond what their caller named, by the kind
	// of work (start_defaults.go). nil or expired: every task starts as without it.
	StartDefaults *StartDefaultsPolicy `json:"start_defaults,omitempty"`
	// Rulebooks are the managed rulebooks the owner set up (docs/assistant/rulebooks.md, rulebooks.go): named sets of
	// rules an extension granted assistant.entries.write curates and every owner conversation reads with
	// rulebook_read. Empty (the default): none, and the extensions' rulebook writes are refused.
	Rulebooks []assistantwire.RulebookConfig `json:"rulebooks,omitempty"`
	// Factbooks are the managed factbooks the owner set up (docs/assistant/factbooks.md, factbooks/): named ledger
	// scopes of type fact entries an extension granted assistant.entries.write mirrors when the book's
	// extension_self_write is on. Empty (the default): none, and fact writes are refused.
	Factbooks []assistantwire.FactbookConfig `json:"factbooks,omitempty"`
	// Leaders are the side conversations the user made leaders (#3133, supervise_leader.go): a task one hands out with
	// task_plan is supervised by it instead of the main conversation. Empty (the default): only the main one supervises.
	Leaders []string `json:"leaders,omitempty"`
	// LimitFallbacks are the launchers, first choice first, that a conversation the owner relies on goes on with when a
	// subscription's usage limit stops it, until that limit resets (#14435, limit_fallback.go). Empty (the default):
	// it waits for the reset as before. The assistant writes it through persona_settings; PUT /api/v1/assistant does not.
	LimitFallbacks []string `json:"limit_fallbacks,omitempty"`
	// MachineFallbacks are the backup computers, first choice first, that the main conversation, direction leaders, and
	// unbound default routines fail over to when the primary computer stays offline past MachineFallbackMinutes
	// (#15119, machine_fallback.go). Empty (the default) disables automatic cross-machine failover.
	MachineFallbacks []string `json:"machine_fallbacks,omitempty"`
	// MachineFallbackMinutes is how many minutes a computer must stay offline before automatic failover moves
	// conversations or falls back default routines to MachineFallbacks (#15119). nil or 0 uses the 10-minute default.
	MachineFallbackMinutes *int `json:"machine_fallback_minutes,omitempty"`
	// BriefingWaits tunes the briefing's deterministic wait rows. Nil uses the supervision thresholds. Changes use
	// persona_settings' owner approval or the allowlisted reversible-setting approval in modules.go.
	BriefingWaits moduleValue `json:"briefing_waits,omitempty"`
	// WeeklyReview sets when the module prepares a review and which sources it reads (#19125).
	WeeklyReview moduleValue `json:"weekly_review,omitempty"`
	// Task Workspace stores its progress threshold and its default-off opt-in to automatic triage here.
	ProgressAway            moduleValue `json:"progress_away_hours,omitempty"`
	OwnerWordsTriageEnabled moduleValue `json:"owner_words_triage_enabled,omitempty"`
	// InterjectBackground: a message the user sends while a Claude conversation is still answering moves what runs in
	// the foreground (Bash commands, subagents) to the background, so the message is taken up at once instead of after
	// them (Claude Code 2.1.139 or later, node/assistant_interject.go). nil is off (the default). A round the
	// user did not start is moved to the background by their message either way (owner_preempt.go).
	InterjectBackground *bool `json:"interject_background,omitempty"`
	// ClaudeInteractive: a Claude assistant conversation runs in interactive Claude Code instead of `claude -p`
	// (#10058, node/assistant_tui.go). nil is off (the default). Observed, not documented by Anthropic: a Claude
	// subscription's 5-hour window lasts longer in interactive use; driving the interactive program from Persona may also
	// be read as a different kind of use than it is, so it is the owner's opt-in.
	ClaudeInteractive *bool `json:"claude_interactive,omitempty"`
	// OwnerReplyApproval enables exact, one-shot approval of server-prepared connector batches. It never creates an
	// Always rule. PersistentOwnerActionCards independently keeps only reconstructable proposals pending indefinitely.
	OwnerReplyApproval         *bool `json:"owner_reply_approval,omitempty"`
	PersistentOwnerActionCards *bool `json:"persistent_owner_action_cards,omitempty"`
	// An explicitly empty phrase list disables reply approval. Do not omit it when encoding Settings: an omitted field
	// decodes as nil and would silently restore the default phrases after a write or restart.
	OwnerApprovalPhrases []string `json:"owner_reply_approval_phrases"`
	// LoadAllTools: every Persona tool of an assistant conversation is loaded up front, as before #7317. nil is off
	// (the default): only the frequently used ones are, the rest wait behind ToolSearch (tool_loading.go).
	LoadAllTools *bool `json:"load_all_tools,omitempty"`
	// ToolFolding is the ST1 MCP tool-folding switch (#23568); nil/false is off (default, legacy marks byte-identical).
	ToolFolding *bool `json:"tool_folding,omitempty"`
	// ToolFoldingSensitive selects S2 treatment at ST4: "exclude" (default) or "fold"; ST1 stores/validates only.
	ToolFoldingSensitive string `json:"tool_folding_sensitive,omitempty"`
	// NextSuggestions: chats that have no suggestion of their own (Persona's conversations, Codex and the other
	// runtimes) get the next message suggested by the suggest.next model after a turn (#4644, suggest_next.go). nil is
	// off (the default).
	NextSuggestions *bool `json:"next_suggestions,omitempty"`
	// MainSupervisesOwnTasks: the main conversation follows up the tasks no leader supervises itself. nil is off (the
	// default, #4927): the background supervisor does (supervise_background.go).
	MainSupervisesOwnTasks *bool `json:"main_supervises_own_tasks,omitempty"`
	// AutoSupervisionMessages is the older on/off form of AutoSupervisionMode, read only while the mode is unset: nil
	// or true is all, false is off. A write of the mode keeps it in step (mode != off) for older readers and downgrades.
	AutoSupervisionMessages *bool `json:"auto_supervision_messages,omitempty"`
	// AutoSupervisionMode: which automatic supervision messages (the follow-up messages that wake the main, leader or
	// background supervisor conversation) the assistant sends (supervise_switch.go). all (the default) sends every one;
	// outcomes only a task's terminal handoff, stop, failure, explicit done/blocked/question report and decisions, not
	// the routine checks made while it runs; off none, and what still waits is withdrawn. "" falls back to
	// AutoSupervisionMessages. The task ledger, the owner's own questions and acceptance, permission cards and approval
	// answers do not depend on it.
	AutoSupervisionMode string `json:"auto_supervision_mode,omitempty"`
	// SupervisionTriage is opt-in: eligible routine signals use the Sorting model before waking a supervisor.
	SupervisionTriage *bool `json:"supervision_triage,omitempty"`
	// PromptContextDedup enables grouped supervision entries and omits the About Me notes from compaction recovery.
	PromptContextDedup *bool `json:"prompt_context_dedup,omitempty"`
	// SupervisionBatchMinutes independently batches routine supervision per final recipient, anchored at its first
	// routine signal. Nil or 0 preserves the legacy shared gather and spacing. Immediate signals bypass the batch.
	SupervisionBatchMinutes *int `json:"supervision_batch_minutes,omitempty"`
	// SupervisionDigestEnabled opts into the unified routine digest: configurable per-to-do spacing and semantic
	// dedup, with fail-open model urgency screening. Nil preserves the older manager-configured batch behavior.
	SupervisionDigestEnabled *bool `json:"supervision_digest_enabled,omitempty"`
	// SupervisionTodoIntervalMinutes is the least time between routine wakes for one to-do while the digest is on.
	SupervisionTodoIntervalMinutes *int `json:"supervision_todo_interval_minutes,omitempty"`
	// SupervisionDedupWindowMinutes bounds elapsed-time semantic fingerprint suppression while the digest is on.
	SupervisionDedupWindowMinutes *int `json:"supervision_dedup_window_minutes,omitempty"`
	// QuestionTimeoutMinutes: an Agent's question that is none of the owner's six decisions and stays unanswered this
	// long is answered with "go on with your best judgment and state your assumption" (ask_timeout.go). Nil or 0 is
	// off (the default): such a question waits as before.
	QuestionTimeoutMinutes *int `json:"question_timeout_minutes,omitempty"`
	// BackgroundSupervisorKeepsContext: the background supervisor is one long conversation again from its next round,
	// keeping each later round in context, as before #7315 (rounds already run from the first turn stay on their own
	// branches). nil is off (the default): each round starts from its first turn with only that round's facts and tools
	// (supervise_round.go).
	BackgroundSupervisorKeepsContext *bool `json:"background_supervisor_keeps_context,omitempty"`
	// MainHandoffSkipsBackground: a new main conversation (New main chat, the idle rotation) carries over only the
	// owner's own recent exchanges, not the background rounds (supervision, other conversations' messages, patrols,
	// follow-ups, task notices; prompts.BackgroundRounds). false is off (the default): the recent messages are every
	// round's, as before. The summary is carried over either way.
	MainHandoffSkipsBackground bool `json:"main_handoff_skips_background,omitempty"`
	// ChatReplyRelay: after a conversation wrote into a Lark chat as the user, other people's new messages there are
	// told to it (chat_reply.go). nil is off (the default); on while true, and turning it off drops those still queued.
	ChatReplyRelay *bool `json:"chat_reply_relay,omitempty"`
	// ChatReplyHinted: the one-time hint that the feature exists was given to a conversation (chat_reply.go). The
	// assistant writes it itself; PUT /api/v1/assistant does not.
	ChatReplyHinted bool `json:"chat_reply_hinted,omitempty"`
	// ChatReplyMutedChats are Lark chats (by feed ID) where chat_reply relays are stopped even while
	// assistant.chat_reply_relay is on (chat_reply.go). Written through persona_settings; PUT /api/v1/assistant does not.
	ChatReplyMutedChats []chatReplyMutedChat `json:"chat_reply_muted_chats,omitempty"`
	// BackgroundSupervisor is the background supervisor's conversation, on BackgroundSupervisorMachineID, started at
	// BackgroundSupervisorAt: made on first use, "" until then. BackgroundSupervisorAnnounced: the main conversation
	// was told once that it follows up its tasks. The assistant writes these itself; PUT /api/v1/assistant does not.
	BackgroundSupervisor          string     `json:"background_supervisor,omitempty"`
	BackgroundSupervisorMachineID string     `json:"background_supervisor_machine_id,omitempty"`
	BackgroundSupervisorAt        *time.Time `json:"background_supervisor_at,omitempty"`
	BackgroundSupervisorAnnounced bool       `json:"background_supervisor_announced,omitempty"`
}

// chatReplyMutedChat is one Lark chat excluded from chat_reply relays (chat_reply.go,
// persona_settings assistant.chat_reply_relay_muted_chats).
type chatReplyMutedChat struct {
	Chat  string `json:"chat"`
	Title string `json:"title,omitempty"`
}

// FormerMain is a main conversation that was replaced, and until when it was the main one.
type FormerMain struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	Until     time.Time `json:"until"`
}

// settingsBook keeps the settings read last (with no database: the only copy).
type settingsBook struct {
	change      sync.Mutex // one change at a time
	mu          sync.Mutex
	cached      *Settings
	at          time.Time
	gen         uint64 // counts the changes saved: a read begun before one does not replace what it saved
	mcpLanguage string
}

// savedSettings are the settings as saved (zero when never written); false when they could not be read.
func (s *Service) savedSettings(ctx context.Context) (Settings, bool) {
	b := &s.prefs
	st := s.store()
	b.mu.Lock()
	if b.cached != nil && (st == nil || time.Since(b.at) < settingsFresh) {
		v := *b.cached
		b.mu.Unlock()
		return v, true
	}
	gen := b.gen
	b.mu.Unlock()
	var v Settings
	if st != nil {
		var err error
		if attention, ok := st.(attentionPreferenceStore); ok {
			v.attentionDigest, err = attention.SettingsWithAttentionDigest(ctx, settingsKey, &v)
		} else {
			_, err = st.Setting(ctx, settingsKey, &v)
		}
		if err != nil {
			s.logf("assistant: settings: %v", err)
			return Settings{}, false
		}
	}
	b.mu.Lock()
	if b.gen == gen { // no change was saved meanwhile (else what this read is older than what is cached)
		b.cached, b.at = &v, time.Now()
	} else if b.cached != nil {
		v = *b.cached
	}
	b.mu.Unlock()
	return v, true
}

// updateSettings changes the saved settings with fn (which may refuse) and saves them.
func (s *Service) updateSettings(ctx context.Context, fn func(*Settings) error) (Settings, error) {
	return s.updateSettingsSaveChecked(ctx, fn, nil, nil)
}

// updateSettingsChecked also checks the freshly read saved state while holding the settings write lock. The automatic
// reversible-setting path uses it to reject a concurrent edit instead of rebasing its recorded before-image.
func (s *Service) updateSettingsChecked(ctx context.Context, fn func(*Settings) error, check func(Settings) error) (Settings, error) {
	return s.updateSettingsSaveChecked(ctx, fn, nil, check)
}

// updateSettingsSave is updateSettings with an optional atomic writer for state that must change with the settings.
// The ordinary path still writes only the assistant setting; a custom writer receives the store and complete value.
func (s *Service) updateSettingsSave(ctx context.Context, fn func(*Settings) error, save func(context.Context, Store, Settings) error) (Settings, error) {
	return s.updateSettingsSaveChecked(ctx, fn, save, nil)
}

// updateSettingsSaveChecked composes the optional freshly-read-state check and atomic writer under one settings lock.
func (s *Service) updateSettingsSaveChecked(ctx context.Context, fn func(*Settings) error, save func(context.Context, Store, Settings) error, check func(Settings) error) (Settings, error) {
	b := &s.prefs
	b.change.Lock()
	defer b.change.Unlock()
	b.mu.Lock()
	b.at = time.Time{} // read them again
	b.mu.Unlock()
	v, ok := s.savedSettings(ctx)
	if !ok {
		return Settings{}, errAssistantSettingsUnread
	}
	if check != nil {
		if err := check(v); err != nil {
			return Settings{}, err
		}
	}
	mcpSettings := func(v Settings) settings.MCPToolSettings {
		v = s.effective(ctx, v)
		return settings.NewMCPToolSettings(v.ToolFolding, v.LoadAllTools, v.WorkGuide, v.Dashboards, v.TodosV2, v.OwnerReplyApproval,
			v.tasksKernelOn(), v.settingsV2On(), v.MachineID, v.Main, v.mainRouteMachine(),
			v.BackgroundSupervisor, cmp.Or(v.BackgroundSupervisorMachineID, v.MachineID), v.Leaders)
	}
	before := mcpSettings(v)
	if err := fn(&v); err != nil {
		return Settings{}, err
	}
	if proto.IsExternalLauncher(v.Launcher) {
		return Settings{}, i18n.Err("external-adapter.purpose_unsupported")
	}
	st := s.store()
	if st == nil && save != nil {
		return Settings{}, errors.New("no database on this hub")
	}
	if st != nil {
		var err error
		if save != nil {
			err = save(ctx, st, v)
		} else {
			err = st.PutSetting(ctx, settingsKey, v)
		}
		if err != nil {
			return Settings{}, err
		}
	}
	b.mu.Lock()
	b.cached, b.at = &v, time.Now()
	b.gen++
	b.mu.Unlock()
	if before.Changed(mcpSettings(v)) {
		s.mcpChanges.Notify()
	}
	return v, nil
}

const (
	todosV2AutoSeenOff           = "off"
	todosV2AutoSeenSubtasks      = "subtasks"
	todosV2AutoSeenAllAutonomous = "all_autonomous"

	todosV2DefaultPendingReviewSLAHours = 24
	todosV2DefaultCanWaitSLAHours       = 48
	todosV2DefaultDigestWindowMinutes   = 0
)

var (
	todosV2AutoSeenModes           = []string{todosV2AutoSeenOff, todosV2AutoSeenSubtasks, todosV2AutoSeenAllAutonomous}
	todosV2PendingReviewSLAOptions = []int{0, 12, 24, 48}
	todosV2CanWaitSLAOptions       = []int{0, 24, 48, 72}
	todosV2DigestWindowOptions     = []int{0, 30, 60, 120}
	// memoryExtensionStandingOptions are the standing budgets the owner may choose, in bytes: 4 KB (the default), 8 KB
	// and 16 KB.
	memoryExtensionStandingOptions = []int{memoryExtensionStandingDefault, 8192, memoryExtensionStandingCeiling}
)

// memoryExtensionStandingBytes is the owner's choice of the memory extension's standing budget (Settings.
// MemoryExtensionStandingBytes); an unset or unknown value is memoryExtensionStandingDefault.
func (v Settings) memoryExtensionStandingBytes() int {
	if v.MemoryExtensionStandingBytes != nil && slices.Contains(memoryExtensionStandingOptions, *v.MemoryExtensionStandingBytes) {
		return *v.MemoryExtensionStandingBytes
	}
	return memoryExtensionStandingDefault
}

// memoryExtensionStandingBytes is the owner's choice as saved now (settingsLastGood: a failed read keeps the last one
// read), for each assembly of a standing channel.
func (s *Service) memoryExtensionStandingBytes(ctx context.Context) int {
	v, _ := s.settingsLastGood(ctx)
	return v.memoryExtensionStandingBytes()
}

func (v Settings) workGuideOn() bool   { return v.WorkGuide == nil || *v.WorkGuide }
func (v Settings) todosV2On() bool     { return v.TodosV2 == nil || *v.TodosV2 }
func (v Settings) tasksKernelOn() bool { return v.TasksKernel.enabled() }
func (v Settings) settingsV2On() bool  { return v.SettingsV2.state != labsOff }

func (v Settings) hasTaskWorkspaceSettings() bool {
	return len(v.Leaders) > 0 || string(v.OwnerWordsTriageEnabled) == "true" ||
		v.todosV2PendingReviewSLAHours() != todosV2DefaultPendingReviewSLAHours ||
		v.todosV2CanWaitSLAHours() != todosV2DefaultCanWaitSLAHours ||
		v.todosV2DigestWindowMinutes() != todosV2DefaultDigestWindowMinutes || v.todosV2QuietHours() != ""
}

func (v Settings) promptContextDedupOn() bool {
	return v.PromptContextDedup != nil && *v.PromptContextDedup
}

// SettingsV2Enabled reports the assistant's effective Labs preference.
func (s *Service) SettingsV2Enabled(ctx context.Context) bool {
	v, _ := s.settingsLastGood(ctx)
	return v.settingsV2On()
}
func (v Settings) restartAutoResumeOn() bool {
	return v.RestartAutoResume != nil && *v.RestartAutoResume
}
func (v Settings) agentsHighlightsOn() bool {
	return v.AgentsHighlights != nil && *v.AgentsHighlights
}
func (v Settings) timelineHighlightsOn() bool {
	return v.TimelineHighlights != nil && *v.TimelineHighlights
}

// labsPreference distinguishes an omitted Labs preference from an explicit opt-out.
type labsPreference struct{ state uint8 }

const (
	labsUnset = settings.LabsUnset
	labsOff   = settings.LabsOff
	labsOn    = settings.LabsOn
)

func (v labsPreference) isSet() bool   { return v.state != labsUnset }
func (v labsPreference) enabled() bool { return v.state == labsOn }

func (v labsPreference) MarshalJSON() ([]byte, error) {
	return settings.MarshalLabsPreference(v.state)
}

func (v *labsPreference) UnmarshalJSON(data []byte) error {
	return settings.UnmarshalLabsPreference(data, &v.state)
}

func (v Settings) todosV2AutoSeenMode() string {
	if slices.Contains(todosV2AutoSeenModes, v.TodosV2AutoSeen) {
		return v.TodosV2AutoSeen
	}
	return todosV2AutoSeenAllAutonomous
}

func (v Settings) todosV2PendingReviewSLAHours() int {
	if v.TodosV2PendingReviewSLAHours != nil && slices.Contains(todosV2PendingReviewSLAOptions, *v.TodosV2PendingReviewSLAHours) {
		return *v.TodosV2PendingReviewSLAHours
	}
	return todosV2DefaultPendingReviewSLAHours
}

func (v Settings) todosV2CanWaitSLAHours() int {
	if v.TodosV2CanWaitSLAHours != nil && slices.Contains(todosV2CanWaitSLAOptions, *v.TodosV2CanWaitSLAHours) {
		return *v.TodosV2CanWaitSLAHours
	}
	return todosV2DefaultCanWaitSLAHours
}

func (v Settings) todosV2FoldChildrenOn() bool {
	return v.TodosV2FoldChildren == nil || *v.TodosV2FoldChildren
}

func (v Settings) todosV2QuietHours() string {
	raw := strings.TrimSpace(v.TodosV2QuietHours)
	if raw == "" {
		return ""
	}
	if _, ok := parseTodosV2QuietHours(raw); !ok {
		return ""
	}
	return raw
}

func (v Settings) todosV2DigestWindowMinutes() int {
	if v.attentionDigest != nil {
		return *v.attentionDigest
	}
	if v.TodosV2DigestWindowMinutes != nil && slices.Contains(todosV2DigestWindowOptions, *v.TodosV2DigestWindowMinutes) {
		return *v.TodosV2DigestWindowMinutes
	}
	return todosV2DefaultDigestWindowMinutes
}

// prEventsRouteToAgentOn reports whether assistant.pr_events_route_to_agent is enabled (off by default).
func (s *Service) prEventsRouteToAgentOn(ctx context.Context) bool {
	v := s.settings(ctx).PREventsRouteToAgent
	return v != nil && *v
}

// settings are the settings in effect, what the rest of the package reads (the main conversation, the machine, the time
// zone; isMain and mainTasksQuiet for short): the machine one the hub has (else the hub's default), the launcher the
// assistant's own (else hub.json's, else claude; Model configuration › Main chat goes over it: launcherNow). A read that fails once
// they were read serves those (settingsLastGood): the zero value would say there is no main conversation, which
// would let it be archived and title it by its first message for that moment.
func (s *Service) settings(ctx context.Context) Settings {
	v, _ := s.settingsLastGood(ctx)
	return s.effective(ctx, v)
}

func (s *Service) effective(ctx context.Context, v Settings) Settings {
	def := s.hello(ctx).Assistant
	if v.MachineID == "" || !slices.Contains(def.Machines, v.MachineID) {
		v.MachineID = def.MachineID
	}
	if v.Launcher == "" {
		v.Launcher = def.Launcher
	}
	if v.Launcher == "" {
		v.Launcher = "claude"
	}
	if def.SupervisionBatchMinutes != nil {
		v.SupervisionBatchMinutes = def.SupervisionBatchMinutes
	}
	return v
}

// notes is what the assistant knows about the user: edited in the app, else manager.json's assistant.notes.
func (s *Service) notes(ctx context.Context) string {
	if n := s.settings(ctx).Notes; n != nil {
		return strings.TrimSpace(*n)
	}
	return strings.TrimSpace(s.hello(ctx).OwnerNotes)
}

func quietOn(v *bool) bool { return v == nil || *v }

// mainTasksQuiet: a task opened from the main conversation now is quiet (main_tasks_quiet, on by default).
func (s *Service) mainTasksQuiet(ctx context.Context) bool {
	return quietOn(s.settings(ctx).MainTasksQuiet)
}

func (v Settings) supervisedTasksQuietUnreadOn() bool {
	return v.SupervisedTasksQuietUnread != nil && *v.SupervisedTasksQuietUnread
}

func (s *Service) supervisedTasksQuietUnread(ctx context.Context) bool {
	return s.settings(ctx).supervisedTasksQuietUnreadOn()
}

// interjectBackground: a message sent while a conversation answers moves its foreground work to the background
// (interject_background, off by default). The owner's message to a round they did not start does so whatever this says
// (owner_preempt.go).
// claudeInteractive: Claude assistant conversations run in interactive Claude Code (claude_interactive, off by default).
func (s *Service) claudeInteractive(ctx context.Context) bool {
	v := s.settings(ctx).ClaudeInteractive
	return v != nil && *v
}

var defaultOwnerApprovalPhrases = []string{"发", "同意"} // i18n-ignore: exact affirmative owner input, not displayed text

func ownerReplyApprovalOn(v Settings) bool {
	return v.OwnerReplyApproval != nil && *v.OwnerReplyApproval
}

func persistentOwnerActionCardsOn(v Settings) bool {
	return v.PersistentOwnerActionCards != nil && *v.PersistentOwnerActionCards
}

// ownerApprovalPhrases returns the exact affirmative replies in effect. Nil
// means the documented defaults; an explicitly empty list disables chat
// approval without touching ordinary Allow/Deny cards or existing grants.
func ownerApprovalPhrases(v Settings) ([]string, error) {
	phrases := v.OwnerApprovalPhrases
	if phrases == nil {
		phrases = defaultOwnerApprovalPhrases
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(phrases))
	if len(phrases) > 8 {
		return nil, errors.New("owner_reply_approval_phrases accepts at most 8 phrases")
	}
	for _, phrase := range phrases {
		if phrase == "" || strings.TrimSpace(phrase) != phrase || len([]rune(phrase)) > 32 || seen[phrase] {
			return nil, errors.New("owner_reply_approval_phrases must contain unique, trimmed phrases of 1–32 characters")
		}
		seen[phrase] = true
		out = append(out, phrase)
	}
	return out, nil
}

func ownerApprovalPhrase(v Settings, text string) bool {
	if !ownerReplyApprovalOn(v) {
		return false
	}
	phrases, err := ownerApprovalPhrases(v)
	if err != nil {
		return false // invalid persisted configuration fails closed
	}
	text = ownerApprovalFoldLatin(strings.TrimSpace(text))
	for _, phrase := range phrases {
		if text == ownerApprovalFoldLatin(phrase) {
			return true
		}
	}
	return false
}

// ownerApprovalFoldLatin folds ASCII Latin capitals only. Unicode simple
// folding would make distinct non-Latin code points (for example long s and s)
// authorize one another, which is broader than an exact reply.
func ownerApprovalFoldLatin(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, text)
}

func ownerApprovalPhrasesForView(v Settings) []string {
	phrases, err := ownerApprovalPhrases(v)
	if err != nil {
		return v.OwnerApprovalPhrases
	}
	return phrases
}

func (s *Service) interjectBackground(ctx context.Context) bool {
	v := s.settings(ctx).InterjectBackground
	return v != nil && *v
}

// startRequestedTasks: task_plan starts the tasks the user asked for without waiting for "Start" (start_requested_tasks,
// on by default).
func (s *Service) startRequestedTasks(ctx context.Context) bool {
	return quietOn(s.settings(ctx).StartRequestedTasks)
}

// Bounds of recording_audio_days and recording_text_days (0: forever) and of the old recording_days (no forever).
const (
	minRecordingDays = 0
	maxRecordingDays = 3650
)

// recordingDaysValid: d is a saved retention within bounds (the old recording_days had no forever).
func recordingDaysValid(d *int, legacy bool) bool {
	return d != nil && *d >= minRecordingDays && *d <= maxRecordingDays && (!legacy || *d > 0)
}

// recordingAudioDays is how many days a recording's audio is kept (recording_audio_days, else the old
// recording_days, else 14); 0 means forever.
func (s *Service) recordingAudioDays(ctx context.Context) int {
	return recordingAudioDaysOf(s.settings(ctx))
}

func recordingAudioDaysOf(v Settings) int {
	if recordingDaysValid(v.RecordingAudioDays, false) {
		return *v.RecordingAudioDays
	}
	if recordingDaysValid(v.RecordingDays, true) {
		return *v.RecordingDays
	}
	return kb.DefaultRecordingDays
}

// recordingTextDays is how many days a recording's text stays in the knowledge base (recording_text_days); 0, the
// default, means forever.
func (s *Service) recordingTextDays(ctx context.Context) int {
	return recordingTextDaysOf(s.settings(ctx))
}

func recordingTextDaysOf(v Settings) int {
	if recordingDaysValid(v.RecordingTextDays, false) {
		return *v.RecordingTextDays
	}
	return kb.DefaultRecordingTextDays
}

// Bounds of minutes_days.
const (
	minMinutesDays = 0
	maxMinutesDays = 3650
)

// minutesDaysSetting is minutes_days as saved, 0 when unset or out of bounds (kb.MinutesDaysFor: the default).
func minutesDaysSetting(v Settings) int {
	if d := v.MinutesDays; d != nil && *d >= minMinutesDays && *d <= maxMinutesDays {
		return *d
	}
	return 0
}

// minutesDays is the effective minutes_days: 0 means forever (the default, and always while the text is kept
// forever); otherwise never fewer than recording_text_days.
func (s *Service) minutesDays(ctx context.Context) int {
	v := s.settings(ctx)
	return kb.MinutesDaysFor(minutesDaysSetting(v), recordingTextDaysOf(v))
}

// meetingRoles are the values of meeting_attendance_default, off (the default) first.
var meetingRoles = []string{recordingwire.AttendanceOff, recordingwire.AttendanceListener, recordingwire.AttendanceParticipant}

// meetingAttendanceDefault is the role a meeting recording pre-selects (meeting_attendance_default, off by default).
func (s *Service) meetingAttendanceDefault(ctx context.Context) string {
	return meetingAttendanceOf(s.settings(ctx))
}

// meetingAttendanceOf is meetingAttendanceDefault of settings already read (the view reads them once).
func meetingAttendanceOf(v Settings) string {
	if r := v.MeetingAttendanceDefault; r != nil && slices.Contains(meetingRoles, *r) {
		return *r
	}
	return recordingwire.AttendanceOff
}

// settingsLastGood is savedSettings, except that a transient read failure serves the settings read last when there
// are any. A false result means neither a read nor a last good copy is available. Callers whose default would be
// destructive use it: the recording retention falling back to 14 days for one
// locked-database round would make the next KB prune delete recordings the user kept for longer (#4008). Callers for
// which a stale value is risky (kbZone: moving the archive into a possibly old time zone) keep using savedSettings.
func (s *Service) settingsLastGood(ctx context.Context) (Settings, bool) {
	if v, ok := s.savedSettings(ctx); ok {
		return v, true
	}
	rejectTodoListCache(ctx)
	s.prefs.mu.Lock()
	cached := s.prefs.cached // a save during the failed read may already have put newer settings here
	var v Settings
	if cached != nil {
		v = *cached
	}
	s.prefs.mu.Unlock()
	return v, cached != nil
}

// ensureSettingsReadable lets channel entry points retry a cold read failure. An empty store is a valid profile.
func (s *Service) ensureSettingsReadable(ctx context.Context) error {
	if _, ok := s.settingsLastGood(ctx); !ok {
		return errAssistantSettingsUnread
	}
	return nil
}

// recordingTextDaysNow is recordingTextDays for the knowledge base's engine, which has no context of its own. A
// transient settings read failure keeps the value read last (settingsLastGood); settings never successfully read keep
// the text forever, so one locked-database round can never shorten the retention and prune recordings early.
func (s *Service) recordingTextDaysNow() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	if !ok {
		return 0
	}
	return recordingTextDaysOf(v)
}

// recordingAudioDaysNow is recordingAudioDays for the knowledge base's engine, read like recordingTextDaysNow; only
// settings never successfully read fall back to the default.
func (s *Service) recordingAudioDaysNow() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	if !ok {
		return kb.DefaultRecordingDays
	}
	return recordingAudioDaysOf(v)
}

// minutesDaysNow is minutes_days as saved for the knowledge base's engine (0: forever by default), read like
// recordingTextDaysNow: a transient failure keeps the value read last, so it never deletes minutes the user kept for
// longer. The engine raises only positive values to recording_text_days (kb.Engine.MinutesDays).
func (s *Service) minutesDaysNow() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	if !ok {
		return 0
	}
	return minutesDaysSetting(v)
}

// kbTopics: the knowledge base organizes knowledge points by topic (kb_topics, on by default).
func (s *Service) kbTopics(ctx context.Context) bool { return quietOn(s.settings(ctx).KBTopics) }

// mainBackgroundFolded: the apps fold the main conversation's background rounds (main_background_folded, on by default).
func (s *Service) mainBackgroundFolded(ctx context.Context) bool {
	return quietOn(s.settings(ctx).MainBackgroundFolded)
}

func (v Settings) foldRoutineRelayReplies() bool {
	return v.FoldRoutineRelayReplies != nil && *v.FoldRoutineRelayReplies
}

// recentTaskChats: the apps' sidebar Recent lists the scheduled tasks' chats too (recent_task_chats, off by default).
func (s *Service) recentTaskChats(ctx context.Context) bool {
	v := s.settings(ctx).RecentTaskChats
	return v != nil && *v
}

// kbTopicsNow is kbTopics for the knowledge base loop, from the last settings read well: a database that does not
// answer neither starts nor stops the curation.
func (s *Service) kbTopicsNow() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	return !ok || quietOn(v.KBTopics)
}

// launcherNow is the launcher new conversations start with: Model configuration › Main chat's, else the assistant's own.
func (s *Service) launcherNow(ctx context.Context) string {
	if rec, err := s.models().ModelRecord(ctx, "assistant"); err == nil && rec.Binding.Provider != "" {
		return strings.TrimPrefix(rec.Binding.Provider, "launcher.")
	}
	return s.settings(ctx).Launcher
}

// mainLauncherNow resolves the main-only binding without changing new-chat defaults.
// An unreadable main override must not become permission to probe another launcher.
func (s *Service) mainLauncherNow(ctx context.Context) string {
	binding, err := s.models().ResolveModel(ctx, models.PurposeMain)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(binding.Provider, "launcher.")
}

// profile is what the hub's features need of the settings (Snapshot.Profile); tasks are the scheduled tasks and todos
// the open todos' agents as reported (either nil: unreadable, and Keep is left out, so the nodes keep what they list;
// Keep is left out too when what places the directions' sessions cannot be read, directionKeep). nil when the
// settings could not be read.
func (s *Service) profile(ctx context.Context, tasks []TaskView, todos *TodoReport) *Profile {
	saved, ok := s.savedSettings(ctx)
	if !ok {
		return nil
	}
	v := s.effective(ctx, saved)
	p := &Profile{MachineID: v.MachineID, Main: v.Main, MainMachineID: v.MainMachineID, Launcher: v.Launcher, Timezone: v.Timezone,
		ExtensionOwners: s.extensionOwners(ctx), Attention: s.attentionProfile(ctx),
		SupervisedTasksQuietUnread: v.supervisedTasksQuietUnreadOn()}
	if tasks != nil && todos != nil {
		if placed, err := s.directionKeep(ctx, v); err != nil {
			s.logf("assistant: keep: %v", err)
		} else {
			rows, _, _ := s.logicalIndex()
			var canon func(string) string
			if d := s.physicalDevices(); d != nil {
				canon = d.Canonical
			}
			p.Keep = logicalrow.ResolveKeep(keptSessions(v, tasks, todos.Links, s.leadSessions(ctx, v), s.spaceKeep(ctx, v), placed), rows, s.isArchived, canon)
		}
	}
	return p
}

// keptSessions are the conversations their machines list however long they have been quiet: main, former mains,
// scheduled tasks, open todo agents, background supervisor, current leaders, spaceKeep, and directionKeep (#4510,
// #10941, #11392, #11515). logicalrow.ResolveKeep resolves logical entries to active physical segments.
func keptSessions(v Settings, tasks []TaskView, links []TodoLink, leads, convs, placed []SessionRef) []SessionRef {
	out := []SessionRef{}
	add := func(machine, id string) {
		if machine != "" && id != "" && !slices.Contains(out, SessionRef{MachineID: machine, SessionID: id}) {
			out = append(out, SessionRef{MachineID: machine, SessionID: id})
		}
	}
	add(v.mainRouteMachine(), v.Main)
	for _, f := range v.Former { // archived, still to be found
		add(f.MachineID, f.SessionID)
	}
	for _, t := range tasks {
		add(t.RunMachineID, t.RunSessionID)
	}
	for _, l := range links {
		add(l.MachineID, l.SessionID)
	}
	add(v.BackgroundSupervisorMachineID, v.BackgroundSupervisor)
	for _, group := range [][]SessionRef{leads, convs, placed} {
		for _, r := range group {
			add(r.MachineID, r.SessionID)
		}
	}
	return out
}

// leadSessions are the current leaders' conversations (assistant.leaders without the main one), each on the computer
// its direction record names, else the assistant's (a leader not recorded yet, or the records unreadable). An ended
// direction is no longer in assistant.leaders, so its conversation leaves the set.
func (s *Service) leadSessions(ctx context.Context, v Settings) []SessionRef {
	if len(v.Leaders) == 0 {
		return nil
	}
	b := &s.directions
	b.mu.Lock()
	loaded := s.directionsLocked(ctx)
	out := make([]SessionRef, 0, len(v.Leaders))
	var resolveIdx []int
	for _, id := range v.Leaders {
		if id == "" || id == v.Main {
			continue
		}
		if d := b.m[id]; loaded && d != nil && d.Outside != nil {
			if d.Outside.MachineID != "" && d.Outside.SessionID != "" {
				out = append(out, SessionRef{MachineID: d.Outside.MachineID, SessionID: d.Outside.SessionID})
			}
			continue // never keep a synthetic direction id as though it were a conversation
		}
		machine := ""
		if d := b.m[id]; loaded && d != nil && d.MachineID != "" {
			machine = d.MachineID
		}
		if machine == "" {
			resolveIdx = append(resolveIdx, len(out))
		}
		out = append(out, SessionRef{MachineID: machine, SessionID: id})
	}
	b.mu.Unlock()
	for _, idx := range resolveIdx {
		out[idx].MachineID = cmp.Or(s.conversationMachine(ctx, out[idx].SessionID, ""), v.MachineID)
	}
	return out
}

// settingsChanged: the hub learns them (the snapshot's profile) and the next message reads the time in the new zone.
func (s *Service) settingsChanged(ctx context.Context) {
	s.syncAutoSupervision(ctx)          // the automatic-supervision switch takes effect now (supervise_switch.go)
	s.releaseOwnerAgentCards(ctx)       // Agents' cards a supervisor holds go to the owner once that switch is on (ask_owner.go)
	s.transcriptionSettingsChanged(ctx) // only another contribution chosen drops the readiness answer
	s.ProfileChanged(ctx)
	s.syncAgyIdleCompactionToNodes(ctx)
	s.revalidateFailedStartDeferrals(ctx)
	s.publish(ctx)
}

// assistantCwd is this manager's assistant directory on d, or "" while d has not reported its home.
func (s *Service) assistantCwd(d Device) string {
	return stateDirOn(d.Home, d.DataDir, identity.AssistantDirName(s.id))
}

// stateDirOn is the directory name in a machine's state directory: its data directory when it reported one (a custom
// PERSONA_HOME), else ~/.persona; "" while it has not reported its home.
func stateDirOn(home, dataDir, name string) string {
	if home == "" {
		return ""
	}
	if dataDir != "" {
		return path.Join(dataDir, name)
	}
	return path.Join(home, ".persona", name)
}

type assistantView struct {
	assistantwire.TodoReadMetadata
	MachineHandoffs         bool                   `json:"machine_handoffs,omitempty"`
	WorkspaceNamingVersion  string                 `json:"workspace_naming_version"`
	EffectiveWorkspaceRules workspacenaming.Rules  `json:"effective_workspace_rules"`
	SystemDefaults          *workspacenaming.Rules `json:"system_defaults,omitempty"`
	Settings
	Manager                    string             `json:"manager"`
	PermissionDefaults         permissionDefaults `json:"permission_defaults"`
	Cwd                        string             `json:"cwd"`
	Conversations              []proto.Session    `json:"conversations"`
	NotesEffective             string             `json:"notes_effective"`  // what the assistant is told about the user
	MainTasksQuiet             bool               `json:"main_tasks_quiet"` // in effect (the setting's own is left out while unset)
	SupervisedTasksQuietUnread bool               `json:"supervised_tasks_quiet_unread"`
	ApprovalPlainExplain       bool               `json:"approval_plain_explain"`
	PromptWorkerSlim           bool               `json:"prompt_worker_slim"`
	ApprovalMirrorMain         bool               `json:"approval_mirror_main"`
	ApprovalMirrorTools        []string           `json:"approval_mirror_tools"`
	IdleAutoCompact            bool               `json:"idle_auto_compact"`
	IdleAutoCompactMinutes     int                `json:"idle_auto_compact_minutes"`
	IdleAutoCompactTokens      int                `json:"idle_auto_compact_tokens"`
	MainAutoCompactTokens      int                `json:"main_auto_compact_tokens"`
	IdleAutoRotate             bool               `json:"idle_auto_rotate"`
	IdleAutoRotateMinutes      int                `json:"idle_auto_rotate_minutes"`
	IdleAutoRotateTurns        int                `json:"idle_auto_rotate_turns"`
	IdleAutoRotateDays         int                `json:"idle_auto_rotate_days"`
	AgyIdleAutoCompact         bool               `json:"agy_idle_auto_compact"`
	AgyIdleAutoCompactMinutes  int                `json:"agy_idle_auto_compact_minutes"`
	AgyIdleAutoCompactTokens   int                `json:"agy_idle_auto_compact_tokens"`
	CacheKeepalive             bool               `json:"cache_keepalive"`
	CacheKeepaliveMinutes      int                `json:"cache_keepalive_minutes"`
	CacheKeepaliveMax          int                `json:"cache_keepalive_max"`
	IdleReleaseMinutes         int                `json:"idle_release_minutes"`
	// StartRequestedTasks is in effect, like MainTasksQuiet.
	StartRequestedTasks             bool   `json:"start_requested_tasks"`
	TaskWorkspacePreference         string `json:"task_workspace_preference"`
	ReadonlyMode                    string `json:"readonly_mode"`
	OrchestrationPolicy             string `json:"orchestration_policy"`
	MaxReworkRounds                 int    `json:"max_rework_rounds"`
	AutopullIdleDirections          bool   `json:"autopull_idle_directions"`
	AutopullReplenishIdleDirections bool   `json:"autopull_replenish_idle_directions"`
	// RecordingDays, DeliveryGate and DoneNeedsDelivery are in effect, like MainTasksQuiet. RecordingDays is the old
	// name of RecordingAudioDays, for clients from before #16412 (0: forever).
	RecordingDays      int    `json:"recording_days"`
	RecordingAudioDays int    `json:"recording_audio_days"`
	RecordingTextDays  int    `json:"recording_text_days"`
	DeliveryGate       string `json:"delivery_gate"`
	DoneNeedsDelivery  bool   `json:"done_needs_delivery"`
	// MinutesDays is in effect: 0 means forever (the default); otherwise never fewer than RecordingTextDays.
	MinutesDays int `json:"minutes_days"`
	// KBTopics is in effect, like MainTasksQuiet.
	KBTopics bool `json:"kb_topics"`
	// Dashboards is in effect (off until the owner turns it on).
	Dashboards bool `json:"dashboards"`
	// MainBackgroundFolded is in effect, like MainTasksQuiet.
	MainBackgroundFolded    bool `json:"main_background_folded"`
	FoldRoutineRelayReplies bool `json:"fold_routine_relay_replies"`
	// RecentTaskChats is in effect, like DoneNeedsDelivery.
	RecentTaskChats              bool     `json:"recent_task_chats"`
	WorkGuide                    bool     `json:"work_guide"`
	PromptRuntimeSlim            bool     `json:"prompt_runtime_slim"`
	ConversationTopicsContext    bool     `json:"conversation_topics_context"`
	TasksKernel                  bool     `json:"tasks_kernel"`
	SettingsV2                   bool     `json:"settings_v2"`
	TodosV2                      bool     `json:"todos_v2"`
	TodosV2AutoSeen              string   `json:"todos_v2_auto_seen"`
	TodosV2PendingReviewSLAHours int      `json:"todos_v2_pending_review_sla_hours"`
	TodosV2CanWaitSLAHours       int      `json:"todos_v2_can_wait_sla_hours"`
	TodosV2FoldChildren          bool     `json:"todos_v2_fold_children"`
	TodosV2QuietHours            string   `json:"todos_v2_quiet_hours"`
	TodosV2DigestWindowMinutes   int      `json:"todos_v2_digest_window_minutes"`
	IntegrationsV2               bool     `json:"integrations_v2"`
	AgentsHighlights             bool     `json:"agents_highlights"`
	TimelineHighlights           bool     `json:"timeline_highlights"`
	VisualAnswersDensity         string   `json:"visual_answers_density"`
	IntelligentUIV1              bool     `json:"intelligent_ui_v1"`
	VisualAnswersLane2B          bool     `json:"visual_answers_lane2b"`
	LabsSeen                     []string `json:"labs_seen"`
	// MemoryExtensionStandingBytes is in effect: 4096, 8192 or 16384.
	MemoryExtensionStandingBytes int `json:"memory_extension_standing_bytes"`
	// MemoryEntityNonMain is in effect (the saved switch; default false): entity-mentioned memory also reaches the
	// owner's direction leaders, space/track and ordinary non-main conversations.
	MemoryEntityNonMain bool `json:"memory_entity_non_main"`
	// MeetingAttendanceDefault is in effect (off until changed).
	MeetingAttendanceDefault      string   `json:"meeting_attendance_default"`
	MeetingTranscriptionDefault   string   `json:"meeting_transcription_default"`
	MeetingGlossary               []string `json:"meeting_glossary"`
	MeetingTranscriptionExtension string   `json:"meeting_transcription_extension"`
	MeetingTranscriptionReady     bool     `json:"meeting_transcription_ready"`
	// The meeting reminders in effect (#22603): minutes (0: never) and the auto-end.
	MeetingQuietMinutes             int    `json:"meeting_quiet_minutes"`
	MeetingLimitMinutes             int    `json:"meeting_limit_minutes"`
	MeetingQuietAutoEnd             bool   `json:"meeting_quiet_auto_end"`
	DictationTranscriptionMode      string `json:"dictation_transcription_mode"`
	DictationTranscriptionExtension string `json:"dictation_transcription_extension"`
	DictationTranscriptionReady     bool   `json:"dictation_transcription_ready"`
	// IdleCloseHours is in effect (0: off).
	IdleCloseHours int `json:"idle_close_hours"`
	// ArchiveClosedDays is in effect (0: off).
	ArchiveClosedDays int `json:"archive_closed_days"`
	// ReviewSamplePercent is in effect (100: every finished task waits for task_review).
	ReviewSamplePercent int `json:"review_sample_percent"`
	// InterjectBackground is in effect, like DoneNeedsDelivery.
	InterjectBackground bool `json:"interject_background"`
	// ClaudeInteractive is in effect, like DoneNeedsDelivery.
	ClaudeInteractive bool `json:"claude_interactive"`
	// Exact owner-action controls are always visible with their effective values on a hub that supports them.
	OwnerReplyApproval         bool     `json:"owner_reply_approval"`
	PersistentOwnerActionCards bool     `json:"persistent_owner_action_cards"`
	OwnerApprovalPhrases       []string `json:"owner_reply_approval_phrases"`
	// AgentTasks is in effect, like DoneNeedsDelivery.
	AgentTasks bool `json:"agent_tasks"`
	// TaskLessons is in effect, like DoneNeedsDelivery.
	TaskLessons bool `json:"task_lessons"`
	// MemoryDreaming is in effect (saved setting, else manager.json's assistant.memory_dreaming; default false).
	MemoryDreaming bool `json:"memory_dreaming"`
	// CloseEndedTerminals is in effect, like DoneNeedsDelivery.
	CloseEndedTerminals bool `json:"close_ended_terminals"`
	// AgentCardsToOwner is in effect (true when AgentCardSupervision is "off"), for clients that know only the switch.
	AgentCardsToOwner bool `json:"agent_cards_to_owner"`
	// AgentCardSupervision is in effect: off, main_only, supervised or all.
	AgentCardSupervision         string `json:"agent_card_supervision"`
	AgentAutoNaming              bool   `json:"agent_auto_naming"`
	AgentAutoNamingMax           int    `json:"agent_auto_naming_max"`
	AgentAutoNamingIntervalHours int    `json:"agent_auto_naming_interval_hours"`
	// InboxSignals is in effect, like DoneNeedsDelivery.
	InboxSignals bool `json:"inbox_signals"`
	// InboxTodoForward is in effect, like InboxSignals (#12492).
	InboxTodoForward bool `json:"inbox_todo_forward"`
	// PREventsRouteToAgent is in effect, like InboxSignals (false by default).
	PREventsRouteToAgent bool `json:"pr_events_route_to_agent"`
	// NextSuggestions is in effect, like DoneNeedsDelivery.
	NextSuggestions bool `json:"next_suggestions"`
	// MainSupervisesOwnTasks is in effect, like DoneNeedsDelivery: false means the background supervisor follows up
	// the tasks no leader supervises.
	MainSupervisesOwnTasks  bool `json:"main_supervises_own_tasks"`
	SupervisionBatchMinutes int  `json:"supervision_batch_minutes"`
	// SupervisionDigestEnabled is the new routine-digest switch; false also covers a hub that has not opted in.
	SupervisionDigestEnabled       bool `json:"supervision_digest_enabled"`
	SupervisionTodoIntervalMinutes int  `json:"supervision_todo_interval_minutes"`
	SupervisionDedupWindowMinutes  int  `json:"supervision_dedup_window_minutes"`
	// QuestionTimeoutMinutes is in effect: 0 when off.
	QuestionTimeoutMinutes int `json:"question_timeout_minutes"`
	// AutoSupervisionMessages is in effect (true unless the mode is off), for clients that know only the switch.
	AutoSupervisionMessages bool `json:"auto_supervision_messages"`
	// AutoSupervisionMode is in effect: all, outcomes or off.
	AutoSupervisionMode string `json:"auto_supervision_mode"`
	SupervisionTriage   bool   `json:"supervision_triage"`
	PromptContextDedup  bool   `json:"prompt_context_dedup"`
}

// view is GET /api/v1/assistant; withArchived lists archived conversations too (flagged `archived`). It lists the
// assistant's own conversations; a space (space "health") lists that space's instead (docs/assistant/health.md), with
// that space's directory as Cwd.
func (s *Service) view(ctx context.Context, withArchived bool, space ...string) assistantView {
	return s.viewWithSettings(ctx, s.settings(ctx), withArchived, space...)
}

func (s *Service) viewWithSettings(ctx context.Context, v Settings, withArchived bool, space ...string) assistantView {
	out, _, _ := s.viewWithSettingsAndTopics(ctx, v, withArchived, true, space...)
	return out
}

func (s *Service) viewWithSettingsAndTopics(ctx context.Context, v Settings, withArchived, includeTopicSummaries bool, space ...string) (assistantView, bool, error) {
	if setting, ok := s.modules.Setting(modapi.OwnerWordsTriageEnabledKey); ok {
		v.OwnerWordsTriageEnabled = moduleValue(setting.Value(json.RawMessage(v.OwnerWordsTriageEnabled)))
	}
	v.Leaders = s.listedDirectionLeaders(ctx, v.Leaders)
	sp := ""
	if len(space) > 0 {
		sp = space[0]
	}
	dictationReady := s.dictationReadyNow(v)
	v.MeetingTranscriptionInstall = nil // the hub's own, never shown
	v.DictationTranscriptionInstall = nil
	if sp == "" {
		v.MainMachineID = s.confirmedMainMachine(ctx, v)
	}
	if from := v.MainRotatedFrom; from != nil && (sp != "" || s.conversationAvailable(ctx, from.MachineID, from.SessionID) != nil) {
		v.MainRotatedFrom = nil
	}
	v.Launcher = s.launcherNow(ctx)
	effectiveRules, _ := workspacenaming.Effective(v.WorkspaceRules, workspacenaming.Rules{})
	_, machineHandoffs := s.store().(machineHandoffStore)
	rotation := idleAutoRotateOf(v)
	policy := supervisionDigestPolicyOf(v)
	out := assistantView{MachineHandoffs: machineHandoffs && sp == "", WorkspaceNamingVersion: workspacenaming.Version, EffectiveWorkspaceRules: effectiveRules, SystemDefaults: new(workspacenaming.Defaults()), Settings: v, Manager: s.managerIdentity(), PermissionDefaults: s.permissionDefaults(), Conversations: []proto.Session{}, NotesEffective: s.notes(ctx), MainTasksQuiet: quietOn(v.MainTasksQuiet), SupervisedTasksQuietUnread: v.supervisedTasksQuietUnreadOn(),
		TodoReadMetadata:     todoReadMetadataOf(v),
		ApprovalPlainExplain: v.ApprovalPlainExplain != nil && *v.ApprovalPlainExplain,
		PromptWorkerSlim:     settings.BoolOn(v.PromptWorkerSlim),
		ApprovalMirrorMain:   quietOn(v.ApprovalMirrorMain),
		ApprovalMirrorTools:  approvalMirrorToolNames(v),
		StartRequestedTasks:  quietOn(v.StartRequestedTasks), RecordingDays: recordingAudioDaysOf(v), RecordingAudioDays: recordingAudioDaysOf(v),
		RecordingTextDays: recordingTextDaysOf(v), MinutesDays: kb.MinutesDaysFor(minutesDaysSetting(v), recordingTextDaysOf(v)),
		IdleAutoCompact: idleAutoCompactOf(v), IdleAutoCompactMinutes: idleAutoCompactMinutesOf(v), IdleAutoCompactTokens: idleAutoCompactTokensOf(v),
		MainAutoCompactTokens: mainAutoCompactTokensOf(v),
		IdleAutoRotate:        rotation.enabled, IdleAutoRotateMinutes: rotation.minutes, IdleAutoRotateTurns: rotation.turns, IdleAutoRotateDays: rotation.days,
		AgyIdleAutoCompact: agyIdleAutoCompactOf(v), AgyIdleAutoCompactMinutes: agyIdleAutoCompactMinutesOf(v), AgyIdleAutoCompactTokens: agyIdleAutoCompactTokensOf(v),
		CacheKeepalive: cacheKeepaliveOf(v).Enabled, CacheKeepaliveMinutes: cacheKeepaliveOf(v).IntervalMinutes, CacheKeepaliveMax: cacheKeepaliveOf(v).MaxRequests,
		IdleReleaseMinutes: s.idleReleaseMinutes(ctx), MeetingAttendanceDefault: meetingAttendanceOf(v), KBTopics: quietOn(v.KBTopics),
		Dashboards:                  v.Dashboards != nil && *v.Dashboards,
		MeetingTranscriptionDefault: meetingTranscriptionDefaultOf(v), MeetingGlossary: meetingGlossaryOf(v),
		MeetingTranscriptionExtension: meetingTranscriptionExtensionOf(v), MeetingTranscriptionReady: s.transcriptionReadyCached(),
		MeetingQuietMinutes: meetingQuietMinutesOf(v), MeetingLimitMinutes: meetingLimitMinutesOf(v), MeetingQuietAutoEnd: meetingQuietAutoEndOf(v),
		DictationTranscriptionMode: dictationModeOf(v), DictationTranscriptionExtension: dictationExtensionOf(v), DictationTranscriptionReady: dictationReady,
		TaskWorkspacePreference:         s.taskWorkspacePreference(ctx),
		ReadonlyMode:                    readonlyModeOf(v),
		OrchestrationPolicy:             orchestrationPolicyOf(v),
		MaxReworkRounds:                 maxReworkRoundsOf(v),
		AutopullIdleDirections:          autopullIdleDirectionsOf(v),
		AutopullReplenishIdleDirections: autopullReplenishIdleDirectionsOf(v),
		MainBackgroundFolded:            quietOn(v.MainBackgroundFolded),
		FoldRoutineRelayReplies:         v.foldRoutineRelayReplies(),
		WorkGuide:                       v.workGuideOn(),
		PromptRuntimeSlim:               settings.BoolOn(v.PromptRuntimeSlim),
		ConversationTopicsContext:       settings.BoolOn(v.ConversationTopicsContext),
		TasksKernel:                     v.tasksKernelOn(),
		SettingsV2:                      v.settingsV2On(),
		TodosV2:                         v.todosV2On(),
		TodosV2AutoSeen:                 v.todosV2AutoSeenMode(),
		TodosV2PendingReviewSLAHours:    v.todosV2PendingReviewSLAHours(),
		TodosV2CanWaitSLAHours:          v.todosV2CanWaitSLAHours(),
		TodosV2FoldChildren:             v.todosV2FoldChildrenOn(),
		TodosV2QuietHours:               v.todosV2QuietHours(),
		TodosV2DigestWindowMinutes:      v.todosV2DigestWindowMinutes(),
		IntegrationsV2:                  integrationsV2CompatibilityValue,
		AgentsHighlights:                v.agentsHighlightsOn(),
		TimelineHighlights:              v.timelineHighlightsOn(),
		VisualAnswersDensity:            settings.VisualAnswersDensityMode(v.VisualAnswersDensity),
		IntelligentUIV1:                 settings.BoolOn(v.IntelligentUIV1),
		VisualAnswersLane2B:             settings.BoolOn(v.VisualAnswersLane2B),
		MemoryExtensionStandingBytes:    v.memoryExtensionStandingBytes(),
		MemoryEntityNonMain:             s.memoryEntityNonMainOn(ctx),
		LabsSeen:                        append([]string{}, v.LabsSeen...),
		RecentTaskChats:                 v.RecentTaskChats != nil && *v.RecentTaskChats,
		DeliveryGate:                    deliveryGateOf(v),
		DoneNeedsDelivery:               deliveryGateOf(v) == deliveryGateLive, IdleCloseHours: int(s.idleCloseAfter(ctx) / time.Hour),
		ArchiveClosedDays:              int(s.archiveClosedAfter(ctx) / (24 * time.Hour)),
		ReviewSamplePercent:            s.reviewSamplePercent(ctx),
		InterjectBackground:            v.InterjectBackground != nil && *v.InterjectBackground,
		ClaudeInteractive:              v.ClaudeInteractive != nil && *v.ClaudeInteractive,
		OwnerReplyApproval:             ownerReplyApprovalOn(v),
		PersistentOwnerActionCards:     persistentOwnerActionCardsOn(v),
		OwnerApprovalPhrases:           ownerApprovalPhrasesForView(v),
		AgentTasks:                     v.AgentTasks != nil && *v.AgentTasks,
		TaskLessons:                    v.TaskLessons != nil && *v.TaskLessons,
		MemoryDreaming:                 s.memoryDreamingOn(ctx, v),
		CloseEndedTerminals:            v.CloseEndedTerminals != nil && *v.CloseEndedTerminals,
		AgentCardsToOwner:              agentCardsToOwnerOf(v),
		AgentCardSupervision:           agentCardSupervisionOf(v),
		AgentAutoNaming:                quietOn(v.AgentAutoNaming),
		AgentAutoNamingMax:             agentNamingLimit(v),
		AgentAutoNamingIntervalHours:   agentNamingInterval(v),
		InboxSignals:                   v.InboxSignals != nil && *v.InboxSignals,
		InboxTodoForward:               v.InboxTodoForward != nil && *v.InboxTodoForward,
		PREventsRouteToAgent:           v.PREventsRouteToAgent != nil && *v.PREventsRouteToAgent,
		MainSupervisesOwnTasks:         !s.backgroundOn(v),
		SupervisionBatchMinutes:        supervisionBatchViewMinutes(v, policy),
		SupervisionDigestEnabled:       supervisionDigestSwitchOn(v),
		SupervisionTodoIntervalMinutes: supervisionTodoIntervalMinutesOf(v),
		SupervisionDedupWindowMinutes:  supervisionDedupWindowMinutesOf(v),
		QuestionTimeoutMinutes:         questionTimeoutMinutesOf(v),
		AutoSupervisionMessages:        autoSupervisionOf(v),
		AutoSupervisionMode:            supervisionModeOf(v),
		SupervisionTriage:              v.supervisionTriageOn(),
		PromptContextDedup:             v.promptContextDedupOn(),
		NextSuggestions:                v.NextSuggestions != nil && *v.NextSuggestions}
	if d, ok := s.device(ctx, v.MachineID); ok {
		out.Cwd = s.spaceCwd(ctx, d, sp)
		list := s.viewMachineConversations(ctx, d)
		if len(list) > 0 {
			out.Conversations = make([]proto.Session, 0, len(list))
		}
		for _, c := range list {
			if !c.Assistant || c.IsDeleted() || !(withArchived || !c.Archived) {
				continue
			}
			rowSpace, known := s.conversationRowSpace(ctx, c)
			if !known || rowSpace != sp {
				continue
			}
			c.Space = rowSpace
			out.Conversations = append(out.Conversations, c)
		}
	}
	if sp == "" && s.hasExtraViewMachines(ctx, v) {
		out.Conversations = s.appendExtraViewConversations(ctx, v, withArchived, out.Conversations)
	}
	var (
		topicsAvailable bool
		topicsErr       error
	)
	if includeTopicSummaries {
		topicsAvailable, topicsErr = s.attachConversationTopicSummaries(ctx, v.MachineID, sp, out.Conversations)
		if topicsErr != nil {
			s.logf("conversation topics: list summary projection failed: %v", topicsErr)
		}
	}
	return out, topicsAvailable, topicsErr
}

func (s *Service) viewMachineConversations(ctx context.Context, d Device) []proto.Session {
	if s.fleetOn() {
		// Select the headless conversations before copying, decorating or serializing the inventory: coding
		// sessions can outnumber them by thousands.
		if m, found := s.fleetMachine(d.ID); found {
			return s.decorateInventory(m.ID, s.assistantSessions(ctx, m), false)
		}
		return nil
	}
	list, _ := s.sessions(ctx, d.ID)
	return list
}

func (s *Service) appendExtraViewConversations(ctx context.Context, v Settings, withArchived bool, convs []proto.Session) []proto.Session {
	appendConv := func(machine string, c proto.Session) {
		if !c.Assistant || c.IsDeleted() || !(withArchived || !c.Archived) {
			return
		}
		rowSpace, known := s.conversationRowSpace(ctx, c)
		if !known || rowSpace != "" {
			return
		}
		c.MachineID = cmp.Or(c.MachineID, machine)
		c.Space = rowSpace
		convs = append(convs, c)
	}
	if v.MainMachineID != "" && !s.sameMachine(v.MainMachineID, v.MachineID) {
		if c, ok := s.session(ctx, v.MainMachineID, v.Main); ok && c.Assistant {
			appendConv(v.MainMachineID, c)
		}
	}
	primaryCanon := s.canonical(v.MachineID)
	for _, mid := range s.assistantMachines(ctx, v) {
		if mid == "" || s.canonical(mid) == primaryCanon {
			continue
		}
		if d, ok := s.device(ctx, mid); ok {
			for _, c := range s.viewMachineConversations(ctx, d) {
				appendConv(d.ID, c)
			}
		}
	}
	return s.dedupeAssistantConversations(v, convs)
}

func (s *Service) profileRoutes() {
	s.handle("GET /api/v1/assistant", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("view") == "main-runtime" {
			apierr.WriteJSON(w, s.mainExecution(r.Context()))
			return
		}
		archived := r.URL.Query().Get("archived")
		space := r.URL.Query().Get("space")
		if !s.trackKnown(r.Context(), space) {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("space %q: not a registered space", space))
			return
		}
		cfg, ok := s.settingsLastGood(r.Context())
		if !ok {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		isExt := r.Header.Get(RoleHeader) == roleExtension
		topicsFilter := strings.TrimSpace(r.URL.Query().Get("topics"))
		if topicsFilter != "" {
			if isExt {
				apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
				return
			}
			if topicsFilter != conversationTopicsFilterNeedsAction {
				writeConversationTopicError(w, errors.New("invalid conversation topics filter"))
				return
			}
		}
		ctx := withCachedDevices(r.Context())
		out, topicsAvailable, topicsErr := s.viewWithSettingsAndTopics(ctx, s.effective(ctx, cfg), archived == "1" || archived == "true", !isExt, space)
		if topicsFilter != "" {
			if !topicsAvailable || topicsErr != nil {
				writeConversationTopicError(w, errConversationTopicsUnavailable)
				return
			}
			out.Conversations = filterConversationsByTopics(out.Conversations, topicsFilter)
		}
		if tag := strings.TrimSpace(r.URL.Query().Get("tag")); tag != "" {
			out.Conversations = slices.DeleteFunc(out.Conversations, func(c proto.Session) bool { return !hasTag(c, tag) })
		}
		if isExt {
			out.StartDefaults = nil // read with its own scope (GET /api/v1/assistant/start-defaults), not assistant.ask
			out.Conversations = s.extensionViewConversations(r.Context(), out.Conversations)
		}
		settings.WriteProfile(w, r, out, isExt)
	})
	s.handle("PUT /api/v1/assistant", s.putSettings)
	s.handle(assistantwire.RoutePatchAssistantSettings, s.putSettings)
	settings.CopyRoutes(s.handle, settingsHost{s, s})
	settings.ModelLedBundleRoutes(s.handle, settingsHost{s, s})
	s.approvalExplanationRoute()
	// warm: the app opened the chat tab; get a process ready so the first message skips claude's startup, and say what
	// the main conversation still needs.
	s.handle("POST /api/v1/assistant/warm", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Launcher string `json:"launcher"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		go s.warm(in.Launcher)
		// What the main conversation still needs, for the first screen's card (docs/assistant/onboarding.md 5.1); no probe, and
		// bounded so that opening the tab stays quick.
		out := map[string]any{"ok": true}
		if rd := s.readinessQuick(r.Context(), readinessWaitWarm); rd != nil {
			out["readiness"] = rd
		}
		apierr.WriteJSON(w, out)
	})
	s.handle("GET /api/v1/assistant/memory", func(w http.ResponseWriter, r *http.Request) {
		var res json.RawMessage
		op := map[string]any{"op": "list", "space": r.URL.Query().Get("space")}
		if r.URL.Query().Get("view") == "cards" {
			op["cards"] = true
		}
		if err := s.memory(r.Context(), op, &res); err != nil {
			apierr.Call(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(res)
	})
	s.handle("PUT /api/v1/assistant/memory/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change memory"))
			return
		}
		var in struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.memory(r.Context(), map[string]any{"op": "write", "name": r.PathValue("name"), "content": in.Content, "space": r.URL.Query().Get("space")}, nil); err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
	s.handle("PATCH /api/v1/assistant/memory/{name}", s.patchMemoryCard)
	s.handle("DELETE /api/v1/assistant/memory/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change memory"))
			return
		}
		if err := s.memory(r.Context(), map[string]any{"op": "delete", "name": r.PathValue("name"), "space": r.URL.Query().Get("space")}, nil); err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
}

// warm gets a process ready (node assistant.warm) for the launcher on the assistant's machine; "" is what the main
// conversation's next message runs on: its pick (model_pick.go) on the main conversation's machine, else the one new
// conversations start with.
func (s *Service) warm(launcher string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cfg := s.settings(ctx)
	machine := cfg.MachineID
	pick, picked := models.ModelPick{}, false
	switch {
	case launcher != "":
	case cfg.Main != "":
		// Kept under the main conversation's machine, where its next message runs: that one is warmed then.
		if pick, picked = s.models().ModelPickOf(ctx, cfg.mainRouteMachine(), cfg.Main); picked {
			machine = cfg.mainRouteMachine()
		}
	default: // after /clear: the next main conversation starts on the assistant's machine with the carried pick
		if h := s.loadHandoff(ctx); h.Pick != nil {
			pick, picked = *h.Pick, true
		}
	}
	if proto.IsExternalLauncher(launcher) || picked && proto.IsExternalLauncher(pick.Launcher) {
		return // no real session exists for a prewarm's external scope
	}
	if launcher == "" && !picked {
		launcher = s.mainLauncherNow(ctx)
	}
	if _, ok := s.device(ctx, machine); !ok {
		return
	}
	cwd, err := s.prepare(ctx, machine)
	if err != nil {
		return
	}
	params := map[string]any{"cwd": cwd, "launcher": launcher, "is_main": true}
	if picked {
		err = s.models().ApplyPickFor(ctx, models.PurposeMain, params, pick)
	} else {
		err = s.models().ApplyModel(ctx, models.PurposeMain, params)
	}
	if err != nil {
		s.logf("warm model: %v", err)
		return
	}
	// The spare is adopted only by a new conversation in the same profile (node/assistant_spare.go), and a new one is
	// started in the main chat's, on a carried pick too (startMain, startOn).
	profiled := s.models().WithNewConversationProfile(ctx, machine, params)
	ctx = context.WithValue(ctx, supervisionStartup{}, supervisionrole.RoleMain())
	err = s.call(ctx, machine, DeviceAssistantWarm, params, nil)
	if profiled && (nodeOutdated(err) || profileRefused(err)) { // as startOn: an old node, or another agent than Claude Code
		delete(params, "config_dir")
		err = s.call(ctx, machine, DeviceAssistantWarm, params, nil)
	}
	if err != nil {
		s.logf("warm assistant: %v", err)
	}
}

// memory runs one memory operation (node/memory.go) on the assistant's machine.
func (s *Service) memory(ctx context.Context, op map[string]any, out any) error {
	d, ok := s.device(ctx, s.settings(ctx).MachineID)
	if !ok {
		return errNoAssistantMachine
	}
	space, _ := op["space"].(string)
	delete(op, "space")
	if !s.trackKnown(ctx, space) {
		return badRequest(fmt.Errorf("space %q: not a registered space", space))
	}
	cwd := s.spaceCwd(ctx, d, space) // a space keeps a memory of its own (docs/assistant/health.md)
	if cwd == "" {
		return errMemoryMachineOffline
	}
	op["cwd"] = cwd
	return s.call(ctx, d.ID, DeviceAssistantMemory, op, out)
}

// assistantDefaultLauncher returns the main chat's effective default launcher without mutating s.prefs' cache.
func (s *Service) assistantDefaultLauncher(ctx context.Context) string {
	var v Settings
	s.prefs.mu.Lock()
	if s.prefs.cached != nil && (s.store() == nil || time.Since(s.prefs.at) < settingsFresh) {
		v = *s.prefs.cached
		s.prefs.mu.Unlock()
		return s.effective(ctx, v).Launcher
	}
	s.prefs.mu.Unlock()
	if st := s.store(); st != nil {
		_, _ = st.Setting(ctx, settingsKey, &v)
	}
	return s.effective(ctx, v).Launcher
}
