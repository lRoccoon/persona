package records

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestPlanSnapshotsAndVersionComparison(t *testing.T) {
	ctx := t.Context()
	b := NewPlans()
	at := time.Now().UTC().Add(time.Hour)
	row := db.TaskPlanRow{ID: "plan", State: "started", Tasks: json.RawMessage("[0]"), UpdatedAt: at}
	if err := b.Create(ctx, nil, row); err != nil {
		t.Fatal(err)
	}
	row.Tasks[1] = '8'
	p, err := b.Load(ctx, nil, row.ID)
	if err != nil || string(p.Tasks) != "[0]" {
		t.Fatalf("created plan %s, %v", p.Tasks, err)
	}
	p.Tasks[1] = '1'
	list, err := b.ByID(ctx, nil, []string{row.ID})
	if err != nil || len(list) != 1 || string(list[0].Tasks) != "[0]" {
		t.Fatalf("batch after local edit %+v, %v", list, err)
	}
	list[0].Tasks[1] = '2'
	history := func() db.TaskPlanRow {
		rows, err := b.History(ctx, nil, at.Add(-time.Hour), 5)
		if err != nil || len(rows) != 1 {
			t.Fatalf("history %+v, %v", rows, err)
		}
		return rows[0]
	}
	snapshot := history()
	snapshot.Tasks[1] = '3'
	if got := history(); string(got.Tasks) != "[0]" {
		t.Fatalf("mutated history %s", got.Tasks)
	}
	if ok, err := b.Move(ctx, nil, &p, "started", &at); !ok || err != nil || !p.UpdatedAt.After(at) {
		t.Fatalf("move %v, %v at %v", ok, err, p.UpdatedAt)
	}
	if ok, err := b.Move(ctx, nil, &row, "started", &at); ok || err != nil {
		t.Fatalf("stale write %v, %v", ok, err)
	}
	p.Tasks[1] = '4'
	if got := history(); string(got.Tasks) != "[1]" || !got.UpdatedAt.Equal(p.UpdatedAt) {
		t.Fatalf("saved history after stale write %s at %v", got.Tasks, got.UpdatedAt)
	}
}

type planProgress struct {
	b         *Plans
	t         *testing.T
	mu        sync.Mutex
	published []string
}

func (p *planProgress) expectEditor(id string) {
	p.t.Helper()
	p.b.mu.Lock()
	e := p.b.edits[id]
	p.b.mu.Unlock()
	if e == nil {
		p.t.Error("plan edit missing during update or publication")
		return
	}
	if e.mu.TryLock() {
		e.mu.Unlock()
		p.t.Error("editor released before publication")
	}
}

func (p *planProgress) EditStored(json.RawMessage) (json.RawMessage, error) {
	panic("unexpected row editor")
}

func (p *planProgress) EditSnapshot(row db.TaskPlanRow, i int) (json.RawMessage, bool, error) {
	p.expectEditor(row.ID)
	row.Tasks[i*2+1] = '1'
	return row.Tasks, true, nil
}

func (p *planProgress) PublishSaved(_ context.Context, row db.TaskPlanRow) {
	p.expectEditor(row.ID)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, string(row.Tasks))
}

func TestPlanEditsSerializeThroughPublication(t *testing.T) {
	ctx := t.Context()
	b := NewPlans()
	row := db.TaskPlanRow{ID: "plan", State: "started", Tasks: json.RawMessage("[0,0,0,0]")}
	if err := b.Create(ctx, nil, row); err != nil {
		t.Fatal(err)
	}
	p := &planProgress{b: &b, t: t}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			if ok, err := b.EditTask(ctx, nil, row.ID, i, "", nil, nil, p); err != nil || !ok {
				t.Errorf("edit %d: %v, %v", i, ok, err)
			}
		})
	}
	wg.Wait()
	got, err := b.Load(ctx, nil, row.ID)
	if err != nil || string(got.Tasks) != "[1,1,1,1]" || len(p.published) != 4 || p.published[3] != string(got.Tasks) || len(b.edits) != 0 {
		t.Fatalf("saved %s, %v, published %v, remaining edits %d", got.Tasks, err, p.published, len(b.edits))
	}
}

