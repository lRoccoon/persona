package book

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type TodoSpace struct {
	MachineID string    `json:"machine_id"`
	Space     string    `json:"space"`
	LinkedAt  time.Time `json:"linked_at"`
}

type TodoAgent struct {
	MachineID   string     `json:"machine_id"`
	SessionID   string     `json:"session_id"`
	LinkedAt    time.Time  `json:"linked_at"`
	ReleasedAt  *time.Time `json:"released_at,omitempty"`
	Title       string     `json:"title"`
	Cwd         string     `json:"cwd"`
	Agent       string     `json:"agent"`
	StartError  string     `json:"start_error,omitempty"`
	Source      string     `json:"source"`
	Via         string     `json:"via,omitempty"`
	DismissedAt *time.Time `json:"dismissed_at,omitempty"`

	// A resume check begun before this binding was observed running, resumable or closed cannot supply a terminal.
	ResumeInvalidatedAt time.Time `json:"-"`
}

// TodoResponsible is an external responsible party on a to-do (#12712).
type TodoResponsible = db.TodoResponsible

type HistoricalTodo struct {
	Agents []TodoAgent         `json:"-"`
	Brief  *briefs.Entry       `json:"-"`
	Head   db.TaskBriefHeader  `json:"-"`
	Link   db.TaskBriefTodoRow `json:"-"`
	Stage  *stages.TodoStage   `json:"-"`
}

