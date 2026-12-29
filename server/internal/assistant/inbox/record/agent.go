package record

import (
	"crypto/rand"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	AgentSkipped = "skipped" // model 2 kept it for the user
	AgentQueued  = "queued"
	AgentRunning = "running"
	AgentDrafted = "drafted"
)

type InboxAutoAgentNotify struct {
	TriggerVersion int    `json:"trigger_version"`
	MachineID      string `json:"machine_id,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	AgentStopped   bool   `json:"agent_stopped,omitempty"`
	AgentFailed    bool   `json:"agent_failed,omitempty"`
}

// InboxAgent is the AI twin's work on one item.
type InboxAgent struct {
	State     string `json:"state"`
	Task      string `json:"task,omitempty"`   // model 2's instruction to the agent
	Reason    string `json:"reason,omitempty"` // model 2's why, short
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"` // the handling conversation, opened from the item's chain
	Draft     string `json:"draft,omitempty"`
	Note      string `json:"note,omitempty"` // what the agent found, for the user to check the draft against
	// Changes are the status moves the agent proposes with its draft (document items); "Send" makes them.
	Changes []assistantwire.DocChange `json:"changes,omitempty"`
	Error   string                    `json:"error,omitempty"`
	Of      string                    `json:"of,omitempty"` // the item's Last the work answers
	// InterruptedByDisable marks unfinished work released only because the twin was switched off. It survives reload and
	// gets one escalation when re-enabled; a genuine processing failure leaves it false (#11219).
	InterruptedByDisable bool `json:"interrupted_by_disable,omitempty"`
	// TodoID: the user's task the item is about (model 2's task_id, docs/assistant/unified-entry.md): the draft tells its
	// progress, and the task's conversation gets a card for it.
	TodoID        string     `json:"todo_id,omitempty"`
	TaskMatchOf   string     `json:"task_match_of,omitempty"`
	TaskMatchHigh bool       `json:"task_match_high,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	DraftedAt     *time.Time `json:"drafted_at,omitempty"`
	// Attempts is how many starts were made; RetryAfter keeps a queued agent whose last start's result was unknown
	// out of the next rounds until the backoff passed.
	Attempts   int        `json:"attempts,omitempty"`
	RetryAfter *time.Time `json:"retry_after,omitempty"`

	// The processing conversation's bookkeeping (inbox_handle.go), persisted, not listed: what waits to be told it
	// (sent with the next delivery, or carried by the first message of a new one), whether that asks it to work
	// (Wake: a turn starts), the item's Last when Persona sent a confirmed reply (a "replied" from the source then is
	// Persona's own message, not the user's), and the conversations found gone.
	Pending          []InboxNote `json:"pending,omitempty"`
	Wake             bool        `json:"wake,omitempty"`
	SentOf           string      `json:"sent_of,omitempty"`
	Lost             []string    `json:"lost,omitempty"`
	RecoveryAttempts int         `json:"recovery_attempts,omitempty"`
	TurnRetries      int         `json:"turn_retries,omitempty"`
	// SpawnedTodoIDs records tracked to-dos created by agent_start from this item's processing conversation
	// so exclusive prep to-dos can be settled once the owner replies or archives the item; persisted, not listed.
	SpawnedTodoIDs []string `json:"spawned_todo_ids,omitempty"`
	// ProcessingTurn identifies the latest prompt issued to this processing conversation; ToneCard, its first message's card (#28985).
	ProcessingTurn string            `json:"processing_turn,omitempty"`
	ToneCard       proto.ToneCardRef `json:"tone_card,omitzero"`
	// DeferredAt is when this item's oldest held programmatic wake joined the eligibility queue. WakeSlot reserves
	// the processing conversation's admitted slot while HandlingAgent (or another non-looking state) hides it from
	// the ordinary running count. Both are persisted internal bookkeeping and are stripped from listed items.
	DeferredAt *time.Time `json:"deferred_at,omitempty"`
	WakeSlot   bool       `json:"wake_slot,omitempty"`
	// Back is the handling state a waking note interrupted (waiting, done…): a turn that only updates the recap
	// goes back to it.
	Back string `json:"back,omitempty"`
	// AutoAgentNotify, AutoStartOf, and DebounceUntil track auto-started Agent runs and group debounce (persisted, not listed).
	AutoAgentNotify *InboxAutoAgentNotify `json:"auto_agent_notify,omitempty"`
	AutoStartOf     string                `json:"auto_start_of,omitempty"`
	DebounceUntil   time.Time             `json:"debounce_until,omitzero"`
	// savingRetry keeps workers off an explicit retry until its row is committed.
	savingRetry bool
	// told counts the notes queued into Pending (in memory only): a message made of Pending carried those queued up
	// to its count, and the ones queued since are the newest. Pending is bounded, so its length cannot tell how
	// many came since.
	told int
	// signaled is the item's message count when an inbox signal to the linked task's supervisor last counted it
	// (in memory only, supervise_inbox.go): the next one counts the messages since that count.
	signaled int
	// signaledOf is the newest message considered for a supervisor signal in this process. URL routing also runs
	// while the twin is off, so Of (what its handling conversation took) is independent of this cursor.
	signaledOf string
	// deliveryFails / deliveryAfter throttle repeated transient note delivery failures in memory only.
	deliveryFails int
	deliveryAfter time.Time
	// turnDraftSeq* snapshots the pre-LLM send-fact sequence watermark when an agent turn starts (in memory only).
	turnDraftSeq      int64
	turnDraftSeqKnown bool
	turnDraftSeqFor   string
}

// QueueClosed queues the note that tells the conversation its event is over; why says how.
func (a *InboxAgent) QueueClosed(why string) {
	a.QueueNote(InboxNote{Name: prompts.NoteClosed, Text: why})
}

// QueueNote adds a note to Pending, keeping 20 places for ordinary notes plus one for a recent retry instruction.
func (a *InboxAgent) QueueNote(n InboxNote) {
	a.Pending = inboxreconcile.QueueNote(a.Pending, n, func(n InboxNote) bool { return n.Retry })
	a.told++
}

// FoundGone: conversation sid was found gone.
func (a *InboxAgent) FoundGone(sid string) bool { return slices.Contains(a.Lost, sid) }

// StartDue says a queued agent waits for no backoff or active group debounce.
func (a *InboxAgent) StartDue(now time.Time) bool {
	return (a.RetryAfter == nil || !a.RetryAfter.After(now)) && (a.DebounceUntil.IsZero() || !a.DebounceUntil.After(now))
}

func (it *InboxItem) RetryableFailure() bool {
	failed := it.Handling != nil && it.Handling.State == HandlingFailed ||
		it.Handling == nil && it.Agent != nil && it.Agent.State == AgentFailed
	return it.Open() && failed && CurrentSuggestion(it) == nil && (it.Agent == nil || !it.Agent.SavingRetry())
}

// Retryable reports whether the item's processing failed and may be asked for again.
func (it *InboxItem) Retryable() bool {
	return it.RetryableFailure() && !it.ExternallyRouted() && (it.Agent == nil || it.Agent.State != AgentRunning && it.Agent.State != AgentQueued)
}

func (it *InboxItem) PrepareRetry(now time.Time) string {
	a := &InboxAgent{Task: it.Summary, Reason: it.Reason}
	if it.Agent != nil {
		*a = *it.Agent
		a.Pending = slices.Clone(a.Pending)
		// The explicit retry schedules delivery of every retained note, including held source notices.
		for index := range a.Pending {
			a.Pending[index].Deferred = false
		}
	}
	reason := a.Error
	if h := it.Handling; h != nil {
		reason = h.Error
		if a.SessionID == "" {
			a.MachineID, a.SessionID = h.MachineID, h.SessionID
		}
	}
	// The superseded turn cannot write suggestions or finish an in-flight delivery against the new attempt.
	a.ProcessingTurn = rand.Text()
	a.Back, a.Wake, a.DeferredAt, a.WakeSlot = "", false, nil, false
	a.Attempts, a.RetryAfter, a.DebounceUntil, a.StartedAt, a.DraftedAt, a.RecoveryAttempts, a.TurnRetries = 0, nil, time.Time{}, &now, nil, 0, 0
	a.Lost = inboxreconcile.TrimLostSessions(a.Lost)
	a.ClearDeliveryBackoff()
	a.HoldForRetry()
	it.Agent = a
	// Of advances when escalation queues source messages. The pending notes above already carry those messages.
	if a.SessionID != "" && a.Of != it.Last && it.Context != "" {
		a.QueueNote(InboxNote{Name: prompts.NoteNewMessages, Context: it.Context})
	}
	a.Of = it.Last
	return reason
}

func (a *InboxAgent) DeferRetry(now time.Time, ready bool) {
	for index := range a.Pending {
		a.Pending[index].Deferred = true
	}
	if ready {
		a.DeferredAt, a.Wake = &now, false
	}
}

func (a *InboxAgent) HasRetryNote() bool {
	return slices.ContainsFunc(a.Pending, func(n InboxNote) bool { return n.Retry })
}

func (a *InboxAgent) HasReadyPending() bool {
	return slices.ContainsFunc(a.Pending, func(n InboxNote) bool { return !n.Deferred })
}

// inboxNote is something waiting to be told an event's conversation (prompts/inbox/handling/<Name>.md).
type InboxNote struct {
	Name        string               `json:"name"`
	Text        string               `json:"text,omitempty"`
	Edited      bool                 `json:"edited,omitempty"`
	AutoStarted bool                 `json:"auto_started,omitempty"`
	Failed      bool                 `json:"failed,omitempty"`
	Context     string               `json:"context,omitempty"`
	Machine     string               `json:"machine,omitempty"`
	Session     string               `json:"session,omitempty"`
	Continued   bool                 `json:"continued,omitempty"`
	Who         string               `json:"who,omitempty"`
	Next        string               `json:"next,omitempty"`
	TaskID      assistantwire.TaskID `json:"task_id,omitempty"`
	Checks      int                  `json:"checks,omitempty"`
	// Deferred holds this programmatic wake out of every direct delivery path until the unified scheduler admits it.
	// Pending is persisted but never listed, so this is durable internal bookkeeping rather than client wire state.
	Deferred bool `json:"deferred,omitempty"`
	Retry    bool `json:"retry,omitempty"` // held while the retry waits for its linked Agent
}

func ClearClosedAgent(a *InboxAgent) {
	if a == nil {
		return
	}
	a.Wake, a.Back, a.Pending, a.RecoveryAttempts, a.TurnRetries = false, "", nil, 0, 0
	a.RetryAfter, a.Attempts, a.InterruptedByDisable = nil, 0, false
	if a.State == AgentRunning || a.State == AgentQueued {
		a.State = AgentSkipped
	}
	a.StartedAt, a.DeferredAt, a.WakeSlot, a.AutoAgentNotify = nil, nil, false, nil
	a.DebounceUntil, a.deliveryFails, a.deliveryAfter = time.Time{}, 0, time.Time{}
}

// DetachTurn isolates every mutable record touched by closure from a rollback snapshot.
func (it *InboxItem) DetachTurn() {
	it.Handling = inboxreconcile.CopyRecord(it.Handling)
	it.Suggestion = inboxreconcile.CopyRecord(it.Suggestion)
	it.Agent = inboxreconcile.CopyRecord(it.Agent)
	if a := it.Agent; a != nil {
		a.Pending = slices.Clone(a.Pending)
	}
}

// RetireTurn preserves history, drafts, send receipts and the session for a future
// real wake. Reopening must not authorize a delayed result from the old prompt.
func (it *InboxItem) RetireTurn(reopening bool) {
	if it.Suggestion != nil {
		it.Suggestion.AutoStartAt = nil
	}
	a := it.Agent
	if a == nil {
		return
	}
	notes, _ := inboxreconcile.FilterClosedPendingNotes(a.Pending, func(n InboxNote) bool { return n.Name == prompts.NoteClosed })
	ClearClosedAgent(a)
	if reopening {
		a.Of, a.ProcessingTurn = it.Last, rand.Text()
	} else {
		a.Pending = notes
	}
	if h := it.Handling; h != nil && (h.State == HandlingLooking || h.State == HandlingAgent) {
		h.State = HandlingDone
	}
}

// ForgetStoppedStart drops the notice of an Agent that stopped before it could start on its own: the user answered.
func (it *InboxItem) ForgetStoppedStart() {
	if it.Agent != nil && it.Agent.AutoAgentNotify != nil && it.Agent.AutoAgentNotify.AgentStopped {
		it.Agent.AutoAgentNotify = nil
	}
}

// ReleaseAgent clears what its processing conversation still was to be told or to do. off lets a later switch on resume it.
func (it *InboxItem) ReleaseAgent(off bool) {
	a := it.Agent
	if a == nil {
		return
	}
	for _, n := range a.Pending {
		if n.Name == prompts.NoteTaskEvent && n.TaskID != "" {
			it.ForgetTaskEvent(n.TaskID)
		}
	}
	a.InterruptedByDisable = off
	a.Pending, a.Wake, a.Back, a.RetryAfter, a.DebounceUntil = nil, false, "", nil, time.Time{}
	a.DeferredAt, a.WakeSlot = nil, false
	a.AutoAgentNotify = nil
	a.RecoveryAttempts, a.TurnRetries = 0, 0
	a.ClearDeliveryBackoff()
}

// LatestInstruction is what the user last told the draft to say; nil for nothing.
func (it *InboxItem) LatestInstruction() *InboxChainEntry {
	if it.ReplyInstruction != nil {
		return it.ReplyInstruction
	}
	return ChainReplyInstruction(it.Chain)
}

// ClipTitle is a title as a conversation is told it.
func ClipTitle(title string) string { return textfmt.Clip(textfmt.OneLine(title), 80) }

// AgentSession is the conversation of the Agent the entry says was started; "" for another entry.
func (e InboxChainEntry) AgentSession() string {
	if e.Kind == ChainAgent && e.Link != nil {
		return e.Link.SessionID
	}
	return ""
}

// LinkedTodos are the to-dos the item is linked to in any way; some may be "".
func (it *InboxItem) LinkedTodos() []string {
	var out []string
	if it.Agent != nil {
		out = append(append(out, it.Agent.TodoID), it.Agent.SpawnedTodoIDs...)
	}
	if it.TodoForward != nil {
		out = append(out, it.TodoForward.TodoID)
	}
	if it.Follow != nil {
		out = append(out, string(it.Follow.TaskID))
	}
	return out
}
