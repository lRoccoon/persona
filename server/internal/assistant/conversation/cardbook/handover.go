package cardbook

import (
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardroute"
	"github.com/nwverse/persona/server/internal/proto"
)

// NewEscalation is a card's way to the user; explicit says a supervisor asked for it.
func NewEscalation(todo string, explicit, inApp bool, level, key, whyOwner string) Escalation {
	return Escalation{todo: todo, explicit: explicit, inApp: inApp, level: level, key: key, whyOwner: whyOwner}
}

func (e Escalation) stamped(now time.Time) Escalation { e.at = now; return e }

type released struct {
	Cards     []proto.Interaction
	MaybeTold map[string]bool // questions that may have rung before a restart
	Save      cardburst.EscalatedSnapshot
}

// Released are the cards ReleaseToUser took off their way, and the escalations to save when there are any.
type Released = released

// ReleaseToUser takes the cards ids off their way for the user, those still open and not told, and notes how they
// reached them. fingerprint names a card's dialog; it must not call Book.
func (b *Book) ReleaseToUser(ids []string, d *proto.Delegate, esc Escalation, fingerprint func(proto.Interaction) string, now time.Time) Released {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := Released{MaybeTold: map[string]bool{}}
	for _, id := range ids {
		c := b.cards[id]
		if c == nil || c.claimed || c.told {
			continue
		}
		if c.route != nil && c.route.MaybeTold() {
			out.MaybeTold[id] = true
		}
		c.unrouteLocked()
		if esc.level != "" {
			c.ix.PushLevel = esc.level
		}
		if d != nil {
			own := *d
			c.ix.Delegate = &own
		}
		out.Cards = append(out.Cards, c.ix)
	}
	if len(out.Cards) == 0 {
		return out
	}
	for _, ix := range out.Cards {
		b.escalations.noteLocked(ix.ID, fingerprint(ix), esc.stamped(now))
	}
	out.Save = b.escalations.snapshotLocked(now)
	return out
}

// Why a card cannot be handed to the owner by the conversation that asks.
var (
	ErrNotHeld      = errors.New("the card is not pending with this conversation")
	ErrOfTask       = errors.New("the card belongs to a task")
	ErrDecideItself = errors.New("the last conversation of a custody chain decides the card itself")
)

type handoff struct {
	Ix       proto.Interaction
	Todo     string             // with ErrOfTask: the task
	Climbed  *RouteMove         // it went one conversation up its custody chain instead
	Before   cardroute.Snapshot // the rung whose wakes are to be retired
	Escalate cardburst.EscalatedSnapshot
}

// Handoff is what HandToOwner came to.
type Handoff = handoff

// HandToOwner gives the owner card id, which conversation self holds and no task supervises. On a custody chain it
// goes one conversation up instead, unless self is the last and the owner must decide (whyOwner). check may refuse;
// save keeps the handoff of a card that outlives its process, before self loses the card, and a failure leaves
// everything as it was. Neither may call Book.
func (b *Book) HandToOwner(self, id string, d proto.Delegate, esc Escalation, reminders int, now time.Time,
	check func(proto.Interaction) error, save func(proto.Interaction) error) (Handoff, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if self == "" || c == nil || c.claimed || c.told || !c.answerDelivery.IsOpen() || c.route == nil ||
		!now.Before(c.ix.ExpiresAt) || c.ix.SessionID == self || !c.route.IsRung(self) {
		return Handoff{}, ErrNotHeld
	}
	r := c.route
	if todo := r.Todo(); todo != "" {
		return Handoff{Todo: todo}, ErrOfTask
	}
	before := r.Snapshot()
	if r.OnChain() {
		if r.Step()+1 < r.Len() {
			to, machine, step := r.ClimbChain(now, reminders)
			return Handoff{Ix: c.ix, Before: before,
				Climbed: &RouteMove{Ix: c.ix, From: self, To: to, Machine: machine, Step: step, Held: r.Held()}}, nil
		}
		if esc.whyOwner == "" {
			return Handoff{Ix: c.ix}, ErrDecideItself
		}
	}
	if err := check(c.ix); err != nil {
		return Handoff{}, err
	}
	ix := c.ix
	ix.Delegating, ix.Delegate, ix.PushLevel = false, &d, esc.level
	if ix.Resumable {
		if err := save(ix); err != nil {
			return Handoff{}, err
		}
	}
	c.route, c.told, c.handedToOwner, c.ix = nil, true, true, ix
	b.escalations.noteLocked(id, "", esc.stamped(now))
	return Handoff{Ix: ix, Before: before, Escalate: b.escalations.snapshotLocked(now)}, nil
}

