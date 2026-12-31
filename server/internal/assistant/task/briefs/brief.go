// Package briefs owns the task brief book: its records and rules, the lock and write ordering, durability wait,
// recovery and the cross-domain ports. The stored/wire shapes are the record types below; the book is the sole writer.
//
//persona:layer application
package briefs

import (
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/todohistory"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"time"
)

// Package briefs owns the task brief book: the briefs themselves, each to-do's link to one, their locks, the order of
// the durable writes, the wait for a pending write to settle, the recovery of cold briefs and the rules that decide
// what is in effect (criteria, contract, estimate clock, overdue clock, dropped criteria).
//
// A brief is one record per piece of work, made when the work is handed out and never rewritten; its log records what
// happened afterwards. The book exposes only intent-named operations and snapshot queries; its maps and locks are
// unexported. The assistant root parses requests, calls these operations and translates errors; the cross-domain scope
// use case keeps its ordered transition around the book's write lock (see Book.LockWrite).
//
//persona:layer application

// Who started a piece of work (BriefRecord.StartedBy).
const (
	ByOwner     = "owner"     // the owner asked for it: BriefRequest is their message
	ByAssistant = "assistant" // the assistant on its own (after a supervision message, a notice, a follow-up)
	ByLeader    = "leader"    // a leader conversation, not on the owner's message
	ByRoutine   = "routine"   // a scheduled routine's run
	ByHub       = "hub"       // the hub itself (an agent that became a task, an inbox hand-off)
	ByUnknown   = "unknown"   // the conversation could not be read, or nothing says (a reconstructed brief)
)

const (
	// RequestMax is how much of the owner's message a brief keeps; the rest is behind BriefRequest's pointer.
	RequestMax = 2000
	// HandoverMax is how much of the hand-over prompt a reconstructed brief keeps.
	HandoverMax = 600
	// OriginTurns is how many turns back the conversation is read for the message that led to the hand-out.
	OriginTurns = 3
	// LogMax is the most scope changes a brief takes: past it the work is another piece of work (task_scope says so).
	LogMax = 40
	// LogMaxModelLed is the hard safety ceiling for scope updates under model_led orchestration.
	LogMaxModelLed = 100
)

// Automatic estimates are attached only to a task_plan dispatch, never to manual Agent work (#11685).
const (
	DefaultEstimateMinutes = 60
	EstimateSystemDefault  = "system_default"
	EstimateLearned        = "learned"
	EstimateOverride       = "override"
)

// Kinds of brief log entries.
const (
	EventScope       = "scope"
	EventEstimate    = "estimate"
	EventOverdue     = "overdue"
	EventDispatch    = "dispatch"
	EventCompletion  = "completion"
	EventEstimateDue = "estimate_due"
	// EventMemory: the memory entries a start of the to-do carried in its first message (memory_handoff.go).
	EventMemory = "memory"
)

// BriefCriterion states.
const (
	criterionMet       = "met"
	criterionNotMet    = "not_met"
	criterionUnchecked = "unchecked"
	criterionDropped   = "dropped"
)

// BriefRequest is the owner's message that led to a task: its words as they wrote them (cut at RequestMax, then
// Truncated), when, and where the whole of it is (the conversation and the message's id in its transcript).
type BriefRequest struct {
	Text             string    `json:"text"`
	Truncated        bool      `json:"truncated,omitempty"`
	Part             bool      `json:"part,omitempty"` // a quoted passage from the source message
	At               time.Time `json:"at"`
	Conversation     string    `json:"conversation,omitempty"`
	MessageID        string    `json:"message_id,omitempty"`
	Channel          string    `json:"channel,omitempty"`
	ChannelMessageID string    `json:"channel_message_id,omitempty"`
	// Via: the conversations that passed it on with conversation_send / conversation_new before the work was handed
	// out (the first is where the owner wrote it), oldest first; empty when the owner spoke in the conversation that
	// handed it out (relay_quote.go, #3822). Relayed words are the owner's request, never their approval of a step.
	Via []string `json:"via,omitempty"`
}

// TaskContract is the original contract on a brief or the fields changed by one scope event.
type TaskContract struct {
	WorkMode         assistantwire.WorkMode       `json:"work_mode,omitempty"`
	CompletionMode   assistantwire.CompletionMode `json:"completion_mode,omitempty"`
	WorkModeDeclared bool                         `json:"work_mode_declared,omitempty"`
}

