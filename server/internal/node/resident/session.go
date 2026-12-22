package resident

import (
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// Router is the stable ownership handle of a process-long Resident session.
//
// A Resident node runs one logical hub Connection (L2, the node root package's
// *Node) at a time. Every live conversation of that process shares the SAME
// Router: a reconnect binds the router once to the new Connection, instead of
// traversing every assistantProc and rebinding its owner. Because the binding is
// an atomic generation pointer, output, event and result paths resolve the
// current Connection through Load without taking a session lock, and a failure
// that raced an adoption always reaches the generation that currently owns the
// session (#34694).
//
// A Node without a Resident (stdio / ServeStandalone, #4259) gives each of its
// processes a private Router bound to that one Connection; the process still
// ends when the Connection ends.
//
// Router is safe for concurrent use and nil-safe: a nil Router loads the zero
// Connection, matching the zero value of the former per-process
// sessionexec.ConnectionRef.
type Router[C any] struct {
	ref   sessionexec.ConnectionRef[C]
	bound atomic.Bool
}

// NewRouter returns an unbound Router.
func NewRouter[C any]() *Router[C] { return &Router[C]{} }

// Bind publishes c as the current Connection and returns its generation
// binding. A nil receiver is a no-op and returns nil; callers that need to bind
// must have a non-nil Router (the assembly always supplies one).
func (r *Router[C]) Bind(c C) *sessionexec.Binding[C] {
	if r == nil {
		return nil
	}
	r.bound.Store(true)
	return r.ref.Bind(c)
}

// BindOnce publishes c as the FIRST Connection exactly once: concurrent first
// users all agree on one binding. Later reconnect generations use Bind. It
// returns the published/current binding; a nil receiver returns nil.
func (r *Router[C]) BindOnce(c C) *sessionexec.Binding[C] {
	if r == nil {
		return nil
	}
	if r.bound.CompareAndSwap(false, true) {
		return r.ref.Bind(c)
	}
	return r.ref.Snapshot()
}

// BindIfCurrent publishes c only when the router's current Connection is not
// c. A startup-direct birth already bound its Node once, so the follow-up adopt
// stays on that generation; a reconnect Node is a different value and receives
// one fresh generation. C must be comparable to tell equal Connections apart.
// A nil router is a no-op.
func BindIfCurrent[C comparable](r *Router[C], c C) {
	if r == nil || r.Load() == c {
		return
	}
	r.Bind(c)
}

// Load returns the current Connection, or the zero value when unbound or r nil.
func (r *Router[C]) Load() C {
	if r == nil {
		var zero C
		return zero
	}
	return r.ref.Load()
}

// Snapshot returns the current generation binding, or nil when unbound.
func (r *Router[C]) Snapshot() *sessionexec.Binding[C] {
	if r == nil {
		return nil
	}
	return r.ref.Snapshot()
}

// Release clears the current binding generation without replacing it with a
// value. It is used when a Connection detaches; the next Bind publishes the
// replacement generation.
func (r *Router[C]) Release() bool {
	if r == nil {
		return false
	}
	return r.ref.Snapshot().Release()
}

// Sessions is the unique process-long authority table of live resident
// conversations, keyed by public session id. The node root package instantiates
// it with its concrete process type; the kernel stays node-free so the
// reconnect/no-handoff contract is testable in isolation.
//
// Lock contract: Sessions is a typed collection, not a lock of its own. Every
// access is serialized by the Resident session lock the node assembly holds
// (assistantKeeper.mu, documented in assistant_keep.go). Compound
// claim/check/delete sections take that lock once and call several methods
// without releasing it, so the table and the keeper's other cross-connection
// state (stoppedTasks, fallbacks, policy) change atomically. The resident
// package tests serialize access with their own mutex to exercise the same
// contract.
//
// The per-Connection Node.processes index is only a derived view: it is rebuilt
// from Sessions when a Connection activates and drained when it ends. The
// authority entries are never deleted and reinserted on a healthy reconnect;
// only a process that exits or fails installation is removed.
type Sessions[P comparable] struct {
	m map[string]P
}

// NewSessions returns an empty authority table.
func NewSessions[P comparable]() *Sessions[P] {
	return &Sessions[P]{m: map[string]P{}}
}

// Set records p for id. Caller holds the Resident session lock.
func (s *Sessions[P]) Set(id string, p P) { s.m[id] = p }

// StoreLocked locks mu, records p, and unlocks it: the single-write fast path
// for a birth/restore that does not join a compound section. Compound claim/check
// sections still lock the owner's mutex once and call Set directly.
func (s *Sessions[P]) StoreLocked(mu sync.Locker, id string, p P) {
	mu.Lock()
	s.Set(id, p)
	mu.Unlock()
}

// Ensure records p for id only when id is absent or holds another entry. It is
// an idempotent back-fill for a process the caller already knows is current.
// Caller holds the Resident session lock.
func (s *Sessions[P]) Ensure(id string, p P) {
	if cur, ok := s.m[id]; !ok || cur != p {
		s.m[id] = p
	}
}

// Get returns the entry for id. Caller holds the Resident session lock.
func (s *Sessions[P]) Get(id string) (P, bool) {
	p, ok := s.m[id]
	return p, ok
}

// Has reports whether id currently holds exactly p (identity comparison).
// Caller holds the Resident session lock.
func (s *Sessions[P]) Has(id string, p P) bool { return s.m[id] == p }

// Present reports whether id has any entry. Caller holds the Resident lock.
func (s *Sessions[P]) Present(id string) bool { _, ok := s.m[id]; return ok }

// Delete removes id. Caller holds the Resident session lock.
func (s *Sessions[P]) Delete(id string) { delete(s.m, id) }

// DeleteIf removes id only when its current entry is want. It returns true when
// this call removed the entry, so an exiting generation can never delete a
// replacement process that reused the id. Caller holds the Resident lock.
func (s *Sessions[P]) DeleteIf(id string, want P) bool {
	if cur, ok := s.m[id]; ok && cur == want {
		delete(s.m, id)
		return true
	}
	return false
}

// Len returns the number of authority entries. Caller holds the Resident lock.
func (s *Sessions[P]) Len() int { return len(s.m) }

// Clone returns a shallow copy of the table for iteration after the lock is
// released. Caller holds the Resident session lock.
func (s *Sessions[P]) Clone() map[string]P {
	out := make(map[string]P, len(s.m))
	for id, p := range s.m {
		out[id] = p
	}
	return out
}

// Drain atomically takes every entry and empties the table (process exit).
// Caller holds the Resident session lock.
func (s *Sessions[P]) Drain() map[string]P {
	out := s.m
	s.m = map[string]P{}
	return out
}

// Range visits every entry; it stops when fn returns false. Caller holds the
// Resident session lock and fn must not mutate the table.
func (s *Sessions[P]) Range(fn func(id string, p P) bool) {
	for id, p := range s.m {
		if !fn(id, p) {
			return
		}
	}
}
