package schedule

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cronrule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// What the assistant does on its own (docs/assistant/assistant.md "Scheduled tasks") is one list of tasks, each with a schedule:
//   - once: a follow-up the assistant scheduled from a conversation (schedule_followup), or the user in the app;
//   - daily: at a time on some weekdays (the morning briefing on weekdays at 09:00…), set up in the app or with schedule_routine;
//   - interval: every N minutes (a 30-minute patrol), from schedule_followup's `every` or the app;
//   - cron: on a 5-field cron expression in the user's time zone ("*/30 9-18 * * 1-5"), from either tool's `cron` or
//     the app (schedule_cron.go). It runs as a daily one does: a time missed by more than 30 minutes is skipped.
// A daily, interval or cron task may set Until. Once that time has passed, the scheduler turns the task off and records a
// skipped run instead of running it. A one-off ignores Until.
// A run goes into the conversation the task came from (SessionID), else into the task's own conversation
// (RunSessionID: the first run starts it, later ones continue it so each run sees the ones before), with the task's
// own launcher, permission mode and effort ("" = the assistant's defaults). A finished run pushes its answer like any agent turn
// (Machine.notifyFinished). The list and the history of runs live in Postgres settings, so they outlive a hub
// restart: a run is marked before it starts (no repeats), a once / interval task missed while the hub was down runs
// once when it is back (and is told how late it is), a daily one missed by more than 30 minutes is skipped and the
// skip shows in the history.
//
// Until 2026-10-31 routines and follow-ups were two lists; a follow-up vanished from the app the moment it started,
// so a patrol re-scheduling itself at the end of each run was nowhere to be seen (or stopped) while a run was stuck
// on an approval. loadSchedule moves the old lists over once, ids and times kept.

type Task struct {
	TodoID       string                `json:"todo_id,omitempty"`
	TodoProgress *ScheduleTodoProgress `json:"todo_progress,omitempty"` // hub-owned, preserved across client edits
	// StallPolicy: "" asks the owner on a long no-progress streak; keep_waiting holds that while the to-do waits on
	// something external (stallKeepsWaiting). Cleared with a new todo_id.
	StallPolicy string                `json:"stall_policy,omitempty"`
	TodoBefore  *ScheduleTodoSnapshot `json:"-"`
	// FreshEachRun starts a separate conversation for each recurring run. The last
	// conversation is retained for run history and the existing busy check.
	FreshEachRun bool           `json:"fresh_each_run,omitempty"`
	StateNote    *TaskStateNote `json:"state_note,omitempty"`
	StateRunKey  string         `json:"-"`
	// promptRunID is set only on the dispatched snapshot of a reference-only prompt.
	promptRunID string
	// RunGrantBasis belongs only to the model/task snapshot consumed by this run, never the stored task.
	RunGrantBasis string `json:"-"`
	// PageID is the dashboard page this routine refreshes (#13020, docs/assistant/dashboards.md). Immutable once set.
	PageID         string `json:"page_id,omitempty"`
	PageHeader     string `json:"-"`
	DirectionTodos string `json:"-"`
	AgedDecisions  string `json:"-"`

	WorkoutID        string `json:"workout_id,omitempty"`
	ID               string `json:"id"`
	Title            string `json:"title"`
	Prompt           string `json:"prompt"`
	PromptSelections bool   `json:"prompt_selections,omitempty"` // owner-approved envelope, never copied from a client Task
	Repeat           string `json:"repeat"`                      // once / daily / interval / cron
	// At is the task's next run.
	At           time.Time `json:"at,omitempty"`
	Time         string    `json:"time,omitempty"`     // daily: "HH:MM" in the user's time zone
	Weekdays     []int     `json:"weekdays,omitempty"` // daily: 1 = Monday … 7 = Sunday; empty = every day
	EveryMinutes int       `json:"every_minutes,omitempty"`
	Cron         string    `json:"cron,omitempty"` // cron: "minute hour day-of-month month day-of-week" or an alias (schedule_cron.go)
	// Until is when a daily, interval or cron task stops, stored in UTC. Zero means unset and is omitted.
	// A one-off ignores it: checkTask clears it, and the scheduler does not expire a one-off that still has one.
	Until   time.Time `json:"until,omitempty"`
	Enabled bool      `json:"enabled"`
	// WakeOn: a one-off that also runs as soon as someone else writes in a chat (schedule_followup's wake_on,
	// schedule_wake_on.go). Set by the tool only (an app's edit keeps it); checkTask drops it from a repeating task.
	WakeOn *TaskWakeOn `json:"wake_on,omitempty"`
	// WakeText is the run's wake_on block (taskWakeText); set on the copy a run is made from, never stored.
	WakeText string `json:"-"`
	// Push is what of a run reaches the phone (schedule_push.go): "" every run's answer, "asked" only what the run
	// pushes itself (notify_user). Set where the request has it; a client that leaves it out keeps it (PUT, the old
	// app's routines PUT, the tools without push).
	Push string `json:"push,omitempty"`
	// Inbox is what of a run goes into the Inbox (inbox_post.go): "" nothing, "worthy" what the run puts there itself
	// when it finds something worth a look (inbox_post), "every" a row after every run. Independent of Push. Set where
	// the request has it; a client that leaves it out keeps it.
	Inbox string `json:"inbox,omitempty"`
	// Facts: the run's fixed part is worked out by Persona (briefing.go): what waits for the owner, what happened in the last
	// 12 hours and what is to be verified, listed in one Lark card and pushed as counts, while the model writes only a
	// sentence or two on top. On for the default morning and evening routines (a hub set up before gets it with their
	// current prompt, upgradeDefaultRoutines); an app that leaves it out of a change keeps it.
	Facts bool `json:"facts,omitempty"`
	// Report: a daily report (a dot's, docs/assistant/north-star.md "Daily briefing"): its runs open with the north
	// star's lines. Set with schedule_routine's report or in the body of PUT /api/v1/assistant/tasks/{id}; a change
	// that leaves it out keeps it.
	Report bool          `json:"report,omitempty"`
	RunIf  *RoutineCheck `json:"run_if,omitempty"`
	// FactsText is the run's facts as the model is given them (briefing.go); set on the copy a run is made from, never stored.
	FactsText string `json:"-"`
	// QuietOK: this run may end as nothing to report (schedule_quiet.go); set on the copy a run is made from, never stored.
	QuietOK bool `json:"-"`
	// Contributions belong to this run snapshot and never enter the stored routine.
	RoutineContributions []modapi.RoutineContribution `json:"-"`
	// kbDir is the knowledge directory the run's hint names (a daily run with the knowledge base on); set on the copy, never stored.
	kbDir string
	// The conversation it came from (on MachineID), runs go into it; empty = the task's own conversation.
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// The task's own conversation, set by the hub (2026-11-01: each run used to start a new one, so "compare with yesterday" had
	// nothing to compare with): the first run starts it on the assistant's machine with RunLauncher, later runs are
	// sent into it. Empty = the next run starts one (the app's "New chat next time"); so does a conversation that is gone or
	// can't be continued (another launcher or machine), and the new one is kept.
	RunMachineID string `json:"run_machine_id,omitempty"`
	RunSessionID string `json:"run_session_id,omitempty"`
	RunLauncher  string `json:"run_launcher,omitempty"`

	RunExecution *TaskExecution `json:"run_execution,omitempty"`
	// ExecutionMachineID is independent of MachineID, which belongs to the source conversation.
	ExecutionMachineID string         `json:"execution_machine_id,omitempty"`
	Cwd                string         `json:"cwd,omitempty"`
	Execution          *TaskExecution `json:"execution,omitempty"` // resolved view, never trusted from clients
	ExecutionError     string         `json:"execution_error,omitempty"`
	// How claude runs, chosen in the app only (the assistant can't raise its own permissions): "" = the assistant's
	// launcher, Claude Code's default mode, the launcher's effort.
	Launcher       string `json:"launcher,omitempty"`
	Model          string `json:"model,omitempty"`
	ModelRevision  int64  `json:"model_revision,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	Effort         string `json:"effort,omitempty"`
	// Tier names a tier of the model profile in use instead of a launcher and model (schedule_tier.go): each run
	// resolves it again, as a plan task's tier is. While it is set the task's own launcher / model / effort are empty.
	Tier string `json:"tier,omitempty"`
	// Space is the space of the conversation that set it up (e.g. "health", docs/assistant/health.md): a run that starts a conversation
	// starts it there. "" is the assistant's own.
	Space string `json:"space,omitempty"`
	// Delivery routes a finished run's result into a specific channel thread (e.g. a Feishu group topic)
	// and binds that thread back to the execution conversation for follow-up replies.
	Delivery *TaskDelivery `json:"delivery,omitempty"`
	// StartGrant: the owner let this schedule's own rounds start some kinds of task without the plan card (#8045,
	// schedule_grant.go). The hub's: only the owner's Start on the card of one of its rounds adds to it; no app body and
	// no tool sets or widens it, and a change of the prompt or of where it runs drops it.
	StartGrant *StartGrant `json:"start_grant,omitempty"`
	// CreatedBy is "assistant" for tasks Persona set up from a conversation.
	CreatedBy string `json:"created_by,omitempty"`
	// Internal marks tasks created by non-owner internal conversations (Inbox AI twin or background
	// supervisor), so they do not qualify as owner-subscribed reminders under the default push gate.
	Internal  bool      `json:"internal,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
	// Set by the hub. DisabledAt is when Enabled last became false (or when a routine was created disabled). Zero on a
	// routine saved before this transition was recorded: briefings say the disable time was not recorded, never LastRun.
	DisabledAt time.Time `json:"disabled_at,omitempty"`
	// LastRun is when the latest run started (the scheduler's own mark, saved before the run goes); LastStatus and
	// LastError are set when a run is recorded. The views show them with their own run's time (lastShown).
	LastRun       time.Time `json:"last_run,omitempty"`
	LastSessionID string    `json:"last_session_id,omitempty"`
	LastStatus    string    `json:"last_status,omitempty"` // of the last run: ok / failed / skipped
	LastError     string    `json:"last_error,omitempty"`
	// StatusRun is when the run that LastStatus and LastError describe started; zero: LastRun's (a task stored before
	// it was kept). Stored, never sent: tasksView sends it as last_run (#10182).
	StatusRun time.Time `json:"status_run,omitzero"`
	NextRun   time.Time `json:"next_run,omitempty"`
	// SkipNextAt is an owner's pending skip of this exact occurrence. Calendar rules also save its zone.
	SkipNextAt    time.Time `json:"skip_next_at,omitzero"`
	SkipNextZone  string    `json:"skip_next_zone,omitempty"`
	SkipNextToken string    `json:"skip_next_token,omitempty"`
	CanSkipNext   bool      `json:"can_skip_next,omitempty"` // the task view only
	// A cron task's expression in words in the reader's language and its next runs; set on the view (tasksView), never stored.
	CronText string      `json:"cron_text,omitempty"`
	NextRuns []time.Time `json:"next_runs,omitempty"`
	// ArmedAt records the owner's schedule changes. A daily or cron run due before it was never missed (#3816).
	// For interval tasks it distinguishes an explicit start edit from the scheduler advancing At.
	ArmedAt             time.Time `json:"armed_at,omitempty"`
	DeterministicFails  int       `json:"deterministic_fails,omitempty"`
	FailureBackoffUntil time.Time `json:"failure_backoff_until,omitempty"`
}

// DisabledTransition keeps the actual off/on transition. A zero old ID is a newly created routine; the POST route's
// old task already has its generated ID and CreatedAt=now, which is the same case. Legacy zero values stay zero.
func DisabledTransition(old Task, t *Task, now time.Time) {
	if t.Enabled {
		t.DisabledAt = time.Time{}
		if !old.Enabled {
			schedulebackoff.Reset(&t.DeterministicFails, &t.FailureBackoffUntil)
		}
		return
	}
	created := old.ID == "" || (!old.CreatedAt.IsZero() && old.CreatedAt.Equal(now) && old.LastRun.IsZero())
	if old.Enabled || created {
		t.DisabledAt = now.UTC()
	}
}

// Rearm notes that t starts counting from now when it was just created, switched on, or its daily time, weekdays or
// cron expression changed (old: as it was; a new task's has no ID or is off). Without it the scheduler took the run due
// earlier today for one the hub missed while it was down, and recorded "Persona was down and missed the time" (#3816).
func Rearm(old Task, t *Task, now time.Time) {
	DisabledTransition(old, t, now)
	t.keepSkipFrom(old)
	schedulebackoff.Reset(&t.DeterministicFails, &t.FailureBackoffUntil)
	if !t.Calendar() || !t.Enabled {
		return
	}
	if !old.Enabled || old.Repeat != t.Repeat || old.Time != t.Time || !slices.Equal(old.Weekdays, t.Weekdays) || old.Cron != t.Cron {
		// From the start of this minute: a task set at 10:05:20 for 10:05 (trying it out) still runs now.
		t.ArmedAt = now.UTC().Truncate(time.Minute).Add(-time.Nanosecond)
	}
}

const (
	RepeatOnce     = "once"
	RepeatDaily    = "daily"
	RepeatInterval = "interval"
	RepeatCron     = "cron"
)

// Calendar: the task runs at times of day (daily, cron), not some time after the last run. Such a run missed by more
// than dailyCatchUp is skipped, and its message does not say how late it is.
func (t Task) Calendar() bool { return t.Repeat == RepeatDaily || t.Repeat == RepeatCron }

// minEvery: an interval task runs at most this often (each run is a whole claude turn).
const minEvery = 5

// MaxEvery: the longest interval, 7 days in minutes (checkTask); anything rarer is a one-off or a daily task.
const MaxEvery = 7 * 24 * 60

// doneKeep: a once task that ran stays this long (hidden in the app), so a run re-scheduling itself keeps its
// settings (scheduleOwn).
const doneKeep = 24 * time.Hour

// Kind is what the history calls it (the app's "Run history", from before tasks were one list).
func (t Task) Kind() string {
	if t.Repeat == RepeatOnce {
		return "followup"
	}
	return "routine"
}

// Label is how the task is called in what the assistant reads, titles and the snapshot (Chinese, as the prompts).
func (t Task) Label() string { return t.LabelIn(i18n.Default) }

// LabelIn uses the person's language for fallback names.
func (t Task) LabelIn(l i18n.Lang) string {
	if t.Title != "" {
		return t.Title
	}
	if t.Repeat == RepeatOnce {
		return i18n.T(l, "assistant-schedule.followup")
	}
	prefix, body := t.promptParts()
	label := textfmt.Clip(textfmt.OneLine(body), 30)
	if label == "" && prefix != "" {
		return i18n.T(l, "assistant-schedule.task_label")
	}
	return label
}

// Done: a once task that already ran.
func (t Task) Done() bool { return t.Repeat == RepeatOnce && !t.Enabled && !t.LastRun.IsZero() }

// Started marks a run of t starting at now. LastRun moves at once, while the outcome stays the last run's until this
// one is recorded: StatusRun keeps that run's start, so no view shows this run's time with the last run's outcome
// (#10182). A run lost to a hub restart before it was recorded leaves it so: the last outcome with its own time.
func (t *Task) Started(now time.Time) {
	if t.StatusRun.IsZero() {
		t.StatusRun = t.LastRun // stored before StatusRun was kept: the outcome is LastRun's
	}
	t.LastRun = now.UTC()
}

// ended sets the outcome of the run that started at of: a record's own start (an automatic retry's is the retry's), so
// the outcome keeps its own run's time even when LastRun has moved to a run that ended without recording one, such as
// a Run now that never started its conversation. A zero of (a record without one) falls back to LastRun.
func (t *Task) ended(status, errText string, of time.Time) {
	if of.IsZero() {
		of = t.LastRun
	}
	t.LastStatus, t.LastError, t.StatusRun = status, errText, of.UTC()
}

// LastShown is when the run that LastStatus and LastError describe started, the time every view shows with them:
// StatusRun, which a newer run's start leaves alone until that run is recorded (or lost to a restart); LastRun for a
// task stored before StatusRun was kept, or one with no outcome yet.
func (t Task) LastShown() time.Time {
	if !t.StatusRun.IsZero() {
		return t.StatusRun
	}
	return t.LastRun
}

// A task's inbox setting: what of its runs goes into the Inbox.
const (
	InboxOff    = ""       // nothing (the default: a task from before this keeps behaving as it did)
	InboxWorthy = "worthy" // a run puts a row there itself (inbox_post) when it finds something worth a look
	InboxEvery  = "every"  // every run ends with a row, made by the manager
)

// inboxMode is the task's setting as stored.
func (t Task) InboxEvery() bool  { return t.Inbox == InboxEvery }
func (t Task) inboxWorthy() bool { return t.Inbox == InboxWorthy }

// checkInbox says whether m is an inbox setting the app may save.
func checkInbox(m string) error {
	switch m {
	case InboxOff, InboxWorthy, InboxEvery:
		return nil
	}
	return fmt.Errorf("放进收件箱 %q 不认识（\"\" 不放 / \"worthy\" 有值得看的才放 / \"every\" 每次都放）", m) // i18n-ignore: an error for the app's log
}

// inboxArg is a scheduling tool's inbox argument: "off" (or empty), "worthy" or "every".
func inboxArg(a string) (string, error) {
	switch a {
	case "", "off":
		return InboxOff, nil
	case InboxWorthy, InboxEvery:
		return a, nil
	}
	return "", fmt.Errorf("inbox %q: use \"off\" (nothing goes into the Inbox), \"worthy\" (a run puts a row there with inbox_post only when it finds something worth a look) or \"every\" (every run ends with a row)", a)
}

// inboxIn reads inbox off a request body: has says it was there. null or anything but a string is refused (400).
func inboxIn(raw map[string]json.RawMessage) (mode string, has bool, err error) {
	v, ok := raw["inbox"]
	if !ok {
		return "", false, nil
	}
	if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return "", true, errors.New(`放进收件箱不能是 null（"" 不放 / "worthy" / "every"）`) // i18n-ignore: an error for the app's log
	}
	if err := json.Unmarshal(v, &mode); err != nil {
		return "", true, fmt.Errorf("放进收件箱要是字符串: %v", err) // i18n-ignore: an error for the app's log
	}
	if mode == "off" {
		mode = InboxOff
	}
	return mode, true, checkInbox(mode)
}

// inboxModeText is how list_followups and the tools' answers say a task's inbox setting.
func inboxModeText(t Task) string {
	switch t.Inbox {
	case InboxWorthy:
		return "puts a row in the user's Inbox only when a run finds something worth a look (inbox_post)"
	case InboxEvery:
		return "every run ends with a row in the user's Inbox"
	}
	return "nothing goes into the Inbox"
}

// Next is when the task's own rule runs next after `after`; zero when it is off.
func (t Task) Next(after time.Time, loc *time.Location) time.Time {
	if !t.Enabled {
		return time.Time{}
	}
	switch t.Repeat {
	case RepeatDaily:
		return schedulebackoff.NextDailyRun(t.Time, t.Weekdays, after, loc)
	case RepeatCron:
		return cronNext(t.Cron, after, loc)
	}
	return t.At
}

