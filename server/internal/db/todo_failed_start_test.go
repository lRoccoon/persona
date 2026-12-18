package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// A task whose agent never started is closed by the hub with its start error, and waits on the owner (#1077). Ticking it
// done is the owner closing it (#3713): no longer failed, done at that moment by them. Done again on a to-do that was
// simply done leaves it as it was; reopening a failed start still clears the error.
func TestTodoOwnerClosesAFailedStart(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"todo_failed", "todo_done", "todo_retry"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: "Deploy the panel", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"todo_failed", "todo_retry"} {
		if _, err := d.FailTodo(ctx, id, "machine offline", base.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	done, notDone := true, false
	at := base.Add(time.Hour)
	row, err := d.EditTodo(ctx, "todo_failed", TodoEdit{Done: &done}, at)
	if err != nil || row.StartError != "" || row.DoneAt == nil || !row.DoneAt.Equal(at) || row.DoneBy != "" || row.DoneReason != "" {
		t.Fatalf("owner closing a failed start: %+v %v", row, err)
	}
	if got, err := d.GetTodo(ctx, "todo_failed"); err != nil || got.StartError != "" || !got.DoneAt.Equal(at) {
		t.Fatalf("stored: %+v %v", got, err)
	}

	first := base.Add(2 * time.Minute)
	if _, err := d.EditTodo(ctx, "todo_done", TodoEdit{Done: &done}, first); err != nil {
		t.Fatal(err)
	}
	row, err = d.EditTodo(ctx, "todo_done", TodoEdit{Done: &done}, at)
	if err != nil || row.DoneAt == nil || !row.DoneAt.Equal(first) {
		t.Fatalf("done twice moved done_at: %+v %v", row, err)
	}

	row, err = d.EditTodo(ctx, "todo_retry", TodoEdit{Done: &notDone}, at)
	if err != nil || row.StartError != "" || row.DoneAt != nil || row.ReopenedAt == nil {
		t.Fatalf("reopening a failed start: %+v %v", row, err)
	}
}

func TestCheckPlanTaskSettlementRaw(t *testing.T) {
	run1 := &TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	run2 := &TodoRun{ReopenEpoch: 1, RunEpoch: 2}
	validRaw := json.RawMessage(`{"todo_id":"t1","todo_run":{"reopen_epoch":1,"run_epoch":1},"start_attempt":{"idempotency_key":"k1"}}`)
	for _, tc := range []struct {
		name  string
		state string
		index int
		raw   json.RawMessage
		todo  string
		key   string
		run   *TodoRun
		want  error
	}{
		{"matching task run and key", "started", 0, validRaw, "t1", "k1", run1, nil},
		{"superseded by newer attempt key", "started", 0, validRaw, "t1", "k0", run1, ErrStartAttemptSuperseded},
		{"superseded by newer run", "started", 0, validRaw, "t1", "k1", run2, ErrStartAttemptSuperseded},
		{"superseded by different todo id", "started", 0, validRaw, "t2", "k1", run1, ErrStartAttemptSuperseded},
		{"plan no longer started", "dismissed", 0, validRaw, "t1", "k1", run1, ErrStartAttemptSuperseded},
		{"empty task json", "started", 0, nil, "t1", "k1", run1, ErrStartAttemptSuperseded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkPlanTaskSettlementRaw(tc.state, tc.index, tc.raw, tc.todo, tc.key, tc.run); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
