package platformtest

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// HealthLayer is a deterministic healthhost.Layer double: it records the core's calls and returns canned results
// or failures, so the core's seams can be tested without a database or the compiled-in module. It runs in every build,
// persona_core_only included, where the real module is absent.
type HealthLayer struct {
	ItemIDs    []string
	ItemsErr   error
	ItemsCalls int
	ReceiveErr error
	Received   []assistantwire.StrengthWorkout
	Report     assistantwire.StrengthReportPrompt
	ReportOK   bool
	ReportErr  error
	ReportIDs  []string
}

func (f *HealthLayer) Items(context.Context) ([]string, error) {
	f.ItemsCalls++
	return f.ItemIDs, f.ItemsErr
}

func (f *HealthLayer) CardAction(context.Context, healthhost.CardAction) (healthhost.CardResult, error) {
	return healthhost.CardResult{}, nil
}

func (f *HealthLayer) WorkoutReceived(_ context.Context, w assistantwire.StrengthWorkout) error {
	f.Received = append(f.Received, w)
	return f.ReceiveErr
}

func (f *HealthLayer) WorkoutReport(_ context.Context, id, _ string) (assistantwire.StrengthReportPrompt, bool, error) {
	f.ReportIDs = append(f.ReportIDs, id)
	return f.Report, f.ReportOK, f.ReportErr
}

func (f *HealthLayer) StrengthAtlasChanged(context.Context) {}

func (f *HealthLayer) Routes(func(string, http.HandlerFunc)) {}

func (f *HealthLayer) Tool(context.Context, healthhost.ToolCall) (string, error) { return "", nil }

func (f *HealthLayer) ReminderLoop(context.Context) {}

func (f *HealthLayer) OfflineCacheFallback(context.Context, assistantwire.HealthOfflineFallbackRequest) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}

func (f *HealthLayer) CredentialRevoked(context.Context, string) {}

var _ healthhost.Layer = (*HealthLayer)(nil)

// NeedsHealthModule skips t when the build has no Health module (persona_without_health, persona_core_only).
func NeedsHealthModule(t testing.TB) {
	t.Helper()
	if !healthhost.InBuild(moduleswitch.Set{}) {
		t.Skip("the Health module is not in this build (persona_without_health, persona_core_only)")
	}
}

// HealthIntakeRows keeps intake entries in memory (the module's tests keep the same one, with the Postgres store's
// commit ordering tested there on the real SQL).
type HealthIntakeRows struct {
	intakeMu   sync.Mutex
	rows       map[string]db.HealthIntakeRow
	seq        int64
	FailWrites bool
}

func (m *HealthIntakeRows) HealthIntakeAdd(_ context.Context, v db.HealthIntakeRow) (db.HealthIntakeRow, bool, error) {
	m.intakeMu.Lock()
	defer m.intakeMu.Unlock()
	if m.FailWrites {
		return v, false, errors.New("synthetic storage failure")
	}
	if old, ok := m.rows[v.ID]; ok {
		return old, false, nil
	}
	if m.rows == nil {
		m.rows = map[string]db.HealthIntakeRow{}
	}
	m.seq++
	v.Seq, v.CreatedAt = m.seq, time.Now().UTC()
	m.rows[v.ID] = v
	return v, true, nil
}

func (m *HealthIntakeRows) HealthIntakeUndo(_ context.Context, id string) (*db.HealthIntakeRow, bool, error) {
	m.intakeMu.Lock()
	defer m.intakeMu.Unlock()
	if m.FailWrites {
		return nil, false, errors.New("synthetic storage failure")
	}
	v, ok := m.rows[id]
	if !ok {
		return nil, false, nil
	}
	changed := v.DeletedAt == nil
	if changed {
		m.seq++
		now := time.Now().UTC()
		v.DeletedAt, v.Seq = &now, m.seq
		m.rows[id] = v
	}
	return &v, changed, nil
}

func (m *HealthIntakeRows) HealthIntakeRange(_ context.Context, from, until time.Time) ([]db.HealthIntakeRow, error) {
	m.intakeMu.Lock()
	defer m.intakeMu.Unlock()
	if m.FailWrites {
		return nil, errors.New("synthetic storage failure")
	}
	out := []db.HealthIntakeRow{}
	for _, v := range m.rows {
		if v.DeletedAt == nil && !v.At.Before(from) && v.At.Before(until) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b db.HealthIntakeRow) int { return b.At.Compare(a.At) })
	return out, nil
}