// ClimbTask moves the cards ids of a supervised task that self holds one conversation up, onto l.
func (b *Book) ClimbTask(self string, ids []string, l Ladder, now time.Time) (up, chain []RouteMove) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range ids {
		c := b.cards[id]
		if c == nil || c.route == nil || c.claimed || c.told || !c.route.IsRung(self) {
			continue
		}
		step := c.route.ClimbTaskLadder(l.rungs, l.machines, now)
		m := RouteMove{Ix: c.ix, From: self, To: c.route.At(), Machine: c.route.MachineAt(), Step: step, Held: c.route.Held()}
		if c.route.OnChain() {
			chain = append(chain, m)
		} else {
			up = append(up, m)
		}
	}
	return up, chain
}

// WakeEnd is what became of a card whose conversation was woken for it and ended its turn without deciding it.
type WakeEnd = int

const (
	WakeMoot     WakeEnd = iota // the card is not with that conversation any more
	WakeClimbed                 // it went one conversation up
	WakeParked                  // it stays with the last conversation of its chain, which was reminded often enough
	WakeReleased                // it is the user's in the app now
)

// EndWakeUndecided moves the card a wake left undecided. onChain reports a move on a custody chain, to be relayed.
func (b *Book) EndWakeUndecided(w Wake, reminders int, now time.Time) (end WakeEnd, m RouteMove, onChain bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.wokenLocked(w, now)
	if c == nil {
		return WakeMoot, RouteMove{}, false
	}
	r := c.route
	if w.routed && r.OnChain() {
		to, machine, step := r.ClimbChain(now, reminders)
		m = RouteMove{Ix: c.ix, From: w.to, To: to, Machine: machine, Step: step, Held: r.Held()}
		if to == "" {
			return WakeParked, m, true
		}
		return WakeClimbed, m, true
	}
	if w.routed && !r.Parked() && r.Step()+1 < r.Len() {
		todo, next, step := r.AdvanceAfterWake(now)
		return WakeClimbed, RouteMove{Ix: c.ix, Todo: todo, From: w.to, To: next, Step: step}, false
	}
	todo := r.Todo()
	ix := c.unrouteLocked()
	c.told = true
	if todo != "" {
		b.escalations.init()
		b.escalations.cards[ix.ID] = Escalation{todo: todo, at: now, inApp: true}
	}
	return WakeReleased, RouteMove{Ix: ix, From: w.to}, false
}

type transferred struct {
	Moves []RouteMove
	undo  []routeUndo
	to    string
}

type routeUndo struct {
	card   *Card
	route  *cardroute.Route
	before cardroute.Snapshot
}

// Transferred are the cards a change of supervisor moved; UndoTransfer puts them back when it could not be saved.
type Transferred = transferred

// Transfer moves the open cards that wait below target to it. moves says, for a card that waits at from for task
// todo ("" when it was bound to none), which task it moves for; "" leaves the card. It must not call Book.
func (b *Book) Transfer(target string, now time.Time, moves func(todo, from string, ix proto.Interaction) string) Transferred {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := Transferred{to: target}
	for _, c := range b.cards {
		r := c.route
		// A claimed card is already committing an answer and stays with its claimant. A delivered rung is moved all the
		// same: its old supervisor must not answer after the ownership moved.
		if c.claimed || r == nil || r.At() == "" || r.At() == target {
			continue
		}
		from := r.At()
		todo := moves(r.Todo(), from, c.ix)
		if todo == "" {
			continue
		}
		out.undo = append(out.undo, routeUndo{card: c, route: r, before: r.Snapshot()})
		r.Retarget(target, todo, now)
		out.Moves = append(out.Moves, RouteMove{Ix: c.ix, Todo: r.Todo(), From: from, To: target})
	}
	return out
}

// UndoTransfer puts back each route t moved, while the same card is still on the same route where t left it.
func (b *Book) UndoTransfer(t Transferred) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, u := range t.undo {
		if b.isCurrentLocked(u.card) && u.card.route == u.route {
			u.route.RestoreAt(u.before, t.to)
		}
	}
}