// TaskContractInput distinguishes an omitted option from an explicitly empty enum string in a tool call.
type TaskContractInput struct {
	WorkMode       *assistantwire.WorkMode       `json:"work_mode"`
	CompletionMode *assistantwire.CompletionMode `json:"completion_mode"`
}

// BriefEvent is one entry of a brief's log. A scope change says what changed and the criteria, estimate or modes it left.
// A dispatch starts an automatic task_plan round and completion records its first active completion and actual
// minutes. Estimate_due and overdue record accepted supervisor delivery. Approval belongs only to a risky scope change.
type BriefEvent struct {
	TaskContract
	At               time.Time                           `json:"at"`
	Kind             string                              `json:"kind"`
	Todo             string                              `json:"todo_id,omitempty"`
	By               string                              `json:"by,omitempty"` // the conversation that changed it
	Change           string                              `json:"change,omitempty"`
	Why              string                              `json:"why,omitempty"`
	TitleFrom        string                              `json:"title_from,omitempty"`
	TitleTo          string                              `json:"title_to,omitempty"`
	DoneWhen         []string                            `json:"done_when,omitempty"`
	ExpectMinutes    int                                 `json:"expect_minutes,omitempty"`
	EstimateSource   string                              `json:"estimate_source,omitempty"`
	EstimateEvidence *assistantwire.TaskEstimateEvidence `json:"estimate_evidence,omitempty"`
	// Dispatch records one task_plan round (source is task_plan; round_id names it); completion records its first
	// active completion report (source is report_to_supervisor, task_review or judge) and wall-clock actual_minutes.
	Source        string        `json:"source,omitempty"`
	PlanID        string        `json:"plan_id,omitempty"`
	RoundID       string        `json:"round_id,omitempty"`
	ActualMinutes int           `json:"actual_minutes,omitempty"`
	Added         []string      `json:"added,omitempty"`
	Dropped       []string      `json:"dropped,omitempty"`
	Approval      *BriefRequest `json:"approval,omitempty"`
	DecisionID    string        `json:"decision_id,omitempty"`
	ScopeRevision time.Time     `json:"scope_revision,omitzero"`
	// Entries are the memory entries a memory event's start carried, SensitiveEntries the sensitive ones among them
	// (#13532): what the first message took of the user's memory, for the owner to check.
	Entries          []string `json:"entries,omitempty"`
	SensitiveEntries []string `json:"sensitive_entries,omitempty"`
	eventID          string   // process-local continuation rollback identity; never part of the wire or stored schema
}

// BriefCriterion is one criterion's result when the work ended: met, not_met, unchecked (nobody checked it), or dropped
// by a scope change (Change says which, ChangedAt when).
type BriefCriterion struct {
	Criterion string     `json:"criterion"`
	State     string     `json:"state"`
	Evidence  string     `json:"evidence,omitempty"`
	Change    string     `json:"change,omitempty"`
	ChangedAt *time.Time `json:"changed_at,omitempty"`
}

// BriefResult is how the work ended against its brief: each criterion, then what was done beyond it.
type BriefResult struct {
	At       time.Time        `json:"at"`
	Todo     string           `json:"todo_id,omitempty"`
	By       string           `json:"by,omitempty"` // "judge": the done judge's own acceptance; "" the supervisor's review
	Verdict  string           `json:"verdict,omitempty"`
	Criteria []BriefCriterion `json:"criteria"`
	AlsoDone []string         `json:"also_done,omitempty"`
}

