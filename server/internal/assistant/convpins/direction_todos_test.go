package convpins_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/db"
)

func TestReopenDirectionFenceAndBackfillPreservesLastEndedAt(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	end1 := t0.Add(30 * time.Minute)
	reopen1 := t0.Add(time.Hour)

	at := t0
	endedAt := &end1
	var lastEndedAt *time.Time

	prev := convpins.ReopenDirectionFence(&endedAt, &lastEndedAt, &at, reopen1, true)
	if !prev.Equal(end1) || endedAt != nil || lastEndedAt == nil || !lastEndedAt.Equal(end1) || !at.Equal(reopen1) {
		t.Fatalf("first reopen: prev=%v endedAt=%v lastEndedAt=%v at=%v", prev, endedAt, lastEndedAt, at)
	}

	// Idempotent call while already active does not overwrite LastEndedAt or At.
	reopen2 := reopen1.Add(10 * time.Minute)
	if prev2 := convpins.ReopenDirectionFence(&endedAt, &lastEndedAt, &at, reopen2, true); !prev2.IsZero() {
		t.Fatalf("idempotent reopen returned %v, want zero", prev2)
	}
	if lastEndedAt == nil || !lastEndedAt.Equal(end1) || !at.Equal(reopen1) {
		t.Fatalf("idempotent reopen mutated fence: lastEndedAt=%v at=%v", lastEndedAt, at)
	}

	// BackfillPromotedDirectionTodos passes the preserved LastEndedAt fence so pre-end cleared unsupervised tasks
	// (CreatedAt < reopen1, UpdatedAt <= reopen1) are not reclaimed while post-end stranded tasks are.
	preEnd := end1.Add(-5 * time.Minute)
	postEnd := end1.Add(5 * time.Minute)
	rows := map[string]tododir.ClaimCandidate{
		"t_pre":  tododir.NewClaimCandidate("t_pre", "", "dir-a", "", "", "", preEnd, end1),
		"t_post": tododir.NewClaimCandidate("t_post", "", "dir-a", "", "", "", postEnd, postEnd),
	}
	var edited []string
	ops := convpins.NewDirectionTodoOps(
		func(context.Context) error { return nil },
		func(context.Context, string) bool { return true },
		func() []tododir.ClaimCandidate {
			out := make([]tododir.ClaimCandidate, 0, len(rows))
			for _, c := range rows {
				out = append(out, c)
			}
			return out
		},
		func(string) []string { return nil },
		func(string, string) bool { return false },
		func(_ context.Context, tid string, edit db.TodoEdit, check func() error) error {
			if err := check(); err != nil {
				return err
			}
			if edit.DirectionID != nil {
				edited = append(edited, tid+"="+*edit.DirectionID)
			}
			return nil
		},
		func(string, ...any) {},
	)

	convpins.BackfillPromotedDirectionTodos(
		t.Context(),
		"main-0001",
		[]string{"dir-a"},
		func(id string) string { return id },
		func(context.Context, string) (time.Time, time.Time, bool) {
			return at, convpins.DerefTime(lastEndedAt), true
		},
		ops,
	)

	if len(edited) != 1 || edited[0] != "t_post=dir-a" {
		t.Fatalf("backfill edited = %v, want [t_post=dir-a]", edited)
	}
}

func TestClaimPromotedDirectionTodosAbortsWriteAfterConcurrentTransferOrEdit(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	promotedAt := t0.Add(time.Hour)

	// Snapshot initially sees both t_transferred and t_edited as eligible, then concurrent mutations occur before the
	// write lock runs check(): t_transferred moves to main (direction_id stays ""), t_edited is updated after promotedAt,
	// while t_still_valid remains eligible.
	live := map[string]tododir.ClaimCandidate{
		"t_transferred": tododir.NewClaimCandidate("t_transferred", "", "dir-a", "", "", "dir-a", t0, t0),
		"t_edited":      tododir.NewClaimCandidate("t_edited", "", "dir-a", "", "", "dir-a", t0, t0),
		"t_still_valid": tododir.NewClaimCandidate("t_still_valid", "", "dir-a", "", "", "dir-a", t0, t0),
	}
	mutated := false
	var written []string
	var logged []string

	ops := convpins.NewDirectionTodoOps(
		func(context.Context) error { return nil },
		func(context.Context, string) bool { return true },
		func() []tododir.ClaimCandidate {
			out := make([]tododir.ClaimCandidate, 0, len(live))
			for _, c := range live {
				out = append(out, c)
			}
			return out
		},
		func(string) []string { return nil },
		func(string, string) bool { return false },
		func(_ context.Context, tid string, edit db.TodoEdit, check func() error) error {
			if !mutated {
				mutated = true
				live["t_transferred"] = tododir.NewClaimCandidate("t_transferred", "", "dir-a", "", "", "main-0001", t0, t0)
				live["t_edited"] = tododir.NewClaimCandidate("t_edited", "", "dir-a", "", "", "dir-a", t0, promotedAt.Add(time.Second))
			}
			if err := check(); err != nil {
				return err
			}
			if edit.DirectionID != nil {
				written = append(written, tid+"="+*edit.DirectionID)
			}
			return nil
		},
		func(format string, _ ...any) { logged = append(logged, format) },
	)

	claimed := convpins.ClaimPromotedDirectionTodos(t.Context(), "dir-a", "dir-a", time.Time{}, promotedAt, true, ops)
	if claimed != 1 {
		t.Fatalf("claimed = %d, want 1", claimed)
	}
	if len(written) != 1 || written[0] != "t_still_valid=dir-a" {
		t.Fatalf("written = %v, want [t_still_valid=dir-a]", written)
	}
	for _, msg := range logged {
		if msg == "direction %s promoted: to-do %s kept unassigned direction: %v" {
			t.Fatalf("stale skip should not log an error: %v", logged)
		}
	}
}

