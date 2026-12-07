//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

type countingBlockerStore struct {
	*memBlockerStore
	listActiveCalls atomic.Int64
}

func newCountingBlockerStore() *countingBlockerStore {
	return &countingBlockerStore{memBlockerStore: newMemBlockerStore()}
}

func (c *countingBlockerStore) ListTodoReadinessBlockers(ctx context.Context, todoIDs []string) ([]db.TodoBlockerRow, error) {
	c.listActiveCalls.Add(1)
	return c.memBlockerStore.ListTodoReadinessBlockers(ctx, todoIDs)
}

func TestTodosV2BlockersDefaultExternalPRFetcherAutoWake(t *testing.T) {
	st := newMemBlockerStore()
	s, _ := newQuietServiceOn(t, st)
	ctx := context.Background()

	var mu sync.Mutex
	prMerged := false
	failNext := true
	prRequests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/repos/example/upstream/pulls/99":
			prRequests++
			if failNext {
				http.Error(w, "temporary upstream error", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if prMerged {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"title":     "Upstream API change",
					"state":     "closed",
					"merged":    true,
					"merged_at": time.Now().UTC().Format(time.RFC3339),
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title": "Upstream API change",
				"state": "open",
				"head":  map[string]any{"sha": "abc123"},
			})
		case "/repos/example/upstream/pulls/99/reviews":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case "/repos/example/upstream/commits/abc123/status":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":"success","total_count":0,"statuses":[]}`))
		case "/repos/example/upstream/commits/abc123/check-runs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Use the default production forge fetcher path (no custom setTodoBlockerPRFetcher hook).
	s.deploy.forge = githubForge{base: srv.URL, client: srv.Client()}

	todoA := mustCreateTodo(t, ctx, s, "Downstream consumer A", "")
	todoB := mustCreateTodo(t, ctx, s, "Downstream consumer B", "")

	// Both todos depend on a pure external PR not tracked by any local todo, with slight casing variation.
	mustAddTodoBlocker(t, ctx, s, todoA.ID, todoBlockerKindPRMerged, "https://github.com/example/upstream/pull/99", "")
	mustAddTodoBlocker(t, ctx, s, todoB.ID, todoBlockerKindPRMerged, "https://github.com/Example/Upstream/pull/99/", "")

	var woke []string
	s.setTodoBlockerUnblockedHook(func(_ context.Context, todoID string) {
		mu.Lock()
		woke = append(woke, todoID)
		mu.Unlock()
	})

	now := time.Now()
	if err := s.refreshTodoBlockers(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := s.refreshTodoBlockers(ctx, now.Add(externalPRRetryMin/2)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if prRequests != 1 {
		t.Fatalf("shared PR received %d failed requests before backoff expired", prRequests)
	}
	failNext = false
	mu.Unlock()

	// The next successful read sees the PR open. A later tick within the TTL reuses it.
	next := now.Add(2 * externalPRRetryMin)
	if err := s.refreshTodoBlockers(ctx, next); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	prMerged = true
	mu.Unlock()
	if err := s.refreshTodoBlockers(ctx, next.Add(externalPRObservationTTL/2)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if prRequests != 2 || len(woke) != 0 {
		t.Fatalf("open PR was refetched or cleared before TTL: requests=%d wakes=%v", prRequests, woke)
	}
	mu.Unlock()

	if err := s.refreshTodoBlockers(ctx, next.Add(2*externalPRObservationTTL)); err != nil {
		t.Fatal(err)
	}
	if active, err := st.ListActiveTodoBlockers(ctx); err != nil || len(active) != 0 {
		t.Fatalf("terminal observation left blockers active: %+v, %v", active, err)
	}
	wantWoke := []string{todoA.ID, todoB.ID}
	if todoB.ID < todoA.ID {
		wantWoke = []string{todoB.ID, todoA.ID}
	}
	mu.Lock()
	if prRequests != 3 {
		t.Fatalf("expected one fresh request on merge, got %d requests total", prRequests)
	}
	gotWoke := append([]string(nil), woke...)
	mu.Unlock()
	if !reflect.DeepEqual(gotWoke, wantWoke) {
		t.Fatalf("woke hook IDs = %v, want %v", gotWoke, wantWoke)
	}
}

func TestTodosV2BlockersProjectionWaitingAndBoard(t *testing.T) {
	st := newCountingBlockerStore()
	s, _ := newQuietServiceOn(t, st)
	ctx := context.Background()

	plainBlocked := mustCreateTodo(t, ctx, s, "Blocked plain task", "")
	needsYouBlocked := mustCreateTodo(t, ctx, s, "Failed start blocked task", "")
	if err := s.failTodo(ctx, needsYouBlocked.ID, "agent failed to launch"); err != nil {
		t.Fatal(err)
	}
	unblockedPlain := mustCreateTodo(t, ctx, s, "Unblocked plain task", "")

	prURL := "https://github.com/example/upstream/pull/101"
	mustAddTodoBlocker(t, ctx, s, plainBlocked.ID, todoBlockerKindPRMerged, prURL, "")
	mustAddTodoBlocker(t, ctx, s, needsYouBlocked.ID, todoBlockerKindPRMerged, prURL, "")

	st.listActiveCalls.Store(0)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req.Header.Set(RoleHeader, "full")
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: code=%d body=%s", w.Code, w.Body.String())
	}

	// Verify O(1) DB query (zero N+1).
	if calls := st.listActiveCalls.Load(); calls != 1 {
		t.Fatalf("ListActiveTodoBlockers calls = %d, want 1", calls)
	}

	var resp todosList
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode todosList: %v", err)
	}
	byID := make(map[string]listedTodo, len(resp.Todos))
	for _, item := range resp.Todos {
		byID[item.ID] = item
	}

	gotBlocked := byID[plainBlocked.ID]
	if len(gotBlocked.ActiveBlockers) != 1 {
		t.Fatalf("plainBlocked.ActiveBlockers = %+v, want 1 blocker", gotBlocked.ActiveBlockers)
	}
	if gotBlocked.ActiveBlockers[0].Kind != assistantwire.TodoActiveBlockerKindExternalPr || gotBlocked.ActiveBlockers[0].TargetRef != prURL {
		t.Fatalf("unexpected active_blocker: %+v", gotBlocked.ActiveBlockers[0])
	}
	if gotBlocked.View == nil || gotBlocked.View.Section != assistantwire.TodoListSectionWaiting || gotBlocked.View.Phase != assistantwire.TodoPhaseWaiting {
		t.Fatalf("plainBlocked.View = %+v, want waiting section/phase", gotBlocked.View)
	}
	if gotBlocked.View.Reason != assistantwire.TodoReasonParked || gotBlocked.View.Line == nil || !gotBlocked.View.Line.HasKey(assistantwire.TodoLineKeyParked) {
		t.Fatalf("plainBlocked.View reason/line = %+v, want parked with line", gotBlocked.View)
	}
	if target := gotBlocked.View.Line.Args[assistantwire.TodoLineArgReason]; target != "example/upstream#101" {
		t.Fatalf("plainBlocked wait target = %q, want example/upstream#101", target)
	}

	// Needs-you task must stay in needs_you even when it also has an active blocker.
	gotNeedsYou := byID[needsYouBlocked.ID]
	if len(gotNeedsYou.ActiveBlockers) != 1 {
		t.Fatalf("needsYouBlocked.ActiveBlockers = %+v, want 1 blocker", gotNeedsYou.ActiveBlockers)
	}
	if gotNeedsYou.View == nil || gotNeedsYou.View.Section != assistantwire.TodoListSectionNeedsYou {
		t.Fatalf("needsYouBlocked.View = %+v, want needs_you", gotNeedsYou.View)
	}

	// Unblocked plain task must remain in todo with no active_blockers.
	gotUnblocked := byID[unblockedPlain.ID]
	if len(gotUnblocked.ActiveBlockers) != 0 {
		t.Fatalf("unblockedPlain.ActiveBlockers = %+v, want empty", gotUnblocked.ActiveBlockers)
	}
	if gotUnblocked.View == nil || gotUnblocked.View.Section != assistantwire.TodoListSectionTodo {
		t.Fatalf("unblockedPlain.View = %+v, want todo", gotUnblocked.View)
	}

	// Board projection must consume the updated waiting view.
	if resp.Board == nil {
		t.Fatal("expected board projection under todos_v2=true")
	}
	foundInWaiting := false
	for _, g := range resp.Board.StatusGroups {
		if g.Key == boardSectionWaiting {
			for _, e := range g.Entries {
				if string(e.TodoID) == plainBlocked.ID {
					foundInWaiting = true
				}
			}
		}
	}
	if !foundInWaiting {
		t.Fatalf("expected plainBlocked %s in board waiting group, got %+v", plainBlocked.ID, resp.Board.StatusGroups)
	}
}

func TestTodosV2BlockersProjectionRanksAndRechecks(t *testing.T) {
	st := newMemBlockerStore()
	s, f := newQuietServiceOn(t, st)
	e := &todoEnv{t: t, s: s, f: f}
	first := e.create("Wait for upstream work").ID
	second := e.create("Wait for another change").ID
	plain := e.create("Personal to-do").ID
	closed := e.create("Finished task").ID
	for _, id := range []string{first, second, closed} {
		mustAddTodoBlocker(t, t.Context(), s, id, todoBlockerKindPRMerged, "https://github.com/example/upstream/pull/101", "")
	}
	e.must("PATCH", "/api/v1/todos/"+closed, `{"done":true}`)

	list, full, err := s.todosViewed(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	byID := full.byID()
	ranks := []int{byID[first].Rank, byID[second].Rank}
	if byID[first].Section != assistantwire.TodoListSectionWaiting || byID[second].Section != assistantwire.TodoListSectionWaiting ||
		ranks[0]+ranks[1] != 1 || ranks[0] == ranks[1] {
		t.Errorf("waiting section ranks = %v for views %+v and %+v; want 0 and 1", ranks, byID[first], byID[second])
	}
	if got := byID[plain]; got.Section != assistantwire.TodoListSectionTodo || got.Rank != 0 {
		t.Errorf("only personal to-do in its section = %+v; want rank 0", got)
	}
	for _, row := range list {
		if row.ID == closed && (row.View.Phase != assistantwire.TodoPhaseDone || row.Wait != nil || len(row.ActiveBlockers) != 0) {
			t.Errorf("closed task still has active blocker evidence: view=%+v wait=%+v blockers=%+v", row.View, row.Wait, row.ActiveBlockers)
		}
	}

	gen, ids := s.todoViewGen(), map[string]bool{first: true}
	hosted, hostErr := ownerWordsHost{s, s}.TaskViews(t.Context(), ids) // the progress card's read (#23246), as the list has it
	recheck, err := s.todoViewsOf(t.Context(), ids, s.todoViewNow())
	if err != nil || hostErr != nil || hosted[first].Section != byID[first].Section || hosted[first].Reason != byID[first].Reason {
		t.Fatal(err, hostErr, hosted)
	}
	if len(recheck.waits) != 1 || recheck.waits[0] == nil || recheck.waits[0].Kind != assistantwire.TodoWaitKindPrMerge {
		t.Errorf("recheck lost the blocker wait: %+v", recheck.waits)
	}
	if s.todoViewsSeen(gen, recheck, ids) {
		t.Errorf("rechecking an unchanged blocker changed the published class: %+v", recheck.views)
	}
}

func TestTodosV2BlockersMergedIntoSharedBlockersAndDedup(t *testing.T) {
	st := newMemBlockerStore()
	s, _ := newQuietServiceOn(t, st)
	ctx := context.Background()

	prURL := "https://github.com/example/shared/pull/42"
	prURLVariant := "https://github.com/Example/Shared/pull/42/"

	todo1 := mustCreateTodo(t, ctx, s, "Blocker edge task 1", "")
	todo2 := mustCreateTodo(t, ctx, s, "Blocker edge task 2", "")
	todo3 := mustCreateTodo(t, ctx, s, "Parked task 3", "")
	todo4 := mustCreateTodo(t, ctx, s, "Parked task 4", "")
	closedTodo := mustCreateTodo(t, ctx, s, "Closed task with stale blocker", "")

	// todo1 and todo2 have persistent external_pr blockers on prURL (different casing).
	mustAddTodoBlocker(t, ctx, s, todo1.ID, todoBlockerKindPRMerged, prURL, "")
	mustAddTodoBlocker(t, ctx, s, todo2.ID, todoBlockerKindPRMerged, prURLVariant, "")
	// closedTodo also has a persisted active blocker row, but is done and must be excluded.
	mustAddTodoBlocker(t, ctx, s, closedTodo.ID, todoBlockerKindPRMerged, prURL, "")
	doneNow := time.Now().UTC()
	s.todos.mu.Lock()
	s.todos.todos[closedTodo.ID].DoneAt = &doneNow
	// todo3 and todo4 are parked via Supervision on the same PR so projection.SharedBlockers emits it too.
	parkedAt := doneNow.Add(-time.Hour)
	until := doneNow.Add(4 * time.Hour)
	for _, id := range []string{todo3.ID, todo4.ID} {
		s.todos.todos[id].Supervision = &Supervision{
			State:     reviewParked,
			UpdatedAt: parkedAt,
			Reviews: []TaskReview{{
				At:        parkedAt,
				Verdict:   reviewParked,
				Reason:    "waiting on shared PR",
				Until:     until,
				WaitingOn: parkExternalEvent,
				Evidence: &ParkEvidence{
					Kind: parkExternalEvent,
					URL:  prURLVariant,
				},
			}},
		}
	}
	s.todos.mu.Unlock()

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req.Header.Set(RoleHeader, "full")
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: code=%d body=%s", w.Code, w.Body.String())
	}

	var resp todosList
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode todosList: %v", err)
	}
	if len(resp.SharedBlockers) != 1 {
		t.Fatalf("SharedBlockers = %+v, want exactly 1 deduplicated group", resp.SharedBlockers)
	}
	sb := resp.SharedBlockers[0]
	wantKey := string(assistantwire.TodoSharedBlockerKindPullRequest) + ":" + prURL
	if sb.Key != wantKey || sb.Kind != assistantwire.TodoSharedBlockerKindPullRequest || sb.Label != "example/shared#42" || sb.URL != prURL {
		t.Fatalf("unexpected shared blocker metadata: %+v", sb)
	}
	if sb.Count != 4 || len(sb.TodoIds) != 4 {
		t.Fatalf("expected union of 4 open todos (excluding closed), got count=%d ids=%v", sb.Count, sb.TodoIds)
	}
	for _, id := range []string{todo1.ID, todo2.ID, todo3.ID, todo4.ID} {
		found := false
		for _, gotID := range sb.TodoIds {
			if gotID.String() == id {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing todo %s in shared blocker TodoIds %v", id, sb.TodoIds)
		}
	}
}

func TestTodosV2BlockersProjectionFlagOffRollback(t *testing.T) {
	st := newCountingBlockerStore()
	s, _ := newQuietServiceOn(t, st)
	setSettings(t, s, func(v *Settings) { v.TodosV2, v.TasksKernel.state = ptr(false), labsOff })
	ctx := context.Background()

	todoA := mustCreateTodo(t, ctx, s, "Task A", "")
	todoB := mustCreateTodo(t, ctx, s, "Task B", "")

	// Pre-populate persistent blockers directly in DB (e.g. written while todos_v2 was previously on).
	prURL := "https://github.com/example/rollback/pull/7"
	mustUpsertTodoBlocker(t, ctx, st, db.TodoBlockerRow{
		ID: "blk_rb_a", TodoID: todoA.ID, Kind: todoBlockerKindPRMerged, TargetRef: prURL,
	})
	mustUpsertTodoBlocker(t, ctx, st, db.TodoBlockerRow{
		ID: "blk_rb_b", TodoID: todoB.ID, Kind: todoBlockerKindPRMerged, TargetRef: prURL,
	})

	getRaw := func() []byte {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
		req.Header.Set(RoleHeader, "full")
		s.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos: code=%d body=%s", w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}

	// 1. Flag off: zero blocker DB queries, no active_blockers or shared_blockers, and plain to-dos stay in todo.
	st.listActiveCalls.Store(0)
	offBefore := getRaw()
	if calls := st.listActiveCalls.Load(); calls != 0 {
		t.Fatalf("todos_v2=false called ListActiveTodoBlockers %d times, want 0", calls)
	}
	if strings.Contains(string(offBefore), `"active_blockers"`) || strings.Contains(string(offBefore), `"shared_blockers"`) {
		t.Fatalf("todos_v2=false leaked blocker fields on wire: %s", string(offBefore))
	}

	// 2. Toggle ON: active_blockers, waiting projection, and shared_blockers appear.
	setBlockersTodosV2Flag(t, s, true, false)
	onBody := getRaw()
	var onResp todosList
	if err := json.Unmarshal(onBody, &onResp); err != nil {
		t.Fatalf("decode todos_v2=true response: %v", err)
	}
	if len(onResp.SharedBlockers) != 1 || onResp.SharedBlockers[0].Count != 2 {
		t.Fatalf("todos_v2=true SharedBlockers = %+v, want 1 group of 2", onResp.SharedBlockers)
	}
	for _, item := range onResp.Todos {
		if len(item.ActiveBlockers) != 1 || item.View == nil || item.View.Section != assistantwire.TodoListSectionWaiting {
			t.Fatalf("todos_v2=true todo %s: active_blockers=%+v view=%+v", item.ID, item.ActiveBlockers, item.View)
		}
	}

	// 3. Toggle OFF: lossless rollback to byte-identical legacy payload with zero blocker DB queries.
	setBlockersTodosV2Flag(t, s, false, true)
	st.listActiveCalls.Store(0)
	offAfter := getRaw()
	if calls := st.listActiveCalls.Load(); calls != 0 {
		t.Fatalf("todos_v2=false after rollback called ListActiveTodoBlockers %d times, want 0", calls)
	}
	if string(offBefore) != string(offAfter) {
		t.Fatalf("todos_v2 rollback not byte-identical:\nbefore: %s\nafter:  %s", string(offBefore), string(offAfter))
	}
}

func TestTodosV2PrerequisiteTargetsOnListAndDetail(t *testing.T) {
	st := newMemBlockerStore()
	s, _ := newQuietServiceOn(t, st)
	setTodosV2Enabled(t, s, false)
	e := &todoEnv{t: t, s: s}
	dep := e.create("Prepare release checklist")
	dependent := e.create("Use the release checklist")
	parked := e.create("Publish the release notes")
	if _, err := st.UpsertTodoBlocker(t.Context(), db.TodoBlockerRow{
		ID: "blk_checklist", TodoID: dependent.ID, Kind: todoBlockerKindTodoDone, TargetRef: dep.ID,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	s.todos.mu.Lock()
	s.todos.todos[dependent.ID].After = []string{dep.ID}
	s.todos.todos[parked.ID].Supervision = &Supervision{State: reviewParked, Reviews: []TaskReview{{
		At: now, Verdict: reviewParked, WaitingOn: parkExternalEvent,
		Evidence: &ParkEvidence{Kind: parkExternalEvent, Target: dep.ID},
		Reason:   "Waiting for " + dep.ID,
		Until:    now.Add(time.Hour),
	}}}
	s.todos.mu.Unlock()

	listPath := "/api/v1/todos?closed_limit=1"
	before := e.must(http.MethodGet, listPath, "").Body.String()
	detailPath := "/api/v1/todos/" + dependent.ID
	beforeDetail := e.must(http.MethodGet, detailPath, "").Body.String()
	setBlockersTodosV2Flag(t, s, true, false)

	check := func(title, status string) {
		t.Helper()
		type row struct {
			listedTodo
			Blockers []map[string]any `json:"active_blockers"`
		}
		var resp struct {
			Todos    []row            `json:"todos"`
			Blockers []map[string]any `json:"shared_blockers"`
		}
		if err := json.Unmarshal(e.must(http.MethodGet, listPath, "").Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Blockers) != 1 {
			t.Fatalf("expected one prerequisite group, got %+v", resp.Blockers)
		}
		group := resp.Blockers[0]
		if group["kind"] != "todo" || group["label"] != title || group["target_todo_id"] != dep.ID ||
			group["target_status"] != status || group["count"] != float64(2) {
			t.Fatalf("unexpected prerequisite group: %+v", group)
		}
		checkWait := func(r row) {
			t.Helper()
			if r.Wait == nil || r.Wait.Kind != assistantwire.TodoWaitKindTodoHandoff || r.Wait.WaitingOn != title ||
				r.Wait.HandoffTodoID != wireids.TodoID(dep.ID) || r.Wait.Reason != "" ||
				r.View == nil || r.View.Line == nil || r.View.Line.Args["reason"] != title ||
				r.View.Line.Args["remaining"] != "" {
				t.Fatalf("expected one structured prerequisite wait on %q, got wait %+v, view %+v", title, r.Wait, r.View)
			}
		}
		var listDependent, listParked row
		for _, r := range resp.Todos {
			switch r.ID {
			case dependent.ID:
				listDependent = r
			case parked.ID:
				listParked = r
			}
		}
		checkWait(listDependent)
		checkWait(listParked)
		if !listParked.Wait.Until.Equal(now.Add(time.Hour)) || !listParked.Wait.Since.Equal(now) {
			t.Fatalf("parked wait lost its timing: %+v", listParked.Wait)
		}
		if len(listDependent.Blockers) != 1 {
			t.Fatalf("expected one canonical blocker, got %+v", listDependent.Blockers)
		}
		for _, b := range listDependent.Blockers {
			if b["target_ref"] != dep.ID || b["target_title"] != title || b["target_status"] != status {
				t.Fatalf("unexpected active blocker target: %+v", b)
			}
		}
		var detail struct{ Todo row }
		if err := json.Unmarshal(e.must(http.MethodGet, detailPath, "").Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(listDependent.Blockers, detail.Todo.Blockers) ||
			!reflect.DeepEqual(listDependent.Wait, detail.Todo.Wait) {
			t.Fatalf("list and detail diverged: list=%+v, detail=%+v", listDependent, detail.Todo)
		}
	}
	check(dep.Title, "open")

	const renamed = "Review the release checklist"
	e.must(http.MethodPatch, "/api/v1/todos/"+dep.ID, `{"title":"`+renamed+`"}`)
	check(renamed, "open")

	s.todos.mu.Lock()
	s.todos.todos[dep.ID].DoneAt = &now
	s.todos.mu.Unlock()
	check(renamed, "done")
	s.todos.mu.Lock()
	s.todos.todos[dep.ID].CancelledAt = &now
	s.todos.mu.Unlock()
	check(renamed, "cancelled")
	s.todos.mu.Lock()
	s.todos.todos[dep.ID].DoneAt, s.todos.todos[dep.ID].CancelledAt = nil, nil
	s.todos.mu.Unlock()

	e.must(http.MethodPatch, "/api/v1/todos/"+dep.ID, `{"title":"`+dep.Title+`"}`)
	setBlockersTodosV2Flag(t, s, false, true)
	// Compare the projection of the dependent rows after rollback, ignoring the target's own updated_at.
	readDependents := func(body string) []listedTodo {
		t.Helper()
		var result todosList
		if err := json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(result.Todos, func(row listedTodo) bool { return row.ID == dep.ID })
	}
	after := e.must(http.MethodGet, listPath, "").Body.String()
	if !reflect.DeepEqual(readDependents(before), readDependents(after)) ||
		beforeDetail != e.must(http.MethodGet, detailPath, "").Body.String() {
		t.Fatal("todos_v2 rollback changed the prerequisite dependents' legacy list or detail payload")
	}
}

func TestTodosV2CanonicalTodoDoneEdgeProjectsIntoAfter(t *testing.T) {
	st := newMemBlockerStore()
	s, _ := newQuietServiceOn(t, st)
	e := &todoEnv{t: t, s: s}
	dep := e.create("Prepare release checklist")
	dependent := e.create("Use the release checklist")
	if _, err := s.AddTodoBlocker(t.Context(), dependent.ID, todoBlockerKindTodoDone, dep.ID, ""); err != nil {
		t.Fatal(err)
	}

	var list todosList
	if err := json.Unmarshal(e.must(http.MethodGet, "/api/v1/todos", "").Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, row := range list.Todos {
		if row.ID == dependent.ID && !slices.Equal(row.After, []string{dep.ID}) {
			t.Fatalf("canonical prerequisite did not reach the listed after projection: %+v", row.After)
		}
	}
}

func TestTodosV2MissingPrerequisiteUsesLocalizedLabel(t *testing.T) {
	st := newMemBlockerStore()
	s, _ := newQuietServiceOn(t, st)
	e := &todoEnv{t: t, s: s}
	const target = "todo_missing_target"
	for _, kind := range []string{todoBlockerKindTodoDone, todoBlockerKindManualWait} {
		dependent := e.create("Prepare the release")
		if _, err := st.UpsertTodoBlocker(t.Context(), db.TodoBlockerRow{
			ID: "blk_" + kind, TodoID: dependent.ID, Kind: kind, TargetRef: target, State: db.TodoBlockerStateActive,
		}); err != nil {
			t.Fatal(err)
		}
	}
	var list todosList
	if err := json.Unmarshal(e.must(http.MethodGet, "/api/v1/todos", "").Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	fallback := i18n.T(s.lang(t.Context()), "assistant-tasks.linked_task")
	if len(list.SharedBlockers) != 1 {
		t.Fatalf("shared blockers = %+v, want one group for the missing prerequisite", list.SharedBlockers)
	}
	group := list.SharedBlockers[0]
	if group.Kind != assistantwire.TodoSharedBlockerKindTodo || group.Label != fallback || group.TargetTodoID != "" || group.TargetStatus != "" {
		t.Fatalf("missing prerequisite group = %+v, want a localized label without navigation or status", group)
	}
	for _, row := range list.Todos {
		if len(row.ActiveBlockers) != 1 || row.ActiveBlockers[0].TargetRef != target ||
			row.ActiveBlockers[0].TargetTitle != fallback || row.ActiveBlockers[0].TargetStatus != "" ||
			row.Wait == nil || row.Wait.Kind != assistantwire.TodoWaitKindTodoHandoff ||
			row.Wait.WaitingOn != fallback || row.Wait.HandoffTodoID != "" {
			t.Fatalf("missing prerequisite should use the fallback in the edge and wait: %+v, wait=%+v", row.ActiveBlockers, row.Wait)
		}
	}
}

func TestTodosV2PrerequisiteTitlesRespectExtensionVisibility(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	e.sessions("server", scopeListed()...)
	hidden, err := e.s.createTaskTodo(t.Context(), "Prepare a private note", "", "h0", "", "")
	if err != nil {
		t.Fatal(err)
	}
	visible := e.create("Share general notes")
	if _, err := e.s.AddTodoBlocker(t.Context(), visible.ID, todoBlockerKindTodoDone, hidden.ID, ""); err != nil {
		t.Fatal(err)
	}
	detailPath := "/api/v1/todos/" + visible.ID
	device := e.must(http.MethodGet, detailPath, "").Body.String()
	if !strings.Contains(device, `"target_title":"`+hidden.Title+`"`) {
		t.Fatalf("device detail did not resolve prerequisite title: %s", device)
	}
	for _, path := range []string{"/api/v1/todos", detailPath} {
		res := e.doAs(roleExtension, http.MethodGet, path, "")
		fallback := i18n.T(e.s.lang(t.Context()), "assistant-tasks.linked_task")
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"target_title":"`+fallback+`"`) {
			t.Fatalf("extension %s should retain the visible dependent with a fallback label: %d %s", path, res.Code, res.Body)
		}
		noneOf(t, path, res.Body.Bytes(), hidden.Title, `"target_status"`, `"handoff_todo_id"`)
	}
}