// Routine and Followup are the lists from before 2026-10-31, read once to move them into tasks.
type Routine struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	Prompt        string    `json:"prompt"`
	Time          string    `json:"time"`
	Weekdays      []int     `json:"weekdays,omitempty"`
	Enabled       bool      `json:"enabled"`
	CreatedBy     string    `json:"created_by,omitempty"`
	LastRun       time.Time `json:"last_run,omitempty"`
	LastSessionID string    `json:"last_session_id,omitempty"`
	LastStatus    string    `json:"last_status,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	Facts         bool      `json:"facts,omitempty"`
}

type Followup struct {
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
	Title     string    `json:"title,omitempty"`
	Prompt    string    `json:"prompt"`
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ScheduleRun is one entry of the history: a task that ran, failed to start, or was skipped.
type ScheduleRun struct {
	TodoProgress          *ScheduleTodoAssessment `json:"todo_progress,omitempty"`
	Conversation          string                  `json:"conversation,omitempty"` // source / resumed / new
	ConversationReason    string                  `json:"conversation_reason,omitempty"`
	Execution             *TaskExecution          `json:"execution,omitempty"`
	CompatibilityFallback string                  `json:"compatibility_fallback,omitempty"`
	ID                    string                  `json:"id"`
	Kind                  string                  `json:"kind"`   // routine / followup (Task.kind)
	RefID                 string                  `json:"ref_id"` // the task's id
	Title                 string                  `json:"title"`
	Due                   time.Time               `json:"due"` // when it was meant to run (the tap for "Run now")
	At                    time.Time               `json:"at"`  // when it ran
	Status                string                  `json:"status"`
	Error                 string                  `json:"error,omitempty"`
	RunIfError            string                  `json:"run_if_error,omitempty"`
	ConditionSkipped      bool                    `json:"condition_skipped,omitempty"`
	OwnerSkipped          bool                    `json:"owner_skipped,omitempty"`
	Manual                bool                    `json:"manual,omitempty"` // "Run now"
	MachineID             string                  `json:"machine_id,omitempty"`
	SessionID             string                  `json:"session_id,omitempty"`
	// Retried: this run is the automatic retry after a failure (so a retry that fails again does not retry forever).
	Retried bool `json:"retried,omitempty"`
	// DeliveryUnknown: the send may have reached the agent without a conversation receipt; it also cancels older retries.
	DeliveryUnknown bool `json:"delivery_unknown,omitempty"`
	// NotReady: skipped because a required computer or model was not ready, including temporary offline states.
	// It stays in the history but neither counts toward nor ends a failure streak (schedule_streak.go).
	NotReady bool `json:"not_ready,omitempty"`
	// StreakTold: this run made its task's streak of runs that did not go through long enough to tell the user, who
	// was told then (schedule_streak.go): the rest of that streak is not told again.
	StreakTold bool `json:"streak_told,omitempty"`
	// Ended: the task reached its end time and was turned off. Not a missed run: it does not count toward the
	// streak of runs that did not go through, and it ends that streak (schedule_streak.go).
	Ended bool `json:"ended,omitempty"`
	// Quiet means nothing to report. After a turn (#20495), the status stays ok and Summary describes the result.
	// QuietRev and QuietAt keep that conversation from reading unread at that turn. A quiet preflight (#21932)
	// has status skipped and its reason in Error, with no conversation or turn.
	Quiet    bool      `json:"quiet,omitempty"`
	Summary  string    `json:"summary,omitempty"`
	QuietRev int64     `json:"quiet_rev,omitempty"`
	QuietAt  time.Time `json:"quiet_at,omitzero"`
	// Of is when the scheduler started this run (the task's LastRun then; "Run now"'s tap): a run that finishes after a
	// newer one started is history only, it does not overwrite the newer one's status (recordRun).
	Of          time.Time `json:"-"`
	backoffCode string    // failure-site deterministic code carried to the record path; unexported, never serialized
	// NoticeOrigin is the task's source conversation before runTask changes the task's destination.
	NoticeOrigin    failureNoticeOrigin `json:"-"`
	NoticeOriginSet bool                `json:"-"`
}

const (
	RunOK      = "ok"
	RunFailed  = "failed"
	RunSkipped = "skipped"
)

// MaxRuns: how much history is kept overall.
const MaxRuns = 200

// MinEnabledRecurringRuns: per-task retention floor for each currently enabled repeating task, so
// high-frequency patrols cannot evict low-frequency recurring tasks or break streak alerts.
const MinEnabledRecurringRuns = 10

// trimRuns caps runs to maxRuns while preserving up to minEnabledRecurringRuns newest entries per currently
// enabled repeating task. If many enabled repeating tasks exceed maxRuns together, slots are allocated
// round-robin by per-task recency rank (newest first). The newest entry (runs[len(runs)-1]) is always kept
// so callers that append a run can index it at len(runs)-1. relative chronological order is preserved.
func trimRuns(runs []ScheduleRun, tasks []Task) []ScheduleRun {
	if len(runs) <= MaxRuns {
		return runs
	}
	enabledRecurring := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		if t.Enabled && t.Repeat != RepeatOnce {
			enabledRecurring[t.ID] = true
		}
	}
	if len(enabledRecurring) == 0 {
		return slices.Clone(runs[len(runs)-MaxRuns:])
	}
	keep := make([]bool, len(runs))
	kept := 0
	keep[len(runs)-1] = true
	kept++

	perTask := make(map[string][]int, len(enabledRecurring))
	for i := len(runs) - 1; i >= 0; i-- {
		ref := runs[i].RefID
		if !enabledRecurring[ref] {
			continue
		}
		if list := perTask[ref]; len(list) < MinEnabledRecurringRuns {
			perTask[ref] = append(list, i)
		}
	}
	rankIndices := make([]int, 0, len(perTask))
	for rank := 0; rank < MinEnabledRecurringRuns && kept < MaxRuns; rank++ {
		rankIndices = rankIndices[:0]
		for _, list := range perTask {
			if rank < len(list) {
				rankIndices = append(rankIndices, list[rank])
			}
		}
		if len(rankIndices) == 0 {
			break
		}
		slices.SortFunc(rankIndices, func(a, b int) int { return b - a })
		for _, idx := range rankIndices {
			if kept >= MaxRuns {
				break
			}
			if !keep[idx] {
				keep[idx] = true
				kept++
			}
		}
	}
	for i := len(runs) - 1; i >= 0 && kept < MaxRuns; i-- {
		if !keep[i] {
			keep[i] = true
			kept++
		}
	}
	out := make([]ScheduleRun, 0, kept)
	for i, r := range runs {
		if keep[i] {
			out = append(out, r)
		}
	}
	return out
}

const (
	TasksKey     = "assistant.tasks"
	RoutinesKey  = "assistant.routines"  // before 2026-10-31
	FollowupsKey = "assistant.followups" // before 2026-10-31
	RunsKey      = "assistant.runs"
	// BriefFallbacksKey is durable idempotency for model-failure facts cards, independent of the bounded run history.
	BriefFallbacksKey = "assistant.brief_fallbacks"
	FailureNoticesKey = "assistant.failure_notices"
)

type Schedule struct {
	Mu             sync.Mutex `json:"-"`
	Loaded         bool       `json:"-"` // false after a failed read: nothing is saved over what Postgres has, the next call reads again
	Tasks          []Task     `json:"-"`
	tasksRev       int64
	persistedTasks []Task
	Runs           []ScheduleRun `json:"-"` // newest last
	runsRev        int64
	persistedRuns  []ScheduleRun
	// BriefFallbacks: routine+due receipts persisted before a fallback is sent, so retries and restarts cannot repeat it.
	BriefFallbacks   map[string]time.Time `json:"-"`
	FallbacksRev     int64                `json:"-"`
	FailureNotices   failureNoticeBook    `json:"-"`
	noticesRev       int64
	persistedNotices failureNoticeBook
	// failureNoticeMu serializes failure-notice settlement and delivery, so an out-of-order outcome cannot race a
	// delivery for the same sequence. sc.mu is always taken after it.
	failureNoticeMu sync.Mutex
	wake            chan struct{} // the list changed: scheduleLoop recomputes when to wake up
	// Sending: tasks whose run is being sent right now (runTask), so two can't go into one conversation at once.
	Sending     map[string]bool           `json:"-"`
	StateDrafts map[string]TaskStateDraft `json:"-"`
	// held: by task, until when its due run waits for the owner (runDue, relay_presence.go runHold); in memory only.
	held map[string]time.Time
	// Inflight: runs started by the scheduler that have not recorded their result yet.
	Inflight      sync.WaitGroup `json:"-"`
	InflightCount atomic.Int64   `json:"-"`
	// WaitTold: by task, the wait on the user its skip was pushed for (tellWaitingSkip, waitKey): a patrol every 30
	// minutes behind one card is pushed once. Another wait (the old turn answered, then stopped at a new card) is
	// news again; a skip that finds the conversation no longer waiting, a run going in, or the task deleted clears it.
	// In memory only: a hub restart pushes a wait once more.
	WaitTold map[string]string `json:"-"`
	// rounds: by machine NUL conversation, the rounds the hub is sending there (schedule_grant.go noteRound); in memory only.
	rounds map[string][]schedRound
	// EndedRounds: when the last scheduled round ended per machine NUL conversation (in memory only).
	EndedRounds map[string]time.Time `json:"-"`
	// Clean: by conversation, the scheduled task whose clean round it is (schedule_grant.go noteCleanRound).
	Clean map[string]string `json:"-"`
	// deletedBy: by deleted task, the conversation whose cancel_followup / delete_routine deleted it, and when
	// (deleteTaskFrom). That conversation's run asking for the task again is its own call, not the run bringing back
	// what the user or another conversation deleted (scheduleOwn, #9090). Kept for runWatchTimeout, in memory only:
	// after a hub restart a deletion is taken as the user's, as before.
	deletedBy map[string]taskDeletion
	// LimitWait: tests' wait before retrying a run a usage limit stopped (nil: until the reset, limitRetryWait).
	LimitWait func(reset, now time.Time) time.Duration `json:"-"`
	// now: tests' clock override for scheduled-dispatch recovery (nil: time.Now).
	now func() time.Time
}

// taskDeletion is who deleted a task: the conversation (session id) whose tool did, at that time.
type taskDeletion struct {
	session string
	at      time.Time
}

// MissedRuns returns scheduled failures that have not been followed by a successful run.
// The caller must hold sc.mu. Runs are appended when they end, so compare start times
// across the whole history, using append order only to break equal-time ties.
func (sc *Schedule) MissedRuns(since time.Time) []ScheduleRun {
	var missed []ScheduleRun
	for i, r := range sc.Runs {
		if r.At.Before(since) || (r.Status != RunFailed && r.Status != RunSkipped) || r.Manual || r.ConditionSkipped || r.OwnerSkipped {
			continue
		}
		recovered := false
		for j, o := range sc.Runs {
			if o.RefID == r.RefID && o.Status == RunOK &&
				(o.At.After(r.At) || (o.At.Equal(r.At) && j > i)) {
				recovered = true
				break
			}
		}
		if !recovered {
			missed = append(missed, r)
		}
	}
	return missed
}

// DefaultRoutines are the tasks a new hub starts with, titled in l (the user edits them as their own afterwards).
func DefaultRoutines(l i18n.Lang) []Routine {
	weekdays := []int{1, 2, 3, 4, 5}
	return []Routine{
		{ID: "morning", Title: i18n.T(l, "assistant-schedule.morning"), Time: "09:00", Weekdays: weekdays, Enabled: true, Prompt: prompts.RenderMorningRoutine(), Facts: true},
		{ID: "evening", Title: i18n.T(l, "assistant-schedule.evening"), Time: "21:30", Weekdays: weekdays, Enabled: false, Prompt: prompts.RenderEveningRoutine(), Facts: true},
	}
}

// TasksFrom moves the old lists into one, ids, times and last runs kept.
func TasksFrom(routines []Routine, followups []Followup) []Task {
	out := make([]Task, 0, len(routines)+len(followups))
	for _, r := range routines {
		out = append(out, Task{ID: r.ID, Title: r.Title, Prompt: r.Prompt, Repeat: RepeatDaily, Time: r.Time, Weekdays: r.Weekdays,
			Enabled: r.Enabled, CreatedBy: r.CreatedBy, LastRun: r.LastRun, LastSessionID: r.LastSessionID, LastStatus: r.LastStatus,
			LastError: r.LastError, Facts: r.Facts})
	}
	for _, f := range followups {
		out = append(out, Task{ID: f.ID, Title: f.Title, Prompt: StripScheduleHeader(f.Prompt), Repeat: RepeatOnce, At: f.At, Enabled: true,
			MachineID: f.MachineID, SessionID: f.SessionID, CreatedBy: "assistant", CreatedAt: f.CreatedAt})
	}
	return out
}

// ErrScheduleUnavailable: the scheduled tasks could not be read from the database yet.
var ErrScheduleUnavailable = i18n.Err("assistant-schedule.unavailable")

var ErrScheduleSave = i18n.Err("assistant-schedule.save_failed")

// LoadSchedule reads the task list and the run history once. A failed read leaves the schedule unloaded, so the next
// call reads again and saveLocked writes nothing: saving the defaults then would overwrite the stored tasks.
func (c *Component) LoadSchedule(ctx context.Context) *Schedule {
	sc := &c.sched
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if sc.Loaded {
		return sc
	}
	st := c.host.Store()
	if st == nil {
		sc.Loaded = true
		sc.Tasks = TasksFrom(DefaultRoutines(c.host.Lang(ctx)), nil)
		sc.BriefFallbacks = map[string]time.Time{}
		sc.FailureNotices.init()
		return sc
	}
	var tasks []Task
	cas, hasCAS := st.(settingRevisionCAS)
	readSetting := func(key string, out any) (int64, bool, error) {
		if hasCAS {
			return cas.SettingWithRevision(ctx, key, out)
		}
		ok, err := st.Setting(ctx, key, out)
		return 0, ok, err
	}
	tasksRev, ok, err := readSetting(TasksKey, &tasks)
	if err != nil {
		c.host.Logf("load tasks: %v", err)
		return sc
	}
	if !ok || tasks == nil {
		// First start with one list: move the routines and follow-ups over, then empty the old follow-ups so an
		// older hub started again can't run them a second time.
		routines := DefaultRoutines(c.host.Lang(ctx))
		var rs []Routine
		if ok, err := st.Setting(ctx, RoutinesKey, &rs); err != nil {
			c.host.Logf("load routines: %v", err)
			return sc
		} else if ok {
			routines = rs
		}
		var fs []Followup
		if _, err := st.Setting(ctx, FollowupsKey, &fs); err != nil {
			c.host.Logf("load follow-ups: %v", err)
			return sc
		}
		tasks = TasksFrom(routines, fs)
		if hasCAS {
			newRev, saved, err := cas.CompareSettingRevision(ctx, TasksKey, tasksRev, tasks)
			if err != nil {
				c.host.ObserveStoreWriteErr(err)
				c.host.Logf("save tasks: %v", err)
				return sc
			}
			if saved {
				tasksRev = newRev
			} else {
				// Another manager initialized assistant.tasks concurrently: adopt its committed list.
				tasks = nil
				if tasksRev, _, err = cas.SettingWithRevision(ctx, TasksKey, &tasks); err != nil {
					c.host.Logf("reload tasks after init conflict: %v", err)
					return sc
				}
			}
		} else if err := st.PutSetting(ctx, TasksKey, tasks); err != nil {
			c.host.ObserveStoreWriteErr(err)
			c.host.Logf("save tasks: %v", err)
			return sc
		}
		if len(fs) > 0 {
			if err := st.PutSetting(ctx, FollowupsKey, []Followup{}); err != nil {
				c.host.Logf("empty the old follow-ups: %v", err)
			}
		}
		c.host.Logf("schedule: %d routines and %d follow-ups moved into one task list", len(routines), len(fs))
	}
	var runs []ScheduleRun
	runsRev, _, err := readSetting(RunsKey, &runs)
	if err != nil {
		c.host.Logf("load schedule runs: %v", err)
		return sc
	}
	var briefFallbacks map[string]time.Time
	fallbacksRev, _, err := readSetting(BriefFallbacksKey, &briefFallbacks)
	if err != nil {
		c.host.Logf("load briefing fallback receipts: %v", err)
		return sc
	}
	if briefFallbacks == nil {
		briefFallbacks = map[string]time.Time{}
	}
	var failureNotices failureNoticeBook
	noticesRev, _, err := readSetting(FailureNoticesKey, &failureNotices)
	if err != nil {
		c.host.Logf("load schedule failure notices: %v", err)
	}
	failureNotices.init()
	sc.Tasks, sc.tasksRev, sc.persistedTasks = tasks, tasksRev, cloneTasks(tasks)
	sc.Runs, sc.runsRev, sc.persistedRuns = runs, runsRev, cloneRuns(runs)
	sc.BriefFallbacks, sc.FallbacksRev = briefFallbacks, fallbacksRev
	sc.FailureNotices, sc.noticesRev, sc.persistedNotices = failureNotices, noticesRev, cloneFailureNoticeBook(failureNotices)
	sc.Loaded = true
	c.quietRuns.Restore(sc.Runs, c.host.QuietRowAt) // quiet runs' conversations stay out of Unread across a restart
	upgraded := slices.Clone(sc.Tasks)
	if UpgradeDefaultRoutines(upgraded) {
		if err := c.SaveLocked(sc, upgraded); err == nil {
			c.host.Logf("schedule: the default 早报 / 晚报 prompts brought up to date")
		}
	}
	return sc
}

// UpgradeDefaultRoutines gives the default daily tasks (morning, evening) the current default prompt when what they
// hold is byte for byte an earlier default: a hub set up before kept the old one for good, and with it the task's facts
// (the current default prompt writes only a summary on top of them). A prompt the user (or the assistant) changed in any
// way is left alone, and so is the task's facts setting.
func UpgradeDefaultRoutines(tasks []Task) bool {
	changed := false
	for i := range tasks {
		t := &tasks[i]
		var cur string
		var former []string
		switch t.ID {
		case "morning":
			cur, former = prompts.RenderMorningRoutine(), prompts.FormerMorningRoutines()
		case "evening":
			cur, former = prompts.RenderEveningRoutine(), prompts.FormerEveningRoutines()
		default:
			continue
		}
		if t.Prompt != cur && slices.Contains(former, t.Prompt) {
			t.Prompt, t.Facts, changed = cur, true, true
		}
	}
	return changed
}

// LockedSchedule returns the schedule locked, or errScheduleUnavailable (and nothing locked) while it could not be
// read: a change made then would only live in memory and be lost on the next successful read, and a view of it would
// show no tasks at all. Writes fail (503 for the app, an error for the assistant's tools), the scheduler skips its turn.
func (c *Component) LockedSchedule(ctx context.Context) (*Schedule, error) {
	sc := c.LoadSchedule(ctx)
	sc.Mu.Lock()
	if !sc.Loaded {
		sc.Mu.Unlock()
		return nil, ErrScheduleUnavailable
	}
	return sc, nil
}

// ScheduleReadable is lockedSchedule for a view: nil once the schedule was read (it stays read).
func (c *Component) ScheduleReadable(ctx context.Context) error {
	sc, err := c.LockedSchedule(ctx)
	if err == nil {
		sc.Mu.Unlock()
	}
	return err
}

// SaveLocked persists a candidate list before publishing it; sc.mu is held throughout. Callers making a
// reversible change use a separate slice so a failed write leaves the live list untouched. Runtime outcomes
// already observed use sc.tasks itself: a storage outage cannot undo work or hide its result.
func (c *Component) SaveLocked(sc *Schedule, tasks []Task) error {
	return c.SaveScheduleLocked(sc, tasks, nil)
}

// An intentional skip saves the task cursor and run history together before publishing either.
func (c *Component) SaveScheduleLocked(sc *Schedule, tasks []Task, addedRuns []ScheduleRun) error {
	if !sc.Loaded {
		return ErrScheduleUnavailable
	}
	if tasks == nil {
		tasks = []Task{} // null would read as "never moved over"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dropEditedTaskGrants(sc.Tasks, tasks)
	if st := c.host.Store(); st != nil {
		if cas, ok := st.(settingRevisionCAS); ok {
			return c.saveTasksAndRunsCASLocked(ctx, sc, cas, tasks, addedRuns)
		}
	}
	if len(addedRuns) > 0 {
		runs := trimRuns(append(slices.Clone(sc.Runs), addedRuns...), tasks)
		st, ok := c.host.Store().(scheduleSkipStore)
		if !ok {
			return ErrScheduleSave
		}
		if err := st.PutSettings(ctx, map[string]any{TasksKey: tasks, RunsKey: runs}); err != nil {
			c.host.ObserveStoreWriteErr(err)
			c.host.Logf("save tasks and intentional skips: %v", err)
			return wrapScheduleSaveErr(err)
		}
		sc.Runs = runs
		sc.persistedRuns = cloneRuns(runs)
	} else if st := c.host.Store(); st != nil {
		if err := st.PutSetting(ctx, TasksKey, tasks); err != nil {
			c.host.ObserveStoreWriteErr(err)
			c.host.Logf("save tasks: %v", err)
			return wrapScheduleSaveErr(err)
		}
	}
	sc.Tasks = tasks
	sc.persistedTasks = cloneTasks(tasks)
	return nil
}

func (sc *Schedule) startInflight() {
	sc.InflightCount.Add(1)
	sc.Inflight.Add(1)
}

func (sc *Schedule) endInflight() {
	sc.InflightCount.Add(-1)
	sc.Inflight.Done()
}

func (sc *Schedule) IndexLocked(id string) int {
	return slices.IndexFunc(sc.Tasks, func(t Task) bool { return t.ID == id })
}

var Hhmm = lazyre.New(`^([01]?\d|2[0-3]):([0-5]\d)$`)

// relative reads "30m" / "2h" / "1d". A negative day count, or one too large for a time.Duration (it wrapped around:
// 213504d came out as 25 minutes), is not one.
func relative(s string) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		if d, err := strconv.Atoi(n); err == nil {
			if d < 0 || int64(d) > math.MaxInt64/int64(24*time.Hour) {
				return 0, false
			}
			return time.Duration(d) * 24 * time.Hour, true
		}
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d, true
	}
	return 0, false
}

// ParseWhen reads RFC 3339 or a relative "30m" / "2h" / "1d".
func ParseWhen(s string, now time.Time, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04:05", s, loc); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04", s, loc); err == nil {
		return t, nil
	}
	if d, ok := relative(s); ok {
		return now.Add(d), nil
	}
	return time.Time{}, fmt.Errorf("can't read time %q: use RFC 3339 (2026-10-27T09:50:00+08:00) or 30m / 2h / 1d", s)
}

// untilIn reads an optional end time from the raw JSON value. Nil (a missing key, or a json.RawMessage field the
// object did not have) leaves whatever is stored (has is false). JSON null clears it.
// A string is parseWhen (RFC 3339, a clock time in loc, or 30m / 2h / 1d) and comes back in UTC.
// An empty string, or a number, object or array, is an error; an unparsable string is parseWhen's error.
func untilIn(v json.RawMessage, now time.Time, loc *time.Location) (at time.Time, has, clear bool, err error) {
	if len(v) == 0 {
		return time.Time{}, false, false, nil
	}
	if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return time.Time{}, true, true, nil
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil || strings.TrimSpace(s) == "" {
		return time.Time{}, true, false, errors.New("until must be an RFC 3339 time, or 30m / 2h / 1d")
	}
	at, err = ParseWhen(s, now, loc)
	if err != nil {
		return time.Time{}, true, false, err
	}
	return at.UTC(), true, false, nil
}

// applyUntil sets t.Until when the request carried the field. Absent does nothing; null clears it.
func applyUntil(t *Task, at time.Time, has, clear bool) {
	if !has {
		return
	}
	if clear {
		t.Until = time.Time{}
		return
	}
	t.Until = at.UTC()
}

// stopsAt is the reply suffix for a repeating task that has an end time. Empty when it does not, so the
// reply stays what it was.
func stopsAt(t Task, loc *time.Location) string {
	if t.Repeat == RepeatOnce || t.Until.IsZero() {
		return ""
	}
	return " Stops at " + t.Until.In(loc).Format("2006-01-02 15:04") + "."
}

// scheduleHeader is the first line of a run's message (taskPrompt, prompts/assistant/task_run.md) and the notes under it. A patrol told to
// "schedule the next one with the same prompt" copies them along; they are dropped so they don't pile up. Every note
// task_run.md can write is listed, the "nothing to report" one (schedule_run_quiet, #20495) too.
var scheduleHeader = lazyre.New(`^(?:⏰[^\n]*（[^\n]*(?:跟进|定时任务)[^\n]*）|（本该[^\n]*）|（(?:Persona|Persona) 会[^\n]*）|（又到时间了[^\n]*）|（这个任务只在你用 notify_user[^\n]*）|（如果任务说明只在某种情况下才要告诉用户[^\n]*）|（没有变化就立即结束，不做长汇报。）|（Saved state from this scheduled task[^\n]*）|（At the end of this run, if the task state changed,[^\n]*）)\s*`)

func StripScheduleHeader(p string) string {
	p = strings.TrimSpace(p)
	prefix, body := taskPromptBody(p)
	if !scheduleHeader.MatchString(body) {
		return p
	}
	for {
		loc := scheduleHeader.FindStringIndex(body)
		if loc == nil {
			if prefix != "" {
				return strings.TrimSpace(prefix + "\n\n" + body)
			}
			return body
		}
		body = strings.TrimSpace(body[loc[1]:])
	}
}

// EveryText: "30 minutes" / "2 hours" (in Chinese).
func EveryText(minutes int) string {
	if minutes%60 == 0 {
		return fmt.Sprintf("%d 小时", minutes/60)
	}
	return fmt.Sprintf("%d 分钟", minutes)
}

// RuleText is the schedule in words, for the tools' replies and list_followups.
func RuleText(t Task, loc *time.Location) string {
	switch t.Repeat {
	case RepeatDaily:
		return weekdayText(t.Weekdays) + " " + t.Time
	case RepeatInterval:
		return "every " + EveryText(t.EveryMinutes)
	case RepeatCron:
		if text := CronText(t.Cron, i18n.En); text != "" {
			return "cron `" + t.Cron + "` (" + text + ")"
		}
		return "cron `" + t.Cron + "`"
	}
	return "once at " + t.At.In(loc).Format("01-02 15:04 Mon")
}

func SameText(a, b string) bool {
	return a != "" && textfmt.OneLine(StripScheduleHeader(a)) == textfmt.OneLine(StripScheduleHeader(b))
}

func (c *Component) ToolScheduleFollowup(ctx context.Context, machine, sessionID string, args json.RawMessage) (string, error) {
	var a struct {
		TodoID          *string         `json:"todo_id"`
		StallPolicy     *string         `json:"stall_policy"` // nil keeps; "" or "ask" clears (schedule_todo.go)
		FreshEachRun    *bool           `json:"fresh_each_run"`
		At              string          `json:"at"`
		Every           string          `json:"every"`
		Cron            string          `json:"cron"`
		Prompt          string          `json:"prompt"`
		Title           string          `json:"title"`
		NewConversation bool            `json:"new_conversation"`
		UserRequested   bool            `json:"user_requested"`
		Push            *string         `json:"push"`  // left out: new recurring defaults to asked, new one-off pushes every run, rescheduled keeps its push
		Inbox           *string         `json:"inbox"` // left out: a new follow-up puts nothing in the Inbox, one rescheduled keeps its setting
		Until           json.RawMessage `json:"until"`
		// The task's own model configuration (schedule_model.go): nil leaves it as it is, "" clears that part.
		Launcher *string `json:"launcher"`
		Model    *string `json:"model"`
		Effort   *string `json:"effort"`
		// Tier replaces the three (schedule_tier.go): nil leaves it, "" clears it.
		Tier     *string         `json:"tier"`
		Delivery json.RawMessage `json:"delivery"`
		WakeOn   json.RawMessage `json:"wake_on"` // a one-off's: also run on a reply in a chat (schedule_wake_on.go)
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	tier, err := scheduleToolTier(a.Tier, a.Launcher, a.Model, a.Effort)
	if err != nil {
		return "", err
	}
	delivery, hasDelivery, err := deliveryRaw(a.Delivery)
	if err != nil {
		return "", err
	}
	wakeOn, err := wakeOnArg(a.WakeOn)
	if err != nil {
		return "", err
	}
	if wakeOn != nil && (a.Every != "" || strings.TrimSpace(a.Cron) != "") {
		return "", ErrWakeOnRepeats
	}
	if err := c.host.ValidateScheduleTodo(ctx, sessionID, a.TodoID); err != nil {
		return "", err
	}
	link, err := todoLinkArg(a.TodoID, a.StallPolicy)
	if err != nil {
		return "", err
	}
	var push *string
	if a.Push != nil {
		p, err := pushArg(*a.Push)
		if err != nil {
			return "", err
		}
		push = &p
	}
	var inbox *string
	if a.Inbox != nil {
		m, err := inboxArg(*a.Inbox)
		if err != nil {
			return "", err
		}
		inbox = &m
	}
	prompt := StripScheduleHeader(a.Prompt)
	if prompt == "" {
		return "", errors.New("prompt is required")
	}
	loc, now := c.host.Location(ctx), time.Now()
	var rule cronrule.Rule
	if strings.TrimSpace(a.Cron) != "" {
		if a.At != "" || a.Every != "" {
			return "", errors.New("cron replaces at and every: give only one of them")
		}
		var err error
		if rule, err = ParseCron(a.Cron); err != nil {
			return "", err
		}
	}
	every := 0
	if a.Every != "" {
		d, ok := relative(a.Every)
		if !ok || d < minEvery*time.Minute || d > MaxEvery*time.Minute {
			// The app's range (checkTask): a longer interval saved here could not be saved again there, not even switched off.
			return "", fmt.Errorf("every %q: use a duration from %dm to %dd, like 30m or 2h", a.Every, minEvery, MaxEvery/(24*60))
		}
		every = int(d.Minutes())
	}
	var at time.Time
	switch {
	case !rule.IsZero():
		at = rule.Next(now, loc)
	case a.At != "":
		var err error
		if at, err = ParseWhen(a.At, now, loc); err != nil {
			return "", err
		}
	case every > 0:
		at = now.Add(time.Duration(every) * time.Minute)
	default:
		return "", errors.New("at is required (or every / cron, for something that repeats)")
	}
	if at.Before(now.Add(-time.Minute)) {
		return "", fmt.Errorf("%s is in the past", at.In(loc).Format("2006-01-02 15:04"))
	}
	if wakeOn != nil {
		if err := c.prepareWakeOn(ctx, wakeOn, now); err != nil {
			return "", err
		}
	}
	needsOwn := hasTaskModel(a.Launcher, a.Model, a.Effort) || nonEmpty(tier)
	// A one-off ignores until, even a bad one. An interval task takes it; scheduleOwn applies it when this run is
	// rescheduling its own task (including a one-off this call turns into an interval).
	if out, ok, err := c.scheduleOwn(ctx, machine, sessionID, a.Title, a.Prompt, prompt, a.At, at, every, rule, a.UserRequested, push, inbox, a.FreshEachRun, a.Until, a.Launcher, a.Model, a.Effort, tier, link, delivery, hasDelivery, wakeOn); ok || err != nil {
		return out, err
	}
	space, _ := c.host.SelfSpace(ctx, sessionID) // not listed: the assistant's own, as before the health space
	t := Task{ID: "fu_" + randomHex(4), Title: strings.TrimSpace(a.Title), Prompt: prompt, Repeat: RepeatOnce, At: at.UTC(), Enabled: true,
		MachineID: machine, Space: space, Delivery: delivery, CreatedBy: "assistant", Internal: c.host.IsInternalScheduleCaller(ctx, machine, sessionID), CreatedAt: now.UTC(), WakeOn: wakeOn}
	var end time.Time
	var hasUntil, clearUntil bool
	if every > 0 || !rule.IsZero() {
		if !rule.IsZero() {
			t.Repeat, t.Cron, t.At = RepeatCron, rule.Expr(), time.Time{}
			Rearm(Task{}, &t, now)
		} else {
			t.Repeat, t.EveryMinutes = RepeatInterval, every
		}
		end, hasUntil, clearUntil, err = untilIn(a.Until, now, loc)
		if err != nil {
			return "", err
		}
		applyUntil(&t, end, hasUntil, clearUntil) // null on a new task leaves it unset
		dropStaleUntil(&t, hasUntil, now)
		if err := checkUntil(&t, now); err != nil {
			return "", err
		}
	}
	if a.FreshEachRun != nil && t.Repeat != RepeatOnce {
		t.FreshEachRun = *a.FreshEachRun
	}
	if err := bindScheduleTodo(&t, link); err != nil {
		return "", err
	}
	if !a.NewConversation && !t.FreshEachRun {
		t.SessionID = sessionID
	}
	if push != nil {
		t.Push = *push
	} else {
		t.Push = defaultNewTaskPush(t.Repeat)
	}
	if inbox != nil {
		t.Inbox = *inbox
	}
	isolateScheduledConversation(&t, c.mayBeMainNow(ctx))
	if t.SessionID != "" && c.quietConversation(ctx, t.SessionID) {
		t.SessionID = "" // asked from a quiet task's conversation: it runs in its own, where its runs are pushed (#2396)
	}
	if needsOwn && t.SessionID != "" { // it would run on that conversation's launcher, not its own
		return "", errTaskModelNeedsOwnConversation
	}
	commitNew := func(applyCtx context.Context, fromCard bool) (string, error) {
		applyNow := time.Now()
		task := t
		applyAt := at
		if fromCard {
			task.CreatedAt = applyNow.UTC()
			if !rule.IsZero() {
				applyAt = rule.Next(applyNow, loc)
				Rearm(Task{}, &task, applyNow)
			} else if every > 0 && a.At == "" {
				applyAt = applyNow.Add(time.Duration(every) * time.Minute)
				task.At = applyAt.UTC()
			}
			dropStaleUntil(&task, hasUntil, applyNow)
			if err := checkUntil(&task, applyNow); err != nil {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
			}
		}
		var saveErr error
		if nonEmpty(tier) {
			task.Tier = *tier
			saveErr = c.saveToolTier(applyCtx, nil, task)
		} else {
			sc, lockErr := c.LockedSchedule(applyCtx)
			if lockErr != nil {
				if fromCard {
					return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, lockErr)
				}
				return "", lockErr
			}
			saveErr = c.SaveLocked(sc, append(slices.Clone(sc.Tasks), task))
			sc.Mu.Unlock()
		}
		if saveErr != nil {
			if fromCard {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, saveErr)
			}
			return "", saveErr
		}
		if !nonEmpty(tier) {
			saveErr = c.SetTaskModel(applyCtx, task.ID, a.Launcher, a.Model, a.Effort)
		}
		if saveErr != nil {
			if !errors.Is(saveErr, ErrTaskSelectionsOwner) {
				_, _ = c.DeleteTask(context.WithoutCancel(applyCtx), task.ID) // a task that cannot run with what was asked is not left behind
			}
			if fromCard {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, saveErr)
			}
			return "", saveErr
		}
		c.BroadcastSchedule()
		if !rule.IsZero() {
			return fmt.Sprintf("Scheduled %s on %s, the first %s; %s. It repeats by itself: don't schedule the next run from a run.",
				task.ID, cronReply(rule, loc, applyNow), Until(applyAt), pushText(task)) + stopsAt(task, loc), nil
		}
		if every > 0 {
			first := task.Next(applyNow, loc)
			return fmt.Sprintf("Scheduled %s every %s, first at %s (%s); %s. It repeats by itself: don't schedule the next run from a run.",
				task.ID, EveryText(every), first.In(loc).Format("01-02 15:04 Mon"), Until(first), pushText(task)) + stopsAt(task, loc), nil
		}
		if task.WakeOn != nil {
			c.wakeOns.kick() // its chat is watched from now on
		}
		return fmt.Sprintf("Scheduled %s for %s (%s); %s.", task.ID, applyAt.In(loc).Format("01-02 15:04 Mon"), Until(applyAt), pushText(task)) + wakeOnReply(task), nil
	}
	if t.Repeat == RepeatOnce {
		return commitNew(ctx, false)
	}
	if a.Launcher != nil && *a.Launcher != "" && !launcherName.MatchString(*a.Launcher) {
		return "", i18n.Err("assistant-schedule.bad_launcher", i18n.Args{"launcher": strconv.Quote(*a.Launcher)})
	}
	if nonEmpty(tier) {
		if _, err := c.ResolveTaskTier(ctx, *tier, c.TaskMachine(ctx, t), true); err != nil {
			return "", err
		}
	}
	consentReq := recurringConsentRequest{
		ToolName:      "schedule_followup",
		MachineID:     machine,
		SessionID:     sessionID,
		UserRequested: a.UserRequested,
		Action:        recurringConsentCreate,
		Candidate:     t,
	}
	if c.ownerExplicitlyRequestedRecurring(ctx, consentReq) {
		return commitNew(ctx, false)
	}
	return c.confirmRecurringTask(ctx, consentReq, func(applyCtx context.Context, _ proto.Resolution) (string, error) {
		return commitNew(applyCtx, true)
	})
}

// scheduleOwn handles a run scheduling its own next run ("finally use schedule_followup (at=30m, same prompt as this one)
// to schedule the next one"): the same task is kept, with the launcher and permission mode the user picked for it, instead of a new
// follow-up per run. A one-off rescheduled by a relative time becomes a task every that long (subject to owner consent); one that already
// repeats stays as it is (a changed prompt is taken, subject to owner consent). A task deleted while its run was going stays deleted: the run is
// told so, nothing is scheduled (#4792), unless this conversation deleted it itself (#9090). A one-off given a cron rule (`cron`, zero spec for none) runs on it from now on (subject to owner consent). ok is false when this conversation's latest run isn't one of the task's
// (rawPrompt is what was asked, before stripScheduleHeader), or the title and prompt are another task's. A one-off
// given wakeOn waits for a reply again and stays a one-off; one asked without it no longer waits (schedule_wake_on.go).
func (c *Component) scheduleOwn(ctx context.Context, machine, sessionID, title, rawPrompt, prompt, atArg string, at time.Time, every int, cron cronrule.Rule, userRequested bool, push, inbox *string, freshEachRun *bool, untilRaw json.RawMessage, launcher, model, effort, tier *string, link todoLink, delivery *TaskDelivery, hasDelivery bool, wakeOn *TaskWakeOn) (string, bool, error) {
	if sessionID == "" {
		return "", false, nil
	}
	loc, mayBeMain := c.host.Location(ctx), c.mayBeMainNow(ctx)
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return "", false, err
	}
	// Only the conversation's latest run says which task it is a run of: an older run's task is not this one (#4792).
	last := -1
	for j := len(sc.Runs) - 1; j >= 0 && last < 0; j-- {
		if sc.Runs[j].SessionID == sessionID {
			last = j
		}
	}
	if last < 0 {
		sc.Mu.Unlock()
		return "", false, nil
	}
	r := sc.Runs[last]
	i := sc.IndexLocked(r.RefID)
	if i < 0 {
		// Deleted while this run was going: its "schedule the next one" must not bring back what the user or another
		// conversation deleted (#4792). This conversation deleting it and asking for it again is a new task (#9090).
		by := sc.deletedBy[r.RefID].session
		sc.Mu.Unlock()
		if ranRecently(r) && CopiesRun(r, title, rawPrompt) && by != sessionID {
			if by != "" {
				return i18n.T(c.host.Lang(ctx), "assistant-schedule.deleted_elsewhere_not_again", i18n.Args{"id": r.RefID, "name": r.Title}), true, nil
			}
			return i18n.T(c.host.Lang(ctx), "assistant-schedule.deleted_not_again", i18n.Args{"id": r.RefID, "name": r.Title}), true, nil
		}
		return "", false, nil
	}
	if !(SameText(title, sc.Tasks[i].Title) || SameText(prompt, sc.Tasks[i].Prompt)) {
		sc.Mu.Unlock()
		return "", false, nil
	}
	id, sourceSession := sc.Tasks[i].ID, sc.Tasks[i].SessionID
	if sourceSession != "" && (hasTaskModel(launcher, model, effort) || nonEmpty(tier)) {
		sc.Mu.Unlock()
		return "", true, errTaskModelNeedsOwnConversation
	}
	if hasTaskModel(launcher, model, effort) {
		// A model configuration is checked before the schedule changes (the model configuration reads the task list,
		// so the schedule lock is not held here).
		sc.Mu.Unlock()
		if err := c.validateTaskModel(ctx, id, launcher, model, effort); err != nil {
			return "", true, err
		}
		sc.Mu.Lock()
		if i = sc.IndexLocked(id); i < 0 {
			sc.Mu.Unlock()
			return "", false, nil
		}
	}
	applyToTask := func(applyCtx context.Context, base Task, applyNow time.Time) (Task, string, error) {
		t := base
		effectiveEvery := every
		if tier != nil {
			t.Tier = *tier
		}
		if trimmedTitle := strings.TrimSpace(title); trimmedTitle != "" {
			t.Title = trimmedTitle
		}
		t.SetLiteralPrompt(prompt)
		if push != nil { // left out: it keeps its push
			t.Push = *push
		}
		if inbox != nil { // left out: it keeps its setting
			t.Inbox = *inbox
		}
		if hasDelivery { // left out: it keeps its delivery anchor
			t.Delivery = delivery
		}
		var out string
		switch {
		case t.Repeat != RepeatOnce && !t.Enabled:
			out = fmt.Sprintf("%s「%s」 is a repeating task the user turned off; it stays off (they can turn it on in the app).", t.ID, t.Label())
		case t.Repeat != RepeatOnce:
			next := t.Next(applyNow, loc)
			out = fmt.Sprintf("%s「%s」 already repeats (%s); next run %s (%s). Kept its prompt up to date. Don't schedule its next run yourself.",
				t.ID, t.Label(), RuleText(t, loc), next.In(loc).Format("01-02 15:04 Mon"), Until(next))
		default:
			// Only within the app's range (checkTask); a longer one stays a one-off, and so does one waiting for a reply.
			if d, ok := relative(atArg); effectiveEvery == 0 && cron.IsZero() && wakeOn == nil && ok && d >= minEvery*time.Minute && d <= MaxEvery*time.Minute {
				effectiveEvery = int(d.Minutes())
			}
			applyAt := at
			if effectiveEvery > 0 && aAtEmpty(atArg) {
				applyAt = applyNow.Add(time.Duration(effectiveEvery) * time.Minute)
			} else if d, ok := relative(atArg); ok && applyNow.After(applyAt) {
				applyAt = applyNow.Add(d)
			}
			t.At, t.Enabled = applyAt.UTC(), true
			switch {
			case !cron.IsZero():
				t.Repeat, t.Cron, t.At = RepeatCron, cron.Expr(), time.Time{}
				Rearm(Task{}, &t, applyNow)
				out = fmt.Sprintf("%s「%s」 now runs by itself on %s; the user sees it in Persona › 定时任务. "+ // i18n-ignore: model-facing, names the app's page as the replies beside it do
					"Don't schedule its next run from now on.", t.ID, t.Label(), cronReply(cron, loc, applyNow))
			case effectiveEvery > 0:
				t.Repeat, t.EveryMinutes = RepeatInterval, effectiveEvery
				next := t.Next(applyNow, loc)
				out = fmt.Sprintf("%s「%s」 now repeats every %s by itself (next %s, %s); the user sees it in Persona › 定时任务. "+
					"Don't schedule its next run from now on.", t.ID, t.Label(), EveryText(effectiveEvery), next.In(loc).Format("01-02 15:04 Mon"), Until(next))
			default:
				out = fmt.Sprintf("Rescheduled %s「%s」 for %s (%s).", t.ID, t.Label(), applyAt.In(loc).Format("01-02 15:04 Mon"), Until(applyAt))
			}
		}
		if freshEachRun != nil && t.Repeat != RepeatOnce {
			t.FreshEachRun = *freshEachRun
		}
		if wakeOn != nil && t.Repeat != RepeatOnce {
			return Task{}, "", ErrWakeOnRepeats
		}
		t.WakeOn = wakeOn.After(base.WakeOn)
		out += wakeOnReply(t)
		if err := bindScheduleTodo(&t, link); err != nil {
			return Task{}, "", err
		}
		isolateScheduledConversation(&t, mayBeMain)
		if err := c.checkTaskSourceRestore(applyCtx, base, t); err != nil {
			return Task{}, "", err
		}
		// until applies only once the task is repeating. A one-off ignores it, including a bad value; checkUntil
		// clears it. Absent keeps the stored end time; null clears it. A past end time on an enabled task fails
		// before anything is saved.
		if t.Repeat != RepeatOnce {
			end, hasUntil, clearUntil, untilErr := untilIn(untilRaw, applyNow, loc)
			if untilErr != nil {
				return Task{}, "", untilErr
			}
			applyUntil(&t, end, hasUntil, clearUntil)
			dropStaleUntil(&t, hasUntil, applyNow)
		}
		if err := checkUntil(&t, applyNow); err != nil {
			return Task{}, "", err
		}
		if t.PageID != "" {
			if err := CheckTask(&t, applyNow); err != nil {
				return Task{}, "", err
			}
		}
		t.keepSkipFrom(base)
		out += stopsAt(t, loc)
		return t, out, nil
	}

	previous := sc.Tasks[i]
	candidate, out, err := applyToTask(ctx, previous, time.Now())
	if err != nil {
		sc.Mu.Unlock()
		return "", true, err
	}
	// If an already-repeating task's run mistakenly called schedule_followup with no
	// actual definition change, remind it without mutating or prompting.
	if previous.Repeat != RepeatOnce && sameTaskDefinition(previous, candidate) && !hasTaskModel(launcher, model, effort) {
		sc.Mu.Unlock()
		return out, true, nil
	}
	// Pure one-off reschedule stays cardless and unchanged.
	if previous.Repeat == RepeatOnce && candidate.Repeat == RepeatOnce {
		tasks := slices.Clone(sc.Tasks)
		tasks[i] = candidate
		if nonEmpty(tier) {
			sc.Mu.Unlock()
			err = c.saveToolTier(ctx, &previous, candidate)
		} else {
			err = c.SaveLocked(sc, tasks)
			sc.Mu.Unlock()
		}
		if err != nil {
			return "", true, err
		}
		if !nonEmpty(tier) {
			if err := c.SetTaskModel(ctx, candidate.ID, launcher, model, effort); err != nil {
				return "", true, err
			}
		}
		c.BroadcastSchedule()
		if wakeOn != nil {
			c.wakeOns.kick()
		}
		return out, true, nil
	}

	// Recurring promotion (one-off -> interval/cron) or modifying an existing
	// recurring task must pass the unified owner-consent check.
	sc.Mu.Unlock()
	if nonEmpty(tier) {
		if _, err := c.ResolveTaskTier(ctx, *tier, c.TaskMachine(ctx, candidate), true); err != nil {
			return "", true, err
		}
	}
	commitOwn := func(applyCtx context.Context, checkStale bool) (string, error) {
		sc, lockErr := c.LockedSchedule(applyCtx)
		if lockErr != nil {
			if checkStale {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, lockErr)
			}
			return "", lockErr
		}
		idx := sc.IndexLocked(id)
		if idx < 0 {
			sc.Mu.Unlock()
			if checkStale {
				return "", approvalops.ErrStale
			}
			return "", fmt.Errorf("no task %q", id)
		}
		current := sc.Tasks[idx]
		if checkStale && !sameTaskDefinition(current, previous) {
			sc.Mu.Unlock()
			return "", approvalops.ErrStale
		}
		updated, reply, applyErr := applyToTask(applyCtx, current, time.Now())
		if applyErr != nil {
			sc.Mu.Unlock()
			if checkStale {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, applyErr)
			}
			return "", applyErr
		}
		tasks := slices.Clone(sc.Tasks)
		tasks[idx] = updated
		var saveErr error
		if nonEmpty(tier) {
			sc.Mu.Unlock()
			saveErr = c.saveToolTier(applyCtx, &current, updated)
		} else {
			saveErr = c.SaveLocked(sc, tasks)
			sc.Mu.Unlock()
		}
		if saveErr != nil {
			if checkStale {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, saveErr)
			}
			return "", saveErr
		}
		if !nonEmpty(tier) {
			if err := c.SetTaskModel(applyCtx, updated.ID, launcher, model, effort); err != nil {
				return "", err
			}
		}
		c.BroadcastSchedule()
		return reply, nil
	}
	action := recurringConsentEdit
	if previous.Repeat == RepeatOnce {
		action = recurringConsentPromote
	}
	prevCopy := previous
	consentReq := recurringConsentRequest{
		ToolName:      "schedule_followup",
		MachineID:     machine,
		SessionID:     sessionID,
		UserRequested: userRequested,
		Action:        action,
		TargetID:      previous.ID,
		TargetTitle:   previous.Label(),
		Candidate:     candidate,
		Previous:      &prevCopy,
	}
	if c.ownerExplicitlyRequestedRecurring(ctx, consentReq) {
		reply, err := commitOwn(ctx, false)
		return reply, true, err
	}
	reply, err := c.confirmRecurringTask(ctx, consentReq, func(applyCtx context.Context, _ proto.Resolution) (string, error) {
		return commitOwn(applyCtx, true)
	})
	return reply, true, err
}

func aAtEmpty(atArg string) bool { return strings.TrimSpace(atArg) == "" }

// ranRecently: the run started within the time its turn is followed (runWatchTimeout), so the call can be its own end.
// A deleted task's run long ago is not; asking for the same thing again later is the user's call.
func ranRecently(r ScheduleRun) bool {
	return r.At.IsZero() || time.Since(r.At) < RunWatchTimeout
}

// CopiesRun: what was asked is that run's task again, by its title, or (no title) by the run's own message copied
// along (its first line "⏰ <name> (…)", taskPrompt). Only the run's name is left of a deleted task, so a bare prompt
// without that line is taken as something new (#4792).
func CopiesRun(r ScheduleRun, title, rawPrompt string) bool {
	if r.Title == "" {
		return false
	}
	if strings.TrimSpace(title) != "" {
		return SameText(title, r.Title)
	}
	_, body := taskPromptBody(strings.TrimSpace(rawPrompt))
	first, _, _ := strings.Cut(body, "\n")
	return scheduleHeader.MatchString(first) && strings.HasPrefix(first, "⏰ "+r.Title+"（")
}

func Until(t time.Time) string {
	d := time.Until(t).Round(time.Minute)
	switch {
	case d < time.Hour:
		return fmt.Sprintf("in %d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("in %.1f h", d.Hours())
	}
	return fmt.Sprintf("in %d days", int(d.Hours()/24))
}

func (c *Component) ScheduleTaskAccess(ctx context.Context, machine, self, callerSpace, id, tool string, args json.RawMessage) error {
	t, ok := c.TaskView(ctx, id)
	if !ok {
		return nil
	}
	if c.host.CrossSpaceDenied(ctx, callerSpace, t.Space) {
		return fmt.Errorf("no task %q", id)
	}
	if t.Space == callerSpace {
		return nil
	}
	return c.host.ConfirmOutboundOrErr(ctx, machine, self, "", "", tool, t.Title, tool+" "+textfmt.FirstNonEmpty(t.Title, id), args, "nothing changed")
}

// DeleteTask removes a task (the app, or the hub undoing one it just made); false when there is none.
func (c *Component) DeleteTask(ctx context.Context, id string) (bool, error) {
	return c.DeleteTaskFrom(ctx, id, "")
}

// DeleteTaskFrom is deleteTask by conversation sessionID's cancel_followup / delete_routine ("": not a
// conversation's), noting which conversation deleted it (deletedBy).
func (c *Component) DeleteTaskFrom(ctx context.Context, id, sessionID string) (bool, error) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false, err
	}
	i := sc.IndexLocked(id)
	deletedPageID := ""
	if i >= 0 {
		deletedPageID = sc.Tasks[i].PageID
		if err := c.host.KeepWorkoutReceipt(ctx, sc.Tasks[i]); err != nil {
			sc.Mu.Unlock()
			return false, err
		}
		tasks := slices.Delete(slices.Clone(sc.Tasks), i, i+1)
		if err := c.SaveLocked(sc, tasks); err != nil {
			sc.Mu.Unlock()
			return false, err
		}
		sc.noteDeletionLocked(id, sessionID, time.Now())
	}
	delete(sc.WaitTold, id)
	sc.Mu.Unlock()
	if i >= 0 {
		if deletedPageID != "" {
			c.host.PageRoutineUnbound(ctx, id)
		}
		c.forgetTaskModel(ctx, id)
		c.BroadcastSchedule()
	}
	return i >= 0, nil
}

// noteDeletionLocked keeps who deleted task id (sessionID, "" when no conversation did), dropping what is older than
// runWatchTimeout: a run that started before then is no longer told its task was deleted (ranRecently).
func (sc *Schedule) noteDeletionLocked(id, sessionID string, now time.Time) {
	for k, d := range sc.deletedBy {
		if now.Sub(d.at) >= RunWatchTimeout {
			delete(sc.deletedBy, k)
		}
	}
	if sessionID == "" {
		delete(sc.deletedBy, id)
		return
	}
	if sc.deletedBy == nil {
		sc.deletedBy = map[string]taskDeletion{}
	}
	sc.deletedBy[id] = taskDeletion{session: sessionID, at: now}
}

func (c *Component) DescribeSchedule(ctx context.Context, space string) string {
	return c.DescribeScheduleScope(ctx, space, spaceprofileadapt.DefaultScope(space))
}

func (c *Component) DescribeScheduleScope(ctx context.Context, callerSpace string, scope spaceprofile.ListScope) string {
	loc := c.host.Location(ctx)
	now := time.Now()
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return err.Error()
	}
	defer sc.Mu.Unlock()
	var b strings.Builder
	b.WriteString("Scheduled tasks (the user sees and edits them in Persona › 定时任务; permission mode is theirs to set; a launcher / model / effort is the task's own when it has one, Main chat's otherwise):\n")
	n := 0
	for _, t := range sc.Tasks {
		if t.Done() || c.host.CrossSpaceDenied(ctx, callerSpace, t.Space) || !c.host.ListScopeIncludes(scope, t.Space) {
			continue
		}
		n++
		fmt.Fprintf(&b, "- %s 「%s」: %s", t.ID, t.Label(), RuleText(t, loc))
		if t.Space != callerSpace {
			b.WriteString(", space " + cmp.Or(t.Space, "main"))
		}
		if !t.Enabled {
			b.WriteString(", off")
		} else if next := t.Next(now, loc); !next.IsZero() && t.Repeat != RepeatOnce {
			b.WriteString(", next " + next.In(loc).Format("01-02 15:04 Mon"))
		}
		switch {
		case t.SessionID != "":
			b.WriteString(", into conversation " + textfmt.Short(t.SessionID))
		case t.RunSessionID != "":
			b.WriteString(", in its own conversation " + textfmt.Short(t.RunSessionID))
		default:
			b.WriteString(", its own conversation starts on the next run")
		}
		if t.PushesOnlyAsked() {
			b.WriteString(", " + pushText(t))
		}
		if t.Inbox != InboxOff {
			b.WriteString(", " + inboxModeText(t))
		}
		if t.PageID != "" {
			b.WriteString(", dashboard " + t.PageID)
		}
		if t.waitsForReply(now) {
			b.WriteString(", or earlier on a reply in " + t.WakeOn.label())
		}
		if t.LastStatus != "" {
			fmt.Fprintf(&b, ", last run %s %s", t.LastShown().In(loc).Format("01-02 15:04"), t.LastStatus)
		}
		if t.Repeat != RepeatOnce && !t.Until.IsZero() {
			b.WriteString(", until " + t.Until.In(loc).Format("2006-01-02 15:04"))
		}
		b.WriteString("\n")
	}
	if n == 0 {
		b.WriteString("- (none)\n")
	}
	return b.String()
}

// RoutinePages is what schedule_routine does with a dashboard routine's page (the views' page store,
// views/pages_ui.go).
type RoutinePages interface {
	AssistantPage(context.Context, string) (*db.AssistantPageRow, error)
	BindAssistantPageRoutine(context.Context, string, string, time.Time) (*db.AssistantPageRow, bool, error)
	UnbindAssistantPageByRoutine(context.Context, string, time.Time) (*db.AssistantPageRow, error)
	GrantAssistantPageData(context.Context, db.AssistantPageGrantRow) (*db.AssistantPageGrantRow, error)
}

// ToolScheduleRoutine adds a daily task from a conversation ("give me a morning briefing at 9 every day"), or changes one by id.
func (s *Component) ToolScheduleRoutine(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a struct {
		TodoID       *string         `json:"todo_id"`
		PageID       *string         `json:"page_id"`
		FreshEachRun *bool           `json:"fresh_each_run"`
		ID           string          `json:"id"`
		Title        string          `json:"title"`
		Prompt       string          `json:"prompt"`
		Time         string          `json:"time"`
		Weekdays     []int           `json:"weekdays"`
		Cron         string          `json:"cron"`
		Enabled      *bool           `json:"enabled"`
		Report       *bool           `json:"report"` // left out: kept
		Push         *string         `json:"push"`   // left out: a new routine defaults to asked, an existing one keeps its push
		Inbox        *string         `json:"inbox"`  // left out: a new routine puts nothing in the Inbox, an existing one keeps its setting
		Until        json.RawMessage `json:"until"`
		RunIf        json.RawMessage `json:"run_if"`
		// The task's own model configuration (schedule_model.go): nil leaves it as it is, "" clears that part.
		Launcher *string `json:"launcher"`
		Model    *string `json:"model"`
		Effort   *string `json:"effort"`
		// Tier replaces the three (schedule_tier.go): nil leaves it, "" clears it.
		Tier          *string         `json:"tier"`
		Delivery      json.RawMessage `json:"delivery"`
		UserRequested bool            `json:"user_requested"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	tier, err := scheduleToolTier(a.Tier, a.Launcher, a.Model, a.Effort)
	if err != nil {
		return "", err
	}
	delivery, hasDelivery, err := deliveryRaw(a.Delivery)
	if err != nil {
		return "", err
	}
	if err := s.host.ValidateScheduleTodo(ctx, self, a.TodoID); err != nil {
		return "", err
	}
	runIf, err := ParseRoutineCheck(a.RunIf)
	if err != nil {
		return "", err
	}
	a.Cron = strings.TrimSpace(a.Cron)
	if a.Cron != "" && (a.Time != "" || a.Weekdays != nil) {
		return "", errors.New("cron replaces time and weekdays: give either cron, or time (and weekdays)")
	}
	space, _ := s.host.SelfSpace(ctx, self) // a new routine runs in the space it was asked from (docs/assistant/health.md)
	var push *string
	if a.Push != nil {
		p, err := pushArg(*a.Push)
		if err != nil {
			return "", err
		}
		push = &p
	}
	var inbox *string
	if a.Inbox != nil {
		m, err := inboxArg(*a.Inbox)
		if err != nil {
			return "", err
		}
		inbox = &m
	}
	loc := s.host.Location(ctx)
	now := time.Now()
	if _, _, _, err := untilIn(a.Until, now, loc); err != nil {
		return "", err
	}
	var pageGranter string
	var pageTarget *db.AssistantPageRow
	var pageSt RoutinePages
	checkPageOptions := func() error {
		if a.Report != nil && *a.Report {
			return errors.New("report: a dashboard routine cannot be a daily report")
		}
		if a.TodoID != nil && strings.TrimSpace(*a.TodoID) != "" {
			return errors.New("todo_id: a dashboard routine cannot be linked to a to-do")
		}
		if push != nil && *push != PushAsked {
			return errors.New(`push: a dashboard routine never pushes; omit push or use "asked"`)
		}
		if inbox != nil && *inbox != InboxOff {
			return errors.New(`inbox: a dashboard routine never posts to the Inbox; omit inbox or use "off"`)
		}
		return nil
	}
	if a.ID == "" && a.PageID != nil && strings.TrimSpace(*a.PageID) != "" {
		pageID := strings.TrimSpace(*a.PageID)
		pageSt, pageTarget, pageGranter, err = s.host.RoutinePage(ctx, machine, self, pageID)
		if err != nil {
			return "", err
		}
		if pageTarget.RoutineID != "" {
			return "", fmt.Errorf("page_has_routine: page %s already has routine %s; pass id=%q to edit it instead",
				pageTarget.ID, pageTarget.RoutineID, pageTarget.RoutineID)
		}
		if err := checkPageOptions(); err != nil {
			return "", err
		}
	}
	needsOwn := hasTaskModel(a.Launcher, a.Model, a.Effort) || nonEmpty(tier)
	changesRun := needsOwn || a.Tier != nil || a.Time != "" || a.Weekdays != nil || a.Cron != "" || a.Until != nil ||
		a.FreshEachRun != nil || a.Push != nil || a.Inbox != nil || a.Report != nil || a.RunIf != nil || a.TodoID != nil || a.PageID != nil || hasDelivery
	title := strings.TrimSpace(a.Title)
	requiresOwner := func(t Task) bool {
		enables := a.Enabled != nil && *a.Enabled && !t.Enabled
		renames := a.Title != "" && title != t.Title // the title is part of the rendered prompt
		return t.PromptSelections && a.Prompt == "" && (changesRun || enables || renames)
	}
	unchangedRunIf := false
	if a.ID != "" {
		if prev, ok := s.host.PageRoutineTask(ctx, a.ID); ok && !s.host.CrossSpaceDenied(ctx, space, prev.Space) {
			if a.PageID != nil && strings.TrimSpace(*a.PageID) != prev.PageID {
				return "", errors.New("page_id: a routine's page_id cannot be changed")
			}
			if prev.PageID != "" {
				pageSt, pageTarget, pageGranter, err = s.host.RoutinePage(ctx, machine, self, prev.PageID)
				if err != nil {
					return "", err
				}
				if err := checkPageOptions(); err != nil {
					return "", err
				}
			}
		}
	}
	if a.ID != "" && (changesRun || a.Enabled != nil || a.Title != "") {
		// Refuse before model validation or pre-run command approval. Recheck
		// under the schedule lock in case the owner edits the task meanwhile.
		if prev, ok := s.TaskView(ctx, a.ID); ok && !s.host.CrossSpaceDenied(ctx, space, prev.Space) {
			unchangedRunIf = runIf != nil && sameRoutineCheck(prev.RunIf, runIf)
			if requiresOwner(prev) {
				return "", ErrTaskSelectionsOwner
			}
			if needsOwn {
				if prev.SessionID != "" {
					return "", errTaskModelNeedsOwnConversation
				}
				if err := s.validateTaskModel(ctx, a.ID, a.Launcher, a.Model, a.Effort); err != nil {
					return "", err
				}
			}
			if runIf != nil && !unchangedRunIf && nonEmpty(tier) {
				if _, err := s.ResolveTaskTier(ctx, *tier, s.TaskMachine(ctx, prev), true); err != nil {
					return "", err
				}
			}
		}
	}
	if a.ID == "" && a.Launcher != nil && *a.Launcher != "" && !launcherName.MatchString(*a.Launcher) {
		return "", i18n.Err("assistant-schedule.bad_launcher", i18n.Args{"launcher": strconv.Quote(*a.Launcher)})
	}
	isPurePause := a.ID != "" && a.Enabled != nil && !*a.Enabled &&
		a.Title == "" && a.Prompt == "" && a.Time == "" && a.Weekdays == nil && a.Cron == "" &&
		a.Report == nil && a.Push == nil && a.Inbox == nil && len(a.Until) == 0 && len(a.RunIf) == 0 &&
		a.FreshEachRun == nil && a.Launcher == nil && a.Model == nil && a.Effort == nil &&
		a.Tier == nil && a.TodoID == nil && a.PageID == nil && !hasDelivery

	applyRoutineArgs := func(applyCtx context.Context, base Task, creating bool, applyNow time.Time, mayBeMain func(string) bool) (Task, error) {
		t := base
		if a.Title != "" {
			t.Title = title
		}
		if a.Prompt != "" {
			t.SetLiteralPrompt(StripScheduleHeader(a.Prompt))
		}
		if a.Time != "" || a.Weekdays != nil {
			t.Repeat = RepeatDaily
		}
		if a.Time != "" {
			t.Time = strings.TrimSpace(a.Time)
		}
		if a.Weekdays != nil {
			t.Weekdays = a.Weekdays
		}
		if a.Cron != "" {
			t.Repeat, t.Cron = RepeatCron, a.Cron
		}
		if a.Enabled != nil {
			t.Enabled = *a.Enabled
		}
		if a.Report != nil {
			t.Report = *a.Report
		}
		if push != nil {
			t.Push = *push
		} else if creating {
			t.Push = defaultNewTaskPush(t.Repeat)
		}
		if inbox != nil {
			t.Inbox = *inbox
		}
		if len(a.RunIf) != 0 {
			t.RunIf = runIf
		}
		if a.FreshEachRun != nil {
			t.FreshEachRun = *a.FreshEachRun
		}
		if hasDelivery {
			t.Delivery = delivery
		}
		if tier != nil {
			t.Tier = *tier
		}
		if t.PageID != "" {
			t.Push = PushAsked
			t.Inbox = InboxOff
			t.Report = false
			t.Facts = false
			t.TodoID = ""
			t.SessionID = ""
			if pageTarget != nil && pageTarget.Status == db.AssistantPageDraft {
				t.Enabled = false // held until the owner taps Keep on the draft's preview card
			}
		}
		if t.PromptSelections {
			// Only a pause may have changed. Preserve the saved run settings,
			// including an elapsed end time.
			DisabledTransition(base, &t, applyNow)
		} else {
			if err := bindScheduleTodo(&t, todoLink{id: a.TodoID}); err != nil {
				return Task{}, err
			}
			applyEnd, applyHasUntil, applyClearUntil, untilErr := untilIn(a.Until, applyNow, loc)
			if untilErr != nil {
				return Task{}, untilErr
			}
			applyUntil(&t, applyEnd, applyHasUntil, applyClearUntil)
			dropStaleUntil(&t, applyHasUntil, applyNow)
			isolateScheduledConversation(&t, mayBeMain)
			if err := s.checkTaskSourceRestore(applyCtx, base, t); err != nil {
				return Task{}, err
			}
			if err := CheckTask(&t, applyNow); err != nil {
				if errors.Is(err, errPageRoutineTooOften) {
					return Task{}, errors.New("too_often: a dashboard routine runs at most once an hour (at least 60 minutes between runs)")
				}
				return Task{}, err
			}
			Rearm(base, &t, applyNow)
		}
		return t, nil
	}

	// Prepare and validate the candidate task before showing any confirmation card
	// so invalid arguments, missing IDs, or owner-only restrictions fail immediately.
	mayBeMain := s.mayBeMainNow(ctx)
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		return "", err
	}
	var old, candidate Task
	hasOld := false
	newID := ""
	if a.ID != "" {
		i := sc.IndexLocked(a.ID)
		if i < 0 || s.host.CrossSpaceDenied(ctx, space, sc.Tasks[i].Space) {
			sc.Mu.Unlock()
			return "", fmt.Errorf("no task %q (list_followups lists them)", a.ID)
		}
		old = sc.Tasks[i]
		hasOld = true
		unchangedRunIf = runIf != nil && sameRoutineCheck(old.RunIf, runIf)
		if a.PageID != nil && strings.TrimSpace(*a.PageID) != old.PageID {
			sc.Mu.Unlock()
			return "", errors.New("page_id: a routine's page_id cannot be changed")
		}
		if old.PageID != "" && pageTarget == nil {
			sc.Mu.Unlock()
			return "", errors.New("page_id: retry updating this dashboard routine")
		}
		if requiresOwner(old) {
			sc.Mu.Unlock()
			return "", ErrTaskSelectionsOwner
		}
		candidate, err = applyRoutineArgs(ctx, old, false, now, mayBeMain)
		sc.Mu.Unlock()
		if err != nil {
			return "", err
		}
	} else {
		newID = "rt_" + randomHex(4)
		base := Task{ID: newID, Repeat: RepeatDaily, Enabled: true, Space: space, CreatedBy: "assistant", Internal: s.host.IsInternalScheduleCaller(ctx, machine, self), CreatedAt: now.UTC()}
		if pageTarget != nil {
			base.PageID = pageTarget.ID
		}
		candidate, err = applyRoutineArgs(ctx, base, true, now, mayBeMain)
		sc.Mu.Unlock()
		if err != nil {
			return "", err
		}
	}
	if nonEmpty(tier) {
		if _, err := s.ResolveTaskTier(ctx, *tier, s.TaskMachine(ctx, candidate), true); err != nil {
			return "", err
		}
	}
	if hasOld && old.Space != space {
		if err := s.host.ConfirmOutboundOrErr(ctx, machine, self, "", "", "schedule_routine", strings.TrimSpace(a.Title+"\n"+a.Prompt), "update routine "+textfmt.FirstNonEmpty(title, old.Title, old.ID), args, "the routine was not changed"); err != nil {
			return "", err
		}
	}

	commitRoutine := func(applyCtx context.Context, checkStale bool) (string, error) {
		applyNow := time.Now()
		applyMayBeMain := s.mayBeMainNow(applyCtx)
		curPageTarget := pageTarget
		if checkStale && curPageTarget != nil && curPageTarget.Status != db.AssistantPageDraft {
			freshPage, perr := pageSt.AssistantPage(applyCtx, curPageTarget.ID)
			if perr != nil || freshPage.Status != curPageTarget.Status || (!hasOld && freshPage.RoutineID != "") || (hasOld && freshPage.RoutineID != a.ID) {
				return "", approvalops.ErrStale
			}
			curPageTarget = freshPage
		}
		sc, lockErr := s.LockedSchedule(applyCtx)
		if lockErr != nil {
			if checkStale {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, lockErr)
			}
			return "", lockErr
		}
		var t, prev Task
		i := -1
		if a.ID != "" {
			if i = sc.IndexLocked(a.ID); i < 0 || s.host.CrossSpaceDenied(ctx, space, sc.Tasks[i].Space) {
				sc.Mu.Unlock()
				if checkStale {
					return "", approvalops.ErrStale
				}
				return "", fmt.Errorf("no task %q (list_followups lists them)", a.ID)
			}
			prev = sc.Tasks[i]
			if checkStale && !sameTaskDefinition(prev, old) {
				sc.Mu.Unlock()
				return "", approvalops.ErrStale
			}
			if a.PageID != nil && strings.TrimSpace(*a.PageID) != prev.PageID {
				sc.Mu.Unlock()
				return "", errors.New("page_id: a routine's page_id cannot be changed")
			}
			if prev.PageID != "" && curPageTarget == nil {
				sc.Mu.Unlock()
				return "", errors.New("page_id: retry updating this dashboard routine")
			}
			if requiresOwner(prev) {
				sc.Mu.Unlock()
				if checkStale {
					return "", approvalops.ErrStale
				}
				return "", ErrTaskSelectionsOwner
			}
			if unchangedRunIf && !sameRoutineCheck(prev.RunIf, runIf) {
				sc.Mu.Unlock()
				if checkStale {
					return "", approvalops.ErrStale
				}
				return "", errors.New("run_if changed while the routine was being updated; retry the update")
			}
			var applyErr error
			t, applyErr = applyRoutineArgs(applyCtx, prev, false, applyNow, applyMayBeMain)
			if applyErr != nil {
				sc.Mu.Unlock()
				if checkStale {
					return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, applyErr)
				}
				return "", applyErr
			}
		} else {
			base := Task{ID: newID, Repeat: RepeatDaily, Enabled: true, Space: space, CreatedBy: "assistant", CreatedAt: applyNow.UTC()}
			if curPageTarget != nil {
				base.PageID = curPageTarget.ID
			}
			var applyErr error
			t, applyErr = applyRoutineArgs(applyCtx, base, true, applyNow, applyMayBeMain)
			if applyErr != nil {
				sc.Mu.Unlock()
				if checkStale {
					return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, applyErr)
				}
				return "", applyErr
			}
		}
		tasks := slices.Clone(sc.Tasks)
		if i < 0 {
			tasks = append(tasks, t)
		} else {
			tasks[i] = t
		}
		var saveErr error
		if nonEmpty(tier) {
			sc.Mu.Unlock()
			var before *Task
			if i >= 0 {
				before = &prev
			}
			saveErr = s.saveToolTier(applyCtx, before, t)
		} else {
			saveErr = s.SaveLocked(sc, tasks)
			sc.Mu.Unlock()
		}
		if saveErr != nil {
			if checkStale {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, saveErr)
			}
			return "", saveErr
		}
		if !nonEmpty(tier) {
			saveErr = s.SetTaskModel(applyCtx, t.ID, a.Launcher, a.Model, a.Effort)
		}
		if saveErr != nil {
			if i < 0 && !errors.Is(saveErr, ErrTaskSelectionsOwner) {
				_, _ = s.DeleteTask(context.WithoutCancel(applyCtx), t.ID) // a task that cannot run with what was asked is not left behind
			}
			if checkStale {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, saveErr)
			}
			return "", saveErr
		}
		if curPageTarget != nil {
			if i < 0 {
				bound, _, berr := pageSt.BindAssistantPageRoutine(applyCtx, curPageTarget.ID, t.ID, applyNow)
				if berr != nil {
					_, _ = s.DeleteTask(context.WithoutCancel(applyCtx), t.ID)
					var already *db.AssistantPageRoutineBoundError
					if errors.As(berr, &already) {
						return "", fmt.Errorf("page_has_routine: page %s already has routine %s; pass id=%q to edit it instead",
							curPageTarget.ID, already.RoutineID, already.RoutineID)
					}
					return "", s.host.PageWriteError(berr)
				}
				curPageTarget = bound
				if bound.Status == db.AssistantPageDraft {
					if full, err := pageSt.AssistantPage(applyCtx, bound.ID); err == nil {
						s.host.RedrawPageOffer(applyCtx, full, nil)
					}
				} else {
					if _, gerr := pageSt.GrantAssistantPageData(applyCtx, db.AssistantPageGrantRow{
						PageID:      bound.ID,
						GranteeKind: db.AssistantPageGrantRoutine,
						GranteeRef:  t.ID,
						Rights:      db.AssistantPageRightData,
						GrantedBy:   pageGranter,
						CreatedAt:   applyNow,
					}); gerr != nil {
						_, _ = pageSt.UnbindAssistantPageByRoutine(context.WithoutCancel(applyCtx), t.ID, applyNow)
						_, _ = s.DeleteTask(context.WithoutCancel(applyCtx), t.ID)
						return "", gerr
					}
					if !t.Enabled && (a.Enabled == nil || *a.Enabled) {
						s.host.ArmPageRoutine(applyCtx, bound.ID, t.ID, applyNow)
						t.Enabled = true
					}
					s.host.PageContentChanged(bound.ID)
				}
			} else if curPageTarget.Status == db.AssistantPageDraft {
				s.host.RedrawPageOffer(applyCtx, curPageTarget, nil)
			} else {
				s.host.PageContentChanged(curPageTarget.ID)
			}
		}
		s.BroadcastSchedule()
		state := "off"
		if curPageTarget != nil && curPageTarget.Status == db.AssistantPageDraft {
			state = "held until the owner taps Keep"
		} else if next := t.Next(time.Now(), loc); !next.IsZero() {
			state = "next run " + next.In(loc).Format("01-02 15:04 Mon") + " (" + Until(next) + ")"
		}
		rule := RuleText(t, loc)
		if t.Repeat == RepeatCron && (t.Enabled || t.PageID != "") {
			if r, err := ParseCron(t.Cron); err == nil {
				rule = cronReply(r, loc, time.Now()) // its next runs, to check against what was asked
			}
		}
		return fmt.Sprintf("Saved %s「%s」: %s, %s; %s. The user sees and edits it in the app (Persona › 定时任务).",
			t.ID, t.Label(), rule, state, pushText(t)) + stopsAt(t, loc), nil
	}

	isDraftPage := pageTarget != nil && pageTarget.Status == db.AssistantPageDraft
	isNoOpEdit := hasOld && sameTaskDefinition(old, candidate) && !hasTaskModel(a.Launcher, a.Model, a.Effort)
	touchesRecurring := !hasOld || old.Repeat != RepeatOnce || candidate.Repeat != RepeatOnce
	needsConsent := touchesRecurring && !isPurePause && !isDraftPage && !isNoOpEdit

	if !needsConsent {
		if runIf != nil && !unchangedRunIf {
			approved, err := s.ApproveRoutineCheck(ctx, machine, self, runIf)
			if err != nil {
				return "", err
			}
			if !approved {
				return "The owner did not approve the pre-run command. The routine was not changed.", nil
			}
		}
		return commitRoutine(ctx, false)
	}

	action := recurringConsentCreate
	var prevCopy *Task
	var targetTitle string
	if hasOld {
		action = recurringConsentEdit
		c := old
		prevCopy = &c
		targetTitle = old.Label()
	}
	var newRunIf *RoutineCheck
	if runIf != nil && !unchangedRunIf {
		newRunIf = runIf
	}
	consentReq := recurringConsentRequest{
		ToolName:      "schedule_routine",
		MachineID:     machine,
		SessionID:     self,
		UserRequested: a.UserRequested,
		Action:        action,
		TargetID:      a.ID,
		TargetTitle:   targetTitle,
		Candidate:     candidate,
		Previous:      prevCopy,
		NewRunIf:      newRunIf,
	}
	if s.ownerExplicitlyRequestedRecurring(ctx, consentReq) {
		if newRunIf != nil {
			approved, err := s.ApproveRoutineCheck(ctx, machine, self, runIf)
			if err != nil {
				return "", err
			}
			if !approved {
				return "The owner did not approve the pre-run command. The routine was not changed.", nil
			}
		}
		return commitRoutine(ctx, false)
	}
	return s.confirmRecurringTask(ctx, consentReq, func(applyCtx context.Context, _ proto.Resolution) (string, error) {
		return commitRoutine(applyCtx, true)
	})
}

