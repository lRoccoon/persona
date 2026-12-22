package assistant

import "github.com/nwverse/persona/server/internal/prompts"

// DeliveryBlock computes the context block for one snapshot from the
// conversation's delivered-section baseline and retained open-to-do index.
// full is true when no section baseline exists (a new conversation or one whose
// state was compacted); after compaction the retained index still supplies the
// single comparison baseline for one-in/one-out index deltas. The caller owns
// the locks and commits the returned next baseline only after the message is
// sent.
func DeliveryBlock(seen map[string]string, openTodoIndex, snapshot string) (block string, next map[string]string, full bool) {
	full = seen == nil
	history := seen
	if full && openTodoIndex != "" {
		history = map[string]string{OpenTodoIndexKey: openTodoIndex}
	}
	block, next = ContextDeltaMode(history, full, snapshot)
	return block, next, full
}

// CommitDelivery records the next section baseline of a sent block and retains
// its raw open-to-do index for the next comparison. A block without an index
// forgets the previous index. It returns the updated tables; the caller keeps
// them per conversation and supplies the locking.
func CommitDelivery(seen map[string]map[string]string, openIndex map[string]string, id string, next map[string]string) (map[string]map[string]string, map[string]string) {
	if seen == nil {
		seen = map[string]map[string]string{}
	}
	seen[id] = next
	if index := next[OpenTodoIndexKey]; index != "" {
		if openIndex == nil {
			openIndex = map[string]string{}
		}
		openIndex[id] = index
	} else {
		delete(openIndex, id)
	}
	return seen, openIndex
}

// SupervisionDelivery tracks the last supervision input in one live process.
// The caller serializes all transitions, including the write callback, under
// the process lock. No decision text is retained.
type SupervisionDelivery struct {
	current *supervisionReceipt
}

type supervisionReceipt struct {
	written   prompts.SupervisionDecisions
	completed bool
}

// Begin consumes the last confirmed prefix. A write and a successful result
// may arrive in either order. A late write updates only its own receipt,
// even if compaction or another input has already detached it.
func (d *SupervisionDelivery) Begin(eligible bool) (prompts.SupervisionDecisions, func(prompts.SupervisionDecisions)) {
	var previous prompts.SupervisionDecisions
	if !eligible {
		d.Reset()
		return previous, nil
	}
	if r := d.current; r != nil && r.completed {
		previous = r.written
	}
	r := &supervisionReceipt{}
	d.current = r
	return previous, func(next prompts.SupervisionDecisions) { r.written = next }
}

// Active reports whether the current input can use a result.
func (d *SupervisionDelivery) Active() bool { return d.current != nil }

// Finish records the result of a supervision turn.
func (d *SupervisionDelivery) Finish(success bool) {
	if !success {
		d.Reset()
	} else if d.current != nil {
		d.current.completed = true
	}
}

// Reset drops the receipt when the input or its context is lost.
func (d *SupervisionDelivery) Reset() { d.current = nil }
