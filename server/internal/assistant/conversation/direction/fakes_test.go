package direction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
)

var errStore = errors.New("store down")

// memory is a store of settings rows and outside bindings, whose reads or writes fail on demand.
type memory struct {
	platform.Store
	mu                  sync.Mutex
	rows                map[string]json.RawMessage
	outside             map[string]db.OutsideDirection
	failRead, failWrite string // the row whose read or write fails ("*": every one)
	writes              int
	logs                []string
	reads               int
}

func (m *memory) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	if m.failRead == "*" || m.failRead == key {
		return false, errStore
	}
	raw, ok := m.rows[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memory) PutSetting(ctx context.Context, key string, v any) error {
	return m.PutSettings(ctx, map[string]any{key: v})
}

func (m *memory) PutSettings(_ context.Context, values map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, v := range values {
		if m.failWrite == "*" || m.failWrite == key {
			return errStore
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if m.rows == nil {
			m.rows = map[string]json.RawMessage{}
		}
		m.rows[key] = raw
	}
	m.writes++
	return nil
}

func (m *memory) OutsideDirections(context.Context) (map[string]db.OutsideDirection, error) {
	return m.outside, nil
}

type core struct{ *memory }

func (c core) Store() platform.Store { return c.memory }
func (c core) Logf(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logs = append(c.logs, fmt.Sprintf(format, args...))
}

func (m *memory) fail(read, write string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failRead, m.failWrite = read, write
}

// logged reports whether a line with text was logged since the last call.
func (m *memory) logged(text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	found := strings.Contains(strings.Join(m.logs, "\n"), text)
	m.logs = nil
	return found
}

// clock is a settable clock.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

var start = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// owned is an owner on a store holding records (nil: none), and its clock.
func owned(t *testing.T, records map[string]*Direction) (*Owner, *memory, *clock) {
	t.Helper()
	m, c := &memory{outside: map[string]db.OutsideDirection{}}, &clock{at: start}
	legacy, conv := convpins.SplitDirectionRecords(records, conversationOnly)
	for id, d := range records {
		if d.Outside != nil {
			m.outside[id] = db.OutsideDirection{MachineID: d.Outside.MachineID, SessionID: d.Outside.SessionID}
		}
	}
	if err := m.PutSettings(t.Context(), map[string]any{settings.DirectionsKey: legacy, convpins.ConversationDirectionsKey: conv}); err != nil {
		t.Fatal(err)
	}
	return New(core{m}, c.now, time.AfterFunc), m, c
}

// stored is direction id as the store has it, read by another owner.
func stored(m *memory, id string) *Direction { return New(core{m}, time.Now, time.AfterFunc).Of(id) }
