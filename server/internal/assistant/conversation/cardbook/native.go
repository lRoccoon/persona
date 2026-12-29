package cardbook

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// NativeRequest binds route facts to one authenticated node request, outside the answer.
type NativeRequest struct {
	parent                  string
	answerable, declineOkay bool
	supervised              atomic.Bool
}

// NewNativeRequest is a request of an agent parent started: answerable says its supervisor may answer, declineOkay
// that it may decline.
func NewNativeRequest(parent string, answerable, declineOkay bool) *NativeRequest {
	return &NativeRequest{parent: parent, answerable: answerable, declineOkay: declineOkay}
}

// Supervisor is who may answer the request besides the owner.
func (n *NativeRequest) Supervisor() (parent string, answerable bool) { return n.parent, n.answerable }

// Supervised reports whether its supervisor answered it.
func (n *NativeRequest) Supervised() bool { return n.supervised.Load() }

// NativeStore keeps what is decided about a Codex question. It is called under Book's lock, so the record and the card
// cannot tell two stories, and must not call Book.
type NativeStore interface {
	// SaveIntent keeps the answer that waits to be delivered; nil forgets it.
	SaveIntent(ctx context.Context, ix proto.Interaction, intent *db.CodexQuestionIntent) error
	// SaveSkip records that the owner skipped the question. It holds slots, so no delivery is at the node meanwhile.
	SaveSkip(ctx context.Context, ix proto.Interaction, r proto.Resolution, by string, slots ...chan struct{}) error
	// SaveEnd records how the question ended.
	SaveEnd(ix proto.Interaction, out codexq.Outcome) error
}

// skipLocked retires c and every other card of the same Codex question. The skip is saved first: a listing read
// meanwhile must not bring the question back, and a skip that could not be saved leaves every card as it was.
func (b *Book) skipLocked(ctx context.Context, c *Card, r proto.Resolution, by string, store NativeStore) (older []*Card, err error) {
	var same []*Card
	var slots []chan struct{}
	for _, open := range b.cards {
		if open.codex && open.ix.IsNativeCodexQuestion() && codexq.SameNativeCall(open.ix, c.ix) {
			same, slots = append(same, open), append(slots, open.answerSlot)
		}
	}
	if err := store.SaveSkip(ctx, c.ix, r, by, slots...); err != nil {
		return nil, err
	}
	now := time.Now()
	for _, open := range same {
		b.removeLocked(open)
		b.codex.noteEnd(open.ix, now)
		codexq.DropQueuedAnswer(&open.answerIntent, &open.answerDelivery, &open.answerWaitReason, open.answerRecheck)
		if open != c {
			older = append(older, open)
		}
	}
	return older, nil
}

// codexSeen is what is remembered of Codex cards by ID: when each was announced, when its node stopped listing it, and
// when it was answered. A list read before an answer can still name the answered question.
type codexSeen struct{ announced, ended, answered map[string]time.Time }

func (s *codexSeen) noteEnd(ix proto.Interaction, at time.Time) {
	s.answered, s.ended = codexq.RecordMapEnd(s.answered, s.ended, ix, at)
}

// endNativeLocked saves how c ended and closes its queued answer. An end that must wait for the answer at the node,
// or that could not be saved, leaves the card.
func (b *Book) endNativeLocked(c *Card, out codexq.Outcome, store NativeStore) bool {
	release, free := out.Hold(c.answerSlot)
	defer release()
	if !free || !b.isCurrentLocked(c) || out.TurnAborted() && c.answerIntent != nil && c.answerIntent.InterruptAuthorized {
		return false
	}
	if err := store.SaveEnd(c.ix, out); err != nil {
		return false
	}
	b.codex.noteEnd(c.ix, time.Now())
	c.expired = out.Status() == "expired"
	out.Close(&c.answerIntent, &c.answerDelivery, &c.answerWaitReason, c.answerRecheck)
	if r := out.Resolution(); r != nil {
		c.answeredBy, c.answeredReason, c.answeredWith = r.AnsweredBy, r.Reason, r.Answers
	}
	return b.removeLocked(c)
}

