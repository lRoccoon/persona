package cardbook

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Take ends c: it is out of the book, with its timers, for the caller to tell. False when it is not pending any more.
func (b *Book) Take(c *Card) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.removeLocked(c)
}

// TakeID ends whichever card is pending under id, for callers that know only the ID.
func (b *Book) TakeID(id string) *Card {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.cards[id]; b.removeLocked(c) {
		return c
	}
	return nil
}

// Ended is c as its end is told, after it left the book.
func (b *Book) Ended(c *Card) (proto.Interaction, fleetstate.InteractionSnapshot) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ix := fleetstate.CloneInteraction(c.ix)
	return ix, fleetstate.NewInteractionSnapshot(ix, fleetstate.NewInteractionFinish(c.expired, c.claimed, c.local != nil,
		c.answeredBy, c.answeredReason, c.answeredWith, c.answerDelivery.Code()).EndedInTerminal(c.inTerminal))
}

// Grace is how long a card outlives the hook that waited on it, and how it ends when none comes back.
type Grace struct {
	wait     time.Duration
	toExpiry bool
	fire     func(c *Card, ix proto.Interaction)
}

// NewGrace keeps a card for wait, or to its own expiry when that is sooner; fire ends it, once it was claimed.
func NewGrace(wait time.Duration, fire func(c *Card, ix proto.Interaction)) Grace {
	return Grace{wait: wait, fire: fire}
}

// ToExpiry keeps the card to its own expiry however long that is.
func (g Grace) ToExpiry() Grace { g.toExpiry = true; return g }

// orphanLocked starts c's grace period; false when it has no time left. A persistent owner proposal needs none: it can
// be made again from its record.
func (b *Book) orphanLocked(c *Card, g Grace) bool {
	if persistentProposal(c.ix) || c.orphaned != nil {
		return true
	}
	wait := time.Until(c.ix.ExpiresAt)
	if !g.toExpiry {
		wait = min(g.wait, wait)
	}
	if wait <= 0 {
		return false
	}
	c.orphaned = time.AfterFunc(wait, func() {
		if ix, ok := b.claimGraceEnd(c); ok {
			g.fire(c, ix)
		}
	})
	return true
}

// claimGraceEnd claims c for the end of its grace period under the lock an answer is claimed under: an answer being
// written now is not cancelled over, and one given while the end is written finds the card no longer pending.
func (b *Book) claimGraceEnd(c *Card) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.isCurrentLocked(c) || c.orphaned == nil || c.claimed {
		return proto.Interaction{}, false
	}
	c.claimed, c.graceEnded = true, true
	return fleetstate.CloneInteraction(c.ix), true
}

// Leaving is what a waiter that got no answer finds.
type Leaving = int

const (
	LeftClaimed  Leaving = iota // the end is the waiter's to record and tell
	LeftSaving                  // an answer is being saved: Wait on it
	LeftFailed                  // saving the answer failed (Err)
	LeftAnswered                // an answer was given: it is on the way
	LeftEnded                   // it is being ended by someone else
	LeftReplaced                // it is not the pending card any more
	LeftPending                 // it stays pending without this waiter
	LeftOrphaned                // it stays for its hook to come back
)

// Departure is how a waiter leaves a card nobody answered in time.
type Departure struct {
	left   Leaving
	ix     proto.Interaction
	saving *persistence
	err    error
}

// Left is what the waiter found.
func (d Departure) Left() Leaving { return d.left }

// Card is the card as it ended, when the end is the waiter's.
func (d Departure) Card() proto.Interaction { return d.ix }

// Err is why the answer could not be saved.
func (d Departure) Err() error { return d.err }

// Wait waits for the answer being saved: retry says its claim was given back, so the waiter decides again.
func (d Departure) Wait() (retry bool, err error) {
	<-d.saving.done
	return d.saving.retry, d.saving.err
}

// Leave decides what a waiter whose time ran out (expired), or whose caller went away, does: an answer already
// claimed is saved before any waiter can record a competing end.
func (b *Book) Leave(c *Card, expired bool, g Grace) Departure {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case c.persisting != nil:
		return Departure{left: LeftSaving, saving: c.persisting}
	case c.persistenceErr != nil:
		return Departure{left: LeftFailed, err: c.persistenceErr}
	case c.claimed && c.resolution != nil:
		return Departure{left: LeftAnswered}
	case c.claimed:
		return Departure{left: LeftEnded}
	case !b.isCurrentLocked(c):
		return Departure{left: LeftReplaced}
	case !expired && persistentProposal(c.ix):
		return Departure{left: LeftPending}
	case !expired && c.ix.Resumable && b.orphanLocked(c, g):
		return Departure{left: LeftOrphaned}
	}
	c.claimed, c.graceEnded, c.expired = true, true, expired
	return Departure{left: LeftClaimed, ix: fleetstate.CloneInteraction(c.ix)}
}

