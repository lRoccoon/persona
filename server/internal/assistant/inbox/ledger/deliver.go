package ledger

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Delivery is one batch of notes on its way to an item's conversation. It is prepared on a copy, so a send that cannot
// go leaves the current suggestion and its clocks usable, and goes out without any lock of the book. One at a time for
// an item: the caller sees to that.
type Delivery struct {
	b                *Book
	it               *record.InboxItem
	agent            *record.InboxAgent
	notes, batch     []record.InboxNote
	machine, session string
	prior, turn      string
	last             string
	seq, told        int
	mark             uint64
	wake, syncModel  bool
	cleaned          bool // the item changed in memory and is to be stored in any case
	attempt          inboxreconcile.Attempt
}

// NextDelivery prepares what the item's conversation is owed now; nil when nothing goes. ErrNoItem says the inbox has
// no such item any more; gone runs under the items' lock then, for the caller to drop what it keeps for the item before
// another one can take its id. quiet says whether the item's chat may still be waited for; it only reads the item.
func (b *Book) NextDelivery(ctx context.Context, it *record.InboxItem, cfg assistantwire.InboxAgentConfig, policy *assistantwire.InboxReplyPolicyConfig, quiet func(*record.InboxItem) bool, gone func(), now time.Time) (*Delivery, error) {
	b.mu.Lock()
	if cur := b.items[it.ID]; cur != it {
		defer b.mu.Unlock()
		if cur == nil {
			gone()
			return nil, ErrNoItem
		}
		return nil, nil
	}
	if !cfg.Enabled {
		w := b.releaseAgentLocked(it, record.HandlingFailed, i18n.T(b.UserLang(), "assistant-inbox_agent.disabled"), now, true)
		b.mu.Unlock()
		if w != nil {
			b.SaveWrites(ctx, []*Write{w}, "the disabled AI twin's work")
		}
		return nil, nil
	}
	if b.filingHoldsIDLocked(it.ID) {
		b.mu.Unlock()
		return nil, nil
	}
	d := &Delivery{b: b, it: it}
	ready := d.prepareLocked(quiet(it), policy, now)
	b.mu.Unlock()
	if !ready {
		d.Close(ctx)
		return nil, nil
	}
	return d, nil
}

func (d *Delivery) prepareLocked(quiet bool, policy *assistantwire.InboxReplyPolicyConfig, now time.Time) bool {
	b, it, a := d.b, d.it, d.it.Agent
	if a != nil && inboxautoagent.ChatDebounceExpired(a.DebounceUntil, now, quiet) {
		it.Timing().Released(it.Last)
		a.DebounceUntil, d.cleaned = time.Time{}, true
	}
	if a == nil || a.SessionID == "" || a.SavingRetry() {
		return false
	}
	if !it.Open() && it.DropClosedNotes() {
		d.cleaned = true
	}
	if len(a.Pending) == 0 || !a.DeliveryDue(now) || it.Handling != nil && it.Handling.State == record.HandlingAgent && a.HasRetryNote() {
		return false
	}
	d.notes = inboxreconcile.FilterReadyNotes(a.Pending, func(n record.InboxNote) bool { return n.Deferred })
	if len(d.notes) == 0 || !inboxautoagent.ChatDebounceReady(a.DebounceUntil, now, quiet) && !record.MoreThanNewMessages(d.notes) {
		return false
	}
	if it.Open() && (record.ReplyPolicyQueueBlocked(it, policy) || record.ReplyPolicyQueuePending(it, policy) || !record.ReplyPolicyAllowsQueue(it, record.CompileReplyPolicy(policy))) {
		return false
	}
	d.agent, d.machine, d.session, d.wake = a, a.MachineID, a.SessionID, a.Wake && it.Open()
	d.syncModel = it.Open() && (d.wake || it.Handling == nil || it.Handling.State == record.HandlingLooking)
	d.last, d.seq, d.mark = it.Last, it.SuggestSeq, b.markOf(it.ID)
	d.prior, d.told, d.batch = a.ProcessingTurn, a.NotesTold(), slices.Clone(a.Pending)
	d.attempt, d.turn = it.Timing().Prepare(it.Last, it.ArrivedOf, it.ArrivedAt, it.Open(), d.seq)
	return true
}

// Notes are what the conversation is told, and Turn the name of the turn it takes for them, "" for none.
func (d *Delivery) Notes() []record.InboxNote { return d.notes }
func (d *Delivery) Turn() string              { return d.turn }

// Conversation is where they go.
func (d *Delivery) Conversation() (machine, session string) { return d.machine, d.session }

// SyncModel reports whether the conversation is to run on the model the settings name now.
func (d *Delivery) SyncModel() bool { return d.syncModel }

// Timing is the turn's clock, once Begin let it start.
func (d *Delivery) Timing() *inboxreconcile.Timing { return d.attempt.Sample() }