// BriefRecord is the part of a brief written once (the brief column): nothing changes it afterwards.
type BriefRecord struct {
	TaskContract
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	// BriefRequest: the owner's message, nil when the work was not started on one (StartedBy says by whom) or it could not
	// be read. Trigger is what the turn that handed the work out followed instead (supervision, followup, routine,
	// conversation, notice, meeting, wake), TriggerTitle its one line; Reason is why, as whoever started it said.
	Request                     *BriefRequest                       `json:"request,omitempty"`
	StartedBy                   string                              `json:"started_by"`
	Trigger                     string                              `json:"trigger,omitempty"`
	TriggerTitle                string                              `json:"trigger_title,omitempty"`
	Reason                      string                              `json:"reason,omitempty"`
	Conversation                string                              `json:"conversation,omitempty"` // where it was handed out
	Goal                        string                              `json:"goal"`
	DoneWhen                    []string                            `json:"done_when"`
	ExpectMinutes               int                                 `json:"expect_minutes,omitempty"`
	EstimateSource              string                              `json:"estimate_source,omitempty"`
	EstimateEvidence            *assistantwire.TaskEstimateEvidence `json:"estimate_evidence,omitempty"`
	OutOfBounds                 []string                            `json:"out_of_bounds,omitempty"`
	BoundaryConstraints         *proto.BoundaryConstraints          `json:"boundary_constraints,omitempty"`
	DistinctFrom                []TaskDistinctFrom                  `json:"distinct_from,omitempty"`
	RepositoryDuplicateWarnings []string                            `json:"repository_duplicate_warnings,omitempty"`
	// Reconstructed: made later from what the to-do still had (a task from before briefs): Handover is the prompt its
	// agent was handed, which is not the owner's words, and nothing else was invented.
	Reconstructed bool   `json:"reconstructed,omitempty"`
	Handover      string `json:"handover,omitempty"`
}

// BriefState is what happened to a brief since (the state column).
type BriefState struct {
	Log    []BriefEvent `json:"log,omitempty"`
	Result *BriefResult `json:"result,omitempty"`
}

// TaskBrief is a brief as the apps get it on a to-do (brief) and on a plan's task before it starts: the record, its
// log, and what is in effect now.
type TaskBrief struct {
	history todohistory.Summary
	BriefRecord
	Log    []BriefEvent `json:"log"`
	Result *BriefResult `json:"result,omitempty"`
	// Criteria and ExpectNow are done_when and expect_minutes as the scope changes left them; ClockAt is when its
	// clock last started (the hand-out, or the latest scope change) and DueAt when it runs out; Overdue: it ran out
	// and the supervisor was told.
	Criteria  []string `json:"criteria"`
	ExpectNow int      `json:"expect_minutes_now,omitempty"`
	// WorkModeNow and CompletionModeNow are the original modes as the scope log left them.
	WorkModeNow       assistantwire.WorkMode       `json:"work_mode_now,omitempty"`
	CompletionModeNow assistantwire.CompletionMode `json:"completion_mode_now,omitempty"`
	// EstimateSourceNow, EstimateClockAt and EstimateDueAt describe the automatic review clock, not the older
	// overdue clock below. Empty for manual or pre-feature work until a task_plan dispatch makes it eligible.
	EstimateSourceNow   string                              `json:"estimate_source_now,omitempty"`
	EstimateEvidenceNow *assistantwire.TaskEstimateEvidence `json:"estimate_evidence_now,omitempty"`
	EstimateClockAt     time.Time                           `json:"estimate_clock_at,omitzero"`
	EstimateDueAt       time.Time                           `json:"estimate_due_at,omitzero"`
	EstimateDueToldAt   *time.Time                          `json:"estimate_due_told_at,omitempty"`
	ActualMinutes       int                                 `json:"actual_minutes,omitempty"`
	CompletionReported  *time.Time                          `json:"completion_reported_at,omitempty"`
	ClockAt             time.Time                           `json:"clock_at"`
	DueAt               time.Time                           `json:"due_at"`
	Overdue             *time.Time                          `json:"overdue_at,omitempty"`
}

// TaskDistinctFrom explains why a new task is separate from an existing to-do whose repository links it references.
// The declaration stays in its brief.
type TaskDistinctFrom struct {
	TodoID string `json:"todo_id"`
	Reason string `json:"reason"`
}

// TaskBriefLink is one to-do's link to a brief.
type TaskBriefLink struct {
	Brief, Continues, Reason string
	At                       time.Time
}

// Entry is the mutable in-memory brief: its once-written record, its evolving state and process-local write bookkeeping.
type Entry struct {
	history  todohistory.Summary
	rec      BriefRecord
	st       BriefState
	revision uint64 // process-local optimistic-concurrency revision for continuation rollback
	pending  int    // durable Change writes that have not succeeded or reverted yet
}

// ClockMin is the least time a brief's clock runs, whatever its task should take.
const ClockMin = 24 * time.Hour

// AutomaticOverrunMin is the minimum elapsed time before an automatic estimate (learned or system_default) raises its
// one-shot overrun checkpoint via estimate_due. It preserves the #21126 low-noise invariant for short 4-5 minute
// learned estimates while closing the multi-hour to 24-hour blind spot on runaway active tasks.
const AutomaticOverrunMin = 2 * time.Hour