var launcherName = lazyre.New(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// pageRoutineMinMinutes is the minimum gap between two runs of a dashboard-bound routine (at most hourly).
const pageRoutineMinMinutes = 60

// What checkTask says of a dashboard-bound routine (docs/assistant/dashboards.md "The routine: schedule_routine.page_id").
var (
	errPageRoutineTooOften    = i18n.Err("assistant-page-routine.too_often")
	errPageRoutineOptions     = i18n.Err("assistant-page-routine.page_options_fixed")
	errPageRoutinePageIDFixed = i18n.Err("assistant-page-routine.page_id_fixed")
)

// CheckTask validates what the app or a tool set and tidies it (weekdays sorted, every day = none); the messages
// are for the app.
func CheckTask(t *Task, now time.Time) error {
	t.Title, t.Prompt = strings.TrimSpace(t.Title), strings.TrimSpace(t.Prompt)
	if t.Prompt == "" {
		return i18n.Err("assistant-schedule.prompt_empty")
	}
	if t.Repeat != RepeatCron {
		t.Cron = ""
	}
	if t.Repeat != RepeatOnce {
		t.WakeOn = nil // only a one-off waits for a reply (schedule_wake_on.go)
	}
	switch t.Repeat {
	case RepeatDaily:
		if !Hhmm.MatchString(t.Time) {
			return i18n.Err("assistant-schedule.time_format", i18n.Args{"time": strconv.Quote(t.Time)})
		}
		if t.Title == "" {
			return i18n.Err("assistant-schedule.daily_title")
		}
		var days []int
		for _, d := range t.Weekdays {
			if d < 1 || d > 7 {
				return fmt.Errorf("weekday %d: use 1 = Monday … 7 = Sunday", d)
			}
			if !slices.Contains(days, d) {
				days = append(days, d)
			}
		}
		sort.Ints(days)
		if len(days) == 7 {
			days = nil
		}
		t.Weekdays, t.At, t.EveryMinutes = days, time.Time{}, 0
	case RepeatInterval:
		if t.PageID != "" && t.EveryMinutes < pageRoutineMinMinutes {
			return errPageRoutineTooOften
		}
		if t.EveryMinutes < minEvery || t.EveryMinutes > MaxEvery {
			return i18n.Err("assistant-schedule.interval_range", i18n.Args{"min": minEvery})
		}
		if t.At.IsZero() {
			t.At = now.Add(time.Duration(t.EveryMinutes) * time.Minute)
		}
		t.Time, t.Weekdays = "", nil
	case RepeatOnce:
		if t.PageID != "" {
			return errPageRoutineOptions
		}
		if t.At.IsZero() {
			return i18n.Err("assistant-schedule.pick_time")
		}
		if t.Enabled && t.At.Before(now.Add(-time.Minute)) {
			return i18n.Err("assistant-schedule.time_passed")
		}
		t.Time, t.Weekdays, t.EveryMinutes = "", nil, 0
	case RepeatCron:
		r, err := ParseCron(t.Cron)
		if err != nil {
			if t.PageID != "" && isCronOftenError(err) {
				return errPageRoutineTooOften
			}
			return err
		}
		if t.PageID != "" && r.Gap() < pageRoutineMinMinutes {
			return errPageRoutineTooOften
		}
		t.Cron, t.Time, t.Weekdays, t.At, t.EveryMinutes = r.Expr(), "", nil, time.Time{}, 0
	default:
		return fmt.Errorf("unknown repeat %q (once / daily / interval / cron)", t.Repeat)
	}
	if err := checkPush(t.Push); err != nil {
		return err
	}
	if err := checkInbox(t.Inbox); err != nil {
		return err
	}
	if t.PageID != "" && (t.Push != PushAsked || t.Inbox != InboxOff || t.Report || t.Facts || t.TodoID != "" || t.SessionID != "") {
		return errPageRoutineOptions
	}
	if err := checkStallPolicy(t.StallPolicy); err != nil {
		return err
	}
	if t.Launcher != "" && !launcherName.MatchString(t.Launcher) {
		return i18n.Err("assistant-schedule.bad_launcher", i18n.Args{"launcher": strconv.Quote(t.Launcher)})
	}
	if t.PermissionMode != "" && !slices.Contains(proto.PermissionModes, t.PermissionMode) {
		return i18n.Err("assistant-schedule.bad_permission_mode", i18n.Args{"mode": strconv.Quote(t.PermissionMode)})
	}
	// A codex task takes its launcher's own effort list (ultra included, #6181); everything else keeps Claude Code's.
	efforts := proto.EffortLevels
	if t.Launcher == "codex" {
		efforts = proto.CodexEffortLevels
	}
	if t.Effort != "" && !slices.Contains(efforts, t.Effort) {
		return i18n.Err("assistant-schedule.bad_effort", i18n.Args{"effort": strconv.Quote(t.Effort)})
	}
	return checkUntil(t, now)
}

func isCronOftenError(err error) bool {
	var msg *i18n.Message
	return errors.As(err, &msg) && msg.Key == "assistant-schedule.cron_often"
}

func writeTaskCheckError(w http.ResponseWriter, err error) {
	if errors.Is(err, errPageRoutineTooOften) {
		apierr.WriteCode(w, http.StatusBadRequest, "too_often", err)
		return
	}
	apierr.Write(w, http.StatusBadRequest, err)
}

// checkUntil is the end-time rule. A one-off drops it. An enabled daily or interval task cannot be saved
// with an end time more than a minute ago (the same grace as a one-off's at). A disabled task may keep a past one.
func checkUntil(t *Task, now time.Time) error {
	if t.Repeat == RepeatOnce {
		t.Until = time.Time{}
		return nil
	}
	if t.Until.IsZero() {
		return nil
	}
	t.Until = t.Until.UTC()
	if t.Enabled && t.Until.Before(now.Add(-time.Minute)) {
		return i18n.Err("assistant-schedule.until_passed")
	}
	return nil
}

// dropStaleUntil forgets an end time that has already passed when this save did not mention it. The list switch and a
// client that does not know the field omit until; keeping a past one would make turning the task back on fail.
// An explicit past end time is still refused by checkUntil.
func dropStaleUntil(t *Task, sent bool, now time.Time) {
	if sent || !t.Enabled || t.Repeat == RepeatOnce || t.Until.IsZero() {
		return
	}
	if t.Until.Before(now.Add(-time.Minute)) {
		t.Until = time.Time{}
	}
}

func weekdayText(ds []int) string {
	if len(ds) == 0 || len(ds) == 7 {
		return "每天"
	}
	if len(ds) == 5 && !slices.Contains(ds, 6) && !slices.Contains(ds, 7) {
		return "工作日"
	}
	names := []string{"", "一", "二", "三", "四", "五", "六", "日"}
	var b strings.Builder
	b.WriteString("周")
	for _, d := range ds {
		if d >= 1 && d <= 7 {
			b.WriteString(names[d])
		}
	}
	return b.String()
}

// ScheduleLoop starts due tasks. It sleeps until the next one is due (at most scheduleIdle, so a time zone change is
// picked up) and wakes early when the list changes; the old 20-second poll ran follow-ups up to 20 seconds late
// (measured: 21 s on 2026-10-30).
func (c *Component) ScheduleLoop(ctx context.Context) {
	wake := c.sched.wakeup()
	cleanedOrphans := false
	for {
		now := time.Now()
		wait := scheduleIdle
		// A mesh member's tasks wait while the center runs the group's (docs/server/mesh.md). Nothing here moves a past
		// one-off or interval task on, so its time stays past: a member only checks again at the idle wake-up (or
		// when the list changes), not every 50 ms.
		if !c.host.Hello(ctx).Assistant.Standby {
			if !cleanedOrphans {
				cleanedOrphans = true
				cctx, ccancel := context.WithTimeout(ctx, 15*time.Second)
				c.host.CleanOrphanPageRoutines(cctx)
				ccancel()
			}
			if !c.delayedRestoredDone.Load() && !c.RestoreDelayedWaits(ctx) {
				wait = time.Second
			} else {
				c.RunDue(ctx, now)
				if next := c.NextDue(ctx, now); !next.IsZero() && next.Sub(now) < wait {
					wait = max(next.Sub(now), 50*time.Millisecond)
					if !next.After(now) {
						wait = time.Second // runDue moves a due task on; one still past could not run (its list was not read): retry, not spin
					}
				}
			}
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-wake:
			t.Stop()
		case <-t.C:
		}
	}
}

const scheduleIdle = 30 * time.Second

func (sc *Schedule) wakeup() chan struct{} {
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if sc.wake == nil {
		sc.wake = make(chan struct{}, 1)
	}
	return sc.wake
}

// NextDue is the earliest moment an enabled task is due; zero when nothing is scheduled.
func (c *Component) NextDue(ctx context.Context, now time.Time) time.Time {
	loc := c.host.Location(ctx)
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return time.Time{} // read again on the next idle wake-up
	}
	defer sc.Mu.Unlock()
	var next time.Time
	for _, t := range sc.Tasks {
		n := t.Next(now, loc)
		n = schedulebackoff.ClampNext(t.Enabled, n, t.FailureBackoffUntil, now)
		if until, ok := sc.held[t.ID]; ok && until.After(now) {
			n = until // held for the owner (runDue): looked at again when the hold ends
		}
		if t.skipMatches(loc) && (n.IsZero() || t.SkipNextAt.Before(n)) {
			n = t.SkipNextAt // consume even if the conversation is held; retry if the durable write failed
		}
		if !n.IsZero() && (next.IsZero() || n.Before(next)) {
			next = n
		}
	}
	return next
}