func (m *HealthIntakeRows) HealthIntakeChanges(_ context.Context, after int64, limit int) ([]db.HealthIntakeRow, error) {
	m.intakeMu.Lock()
	defer m.intakeMu.Unlock()
	if m.FailWrites {
		return nil, errors.New("synthetic storage failure")
	}
	out := []db.HealthIntakeRow{}
	for _, v := range m.rows {
		if v.Seq > after {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b db.HealthIntakeRow) int { return int(a.Seq - b.Seq) })
	return out[:min(limit, len(out))], nil
}

var _ healthhost.IntakeStore = (*HealthIntakeRows)(nil)

// HealthTellReceipts keeps background health messages and their delivery state in memory.
type HealthTellReceipts struct {
	Mu             sync.Mutex
	Rows           []db.HealthTell
	FailWrites     bool
	ResultFailures int
	FailTarget     bool
}

func (st *HealthTellReceipts) InsertHealthTell(_ context.Context, r db.HealthTell) (db.HealthTell, bool, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	if st.FailWrites {
		return r, false, errors.New("synthetic storage failure")
	}
	for _, old := range st.Rows {
		if old.ClientID == r.ClientID {
			return old, false, nil
		}
	}
	r.CreatedAt, r.UpdatedAt, r.Status, r.Source = time.Now(), time.Now(), assistantwire.HealthTellReceived, "shortcut"
	st.Rows = append(st.Rows, r)
	return r, true, nil
}

func (st *HealthTellReceipts) HealthTellsPending(_ context.Context, limit int) ([]db.HealthTell, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	var out []db.HealthTell
	for _, r := range st.Rows {
		if r.Status == assistantwire.HealthTellReceived {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.HealthTell) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out[:min(len(out), limit)], nil
}

func (st *HealthTellReceipts) ReserveHealthTellTarget(_ context.Context, id, machine, session string) (db.HealthTell, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	if st.FailTarget {
		return db.HealthTell{}, errors.New("synthetic target write failure")
	}
	for i := range st.Rows {
		r := &st.Rows[i]
		if r.ID == id {
			if r.MachineID == "" && r.SessionID == "" && r.NewSessionID == "" && r.Status == assistantwire.HealthTellReceived {
				r.MachineID, r.SessionID = machine, session
			}
			return *r, nil
		}
	}
	return db.HealthTell{}, errors.New("missing row")
}

func (st *HealthTellReceipts) ReserveHealthTellSession(_ context.Context, id, sid string) (string, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	for i := range st.Rows {
		r := &st.Rows[i]
		if r.ID == id {
			if r.NewSessionID == "" && r.Status == assistantwire.HealthTellReceived {
				r.NewSessionID = sid
				r.MachineID, r.SessionID, r.UpdatedAt = "", "", time.Now()
			}
			return r.NewSessionID, nil
		}
	}
	return "", errors.New("missing row")
}

func (st *HealthTellReceipts) SetHealthTellResult(_ context.Context, id, status, machine, session, errText string, tried bool) (bool, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	if st.ResultFailures > 0 {
		st.ResultFailures--
		return false, errors.New("synthetic result write failure")
	}
	for i := range st.Rows {
		r := &st.Rows[i]
		if r.ID == id && r.Status == assistantwire.HealthTellReceived {
			r.Status, r.Error, r.UpdatedAt = status, errText, time.Now()
			if tried {
				r.Attempts++
			}
			if status == assistantwire.HealthTellDelivered {
				r.Text = ""
				r.MachineID, r.SessionID = machine, session
			}
			return true, nil
		}
	}
	return false, nil
}

func (st *HealthTellReceipts) Row(t *testing.T, id string) db.HealthTell {
	t.Helper()
	st.Mu.Lock()
	defer st.Mu.Unlock()
	for _, r := range st.Rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("missing %s", id)
	return db.HealthTell{}
}

// SetUpdatedAt lets retry tests move a receipt's clock without waiting.
func (st *HealthTellReceipts) SetUpdatedAt(id string, at time.Time) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	for i := range st.Rows {
		if st.Rows[i].ID == id {
			st.Rows[i].UpdatedAt = at
			return
		}
	}
}