// AutomaticOverrunFactor multiplies an automatic estimate to compute its overrun checkpoint before clamping into
// [AutomaticOverrunMin, ClockMin].
const AutomaticOverrunFactor = 3

// EstimateCheckpointAt returns when the current estimate revision should wake its supervisor on estimate_due, or zero
// when this brief has no active estimate checkpoint.
//
// Explicit overrides (EstimateOverride) wake once at EstimateDueAt (1x ExpectNow).
// Automatic estimates (EstimateLearned / EstimateSystemDefault) do not wake at 1x (#21126); they wake once only after
// an overrun checkpoint at EstimateClockAt + clamp(ExpectNow * AutomaticOverrunFactor, AutomaticOverrunMin, ClockMin).
func (b TaskBrief) EstimateCheckpointAt() time.Time {
	if b.EstimateClockAt.IsZero() || b.ExpectNow <= 0 {
		return time.Time{}
	}
	switch b.EstimateSourceNow {
	case EstimateOverride:
		return b.EstimateDueAt
	case EstimateLearned, EstimateSystemDefault:
		delay := ClockMin
		if maxUnclamped := int(ClockMin/time.Minute) / AutomaticOverrunFactor; b.ExpectNow < maxUnclamped {
			delay = max(time.Duration(b.ExpectNow)*AutomaticOverrunFactor*time.Minute, AutomaticOverrunMin)
		}
		return b.EstimateClockAt.Add(delay)
	default:
		return time.Time{}
	}
}

// EstimateDueKey names one estimate revision (brief id + estimate clock timestamp), or "" when none is active.
func (b TaskBrief) EstimateDueKey() string {
	if b.EstimateClockAt.IsZero() {
		return ""
	}
	return b.ID + "@" + b.EstimateClockAt.UTC().Format(time.RFC3339Nano)
}

// EstimateDueAtNow reports whether b has an active estimate checkpoint due at now, returning its key and elapsed minutes.
func (b TaskBrief) EstimateDueAtNow(now time.Time) (key string, elapsedMinutes int, due bool) {
	at := b.EstimateCheckpointAt()
	if at.IsZero() || now.Before(at) {
		return "", 0, false
	}
	key = b.EstimateDueKey()
	if key == "" {
		return "", 0, false
	}
	return key, int(now.Sub(b.EstimateClockAt).Minutes()), true
}

// EstimateCheckpointEligible reports whether key still matches an eligible, unanswered estimate checkpoint on b.
func (b TaskBrief) EstimateCheckpointEligible(key string, queuedCopy bool) bool {
	return !b.EstimateCheckpointAt().IsZero() && (b.EstimateDueToldAt == nil || queuedCopy) && key != "" && key == b.EstimateDueKey()
}

// AutomaticEstimate resolves one task_plan task's estimate while preserving its source across plan serialization.
// Clearing an override restores the default; changing the default's value makes it an explicit override.
func AutomaticEstimate(minutes int, source string) (int, string) {
	if minutes <= 0 {
		return DefaultEstimateMinutes, EstimateSystemDefault
	}
	if source == "" || source == EstimateSystemDefault && minutes != DefaultEstimateMinutes {
		source = EstimateOverride
	}
	return minutes, source
}

// WithDefaultWorkMode fills the execute/research default for an omitted work mode.
func (c TaskContract) WithDefaultWorkMode(readonly bool) TaskContract {
	if c.WorkMode == "" {
		c.WorkMode = assistantwire.WorkModeExecute
		if readonly {
			c.WorkMode = assistantwire.WorkModeResearch
		}
	} else {
		c.WorkModeDeclared = true
	}
	return c
}

// ChangesFrom keeps only fields that would change the effective contract.
func (c TaskContract) ChangesFrom(b TaskBrief) TaskContract {
	if c.WorkMode == b.WorkModeNow {
		c.WorkMode = ""
	}
	if c.CompletionMode == b.CompletionModeNow {
		c.CompletionMode = ""
	}
	return c
}