// dailyCatchUp is how late a daily task still runs (the hub was down at its time); later it is skipped and recorded.
const dailyCatchUp = 30 * time.Minute

type dueTask struct {
	t   Task
	due time.Time
}

func (c *Component) RunDue(ctx context.Context, now time.Time) {
	if c.host.IsStopping() {
		return
	}
	loc := c.host.Location(ctx)
	present := c.host.OwnersPresent(now) // read before schedule.mu
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return // this turn is skipped: a task run now could not be marked as run
	}
	// A run that goes into a conversation the owner is talking in waits (relay_presence.go runHold): it stays due,
	// nothing of it is consumed or recorded, and nextDue looks again when the hold ends.
	held := map[string]time.Time{}
	waits := func(t *Task, due time.Time) bool {
		h := c.host.RunHold(present, *t, due, now)
		if h > 0 {
			held[t.ID] = now.Add(h)
		}
		return h > 0
	}
	var due []dueTask
	var skipped, ownerSkips []ScheduleRun
	changed := false
	tasks := slices.Clone(sc.Tasks)
	for i := range tasks {
		t := &tasks[i]
		if !t.SkipNextAt.IsZero() {
			switch {
			case !t.skipMatches(loc):
				t.clearSkip()
				changed = true
			case !t.SkipNextAt.After(now):
				ownerSkips = append(ownerSkips, t.ConsumeOwnerSkip(c.host.Lang(ctx)))
				changed = true
			}
		}
		if !t.Enabled {
			continue
		}
		if t.ContinuesSource() && c.host.DirectionClearInProgress(ctx, t.MachineID, t.SessionID) {
			held[t.ID] = now.Add(scheduleIdle)
			continue
		}
		// A source conversation already running a turn (or starting one) holds the due task without consuming
		// Enabled or advancing At; SessionsUpdated wakes this loop the moment the session goes idle.
		if c.runDueBusyHold(ctx, t, now, held) {
			continue
		}
		// End time reached: turn it off and record a skip. Do not run, and do not move At.
		if t.Repeat != RepeatOnce && !t.Until.IsZero() && !now.Before(t.Until) {
			reason := i18n.T(c.host.Lang(ctx), "assistant-schedule.until")
			t.Enabled = false
			t.DisabledAt = now.UTC()
			t.Started(now)
			t.ended(RunSkipped, reason, now)
			skipped = append(skipped, ScheduleRun{Kind: t.Kind(), RefID: t.ID, Title: t.Label(), Due: t.Until.UTC(), At: now.UTC(),
				Status: RunSkipped, Error: reason, Ended: true, Of: now.UTC()})
			changed = true
			continue
		}
		if schedulebackoff.Active(t.FailureBackoffUntil, now) {
			continue
		} // deterministic config/auth backoff; manual Run-now bypasses
		switch t.Repeat {
		case RepeatDaily, RepeatCron:
			lookback := 24 * time.Hour
			var nextFn func(time.Time) time.Time
			if t.Repeat == RepeatDaily {
				nextFn = func(after time.Time) time.Time {
					return schedulebackoff.NextDailyRun(t.Time, t.Weekdays, after, loc)
				}
			} else {
				rule, err := ParseCron(t.Cron)
				if err != nil {
					continue // checkTask refuses it; one stored before a stricter check never runs
				}
				lookback = 36 * time.Hour
				nextFn = func(after time.Time) time.Time { return rule.Next(after, loc) }
			}
			last := t.LastRun
			switch {
			case last.IsZero():
				last = now.Add(-2 * time.Minute) // never ran: only the last couple of minutes (#664)
			case now.Sub(last) > 36*time.Hour:
				last = now.Add(-lookback) // hub was down or skips days (#3397)
			}
			if t.ArmedAt.After(last) {
				last = t.ArmedAt // switched on or retimed since: a run due before that was not missed (#3816)
			}
			next := nextFn(last)
			if next.IsZero() || next.After(now) || (!t.LastRun.IsZero() && waits(t, next)) {
				continue
			}
			if t.Repeat == RepeatCron {
				// Times missed while the hub was down count once, as the latest of them.
				for n := nextFn(next); !n.IsZero() && !n.After(now); n = nextFn(n) {
					next = n
				}
			}
			t.Started(now) // saved before it starts: a restart in between loses the run rather than repeating it
			changed = true
			if now.Sub(next) < dailyCatchUp {
				due = append(due, dueTask{*t, next})
			} else { // missed by a long hub outage: skip rather than send a stale briefing
				t.ended(RunSkipped, i18n.T(c.host.Lang(ctx), "assistant-schedule.missed"), now)
				skipped = append(skipped, ScheduleRun{Kind: t.Kind(), RefID: t.ID, Title: t.Label(), Due: next.UTC(), At: now.UTC(),
					Status: RunSkipped, Error: t.LastError, Of: now.UTC()})
			}
		case RepeatOnce:
			if t.At.After(now) || waits(t, t.At) {
				continue
			}
			due = append(due, dueTask{*t, t.At})
			t.Started(now)
			t.Enabled, changed = false, true
		case RepeatInterval:
			if t.At.After(now) || waits(t, t.At) {
				continue
			}
			due = append(due, dueTask{*t, t.At})
			t.Started(now)
			changed = true
			if t.At = t.At.Add(time.Duration(t.EveryMinutes) * time.Minute); !t.At.After(now) {
				t.At = now.Add(time.Duration(t.EveryMinutes) * time.Minute).UTC() // missed several: once now, then on from here
			}
		}
	}
	sc.held = held
	// A one-off that ran a day ago is only history now.
	kept := tasks[:0:0]
	for _, t := range tasks {
		if t.Done() && now.Sub(t.LastRun) > doneKeep && c.host.KeepWorkoutReceipt(ctx, t) == nil {
			changed = true
			continue
		}
		kept = append(kept, t)
	}
	var pendingDispatches []DelayedWait
	if changed && len(due) > 0 && c.host.Store() != nil {
		readyAt := c.scheduleNow().UTC()
		pendingDispatches = make([]DelayedWait, len(due))
		for i, d := range due {
			pendingDispatches[i] = NewScheduledDispatchWait(d.t, d.due, now, readyAt)
		}
		if err := c.PersistScheduledDispatches(ctx, pendingDispatches); err != nil {
			c.host.Logf("persist pending scheduled dispatches: %v", err)
			sc.Mu.Unlock()
			return // none of this batch was consumed: leave it due for the next turn
		}
	}
	if changed {
		if err := c.SaveScheduleLocked(sc, kept, ownerSkips); err != nil {
			if len(pendingDispatches) > 0 {
				if cerr := c.cancelUnclaimedScheduledDispatches(context.Background(), pendingDispatches); cerr != nil {
					c.host.Logf("clean up uncommitted scheduled dispatches: %v", cerr)
				}
			}
			sc.Mu.Unlock()
			return // none of this batch was consumed: leave it due for the next turn
		}
	}
	sc.Mu.Unlock()
	if !changed {
		return
	}
	for _, r := range skipped {
		c.RecordRun(r)
	}
	if len(ownerSkips) > 0 {
		c.host.SnapshotOld()
	}
	c.BroadcastSchedule()
	for i, d := range due {
		sc.startInflight()
		if len(pendingDispatches) > 0 {
			w := pendingDispatches[i]
			go func() {
				defer sc.endInflight()
				c.runScheduledDispatch(ctx, w, d.t, false)
			}()
			continue
		}
		go func() {
			defer sc.endInflight()
			_, _ = c.RunTask(d.t, d.due, now, false, false)
		}()
	}
}