// Waiting is what a waiter listens to.
type Waiting struct {
	card       *Card
	prepared   bool
	resolved   <-chan struct{}
	deadline   <-chan struct{}
	saved      <-chan struct{}
	expiresAt  time.Time
	persistent bool
}

func (w Waiting) Prepared() bool            { return w.prepared }
func (w Waiting) Resolved() <-chan struct{} { return w.resolved }
func (w Waiting) Moved() <-chan struct{}    { return w.deadline }
func (w Waiting) Saved() <-chan struct{}    { return w.saved }

// Answer receives the answer given to a single waiter.
func (w Waiting) Answer() <-chan proto.Resolution { return w.card.done }

// Expiry is when the card's time runs out; zero when it does not.
func (w Waiting) Expiry() time.Time {
	if w.persistent {
		return time.Time{}
	}
	return w.expiresAt
}

// Await is what to wait for on c. It fails when saving an owner's decision on it failed for good. A prepared
// approval is waited for by its own flow.
func (b *Book) Await(c *Card) (Waiting, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.prepared != nil {
		return Waiting{card: c, prepared: true}, nil
	}
	proposal := ownerProposal(c.ix)
	if proposal && c.persistenceErr != nil {
		return Waiting{}, c.persistenceErr
	}
	if c.deadlineChanged == nil {
		c.deadlineChanged = make(chan struct{}, 1)
	}
	w := Waiting{card: c, resolved: c.resolvedLocked(), deadline: c.deadlineChanged, expiresAt: c.ix.ExpiresAt, persistent: persistentProposal(c.ix)}
	if proposal {
		if c.persistenceWake == nil {
			c.persistenceWake = make(chan struct{})
		}
		w.saved = c.persistenceWake
	}
	return w, nil
}

// Expiry is when c's time runs out now, for a waiter told that it Moved; zero when it does not run out.
func (b *Book) Expiry(c *Card) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Waiting{expiresAt: c.ix.ExpiresAt, persistent: persistentProposal(c.ix)}.Expiry()
}

// Answered is the answer c was given.
func (b *Book) Answered(c *Card) (proto.Resolution, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.resolution == nil {
		return proto.Resolution{}, false
	}
	return *c.resolution, true
}

// EndSession claims the open cards of a session that is stopping, those only when any are named, for the caller to
// end. A prepared approval is ended by its own flow, so it is returned but not claimed.
func (b *Book) EndSession(session string, on func(machine string) bool, only []string) []*Card {
	named := make(map[string]bool, len(only))
	for _, id := range only {
		named[id] = true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var end []*Card
	for id, c := range b.cards {
		if len(only) > 0 && !named[id] || c.ix.SessionID != session || !on(c.ix.MachineID) || c.prepared == nil && c.claimed {
			continue
		}
		if c.prepared == nil {
			c.claimed = true
		}
		end = append(end, c)
	}
	return end
}

// Detach is a computer going away: its cards that cannot be claimed again, for the caller to end, and the
// Codex questions whose source is unknown from now. A terminal dialog's card is remembered, since the dialog may still
// be there when the computer is back.
func (b *Book) Detach(machine string, now time.Time) (end, unknown []*Card) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, c := range b.cards {
		switch {
		case c.ix.MachineID != machine:
		case c.ix.IsNativeCodexQuestion():
			if !c.nativeSourceUnknown {
				unknown = append(unknown, c)
			}
			c.nativeSourceUnknown = true
		case !c.ix.Resumable:
			end = append(end, c)
			if c.ix.Kind == proto.IxScreen {
				b.screens.NoteDetached(id, machine, c.ix.SessionID, now, c.announced, c.told)
			}
		}
	}
	return end, unknown
}

// CardsOf are the cards session raised on machine, whoever is answering them.
func (b *Book) CardsOf(machine, session string) []*Card {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*Card
	for _, c := range b.cards {
		if c.ix.MachineID == machine && c.ix.SessionID == session {
			out = append(out, c)
		}
	}
	return out
}