// ValidatedContract validates the enum strings a tool call supplied.
func (in TaskContractInput) ValidatedContract() (TaskContract, error) {
	var contract TaskContract
	if in.WorkMode != nil {
		if !in.WorkMode.Valid() {
			return TaskContract{}, &invalidEnumError{Field: "work_mode", Value: string(*in.WorkMode), Allowed: "execute, research or coordinate"}
		}
		contract.WorkMode = *in.WorkMode
	}
	if in.CompletionMode != nil {
		if !in.CompletionMode.Valid() {
			return TaskContract{}, &invalidEnumError{Field: "completion_mode", Value: string(*in.CompletionMode), Allowed: "inherit, draft, ready, landed or verified"}
		}
		contract.CompletionMode = *in.CompletionMode
	}
	return contract, nil
}

// InvalidEnumError is the user-facing validation error for a bad contract enum.
type invalidEnumError struct {
	Field   string
	Value   string
	Allowed string
}

func (e *invalidEnumError) Error() string {
	return e.Field + " \"" + e.Value + "\" must be " + e.Allowed
}

// WorkModeDeclared distinguishes a work mode the supervisor set from the mode inferred from the launch permission.
// Older briefs already distinguish coordinate and explicit scope changes. An initial execute or research mode with
// no declaration record could have been the default.
func (b TaskBrief) WorkModeWasDeclared() bool {
	return b.WorkModeNow.Valid() && (b.WorkModeDeclared || b.WorkMode == assistantwire.WorkModeCoordinate ||
		slices.ContainsFunc(b.Log, func(e BriefEvent) bool { return e.Kind == EventScope && e.WorkMode.Valid() }))
}

// ScopeRevision is the last change to authorized work. Older scope entries remain authoritative even when their only
// evidence is a prose change.
func (b TaskBrief) ScopeRevision() time.Time {
	at := b.CreatedAt
	for _, e := range b.Log {
		if e.Kind == EventScope {
			at = e.At
		}
	}
	return at
}

// HandoffRevision names the brief and its last scope change in a handoff, whose reader then sees that either is another by
// now. It is empty for a task without a brief.
func (b *TaskBrief) HandoffRevision() string {
	if b == nil {
		return ""
	}
	return b.ID + "@" + b.ScopeRevision().UTC().Format(time.RFC3339Nano)
}

// ScopeCount counts the scope changes including the history summary's rounds.
func (b TaskBrief) ScopeCount() int {
	return b.history.Scopes + records.ScopeChanges(b.Log, func(e BriefEvent) string { return e.Kind })
}

// HistoryConversations are the conversations the persisted history summary names.
func (b TaskBrief) HistoryConversations() []string { return b.history.Conversations }

// Dropped are the criteria scope changes took out and never put back, each with the change that dropped it.
func (b TaskBrief) Dropped() []BriefCriterion {
	now := b.Criteria
	var out []BriefCriterion
	for _, e := range b.Log {
		if e.Kind != EventScope {
			continue
		}
		for _, c := range e.Dropped {
			if slices.Contains(now, c) || slices.ContainsFunc(out, func(x BriefCriterion) bool { return x.Criterion == c }) {
				continue
			}
			at := e.At
			out = append(out, BriefCriterion{Criterion: c, State: criterionDropped, Change: e.Change, ChangedAt: &at})
		}
	}
	return out
}

// EstimateDueTold is when a supervision message carried the current estimate_due, nil before that or after a new
// dispatch / estimate revision. The event is written only after delivery or durable queue admission.
func (b TaskBrief) EstimateDueTold() *time.Time {
	var told *time.Time
	for _, e := range b.Log {
		if e.updatesEstimate() {
			told = nil
			continue
		}
		if e.Kind == EventEstimateDue {
			at := e.At
			told = &at
		}
	}
	return told
}

// RoundFor names the current task_plan round on the to-do todoID. A manual reopen starts a new measurement from
// reopenedAt; a task_plan continuation has a later dispatch event and therefore already has a new round.
func (b TaskBrief) RoundFor(todoID string, reopenedAt *time.Time) (id string, start time.Time, ok bool) {
	for i := len(b.Log) - 1; i >= 0; i-- {
		e := b.Log[i]
		if e.Kind != EventDispatch || e.Todo != todoID || e.RoundID == "" {
			continue
		}
		id, start = e.RoundID, e.At
		break
	}
	if id == "" {
		return "", time.Time{}, false
	}
	if reopenedAt != nil && reopenedAt.After(start) {
		start = reopenedAt.UTC()
		id += "@reopened:" + start.Format(time.RFC3339Nano)
	}
	return id, start, true
}