// RecordRun appends to the history, and sets the task's last status unless a newer run has started since this one
// (r.of before the task's LastRun): runs record when they end, and a slow one — an assistant that takes a minute to
// give up — must not overwrite the status of the run or skip that came after it (#556).
func (c *Component) RecordRun(r ScheduleRun) string {
	id, _ := c.recordRunResult(r)
	return id
}

// recordRunResult is recordRun with whether this run's own streak notice was handled. A caller that already told the
// user through the streak must not queue a second generic failure notice for the same run (#17289).
func (c *Component) recordRunResult(r ScheduleRun) (string, bool) {
	if r.TodoProgress != nil && (r.Status == RunSkipped || r.Status == RunFailed && r.SessionID == "") {
		r.TodoProgress = &ScheduleTodoAssessment{TodoID: r.TodoProgress.TodoID, State: "not_run", Reason: r.Error}
	}
	if r.ID == "" {
		r.ID = "run_" + randomHex(4)
	}
	sc, err := c.LockedSchedule(context.Background())
	if err != nil {
		c.host.Logf("schedule run %s %s not recorded: %v", r.Kind, r.RefID, err)
		return "", false
	}
	sc.Runs = append(sc.Runs, r)
	sc.Runs = trimRuns(sc.Runs, sc.Tasks)
	if i := sc.IndexLocked(r.RefID); i >= 0 && (r.Of.IsZero() || !sc.Tasks[i].LastRun.After(r.Of)) {
		t := &sc.Tasks[i]
		t.ended(r.Status, r.Error, r.Of)
		if r.SessionID != "" {
			t.LastSessionID = r.SessionID
		}
		// Learn the observed identity on a successful resume. Keep the last observation through an outage
		// and leave an in-flight "New chat next time" intact.
		if r.Conversation == "resumed" && r.Execution != nil && r.Execution.Fingerprint != "" &&
			r.SessionID == t.RunSessionID && r.MachineID == t.RunMachineID &&
			(t.RunExecution == nil || t.RunExecution.BindingFingerprint == "" || t.RunExecution.Fingerprint == "") {
			t.RunExecution = r.Execution
		}
	}
	streakTask, streakN, streak := StreakToldLocked(sc, len(sc.Runs)-1, false) // told once per streak (schedule_streak.go)
	r = sc.Runs[len(sc.Runs)-1]
	// Work already happened. Keep its outcome and the run ID even when either write fails, so the watcher
	// can still report the real result. Later writes retry the complete current lists under this lock.
	_ = c.SaveLocked(sc, sc.Tasks)
	if c.host.Store() != nil { // under the lock: two runs finishing together must not save their lists out of order
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := c.saveRunsLocked(ctx, sc); err != nil {
			c.host.Logf("save schedule runs: %v", err)
		}
		cancel()
	}
	sc.Mu.Unlock()
	c.host.SnapshotOld() // the routines' last outcomes in it changed
	c.BroadcastSchedule()
	handled := false
	if streak {
		handled = c.PushStreak(streakTask, streakN, r)
	}
	return r.ID, handled
}

// UpdateRun rewrites a recorded run's outcome (a run that was sent but whose turn ended in an API error) and the
// task's last status when this run is still the newest.
// updateRun returns whether it pushed the streak notice (#4658), which then stands for the run's own failure push;
// false when the notice was left out (a muted conversation, #4785), so that push still goes.
func (c *Component) UpdateRun(r ScheduleRun, status, errText string, suppressPush ...bool) bool {
	streak, _ := c.UpdateRunResult(r, status, errText, suppressPush...)
	return streak
}

// UpdateRunResult preserves updateRun's in-memory and notification behavior, while recovery can require proof that
// both schedule documents were persisted before it clears a durable unknown outcome.
func (c *Component) UpdateRunResult(r ScheduleRun, status, errText string, suppressPush ...bool) (bool, error) {
	return c.UpdateRunResultMissing(r, status, errText, false, suppressPush...)
}

// UpdateRunResultMissing can append an unknown outcome when bounded history no longer holds the original run.
// Ordinary updateRun callers retain the old missing-run behavior.
func (c *Component) UpdateRunResultMissing(r ScheduleRun, status, errText string, allowMissing bool, suppressPush ...bool) (bool, error) {
	sc, err := c.LockedSchedule(context.Background())
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(sc.Runs, func(x ScheduleRun) bool { return x.ID == r.ID })
	if i < 0 {
		if !allowMissing {
			sc.Mu.Unlock()
			return false, errors.New("schedule run not found")
		}
		r.Status, r.Error = status, errText
		sc.Runs = append(sc.Runs, r)
		sc.Runs = trimRuns(sc.Runs, sc.Tasks)
		i = len(sc.Runs) - 1
	}
	wasOK := sc.Runs[i].Status == RunOK
	sc.Runs[i].Status, sc.Runs[i].Error = status, errText
	if r.DeliveryUnknown {
		sc.Runs[i].DeliveryUnknown = true
	}
	if r.Ended {
		sc.Runs[i].Ended = true
	}
	if j := sc.IndexLocked(r.RefID); j >= 0 && (r.Of.IsZero() || !sc.Tasks[j].LastRun.After(r.Of)) {
		sc.Tasks[j].ended(status, errText, r.Of)
		schedulebackoff.Apply(&sc.Tasks[j].DeterministicFails, &sc.Tasks[j].FailureBackoffUntil, status, r.backoffCode, time.Now())
	}
	streakTask, streakN, streak := StreakToldLocked(sc, i, wasOK) // a turn that ends in an error is a failed run too (schedule_streak.go)
	streakRun := sc.Runs[i]
	saveErr := c.SaveLocked(sc, sc.Tasks)
	if c.host.Store() != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := c.saveRunsLocked(ctx, sc); err != nil {
			c.host.Logf("save schedule runs: %v", err)
			if saveErr == nil {
				saveErr = err
			}
		}
		cancel()
	}
	sc.Mu.Unlock()
	c.host.SnapshotOld()
	c.BroadcastSchedule()
	return streak && !slices.Contains(suppressPush, true) && c.PushStreak(streakTask, streakN, streakRun), saveErr
}

// ErrTaskBusy: the task's last run is still going; this one is skipped (and recorded) rather than queued behind it.
var ErrTaskBusy = i18n.Err("assistant-schedule.busy_skipped")

// runTask sends the task's message into the conversation it came from (on that conversation's launcher, as the phone's
// messages are), else into its own conversation, else (none yet, or that one is gone, busy elsewhere, or on another
// launcher / machine) a new one that becomes its own; those two on Model configuration › Main chat (#1544), with the task's
// permission mode. due: when it was meant to run; now: when the scheduler noticed (a run that
// waited for the hub to come back is told how late it is); manual is "Run now" in the app.
//
// A repeating task whose own conversation is still on its last run (working, or waiting on the user) is skipped,
// not queued: two runs stacked in one conversation answer twice in a row, and the second one only sees the first
// half done. The skip is in the history like a missed one. A one-off still goes in (it would be lost otherwise).
func TaskMessageSource(t Task) *proto.MessageSource {
	kind := proto.SourcePatrol
	if t.Repeat == RepeatOnce {
		kind = proto.SourceFollowup
	}
	return &proto.MessageSource{Kind: kind, ConversationID: t.SessionID, Title: t.Label(), Push: t.Push, ScheduleRunID: t.promptRunID}
}

func (c *Component) RunTask(t Task, due, now time.Time, manual, retried bool) (proto.Session, error) {
	return c.runTaskTracked(t, due, now, manual, retried, nil)
}

