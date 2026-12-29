package relay

import (
	"context"
	"sync"
)

// Clear drops a reservation reference regardless of its count, taking the lock. It is the unlocked counterpart of
// ClearLocked for a feature whose retirement decision owns the whole count.
func (r RefCounts) Clear(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ClearLocked(key)
}

// Keys returns the positive keys sorted, taking the lock.
func (r RefCounts) Keys() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.KeysLocked()
}

// ReserveRetirement atomically reads the loaded queue state and reserves id as a retirement hold unless the queue is
// currently draining. It returns whether the hold was taken. The lock order (relay, then fleet inside a later step) is
// the caller's responsibility; this operation only holds the relay lock.
func ReserveRetirement[M any](ctx context.Context, mu sync.Locker, queues Queues[M], refs RefCounts, id string) bool {
	mu.Lock()
	defer mu.Unlock()
	if !queues.Load(ctx) || queues.Sending(id) {
		return false
	}
	refs.SetLocked(id, 1)
	return true
}
