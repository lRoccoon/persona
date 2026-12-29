package cardbook

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

// HeldAsks are the cards of task todo that wait with conversation to, as its next message lists them.
func (b *Book) HeldAsks(todo, to string, now time.Time) supervisequeue.HeldAsks {
	b.mu.Lock()
	defer b.mu.Unlock()
	var list supervisequeue.HeldAsks
	for _, c := range b.cards {
		if c.route.HeldBy(todo, to) {
			list.Add(c.ix, c.route.Step(), c.route.Reminded(), !c.claimed && !c.told && c.answerDelivery.IsOpen(), now)
		}
	}
	return list
}

// WakeInFlight reports whether a wake is carrying a card of task todo to conversation to now.
func (b *Book) WakeInFlight(todo, to string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cards {
		if !c.claimed && !c.told && c.route.WakeInFlightFor(todo, to) {
			return true
		}
	}
	return false
}

// OnTheirWay are the unanswered cards that wait with a conversation.
func (b *Book) OnTheirWay() []proto.Interaction {
	return b.collect(func(c *Card) bool { return c.route != nil && !c.claimed })
}

// Escalated are the unanswered cards the user has because a supervisor passed them up.
func (b *Book) Escalated() []proto.Interaction {
	return b.collect(func(c *Card) bool {
		_, noted := b.escalations.cards[c.ix.ID]
		// One restored after a restart is not told again, and still the owner's.
		return !c.claimed && (c.told || noted) && (c.ix.Delegate != nil || noted)
	})
}

func (b *Book) collect(match func(*Card) bool) []proto.Interaction {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []proto.Interaction
	for _, c := range b.cards {
		if match(c) {
			out = append(out, c.ix)
		}
	}
	return out
}

// AnswersFrom is the task conversation self answers card id for, when it may: main says self is the main conversation.
func (b *Book) AnswersFrom(id, self string, main bool) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || c.route == nil || c.claimed || self == c.ix.SessionID {
		return "", false
	}
	return c.route.AnswersFrom(self, main)
}

// RungOf is when card id reached conversation to, where it still waits, and the computer that runs on.
func (b *Book) RungOf(id, to string) (held time.Time, machine string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.cards[id]; c != nil {
		return c.route.RelayBinding(to)
	}
	return time.Time{}, "", false
}

// StillWith are the cards among ids that wait with conversation to. raised, when known, is when the card was raised: a
// newer one under the same ID is not it.
func (b *Book) StillWith(to string, ids []string, raised time.Time) []proto.Interaction {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []proto.Interaction
	for _, id := range ids {
		c := b.cards[id]
		if c == nil || c.claimed || !raised.IsZero() && !c.isOccurrence(raised) {
			continue
		}
		if _, _, waits := c.route.RelayBinding(to); waits {
			out = append(out, c.displayLocked())
		}
	}
	return out
}

// TaskAt is the A2A task an agent rung is asked on, for the stay that began at held.
func (b *Book) TaskAt(id string, held time.Time) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.cards[id]; c != nil && c.route.BindsOccurrence(held, true) {
		task, _ := c.route.TaskAtStep()
		return task
	}
	return ""
}

// SignalFor is the conversation a fresh signal about card id of task todo goes to, while its first one did not get it;
// gone says no card is pending under id.
func (b *Book) SignalFor(id, todo string) (to string, ok, gone bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil {
		return "", false, true
	}
	if c.claimed || c.told {
		return "", false, false
	}
	to, ok = c.route.SignalRung(todo)
	return to, ok, false
}

// Untold are the IDs of the open cards the user was not told of that match, of task todo's by their way or by a
// session of. A card that is being decided on for the user, or a terminal's that waits with nobody, is not one.
func (b *Book) Untold(todo string, match func(proto.Interaction) bool, of func(machine, session string) bool) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var ids []string
	for id, c := range b.cards {
		if c.claimed || c.told || c.route == nil && (c.ix.Delegating || c.ix.Kind == proto.IxScreen) || !match(c.ix) {
			continue
		}
		if c.route != nil && c.route.Todo() == todo || of(c.ix.MachineID, c.ix.SessionID) {
			ids = append(ids, id)
		}
	}
	return ids
}

// HeldFrom are the open cards, not told and not private, that wait with a conversation, each with its task.
func (b *Book) HeldFrom() (cards []proto.Interaction, todos map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	todos = map[string]string{}
	for id, c := range b.cards {
		if c.route != nil && !c.claimed && !c.told && !c.ix.Private {
			cards = append(cards, c.ix)
			todos[id] = c.route.Todo()
		}
	}
	return cards, todos
}

// HeldFor is card id while it waits with conversation to for task todo, and since when.
func (b *Book) HeldFor(id, to, todo string) (ix proto.Interaction, held time.Time, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || c.claimed || !c.route.IsFor(to, todo) {
		return proto.Interaction{}, time.Time{}, false
	}
	return c.ix, c.route.Held(), true
}
