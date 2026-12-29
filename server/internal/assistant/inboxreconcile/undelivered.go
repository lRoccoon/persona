package inboxreconcile

import "slices"

// KeepUndeliveredNotes removes delivered non-deferred notes in order from pending while preserving all
// deferred notes, concurrent duplicate arrivals, and queues head-trimmed under capacity.
func KeepUndeliveredNotes[T comparable](pending, delivered []T, isDeferred func(T) bool) []T {
	kept := pending[:0]
	next := 0
	for _, n := range pending {
		if isDeferred(n) {
			kept = append(kept, n)
			continue
		}
		if idx := slices.Index(delivered[next:], n); idx >= 0 {
			next += idx + 1
			continue
		}
		kept = append(kept, n)
	}
	return kept
}