// EndNative ends Codex question c with out, saved before the card goes; false when it stays.
func (b *Book) EndNative(c *Card, out codexq.Outcome, store NativeStore) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.isCurrentLocked(c) && b.endNativeLocked(c, out, store)
}

// EndDeparted ends the Codex questions whose session is over.
func (b *Book) EndDeparted(over codexq.Weighed, store NativeStore) []*Card {
	b.mu.Lock()
	defer b.mu.Unlock()
	var ended []*Card
	for _, c := range b.cards {
		if over.Ends(&c.ix, c.nativeUnlisted, c.nativeHeard) && b.endNativeLocked(c, codexq.SessionOver(), store) {
			ended = append(ended, c)
		}
	}
	return ended
}

// FinishDelivery ends c, whose answer r reached Codex or failed for good (failure); false when it is not pending any
// more. kept is the answer for the history, when it counts.
func (b *Book) FinishDelivery(c *Card, r proto.Resolution, failure string, status func() string, redact func() proto.Resolution) (ended string, kept *proto.Resolution, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.removeLocked(c) {
		return "", nil, false
	}
	c.answerDelivery = c.answerDelivery.AfterAttempt(failure)
	ended, kept = codexq.FinishState(failure, status, redact)
	if kept != nil {
		b.codex.noteEnd(c.ix, time.Now())
		c.answeredBy, c.answeredReason, c.answeredWith = r.AnsweredBy, r.Reason, r.Answers
	}
	return ended, kept, true
}

// NoteDeliveryStopped records that c's queued answer did not go in. An answer Codex turned away for its own dialog is
// forgotten, so the question can be answered again; when that cannot be saved the answer is in doubt instead.
func (b *Book) NoteDeliveryStopped(ctx context.Context, c *Card, code string, store NativeStore) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.isCurrentLocked(c) {
		return
	}
	if c.answerIntent != nil && (code == screen.InputDraft || code == screen.DialogOpen) {
		if err := store.SaveIntent(ctx, c.ix, nil); err == nil {
			c.answerIntent = nil
		} else {
			code = proto.AnswerUnconfirmed
		}
	}
	c.answerDelivery = c.answerDelivery.AfterAttempt(code)
}

// NoteWait records why c's queued answer waits, and reports whether that changed.
func (b *Book) NoteWait(c *Card, reason string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	changed := c.answerWaitReason != reason
	c.answerWaitReason = reason
	return changed
}

// Queue is how the delivery of c's answer is interrupted, checked again and kept to one attempt at a time.
type Queue struct {
	ix                 proto.Interaction
	interrupt, recheck chan struct{}
	slot               chan struct{}
}

func (q Queue) Interaction() proto.Interaction { return q.ix }
func (q Queue) Signals() (interrupt, recheck, slot chan struct{}) {
	return q.interrupt, q.recheck, q.slot
}

// QueueOf is c's delivery queue.
func (b *Book) QueueOf(c *Card) Queue {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Queue{ix: c.ix, interrupt: c.answerInterrupt, recheck: c.answerRecheck, slot: c.answerSlot}
}

// ForgetAnnounced forgets that Codex card id was announced, so it is announced again when it comes back.
func (b *Book) ForgetAnnounced(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.codex.announced, id)
	delete(b.codex.ended, id)
}

// NativeSupervisor is who may answer the live Codex request behind ix.
func (b *Book) NativeSupervisor(ix proto.Interaction) (parent string, answerable bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[ix.ID]
	if c == nil || c.native == nil || c.ix.SessionID != ix.SessionID || c.ix.MachineID != ix.MachineID || !c.isOccurrence(ix.CreatedAt) {
		return "", false
	}
	return c.native.Supervisor()
}
