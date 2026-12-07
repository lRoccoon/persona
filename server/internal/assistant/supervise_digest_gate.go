package assistant

import (
	"context"
	"slices"
	"time"
)

// gateDigestBatchesForPolicy is the enabled digest path. Unlike the legacy recipient-wide deadline, each notice keeps
// its own merge deadline. A cooling to-do is held without blocking other to-dos, and an immediate Return/Decision or a
// fail-open urgent verdict releases every held notice for that recipient.
func (s *Service) gateDigestBatchesForPolicy(ctx context.Context, order []string, groups map[string][]superviseSignal, now time.Time,
	policy supervisionDigestPolicy, cooldown time.Duration) []string {
	if !policy.Enabled {
		return s.gateDigestBatchesLegacy(order, groups, now, policy.Batch, cooldown)
	}
	out := make([]string, 0, len(order))
	for _, to := range order {
		list := groups[to]
		// Judge before assigning a merge deadline. A failed/uncertain model verdict is immediate and must not wait
		// for the window it was meant to classify.
		mustWake, judged := s.supervisionDigestMustWake(ctx, list)
		list = judged
		if mustWake {
			groups[to] = s.releaseDigestBatch(to, list)
			out = append(out, to)
			continue
		}
		var waiting []superviseSignal
		deadlines := map[string]time.Time{}
		for _, g := range list {
			until := g.batchUntil
			if until.IsZero() {
				anchor := now
				if !g.At.IsZero() && g.At.Before(anchor) {
					anchor = g.At
				}
				until = anchor.Add(policy.Batch)
			}
			if until.After(now.Add(time.Second)) {
				g.batchTo = to
				g.batchUntil = until
				waiting = append(waiting, g)
				deadlines[g.id()] = until
			}
		}
		if len(waiting) > 0 {
			s.holdDigestBatchDeadlines(to, waiting, deadlines)
			list = slices.DeleteFunc(list, func(g superviseSignal) bool {
				return slices.ContainsFunc(waiting, func(w superviseSignal) bool { return w.id() == g.id() })
			})
			if len(list) == 0 {
				delete(groups, to)
				continue
			}
		}
		var cooling []superviseSignal
		coolingDeadlines := map[string]time.Time{}
		if policy.TodoInterval > 0 {
			b := &s.supervise
			b.mu.Lock()
			for _, g := range list {
				if g.Todo == "" {
					continue
				}
				last := b.todoTold[supervisionTodoToldKey(to, g.Todo)]
				if last.IsZero() {
					continue
				}
				until := last.Add(policy.TodoInterval)
				if until.After(now.Add(time.Second)) {
					g.batchTo, g.batchUntil = to, until
					cooling = append(cooling, g)
					coolingDeadlines[g.id()] = until
				}
			}
			b.mu.Unlock()
		}
		if len(cooling) > 0 {
			s.holdDigestBatchDeadlines(to, cooling, coolingDeadlines)
			list = slices.DeleteFunc(list, func(g superviseSignal) bool {
				return slices.ContainsFunc(cooling, func(w superviseSignal) bool { return w.id() == g.id() })
			})
		}
		if len(list) == 0 {
			delete(groups, to)
			continue
		}
		groups[to] = s.releaseDigestBatchDue(to, list, now)
		if len(groups[to]) > 0 {
			out = append(out, to)
		} else {
			delete(groups, to)
		}
	}
	return out
}

func supervisionTodoToldKey(to, todo string) string { return to + "\x00" + todo }

// holdDigestBatchDeadlines puts not-yet-due signals back into pending with their own deadlines.
func (s *Service) holdDigestBatchDeadlines(to string, list []superviseSignal, deadlines map[string]time.Time) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	for _, g := range list {
		if b.sent[g.id()] == g.Key {
			delete(b.sent, g.id())
		}
		if cur, ok := b.pending[g.id()]; ok {
			if g.digestUrgency != "" {
				cur.digestUrgency = g.digestUrgency
			}
			g = cur
		}
		g.batchTo = to
		if at := deadlines[g.id()]; !at.IsZero() {
			g.batchUntil = at
		}
		b.pending[g.id()] = g
	}
	var earliest time.Time
	for _, g := range b.pending {
		if g.batchTo != to || g.batchUntil.IsZero() {
			continue
		}
		if earliest.IsZero() || g.batchUntil.Before(earliest) {
			earliest = g.batchUntil
		}
	}
	b.batch[to] = earliest
}

// releaseDigestBatchDue releases the due current signals and any older due pending signals for to, but leaves future
// merge windows and explicit NotBefore holds untouched. An urgent path uses releaseDigestBatch instead and takes all.
func (s *Service) releaseDigestBatchDue(to string, current []superviseSignal, now time.Time) []superviseSignal {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	known := make(map[string]bool, len(current))
	for _, g := range current {
		known[g.id()] = true
	}
	var held []superviseSignal
	for id, g := range b.pending {
		if !known[id] || g.batchTo != to || g.batchUntil.After(now.Add(time.Second)) || signalNotBeforePending(g, now) {
			continue
		}
		held = append(held, g)
		delete(b.pending, id)
	}
	out := mergeSignals(current, held)
	for i := range out {
		out[i].batchTo, out[i].batchUntil = "", time.Time{}
		b.sent[out[i].id()] = out[i].Key
	}
	var earliest time.Time
	for _, g := range b.pending {
		if g.batchTo != to || g.batchUntil.IsZero() {
			continue
		}
		if earliest.IsZero() || g.batchUntil.Before(earliest) {
			earliest = g.batchUntil
		}
	}
	b.batch[to] = earliest
	return out
}

// noteDigestRoutineTodos records the wakes that actually entered delivery, so a failed send does not start a cooldown.
func (s *Service) noteDigestRoutineTodos(to string, signals []superviseSignal, now time.Time, policy supervisionDigestPolicy) {
	if !policy.Enabled || policy.TodoInterval <= 0 {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.todoTold == nil {
		b.todoTold = map[string]time.Time{}
	}
	for _, g := range signals {
		if g.Todo == "" || g.digestAtOnce() {
			continue // only routine facts carried by this wake start the same-to-do gap
		}
		key := supervisionTodoToldKey(to, g.Todo)
		if now.After(b.todoTold[key]) {
			b.todoTold[key] = now
		}
	}
	if len(b.todoTold) > 512 {
		cutoff := now.Add(-24 * time.Hour)
		for key, at := range b.todoTold {
			if at.Before(cutoff) {
				delete(b.todoTold, key)
			}
		}
	}
}
