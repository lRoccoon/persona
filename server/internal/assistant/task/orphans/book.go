// Package orphans owns the in-memory book of open to-dos nobody works on: the latest observation per to-do, when each
// was first seen, and the per-agent progress that decides whether a recently active closed tab keeps the task alive.
// The assistant root gathers the device, agent and task facts and runs the observation pass; the book alone owns its
// maps, its lock and the merge rule (including the offline reconnect grace).
//
//persona:layer application
package orphans

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/orphans/internal/door"
)

// The reasons the merge rule branches on; the assistant root owns the full client-facing vocabulary.
const (
	reasonClosed  = "closed"
	reasonOffline = "offline"
	reasonQueued  = "queued"
)

const (
	// ActivityGrace keeps treating a closed-tab session as active while transcript entries advance.
	ActivityGrace = 2 * time.Minute
	// FreshActivity is recent rollout activity before the first pass.
	FreshActivity = 45 * time.Second
	// OfflineAfter is how long a computer must stay away before its tasks count as orphaned.
	OfflineAfter = 10 * time.Minute
)

// Observation says an open to-do has nobody working on it. Fields are private: the root reads them through methods,
// and MarshalJSON keeps the stable reason/since wire shape.
type Observation struct {
	reason    string
	since     time.Time
	key       string
	machine   string
	session   string
	detail    string
	workerSet string
	observed  time.Time
}

// NewObservation builds an observation from the pass facts.
func NewObservation(reason string, since time.Time, key, machine, session, detail string) Observation {
	return Observation{reason: reason, since: since, key: key, machine: machine, session: session, detail: detail}
}

// Reason is the stable client-facing reason.
func (o Observation) Reason() string { return o.reason }

// Since is when the stretch started.
func (o Observation) Since() time.Time { return o.since }

// Key is the supervision signal's stretch key.
func (o Observation) Key() string { return o.key }

// Machine is the machine the named agent ran on.
func (o Observation) Machine() string { return o.machine }

// Session is the named agent session.
func (o Observation) Session() string { return o.session }

// Detail is the human explanation.
func (o Observation) Detail() string { return o.detail }

// WorkerSet is the accepted worker set that completed the task.
func (o Observation) WorkerSet() string { return o.workerSet }

// Observed is when the manager first saw the observation.
func (o Observation) Observed() time.Time { return o.observed }

// WithAcceptedWorkers records the accepted worker set and appends its translated note to the detail.
func (o Observation) WithAcceptedWorkers(workerSet, note string) Observation {
	o.workerSet = workerSet
	o.key += "|workers:" + workerSet
	if note != "" {
		o.detail = strings.TrimSpace(o.detail + " " + note)
	}
	return o
}

// MarshalJSON preserves the API shape: only reason and since are stored.
func (o Observation) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Reason string    `json:"reason"`
		Since  time.Time `json:"since,omitzero"`
	}{Reason: o.reason, Since: o.since})
}

