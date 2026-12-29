package cardbook

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func (b *Book) sameLocked(ix proto.Interaction) *Card {
	if c := b.cards[ix.ID]; c != nil && c.isOccurrence(ix.CreatedAt) {
		return c
	}
	return nil
}

// NoteTold records that ix is the user's now. A newer card under the ID was not told yet.
func (b *Book) NoteTold(ix proto.Interaction) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.sameLocked(ix); c != nil {
		c.told = true
	}
}

// NotePushed records that a phone was pushed for ix.
func (b *Book) NotePushed(ix proto.Interaction) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.sameLocked(ix); c != nil {
		c.pushed = true
	}
}

// NoteDecision records which of the owner's own decisions ix is, while it has none.
func (b *Book) NoteDecision(ix proto.Interaction, class proto.DecisionClass) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.sameLocked(ix); c != nil && !c.claimed && !c.ix.DecisionClass.Valid() {
		c.ix.DecisionClass = class
	}
}

// Suggest puts suggestion on the card pending under ix's ID.
func (b *Book) Suggest(ix proto.Interaction, suggestion *proto.RuleSuggestion) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.cards[ix.ID]; c != nil {
		c.ix.Suggestion = suggestion
	}
}

// ChangeSuggestion replaces ix's suggestion, and is ix as it is shown now.
func (b *Book) ChangeSuggestion(ix proto.Interaction, suggestion *proto.RuleSuggestion) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.sameLocked(ix)
	if c == nil {
		return proto.Interaction{}, false
	}
	c.ix.Suggestion = suggestion
	return c.ix, true
}

// Delegate marks that the assistant decides on card id for the user.
func (b *Book) Delegate(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.cards[id]; c != nil {
		c.ix.Delegating = true
	}
}

// Undelegate ends that, with what the assistant found (ix.Delegate), while the card is still open and untold.
func (b *Book) Undelegate(ix proto.Interaction) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[ix.ID]
	if c == nil || c.claimed || c.told {
		return false
	}
	c.ix.Delegating, c.ix.Delegate = false, ix.Delegate
	return true
}

// Release lets card id outlive the call that asked it. False when it is being answered: the answer goes to the call.
// found says a card was pending.
func (b *Book) Release(id string) (ix proto.Interaction, found, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil {
		return proto.Interaction{}, false, true
	}
	if c.claimed {
		return proto.Interaction{}, true, false
	}
	c.ix.Resumable = true
	return c.ix, true, true
}

// NoteSeen starts the short countdown of card id, one only the owner answers in time, when they first saw it. ttl is
// used when the card brought none. changed says the card's deadline is new; found that such a card waits.
func (b *Book) NoteSeen(id string, timed func(proto.Interaction) bool, ttl func(proto.Interaction) time.Duration, now time.Time) (ix proto.Interaction, changed, found bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || c.claimed || !timed(c.ix) {
		return proto.Interaction{}, false, false
	}
	if c.ix.SeenAt != nil {
		return proto.Interaction{}, false, true
	}
	now = now.UTC()
	c.ix.SeenAt = &now
	left := c.seenTTL
	if left <= 0 {
		left = ttl(c.ix)
	}
	if next := now.Add(left); left > 0 && (c.ix.ExpiresAt.IsZero() || next.Before(c.ix.ExpiresAt)) {
		c.ix.ExpiresAt = next
	}
	if c.deadlineChanged != nil {
		select {
		case c.deadlineChanged <- struct{}{}:
		default:
		}
	}
	return c.ix, true, true
}

// PinNamed is the card a node's event names by id only, so that what it says cannot reach a later card.
func (b *Book) PinNamed(id string) (*Card, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil {
		return nil, time.Time{}
	}
	return c, c.ix.CreatedAt
}

// NodeEnd is a node's word that a card is over.
type NodeEnd = int

const (
	NodeEndAbsent   NodeEnd = iota // no card is pending under the ID
	NodeEndOther                   // another card is, or an approval kept for the owner: nothing ends
	NodeEndApproval                // an approval, ended by its own flow
	NodeEndCard                    // the card is the caller's to end
)

// EndedAtNode is what a node's word that card id, created at at, is over ends. only pins one card; inTerminal says it
// was answered in the terminal.
func (b *Book) EndedAtNode(id string, only *Card, at time.Time, inTerminal bool) (NodeEnd, *Card, proto.Interaction) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if only != nil && c != only {
		return NodeEndOther, nil, proto.Interaction{}
	}
	if c == nil {
		return NodeEndAbsent, nil, proto.Interaction{}
	}
	named := at.IsZero() || c.isOccurrence(at)
	if a := c.prepared; a != nil {
		if !named || c.ix.Detachable && a.waiting {
			return NodeEndOther, nil, proto.Interaction{}
		}
		return NodeEndApproval, c, c.ix
	}
	if !named {
		return NodeEndOther, nil, proto.Interaction{}
	}
	c.inTerminal = c.inTerminal || inTerminal
	return NodeEndCard, c, c.ix
}

// ForAnswer is card id as it is shown, while an answer to it could be taken.
func (b *Book) ForAnswer(id string) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || c.claimed || c.persisting != nil || !c.answerDelivery.IsOpen() {
		return proto.Interaction{}, false
	}
	return c.displayLocked(), true
}

// StandingFor reports whether ix may be answered under a standing authorization: open, untold, and a hook's.
func (b *Book) StandingFor(ix proto.Interaction) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.openLocked(ix)
	return c != nil && c.local == nil
}

// Undecided reports whether ix, which the assistant was deciding on before a restart, is still to be decided.
func (b *Book) Undecided(ix proto.Interaction) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.openLocked(ix)
	return c != nil && !c.ix.Delegating
}

// Reattach is the card pending under id that a waiter may join without a hook of its own; approval says it is one.
func (b *Book) Reattach(id string) (c *Card, approval, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c = b.cards[id]
	if c == nil || c.local != nil {
		return nil, false, false
	}
	return c, c.prepared != nil, true
}