func (c *Component) runTaskTracked(t Task, due, now time.Time, manual, retried bool, dispatch *scheduledDispatchTracker) (proto.Session, error) {
	if dispatch == nil {
		dispatch = &scheduledDispatchTracker{}
	}
	policy := taskExecutionPolicyOf(c.host.Hello(context.Background()))
	ctx := devicewire.WithTaskExecutionWait(devicewire.WithTaskExecutionEvidence(context.Background()))
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute+policy.wait)
	defer cancel()
	loc, kb := c.host.Location(ctx), c.host.KbReady(ctx)
	run := ScheduleRun{Kind: t.Kind(), RefID: t.ID, Title: t.Label(), Due: due.UTC(), At: time.Now().UTC(), Manual: manual, Status: RunOK,
		Retried: retried, Of: now.UTC()}
	if !c.sched.Begin(t.ID) { // the same task is being sent right now ("Run now" as it came due)
		if t.TodoID != "" && t.Repeat != RepeatOnce {
			run.TodoProgress = &ScheduleTodoAssessment{TodoID: t.TodoID, State: "pending"}
		}
		return proto.Session{}, c.SkipRun(run, ErrTaskBusy)
	}
	defer c.sched.End(t.ID)
	run.NoticeOrigin = failureNoticeOrigin{MachineID: t.MachineID, SessionID: t.SessionID}
	run.NoticeOriginSet = true
	t, model, err := c.taskRunSnapshot(ctx, t)
	run.Kind, run.Title = t.Kind(), t.Label()
	if t.TodoID != "" && t.Repeat != RepeatOnce {
		run.TodoProgress = &ScheduleTodoAssessment{TodoID: t.TodoID, State: "pending"}
	}
	if err != nil {
		// Task/model admission precedes normal fact preparation; its failure still needs this run's fixed facts.
		if t.Facts || t.Report {
			c.host.PrepareRoutineFacts(ctx, &t, time.Now(), nil)
		}
		return c.failTaskRun(ctx, t, run, err, false)
	}
	if t.PageID != "" {
		t.SessionID = ""
		t.Push = PushAsked
		t.Inbox = InboxOff
		t.Report = false
		t.Facts = false
		t.TodoID = ""
		header, skipErr := c.host.PreparePageRoutineRun(ctx, t)
		if skipErr != nil {
			run.ConditionSkipped = true
			return proto.Session{}, c.SkipRun(run, skipErr)
		}
		t.PageHeader = header
	}
	// A retry continues a run that was already admitted. A one-off follow-up must never be condition-skipped.
	hasRunIf := !manual && !retried && t.Repeat != RepeatOnce && t.RunIf != nil
	if hasRunIf {
		checkTask := t
		if checkTask.startsFresh() || (checkTask.SessionID != "" && !checkTask.PushesOnlyAsked() && c.quietConversation(ctx, checkTask.SessionID)) {
			checkTask.SessionID = ""
		}
		message, skip := c.checkRoutine(ctx, checkTask)
		if skip {
			run.Status, run.Error, run.ConditionSkipped = RunSkipped, message, true
			c.RecordRun(run)
			return proto.Session{}, nil
		}
		run.RunIfError = message
		// Refresh the paired task/model snapshot after run_if passes so model-config updates
		// (e.g. PATCH /api/v1/model-config/purposes/task.<id>) made by the pre-check apply to this run.
		refreshed, refreshedModel, err := c.taskRunSnapshot(ctx, t)
		if err != nil {
			if t.Facts || t.Report {
				c.host.PrepareRoutineFacts(ctx, &t, time.Now(), nil)
			}
			return c.failTaskRun(ctx, t, run, err, false)
		}
		pageHeader := t.PageHeader
		t, model = refreshed, refreshedModel
		run.Kind, run.Title = t.Kind(), t.Label()
		if t.PageID != "" {
			t.SessionID = ""
			t.Push = PushAsked
			t.Inbox = InboxOff
			t.Report = false
			t.Facts = false
			t.TodoID = ""
			t.PageHeader = pageHeader
		}
	}
	legacyExecution := policy.legacyFallback && t.SessionID == "" && t.Space == "" && t.StartGrant == nil &&
		t.ExecutionMachineID == "" && t.Cwd == "" && model.override == (assistantwire.ModelBinding{})
	fresh := t.startsFresh()
	if fresh {
		// Override the destination only for this dispatch. Keeping the origin on the saved task
		// lets the user restore same-chat runs without losing where the follow-up came from.
		t.SessionID = ""
	} else if t.SessionID != "" && !t.PushesOnlyAsked() && c.quietConversation(ctx, t.SessionID) {
		// Another task's quiet conversation (its finished turns go unpushed): this one wants its runs pushed, so it
		// runs in its own instead (#2396).
		c.host.Logf("task %s: %s is a quiet task's conversation; running in its own", t.ID, textfmt.Short(t.SessionID))
		t.SessionID = ""
	}
	if !manual && t.Repeat != RepeatOnce { // a one-off is never held back: skipped it would be lost (schedule_ready.go)
		if err := c.host.GateRun(ctx, t); err != nil { // not set up yet: skipped, nothing pushed (schedule_ready.go)
			c.host.Logf("task %s: the main conversation is not ready; skipped", t.ID)
			return proto.Session{}, c.SkipRun(run, err)
		}
	}
	var skipQuiet func() bool
	if !hasRunIf {
		skipQuiet = c.quietBriefingPreflight(ctx, t, run, loc)
	}
	if c.host.PrepareRoutineFacts(ctx, &t, time.Now(), skipQuiet) {
		return proto.Session{}, nil
	}
	if t.TodoID != "" && t.Repeat != RepeatOnce {
		before, _ := c.host.ScheduledTodoSnapshot(ctx, t, run)
		t.TodoBefore = &before
	}
	draftHandedOff := false
	startRun := func(m *assistantwire.Device) {
		draftHandedOff = true
		taskRunCompatibilityEvidence(ctx, &run)
		c.startScheduledRunTracked(run, t, m, dispatch)
	}
	if t.Repeat != RepeatOnce {
		// Refresh the note under the schedule lock after acquiring the send slot.
		if sc, err := c.LockedSchedule(ctx); err == nil {
			if i := sc.IndexLocked(t.ID); i >= 0 {
				t.StateNote = sc.Tasks[i].StateNote
			}
			sc.Mu.Unlock()
		}
		t.StateRunKey = c.OpenTaskStateDraft()
		defer func() {
			if !draftHandedOff {
				c.takeTaskStateDraft(t.StateRunKey)
			}
		}()
	}
	if kb {
		t.kbDir = c.host.Knowledge().Dir() // the hint names where the knowledge base is, not the default
	}
	t.WakeText = c.TaskWakeText(ctx, t) // what answered in the chat it waited on (schedule_wake_on.go)
	t, trainingDay := c.host.WorkoutPromptNow(ctx, t)
	if trainingDay != "" {
		if ref, ok := c.host.TrainingChat(ctx, trainingDay); ok {
			t.MachineID, t.SessionID = ref.MachineID, ref.SessionID
		}
	}
	if prefix, body := t.promptParts(); prefix != "" && strings.TrimSpace(body) == "" {
		// Identical titles and references can occur in consecutive runs in the same chat.
		run.ID = "run_" + randomHex(12)
		t.promptRunID = run.ID
	}
	isolateScheduledConversation(&t, c.mayBeMainNow(ctx))
	c.host.RetargetFormerMainTask(ctx, &t, &run)
	// Told it may end as nothing to report only where that can hold: not a briefing or a dashboard routine, and not in
	// the main conversation (nor one that may be it). Its own or a new conversation never is; the tool checks again.
	t.QuietOK = t.mayEndQuiet() && (t.SessionID == "" || !c.MayBeMain(ctx, t.SessionID))
	// A schedule the owner let start some kinds by itself runs each round in a new conversation of its own whose
	// context leaves out the live snapshot (schedule_grant.go cleanRound): only such a round may use the grant. Not a
	// retry: it goes on in the round's conversation, which has its earlier work, and its plans ask.
	clean := t.SessionID == "" && !retried && t.GrantEligible() && t.LiveGrant(t.RunGrantBasis) != nil
	if t.SessionID != "" {
		sourceCwd, sourceOK := c.TaskSourceCwd(ctx, t)
		if m, ok := c.host.Device(ctx, t.MachineID); ok && m.Online && sourceOK {
			// A follow-up the assistant scheduled for itself is a turn of that conversation: it keeps the
			// conversation's launcher like a message from the phone does. On the task's category launcher (Agents
			// then) it moved the main conversation onto another one (plain claude, not logged in there) for good (#1518).
			params, err := c.taskSourceParams(ctx, t, c.host.DirectionTaskPrompt(ctx, t, due, now, loc, manual, kb), sourceCwd, c.host.Lang(ctx))
			if err == nil {
				params["once_id"] = scheduledDispatchOnceID(dispatch, t, due, now)
				if err := c.host.ValidateTaskSelections(ctx, t.MachineID, t.SessionID, params, t.PromptSelections); err != nil {
					return c.failTaskRun(ctx, t, run, err, false)
				}
			}
			unsent := err != nil // model preparation has not sent the task's message
			if err == nil {
				c.NoteRound(m.ID, t.SessionID, t.ID, t.RunGrantBasis, time.Now()) // before it is sent: its turn may plan at once (schedule_grant.go)
				c.host.ClearConversationOriginDevice(t.SessionID)
				before, beforeOK := c.lastItemID(ctx, t.MachineID, t.SessionID)
				dispatch.baseline = scheduledrun.NewBaseline(before, beforeOK)
				if err = c.host.Call(ctx, m.ID, assistantwire.DeviceAssistantSend, params, nil); err != nil {
					c.EndRound(m.ID, t.SessionID, t.ID)
				}
				// Offline/no-device and capability-gate errors are pre-dispatch; gone is a resume-only preflight refusal.
				// A lost RPC answer or closed link says nothing about whether the turn already started.
				unsent = TaskSourceDefinitelyUnsent(err, t.SessionID)
				if err != nil && !manual && dispatch.busyDeferrable && scheduledrun.IsBusyRefusal(err) {
					// Confirmed undelivered busy/retirement refusal (including a legacy node's bare sentinel):
					// release the durable dispatch claim and defer with backoff instead of failing the follow-up.
					dispatch.markBusy(err, m.ID, t.SessionID)
					return proto.Session{}, errScheduledBusyDeferred
				}
			}
			if err == nil {
				run.MachineID, run.SessionID = t.MachineID, t.SessionID
				run.Conversation = "source"
				run.Execution = c.sourceTaskExecution(ctx, t, params)
				c.host.ScheduledWake(t.SessionID, time.Now()) // a new chain of messages between conversations (#10099)
				c.host.Logf("task %s ran %s after its time", t.ID, lateness(due, time.Now()))
				startRun(&m)
				return proto.Session{MachineID: t.MachineID, SessionID: t.SessionID}, nil
			}
			if !unsent {
				return c.failSourceTaskRun(ctx, t, run, err)
			}
			c.host.Logf("task %s into %s refused before delivery: %v; using its own conversation", t.ID, t.SessionID, err)
		}
		run.ConversationReason = "source_unavailable"
	}
	machine := c.TaskMachine(ctx, t)
	binding := model.effective
	if machine != "" && machine == c.host.SettingsMachineID(ctx) && t.SessionID == "" && t.Tier == "" && model.override == (assistantwire.ModelBinding{}) {
		// Recover only an inherited launcher at dispatch, not when reading settings or continuing a source chat.
		resolved, err := c.recoverTaskLauncher(ctx, machine, binding)
		if err != nil {
			return c.failTaskRun(ctx, t, run, err, false)
		}
		if resolved.Provider != binding.Provider {
			// A substitute is temporary and must not use the grant or legacy compatibility of the usual route.
			clean, legacyExecution, t.RunGrantBasis = false, false, ""
		}
		binding = resolved
	}
	ex, err := c.taskExecutionOn(ctx, t, machine, true, binding)
	run.Execution = &ex
	if err != nil {
		return c.failTaskRun(ctx, t, run, err, false)
	}
	c.host.Logf("task %s resolved execution: retried=%t launcher=%q model=%q effort=%q task_model=%t task_effort=%t", t.ID, retried,
		ex.Launcher, ex.Model, ex.Effort, model.override.Model != "", model.override.Effort != "")
	here, launcher := ex.MachineID, ex.Launcher
	ex.LegacyCompatible = legacyExecution && !proto.IsExternalLauncher(launcher)
	t.PermissionMode = ex.PermissionMode
	run.Conversation = "new"
	// With default directories, prepare once per run so the canonical node directory is part of compatibility.
	if t.Cwd == "" {
		ex.Cwd, err = c.host.PrepareSpace(ctx, here, t.Space)
		if err != nil {
			return c.failTaskRun(ctx, t, run, err, false)
		}
		ex.Cwd = c.resolvedTaskCwd(ctx, here, ex.Cwd)
	}
	run.Execution = &ex
	if clean && c.host.Models().LauncherAgent(ctx, here, launcher) != "claude" {
		clean = false // only Claude Code starts a conversation under the id the hub picks: another keeps its own
	}
	if t.RunSessionID != "" {
		m, ok := c.host.Device(ctx, t.RunMachineID)
		switch {
		case c.taskConversationChanged(t, ex, model.override, &run):
		case t.RunLauncher != launcher:
			run.ConversationReason = "execution_changed"
			c.host.Logf("task %s: launcher %s → %s, its conversation %s can't go on; starting a new one", t.ID, t.RunLauncher, launcher, textfmt.Short(t.RunSessionID))
		case (t.PushesOnlyAsked() || t.Repeat != RepeatOnce) && c.MayBeMain(ctx, t.RunSessionID):
			c.host.Logf("task %s: its conversation %s is (or may be) the main one, which is never quiet; starting a new one", t.ID, textfmt.Short(t.RunSessionID))
		case t.RunMachineID != here || !ok:
			run.ConversationReason = "execution_changed"
			c.host.Logf("task %s: the assistant moved off %s, its conversation %s stays there; starting a new one", t.ID, t.RunMachineID, textfmt.Short(t.RunSessionID))
		case t.Repeat != RepeatOnce && c.SessionBusy(ctx, m.ID, t.RunSessionID):
			return c.skipOwnSessionBusy(ctx, t, run, m, manual)
		case fresh || clean:
			// Keep the prior session for busy detection, then start a new one below.
		default:
			resumed := ex
			// Older snapshots without provenance may have started with explicit choices.
			resumed.LegacyCompatible = ex.LegacyCompatible && (t.RunExecution == nil || t.RunExecution.LegacyCompatible) &&
				c.host.TaskOwnOrigin(ctx, t) && !c.MayBeMain(ctx, t.RunSessionID)
			params := TaskResumeParams(t, TaskPrompt(t, due, now, loc, manual, kb, true), resumed)
			params["once_id"] = scheduledDispatchOnceID(dispatch, t, due, now)
			err := c.host.Models().FinishModel(ctx, "task."+t.ID, params, assistantwire.ModelBinding{Provider: models.LauncherProvider(ex.Launcher), Model: ex.Model, Effort: ex.Effort})
			preparationFailed := err != nil // no task text has been sent while building the model parameters
			if err == nil {
				c.NoteRound(m.ID, t.RunSessionID, t.ID, t.RunGrantBasis, time.Now())
				before, beforeOK := c.lastItemID(ctx, t.RunMachineID, t.RunSessionID)
				dispatch.baseline = scheduledrun.NewBaseline(before, beforeOK)
				if err = c.ResumeOwn(ctx, m.ID, t.RunSessionID, params, t.PromptSelections); err != nil {
					c.EndRound(m.ID, t.RunSessionID, t.ID)
				}
			}
			if err == nil {
				run.MachineID, run.SessionID = t.RunMachineID, t.RunSessionID
				run.Conversation = "resumed"
				run.Execution = &resumed
				c.host.ScheduledWake(t.RunSessionID, time.Now()) // a new chain of messages between conversations (#10099)
				c.host.Logf("task %s ran %s after its time (its conversation %s)", t.ID, lateness(due, time.Now()), textfmt.Short(t.RunSessionID))
				startRun(&m)
				return proto.Session{MachineID: t.RunMachineID, SessionID: t.RunSessionID}, nil
			}
			if err != nil && !manual && dispatch.busyDeferrable && scheduledrun.IsBusyRefusal(err) {
				// TOCTOU between the SessionBusy cache check and the resume: the runner was retiring or the slot
				// collided. Defer durably like the source branch instead of reporting RunFailed.
				dispatch.markBusy(err, m.ID, t.RunSessionID)
				return proto.Session{}, errScheduledBusyDeferred
			}
			if !taskConversationUnavailable(err, t.RunSessionID) {
				return c.failTaskRun(ctx, t, run, err, !preparationFailed && c.host.SendUnknown(err))
			}
			run.ConversationReason = "conversation_gone"
			c.host.Logf("task %s into its conversation %s: %v; starting a new one", t.ID, textfmt.Short(t.RunSessionID), err)
		}
	}
	text := TaskPrompt(t, due, now, loc, manual, kb, false)
	var newID string
	if clean {
		newID = c.host.NewGuestSessionID()
		// Before it starts: its first message's context asks, and its turn may plan at once.
		c.NoteCleanRound(newID, t.ID)
		c.NoteRound(here, newID, t.ID, t.RunGrantBasis, time.Now().Add(-roundEarly))
	}
	// A newly created conversation has no pre-send transcript. Its first terminal item therefore differs from this
	// empty baseline even when the turn fails before startConversation returns.
	dispatch.baseline = scheduledrun.NewConversationBaseline()
	sess, err := c.host.StartTaskConversation(ctx, t, text, ex, newID)
	if clean && (err != nil || sess.SessionID != newID || sess.MachineID != here) {
		c.EndRound(here, newID, t.ID) // not started as asked: an ordinary round, its plans ask
	}
	if err != nil {
		c.host.Logf("task %s: %v", t.ID, err)
		return c.failTaskRun(ctx, t, run, err, c.host.SendUnknown(err))
	}
	run.MachineID, run.SessionID = sess.MachineID, sess.SessionID
	c.NoteRound(sess.MachineID, sess.SessionID, t.ID, t.RunGrantBasis, time.Now().Add(-roundEarly)) // sent already: its prompt is older
	c.host.Logf("task %s ran %s after its time (new conversation %s, kept for the next runs)", t.ID, lateness(due, time.Now()), textfmt.Short(sess.SessionID))
	c.AdoptConversation(t.ID, sess.MachineID, sess.SessionID, sess.Launcher, ex)
	if trainingDay != "" {
		c.host.KeepTrainingChat(ctx, trainingDay, assistantwire.SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}, run.ConversationReason == "source_unavailable")
	}
	c.host.TitleFixed(sess.MachineID, sess.SessionID, time.Now(), c.host.TitleTask(), t.Label()) // "MMDD | scheduled | task name", the same for every run in it
	var m *assistantwire.Device
	if d, ok := c.host.Device(ctx, sess.MachineID); ok {
		m = &d
	}
	startRun(m)
	return sess, nil
}

// ResumeOwn sends a run into the task's own conversation sid on machine (params: its assistant.send). A conversation
// whose last turn ended "Not logged in" may have been made in a profile with no login, as every conversation the hub
// started was until #6015; a conversation cannot move to another profile, so every later run there failed the same way.
// It is resumed only in the profile the hub's conversations start in (meetingProfile): the node refuses it before
// starting anything when it is in another one, and the run starts a new conversation, signed in (startConversation),
// which the task keeps (#6186). One already in that profile is resumed as before, and so is any on a node too old to
// be told a profile, whose conversations are all in that one. Only Claude Code has profiles: the node refuses a
// config_dir for Codex or a runtime's conversation every time, so theirs are resumed as before, also one the node lists
// with no agent: it says so before starting anything, and the run goes on in it without the profile (#6884).
func (s *Component) ResumeOwn(ctx context.Context, machine, sid string, params map[string]any, promptSelections bool) error {
	if c, ok := s.host.Session(ctx, machine, sid); ok && s.host.SignedOut(c) && (c.Agent == "" || c.Agent == "claude") {
		params["config_dir"] = meetingProfile
	}
	if err := s.host.ValidateTaskSelections(ctx, machine, sid, params, promptSelections); err != nil {
		return err
	}
	s.host.ClearConversationOriginDevice(sid)
	err := s.host.Call(ctx, machine, assistantwire.DeviceAssistantSend, params, nil)
	if _, asked := params["config_dir"]; asked && (nodeOutdated(err) || callerror.ProfileRefused(err)) {
		delete(params, "config_dir")
		err = s.host.Call(ctx, machine, assistantwire.DeviceAssistantSend, params, nil)
	}
	return err
}

// NotifyScheduleFailed hands a failed non-briefing scheduled run to its supervisor or the main conversation
// instead of pushing to the owner. Owner-subscribed briefings (Facts/Report) and environments with no
// supervisor or main conversation keep pushing to the owner.
func (c *Component) NotifyScheduleFailed(ctx context.Context, t Task, run ScheduleRun, m *assistantwire.Device, body string) {
	if t.PageID != "" {
		c.host.PageStatusChanged(t.PageID)
		return
	}
	l := c.host.Lang(ctx)
	name := t.LabelIn(l)
	title := i18n.T(l, "assistant-schedule.run_failed", i18n.Args{"name": name})
	src := cardScheduleFailed
	if t.Facts || t.Report {
		src = cardBriefFallback
	}
	c.DeliverScheduleFailure(ctx, t, run, m, title, body, src)
}

// DeliverScheduleFailure delivers one scheduled-run notice and reports whether it was covered by a durable relay or
// an accepted hub push. It is the shared delivery primitive for the immediate one-off/manual path and the durable
// failure-notice book (schedule_failure_notices.go). A page routine has no push; that is handled before this call.
func (c *Component) DeliverScheduleFailure(ctx context.Context, t Task, run ScheduleRun, m *assistantwire.Device, title, body, src string) (bool, error) {
	if t.PageID != "" {
		c.host.PageStatusChanged(t.PageID)
		return true, nil
	}
	if title == "" {
		title = i18n.T(c.host.Lang(ctx), "assistant-schedule.run_failed", i18n.Args{"name": t.LabelIn(c.host.Lang(ctx))})
	}
	if src == "" {
		src = cardScheduleFailed
	}
	l := c.host.Lang(ctx)
	name := t.LabelIn(l)
	if !t.Facts && !t.Report {
		if to, ok := c.host.ScheduleFailureTarget(ctx, t); ok {
			text := fmt.Sprintf("%s (task=%s run=%s)\n%s", title, t.ID, run.ID, body)
			if _, kept := c.host.KeepNoticeLater(to, src, title, text); kept {
				c.host.Publish(ctx)
				return true, nil
			}
			return false, errors.New("the failure notice could not be kept for its supervisor")
		}
	}
	// the lock screen does not name a task whose push says something sensitive (usage.go, scene 4)
	if c.host.ExitRedact(ctx, name+"\n"+body, run.SessionID, t.Space) {
		name, _ = c.host.RedactedNotice(ctx, l, t.Space)
		title = i18n.T(l, "assistant-schedule.run_failed", i18n.Args{"name": name})
	}
	n := assistantwire.Notification{
		SessionID: run.SessionID,
		Body:      body,
	}
	if m != nil {
		n.Subtitle, n.DeviceID = m.Name, m.ID
	}
	switch src {
	case cardScheduleFailed:
		n.Title = title
	case cardScheduleRecovered:
		n.Title = i18n.T(l, "assistant-schedule.run_recovered", i18n.Args{"name": name})
	default:
		n.Title = title
	}
	notifID := "ntf_" + randomHex(8)
	n.ID = notifID
	err := c.host.PushRoutine(ctx, src, n, t.ID, name, run.ID, assistantwire.NotificationRunStatus(run.Status), t.Space, true) // the task's own space: "" is the main one
	return err == nil, err
}

// OneOffFailed keeps the failure notice even when delivery is unknown and retrying is unsafe.
func (c *Component) OneOffFailed(ctx context.Context, t Task, run ScheduleRun) {
	if t.Repeat != RepeatOnce || run.Manual {
		return
	}
	body := textfmt.Clip(textfmt.OneLine(run.Error), 300)
	c.NotifyScheduleFailed(ctx, t, run, nil, body)
}

// oneOffNotStarted handles confirmed pre-delivery failures; Facts/Report runs use the fixed-facts fallback first.
// An ordinary one-off's scheduled run could not even start (its machine offline, the launcher not starting, no
// model). A one-off is off as soon as it is due and has no next time, so this was its only run: recorded as failed and
// nothing else, the follow-up the user counted on was gone without a word (#5030). The user is told, as a run whose turn
// failed is (watchScheduledRun), and it is tried once more after runRetryDelay, as the task is then (deleted: not). A
// failed retry is told too, and not tried again. A repeating task runs again at its next time and has its streak notice
// (#4658); Run now is answered in the app. Deterministic configuration refusals keep the failure notice but do not
// retry the unchanged parameters automatically.
func (c *Component) oneOffNotStarted(ctx context.Context, t Task, run ScheduleRun, cause error) {
	retry := !taskConfigurationRefusal(cause)
	if (t.Facts || t.Report) && c.host.BriefingOn() {
		c.host.BriefNotStarted(ctx, t, run, retry)
		return
	}
	c.OneOffFailed(ctx, t, run)
	if !retry || t.Repeat != RepeatOnce || run.Manual || run.Retried {
		return
	}
	delay := RunRetryDelay
	if c.host.RunRetry() > 0 {
		delay = c.host.RunRetry()
	}
	// With a store the single retry is a persisted delayed wait so a manager restart does not lose the one-off's
	// only second chance; without a store (unit tests / store-less runs) keep the in-memory delayed goroutine.
	c.scheduleOneOffNotStartedRetry(t, run, delay)
}

// SessionBusy: the conversation is on a foreground turn, or it stopped waiting for the user on something it raised
// itself (a terminal dialog, its own question, permission or plan), as ownSession reads it. Background-only work
// (BackgroundWorking) does not block scheduled runs.
func (s *Component) SessionBusy(ctx context.Context, machine, id string) bool {
	c, ok := s.ownSession(ctx, machine, id)
	return ok && (c.Status == proto.StatusWorking || (c.State == proto.StateWorking && !c.BackgroundWorking) || c.State == proto.StateNeedsYou)
}

// ownSession is session as the conversation's own: a needs_you that only questions the manager opened about it make
// (managerOwnedQuestion: the triage's work card, a session review's result, a tool-loop check) is left out, and the row
// reads the state it would have without them, with none pending. Such a card holds no turn of the conversation: a new
// turn takes a triage or tool-loop card down (workStartedObserved) and a review's card stays answerable beside it. Read
// as a wait, such a card skipped a scheduled task's conversation at every round until it expired, since the round
// that would end it never started, and a round that went in past one was ended at its first poll (#22136). What asks
// whether a conversation is on a turn or waits on the user reads this: sessionBusy and the watch of a sent turn.
func (s *Component) ownSession(ctx context.Context, machine, id string) (proto.Session, bool) {
	c, ok := s.host.Session(ctx, machine, id)
	if ok && c.State == proto.StateNeedsYou {
		if state, only := s.stateWithoutManagerCards(machine, id); only {
			c.State, c.PendingInteractions = state, 0
		}
	}
	return c, ok
}

// stateWithoutManagerCards is the state the session's row would read without the questions the manager opened about
// it. only is false unless every card counted on its row is a managerOwnedQuestion and no card of the conversation's
// own is on its way to the fleet; a count that does not match (the main conversation's cards the row leaves out) is
// false too. The state is derived again (agentState, stateWithBackground, logicalDeliveryState), so a terminal dialog,
// background work and the owner's input that has not gone in still read needs_you or working.
func (c *Component) stateWithoutManagerCards(machine, id string) (state string, only bool) {
	d, ok := c.host.DecoratedSession(machine, id)
	if !ok || d.PendingInteractions <= 0 || c.host.OwnQuestionOut(machine, id) {
		return "", false
	}
	if n, only := c.host.ManagerCardsOf(machine, id); !only || n != d.PendingInteractions {
		return "", false
	}
	d.PendingInteractions = 0
	d.State, _ = c.host.StateWithBackground(c.host.AgentState(d, d.SeenAt), d)
	return c.host.LogicalDeliveryState(d), true
}

// TellWaitingSkip pushes that t's run was skipped because its last run waits on the user (an approval, a question):
// only they can let it go on, and the morning brief not coming said nothing of why (#4499). Once per wait (waitKey). A last run
// that is only still working is not told (it ends by itself) and clears the mark, as does one no longer waiting. A
// muted conversation is not pushed. A quiet task (pushesOnlyAsked) is pushed all the same, as its failed runs are
// (run_failed): this says it did not run, not what it found.
func (s *Component) TellWaitingSkip(ctx context.Context, t Task, m assistantwire.Device) {
	if t.PageID != "" {
		s.host.PageStatusChanged(t.PageID)
		return
	}
	key := ""
	if c, ok := s.host.Session(ctx, m.ID, t.RunSessionID); ok && (c.State == proto.StateNeedsYou || c.PendingInteractions > 0) {
		key = s.host.WaitKey(m.ID, t.RunSessionID, c)
	}
	s.sched.Mu.Lock()
	if key == "" {
		delete(s.sched.WaitTold, t.ID)
		s.sched.Mu.Unlock()
		return
	}
	told := s.sched.WaitTold[t.ID] == key
	if !told {
		if s.sched.WaitTold == nil {
			s.sched.WaitTold = map[string]string{}
		}
		s.sched.WaitTold[t.ID] = key
	}
	s.sched.Mu.Unlock()
	if told || s.host.Muted(m.ID, t.RunSessionID) {
		return
	}
	l := s.host.Lang(ctx)
	name := t.LabelIn(l)
	// the lock screen does not name a task whose name says something sensitive (usage.go, scene 4)
	if s.host.ExitRedact(ctx, name, t.RunSessionID, t.Space) {
		name, _ = s.host.RedactedNotice(ctx, l, t.Space)
	}
	skipTitle := i18n.T(l, "assistant-schedule.waiting_skipped", i18n.Args{"name": name})
	skipBody := i18n.T(l, "assistant-schedule.waiting_skipped_body")
	notifID := "ntf_" + randomHex(8)
	_ = s.host.PushRoutine(ctx, cardScheduleSkipped, assistantwire.Notification{ID: notifID, Subtitle: m.Name, DeviceID: m.ID, SessionID: t.RunSessionID,
		Title: skipTitle, Body: skipBody}, t.ID, name, "", assistantwire.NotificationRunStatusSkipped, t.Space, true) // the task's own space: "" is the main one
}

func (c *Component) SkipRun(run ScheduleRun, why error) error {
	run.Status, run.Error = RunSkipped, i18n.Localize(why, c.host.Lang(context.Background())) // the history keeps it in the user's language
	run.NotReady = errors.Is(why, c.host.ErrNotReady())
	c.RecordRun(run)
	return why
}

const RunWatchTimeout = 30 * time.Minute

// RunRetryDelay is how long after a failed run the automatic retry goes (Service.runRetry shortens it in tests: a
// package variable raced with the watchers earlier tests left running).
const RunRetryDelay = 3 * time.Minute

// startRun records a sent run and follows its turn. The node accepts `assistant.send` before the model answers, so a
// run whose turn ends in an API error (quota, no such model, upstream 503) used to stay "ok" and the user was never
// told; the watcher records it as failed, pushes it, and retries once (the task as it is then, see watchScheduledRun).
// m is the machine the run went to (nil: none).
func (c *Component) StartScheduledRun(run ScheduleRun, t Task, m *assistantwire.Device) {
	c.startScheduledRunTracked(run, t, m, nil)
}

func (c *Component) startScheduledRunTracked(run ScheduleRun, t Task, m *assistantwire.Device, dispatch *scheduledDispatchTracker) {
	c.sched.Mu.Lock()
	delete(c.sched.WaitTold, t.ID) // it runs again: a later wait on the user is news again
	c.sched.Mu.Unlock()
	if t.Facts || t.Report {
		c.host.BriefSent(run)
		c.host.WriteAgedDecisionBrief(run, t)
		c.host.WriteRoutineContributionNotice(run, t)
	}
	if !t.PushesOnlyAsked() {
		c.host.NoteReportTurn(run.SessionID) // its answer is pushed however quick it was (#3438)
	}
	run.ID = c.RecordRun(run)
	if m == nil || run.ID == "" {
		c.EndRound(run.MachineID, run.SessionID, t.ID) // no watcher to see its turn end: its plans ask
		// There's no watcher to confirm success. Discard the draft so the next run reads only the last saved note.
		c.takeTaskStateDraft(t.StateRunKey)
		return
	}
	c.RegisterFailureNoticeRun(t, run) // before the watcher: an earlier pending run orders a later outcome
	var watch []ScheduledRunWatch
	if dispatch != nil {
		watch = []ScheduledRunWatch{{waitID: dispatch.waitID, token: dispatch.token, baseline: dispatch.baseline}}
		if dispatch.waitID != "" {
			dispatch.watching = true
			wctx, cancel := context.WithTimeout(db.Background(context.Background()), 5*time.Second)
			if err := c.markScheduledDispatchWatching(wctx, dispatch.waitID, dispatch.token, run, m.Name, t.promptRunID, t.QuietOK, t.StateRunKey, t.StateNote.Rev()); err != nil {
				c.host.Logf("mark scheduled dispatch %s watching: %v", dispatch.waitID, err)
			}
			cancel()
		}
	}
	go c.WatchScheduledRun(run, t, *m, watch...)
}

