package background

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/background/internal/door"
)

// Look opens the book to its testkit without exposing the maps or the lock.
type Look struct{ book *Book }

// Look obtains the test handle with the door key.
func (b *Book) Look(_ door.Key) Look { return Look{book: b} }

// StartFlightActive reports whether a start flight is running.
func (l Look) StartFlightActive() bool {
	l.book.mu.Lock()
	defer l.book.mu.Unlock()
	return l.book.reviewer.StartingLocked()
}

// TryBookLock reports whether the book lock is free at that instant (the probe must not hold it).
func (l Look) TryBookLock() bool {
	if !l.book.mu.TryLock() {
		return false
	}
	l.book.mu.Unlock()
	return true
}

// ResetForks simulates a restart by dropping the in-memory fork table and its loaded flag.
func (l Look) ResetForks() {
	l.book.rounds.mu.Lock()
	defer l.book.rounds.mu.Unlock()
	l.book.rounds.forks = nil
	l.book.rounds.forksLoaded = false
}

// Auth returns the authorization backoff and the tool that was denied.
func (l Look) Auth() (trips int, until time.Time, tool string, alerted bool) {
	l.book.rounds.mu.Lock()
	defer l.book.rounds.mu.Unlock()
	br := &l.book.rounds.breaker
	return br.authTrips, br.authUntil, br.lastDeniedTool, br.authAlerted
}

// Task returns a to-do's backoff, zero when it has none.
func (l Look) Task(id string) (noOps, trips int, until time.Time, reason string, alerted bool) {
	l.book.rounds.mu.Lock()
	defer l.book.rounds.mu.Unlock()
	st := cmp.Or(l.book.rounds.breaker.byTodo[id], &breakerState{})
	return st.noOps, st.trips, st.trippedUntil, st.reason, st.alerted
}

// SetTask replaces a to-do's backoff.
func (l Look) SetTask(id string, noOps, trips int, until time.Time, reason string, alerted bool) {
	l.book.rounds.mu.Lock()
	defer l.book.rounds.mu.Unlock()
	*l.book.rounds.breaker.ensureTask(id) = breakerState{noOps: noOps, trips: trips, trippedUntil: until, reason: reason, alerted: alerted}
}

// Round returns the open round's number, 0 when none is open, and whether it made progress.
func (l Look) Round() (seq uint64, progressed bool) {
	l.book.rounds.mu.Lock()
	defer l.book.rounds.mu.Unlock()
	active := cmp.Or(l.book.rounds.breaker.active, &activeRound{})
	return active.seq, active.progressed
}

// ForkCount returns the number of attested forks.
func (l Look) ForkCount() int {
	l.book.rounds.mu.Lock()
	defer l.book.rounds.mu.Unlock()
	return len(l.book.rounds.forks)
}

// ByTodoCount returns the number of per-to-do breaker states.
func (l Look) ByTodoCount() int {
	l.book.rounds.mu.Lock()
	defer l.book.rounds.mu.Unlock()
	return len(l.book.rounds.breaker.byTodo)
}
