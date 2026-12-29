package cardbook

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardroute"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stay is one stay of a card at a conversation that is gone: the card's occurrence and the message that carried it.
// The zero Stay is none.
type Stay struct {
	id        string
	createdAt time.Time
	at        time.Time
	routed    bool
}

// NewStay is the stay of card id, created at createdAt, that the message queued at at carried.
func NewStay(id string, createdAt, at time.Time, routed bool) Stay {
	return Stay{id: id, createdAt: createdAt, at: at, routed: routed}
}

func (s Stay) isOf(c *Card) bool {
	return s.id != "" && c != nil && c.ix.ID == s.id && c.route != nil && c.isOccurrence(s.createdAt) && c.route.BindsOccurrence(s.at, s.routed)
}

// StaysWith reports whether the card of s, whose creation time the message kept, still waits at conversation gone.
func (b *Book) StaysWith(gone string, s Stay) bool {
	if s.id == "" || gone == "" || s.createdAt.IsZero() {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[s.id]
	return s.isOf(c) && c.route.IsRung(gone)
}

// Reviewer is a conversation a card is moved to, its computer, and the task it is moved for ("" keeps the card's).
type Reviewer struct{ to, machine, todo string }

// NewReviewer is conversation to on machine, answering for task todo.
func NewReviewer(to, machine, todo string) Reviewer {
	return Reviewer{to: to, machine: machine, todo: todo}
}

// At is the conversation and its computer.
func (r Reviewer) At() (to, machine string) { return r.to, r.machine }

func (c *Card) moveLocked(r Reviewer) {
	c.route.MoveRung(r.to, r.machine)
	if r.todo != "" {
		c.route.BindTodo(r.todo)
	}
}

// FollowMessage moves the card of a message that leaves conversation gone to the message's new reviewer, so the route
// and the queue agree. interim is where an earlier pass may have put it. False says who answers for the card changed
// since ownership was read, or the card moved elsewhere: resolve the reviewer again. A card with no route is left, and so
// is a newer card under the message's ID.
func (b *Book) FollowMessage(gone string, s Stay, r Reviewer, ownership uint64, interim string) bool {
	if s.id == "" || gone == "" || r.to == "" || gone == r.to {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ownership != ownership {
		return false
	}
	c := b.cards[s.id]
	if c == nil || c.claimed || c.route == nil || !s.createdAt.IsZero() && !c.isOccurrence(s.createdAt) {
		return true
	}
	if r.to == c.ix.SessionID {
		return false // a card is never reviewed by the conversation that raised it
	}
	if c.route.IsRung(r.to) {
		if r.todo != "" {
			c.route.BindTodo(r.todo)
		}
		return true
	}
	s.createdAt = cmp.Or(s.createdAt, c.ix.CreatedAt)
	if at := c.route.At(); !s.isOf(c) || at != gone && at != interim {
		return false
	}
	c.moveLocked(r)
	return true
}

// Repoint moves the card of s from conversation gone to r, unless main raised it, r raised it, or who answers for it
// changed since ownership was read.
func (b *Book) Repoint(gone string, s Stay, r Reviewer, main string, ownership uint64) bool {
	if gone == "" || r.to == "" || gone == r.to {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[s.id]
	if b.ownership != ownership || !s.isOf(c) || c.claimed || !c.route.IsRung(gone) || c.ix.SessionID == main || c.ix.SessionID == r.to {
		return false
	}
	c.moveLocked(r)
	return true
}

// WaitingAt are the open cards that wait at conversation gone, but for those main raised and the card of except.
func (b *Book) WaitingAt(gone, main string, except Stay) []proto.Interaction {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []proto.Interaction
	for _, c := range b.cards {
		if !c.claimed && c.route.IsRung(gone) && c.ix.SessionID != main && !except.isOf(c) {
			out = append(out, c.ix)
		}
	}
	return out
}

// MoveWaiting moves ix from conversation gone to r, while the same card still waits there.
func (b *Book) MoveWaiting(ix proto.Interaction, gone string, r Reviewer) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[ix.ID]
	if c == nil || c.claimed || !c.isOccurrence(ix.CreatedAt) || !c.route.IsRung(gone) {
		return false
	}
	c.moveLocked(r)
	return true
}

// Takeover is what TakeOver decided.
type Takeover = int

const (
	TakeoverMoot   Takeover = iota // the card or the message is no longer what it was: only the message goes
	TakeoverRetry                  // who answers for the card changed meanwhile: resolve the reviewer again
	TakeoverNobody                 // only the conversation that raised the card is left to review it
	TakeoverQueue                  // the message is to be queued for the reviewer returned
)

// Taken is a card TakeOver moved, for PutBack when the message could not be queued.
type Taken struct {
	card  *Card
	route *cardroute.Route
	from  cardroute.Snapshot
	to    string
}

// TakeOver moves the card that message w carried to a gone conversation, on computer machine, to r. A card moved by
// someone else meanwhile keeps its place, and the message follows it there; home is used when that place names no
// computer. same compares computers and must not call Book. It is called under the relay queues' lock.
func (b *Book) TakeOver(w Wake, card proto.Interaction, machine string, r Reviewer, home string, ownership uint64, now time.Time,
	same func(a, b string) bool) (Takeover, Reviewer, Taken) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[w.id]
	if c == nil || c.claimed || c.route == nil || !c.isOccurrence(card.CreatedAt) {
		return TakeoverMoot, Reviewer{}, Taken{}
	}
	at := c.route.At()
	if at == w.to && !same(c.route.MachineAt(), machine) || b.ownership != ownership {
		return TakeoverRetry, r, Taken{}
	}
	if at != "" && at != w.to { // moved meanwhile: where it waits now is who answers for it
		r = Reviewer{to: at, machine: cmp.Or(c.route.MachineAt(), home)}
	}
	if r.to == c.ix.SessionID {
		here := w
		here.to = at
		if w.createdAt.IsZero() || b.wokenLocked(here, now) == nil {
			return TakeoverMoot, r, Taken{}
		}
		return TakeoverNobody, r, Taken{}
	}
	if r.to == w.to {
		return TakeoverMoot, r, Taken{}
	}
	if at != "" && at != w.to {
		return TakeoverQueue, r, Taken{}
	}
	if at == w.to && b.wokenLocked(w, now) == nil {
		return TakeoverMoot, r, Taken{}
	}
	taken := Taken{card: c, route: c.route, from: c.route.Snapshot(), to: r.to}
	c.moveLocked(r)
	return TakeoverQueue, r, taken
}

// PutBack returns a card TakeOver moved to where it was, while it is the same card and still where TakeOver put it.
func (b *Book) PutBack(t Taken) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isCurrentLocked(t.card) && t.card.route == t.route {
		t.route.RestoreAt(t.from, t.to)
	}
}
