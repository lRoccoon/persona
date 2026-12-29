package screencard

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Book is the one owner of a screen card's occurrence memory: the probes that
// coalesce its reads, the card answered while its keys settle, and the marks of
// a card disconnected or handed back to the computer. The session list is the
// assistant root's and the pending cards are cardbook's; both call only the
// operations here.
//
// mu guards answered, detached and handedBack. Probes keeps its own lock for
// the reads and looks it coalesces. Lock order when the cards'
// lock is held too is cardbook's -> mu -> Probes.mu; the probes-only operations
// take Probes.mu alone. Nothing here calls back into the root while a lock is
// held: the read callback Probes schedules runs without either lock.
type Book struct {
	mu         sync.Mutex
	probes     Probes
	answered   map[string]answered
	detached   map[string]Gone
	handedBack map[string]Gone
}

// answered holds a card while its answer is in flight and while the keys settle.
type answered struct {
	screen           *Presence
	machine, session string
	createdAt        time.Time
	until            time.Time // zero while the request is in flight
	retry            bool      // the dialog was observed again and needs a look after the quiet time
}

// Observe invalidates the current captures of machine's terminals against the
// list just read.
func (b *Book) Observe(machine string, rows map[string]proto.Session) {
	b.probes.Observe(machine, rows)
}

// Current reports whether the newest read of machine's session is still current.
func (b *Book) Current(machine, session string) bool {
	return b.probes.Current(machine, session)
}

// Schedule coalesces a fresh read of machine's session; the read itself makes
// the card when the screen asks for one.
func (b *Book) Schedule(machine string, sess proto.Session, read func(string, proto.Session)) {
	b.probes.Schedule(machine, sess, read)
}

// Refresh waits for the queued read and reports whether it is still current.
// It must not hold mu while waiting: read runs as a callback and calls back.
func (b *Book) Refresh(ctx context.Context, machine string, sess proto.Session, read func(string, proto.Session)) bool {
	return b.probes.Refresh(ctx, machine, sess, read)
}

// Due adds the terminals whose lost cards are read on to terminals and returns
// the same map.
func (b *Book) Due(terminals map[[2]string]bool, now time.Time) map[[2]string]bool {
	return b.probes.Due(terminals, now)
}

// MarkAnswered remembers card id as answered before its keys go, so a list
// arriving while the keys are on the way does not make the card again.
func (b *Book) MarkAnswered(id, machine, session string, presence *Presence, createdAt time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.answered == nil {
		b.answered = map[string]answered{}
	}
	b.answered[id] = answered{
		screen:    presence,
		machine:   machine,
		session:   session,
		createdAt: createdAt,
	}
}

// HandBack forgets the answer hold for id and remembers the dialog as handed
// back to the computer, so the same dialog gets no new card until it moves on.
func (b *Book) HandBack(id, machine, session string, presence *Presence, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handBackLocked(id, machine, session, presence, now)
}

func (b *Book) handBackLocked(id, machine, session string, presence *Presence, now time.Time) {
	delete(b.answered, id)
	if b.handedBack == nil {
		b.handedBack = map[string]Gone{}
	}
	b.handedBack[id] = NewGone(machine, session, now, presence, false, false)
}

// MovedOnAnswered drops answer holds of machine's session except keep: a
// different dialog read there is a new question.
func (b *Book) MovedOnAnswered(machine, session, keep string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.movedOnAnsweredLocked(machine, session, keep)
}

func (b *Book) movedOnAnsweredLocked(machine, session, keep string) {
	for k, a := range b.answered {
		if a.machine == machine && a.session == session && k != keep {
			delete(b.answered, k)
		}
	}
}

// ScreenCardGate is the one locked decision for a screen read before a card is
// made: a dialog handed back to the computer, the answer-hold cleanup for this
// read, and the hold while an answer is in flight or its quiet window runs.
// It returns admit=false when the same dialog must get no card; retryIn is the
// delay after which the caller re-reads the screen for a held answer (zero when
// no timer is due). Holding mu across the three steps stops a read-only refusal
// settling the answer between the cleanup and the hold check.
func (b *Book) ScreenCardGate(machine string, sess proto.Session, text string, d *screen.Dialog, id string, now time.Time) (admit bool, retryIn time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.handedBackLocked(machine, sess, text, d, now) {
		return false, 0
	}
	b.movedOnAnsweredLocked(machine, sess.SessionID, id)
	hold, retryIn := b.justAnsweredLocked(id, now)
	if hold {
		return false, retryIn
	}
	return true, 0
}