// UnmarshalJSON restores the wire fields into the private record (tests and stored reloads).
func (o *Observation) UnmarshalJSON(data []byte) error {
	var wire struct {
		Reason string    `json:"reason"`
		Since  time.Time `json:"since"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	o.reason, o.since = wire.Reason, wire.Since
	return nil
}

// Agent is one closed agent session the pass saw, reduced to the facts the progress rule reads.
type Agent struct {
	machine   string
	session   string
	rev       int64
	updatedAt time.Time
	turnError string
	stopCause string
	closed    bool
}

// NewAgent builds an agent fact.
func NewAgent(machine, session string, rev int64, updatedAt time.Time, turnError, stopCause string, closed bool) Agent {
	return Agent{machine: machine, session: session, rev: rev, updatedAt: updatedAt, turnError: turnError, stopCause: stopCause, closed: closed}
}

type agentProgress struct {
	rev         int64
	updatedAt   time.Time
	lastMovedAt time.Time
	closed      bool
}

// Book is the orphan pass's last finding. The zero value is ready to use.
type Book struct {
	mu       sync.Mutex
	now      map[string]Observation
	seen     map[string]time.Time
	progress map[string]map[[2]string]agentProgress
}

// Round is one observation pass's gathered facts.
type Round struct {
	now     time.Time
	unknown map[string]bool
	listed  map[string][]Agent
	found   map[string]Observation
}

// NewRound builds a pass input.
func NewRound(now time.Time, unknown map[string]bool, listed map[string][]Agent, found map[string]Observation) Round {
	return Round{now: now, unknown: unknown, listed: listed, found: found}
}

// Apply merges one pass into the book and reports whether the visible observation set changed. It calls changed for a
// change before it releases the lock: whoever reads the new set also finds the to-do revision it belongs to.
func (b *Book) Apply(r Round, changed func()) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	next, seen := map[string]Observation{}, map[string]time.Time{}
	progress := map[string]map[[2]string]agentProgress{}
	for id, keep := range r.unknown {
		if at, ok := b.seen[id]; ok && keep {
			seen[id] = at
		}
		if o, ok := b.now[id]; ok && keep {
			next[id] = o
		}
		if p, ok := b.progress[id]; ok {
			progress[id] = p
		}
	}
	for id, agents := range r.listed {
		cur := map[[2]string]agentProgress{}
		active := false
		prevTodo := b.progress[id]
		for _, a := range agents {
			if !a.closed {
				continue
			}
			k := [2]string{a.machine, a.session}
			prev, had := prevTodo[k]
			movedAt := prev.lastMovedAt
			if had && prev.closed && (a.rev > prev.rev || a.updatedAt.After(prev.updatedAt)) {
				movedAt = r.now
			} else if !had && a.turnError == "" && a.stopCause == "" &&
				!a.updatedAt.IsZero() && r.now.Sub(a.updatedAt) >= 0 && r.now.Sub(a.updatedAt) < FreshActivity {
				movedAt = a.updatedAt
			}
			if !movedAt.IsZero() && r.now.Sub(movedAt) < ActivityGrace {
				active = true
			}
			cur[k] = agentProgress{rev: a.rev, updatedAt: a.updatedAt, lastMovedAt: movedAt, closed: true}
		}
		if len(cur) > 0 {
			progress[id] = cur
		}
		if active {
			if o, ok := r.found[id]; ok && o.reason == reasonClosed {
				delete(r.found, id)
			}
		}
	}
	for id, o := range r.found {
		since, ok := b.seen[id]
		if !ok {
			since = r.now
		}
		seen[id] = since
		if o.reason == reasonOffline && !hadObservation(b.now, id) && r.now.Sub(since) < OfflineAfter {
			continue
		}
		o.observed = since.UTC()
		next[id] = o
	}
	differs := len(next) != len(b.now)
	for id, o := range next {
		if prev, ok := b.now[id]; !ok || prev.reason != o.reason || !prev.since.Equal(o.since) || o.reason == reasonQueued && o.key != prev.key {
			differs = true
		}
	}
	b.now, b.seen, b.progress = next, seen, progress
	if differs {
		changed()
	}
	return differs
}

func hadObservation(now map[string]Observation, id string) bool {
	_, ok := now[id]
	return ok
}

// Snapshot returns the last observation for id as a value copy.
func (b *Book) Snapshot(id string) (Observation, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	o, ok := b.now[id]
	return o, ok
}

// SeenAt reports when the pass first saw id.
func (b *Book) SeenAt(id string) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seen[id]
}

// Look opens the book to its testkit; only the door key can obtain it.
func (b *Book) Look(_ door.Key) Look { return Look{book: b} }

// Look is the test handle.
type Look struct{ book *Book }

// SetSeen replaces the first-seen times.
func (l Look) SetSeen(seen map[string]time.Time) {
	l.book.mu.Lock()
	defer l.book.mu.Unlock()
	l.book.seen = seen
}

// Delete forgets id's observation and first-seen time.
func (l Look) Delete(id string) {
	l.book.mu.Lock()
	defer l.book.mu.Unlock()
	delete(l.book.now, id)
	delete(l.book.seen, id)
}

// SetObservation records one observation for id through the door (tests only).
func (l Look) SetObservation(id, reason string, since, observed time.Time, key string) {
	l.book.mu.Lock()
	defer l.book.mu.Unlock()
	if l.book.now == nil {
		l.book.now = map[string]Observation{}
	}
	l.book.now[id] = Observation{reason: reason, since: since, observed: observed, key: key}
}
