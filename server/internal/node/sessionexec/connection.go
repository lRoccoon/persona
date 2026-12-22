package sessionexec

import "sync/atomic"

// ConnectionRef publishes one immutable binding per logical connection.
// A transport resume keeps its binding. Replacement publishes a fresh
// generation, even if the same endpoint is bound again.
type ConnectionRef[T any] struct {
	current atomic.Pointer[Binding[T]]
}

type Binding[T any] struct {
	ref        *ConnectionRef[T]
	value      T
	generation uint64
}

func (r *ConnectionRef[T]) Bind(value T) *Binding[T] {
	for {
		old := r.current.Load()
		b := &Binding[T]{ref: r, value: value, generation: 1}
		if old != nil {
			b.generation = old.generation + 1
		}
		if r.current.CompareAndSwap(old, b) {
			return b
		}
	}
}

func (r *ConnectionRef[T]) Snapshot() *Binding[T] {
	b := r.current.Load()
	if b == nil || b.ref == nil {
		return nil
	}
	return b
}

func (r *ConnectionRef[T]) Load() T { return r.Snapshot().Value() }

func (b *Binding[T]) Value() T {
	if b == nil {
		var zero T
		return zero
	}
	return b.value
}

func (b *Binding[T]) Current() bool { return b != nil && b.ref.current.Load() == b }

// Generation is the connection's replacement generation, starting at one. A
// zero binding reports zero.
func (b *Binding[T]) Generation() uint64 {
	if b == nil {
		return 0
	}
	return b.generation
}

func (b *Binding[T]) Release() bool {
	if b == nil {
		return false
	}
	return b.ref.current.CompareAndSwap(b, &Binding[T]{generation: b.generation})
}