// ForgetAnswer releases id's hold only for the exact occurrence, when the
// dialog changed or the answer failed validation.
func (b *Book) ForgetAnswer(id string, createdAt time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a, ok := b.answered[id]; ok && a.createdAt.Equal(createdAt) {
		delete(b.answered, id)
	}
}

// SettleAnswer records that the answer's keys were sent (readOnly when the
// terminal refused them, which hands the dialog back). It returns the session
// to re-probe after the quiet window when the dialog was already seen once
// again; the caller owns the timer and the node read.
func (b *Book) SettleAnswer(id string, createdAt time.Time, readOnly bool, now time.Time, quiet time.Duration) (machine, session string, retry bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, ok := b.answered[id]
	if !ok || !a.createdAt.Equal(createdAt) {
		return "", "", false
	}
	if readOnly {
		b.handBackLocked(id, a.machine, a.session, a.screen, now)
		return "", "", false
	}
	a.until = now.Add(quiet)
	b.answered[id] = a
	if a.retry {
		return a.machine, a.session, true
	}
	return "", "", false
}

// justAnsweredLocked holds the same dialog until delivery returns and the
// quiet time elapses. Its first repeat schedules a fresh look after the hold.
// Callers hold mu (ScreenCardGate does across the hand-back check).
func (b *Book) justAnsweredLocked(id string, now time.Time) (hold bool, retryIn time.Duration) {
	for k, a := range b.answered {
		if !a.until.IsZero() && !now.Before(a.until) {
			delete(b.answered, k)
		}
	}
	a, ok := b.answered[id]
	if !ok {
		return false, 0
	}
	if !a.retry {
		a.retry = true
		b.answered[id] = a
		if !a.until.IsZero() {
			return true, a.until.Sub(now)
		}
	}
	return true, 0
}

// PruneAnswered drops holds whose screen is gone on this list or whose quiet
// window elapsed.
func (b *Book) PruneAnswered(machine string, rows map[string]proto.Session, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, a := range b.answered {
		gone := a.machine == machine && a.screen.Gone(rows[a.session], now)
		expired := !a.until.IsZero() && now.After(a.until)
		if gone || expired {
			delete(b.answered, k)
		}
	}
}

// PruneHandedBack drops hand-back marks absent from this list or past their
// lifetime.
func (b *Book) PruneHandedBack(machine string, rows map[string]proto.Session, now time.Time, lifetime time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, g := range b.handedBack {
		if (g.On(machine) && g.Absent(rows, now)) || g.Expired(now, lifetime) {
			delete(b.handedBack, k)
		}
	}
}

// MovedOn drops what the reads and the detached marks say of machine's
// terminals that moved on by this list or are too old.
func (b *Book) MovedOn(machine string, list []proto.Session, now time.Time, lifetime time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.probes.MovedOn(machine, list, b.detached, now, lifetime)
}

// handedBackLocked reports whether the read shows the dialog handed back for
// this terminal; it consumes the matching mark. Callers hold mu.
func (b *Book) handedBackLocked(machine string, sess proto.Session, text string, d *screen.Dialog, now time.Time) bool {
	return b.probes.HandedBack(b.handedBack, machine, sess, text, d, now)
}

// Back consumes a detached or put-away occurrence when its card returns,
// carrying whether it rang and whether it was the user's.
func (b *Book) Back(machine, session, id string, dialog bool, now time.Time, grace time.Duration) (back, announced, told bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Back(b.detached, machine, session, id, dialog, now, grace)
}

// Settle notes one read of the card's terminal and records a card that went as
// detached or put away.
func (b *Book) Settle(machine string, sess proto.Session, up Up, text string, d *screen.Dialog, err error, now time.Time) Verdict {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.probes.Settle(machine, sess, up, text, d, err, &b.detached, b.handedBack, now)
}

// NoteDetached remembers a card of machine whose node disconnected while it
// was open: the dialog may still be there when the node returns, and Back then
// recognizes the same occurrence.
func (b *Book) NoteDetached(id, machine, session string, now time.Time, announced, told bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.detached == nil {
		b.detached = map[string]Gone{}
	}
	b.detached[id] = NewGone(machine, session, now, nil, announced, told)
}

// PutAwayIDs names the cards whose terminal could not be read and were put away.
func (b *Book) PutAwayIDs() map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return PutAwayIDs(b.detached)
}