func TestClaimPromotedDirectionTodosInvokesAfterClaimWithCommittedIDs(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	rows := []tododir.ClaimCandidate{
		tododir.NewClaimCandidate("t_ok", "", "dir-a", "", "", "", t0, t0),
		tododir.NewClaimCandidate("t_stale", "", "dir-a", "", "", "", t0, t0),
	}
	var hookDir string
	var hookIDs []string
	ops := convpins.NewDirectionTodoOps(
		func(context.Context) error { return nil },
		func(context.Context, string) bool { return true },
		func() []tododir.ClaimCandidate { return rows },
		func(string) []string { return nil },
		func(string, string) bool { return false },
		func(_ context.Context, tid string, _ db.TodoEdit, _ func() error) error {
			if tid == "t_stale" {
				return convpins.ErrDirectionClaimStale
			}
			return nil
		},
		func(string, ...any) {},
	).WithAfterClaim(func(_ context.Context, dirID string, ids []string) {
		hookDir = dirID
		hookIDs = append([]string(nil), ids...)
	})

	if got := convpins.ClaimPromotedDirectionTodos(t.Context(), "dir-a", "dir-a", time.Time{}, time.Time{}, true, ops); got != 1 {
		t.Fatalf("claimed = %d, want 1", got)
	}
	if hookDir != "dir-a" || len(hookIDs) != 1 || hookIDs[0] != "t_ok" {
		t.Fatalf("afterClaim = (%q, %v), want (dir-a, [t_ok])", hookDir, hookIDs)
	}
}

func TestSuperviseClaimedDirectionTasksFiltersEligibility(t *testing.T) {
	type state struct {
		hasSup, closed, cancelled, hasActive, reporting bool
	}
	states := map[string]state{
		"t_eligible":  {hasActive: true},
		"t_plain":     {hasActive: false},
		"t_sup":       {hasSup: true, hasActive: true},
		"t_closed":    {closed: true, hasActive: true},
		"t_cancelled": {cancelled: true, hasActive: true},
		"t_reporting": {hasActive: true, reporting: true},
	}
	var supervised, watched []string
	convpins.SuperviseClaimedDirectionTasks(
		t.Context(), "dir-a",
		[]string{"t_eligible", "t_plain", "t_sup", "t_closed", "t_cancelled", "t_reporting", "t_missing"},
		false,
		func(id string) (bool, bool, bool, bool, bool, bool) {
			st, ok := states[id]
			return st.hasSup, st.closed, st.cancelled, st.hasActive, st.reporting, ok
		},
		func(_ context.Context, tid, dir string) (bool, error) {
			supervised = append(supervised, tid+"="+dir)
			return true, nil
		},
		func(_ context.Context, tid string) {
			watched = append(watched, tid)
		},
	)
	if len(supervised) != 1 || supervised[0] != "t_eligible=dir-a" || len(watched) != 1 || watched[0] != "t_eligible" {
		t.Fatalf("supervised=%v watched=%v, want [t_eligible=dir-a] and [t_eligible]", supervised, watched)
	}

	// When supervise reports attached=false (e.g. concurrent explicit transfer already created a ledger),
	// watch must be skipped so the transferred task is left untouched.
	supervised, watched = nil, nil
	convpins.SuperviseClaimedDirectionTasks(
		t.Context(), "dir-a", []string{"t_eligible"}, false,
		func(string) (bool, bool, bool, bool, bool, bool) { return false, false, false, true, false, true },
		func(_ context.Context, tid, dir string) (bool, error) {
			supervised = append(supervised, tid+"="+dir)
			return false, nil
		},
		func(_ context.Context, tid string) { watched = append(watched, tid) },
	)
	if len(supervised) != 1 || len(watched) != 0 {
		t.Fatalf("guarded skip supervised=%v watched=%v, want 1 call and 0 watches", supervised, watched)
	}

	// Unsupported direction runtime skips all tasks.
	supervised, watched = nil, nil
	convpins.SuperviseClaimedDirectionTasks(
		t.Context(), "dir-a", []string{"t_eligible"}, true,
		func(string) (bool, bool, bool, bool, bool, bool) { return false, false, false, true, false, true },
		func(_ context.Context, tid, dir string) (bool, error) {
			supervised = append(supervised, tid+"="+dir)
			return true, nil
		},
		func(_ context.Context, tid string) { watched = append(watched, tid) },
	)
	if len(supervised) != 0 || len(watched) != 0 {
		t.Fatalf("unsupported runtime supervised=%v watched=%v, want empty", supervised, watched)
	}
}

