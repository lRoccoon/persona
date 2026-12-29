package cardbook

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Wake identifies the message that carries a card to a conversation: the card's occurrence and the stay at the rung
// the message was queued for. A message left from an earlier rung, or from an earlier card under the ID, binds nothing.
type Wake struct {
	id, to    string
	createdAt time.Time // zero in messages queued before it was kept
	at        time.Time
	routed    bool // at is when the card reached the rung, rather than when its route began
}

// NewWake is the message queued at for card id at conversation to.
func NewWake(id, to string, createdAt, at time.Time, routed bool) Wake {
	return Wake{id: id, to: to, createdAt: createdAt, at: at, routed: routed}
}

// wokenLocked is the open card w still carries to its conversation.
func (b *Book) wokenLocked(w Wake, now time.Time) *Card {
	c := b.cards[w.id]
	if c == nil || c.claimed || c.told || c.route == nil || !now.Before(c.ix.ExpiresAt) ||
		!w.createdAt.IsZero() && !c.isOccurrence(w.createdAt) || !c.route.BindsWake(w.to, w.at, w.routed, now) {
		return nil
	}
	return c
}

// Woken is the card w still carries, while its conversation may decide it.
func (b *Book) Woken(w Wake, now time.Time) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.wokenLocked(w, now)
	if c == nil {
		return proto.Interaction{}, false
	}
	return c.ix, true
}

// LiveRung is where the card of w waits now, and whether w, sent there, would still carry it.
func (b *Book) LiveRung(w Wake, now time.Time) (to, machine string, carried bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[w.id]
	if c == nil || c.route == nil {
		return "", "", false
	}
	w.to = c.route.At()
	return w.to, c.route.MachineAt(), b.wokenLocked(w, now) != nil
}

// NoteDelivered records that w reached its conversation; on a custody chain the rung's hold starts now.
func (b *Book) NoteDelivered(w Wake, now time.Time) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.wokenLocked(w, now)
	if c == nil {
		return proto.Interaction{}, false
	}
	if w.routed {
		c.route.MarkChainDelivered(w.to, w.at, now)
	}
	c.route.MarkDeliveredAt(w.at, w.routed)
	return c.ix, true
}

// NoteDeliveryFailed records that nothing could be queued for card id at the rung it reached at held.
func (b *Book) NoteDeliveryFailed(id string, held time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.cards[id]; c != nil && c.route != nil {
		c.route.MarkDeliveryFailedAt(held)
	}
}

// NoteAsksDelivered records that conversation to received task todo's asks: the cards ids, or all of them when none
// is named.
func (b *Book) NoteAsksDelivered(todo, to string, ids []string) {
	named := make(map[string]bool, len(ids))
	for _, id := range ids {
		named[id] = true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, c := range b.cards {
		if c.route != nil && (len(ids) == 0 || named[id]) {
			c.route.MarkDeliveredFor(todo, to)
		}
	}
}

// ShowInTurn records that conversation to saw card id, which reached it at at, in its turn; waking marks that a wake
// carrying it is in flight. since and inTurn are what UndoShown puts back.
func (b *Book) ShowInTurn(to, id string, at, now time.Time, waking bool) (since, inTurn time.Time, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || c.claimed || c.told || !now.Before(c.ix.ExpiresAt) {
		return time.Time{}, time.Time{}, false
	}
	return c.route.BeginShownInTurn(to, at, now, waking)
}

// KeepShown ends the wake that showed the card, which went through.
func (b *Book) KeepShown(to, id string, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.cards[id]; c != nil && c.route != nil {
		c.route.ClearWakeInFlightAt(to, at)
	}
}

// UndoShown takes back a showing whose wake failed, while the card is still open where it was shown.
func (b *Book) UndoShown(to, id string, at, since, inTurn, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil {
		return false
	}
	return c.route.UndoShownInTurn(to, at, since, inTurn, !c.claimed && !c.told && now.Before(c.ix.ExpiresAt))
}

// AfterWake is what a finished wake's card needs: carried says it is still that conversation's to decide, todo the
// task it is for. An unattended permission whose reviewer's turn failed is let go here (released).
func (b *Book) AfterWake(w Wake, failed bool, now time.Time) (todo string, carried, released bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.wokenLocked(w, now)
	if c == nil {
		return "", false, false
	}
	if failed && c.route.ReleaseFailedUnattended(now, failed) {
		return "", true, true
	}
	return c.route.Todo(), true, false
}
