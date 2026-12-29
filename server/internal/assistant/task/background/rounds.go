package background

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// MaxForks bounds the persisted fork table.
const MaxForks = 512

// TranscriptLimit is how large a legacy supervisor transcript may be before its unread work restarts the process.
const TranscriptLimit int64 = 32 << 20

// Fork is a manager-attested forked round session id → its base background supervisor.
type Fork struct {
	base    string
	machine string
	at      time.Time
}

// MarshalJSON keeps the persisted fork table shape.
func (f Fork) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Base    string    `json:"base"`
		Machine string    `json:"machine,omitempty"`
		At      time.Time `json:"at"`
	}{Base: f.base, Machine: f.machine, At: f.at})
}

// UnmarshalJSON restores the persisted fork table row.
func (f *Fork) UnmarshalJSON(data []byte) error {
	var wire struct {
		Base    string    `json:"base"`
		Machine string    `json:"machine"`
		At      time.Time `json:"at"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	f.base, f.machine, f.at = wire.Base, wire.Machine, wire.At
	return nil
}

// MachineID returns the fork's machine.
func (f Fork) MachineID() string { return f.machine }

// Store reads the persisted fork table.
type Store interface {
	Setting(ctx context.Context, key string, dst any) (bool, error)
}

// RoundAnswer is the node's answer to one background round.
type RoundAnswer struct {
	context         string
	why             string
	transcriptBytes int64
}

// NewRoundAnswer builds a round answer fact.
func NewRoundAnswer(context, why string, transcriptBytes int64) RoundAnswer {
	return RoundAnswer{context: context, why: why, transcriptBytes: transcriptBytes}
}

// rounds is what rounds answered about background supervisors, in memory.
type rounds struct {
	mu sync.Mutex

	// outgrown: background supervisor → why it is replaced at the next chance.
	outgrownByID map[string]string
	oldNode      bool
	forks        map[string]Fork
	breaker      breaker
	forksLoaded  bool
}

// loadForks reads the persisted table once; the lock is held.
func (b *Book) loadForks(ctx context.Context, st Store, logf func(string, ...any)) bool {
	if b.rounds.forksLoaded {
		return true
	}
	if st == nil {
		b.rounds.forksLoaded = true
		return true
	}
	var m map[string]Fork
	if _, err := st.Setting(ctx, ForksKey, &m); err != nil {
		if logf != nil {
			logf("supervise: load background round forks: %v", err)
		}
		return false
	}
	if len(m) > 0 {
		if b.rounds.forks == nil {
			b.rounds.forks = m
		} else {
			for k, v := range m {
				if _, exists := b.rounds.forks[k]; !exists {
					b.rounds.forks[k] = v
				}
			}
		}
	}
	b.rounds.forksLoaded = true
	return true
}

// ForksKey persists the fork table across restarts.
const ForksKey = "assistant.background_round_forks"

// RegisterFork records forkID for baseID and returns a clone of the table to persist.
func (b *Book) RegisterFork(ctx context.Context, st Store, logf func(string, ...any), forkID, baseID, machine string, now time.Time) map[string]Fork {
	if forkID == "" || baseID == "" || forkID == baseID {
		return nil
	}
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	b.loadForks(ctx, st, logf)
	if b.rounds.forks == nil {
		b.rounds.forks = map[string]Fork{}
	}
	if len(b.rounds.forks) >= MaxForks {
		oldestID := ""
		var oldestAt time.Time
		for id, f := range b.rounds.forks {
			if oldestID == "" || f.at.Before(oldestAt) {
				oldestID, oldestAt = id, f.at
			}
		}
		if oldestID != "" {
			delete(b.rounds.forks, oldestID)
		}
	}
	b.rounds.forks[forkID] = Fork{base: baseID, machine: machine, at: now}
	return maps.Clone(b.rounds.forks)
}

// ForkBase returns the fork entry for id when it belongs to base.
func (b *Book) ForkBase(ctx context.Context, st Store, logf func(string, ...any), id, base string) (Fork, bool) {
	if id == "" || base == "" {
		return Fork{}, false
	}
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	b.loadForks(ctx, st, logf)
	entry, found := b.rounds.forks[id]
	if !found || entry.base != base {
		return Fork{}, false
	}
	return entry, true
}

// ForksForBase returns clones of the forks whose base is base.
func (b *Book) ForksForBase(ctx context.Context, st Store, logf func(string, ...any), base string) map[string]Fork {
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	b.loadForks(ctx, st, logf)
	out := map[string]Fork{}
	for id, entry := range b.rounds.forks {
		if entry.base == base {
			out[id] = entry
		}
	}
	return out
}

// Outgrown reports why id can no longer start a clean round.
func (b *Book) Outgrown(id string) string {
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	return b.rounds.outgrownByID[id]
}

// RecordAnswer notes how a round answered; it records the outgrown reason and whether an old node keeps context.
func (b *Book) RecordAnswer(to string, res RoundAnswer, logf func(string, ...any)) {
	if res.context == "" {
		b.rounds.mu.Lock()
		if !b.rounds.oldNode {
			b.rounds.oldNode = true
			if logf != nil {
				logf("supervise: a background round's answer says nothing of its context (a node from before #7315 keeps the whole conversation, or the same message was asked again)")
			}
		}
		b.rounds.mu.Unlock()
		return
	}
	if res.context == "fresh" && logf != nil {
		logf("supervise: background round %s: fresh", textfmt.Short(to))
	} else if res.context != "fresh" && logf != nil {
		logf("supervise: background round %s: kept (%s)", textfmt.Short(to), res.why)
	}
	why := ""
	switch {
	case res.context == "kept" && res.why == "no_anchor":
		why = "no_anchor"
	case res.transcriptBytes > TranscriptLimit && (res.context == "fresh" || res.why == "start_failed"):
		why = "oversized"
	}
	if why == "" {
		return
	}
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	if b.rounds.outgrownByID == nil {
		b.rounds.outgrownByID = map[string]string{}
	}
	b.rounds.outgrownByID[to] = why
}

// OutgrownIDs snapshots the outgrown marks.
func (b *Book) OutgrownIDs() []string {
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	out := make([]string, 0, len(b.rounds.outgrownByID))
	for id := range b.rounds.outgrownByID {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}