type Todo struct {
	Terminal                             *db.TodoTerminalHeader            `json:"-"`
	HistoryHeader                        bool                              `json:"-"`
	Historical                           *HistoricalTodo                   `json:"-"`
	assistantwire.TodoCategoryAssignment                                   // legacy To-dos read metadata, filled in only for the owner
	CriterionObservations                []assistantwire.CriterionArtifact `json:"-"`

	// GoalReview is read-only. Null clears an earlier goal projection when scope gains formal criteria.
	GoalReview *assistantwire.TodoGoalReview `json:"goal_review"`

	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Notes     string     `json:"notes"`
	DoneAt    *time.Time `json:"done_at"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	// Origin: the assistant conversation that opened it as a task; PlanID: the plan it came from (#930,
	// docs/assistant/unified-entry.md). Empty for a todo made by hand.
	Origin string `json:"origin,omitempty"`
	PlanID string `json:"plan_id,omitempty"`
	// StartError: a task whose agent did not start ends done with why (#1077); reopening clears it.
	StartError string `json:"start_error,omitempty"`
	// DoneBy is "auto" for the hub's completion judgment, "review" for supervisor acceptance, or "cancelled" for
	// cancellation, with DoneReason; ReopenedAt: when it was last reopened after it was done.
	DoneBy     string     `json:"done_by,omitempty"`
	DoneReason string     `json:"done_reason,omitempty"`
	ReopenedAt *time.Time `json:"reopened_at,omitempty"`
	// CancelledAt: when the task was cancelled; CancelledReason: why it was cancelled (#2272).
	CancelledAt        *time.Time  `json:"cancelled_at,omitempty"`
	CancelledReason    string      `json:"cancelled_reason,omitempty"`
	DirectCancel       bool        `json:"-"` // raw DoneBy was db.DoneByCancelled before wire DoneBy rewrite
	HasDismissedAgents bool        `json:"-"` // soft-unlinked agent rows stripped by formatTodo
	Spaces             []TodoSpace `json:"spaces"`
	Agents             []TodoAgent `json:"agents"`
	// Quiet: a task from the main conversation while assistant.main_tasks_quiet was on (#1731,
	// docs/assistant/unified-entry.md "Quiet tasks"): no pushes, Live Activity or task badges for its agents; the main
	// conversation is told instead (quiet.go). Set when it is made, never changed.
	Quiet bool `json:"quiet"`
	// Supervision: the task's ledger when the main conversation handed it out and follows it up (#3124,
	// supervise.go); nil for any other todo. Clients that do not know it show the todo as ever.
	Supervision *Supervision `json:"supervision,omitempty"`
	// RolePipeline is the compact stage state while the collaboration_roles Labs switch is on; nil while it is off,
	// for a to-do with no pipeline, and on hubs before it.
	RolePipeline *assistantwire.RolePipelineSummary `json:"role_pipeline,omitempty"`
	// Phase and WaitState come from the task stage ledger. They are present in
	// either to-do mode once the task uses structured runtime reports.
	Phase               assistantwire.TaskPhase      `json:"phase,omitempty"`
	WaitState           *assistantwire.TaskWaitState `json:"wait_state,omitempty"`
	RuntimeAt           time.Time                    `json:"-"`
	RuntimeObservedWait bool                         `json:"-"`
	RuntimeBlock        *stages.TaskRuntimeBlock     `json:"-"`
	// Stage is how far its work got (plan through verify). Readers see the recorded stage advanced by
	// pull request and delivery observations. PRURL is the task's current pull request.
	Stage    string               `json:"stage,omitempty"`
	PRURL    string               `json:"pr_url,omitempty"`
	PRStatus *stages.TodoPRStatus `json:"pr_status,omitempty"`
	// OtherPRs: the observed facts of its earlier PRs (PRs), newest first (#7935); the apps show each open one.
	OtherPRs      []stages.TodoPRStatus `json:"other_prs,omitempty"`
	StageKind     string                `json:"stage_kind,omitempty"` // code or general; absent on older hubs
	StageDone     bool                  `json:"stage_done,omitempty"` // closed, nothing left to deploy: Done ends the strip (stageDone, set by formatTodo, #11590)
	StageVerified bool                  `json:"-"`                    // explicit acceptance, kept with the stage setting
	PlanPending   bool                  `json:"-"`                    // a live plan-approval card; never persisted as progress
	// PRs are the earlier PRs its agents named before PRURL, newest last (stages.TodoStage.PRs): the Inbox links
	// a comment on any of them to the task (inbox_task_links.go, #6507). Not sent to the apps.
	PRs []string `json:"-"`
	// Delivery: how far its finished work went out, and while short of live where it is held and who can unhold it
	// (delivery.go, #3306); nil until judged.
	Delivery *stages.TodoDelivery `json:"delivery,omitempty"`
	// Check: the hub's latest automatic completion judgment of its work, while still current (task_check.go, #3180); nil
	// until judged, and again once it is reopened or one of its agents starts a new turn. Clients that do not know it
	// show the todo as ever.
	Check *TodoCheck `json:"check,omitempty"`
	// ResultReport is an optional read projection for one completed turn waiting to be reported.
	ResultReport *assistantwire.TaskResultReport `json:"result_report,omitempty"`
	// Thread: the chat thread the todo is bound to (#5279, todo_thread.go); nil while it has none.
	Thread *TodoThread `json:"thread,omitempty"`
	// Source: where the todo was asked for when that is another chat (#6146, todo_source.go): the outcome is told
	// there once; nil for any other todo.
	Source *db.TodoSource `json:"source,omitempty"`
	// Responsible: an external responsible party that is not a Persona-started agent (#12712, todo_responsible.go):
	// a long-running session or a person; nil while none is set.
	Responsible *TodoResponsible `json:"responsible,omitempty"`
	// Audience: optional routing hint distinguishing human-facing deliverables ("human") from autonomous engineering
	// tasks ("autonomous"); omitted when unset (#14619).
	Audience string `json:"audience,omitempty"`
	// DirectionID: optional organizational direction membership, decoupled from runtime supervision.supervisor and
	// origin; omitted when unset (#14660).
	DirectionID     string `json:"direction_id,omitempty"`
	DirectionStored bool   `json:"-"`
	// ConversationID: optional originating conversation linked to this to-do (1:N, supporting cross-direction rooms),
	// decoupled from origin, direction_id, supervision, and todo_agents; omitted when unset (#21058).
	ConversationID string `json:"conversation_id,omitempty"`
	// ResourceLock names an exclusive host-scoped lock (e.g. "docker-pg16") held across the task's active run.
	ResourceLock string `json:"resource_lock,omitempty"`
	// ToolEnv carries per-task validated tool version/binary env overrides (e.g. YCT_DEVELOPER_BIN).
	ToolEnv map[string]string `json:"tool_env,omitempty"`
	// WaitingKind and WaitingOn: optional structured waiting-on state on the to-do, distinct from interaction-card
	// execution_wait_actor and automated dependency blockers; omitted when unset (#21058).
	WaitingKind string `json:"waiting_kind,omitempty"`
	WaitingOn   string `json:"waiting_on,omitempty"`
	SplitFrom   string `json:"split_from,omitempty"`
	MergedInto  string `json:"merged_into,omitempty"`
	// CoveredBy names the open task already carrying this task's remaining work (#31238); set through
	// task_review when the covered_by_task setting is on. It does not close or merge this task.
	CoveredBy string `json:"covered_by,omitempty"`
	// ItemType: stored explicit 2-type classification ("personal" or "task"), or "" when unset (#15758).
	// The list projection emits the classification on listedTodo.
	ItemType string `json:"-"`
	// When it is due (DueAt a moment, DueDate a day "2006-01-02" in the user's time zone; at most one), when the phone
	// is reminded of it and whether it was, and its priority ("" normal, high, low): #1683, todo_plan.go. Clients that do
	// not know them show the todo as ever.
	DueAt                 *time.Time `json:"due_at,omitempty"`
	DueDate               string     `json:"due_date,omitempty"`
	RemindAt              *time.Time `json:"remind_at,omitempty"`
	RemindedAt            *time.Time `json:"reminded_at,omitempty"`
	Depth                 string     `json:"depth,omitempty"`
	Priority              string     `json:"priority,omitempty"`
	OwnerRequested        bool       `json:"owner_requested,omitempty"`
	OwnerPriorityOverride bool       `json:"owner_priority_override,omitempty"`
	// Project: the slug of the knowledge-base project it belongs to (#2581, todo_project.go); the apps group open
	// todos by it. Clients that do not know it show the todo as ever.
	Project string `json:"project,omitempty"`
	// Kind: "concern" for something the owner raised in the main conversation (#3561, concerns.go), which closes only
	// once its outcome was reported to them; left out for a to-do or a task. Set when it is made, never changed.
	Kind string `json:"kind,omitempty"`
	// SeenAt: when the owner last looked at it in Just finished, by Got it or by opening it (#5707, todo_seen.go); a to-do
	// seen since it got there is filed under Done (todo_triage.go). Absent when never seen.
	SeenAt *time.Time `json:"seen_at,omitempty"`
	// AutoSeenUndone: internal undo guard set when the owner explicitly calls DELETE /api/v1/todos/{id}/seen (#14639).
	// Never emitted on the wire.
	AutoSeenUndone bool `json:"-"`
	// RestoredAt: when the owner last brought it back from Inactive; SomedayUntil: when a to-do the owner put off to
	// Someday comes back, the year 9999 for no date (#10226, todo_marks.go). Absent when never restored, and while not
	// put off. Clients that do not know them show the to-do as ever.
	RestoredAt   *time.Time `json:"restored_at,omitempty"`
	SomedayUntil *time.Time `json:"someday_until,omitempty"`
	// InboxItem is the Inbox row it was made from (#6480); the to-do's page opens that row. Empty for any other to-do.
	InboxItem string `json:"inbox_item,omitempty"`
	// PartOf: the to-do whose request this one is a piece of; After: the pieces of that request it waits for
	// (todo_pieces.go, docs/assistant/todos.md "Requests in pieces"). Both empty for a to-do that is no piece. Clients
	// that do not know them show the to-do as ever.
	PartOf               string   `json:"part_of,omitempty"`
	After                []string `json:"after,omitempty"`
	RequireAcceptedAfter bool     `json:"require_accepted_after,omitempty"`
	// Brief: what was asked when the work was handed out, with its log, and Lineage: the to-dos that carried the work
	// (#3822, task_brief.go). Filled in where the apps read the to-dos (withBrief); absent for a to-do with no brief.
	Brief   *briefs.TaskBrief `json:"brief,omitempty"`
	Lineage []LineageStep     `json:"lineage,omitempty"`
	// Images are metadata and private media URLs only. The storeless service keeps their bytes separately; a database
	// reload reconstructs the same metadata without reading those bytes in the to-do list.
	Images []TodoImage `json:"images,omitempty"`
	// StateRevision is the monotonic server-owned revision advanced on every committed edit or lifecycle transition (#39867).
	StateRevision int64 `json:"state_revision,omitempty"`
	// ExternalRun is the opt-in generic workflow-run binding (#16160); nil unless one is linked. It is additive to
	// older clients, and no row without one changes shape.
	ExternalRun                 *assistantwire.TodoExternalRun     `json:"external_run,omitempty"`
	assistantwire.TodoLifecycle                                    // shared overviewdigest.LifecycleRows projection; promotes lifecycle_state/review_at/expires_at/last_reviewed_at
	ImageData                   map[string][]byte                  `json:"-"`
	MergeTrain                  map[string]stages.MergeTrainTiming `json:"-"`
}

// taskOf is the task (a todo opened from an assistant conversation, still open) the agent mid/sid works for.
// Cancelled reports whether the task is cancelled (by review, cancellation marker, or interaction). A legacy cancellation
// is the compatible review marker plus its supervision verdict (#5732), or a failed start its supervisor cancelled after
// it failed, from before #5322 closed one at the review (projection.CancelledFailedStart, #24264).
func (t Todo) Cancelled() bool {
	v := t.Supervision
	if t.CancelledAt != nil || t.DoneBy == db.DoneByCancelled || v == nil || v.StateOf(t) != ReviewCancelled {
		return t.CancelledAt != nil || t.DoneBy == db.DoneByCancelled
	}
	last := v.Reviews[max(len(v.Reviews), 1)-1:] // the ledger's last review; none when it has none
	return t.DoneBy == db.DoneByReview || len(last) == 1 &&
		projection.CancelledFailedStart(t.StartError, t.DoneBy, t.DoneAt, last[0].Verdict, last[0].At)
}

// FailedStart: its agent did not start, and it still waits on the owner. Such a to-do is stored done with its
// start_error (#1077, failTodo), but nothing was done: the To-dos SOP keeps it open (todo-status-sop.md rule 1), a
// retry or a plan's todo_id reopens it, and the assistant's snapshot counts it open while the app does. A cancelled one
// is closed for good.
func (t Todo) FailedStart() bool {
	return t.DoneAt != nil && t.StartError != "" && !t.Cancelled()
}

func (t Todo) HasPriorAgentRound() bool {
	return taskapp.HasPriorAgentRound(len(t.Agents), func(i int) (string, bool, bool) {
		return t.Agents[i].SessionID, t.Agents[i].DismissedAt != nil, t.Agents[i].StartError != ""
	})
}

func (t Todo) HasPriorNonReviewWorker() bool {
	return taskapp.HasPriorNonReviewWorker(len(t.Agents), func(i int) (string, bool, bool, bool) {
		return t.Agents[i].SessionID, t.Agents[i].DismissedAt != nil, t.Agents[i].StartError != "", t.Agents[i].Source == SourceReview
	})
}

func (t Todo) FollowUpStartFailed() bool { return t.FailedStart() && t.HasPriorAgentRound() }

// ClosedForGood: done (by hand, by the hub's judge or a review) or cancelled, and not a failed start that still waits
// on the owner. Only such a to-do is refused as "already done" where a failed start is taken up again.
func (t Todo) ClosedForGood() bool {
	return t.DoneAt != nil && !t.FailedStart()
}

// AgentAborted reports whether the agent (machineID, sessionID) was let go, replaced or reassigned.
func (t Todo) AgentAborted(machineID, sessionID string) bool {
	for _, a := range t.Agents {
		if a.MachineID == machineID && a.SessionID == sessionID {
			return a.ReleasedAt != nil || a.DismissedAt != nil
		}
	}
	return false
}

func (t *Todo) ApplyCompletion(doneAt *time.Time, doneBy, doneReason, startError string) {
	t.DoneAt, t.DoneBy, t.DoneReason, t.StartError = doneAt, doneBy, doneReason, startError
}

func (a TodoAgent) Active() bool { return a.ReleasedAt == nil && a.DismissedAt == nil }

// Predecessor is the agent that work going on with a to-do takes over from: of agents, the last one linked that is still
// at work, else the last one linked. false: there is none.
func Predecessor(agents []TodoAgent) (picked TodoAgent, found bool) {
	for _, a := range agents {
		if a.Active() {
			if !found || !picked.Active() || a.LinkedAt.After(picked.LinkedAt) {
				picked, found = a, true
			}
		} else if !found || (!picked.Active() && a.LinkedAt.After(picked.LinkedAt)) {
			picked, found = a, true
		}
	}
	return picked, found
}

type SessionRef = assistantwire.SessionRef

// TodoImage is the metadata an app needs to draw a to-do's picture and fetch its bytes privately. In particular it
// never carries Data or a path on the manager or target machine.
type TodoImage struct {
	ID     string `json:"id"`
	Mime   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	URL    string `json:"url"`
	Name   string `json:"name,omitempty"`
	Size   int    `json:"size,omitempty"`
}

// The chat thread a todo is bound to (#5279, docs/assistant/todos.md "Chat thread").
type TodoThread = db.TodoThread

// VisualLink is one preview, recording, dashboard, diff, or report direct link (http/https only).
type VisualLink = proto.TodoCardLink

// TodoCheck is the hub's latest automatic completion judgment of a task (Todo.Check): Verdict one of done, not_done,
// waiting, needs_user, undelivered, unsure; Reason the judge's one line ("" when it gave none); At when it was judged;
// WorkSince the start of the stretch of work it judged.
type TodoCheck = assistantwire.TaskCheck

// IsConcern: t is a concern.
func (t Todo) IsConcern() bool { return t.Kind == db.KindConcern }

func TaskRepositoryAgentLinkedAt(todo Todo, machine, session string) time.Time {
	if todo.DoneAt == nil && !todo.Cancelled() {
		for _, a := range todo.Agents {
			if a.MachineID == machine && a.SessionID == session && a.ReleasedAt == nil && a.DismissedAt == nil {
				return a.LinkedAt
			}
		}
	}
	return time.Time{}
}

// OwnCopy is a copy of *p of its own; nil for nil.
func OwnCopy[T any](p *T) *T {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// LineageStep is one to-do of a brief's lineage: who worked on it, from when to when, and why it stopped ("" while it
// goes on). Continues is the to-do it took the work over from.
type LineageStep struct {
	TodoID    string     `json:"todo_id"`
	Title     string     `json:"title,omitempty"`
	Agent     string     `json:"agent,omitempty"`
	Machine   string     `json:"machine,omitempty"`
	Session   string     `json:"session_id,omitempty"`
	Started   time.Time  `json:"started"`
	Ended     *time.Time `json:"ended,omitempty"`
	Why       string     `json:"why,omitempty"`
	Continues string     `json:"continues,omitempty"`
	// SupersededBy: the to-do that took its work over (Why is then the reason that one gave); it may still be open,
	// when the other was split off it.
	SupersededBy string `json:"superseded_by,omitempty"`
	Current      bool   `json:"current,omitempty"` // the to-do this lineage was asked for
}

// DayLayout is how a due day is written (the API's due_date, the tools' due).
const DayLayout = "2006-01-02"

// SetPlan takes the plan of row (a stored todo, or one made in memory), the project it is in (todo_project.go), when
// the owner last saw it (todo_seen.go) and their restore and Someday (todo_marks.go).
func (t *Todo) SetPlan(row db.TodoRow) {
	t.DueAt, t.DueDate = row.DueAt, ""
	if row.DueDate != nil {
		t.DueDate = row.DueDate.UTC().Format(DayLayout)
	}
	t.Depth = row.Depth
	t.RemindAt, t.RemindedAt, t.Priority = row.RemindAt, row.RemindedAt, row.Priority
	t.OwnerRequested, t.OwnerPriorityOverride = row.OwnerRequested, row.OwnerPriorityOverride
	t.Project = row.Project
	t.Kind = row.Kind
	t.SeenAt = row.SeenAt
	t.AutoSeenUndone = row.AutoSeenUndone
	t.RestoredAt, t.SomedayUntil = row.RestoredAt, row.SomedayUntil
	t.InboxItem = row.InboxItem
	t.PartOf, t.After = row.PartOf, slices.Clone(row.After)
	t.RequireAcceptedAfter = row.RequireAcceptedAfter
	t.Responsible = todolist.CloneResponsible(row.Responsible)
	t.Audience = row.Audience
	t.DirectionID, t.DirectionStored = row.DirectionID, row.DirectionStored
	t.ConversationID = row.ConversationID
	t.WaitingKind, t.WaitingOn = row.WaitingKind, row.WaitingOn
	t.SplitFrom, t.MergedInto = row.SplitFrom, row.MergedInto
	t.CoveredBy = row.CoveredBy
	t.ItemType = row.ItemType
	t.Quiet = row.Quiet
	t.StateRevision = row.StateRevision
}

// KeepPlan writes t's plan, project and the owner's marks (seen, restored, Someday) into row: a row made in memory for a
// change that is not to them keeps them.
func (t *Todo) KeepPlan(row *db.TodoRow) {
	row.DueAt, row.DueDate = t.DueAt, nil
	if d, err := time.Parse(DayLayout, t.DueDate); err == nil {
		row.DueDate = &d
	}
	row.Depth = t.Depth
	row.RemindAt, row.RemindedAt, row.Priority = t.RemindAt, t.RemindedAt, t.Priority
	row.OwnerRequested, row.OwnerPriorityOverride = t.OwnerRequested, t.OwnerPriorityOverride
	row.Project = t.Project
	row.Kind = t.Kind
	row.SeenAt = t.SeenAt
	row.AutoSeenUndone = t.AutoSeenUndone
	row.RestoredAt, row.SomedayUntil = t.RestoredAt, t.SomedayUntil
	row.InboxItem = t.InboxItem
	row.PartOf, row.After = t.PartOf, slices.Clone(t.After)
	row.RequireAcceptedAfter = t.RequireAcceptedAfter
	row.Responsible = todolist.CloneResponsible(t.Responsible)
	row.Audience = t.Audience
	row.DirectionID, row.DirectionStored = t.DirectionID, t.DirectionStored
	row.ConversationID = t.ConversationID
	row.WaitingKind, row.WaitingOn = t.WaitingKind, t.WaitingOn
	row.SplitFrom, row.MergedInto = t.SplitFrom, t.MergedInto
	row.CoveredBy = t.CoveredBy
	row.ItemType = t.ItemType
	row.Quiet = t.Quiet
	row.StateRevision = t.StateRevision
}

// DueBy is the moment todo t is due by in loc: its due_at, or the end of its due day there; false without either.
func (t Todo) DueBy(loc *time.Location) (time.Time, bool) {
	if t.DueAt != nil {
		return *t.DueAt, true
	}
	if d, err := time.ParseInLocation(DayLayout, t.DueDate, loc); err == nil {
		return d.AddDate(0, 0, 1).Add(-time.Second), true
	}
	return time.Time{}, false
}

// Overdue: t is open and its due moment has passed.
func (t Todo) Overdue(now time.Time, loc *time.Location) bool {
	by, ok := t.DueBy(loc)
	return ok && t.DoneAt == nil && !now.Before(by)
}

// DueText is t's due date as the user reads it ("" without one): "11-12 18:00" or the day "11-12".
func (t Todo) DueText(loc *time.Location) string {
	if t.DueAt != nil {
		return t.DueAt.In(loc).Format("01-02 15:04")
	}
	if d, err := time.Parse(DayLayout, t.DueDate); err == nil {
		return d.Format("01-02")
	}
	return ""
}

// ScheduledAgent is the task Agent a scheduled check names: the latest still working on the to-do, else the latest
// primary agent binding.
func ScheduledAgent(t Todo) TodoAgent {
	for i := len(t.Agents) - 1; i >= 0; i-- {
		if a := t.Agents[i]; a.ReleasedAt == nil && a.DismissedAt == nil {
			return a
		}
	}
	return LastAgent(t)
}

// LastAgent is the primary agent that worked on t last, falling back to the last spawned binding only when no primary
// agent is attached (none: zero).
func LastAgent(t Todo) TodoAgent {
	if len(t.Agents) == 0 {
		return TodoAgent{}
	}
	for i := len(t.Agents) - 1; i >= 0; i-- {
		a := t.Agents[i]
		if a.Source != sourceSpawned && a.ReleasedAt == nil && a.DismissedAt == nil {
			return a
		}
	}
	for i := len(t.Agents) - 1; i >= 0; i-- {
		if t.Agents[i].Source != sourceSpawned {
			return t.Agents[i]
		}
	}
	return t.Agents[len(t.Agents)-1]
}