// Begin starts the turn right before the send; false when anything about the item moved since the notes were taken.
// draftSeq is the place in the sent messages the turn's drafts are written after.
func (d *Delivery) Begin(ctx context.Context, draftSeq int64, known bool) bool {
	b, it, a := d.b, d.it, d.agent
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.sameMark(it, d.mark) || it.Last != d.last || it.SuggestSeq != d.seq || it.Open() != (d.turn != "") ||
		it.Agent != a || a.MachineID != d.machine || a.SessionID != d.session || a.SavingRetry() || a.ProcessingTurn != d.prior ||
		a.NotesTold() != d.told || !slices.Equal(a.Pending, d.batch) || b.filingHoldsIDLocked(it.ID) || !d.attempt.Commit(ctx, it.Timing()) {
		return false
	}
	if d.turn != "" {
		a.ProcessingTurn = d.turn
		a.BeginTurnDraft(d.turn, draftSeq, known)
	}
	return true
}

// DeliveryOutcome is how a send ended.
type DeliveryOutcome struct{ sent, crossEngine, gone bool }

// Delivered: the conversation has the notes. NotDelivered: it may be tried again, unless the conversation is gone.
// CrossEngine: it cannot run on the model the settings name, and another one takes over.
func Delivered() DeliveryOutcome             { return DeliveryOutcome{sent: true} }
func NotDelivered(gone bool) DeliveryOutcome { return DeliveryOutcome{gone: gone} }
func CrossEngine() DeliveryOutcome           { return DeliveryOutcome{crossEngine: true} }

// End records it. A successful delivery can still acknowledge its notes during an optimistic filing; a committed
// closure, replacement or newer turn owns all other state. startNow asks for another conversation right away.
func (d *Delivery) End(ctx context.Context, o DeliveryOutcome, now time.Time) (startNow bool) {
	b, it, a := d.b, d.it, d.agent
	b.mu.Lock()
	closing := o.sent && b.filingHoldsIDLocked(it.ID) && b.filing[it.ID].close
	current := d.turn != "" && a.ProcessingTurn == d.turn && (it.Open() || closing)
	detached := false
	if b.items[it.ID] == it && it.Agent == a && a.SessionID == d.session && (current || d.turn == "" && !it.Open()) {
		looking := it.Handling != nil && it.Handling.State == record.HandlingLooking
		owed := it.Open() && (d.wake || a.Wake || a.DeferredAt != nil || looking)
		switch {
		case o.crossEngine:
			if owed && (it.Handling == nil || it.Handling.State != record.HandlingFailed) {
				startNow, detached = b.detachLostLocked(it, d.session, true, true, now), true
			}
		case o.sent:
			a.RecoveryAttempts, a.DebounceUntil = 0, time.Time{}
			a.ClearDeliveryBackoff()
			// Notes queued while it was sent, including held ones, go next time.
			a.Pending = inboxreconcile.KeepUndeliveredNotes(a.Pending, d.notes, func(n record.InboxNote) bool { return n.Deferred })
			if d.wake && a.NotesTold() == d.told {
				a.Wake = false
				if it.Handling == nil || it.Handling.State != record.HandlingAgent {
					t := now.UTC()
					a.StartedAt = &t
				}
			}
		case o.gone:
			startNow, detached = b.detachLostLocked(it, d.session, owed, false, now), true
		default:
			a.DeliveryFailed(now)
		}
	}
	b.mu.Unlock()
	if o.sent || detached {
		d.cleaned = false
		b.Save(ctx, []*record.InboxItem{it})
	}
	return startNow
}

// Close stores what preparing changed, when nothing stored the item since.
func (d *Delivery) Close(ctx context.Context) {
	if d.cleaned {
		d.cleaned = false
		d.b.Save(ctx, []*record.InboxItem{d.it})
	}
}

// ConversationItem is a copy of the item that conversation processes. busy says that the items are held right now: the
// caller cannot wait.
func (b *Book) ConversationItem(session string) (c record.InboxItem, found, busy bool) {
	if !b.mu.TryLock() {
		return c, false, true
	}
	defer b.mu.Unlock()
	if it := record.OfAgentSession(b.items, session); it != nil {
		return inboxread.Clone(*it), true, false
	}
	return c, false, false
}

// NewMessagesTask is the to-do the item's conversation is linked to. fresh says that the link is to be looked for: there
// is no conversation and no link yet, or the link was only assumed from an older message.
func (b *Book) NewMessagesTask(it *record.InboxItem) (todo string, fresh bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := it.Agent
	if a == nil {
		return "", false
	}
	return a.TodoID, a.SessionID == "" && a.TodoID == "" || a.TaskMatchOf != "" && a.TaskMatchOf != it.Last
}