// CompletionFor is this round's first active completion report, nil when it has none.
func (b TaskBrief) CompletionFor(roundID, todoID string) *BriefEvent {
	for i := len(b.Log) - 1; i >= 0; i-- {
		e := &b.Log[i]
		if e.Kind == EventCompletion && e.RoundID == roundID && e.Todo == todoID {
			return e
		}
	}
	return nil
}

// EstimateState is the automatic review clock as task_plan dispatches and actual estimate revisions left it. A
// criteria-only scope change deliberately does not restart this clock; it still restarts the older overdue clock.
func (b TaskBrief) EstimateState() (expect int, source string, clock time.Time) {
	source, clock = b.EstimateSource, b.CreatedAt
	for _, e := range b.Log {
		if !e.updatesEstimate() {
			continue
		}
		clock = e.At
		if e.EstimateSource != "" {
			source = e.EstimateSource
		}
	}
	return b.ExpectNow, source, clock
}

func (e BriefEvent) updatesEstimate() bool {
	return e.Kind == EventDispatch || (e.Kind == EventScope || e.Kind == EventEstimate) && e.ExpectMinutes > 0
}

// EffectiveContract returns the work and completion modes as the log left them.
func (tb *Entry) EffectiveContract() TaskContract { return tb.contract() }

// EffectiveContractOf returns the effective contract of a snapshot.
func (b TaskBrief) EffectiveContract() TaskContract { return FromView(b).contract() }

// WithRollbackID stamps the process-local continuation rollback identity on a scope event.
func (e BriefEvent) WithRollbackID(id string) BriefEvent {
	e.eventID = id
	return e
}

// ContinuationEvent reports whether the rollback-marked event is still in the log and whether it changed criteria.
func (b TaskBrief) ContinuationEvent(eventID string) (found, criteriaChanged bool) {
	for _, e := range b.Log {
		if e.eventID == eventID {
			return true, len(e.Added)+len(e.Dropped) > 0
		}
	}
	return false, false
}

// ---- rules over the mutable entry ----

// criteria are the brief's done_when as its scope changes left them.
func (tb *Entry) criteria() []string {
	out := tb.rec.DoneWhen
	for _, e := range tb.st.Log {
		if e.Kind == EventScope && e.DoneWhen != nil {
			out = e.DoneWhen
		}
	}
	return slices.Clone(out)
}

func (tb *Entry) contract() TaskContract {
	out := tb.rec.TaskContract
	for _, e := range tb.st.Log {
		if e.Kind != EventScope {
			continue
		}
		if e.WorkMode != "" {
			out.WorkMode = e.WorkMode
		}
		if e.CompletionMode != "" {
			out.CompletionMode = e.CompletionMode
		}
	}
	return out
}

// expect is the brief's expect_minutes as its dispatches and scope changes left it.
func (tb *Entry) expect() int {
	out := tb.rec.ExpectMinutes
	for _, e := range tb.st.Log {
		if e.updatesEstimate() && e.ExpectMinutes > 0 {
			out = e.ExpectMinutes
		}
	}
	return out
}

func (tb *Entry) estimateState() (expect int, source string, clock time.Time) {
	source, clock = tb.rec.EstimateSource, tb.rec.CreatedAt
	for _, e := range tb.st.Log {
		if !e.updatesEstimate() {
			continue
		}
		clock = e.At
		if e.EstimateSource != "" {
			source = e.EstimateSource
		}
	}
	return tb.expect(), source, clock
}

// estimateEvidence is the evidence of the active dispatch estimate. A scope change can replace the estimate without
// inheriting its old samples.
func (tb *Entry) estimateEvidence() *assistantwire.TaskEstimateEvidence {
	evidence := tb.rec.EstimateEvidence
	for _, event := range tb.st.Log {
		if event.updatesEstimate() {
			evidence = event.EstimateEvidence
		}
	}
	if evidence != nil {
		copy := *evidence
		return &copy
	}
	return nil
}

func (tb *Entry) estimateDueToldAt() *time.Time {
	var told *time.Time
	for _, e := range tb.st.Log {
		if e.updatesEstimate() {
			told = nil
			continue
		}
		if e.Kind == EventEstimateDue {
			at := e.At
			told = &at
		}
	}
	return told
}

// RoundFor names the current task_plan round on the to-do todoID.
func (tb *Entry) RoundFor(todoID string, reopenedAt *time.Time) (id string, start time.Time, ok bool) {
	return tb.View().RoundFor(todoID, reopenedAt)
}

