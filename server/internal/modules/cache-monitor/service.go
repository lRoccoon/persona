package cachemonitor

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

const ttl = time.Minute

// Prepare supplies a scan bound to the current privacy policy. The key
// changes when the exclusions change, invalidating older aggregates.
type Prepare func([]string) ([32]byte, func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error), error)

type snapshot struct {
	samples [len(windows)]sample
	until   time.Time
	scope   [32]byte
	err     error
}

type monitor struct {
	prepare Prepare
	now     func() time.Time
	mu      sync.Mutex
	last    *snapshot
	busy    chan struct{}
}

// NewView handles the protocol's render and action requests for one activation.
func NewView(prepare Prepare) func(context.Context, wire.UIParams, []string, bool) *wire.View {
	m := &monitor{prepare: prepare, now: time.Now}
	return m.view
}

func (m *monitor) snapshot(ctx context.Context, dirs []string) *snapshot {
	scope, scan, err := m.prepare(dirs)
	if err != nil {
		return nil
	}
	for ctx.Err() == nil {
		m.mu.Lock()
		now := m.now()
		if last := m.last; last != nil && now.Before(last.until) && last.scope == scope {
			m.mu.Unlock()
			return last
		}
		if busy := m.busy; busy != nil {
			m.mu.Unlock()
			select {
			case <-busy:
				continue
			case <-ctx.Done():
				return nil
			}
		}
		m.busy = make(chan struct{})
		m.mu.Unlock()

		records, err := scan(ctx, now.Add(-windows[len(windows)-1].size), now)
		next := &snapshot{scope: scope, err: err}
		if err == nil {
			next.samples = aggregate(records, now)
		}
		m.mu.Lock()
		if ctx.Err() == nil {
			next.until = m.now().Add(ttl)
			m.last = next
		}
		close(m.busy)
		m.busy = nil
		m.mu.Unlock()
		if ctx.Err() == nil {
			return next
		}
	}
	return nil
}