func TestPlanSettlementSerializesThroughPublication(t *testing.T) {
	ctx := t.Context()
	b := NewPlans()
	row := db.TaskPlanRow{ID: "plan", State: "started", Tasks: json.RawMessage("[0,0,0,0]")}
	if err := b.Create(ctx, nil, row); err != nil {
		t.Fatal(err)
	}
	closed := errors.New("closed")
	p := &planProgress{b: &b, t: t}
	settle := func(from string, take bool) error {
		return b.Settle(ctx, nil, row.ID, from, func(cur db.TaskPlanRow) (db.TaskPlanRow, bool) {
			p.expectEditor(cur.ID)
			cur.Tasks[7] = '2'
			return cur, take
		}, func(saved db.TaskPlanRow) { p.PublishSaved(ctx, saved) }, closed)
	}
	var wg sync.WaitGroup
	for i := range 3 {
		wg.Go(func() {
			if ok, err := b.EditTask(ctx, nil, row.ID, i, "", nil, nil, p); err != nil || !ok {
				t.Errorf("edit %d: %v, %v", i, ok, err)
			}
		})
	}
	wg.Go(func() {
		if err := settle("started", true); err != nil {
			t.Errorf("settle: %v", err)
		}
	})
	wg.Wait()
	if err := settle("open", true); !errors.Is(err, closed) {
		t.Fatalf("settled a plan in another state: %v", err)
	}
	if err := settle("started", false); !errors.Is(err, closed) {
		t.Fatalf("settled a declined decision: %v", err)
	}
	got, err := b.Load(ctx, nil, row.ID)
	if err != nil || string(got.Tasks) != "[1,1,1,2]" || len(p.published) != 4 || p.published[3] != string(got.Tasks) || len(b.edits) != 0 {
		t.Fatalf("saved %s, %v, published %v, remaining edits %d", got.Tasks, err, p.published, len(b.edits))
	}
}

type rejectingPlanStore struct {
	platform.Store
	row db.TaskPlanRow
}

func (s *rejectingPlanStore) TaskPlan(context.Context, string) (*db.TaskPlanRow, error) {
	return &s.row, nil
}

func (s *rejectingPlanStore) UpdateTaskPlan(context.Context, string, string, string, json.RawMessage, time.Time) (bool, error) {
	return false, context.Canceled
}

func TestPlanWriteFailurePreservesLastSave(t *testing.T) {
	b := NewPlans()
	store := &rejectingPlanStore{row: db.TaskPlanRow{ID: "plan", State: "started", Tasks: json.RawMessage("[0]")}}
	p := &planProgress{b: &b, t: t}
	if ok, err := b.EditTask(t.Context(), store, "plan", 0, "", nil, nil, p); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("failed save %v, %v", ok, err)
	}
	if len(b.edits) != 0 || len(p.published) != 0 || string(store.row.Tasks) != "[0]" {
		t.Fatalf("saved %s, published %v, remaining edits %d", store.row.Tasks, p.published, len(b.edits))
	}
}

func TestPlanFeedReadsOneRevision(t *testing.T) {
	b := NewPlans()
	at := time.Now()
	if err := b.Create(t.Context(), nil, db.TaskPlanRow{ID: "plan", State: "open", UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	items := b.Feed([]assistantwire.FeedItem{{Ref: "plan"}, {Ref: "plan"}}, func(_ assistantwire.FeedItem, updated *time.Time, open bool) bool {
		if b.mu.TryLock() {
			b.mu.Unlock()
			t.Error("plan can change between feed items")
		}
		return open && updated != nil && at.Equal(*updated)
	})
	if len(items) != 2 {
		t.Fatalf("feed rows %d", len(items))
	}
}

func TestPlanStartSettlementSerializesWithEdits(t *testing.T) {
	b := NewPlans()
	p := planProgress{t: t, b: &b}
	b.SettleStart("plan", func() { p.expectEditor("plan") })
	b.SettleStart("", func() {
		if len(b.edits) != 0 {
			t.Fatal("a start without a plan retained an editor")
		}
	})
}