// recordScheduledWatchUnknown settles a delivered run whose watcher expired without observing a terminal turn. It
// deliberately has no retry path: the turn may still finish or may already have performed its side effects.
func (c *Component) recordScheduledWatchUnknown(ctx context.Context, t Task, run ScheduleRun, m *assistantwire.Device) error {
	body := i18n.T(c.host.Lang(ctx), "assistant-schedule.watch_unknown")
	streak, err := c.UpdateRunResultMissing(run, RunFailed, body, true, t.PageID != "")
	if err != nil {
		return err
	}
	run.Status, run.Error = RunFailed, body
	c.FinishScheduledTodo(ctx, t, run)
	switch {
	case t.PageID != "":
		c.host.PageStatusChanged(t.PageID)
	case failureNoticeTracked(t, run):
		c.SettleFailureNoticeFailure(ctx, t, run, body, streak)
	case !streak:
		c.NotifyScheduleFailed(ctx, t, run, m, body)
	}
	return nil
}

func (c *Component) WatchScheduledRun(run ScheduleRun, t Task, m assistantwire.Device, opts ...ScheduledRunWatch) {
	defer c.takeTaskStateDraft(t.StateRunKey)
	c.RegisterFailureNoticeRun(t, run) // a directly watched run (tests, an older path) is ordered too
	var watch ScheduledRunWatch
	if len(opts) > 0 {
		watch = opts[0]
	}
	baseCtx := db.Background(c.host.RunCtx())
	watchTimeout := watch.Timeout
	if watchTimeout <= 0 {
		watchTimeout = RunWatchTimeout
	}
	ctx, cancel := context.WithTimeout(baseCtx, watchTimeout)
	defer cancel()
	waitID, waitToken := watch.waitID, watch.token
	finishWatch := func() {
		if waitID != "" {
			if err := c.completeScheduledDispatchWatch(db.Background(context.Background()), waitID, waitToken, run.ID); err != nil {
				c.host.Logf("finish scheduled watch %s: %v", waitID, err)
			}
			waitID = ""
		}
	}
	ended, ran := c.WaitTurnEndTracked(ctx, m.ID, run.SessionID, nil, watch.rebuilt, watch.baseline)
	if !ended {
		if baseCtx.Err() != nil {
			c.EndRound(m.ID, run.SessionID, t.ID)
			return // manager is shutting down: keep the watching record in delayed_waits for the next manager
		}
		outcomeCtx, outcomeCancel := context.WithTimeout(db.Background(context.Background()), 30*time.Second)
		err := c.recordScheduledWatchUnknown(outcomeCtx, t, run, &m)
		outcomeCancel()
		if err != nil {
			c.host.Logf("record expired scheduled watch for run %s: %v", run.ID, err)
		} else {
			finishWatch()
		}
		c.EndRound(m.ID, run.SessionID, t.ID)
		return
	}
	text := c.LastTurnAPIError(ctx, m.ID, run.SessionID)
	failedSession, hasSession := c.ownSession(ctx, m.ID, run.SessionID)
	if text == "" && hasSession {
		text = failedSession.TurnError
	}
	if text == "" {
		// The model service answered 200 with nothing in it: no reply, no tool call, no error. The run stayed "ok"
		// and the push said "done" over an empty morning briefing; it fails and is retried like an error (#3752, as tasks: #2349).
		if items, read := c.host.LastTurnItems(ctx, m.ID, run.SessionID); read && silentRun(items, t, ran) && c.stillEnded(ctx, m.ID, run.SessionID, items) {
			text = silentTurnErrorIn(c.host.Lang(ctx))
			// Its failure is pushed below. noteAsked holds back the conversation's finished pushes for the next three
			// minutes (notifyFinished), so the turn's own "Morning briefing · done" does not go out next to it.
			c.host.NoteAsked(run.SessionID)
		}
	}
	if text == "" {
		c.UpdateRun(run, RunOK, "") // terminal success: the record path resets the deterministic backoff
		if t.PageID != "" {
			c.host.PageStatusChanged(t.PageID)
		}
		if t.Facts {
			c.host.BriefReached(run.SessionID) // the briefing is in its conversation, whether or not a push follows
		}
		if t.StateRunKey != "" && hasSession {
			failedSession = c.finishTaskStateRun(ctx, t, run, m.ID, failedSession) // may wait for background work or a merged continuation
		}
		c.FinishScheduledTodo(ctx, t, run)
		if hasSession {
			if call, quiet := c.QuietRunTurn(ctx, m.ID, failedSession); quiet && call.Task == t.ID {
				c.RecordQuietRun(run, call, m.ID, failedSession) // nothing to report: quiet in the history (#20495)
			}
		}
		if failureNoticeTracked(t, run) {
			// NeedsYou and a session that can no longer be read are not completed successes.
			if hasSession && failedSession.State != proto.StateNeedsYou {
				c.SettleFailureNoticeSuccess(ctx, t, run)
			} else {
				c.SettleFailureNoticeNeutral(t, run)
			}
		}
		finishWatch()
		c.EndRound(m.ID, run.SessionID, t.ID)
		return
	}
	// Its turn failed: end the live round before any retry delay, so a later turn is not taken for this round.
	c.EndRound(m.ID, run.SessionID, t.ID)
	full := text
	text = textfmt.Clip(textfmt.OneLine(text), 300)
	if hasSession && failedSession.TurnError == "" {
		failedSession.TurnError = full
	}
	run.backoffCode = schedulebackoff.Code(c.host.SessionTurnErrorCode(failedSession), c.host.TurnErrorCode(full))
	c.host.Logf("task %s run %s failed: %s", t.ID, run.ID, text)
	briefing := (t.Facts || t.Report) && c.host.BriefingOn()
	streak := c.UpdateRun(run, RunFailed, text, briefing || t.PageID != "")
	run.Status, run.Error = RunFailed, text
	c.FinishScheduledTodo(ctx, t, run)
	switch {
	case t.PageID != "":
		c.host.PageStatusChanged(t.PageID)
	case briefing:
		c.host.BriefFallback(ctx, run, t, m)
	case failureNoticeTracked(t, run):
		// A streak notice that already went out covers this run too; otherwise this is the first, or a changed, error.
		c.SettleFailureNoticeFailure(ctx, t, run, text, streak)
	case !streak: // the streak notice already said it failed, with this reason
		c.NotifyScheduleFailed(ctx, t, run, &m, text)
	}
	finishWatch()
	if run.Retried {
		return
	}
	if c.hasPendingTransientWake(m.ID, run.SessionID) {
		return // never schedule a second prompt while in-conversation transient recovery is still pending
	}
	if run.backoffCode != "" {
		c.host.Logf("task %s run %s: deterministic code %s; skipping the fixed replay and backing off", t.ID, run.ID, run.backoffCode)
		return
	}
	now := time.Now()
	if rec := c.runRecovery(ctx, m.ID, run.SessionID, failedSession, hasSession, full, now); rec.ok {
		// A subscription's usage limit or a terminal provider failure with an advertised future recovery time:
		// a retry before recovery is likely to fail again. A conversation that goes on by itself after a usage
		// limit needs none; otherwise the retry waits durably for the recovery window — the watcher's timeout
		// is for the turn, not for this.
		if rec.resumes {
			c.host.Logf("task %s run %s: its conversation goes on by itself once the usage limit resets at %s: not retried", t.ID, run.ID,
				rec.at.UTC().Format(time.RFC3339))
			return
		}
		wait := c.LimitRetryWait(rec.at, now)
		waitID := "limit_" + run.ID
		if rec.usageLimit {
			c.host.Logf("task %s run %s: the usage limit resets at %s: retried in %s", t.ID, run.ID, rec.at.UTC().Format(time.RFC3339), wait.Round(time.Second))
		} else {
			waitID = "retry_" + run.ID
			c.host.Logf("task %s run %s: provider recovery advertised at %s: retried in %s", t.ID, run.ID, rec.at.UTC().Format(time.RFC3339), wait.Round(time.Second))
		}
		retryRun := run
		if retryRun.MachineID == "" {
			retryRun.MachineID = m.ID
		}
		w := DelayedWait{ID: waitID, Kind: DelayedScheduledRetry, At: now.Add(wait),
			Retry: &ScheduledLimitRetry{Run: retryRun, RunOf: run.Of, MachineName: m.Name, LimitTurn: rec.turn}}
		persisted := false
		if c.host.Store() != nil {
			pctx, cancel := context.WithTimeout(c.host.RunCtx(), 5*time.Second)
			err := c.PersistScheduledRetry(pctx, w)
			cancel()
			persisted = err == nil
			if err != nil {
				c.host.Logf("task %s run %s: persist delayed retry: %v", t.ID, run.ID, err)
			}
		}
		// Keep this watcher (and its state-draft ownership) until the retry finishes, just as the old in-memory wait did.
		c.RunScheduledLimitRetry(c.host.RunCtx(), w, persisted)
		return
	} else {
		delay := RunRetryDelay
		if c.host.RunRetry() > 0 {
			delay = c.host.RunRetry()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
	if c.hasPendingTransientWake(m.ID, run.SessionID) {
		return
	}
	// The failure push sends the user to the task's page; by now they may have switched it off, deleted it or changed
	// its prompt. The retry goes by what the schedule holds now, not by the copy the run started with: that copy ran
	// again regardless, with the old prompt, and silently (a retry that fails is not pushed).
	rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
	cur, ok := c.RetryStillDue(rctx, t.ID, run)
	rcancel()
	if !ok || c.host.IsStopping() {
		return
	}
	c.sched.startInflight()
	defer c.sched.endInflight()
	due := time.Now()
	if briefing {
		due = run.Due // one scheduled occurrence keeps its identity across the automatic retry
	}
	if _, err := c.RunTask(cur, due, time.Now(), false, true); err != nil {
		c.host.Logf("task %s retry: %v", t.ID, err)
	}
}

type scheduledRecovery struct {
	at         time.Time
	turn       time.Time
	resumes    bool
	usageLimit bool
	ok         bool
}

// runRecovery resolves whether the failed scheduled turn carries either a subscription/gateway usage-limit reset or a
// trustworthy future recovery time from a terminal provider failure. It preserves the raw node session's recovery
// timestamps before decorateLimit strips non-usage-limit metadata, and returns the failed turn's UpdatedAt so a later
// turn during the wait cancels the retry.
func (s *Component) runRecovery(ctx context.Context, machine, sid string, raw proto.Session, hasRaw bool, text string, now time.Time) scheduledRecovery {
	if !hasRaw || (raw.TurnErrorResetsAt == nil && raw.ModelFallback == nil) {
		if ns, ok := s.host.NodeSession(machine, sid); ok {
			if !hasRaw {
				raw, hasRaw = ns, true
			} else {
				if raw.TurnErrorResetsAt == nil {
					raw.TurnErrorResetsAt = ns.TurnErrorResetsAt
				}
				if raw.ModelFallback == nil {
					raw.ModelFallback = ns.ModelFallback
				}
			}
		}
	}
	c, found := s.host.DecoratedSession(machine, sid)
	if !found {
		if hasRaw {
			c = raw
		} else {
			c, _ = s.host.Session(ctx, machine, sid)
		}
	}
	if strings.TrimSpace(c.TurnError) == "" {
		c.TurnError = text // Claude Code's error is its last words: an older node's raw session has no turn error
	}
	turn := c.UpdatedAt
	if turn.IsZero() && hasRaw {
		turn = raw.UpdatedAt
	}
	anchor := turn
	if anchor.IsZero() {
		anchor = now
	}
	decorated := c
	if decorated.UpdatedAt.IsZero() {
		decorated.UpdatedAt = anchor
	}
	s.host.DecorateLimit(&decorated)
	if reset, ok := usagelimit.Reset(decorated); ok {
		return scheduledRecovery{at: reset, turn: turn, resumes: decorated.TurnErrorResumes, usageLimit: true, ok: true}
	}
	errText := strings.TrimSpace(text)
	if errText == "" {
		errText = strings.TrimSpace(c.TurnError)
	}
	if at, ok := s.host.ProviderRecoveryAt(raw, decorated, errText, anchor, now); ok {
		return scheduledRecovery{at: at, turn: turn, ok: true}
	}
	return scheduledRecovery{}
}

// hasPendingTransientWake reports whether in-conversation transient recovery still has an active wake for (machine, sid).
func (c *Component) hasPendingTransientWake(machine, sid string) bool {
	if machine == "" || sid == "" {
		return false
	}
	e, exists := c.host.WorkEntry([2]string{machine, sid})
	return exists && e.WakeAt != nil && e.Work.On == proto.WaitTransient && e.Work.RetiredAt.IsZero()
}

// LimitRetryWait is how long the retry of a run a usage limit stopped waits: until a minute or so after the reset
// (limitContinueAt), as the agents' continues do; schedule.limitWait in tests.
func (c *Component) LimitRetryWait(reset, now time.Time) time.Duration {
	if f := c.sched.LimitWait; f != nil {
		return f(reset, now)
	}
	return c.host.LimitContinueAt(reset, now).Sub(now)
}

// RetryStillDue reads the task as the schedule holds it now for the automatic retry of its failed run; false (and
// logged) when the retry does not go. The failure push sends the owner to the task, and what they did there wins
// (#5320): a Run now meanwhile already ran it (the retry ran it a second time: the mail, the message went twice), and
// a one-off moved to another time runs then (the retry ran it now, early, and it was then done).
func (c *Component) RetryStillDue(ctx context.Context, id string, failed ScheduleRun) (Task, bool) {
	cur, ok, _ := c.retryStillDueChecked(ctx, id, failed)
	return cur, ok
}

// retryStillDueChecked distinguishes cancellation from an unreadable schedule. A recovered wait may retry the latter;
// it must not mistake a database outage for the owner's cancellation.
func (c *Component) retryStillDueChecked(ctx context.Context, id string, failed ScheduleRun) (Task, bool, error) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		c.host.Logf("task %s retry: %v", id, err)
		return Task{}, false, err
	}
	var cur Task
	i := sc.IndexLocked(id)
	if i >= 0 {
		cur = sc.Tasks[i]
	}
	runs := slices.Clone(sc.Runs)
	sc.Mu.Unlock()
	now := time.Now()
	if c.retryNow != nil {
		now = c.retryNow()
	}
	if why := RetryCancelled(cur, i >= 0, failed, runs, now); why != "" {
		c.host.Logf("task %s: %s since its run failed; not retried", id, why)
		return Task{}, false, nil
	}
	return cur, true, nil
}

// RetryCancelled is why the retry of failed, due at now, does not go ("" when it does). cur is the task now (found:
// false when it was deleted); runs is the history, newest last.
//   - Another run of the task went out after the failed one (a Run now, or its next time): it already ran again. A
//     run confirmed not started or skipped did nothing, so the retry still goes. A lost receipt is not that proof.
//   - A one-off is switched on again, whether its new time is ahead of now or already due. runDue owns every re-armed
//     one-off; an automatic retry racing an already-due re-arm would be a second send.
//   - A repeating task switched off. (A repeating task's next time is always ahead, so its time says nothing.)
func RetryCancelled(cur Task, found bool, failed ScheduleRun, runs []ScheduleRun, now time.Time) string {
	projected := make([]scheduledrun.RetryRun, len(runs))
	for i, r := range runs {
		projected[i] = scheduledrun.NewRetryRun(r.RefID, r.At, r.Status, r.SessionID, r.DeliveryUnknown)
	}
	return scheduledrun.RetryCancelled(
		scheduledrun.NewRetryTask(cur.ID, cur.At, cur.Enabled, cur.Repeat == RepeatOnce), found,
		scheduledrun.NewRetryRun(failed.RefID, failed.At, failed.Status, failed.SessionID, failed.DeliveryUnknown), projected, now)
}

// silentRun: the run's turn is known to have ended with no output, so failing it (and running the task again) is
// safe. A wrong verdict runs the whole task twice (mail, messages sent again), so all of these must hold:
//   - silentTurn: no reply, no tool call, not stopped by the user;
//   - the turn is the run's: its prompt is the task's (the user may have sent the conversation another message
//     since, and the node's last turn is then that one);
//   - it is known to have ended: the watcher saw it working before it went idle (ran), or the turn has its end
//     marker (turn_duration). A changed last item alone may be the prompt landing while the session's state still
//     lags, and an assistant item may be thinking while the model goes on (#3777 review).
//
// All of it is judged on the latest turn alone, from the prompt that started it: the node's one-turn page starts at
// the last prompt it counts as a user's, and a run's prompt is an injected one it does not count, so in a chat the task
// reuses the page also holds the previous run, whose reply would hide this run's silence (#8901).
func silentRun(items []proto.Item, t Task, ran bool) bool {
	_, items = splitLastTurn(items)
	_, body := t.promptParts()
	return scheduledrun.SilentRun(items, t.promptRunID, body, ran)
}

// TurnPollInterval is how often waitTurnEnd reads the turn (turnPoll shortens it in tests, for the same reason as
// RunRetryDelay).
const TurnPollInterval = 2 * time.Second

// WaitTurnEnd waits until the sent turn is over; ended is false when ctx ended, ran says the turn was seen working.
// A poll whose read failed tells nothing and is skipped. Once the turn was seen working, it has ended after two
// polls in a row that read it idle (one may be a status flap, a hookless Claude whose spinner was missed). Before
// it was seen working, a changed last item also means it ended: an immediate failure (a bad model) is idle before
// the first poll sees it working.
func (c *Component) WaitTurnEnd(ctx context.Context, machine, sid string) (ended, ran bool) {
	return c.WaitTurnEndTracked(ctx, machine, sid, nil, false)
}

type scheduledRunTurnHost struct{ s *Component }

func (h scheduledRunTurnHost) LastItem(ctx context.Context, machine, sid string) (proto.Item, bool) {
	return h.s.lastItem(ctx, machine, sid)
}

func (h scheduledRunTurnHost) Session(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return h.s.ownSession(ctx, machine, sid)
}

func (h scheduledRunTurnHost) MidTurnTail(ctx context.Context, machine, sid string) ([]proto.Item, bool) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := h.s.host.Call(cctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": sid, "limit": 8, "lazy_images": true}, &res); err != nil {
		return nil, false
	}
	return res.Items, true
}

func (h scheduledRunTurnHost) TransientRetryPending(ctx context.Context, machine, sid string, c proto.Session) bool {
	e, exists := h.s.host.WorkEntry([2]string{machine, sid})
	wake := scheduledrun.NewTransientWake(e.WakeAt, string(e.Work.On), e.Work.RetiredAt)
	return scheduledrun.TransientRetryPending(c, h.s.host.TurnErrorTransient(c), h.s.host.TransientTriageOn(ctx), exists, wake)
}

func (c *Component) WaitTurnEndTracked(ctx context.Context, machine, sid string, onReady func(), rebuilt bool, baselines ...scheduledrun.Baseline) (ended, ran bool) {
	poll := TurnPollInterval
	if c.turnPoll > 0 {
		poll = c.turnPoll
	}
	var baseline scheduledrun.Baseline
	if len(baselines) > 0 {
		baseline = baselines[0]
	}
	watcher := scheduledrun.NewTurnWatcher(scheduledRunTurnHost{c}, poll, rebuilt, baseline, TurnDurationKind)
	return watcher.Wait(ctx, machine, sid, onReady)
}

// lastItem is the newest item in sid (zero when there is none); ok is false when the node could not be asked.
func (c *Component) lastItem(ctx context.Context, machine, sid string) (proto.Item, bool) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := c.host.Call(cctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": sid, "limit": 1, "lazy_images": true}, &res); err != nil {
		return proto.Item{}, false
	}
	if len(res.Items) == 0 {
		return proto.Item{}, true
	}
	return res.Items[len(res.Items)-1], true
}

// lastItemID is the newest item's id ("" when there is none); ok is false when the node could not be asked.
func (c *Component) lastItemID(ctx context.Context, machine, sid string) (string, bool) {
	it, ok := c.lastItem(ctx, machine, sid)
	return it.ID, ok
}

// stillEnded: the turn read as items is still where the conversation stands, idle with the same last item. Asked
// right before a run is failed as silent: a turn that went on meanwhile (the model was slow to its first token) is
// not failed, its task not run again over it.
func (s *Component) stillEnded(ctx context.Context, machine, sid string, items []proto.Item) bool {
	if len(items) == 0 {
		return false
	}
	c, ok := s.ownSession(ctx, machine, sid)
	if !ok || schedulewatch.SessionInProgress(c) {
		return false
	}
	id, ok := s.lastItemID(ctx, machine, sid)
	return ok && id == items[len(items)-1].ID
}

// LastTurnAPIError is the text of the turn's last answer when it is a model API error; "" otherwise.
func (c *Component) LastTurnAPIError(ctx context.Context, machine, sid string) string {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := c.host.Call(cctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": sid, "limit": 8, "lazy_images": true}, &res); err != nil {
		return ""
	}
	for i := len(res.Items) - 1; i >= 0; i-- {
		it := res.Items[i]
		if it.Role != "assistant" && it.Kind != "" && it.Kind != "text" {
			continue
		}
		text := strings.TrimSpace(it.Text)
		if text == "" {
			continue
		}
		if ApiErrorText(text) || CutOff(text) { // cutOff: also the limit's and the lost sign-in's own lines
			return text
		}
		return ""
	}
	return ""
}

// apiErrorMarkers start what Claude Code answers when the model call itself failed (an error card in the app).
var apiErrorMarkers = assistantwire.APIErrorMarkers

// CutOff: an agent's answer is the model API error that ended its turn.
func CutOff(answer string) bool { return assistantwire.CutOff(answer) }

// ApiErrorText: what Claude Code answers when the model call itself failed (an error card in the app).
func ApiErrorText(text string) bool {
	for _, marker := range apiErrorMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// Begin marks task id as being sent; false when it already is. end clears the mark.
func (sc *Schedule) Begin(id string) bool {
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if sc.Sending[id] {
		return false
	}
	if sc.Sending == nil {
		sc.Sending = map[string]bool{}
	}
	sc.Sending[id] = true
	return true
}

func (sc *Schedule) End(id string) {
	sc.Mu.Lock()
	delete(sc.Sending, id)
	sc.Mu.Unlock()
}

// AdoptConversation makes a new conversation task id's own, and keeps it listed on
// its machine however quiet it gets (keepListed), so the app can open it and the next run can see it is busy.
func (c *Component) AdoptConversation(id, machine, session, launcher string, execution ...TaskExecution) {
	if sc, err := c.LockedSchedule(context.Background()); err == nil {
		if i := sc.IndexLocked(id); i >= 0 {
			t := &sc.Tasks[i]
			t.RunMachineID, t.RunSessionID, t.RunLauncher = machine, session, launcher
			if len(execution) > 0 {
				ex := execution[0]
				t.RunExecution = &ex
			}
			// The conversation already exists. Keep it in memory on a failed save; recordRun retries the write.
			_ = c.SaveLocked(sc, sc.Tasks)
		}
		sc.Mu.Unlock()
	}
	go c.keepListed(context.Background())
}

// keepListed tells the hub the conversations their machines are to list however long they are quiet have changed
// (the snapshot's profile: keptSessions); it configures the nodes.
func (c *Component) keepListed(ctx context.Context) { c.host.Publish(ctx) }

// ForgetConversation is "New chat next time": the next run starts a new conversation (the old one stays in Chats).
func (c *Component) ForgetConversation(ctx context.Context, id string) (Task, bool, error) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return Task{}, false, err
	}
	i := sc.IndexLocked(id)
	if i >= 0 {
		tasks := slices.Clone(sc.Tasks)
		t := &tasks[i]
		t.RunMachineID, t.RunSessionID, t.RunLauncher = "", "", ""
		t.RunExecution = nil
		if err := c.SaveLocked(sc, tasks); err != nil {
			sc.Mu.Unlock()
			return Task{}, false, err
		}
	}
	sc.Mu.Unlock()
	if i < 0 {
		return Task{}, false, nil
	}
	c.BroadcastSchedule()
	go c.keepListed(context.WithoutCancel(ctx))
	t, ok := c.TaskView(ctx, id)
	return t, ok, nil
}

// TaskPrompt is what the conversation gets: a ⏰ line saying what this is, how late when the hub was down, and for a
// repeating one that it repeats by itself (so the run doesn't schedule the next one too). continued: it goes into the
// task's own conversation, which has had all that (and the knowledge-base hint) already; it is told the earlier
// runs are above instead. The task's prompt is always there: it may have been edited, or compacted away.
func TaskPrompt(t Task, due, now time.Time, loc *time.Location, manual, kb, continued bool) string {
	prefix, body := t.promptParts()
	r := prompts.TaskRun{Label: t.Label(), TodoID: t.TodoID, Once: t.Repeat == RepeatOnce, Interval: t.Repeat == RepeatInterval, Due: due.In(loc),
		Prompt: body, KBHint: kb && t.Calendar() && t.PageID == "", KnowledgeDir: t.kbDir, Continued: continued,
		PushAsked: t.PushesOnlyAsked() && t.PageID == "", QuietOK: t.QuietOK, InboxWorthy: t.inboxWorthy(), InboxEvery: t.InboxEvery(),
		Facts: t.FactsText, DirectionTodos: t.DirectionTodos, State: TaskStatePrompt(t), PageHeader: t.PageHeader, Wake: t.WakeText}
	if r.Interval {
		r.Every = EveryText(t.EveryMinutes)
	}
	if late := now.Sub(due); !manual && !t.Calendar() && late > 2*time.Minute {
		r.Late = HumanDuration(late)
	}
	if prefix != "" {
		return prefix + "\n\n" + prompts.RenderTaskRun(r)
	}
	return prompts.RenderTaskRun(r)
}