// CompletionFor is this round's first active completion report.
func (tb *Entry) CompletionFor(roundID, todoID string) *BriefEvent {
	for i := len(tb.st.Log) - 1; i >= 0; i-- {
		e := &tb.st.Log[i]
		if e.Kind == EventCompletion && e.RoundID == roundID && e.Todo == todoID {
			return e
		}
	}
	return nil
}

// latestCompletion is the brief's newest active completion report, used only as a summary; every round remains in Log.
func (tb *Entry) latestCompletion() *BriefEvent {
	for i := len(tb.st.Log) - 1; i >= 0; i-- {
		if tb.st.Log[i].Kind == EventCompletion {
			return &tb.st.Log[i]
		}
	}
	return nil
}

// clockAt is when the brief's clock last started: when the work was handed out, or its latest scope change.
func (tb *Entry) clockAt() time.Time {
	at := tb.rec.CreatedAt
	for _, e := range tb.st.Log {
		if e.Kind == EventScope || e.Kind == EventEstimate {
			at = e.At
		}
	}
	return at
}

// dueAt is when the clock runs out: three times what the work should take after it started, and at least a day.
func (tb *Entry) dueAt() time.Time {
	return tb.clockAt().Add(max(time.Duration(tb.expect())*3*time.Minute, ClockMin))
}

// overdueAt is when the supervisor was told the clock ran out, nil when it was not for the clock running now: a
// scope change logged after the mark started another clock.
func (tb *Entry) overdueAt() *time.Time {
	for i := len(tb.st.Log) - 1; i >= 0; i-- {
		switch e := tb.st.Log[i]; e.Kind {
		case EventScope, EventEstimate:
			return nil
		case EventOverdue:
			at := e.At
			return &at
		}
	}
	return nil
}

// dropped are the criteria scope changes took out and never put back.
func (tb *Entry) dropped() []BriefCriterion {
	return tb.View().Dropped()
}

// View returns the snapshot the apps get: the record, the log and what is in effect now. It clones slices and the
// result so callers cannot mutate the book's state.
func (tb *Entry) View() TaskBrief {
	_, source, clock := tb.estimateState()
	contract := tb.contract()
	v := TaskBrief{history: tb.history, BriefRecord: tb.rec, Log: slices.Clone(tb.st.Log), Criteria: tb.criteria(), ExpectNow: tb.expect(),
		WorkModeNow: contract.WorkMode, CompletionModeNow: contract.CompletionMode,
		EstimateSourceNow: source, EstimateEvidenceNow: tb.estimateEvidence(), ClockAt: tb.clockAt(), DueAt: tb.dueAt(), Overdue: tb.overdueAt()}
	if source != "" && v.ExpectNow > 0 {
		v.EstimateClockAt, v.EstimateDueAt = clock, clock.Add(time.Duration(v.ExpectNow)*time.Minute)
		v.EstimateDueToldAt = tb.estimateDueToldAt()
	}
	if c := tb.latestCompletion(); c != nil {
		at := c.At
		v.ActualMinutes, v.CompletionReported = c.ActualMinutes, &at
	}
	v.DoneWhen = nonNilSlice(slices.Clone(tb.rec.DoneWhen))
	v.DistinctFrom = slices.Clone(tb.rec.DistinctFrom)
	v.Criteria, v.Log = nonNilSlice(v.Criteria), nonNilSlice(v.Log)
	if tb.st.Result != nil {
		r := *tb.st.Result
		r.Criteria = slices.Clone(r.Criteria)
		v.Result = &r
	}
	return v
}

// ViewRecord builds the view of a record with no state (a provisional brief for a plan card).
func ViewRecord(rec BriefRecord) TaskBrief {
	return (&Entry{rec: rec}).View()
}

// FromView rebuilds the mutable rule helpers from a snapshot without changing the stored record.
func FromView(v TaskBrief) *Entry {
	return &Entry{rec: v.BriefRecord, st: BriefState{Log: v.Log, Result: v.Result}}
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Host is what the book needs from the assistant root: the database store (asked each time so a test override or a
// late database is seen), logging and the read-revision invalidation. The root implements it; the book never calls a
// model, starts a conversation or reads a to-do.
type Host interface {
	BriefStore() records.BriefStore
	BriefLogf(format string, args ...any)
	BriefChanged()
}
