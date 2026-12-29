// Package directiontest puts direction records where the owner reads them, for the tests of the flows that use one.
//
//persona:layer testkit
package directiontest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
)

// Edit has o hold its records as edit leaves them, read like any others but not in store st: the owner's next save puts
// them there. use has o read another store.
func Edit(t testing.TB, o *direction.Owner, st platform.Store, use func(platform.Store), edit func(map[string]*direction.Direction)) {
	t.Helper()
	all, loaded := o.All(context.Background())
	if !loaded {
		t.Fatal("the directions could not be read")
	}
	records := make(map[string]*direction.Direction, len(all))
	for id, d := range all {
		records[id] = &d
	}
	edit(records)
	use(seeded{st, records})
	defer use(st)
	Unload(o)
	if _, loaded := o.All(context.Background()); !loaded {
		t.Fatal("the seeded directions could not be read")
	}
}

// Unload has o read its records again, as after another manager wrote them.
func Unload(o *direction.Owner) {
	_ = o.GuardBatchWrite(map[string]any{settings.DirectionsKey: true}, func() error { return nil })
}

// seeded is a store that has other direction records.
type seeded struct {
	platform.Store
	records map[string]*direction.Direction
}

func (s seeded) Setting(ctx context.Context, key string, out any) (bool, error) {
	legacy, conv := convpins.SplitDirectionRecords(s.records, func(d *direction.Direction) bool { return d.ConversationOnly })
	switch {
	case key == settings.DirectionsKey:
		return copyTo(legacy, out)
	case key == convpins.ConversationDirectionsKey:
		return copyTo(conv, out)
	case s.Store == nil:
		return false, nil
	}
	return s.Store.Setting(ctx, key, out)
}

func (s seeded) OutsideDirections(context.Context) (map[string]db.OutsideDirection, error) {
	out := map[string]db.OutsideDirection{}
	for id, d := range s.records {
		if d.Outside != nil {
			out[id] = db.OutsideDirection{MachineID: d.Outside.MachineID, SessionID: d.Outside.SessionID}
		}
	}
	return out, nil
}

func copyTo(rows map[string]*direction.Direction, out any) (bool, error) {
	raw, err := json.Marshal(rows)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

// After is a direction timer on a test's own scheduler: a compare dropped before its time does not run.
func After(schedule func(time.Duration, func())) func(time.Duration, func()) *time.Timer {
	return func(d time.Duration, f func()) *time.Timer {
		pending := time.AfterFunc(24*time.Hour, func() {})
		schedule(d, func() {
			if pending.Stop() {
				f()
			}
		})
		return pending
	}
}