func TestClaimPromotedDirectionTodosSyncsWritersOnlyOnLivePromotion(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	var events []string
	var rows []tododir.ClaimCandidate
	var written []string

	ops := convpins.NewDirectionTodoOps(
		func(context.Context) error { events = append(events, "load"); return nil },
		func(context.Context, string) bool { return true },
		func() []tododir.ClaimCandidate { events = append(events, "candidates"); return rows },
		func(string) []string { return nil },
		func(string, string) bool { return false },
		func(_ context.Context, tid string, edit db.TodoEdit, check func() error) error {
			if err := check(); err != nil {
				return err
			}
			if edit.DirectionID != nil {
				written = append(written, tid+"="+*edit.DirectionID)
			}
			return nil
		},
		func(string, ...any) {},
	).WithSyncWriters(func() {
		events = append(events, "sync")
		rows = append(rows, tododir.NewClaimCandidate("t_inflight", "", "dir-a", "", "", "", t0, t0))
	})

	// Live promotion (loaded == false) drains in-flight writers before reading candidates so t_inflight is claimed.
	if got := convpins.ClaimPromotedDirectionTodos(t.Context(), "dir-a", "dir-a", time.Time{}, time.Time{}, false, ops); got != 1 {
		t.Fatalf("live promotion claimed = %d, want 1", got)
	}
	if len(events) < 3 || events[0] != "load" || events[1] != "sync" || events[2] != "candidates" {
		t.Fatalf("live promotion order = %v, want [load sync candidates ...]", events)
	}
	if len(written) != 1 || written[0] != "t_inflight=dir-a" {
		t.Fatalf("written = %v, want [t_inflight=dir-a]", written)
	}

	// Startup backfill (loaded == true) skips syncWriters.
	events = nil
	rows = nil
	convpins.ClaimPromotedDirectionTodos(t.Context(), "dir-a", "dir-a", time.Time{}, t0.Add(time.Minute), true, ops)
	for _, ev := range events {
		if ev == "sync" {
			t.Fatalf("loaded backfill should not invoke syncWriters: %v", events)
		}
	}
}

func TestPromoteAddedLeadersRecordsAndClaimsWithPriorEndedFence(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	priorEnd := t0.Add(30 * time.Minute)
	rows := []tododir.ClaimCandidate{
		tododir.NewClaimCandidate("t_pre_end", "", "dir-b", "", "", "", t0, t0),
		tododir.NewClaimCandidate("t_post_end", "", "dir-b", "", "", "", priorEnd.Add(time.Minute), priorEnd.Add(time.Minute)),
		tododir.NewClaimCandidate("t_dir_c", "", "dir-c", "", "", "", t0, t0),
	}
	var recorded, claimed []string
	ops := convpins.NewDirectionTodoOps(
		func(context.Context) error { return nil },
		func(context.Context, string) bool { return true },
		func() []tododir.ClaimCandidate { return rows },
		func(string) []string { return nil },
		func(string, string) bool { return false },
		func(_ context.Context, tid string, edit db.TodoEdit, check func() error) error {
			if err := check(); err != nil {
				return err
			}
			if edit.DirectionID != nil {
				claimed = append(claimed, tid+"="+*edit.DirectionID)
			}
			return nil
		},
		func(string, ...any) {},
	)

	convpins.PromoteAddedLeaders(
		t.Context(),
		[]string{"dir-a"},
		[]string{"dir-a", "dir-b", "dir-c"},
		map[string]time.Time{"dir-b": priorEnd},
		func(_ context.Context, id string) (time.Time, error) {
			recorded = append(recorded, id)
			if id == "dir-b" {
				// Simulate a racing directionsSync that already cleared EndedAt before record ran;
				// priorEnded["dir-b"] must still fence out t_pre_end.
				return time.Time{}, nil
			}
			return time.Time{}, nil
		},
		func(id string) string { return id },
		ops,
	)

	if len(recorded) != 2 || recorded[0] != "dir-b" || recorded[1] != "dir-c" {
		t.Fatalf("recorded = %v, want [dir-b dir-c]", recorded)
	}
	if len(claimed) != 2 || claimed[0] != "t_post_end=dir-b" || claimed[1] != "t_dir_c=dir-c" {
		t.Fatalf("claimed = %v, want [t_post_end=dir-b t_dir_c=dir-c]", claimed)
	}
}
