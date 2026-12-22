package sessionexec

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

// ErrStaleGeneration is the fail-closed fence rejection for output that a
// connection generation a newer connection has replaced produced. The output
// is not handed to a peer and the applied cursor is not moved.
var ErrStaleGeneration = errors.New("output belongs to a replaced connection generation")

// Output is the process-long ordering and cursor authority for session output.
// A resident Directory owns one Output for the whole process; every logical
// connection Node shares it, so a reconnect never installs a second per-session
// ordering lock or cursor that can drift from the one the previous generation
// used.
//
// Each session has one serial order (the resident replacement for the node's
// per-connection pushLocks map): a read of new lines and the push that follows
// are one critical section, and concurrent generations queue on the same
// mutex instead of pushing interleaved. It also owns monotonic applied cursors.
//
// Transcript item sequences and runner event sequences are distinct sequence
// spaces, so they are separate cursor lanes under one authority: Items is the
// session.items span watermark the watch path advances, Runner is the
// noderunner event watermark a handover re-dials from. Both only move forward.
type Output struct {
	mu       sync.Mutex
	sessions map[string]*outputSession
}

type outputSession struct {
	// order serializes read-new-lines then push for one session across every
	// connection generation. It is also labelled with its holder's generation so
	// a non-blocking page read can scope its fast path to the same owner.
	order Order
	items Cursor
	// runner is the applied cursor of the runner lineage currently attached to
	// this session. A new runner process lineage starts its event sequence over,
	// so AttachRunner replaces it with a fresh cursor rather than inheriting the
	// prior lineage's high-water mark.
	runner *Cursor
}

// Order is the resident per-session serial output lock shared by every Node
// generation. owner labels the current holder's ConnectionRef generation. The
// label is read atomically: a transient zero while a labelled holder is between
// acquiring the mutex and storing its label is safe, because callers treat a
// non-matching label as "different owner" and take the blocking path.
type Order struct {
	mu    sync.Mutex
	owner atomic.Uint64
}

// Lock acquires the order without labelling an owner generation (generic/direct
// use). Node generations use LockFor so their acquisitions are labelled.
func (o *Order) Lock() { o.mu.Lock() }

// Unlock releases the order and clears the owner label.
func (o *Order) Unlock() {
	o.owner.Store(0)
	o.mu.Unlock()
}

// TryLock acquires the order when it is free, without labelling it.
func (o *Order) TryLock() bool { return o.mu.TryLock() }

// LockAs acquires the order and labels the holder with gen.
func (o *Order) LockAs(gen uint64) {
	o.mu.Lock()
	o.owner.Store(gen)
}

// TryLockAs acquires and labels the holder with gen when the order is free.
func (o *Order) TryLockAs(gen uint64) bool {
	if !o.mu.TryLock() {
		return false
	}
	o.owner.Store(gen)
	return true
}

// OwnerGeneration is the label of the current holder (zero when unlabelled).
func (o *Order) OwnerGeneration() uint64 { return o.owner.Load() }

// Lock is the resident per-session serial order. The caller must not hold a
// Node lock while acquiring it (the established order is output order then the
// node lock inside a push, never the reverse). Node paths use LockFor to label
// the acquisition with their connection generation.
func (o *Output) Lock(id string) *Order { return &o.session(id).order }

// LockFor returns a generation-labelled handle to id's resident order. The
// handle keeps the usual Lock/Unlock/TryLock discipline; its label lets a page
// read distinguish a same-generation refresh from a replaced generation's late
// catch-up.
func (o *Output) LockFor(id string, gen uint64) *Lock {
	return &Lock{order: &o.session(id).order, gen: gen}
}

// Lock is a connection-generation-bound acquisition handle to an Order.
type Lock struct {
	order *Order
	gen   uint64
}

func (l *Lock) Lock() { l.order.LockAs(l.gen) }

// Unlock releases the shared order.
func (l *Lock) Unlock() { l.order.Unlock() }

// TryLock acquires the order for this generation when it is free.
func (l *Lock) TryLock() bool { return l.order.TryLockAs(l.gen) }

// OwnerGeneration reports the current holder's generation label.
func (l *Lock) OwnerGeneration() uint64 { return l.order.OwnerGeneration() }

// SameOwner reports whether the current holder carries this handle's label. A
// false result means a replaced generation (or an unlabelled holder) owns it.
func (l *Lock) SameOwner() bool { return l.order.OwnerGeneration() == l.gen }

func (o *Output) session(id string) *outputSession {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.ensureLocked(id)
}

func (o *Output) ensureLocked(id string) *outputSession {
	st := o.sessions[id]
	if st == nil {
		st = &outputSession{}
		if o.sessions == nil {
			o.sessions = make(map[string]*outputSession)
		}
		o.sessions[id] = st
	}
	return st
}

// Items is the generation-fenced transcript-item cursor lane for id.
func (o *Output) Items(id string) *Cursor { return &o.session(id).items }

// Runner is the applied cursor of id's current runner lineage, nil before any
// runner attaches.
func (o *Output) Runner(id string) *Cursor {
	o.mu.Lock()
	defer o.mu.Unlock()
	if st := o.sessions[id]; st != nil {
		return st.runner
	}
	return nil
}

// AttachRunner opens a fresh runner-lineage cursor for id and publishes it as
// the current runner lane. The caller seeds it from the adopted base.
func (o *Output) AttachRunner(id string) *Cursor {
	o.mu.Lock()
	defer o.mu.Unlock()
	c := &Cursor{}
	o.ensureLocked(id).runner = c
	return c
}

// CommitItems records seq as the applied session-item watermark for id, but
// only while binding is the connection generation currently published by the
// directory. A nil or replaced binding is fenced fail-closed: the cursor is
// untouched and ErrStaleGeneration is returned so a late old-generation push
// can neither regress the watermark nor be recorded as applied.
func (o *Output) CommitItems(id string, seq uint64, binding *Binding[context.Context]) error {
	if binding == nil || !binding.Current() {
		return ErrStaleGeneration
	}
	o.session(id).items.advance(seq, binding.Generation())
	return nil
}

// Cursor is a monotonic applied-sequence watermark. It is safe for concurrent
// use. A cursor never moves backwards: a late or duplicate sequence is ignored.
type Cursor struct {
	mu         sync.Mutex
	applied    uint64
	generation uint64
}

// Value is the highest sequence every event up to which is applied.
func (c *Cursor) Value() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.applied
}

// Generation is the connection generation that last advanced the cursor. It is
// zero until a generation-bound advance records one.
func (c *Cursor) Generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

// Advance moves the watermark to seq when seq is ahead of it. It reports
// whether the watermark moved and never decreases it.
func (c *Cursor) Advance(seq uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if seq <= c.applied {
		return false
	}
	c.applied = seq
	return true
}

// advance records a generation-bound forward move.
func (c *Cursor) advance(seq, generation uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if seq <= c.applied {
		return false
	}
	c.applied = seq
	c.generation = generation
	return true
}
