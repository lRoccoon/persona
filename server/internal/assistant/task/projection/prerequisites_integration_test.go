package projection_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

type prereqTestHub struct{}

func (prereqTestHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Assistant: assistant.Placement{MachineID: "server"}}, nil
}

func (prereqTestHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (prereqTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (prereqTestHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (prereqTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{OK: true}, nil
}
func (prereqTestHub) Broadcast(context.Context, assistant.Broadcast) {}
func (prereqTestHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (prereqTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (prereqTestHub) Tell(string, any) error                                   { return nil }

type prereqTestStore struct {
	*platformtest.MemStore
	mu             sync.Mutex
	plans          map[string]db.TaskPlanRow
	feed           []db.FeedRow
	blockers       map[string]db.TodoBlockerRow
	blockerQueries atomic.Int64
}

func newPrereqTestStore() *prereqTestStore {
	return &prereqTestStore{
		MemStore: &platformtest.MemStore{},
		plans:    map[string]db.TaskPlanRow{},
		blockers: map[string]db.TodoBlockerRow{},
	}
}

func (s *prereqTestStore) CreateTaskPlan(_ context.Context, row db.TaskPlanRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plans[row.ID] = row
	return nil
}

func (s *prereqTestStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	return &row, nil
}

func (s *prereqTestStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if row, ok := s.plans[id]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *prereqTestStore) TaskPlans(_ context.Context, conv string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, row := range s.plans {
		if conv == "" || row.Conversation == conv {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *prereqTestStore) OpenTaskPlans(_ context.Context) ([]db.TaskPlanRow, error) { return nil, nil }

func (s *prereqTestStore) Feed(_ context.Context, conv string, _ time.Time, _ int) ([]db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.FeedRow
	for _, row := range s.feed {
		if row.Conversation == conv {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *prereqTestStore) ListActiveTodoBlockers(context.Context) ([]db.TodoBlockerRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoBlockerRow
	for _, b := range s.blockers {
		if b.State == db.TodoBlockerStateActive {
			out = append(out, b)
		}
	}
	return out, nil
}

func (s *prereqTestStore) ListTodoReadinessBlockers(_ context.Context, todoIDs []string) ([]db.TodoBlockerRow, error) {
	s.blockerQueries.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoBlockerRow
	for _, b := range s.blockers {
		if slices.Contains(todoIDs, b.TodoID) {
			out = append(out, b)
		}
	}
	return out, nil
}

func (s *prereqTestStore) ListTodoBlockersByTodo(_ context.Context, todoID string) ([]db.TodoBlockerRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoBlockerRow
	for _, b := range s.blockers {
		if b.TodoID == todoID {
			out = append(out, b)
		}
	}
	return out, nil
}

func (s *prereqTestStore) ListActiveTodoBlockersByTarget(_ context.Context, targetRef string) ([]db.TodoBlockerRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoBlockerRow
	for _, b := range s.blockers {
		if b.State == db.TodoBlockerStateActive && b.TargetRef == targetRef {
			out = append(out, b)
		}
	}
	return out, nil
}

func (s *prereqTestStore) UpsertTodoBlocker(_ context.Context, row db.TodoBlockerRow) (*db.TodoBlockerRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if row.State == "" {
		row.State = db.TodoBlockerStateActive
	}
	s.blockers[row.ID] = row
	cp := row
	return &cp, nil
}

func (s *prereqTestStore) ResolveTodoBlocker(_ context.Context, id string, at time.Time) (*db.TodoBlockerRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.blockers[id]
	if !ok {
		return nil, nil
	}
	row.State = db.TodoBlockerStateSatisfied
	row.ResolvedAt = &at
	s.blockers[id] = row
	cp := row
	return &cp, nil
}

func (s *prereqTestStore) CancelTodoBlocker(_ context.Context, id string, at time.Time) (*db.TodoBlockerRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.blockers[id]
	if !ok {
		return nil, nil
	}
	row.State = db.TodoBlockerStateCancelled
	row.UpdatedAt = at
	s.blockers[id] = row
	cp := row
	return &cp, nil
}

func (s *prereqTestStore) IncrementTodoBlockerAttempts(_ context.Context, id string, at time.Time) (*db.TodoBlockerRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.blockers[id]
	if !ok {
		return nil, nil
	}
	row.Attempts++
	row.UpdatedAt = at
	s.blockers[id] = row
	cp := row
	return &cp, nil
}

func TestHTTPPlanAndTodoPrerequisitesLifecycle(t *testing.T) {
	st := newPrereqTestStore()
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     prereqTestHub{},
		Devices: devices.New(devices.Options{}),
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})

	do := func(method, path, body string) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Persona-Role", "full")
		req.Header.Set("X-Persona-Manager", "assistant")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		if w.Code != http.StatusOK && w.Code != http.StatusCreated {
			t.Fatalf("%s %s -> %d: %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	createTodo := func(title string) string {
		t.Helper()
		raw := do(http.MethodPost, "/api/v1/todos", `{"title":"`+title+`"}`)
		var out struct {
			Todo struct {
				ID string `json:"id"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.Todo.ID == "" {
			t.Fatalf("create todo %q: %v %s", title, err, raw)
		}
		return out.Todo.ID
	}

	rootID := createTodo("Release epic")
	dep1 := createTodo("Audit API schema")
	dep2 := createTodo("Update migration scripts")
	dependent := createTodo("Run integration suite")
	plain := createTodo("Standalone task")

	do(http.MethodPatch, "/api/v1/todos/"+dep1, `{"part_of":"`+rootID+`"}`)
	do(http.MethodPatch, "/api/v1/todos/"+dep2, `{"part_of":"`+rootID+`"}`)
	do(http.MethodPatch, "/api/v1/todos/"+dependent, `{"part_of":"`+rootID+`","after":["`+dep1+`","`+dep2+`"]}`)

	now := time.Now().UTC()
	st.blockers["blk_1"] = db.TodoBlockerRow{ID: "blk_1", TodoID: dependent, Kind: "todo_done", TargetRef: dep1, State: db.TodoBlockerStateActive, CreatedAt: now}
	st.blockers["blk_2"] = db.TodoBlockerRow{ID: "blk_2", TodoID: dependent, Kind: "todo_done", TargetRef: dep2, State: db.TodoBlockerStateActive, CreatedAt: now}

	tasksJSON, err := json.Marshal([]map[string]any{
		{"title": "Audit API schema", "todo_id": dep1},
		{"title": "Update migration scripts", "todo_id": dep2},
		{
			"title":   "Run integration suite",
			"todo_id": dependent,
			"after":   []string{dep1, dep2},
			"queue":   map[string]any{"key": "todo_blockers", "reason": "Waiting on prerequisites", "blockers": []string{dep1, dep2, "https://github.com/example/repo/pull/9"}},
		},
		{"title": "Standalone task", "todo_id": plain},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.plans["plan_1"] = db.TaskPlanRow{ID: "plan_1", Conversation: "conv1", State: "started", Tasks: tasksJSON, CreatedAt: now, UpdatedAt: now}
	st.feed = append(st.feed, db.FeedRow{ID: "feed_1", Conversation: "conv1", Kind: "plan", Ref: "plan_1", At: now})

	type todoWire struct {
		ID            string                               `json:"id"`
		Prerequisites []assistantwire.PlanTaskPrerequisite `json:"prerequisites"`
	}
	readTodosAndPlan := func() (listRow, detailRow, plainRow todoWire, planPrereqs, plainPlanPrereqs []assistantwire.PlanTaskPrerequisite) {
		t.Helper()
		var list struct {
			Todos []todoWire `json:"todos"`
		}
		if err := json.Unmarshal(do(http.MethodGet, "/api/v1/todos", ""), &list); err != nil {
			t.Fatal(err)
		}
		for _, row := range list.Todos {
			switch row.ID {
			case dependent:
				listRow = row
			case plain:
				plainRow = row
			}
		}
		var detail struct {
			Todo todoWire `json:"todo"`
		}
		if err := json.Unmarshal(do(http.MethodGet, "/api/v1/todos/"+dependent, ""), &detail); err != nil {
			t.Fatal(err)
		}
		var feed struct {
			Plans map[string]struct {
				Tasks []struct {
					Prerequisites []assistantwire.PlanTaskPrerequisite `json:"prerequisites"`
				} `json:"tasks"`
			} `json:"plans"`
		}
		if err := json.Unmarshal(do(http.MethodGet, "/api/v1/assistant/conversations/conv1/feed", ""), &feed); err != nil {
			t.Fatal(err)
		}
		plan := feed.Plans["plan_1"]
		if len(plan.Tasks) != 4 {
			t.Fatalf("feed plan_1 tasks = %d, want 4", len(plan.Tasks))
		}
		return listRow, detail.Todo, plainRow, plan.Tasks[2].Prerequisites, plan.Tasks[3].Prerequisites
	}

	// 1. Both prerequisites open -> done=false on list, detail, and plan; plain task omits prerequisites.
	listRow, detailRow, plainRow, planPrereqs, plainPlanPrereqs := readTodosAndPlan()
	wantOpen := []assistantwire.PlanTaskPrerequisite{
		{TodoID: wireids.TodoID(dep1), Title: "Audit API schema", Done: false},
		{TodoID: wireids.TodoID(dep2), Title: "Update migration scripts", Done: false},
	}
	if !reflect.DeepEqual(listRow.Prerequisites, wantOpen) || !reflect.DeepEqual(detailRow.Prerequisites, wantOpen) || !reflect.DeepEqual(planPrereqs, wantOpen) {
		t.Fatalf("open prerequisites mismatch:\nlist=%+v\ndetail=%+v\nplan=%+v\nwant=%+v", listRow.Prerequisites, detailRow.Prerequisites, planPrereqs, wantOpen)
	}
	if len(plainRow.Prerequisites) != 0 || len(plainPlanPrereqs) != 0 {
		t.Fatalf("plain task leaked prerequisites: todo=%+v plan=%+v", plainRow.Prerequisites, plainPlanPrereqs)
	}

	// 2. First prerequisite completes -> dep1 done=true, dep2 done=false across all three endpoints.
	do(http.MethodPatch, "/api/v1/todos/"+dep1, `{"done":true}`)
	st.mu.Lock()
	b1 := st.blockers["blk_1"]
	b1.State = db.TodoBlockerStateSatisfied
	st.blockers["blk_1"] = b1
	st.mu.Unlock()
	listRow, detailRow, _, planPrereqs, _ = readTodosAndPlan()
	wantHalf := []assistantwire.PlanTaskPrerequisite{
		{TodoID: wireids.TodoID(dep1), Title: "Audit API schema", Done: true},
		{TodoID: wireids.TodoID(dep2), Title: "Update migration scripts", Done: false},
	}
	if !reflect.DeepEqual(listRow.Prerequisites, wantHalf) || !reflect.DeepEqual(detailRow.Prerequisites, wantHalf) || !reflect.DeepEqual(planPrereqs, wantHalf) {
		t.Fatalf("half-done prerequisites mismatch:\nlist=%+v\ndetail=%+v\nplan=%+v\nwant=%+v", listRow.Prerequisites, detailRow.Prerequisites, planPrereqs, wantHalf)
	}

	// 3. Second prerequisite completes -> both done=true across all three endpoints.
	do(http.MethodPatch, "/api/v1/todos/"+dep2, `{"done":true}`)
	st.mu.Lock()
	b2 := st.blockers["blk_2"]
	b2.State = db.TodoBlockerStateSatisfied
	st.blockers["blk_2"] = b2
	st.mu.Unlock()
	listRow, detailRow, _, planPrereqs, _ = readTodosAndPlan()
	wantAllDone := []assistantwire.PlanTaskPrerequisite{
		{TodoID: wireids.TodoID(dep1), Title: "Audit API schema", Done: true},
		{TodoID: wireids.TodoID(dep2), Title: "Update migration scripts", Done: true},
	}
	if !reflect.DeepEqual(listRow.Prerequisites, wantAllDone) || !reflect.DeepEqual(detailRow.Prerequisites, wantAllDone) || !reflect.DeepEqual(planPrereqs, wantAllDone) {
		t.Fatalf("all-done prerequisites mismatch:\nlist=%+v\ndetail=%+v\nplan=%+v\nwant=%+v", listRow.Prerequisites, detailRow.Prerequisites, planPrereqs, wantAllDone)
	}

	// 4. The legacy projection still includes prerequisites with zero blocker DB queries.
	do(http.MethodPut, "/api/v1/assistant", `{"todos_v2":false,"expected_todos_v2":true,"tasks_kernel":false}`)
	st.blockerQueries.Store(0)
	listRow, detailRow, plainRow, planPrereqs, _ = readTodosAndPlan()
	if calls := st.blockerQueries.Load(); calls != 0 {
		t.Fatalf("legacy projection made %d blocker DB queries, want 0", calls)
	}
	if !reflect.DeepEqual(listRow.Prerequisites, wantAllDone) || !reflect.DeepEqual(detailRow.Prerequisites, wantAllDone) || !reflect.DeepEqual(planPrereqs, wantAllDone) {
		t.Fatalf("legacy prerequisites mismatch:\nlist=%+v\ndetail=%+v\nplan=%+v", listRow.Prerequisites, detailRow.Prerequisites, planPrereqs)
	}
	if len(plainRow.Prerequisites) != 0 {
		t.Fatalf("legacy plain task leaked prerequisites: %+v", plainRow.Prerequisites)
	}
}