// lateness for the log: "0.4s".
func lateness(due, at time.Time) string {
	return at.Sub(due).Round(100 * time.Millisecond).String()
}

// HumanDuration: "25 minutes" / "3 hours" / "2 days" (in Chinese).
func HumanDuration(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d 小时", int(d.Hours()))
	}
	return fmt.Sprintf("%d 天", int(d.Hours()/24))
}

// BroadcastSchedule: the list changed. The scheduler re-reads it, the apps are told (event assistant_schedule) and
// the hub gets the tasks in the snapshot.
func (c *Component) BroadcastSchedule() {
	c.WakeSchedule()
	ctx := context.Background()
	c.host.Publish(ctx)
	c.host.Event(ctx, map[string]any{"type": "assistant_schedule"})
}

func (c *Component) WakeSchedule() {
	select {
	case c.sched.wakeup() <- struct{}{}:
	default:
	}
}

// TaskViews are the tasks as the snapshot reports them; nil while the schedule can't be read.
func (c *Component) TaskViews(ctx context.Context) []assistantwire.TaskView {
	loc, now := c.host.Location(ctx), time.Now()
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return nil
	}
	defer sc.Mu.Unlock()
	out := make([]assistantwire.TaskView, 0, len(sc.Tasks))
	for _, t := range sc.Tasks {
		at := t.At
		if t.Repeat == RepeatInterval || t.Repeat == RepeatCron {
			at = t.Next(now, loc)
		}
		out = append(out, assistantwire.TaskView{ID: t.ID, Label: t.Label(), Repeat: t.Repeat, Enabled: t.Enabled, At: at, EveryMinutes: t.EveryMinutes,
			MachineID: t.MachineID, ExecutionMachineID: t.ExecutionMachineID, RunMachineID: t.RunMachineID, RunSessionID: t.RunSessionID, Push: t.Push})
	}
	return out
}

// TasksView is the list as the app sees it: next runs filled in (a cron task's next few too, and its expression in words
// in the request's language), one-offs that already ran left out. Empty while the schedule can't be read: the routes
// check scheduleReadable first.
func (c *Component) TasksView(ctx context.Context, keep func(Task) bool) []Task {
	sc := c.LoadSchedule(ctx)
	ctx = c.host.WithTaskViewMemo(ctx)
	loc, lang := c.host.Location(ctx), c.host.Models().RequestCtxLang(ctx)
	machine := c.host.SettingsMachineID(ctx)
	now := time.Now()
	_, supportsSkip := c.host.Store().(scheduleSkipStore)
	sc.Mu.Lock()
	tasks := slices.Clone(sc.Tasks)
	sc.Mu.Unlock()
	out := []Task{}
	for _, t := range tasks {
		if t.Done() || (keep != nil && !keep(t)) {
			continue
		}
		t.NextRun = t.Next(now, loc)
		t.NextRun = schedulebackoff.ClampNext(t.Enabled, t.NextRun, t.FailureBackoffUntil, now)
		if !t.skipMatches(loc) {
			t.clearSkip()
		}
		t.CanSkipNext = supportsSkip && t.skippableOccurrence(t.NextRun, now)
		if !t.SkipNextAt.IsZero() {
			t.CanSkipNext = supportsSkip && t.SkipNextAt.After(now)
		}
		t.SkipNextZone = "" // only the scheduler needs the zone in which the owner marked the skip
		if t.Repeat == RepeatCron {
			if r, err := ParseCron(t.Cron); err == nil {
				t.CronText = r.Text(lang)
				if t.Enabled {
					t.NextRuns = r.NextRuns(now, loc, CronRuns)
				}
			}
		}
		if t.MachineID == "" {
			t.MachineID = machine
		}
		t.Launcher, t.Model, t.Effort = "", "", ""
		if record, err := c.host.Models().ModelRecord(ctx, "task."+t.ID); err == nil {
			t.Launcher = strings.TrimPrefix(record.Binding.Provider, "launcher.")
			t.Model, t.Effort, t.ModelRevision = record.Binding.Model, record.Binding.Effort, record.Revision
		} else {
			t.ExecutionError = err.Error()
		}
		if ex, err := c.TaskExecution(ctx, t, false); err == nil {
			t.Execution = &ex
		} else {
			t.ExecutionError = err.Error()
		}
		// The apps show last_run with last_status: the time of the run that status is of, not of one still starting.
		t.LastRun, t.StatusRun = t.LastShown(), time.Time{}
		out = append(out, t)
	}
	return out
}

func (c *Component) TaskView(ctx context.Context, id string) (Task, bool) {
	tasks := c.TasksView(ctx, func(t Task) bool { return t.ID == id })
	if len(tasks) > 0 {
		return tasks[0], true
	}
	return Task{}, false
}

// Clients that omit cron may represent an existing cron task as a one-off.
// Keep its saved rule in both input discovery and the eventual edit.
func keepLegacyCronRule(saved Task, draft *Task, hasCron bool) {
	if !hasCron && saved.Repeat == RepeatCron {
		draft.Repeat, draft.Cron, draft.At = saved.Repeat, saved.Cron, saved.At
		draft.Time, draft.Weekdays, draft.EveryMinutes = "", nil, 0
	}
}

// decodeTaskEdit fills sparse requests from the editable fields of the saved task.
func decodeTaskEdit(raw map[string]json.RawMessage, old Task) (Task, error) {
	fields := map[string]any{
		"title": old.Title, "prompt": old.Prompt, "repeat": old.Repeat, "enabled": old.Enabled,
		"at": old.At, "time": old.Time, "weekdays": old.Weekdays, "every_minutes": old.EveryMinutes,
		"cron": old.Cron, "permission_mode": old.PermissionMode, "session_id": old.SessionID,
	}
	for name := range raw {
		delete(fields, strings.ToLower(name))
	}
	for name, value := range raw {
		fields[name] = value
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return Task{}, err
	}
	var in Task
	err = json.Unmarshal(encoded, &in)
	return in, err
}

// editTask applies what the app changed (the hub's own fields and where runs go are kept; SessionID can only be
// cleared, to run in a new conversation each time). Push and Until are kept: the routes set them only when the
// body has them. A missing Until unmarshals as zero and would wipe a stored end time; null clears it.
func editTask(old, in Task, now time.Time) Task {
	t := old
	t.Title, t.Repeat, t.Enabled = in.Title, in.Repeat, in.Enabled
	// An old client may echo the approved prompt when saving metadata. Any
	// replacement is literal unless the owner uses the structured route.
	if in.Prompt != old.Prompt {
		t.SetLiteralPrompt(in.Prompt)
	}
	t.Time, t.Weekdays, t.EveryMinutes, t.Cron = in.Time, in.Weekdays, in.EveryMinutes, in.Cron
	t.PermissionMode = in.PermissionMode
	t.Launcher, t.Model, t.Effort = "", "", ""
	DisabledTransition(old, &t, now)
	if in.SessionID == "" {
		t.SessionID = ""
	}
	switch t.Repeat {
	case RepeatOnce:
		t.At = in.At
	case RepeatInterval:
		// The next run stays unless the rule changed (or the app picked a start); then one interval from now.
		every := time.Duration(t.EveryMinutes) * time.Minute
		switch {
		case !in.At.IsZero() && in.At.After(now) && !in.At.Equal(old.At) && in.At.Before(now.Add(every)):
			t.At = in.At
			t.ArmedAt = now.UTC()
		case old.Repeat != RepeatInterval || old.EveryMinutes != t.EveryMinutes || !old.At.After(now) || (!old.Enabled && t.Enabled):
			t.At = now.Add(every)
		}
	}
	return t
}

func (c *Component) ScheduleRoutes() {
	c.taskInputRoutes()
	c.host.Handle("GET /api/v1/assistant/tasks", func(w http.ResponseWriter, r *http.Request) {
		if err := c.ScheduleReadable(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		tasks := c.TasksView(i18n.With(r.Context(), c.host.RequestLang(r)), nil)
		if !requestrole.Full(r) {
			for i := range tasks {
				tasks[i].CanSkipNext, tasks[i].SkipNextToken = false, ""
			}
		}
		apierr.WriteJSON(w, map[string]any{"tasks": tasks})
	})
	// A cron expression checked before it is saved: what it is in words and when it runs next, in the user's time zone;
	// 400 with what is wrong.
	c.host.Handle("GET /api/v1/assistant/tasks/cron", func(w http.ResponseWriter, r *http.Request) {
		rule, err := ParseCron(r.URL.Query().Get("cron"))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		loc := c.host.Location(r.Context())
		apierr.WriteJSON(w, map[string]any{"cron": rule.Expr(), "text": rule.Text(c.host.RequestLang(r)), "timezone": loc.String(),
			"next_runs": rule.NextRuns(time.Now(), loc, CronRuns)})
	})
	c.host.Handle("POST /api/v1/assistant/tasks", func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		push, hasPush, err := pushIn(raw)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		inbox, _, err := inboxIn(raw)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		delivery, _, err := deliveryIn(raw)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		delete(raw, "delivery")
		now := time.Now()
		end, hasUntil, clearUntil, err := untilIn(raw["until"], now, c.host.Location(r.Context()))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		runIf, err := ParseRoutineCheck(raw["run_if"])
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if routinecheck.RefuseWrite(w, r, runIf != nil, false) {
			return
		}
		delete(raw, "run_if")
		delete(raw, "until") // not a time.Time: "30m" and a local clock time would not unmarshal
		ignoreTaskStateNote(raw)
		if err := readStructuredTaskPrompt(raw); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		var in Task
		encoded, _ := json.Marshal(raw)
		if err := json.Unmarshal(encoded, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if strings.TrimSpace(in.PageID) != "" {
			apierr.Write(w, http.StatusBadRequest, errPageRoutinePageIDFixed)
			return
		}
		t := editTask(Task{ID: "task_" + randomHex(4), CreatedAt: now.UTC()}, in, now)
		if _, rich := raw["structured_prompt"]; rich {
			t.PromptSelections = true
		}
		if !hasPush {
			push = defaultNewTaskPush(t.Repeat)
		}
		t.SessionID, t.Push, t.Inbox, t.RunIf, t.Delivery = "", push, inbox, runIf, delivery
		if err := editTaskState(&t, in, raw, now); err != nil {
			writeTaskStateError(w, err)
			return
		}
		if err := c.applyTaskSpace(r, &t, raw); err != nil { // a track of its own (schedule_space.go)
			writeTaskSpaceError(w, err)
			return
		}
		applyUntil(&t, end, hasUntil, clearUntil)
		dropStaleUntil(&t, hasUntil, now)
		if err := CheckTask(&t, now); err != nil {
			writeTaskCheckError(w, err)
			return
		}
		Rearm(Task{}, &t, now)
		if err := c.ScheduleReadable(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		edit, err := c.prepareTaskExecutionEdit(r.Context(), Task{}, &t, raw)
		if err != nil {
			writeTaskExecutionError(w, err)
			return
		}
		if err := c.validateTaskInput(r.Context(), t, edit.record); err != nil {
			apierr.Call(w, err)
			return
		}
		if err := c.commitTaskExecutionEdit(r.Context(), nil, t, edit); err != nil {
			writeTaskExecutionCommitError(w, err)
			return
		}
		c.BroadcastSchedule()
		v, _ := c.TaskView(i18n.With(r.Context(), c.host.RequestLang(r)), t.ID)
		apierr.WriteJSON(w, map[string]any{"task": v})
	})
	editTaskRoute := func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		// The end time does not depend on the task list. Read it before the lock, so a bad value never
		// waits on the scheduler, and a settings read never holds that lock.
		now := time.Now()
		end, hasUntil, clearUntil, err := untilIn(raw["until"], now, c.host.Location(r.Context()))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		runIf, err := ParseRoutineCheck(raw["run_if"])
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		_, hasRunIf := raw["run_if"]
		delete(raw, "run_if")
		delete(raw, "until") // not a time.Time: "30m" and a local clock time would not unmarshal
		delivery, hasDelivery, err := deliveryIn(raw)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		delete(raw, "delivery")
		ignoreTaskStateNote(raw)
		mayBeMain := c.mayBeMainNow(r.Context())
		sc, err := c.LockedSchedule(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		i := sc.IndexLocked(r.PathValue("id"))
		if i < 0 {
			sc.Mu.Unlock()
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-schedule.gone"))
			return
		}
		old := sc.Tasks[i]
		sc.Mu.Unlock()
		if hasRunIf && routinecheck.RefuseWrite(w, r, runIf != nil, sameRoutineCheck(old.RunIf, runIf)) {
			return
		}
		if pidRaw, hasPageID := raw["page_id"]; hasPageID {
			var pid string
			if err := json.Unmarshal(pidRaw, &pid); err != nil || strings.TrimSpace(pid) != old.PageID {
				apierr.Write(w, http.StatusBadRequest, errPageRoutinePageIDFixed)
				return
			}
		}
		if err := readStructuredTaskPrompt(raw); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		in, err := decodeTaskEdit(raw, old)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		_, hasCron := raw["cron"]
		keepLegacyCronRule(old, &in, hasCron)
		t := editTask(old, in, now)
		if _, rich := raw["structured_prompt"]; rich {
			t.PromptSelections = true
		}
		if hasRunIf {
			t.RunIf = runIf
		}
		if err := editTaskState(&t, in, raw, now); err != nil {
			writeTaskStateError(w, err)
			return
		}
		if err := c.applyTaskSpace(r, &t, raw); err != nil { // moved to another track (schedule_space.go)
			writeTaskSpaceError(w, err)
			return
		}
		push, has, err := pushIn(raw)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if has { // an app that does not know the field leaves it out: the task keeps its push
			t.Push = push
		}
		if mode, has, err := inboxIn(raw); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		} else if has { // and its inbox setting
			t.Inbox = mode
		}
		if hasDelivery { // and its thread delivery anchor
			t.Delivery = delivery
		}
		if v, ok := raw["facts"]; ok { // and its facts: set only when the body has them
			if err := json.Unmarshal(v, &t.Facts); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		}
		if v, ok := raw["report"]; ok { // and whether it is a daily report, the same way
			if err := json.Unmarshal(v, &t.Report); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		}
		applyUntil(&t, end, hasUntil, clearUntil)
		dropStaleUntil(&t, hasUntil, now)
		if err := CheckTask(&t, now); err != nil {
			writeTaskCheckError(w, err)
			return
		}
		Rearm(old, &t, now)
		// A metadata edit keeps the approved source even when the hub
		// cannot currently tell whether that conversation is the main chat.
		if !t.PromptSelections || taskInputEditNeedsValidation(old, t) {
			isolateScheduledConversation(&t, mayBeMain)
		}
		edit, err := c.prepareTaskExecutionEdit(r.Context(), old, &t, raw)
		if err != nil {
			writeTaskExecutionError(w, err)
			return
		}
		if t.PromptSelections && (edit.record != nil || taskInputEditNeedsValidation(old, t)) {
			if err := c.validateTaskInput(r.Context(), t, edit.record); err != nil {
				apierr.Call(w, err)
				return
			}
		}
		if err := c.commitTaskExecutionEdit(r.Context(), &old, t, edit); err != nil {
			writeTaskExecutionCommitError(w, err)
			return
		}
		if t.PageID != "" {
			if st, ok := c.host.RoutinePages(); ok {
				if p, err := st.AssistantPage(r.Context(), t.PageID); err == nil {
					if p.Status == db.AssistantPageDraft {
						c.host.RedrawPageOffer(r.Context(), p, nil)
					} else {
						c.host.PageContentChanged(p.ID)
					}
				}
			}
		}
		c.BroadcastSchedule()
		v, _ := c.TaskView(i18n.With(r.Context(), c.host.RequestLang(r)), t.ID)
		apierr.WriteJSON(w, map[string]any{"task": v})
	}
	c.host.Handle("PUT /api/v1/assistant/tasks/{id}", editTaskRoute)
	c.host.Handle(assistantwire.RoutePatchTask, editTaskRoute)
	c.host.Handle("DELETE /api/v1/assistant/tasks/{id}", c.deleteTaskRoute)
	c.host.Handle("POST /api/v1/assistant/tasks/{id}/run", c.runTaskRoute)
	c.host.Handle("POST /api/v1/assistant/tasks/{id}/skip-next", c.skipNextRoute)
	c.host.Handle("DELETE /api/v1/assistant/tasks/{id}/skip-next", c.skipNextRoute)
	c.host.Handle("POST /api/v1/assistant/tasks/{id}/fresh", func(w http.ResponseWriter, r *http.Request) {
		t, ok, err := c.ForgetConversation(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-schedule.gone"))
			return
		}
		apierr.WriteJSON(w, map[string]any{"task": t})
	})
	c.host.Handle("GET /api/v1/assistant/runs", func(w http.ResponseWriter, r *http.Request) {
		sc, err := c.LockedSchedule(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		runs := make([]ScheduleRun, 0, len(sc.Runs))
		for i := len(sc.Runs) - 1; i >= 0; i-- { // newest first
			if ref := r.URL.Query().Get("ref"); ref == "" || sc.Runs[i].RefID == ref {
				runs = append(runs, sc.Runs[i])
			}
		}
		sc.Mu.Unlock()
		lang := c.host.RequestLang(r)
		for i := range runs {
			if runs[i].QuietBriefingSkip() {
				runs[i].Error = quietBriefingReason(lang)
			}
		}
		apierr.WriteJSON(w, map[string]any{"runs": runs})
	})

	// The two lists app builds from before 2026-10-31 read and write (a task's JSON is a superset of both):
	// routines are the daily tasks; follow-ups the once and interval ones, by their next run.
	c.host.Handle("GET /api/v1/assistant/routines", func(w http.ResponseWriter, r *http.Request) {
		if err := c.ScheduleReadable(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"routines": c.TasksView(r.Context(), func(t Task) bool { return t.Repeat == RepeatDaily })})
	})
	c.host.Handle("PUT /api/v1/assistant/routines", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Routines []Task `json:"routines"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		now := time.Now()
		sc, err := c.LockedSchedule(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		var out []Task
		old := map[string]Task{}
		for _, t := range sc.Tasks {
			if t.Repeat == RepeatDaily {
				old[t.ID] = t
			} else {
				out = append(out, t)
			}
		}
		kept := map[string]bool{}
		for _, rt := range in.Routines {
			prev, ok := old[rt.ID]
			if !ok {
				if strings.TrimSpace(rt.PageID) != "" {
					sc.Mu.Unlock()
					apierr.Write(w, http.StatusBadRequest, errPageRoutinePageIDFixed)
					return
				}
				prev = Task{ID: "rt_" + randomHex(4), CreatedAt: now.UTC()}
			} else {
				if strings.TrimSpace(rt.PageID) != "" && strings.TrimSpace(rt.PageID) != prev.PageID {
					sc.Mu.Unlock()
					apierr.Write(w, http.StatusBadRequest, errPageRoutinePageIDFixed)
					return
				}
				kept[prev.ID] = true
			}
			rt.Repeat, rt.Launcher, rt.Model, rt.PermissionMode, rt.Effort, rt.SessionID = RepeatDaily, prev.Launcher, prev.Model, prev.PermissionMode, prev.Effort, prev.SessionID
			t := editTask(prev, rt, now)
			if err := CheckTask(&t, now); err != nil {
				sc.Mu.Unlock()
				writeTaskCheckError(w, err)
				return
			}
			if ok {
				Rearm(prev, &t, now)
			} else {
				Rearm(Task{}, &t, now)
			}
			// Only the task endpoint can change the run settings of a task
			// whose saved prompt has selections, including replacing that prompt.
			if prev.PromptSelections && taskInputEditNeedsValidation(prev, t) {
				sc.Mu.Unlock()
				apierr.Write(w, http.StatusBadRequest, ErrTaskSelectionsOwner)
				return
			}
			out = append(out, t)
		}
		var droppedPageRoutines []string
		for id, prev := range old {
			if prev.PageID != "" && !kept[id] {
				droppedPageRoutines = append(droppedPageRoutines, id)
			}
		}
		err = c.SaveLocked(sc, out)
		sc.Mu.Unlock()
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		for _, id := range droppedPageRoutines {
			c.host.PageRoutineUnbound(r.Context(), id)
		}
		c.BroadcastSchedule()
		apierr.WriteJSON(w, map[string]any{"routines": c.TasksView(r.Context(), func(t Task) bool { return t.Repeat == RepeatDaily })})
	})
	c.host.Handle("POST /api/v1/assistant/routines/{id}/run", c.runTaskRoute)
	c.host.Handle("GET /api/v1/assistant/followups", func(w http.ResponseWriter, r *http.Request) {
		if err := c.ScheduleReadable(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		list := c.TasksView(r.Context(), func(t Task) bool { return t.Repeat != RepeatDaily && t.Enabled })
		for i := range list {
			list[i].At = list[i].NextRun
		}
		sort.Slice(list, func(i, j int) bool { return list[i].At.Before(list[j].At) })
		apierr.WriteJSON(w, map[string]any{"followups": list})
	})
	c.host.Handle("POST /api/v1/assistant/followups/{id}/run", c.runTaskRoute)
	c.host.Handle("DELETE /api/v1/assistant/followups/{id}", c.deleteTaskRoute)
}

func (c *Component) deleteTaskRoute(w http.ResponseWriter, r *http.Request) {
	ok, err := c.DeleteTask(r.Context(), r.PathValue("id"))
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	if !ok {
		apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-schedule.gone"))
		return
	}
	apierr.WriteJSON(w, map[string]any{"ok": true})
}

// errTaskNotFound is returned by runTaskNow when no scheduled task has the given id.
var errTaskNotFound = i18n.Err("assistant-schedule.gone")

// RunTaskNow starts scheduled task id immediately at now: a one-off is marked done, a repeating task keeps its
// schedule. Returns errScheduleUnavailable / errScheduleSave on storage failure, errTaskNotFound when id is missing,
// or errTaskBusy when the task's last run is still active.
func (c *Component) RunTaskNow(ctx context.Context, id string, now time.Time) (proto.Session, error) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return proto.Session{}, err
	}
	i := sc.IndexLocked(id)
	var t Task
	if i >= 0 {
		t = sc.Tasks[i]
		tasks := slices.Clone(sc.Tasks)
		schedulebackoff.Reset(&tasks[i].DeterministicFails, &tasks[i].FailureBackoffUntil) // Run-now clears the backoff
		// A manual run is admitted durably too, including repeating tasks: its result must own the latest
		// status, and a storage outage must not dispatch work from an unpersisted run marker.
		tasks[i].Started(now)
		if t.Repeat == RepeatOnce {
			tasks[i].Enabled = false
		}
		if err := c.SaveLocked(sc, tasks); err != nil {
			sc.Mu.Unlock()
			return proto.Session{}, err
		}
	}
	sc.Mu.Unlock()
	if i < 0 {
		return proto.Session{}, errTaskNotFound
	}
	c.BroadcastSchedule()
	return c.RunTask(t, now, now, true, false)
}

// runTaskRoute is "Run now": the task runs now; a one-off is then done, a repeating one keeps its schedule.
func (c *Component) runTaskRoute(w http.ResponseWriter, r *http.Request) {
	sess, err := c.RunTaskNow(r.Context(), r.PathValue("id"), time.Now())
	switch {
	case errors.Is(err, ErrScheduleUnavailable), errors.Is(err, ErrScheduleSave):
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	case errors.Is(err, errTaskNotFound):
		apierr.Write(w, http.StatusNotFound, err)
		return
	case errors.Is(err, ErrTaskBusy):
		apierr.Write(w, http.StatusConflict, i18n.Err("assistant-schedule.busy_wait"))
		return
	case err != nil:
		apierr.Call(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"session_id": sess.SessionID, "machine_id": sess.MachineID})
}

// SendingCount is how many tasks' runs are being sent right now (the idle check waits for none).
func (c *Component) SendingCount() int {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	return len(c.sched.Sending)
}

// WaitInflight waits for the runs the scheduler started to record their result (the shutdown's drain).
func (c *Component) WaitInflight() { c.sched.Inflight.Wait() }

// InflightCount is how many runs the scheduler started have not recorded their result yet.
func (c *Component) InflightCount() int64 { return c.sched.InflightCount.Load() }

// PeekSchedule returns the schedule's tasks, runs, and active sending flags without triggering loadSchedule's legacy
// migration write. Read-only discovery and grant checks use this so checking whether a caller is a page routine never
// mutates stored settings.
func (c *Component) PeekSchedule(ctx context.Context) (tasks []Task, runs []ScheduleRun, sending map[string]bool, err error) {
	sc := &c.sched
	sc.Mu.Lock()
	if sc.Loaded {
		tasks = slices.Clone(sc.Tasks)
		runs = slices.Clone(sc.Runs)
		if len(sc.Sending) > 0 {
			sending = make(map[string]bool, len(sc.Sending))
			for k, v := range sc.Sending {
				if v {
					sending[k] = true
				}
			}
		}
		sc.Mu.Unlock()
		return tasks, runs, sending, nil
	}
	sc.Mu.Unlock()

	st := c.host.Store()
	if st == nil {
		return nil, nil, nil, nil
	}
	ok, err := st.Setting(ctx, TasksKey, &tasks)
	if err != nil {
		return nil, nil, nil, ErrScheduleUnavailable
	}
	if !ok || len(tasks) == 0 {
		return nil, nil, nil, nil
	}
	hasPageTask := false
	for _, t := range tasks {
		if t.PageID != "" {
			hasPageTask = true
			break
		}
	}
	if !hasPageTask {
		return tasks, nil, nil, nil
	}
	if _, err := st.Setting(ctx, RunsKey, &runs); err != nil {
		return nil, nil, nil, ErrScheduleUnavailable
	}
	return tasks, runs, nil, nil
}
