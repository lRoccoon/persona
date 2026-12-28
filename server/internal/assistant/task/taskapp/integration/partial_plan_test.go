package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
)

func partialPlan(t *testing.T, database *db.DB) db.TaskPlanRow {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	row := db.TaskPlanRow{ID: "partial", Conversation: "conv1", State: "started", CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		Tasks: json.RawMessage(`[
			{"title":"Running","todo_id":"live","dispatch_action_key":"keep"},
			{"title":"Pending","permission_deferred":true,"reuse_todo":"external","todo_id":"external"},
			{"title":"Earlier","skipped":true},
			{"title":"Later","permission_deferred":true}
		]`)}
	if err := database.CreateTaskPlan(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	return row
}

func checkPartialPlan(t *testing.T, database *db.DB, pending, later bool) {
	t.Helper()
	row, err := database.TaskPlan(t.Context(), "partial")
	if err != nil {
		t.Fatal(err)
	}
	var tasks []struct {
		assistant.PlanTask
		Action string `json:"dispatch_action_key"`
	}
	if err := json.Unmarshal(row.Tasks, &tasks); err != nil {
		t.Fatal(err)
	}
	if row.State != "started" || len(tasks) != 4 || tasks[0].TodoID != "live" || tasks[0].Action != "keep" || tasks[0].Skipped ||
		tasks[1].TodoID != "external" || tasks[1].PermissionDeferred != pending || tasks[1].Skipped == pending ||
		!tasks[2].Skipped || tasks[3].PermissionDeferred != later || tasks[3].Skipped == later {
		t.Fatalf("unexpected plan %s: %s", row.State, row.Tasks)
	}
}

func TestPartialPlanDismissAndWithdraw(t *testing.T) {
	for _, method := range []string{"dismiss", "withdraw"} {
		t.Run(method, func(t *testing.T) {
			hub := newPermTestHub()
			svc, database := setupPermService(t, hub)
			before := partialPlan(t, database)
			if method == "dismiss" {
				for range 2 {
					permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/partial/dismiss", nil, "", http.StatusOK)
				}
			} else {
				args := map[string]any{"plan_id": "partial", "reason": "Already covered"}
				if _, err := runToolOn(t, svc, "server", "conv2", "task_plan_withdraw", args); err == nil {
					t.Fatal("another conversation withdrew the plan")
				}
				checkPartialPlan(t, database, true, true)
				out, err := runToolOn(t, svc, "server", "conv1", "task_plan_withdraw", args)
				if err != nil || !strings.Contains(out, "Pending") || !strings.Contains(out, "Later") || strings.Contains(out, "Running") || strings.Contains(out, "Earlier") {
					t.Fatalf("withdraw: %s, %v", out, err)
				}
			}
			// A resume reviewed before the dismissal must lose its version check.
			if moved, err := database.UpdateTaskPlanIfUnchanged(t.Context(), before.ID, before.State, before.State, before.Tasks, time.Now(), before.UpdatedAt); err != nil || moved {
				t.Fatalf("stale resume: moved=%v err=%v", moved, err)
			}
			checkPartialPlan(t, database, false, false)
			if rows, err := database.PendingTaskPlans(t.Context()); err != nil || len(rows) != 0 {
				t.Fatalf("pending: %v %v", rows, err)
			}
			h := hub.resumeFakeHub
			h.mu.Lock()
			defer h.mu.Unlock()
			if !slices.ContainsFunc(h.broadcasts, func(b assistant.Broadcast) bool {
				p, ok := planBroadcast(b)
				return ok && p.ID == "partial" && p.State == "started" && len(p.Tasks) == 4 && p.Tasks[1].Skipped
			}) {
				t.Fatal("missing updated plan broadcast")
			}
		})
	}
}

// Interleave another manager's admission after the read, before the versioned write.
type resumeDuringDismiss struct {
	*db.DB
	won bool
}

func (s *resumeDuringDismiss) UpdateTaskPlanIfUnchanged(ctx context.Context, id, from, to string, tasks json.RawMessage, at, prev time.Time) (bool, error) {
	if !s.won {
		var err error
		s.won, err = s.DB.UpdateTaskPlanIfUnchanged(ctx, id, from, to, json.RawMessage(`[{"todo_id":"live"},{"todo_id":"resumed"},{"skipped":true},{"permission_deferred":true}]`), prev.Add(time.Second), prev)
		if err != nil {
			return false, err
		}
	}
	return s.DB.UpdateTaskPlanIfUnchanged(ctx, id, from, to, tasks, at, prev)
}

func TestPartialPlanConcurrentResume(t *testing.T) {
	st := &resumeDuringDismiss{DB: openIsolatedManagerDB(t)}
	partialPlan(t, st.DB)
	svc := newService(assistant.Options{Hub: newPermTestHub(), Store: func() assistant.Store { return st }})
	t.Cleanup(svc.Close)
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/partial/dismiss", nil, "", http.StatusConflict)
	row, err := st.TaskPlan(t.Context(), "partial")
	if err != nil || !st.won || !strings.Contains(string(row.Tasks), "resumed") || !strings.Contains(string(row.Tasks), "permission_deferred") {
		t.Fatalf("lost concurrent admission: %v %v", row, err)
	}
}

// Save a running sibling's progress after the read, as its start does while the owner taps Don't start.
type progressDuringDismiss struct {
	*db.DB
	saved bool
}

func (s *progressDuringDismiss) UpdateTaskPlanIfUnchanged(ctx context.Context, id, from, to string, tasks json.RawMessage, at, prev time.Time) (bool, error) {
	if !s.saved {
		s.saved = true
		if _, _, err := s.EditStartedPlanTask(ctx, id, 0, func(raw json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(strings.Replace(string(raw), `"Running"`, `"Running","error":"progress"`, 1)), nil
		}); err != nil {
			return false, err
		}
	}
	return s.DB.UpdateTaskPlanIfUnchanged(ctx, id, from, to, tasks, at, prev)
}

func TestPartialPlanDismissDuringSiblingProgress(t *testing.T) {
	st := &progressDuringDismiss{DB: openIsolatedManagerDB(t)}
	partialPlan(t, st.DB)
	svc := newService(assistant.Options{Hub: newPermTestHub(), Store: func() assistant.Store { return st }})
	t.Cleanup(svc.Close)
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/partial/dismiss", nil, "", http.StatusOK)
	checkPartialPlan(t, st.DB, false, false)
	if row, err := st.TaskPlan(t.Context(), "partial"); err != nil || !st.saved || !strings.Contains(string(row.Tasks), "progress") {
		t.Fatalf("lost sibling progress: %v %v", row, err)
	}
}

func closeExternal(t *testing.T, database *db.DB, p db.TaskPlanRow) {
	t.Helper()
	if err := database.CreateTodo(t.Context(), db.TodoRow{ID: "external", Title: "Done elsewhere", Origin: p.Conversation, PlanID: "other", CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, DoneAt: &p.UpdatedAt}); err != nil {
		t.Fatal(err)
	}
}

func TestPartialPlanReconcileClosedTodo(t *testing.T) {
	svc, database := setupPermService(t, newPermTestHub())
	closeExternal(t, database, partialPlan(t, database))
	permHTTP(t, svc, http.MethodGet, "/api/v1/task-plans", nil, "", http.StatusOK)
	checkPartialPlan(t, database, false, true)
}

type partialFeed struct {
	Items []struct {
		Ref  string          `json:"ref"`
		Body json.RawMessage `json:"body"`
	} `json:"items"`
	Plans   map[string]assistant.TaskPlan `json:"plans"`
	Pending []string                      `json:"pending_plan_ids"`
}

// checkSettledFeed fails when one response both retires the card and carries the plan it retired as still pending.
func checkSettledFeed(t *testing.T, raw []byte, plan string, row int, cover string) {
	t.Helper()
	var feed partialFeed
	if err := json.Unmarshal(raw, &feed); err != nil {
		t.Fatal(err)
	}
	p, ok := feed.Plans[plan]
	if !ok || slices.Contains(feed.Pending, plan) || !slices.ContainsFunc(feed.Items, func(i struct {
		Ref  string          `json:"ref"`
		Body json.RawMessage `json:"body"`
	}) bool {
		return i.Ref == plan && !strings.Contains(string(i.Body), `"permission_deferred":true`)
	}) {
		t.Fatalf("stale feed: %s", raw)
	}
	got := p.Tasks[row]
	if p.State != "started" || got.PermissionDeferred || !got.Skipped || got.CoveredBy == nil || string(got.CoveredBy.TodoID) != cover || !got.CoveredBy.Auto {
		t.Fatalf("settled row in the feed: %+v", got)
	}
}

// The read that settles a plan must not answer with the plan as it was: clients apply the response after the broadcast.
func TestPartialPlanFeedCarriesSettledPlan(t *testing.T) {
	for name, query := range map[string]string{"full": "", "bounded": "?paginate=1", "tail": "?tail=50"} {
		t.Run(name, func(t *testing.T) {
			svc, database := setupPermService(t, newPermTestHub())
			p := partialPlan(t, database)
			only := json.RawMessage(`[{"title":"Running","todo_id":"live"},{"title":"Pending","permission_deferred":true,"reuse_todo":"external"}]`)
			if ok, err := database.UpdateTaskPlan(t.Context(), p.ID, p.State, p.State, only, p.UpdatedAt); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if err := database.AppendFeed(t.Context(), db.FeedRow{ID: "card", Conversation: p.Conversation, At: p.UpdatedAt, Kind: "plan", Ref: p.ID, Body: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
			closeExternal(t, database, p)
			path := "/api/v1/assistant/conversations/conv1/feed" + query
			raw := permHTTP(t, svc, http.MethodGet, path, nil, "", http.StatusOK)
			checkSettledFeed(t, raw, p.ID, 1, "external")
		})
	}
}

// Another read settles the plan between this read and its write. This response must follow the winner.
type settledDuringRead struct {
	*db.DB
	won bool
}

func (s *settledDuringRead) UpdateTaskPlanIfUnchanged(ctx context.Context, id, from, to string, tasks json.RawMessage, at, prev time.Time) (bool, error) {
	if !s.won {
		s.won = true
		if ok, err := s.DB.UpdateTaskPlanIfUnchanged(ctx, id, from, to, tasks, at, prev); err != nil || !ok {
			return false, err
		}
	}
	return s.DB.UpdateTaskPlanIfUnchanged(ctx, id, from, to, tasks, at, prev)
}

func TestPartialPlanConcurrentReads(t *testing.T) {
	st := &settledDuringRead{DB: openIsolatedManagerDB(t)}
	p := partialPlan(t, st.DB)
	closeExternal(t, st.DB, p)
	svc := newService(assistant.Options{Hub: newPermTestHub(), Store: func() assistant.Store { return st }})
	t.Cleanup(svc.Close)
	var list struct{ Plans []assistant.TaskPlan }
	raw := permHTTP(t, svc, http.MethodGet, "/api/v1/task-plans", nil, "", http.StatusOK)
	if err := json.Unmarshal(raw, &list); err != nil || !st.won || len(list.Plans) != 1 || list.Plans[0].Tasks[1].PermissionDeferred || !list.Plans[0].Tasks[3].PermissionDeferred {
		t.Fatalf("losing read answered with the old plan: %v %s", err, raw)
	}
}

// settleFails keeps the row from being saved, as a database that stopped taking writes does.
type settleFails struct{ *db.DB }

func (settleFails) UpdateTaskPlanIfUnchanged(context.Context, string, string, string, json.RawMessage, time.Time, time.Time) (bool, error) {
	return false, errors.New("read-only database")
}

func TestPartialPlanReconcileFailureKeepsCardAndLogs(t *testing.T) {
	st := settleFails{openIsolatedManagerDB(t)}
	closeExternal(t, st.DB, partialPlan(t, st.DB))
	var logged atomic.Bool
	svc := newService(assistant.Options{Hub: newPermTestHub(), Store: func() assistant.Store { return st }, Logf: func(format string, args ...any) {
		if line := fmt.Sprintf(format, args...); strings.Contains(line, "plan partial") && strings.Contains(line, "read-only database") {
			logged.Store(true)
		}
	}})
	t.Cleanup(svc.Close)
	raw := permHTTP(t, svc, http.MethodGet, "/api/v1/task-plans", nil, "", http.StatusOK)
	checkPartialPlan(t, st.DB, true, true)
	if !logged.Load() || !strings.Contains(string(raw), `"permission_deferred":true`) {
		t.Fatalf("logged=%v: %s", logged.Load(), raw)
	}
}

// Only a worker that took up the row's own work retires it. Everything ambiguous stays with the owner.
func TestPartialPlanReconcileLinkedAgent(t *testing.T) {
	for _, tc := range []struct {
		name, row                              string
		samePlan, unknown, early, reuse, close bool
		keep                                   bool
	}{
		{name: "working"},
		{name: "same plan", samePlan: true, keep: true},
		{name: "unknown session", unknown: true, keep: true},
		{name: "prior link", early: true, keep: true},
		{name: "continuation", row: `"continues":"external",`, keep: true},
		{name: "closed continuation", row: `"continues":"external",`, close: true, keep: true},
		{name: "leader's worker", row: `"parent":"leader",`, keep: true},
		{name: "closed leader's worker", row: `"parent":"leader",`, close: true, keep: true},
		{name: "parallel reuse", reuse: true, keep: true},
		{name: "closed with parallel reuse", reuse: true, close: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newPermTestHub()
			hub.hello.Todos = &w.TodosConfig{AllowMultiAgentReuse: &tc.reuse}
			svc, database := setupPermService(t, hub, &linkedSessions{Devices: devices.New(devices.Options{}), hub: hub})
			p := partialPlan(t, database)
			if _, _, err := database.EditStartedPlanTask(t.Context(), p.ID, 1, func(raw json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage("{" + tc.row + string(raw)[1:]), nil
			}); err != nil {
				t.Fatal(err)
			}
			if !tc.unknown {
				hub.setSessions("box", proto.Session{MachineID: "box", SessionID: "worker", State: proto.StateWorking, Status: proto.StatusWorking})
			}
			todo := db.TodoRow{ID: "external", Title: "Linked", Origin: p.Conversation, PlanID: "other", CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt}
			if tc.samePlan {
				todo.PlanID = p.ID
			}
			if tc.close {
				todo.DoneAt = &p.UpdatedAt
			}
			if err := database.CreateTodo(t.Context(), todo); err != nil {
				t.Fatal(err)
			}
			linked := p.UpdatedAt
			if tc.early {
				linked = p.CreatedAt
			}
			if !tc.close { // a closed to-do takes no new Agent
				if _, err := database.LinkTodoAgent(t.Context(), "external", "box", "worker", "Linked", "", "claude", "", linked); err != nil {
					t.Fatal(err)
				}
			}
			permHTTP(t, svc, http.MethodGet, "/api/v1/task-plans", nil, "", http.StatusOK)
			checkPartialPlan(t, database, tc.keep, true)
		})
	}
}

// reviewExt stands for the installed second-opinion extension, whose reviewed records the hub keeps.
type reviewExt struct{ waiverGitHubExt }

func (reviewExt) BuiltinInstallation(context.Context, string) (extmgr.Installation, error) {
	return extmgr.Installation{}, nil
}

func reviewPlan(t *testing.T, database *db.DB, plan string) {
	t.Helper()
	if err := database.PutSetting(t.Context(), "second_opinion.reviewed.v1", map[string]any{
		"plan:" + plan: map[string]any{"opinion_id": "opinion", "kind": "plan", "content_hash": "sha256:reviewed", "at": time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
}

func checkOutcomes(t *testing.T, database *db.DB, plan string, want ...string) {
	t.Helper()
	events, err := database.WorkEvents(t.Context(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		if e.Kind == "second_opinion_outcome" && e.Detail["plan_id"] == plan {
			got = append(got, e.Detail["action"].(string))
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("second-opinion outcomes %v, want %v", got, want)
	}
}

// A partial start postpones the review's outcome. Whatever settles the last deferred row owes it, once.
func TestPartialPlanSecondOpinionOutcome(t *testing.T) {
	for _, path := range []string{"dismiss", "withdraw", "reconcile"} {
		t.Run(path, func(t *testing.T) {
			svc, database := setupPermService(t, newPermTestHub())
			svc.SetExtensions(reviewExt{})
			p := partialPlan(t, database)
			reviewPlan(t, database, p.ID)
			settle := func() {
				switch path {
				case "dismiss":
					permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/partial/dismiss", nil, "", http.StatusOK)
				case "withdraw":
					_, _ = runToolOn(t, svc, "server", "conv1", "task_plan_withdraw", map[string]any{"plan_id": "partial", "reason": "Already covered"})
				default:
					permHTTP(t, svc, http.MethodGet, "/api/v1/task-plans", nil, "", http.StatusOK)
				}
			}
			if path == "reconcile" {
				closeExternal(t, database, p)
				settle()
				checkOutcomes(t, database, p.ID) // "Later" still waits for the owner
				if _, _, err := database.EditStartedPlanTask(t.Context(), p.ID, 3, func(raw json.RawMessage) (json.RawMessage, error) {
					return json.RawMessage(strings.Replace(string(raw), `"Later"`, `"Later","reuse_todo":"external"`, 1)), nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			settle()
			checkPartialPlan(t, database, false, false)
			checkOutcomes(t, database, p.ID, "edited")
			settle()
			checkOutcomes(t, database, p.ID, "edited")
		})
	}
}

// linkedSessions knows the sessions the fake hub has, as the fleet does; the hub answers everything else.
type linkedSessions struct {
	*devices.Devices
	hub *permTestHub
}

func (d *linkedSessions) Session(machine, id string) (proto.Session, bool) {
	d.hub.resumeFakeHub.mu.Lock()
	defer d.hub.resumeFakeHub.mu.Unlock()
	return sessionIn(d.hub.sessions[machine], true, id)
}

// startReady starts what plan's review says is ready, as the owner's tap does.
func startReady(t *testing.T, svc *assistant.Service, plan string, body map[string]any) {
	t.Helper()
	var review w.PlanPermissionReview
	if err := json.Unmarshal(permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+plan+"/permission-preview", body, "", http.StatusOK), &review); err != nil {
		t.Fatal(err)
	}
	body["permissions"], body["start_ready_only"] = review.Permissions, review.BlockedCount > 0
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+plan+"/permission-start", body, "", http.StatusOK)
}

// The whole sequence: a partial start leaves two rows, the first row's to-do starts elsewhere, the read that notices
// retires only that row, and the second row still waits for that to-do once the owner starts it.
func TestPartialPlanSequence(t *testing.T) {
	hub := newPermTestHub()
	svc, database := setupPermService(t, hub, &linkedSessions{Devices: devices.New(devices.Options{}), hub: hub})
	svc.SetExtensions(reviewExt{})
	ctx, now := t.Context(), time.Now().UTC().Truncate(time.Microsecond)
	made := now.Add(-time.Hour)
	if err := database.CreateTodo(ctx, db.TodoRow{ID: "todo_shared", Title: "Shared data", Origin: "conv1", CreatedAt: made, UpdatedAt: made}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.LinkTodoAgent(ctx, "todo_shared", "box", "elsewhere", "Shared data", "", "claude", "", now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	draft := createPlanID(t, svc, []map[string]any{
		{"title": "Trip", "prompt": "Plan a trip", "machine": "box", "launcher": "claude", "permission": proto.ModeBypass, "workspace": "scratch"},
		{"title": "Prices", "prompt": "Collect prices", "machine": "box", "launcher": "codex", "permission": proto.ModeBypass, "workspace": "scratch"},
		{"title": "Report", "prompt": "Write the report", "machine": "box", "launcher": "codex", "permission": proto.ModeBypass, "workspace": "scratch"},
	})
	id := savedEarlier(t, database, savedEarlier(t, database, draft, 1, proto.ModeDefault), 2, proto.ModeDefault)
	row, err := database.TaskPlan(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var tasks []map[string]any
	if err := json.Unmarshal(row.Tasks, &tasks); err != nil {
		t.Fatal(err)
	}
	tasks[1]["reuse_todo"], tasks[1]["reserved_todo_id"] = "todo_shared", "todo_shared"
	tasks[2]["after"] = []string{"todo_shared"}
	plan := db.TaskPlanRow{ID: "sequence", Conversation: "conv1", State: "open", CreatedAt: made, UpdatedAt: made}
	if plan.Tasks, err = json.Marshal(tasks); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateTaskPlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	if err := database.AppendFeed(ctx, db.FeedRow{ID: "card", Conversation: "conv1", At: now, Kind: "plan", Ref: plan.ID, Body: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	reviewPlan(t, database, plan.ID)
	feed := func(query string) []byte {
		t.Helper()
		return permHTTP(t, svc, http.MethodGet, "/api/v1/assistant/conversations/conv1/feed"+query, nil, "", http.StatusOK)
	}
	saved := func() []assistant.PlanTask {
		t.Helper()
		row, err := database.TaskPlan(ctx, plan.ID)
		if err != nil {
			t.Fatal(err)
		}
		var tasks []assistant.PlanTask
		if err := json.Unmarshal(row.Tasks, &tasks); err != nil {
			t.Fatal(err)
		}
		return tasks
	}

	startReady(t, svc, plan.ID, map[string]any{})
	waitWorkspaceCond(t, "the ready task's start", func() bool { return len(hub.startedList()) == 1 })
	if got := saved(); got[0].TodoID == "" || !got[1].PermissionDeferred || !got[2].PermissionDeferred {
		t.Fatalf("partial start: %+v", got)
	}
	feed("") // nothing is known about the linked session yet
	if got := saved(); !got[1].PermissionDeferred {
		t.Fatal("an unknown session retired the row")
	}
	trip := saved()[0].TodoID

	hub.setSessions("box", proto.Session{MachineID: "box", SessionID: "elsewhere", State: proto.StateWorking, Status: proto.StatusWorking})
	var settled partialFeed
	if err := json.Unmarshal(feed(""), &settled); err != nil {
		t.Fatal(err)
	}
	got := settled.Plans[plan.ID].Tasks
	if !slices.Contains(settled.Pending, plan.ID) || got[1].PermissionDeferred || got[1].CoveredBy == nil || !got[2].PermissionDeferred {
		t.Fatalf("feed after the to-do started elsewhere: %v deferred=%v/%v covered=%+v", settled.Pending, got[1].PermissionDeferred, got[2].PermissionDeferred, got[1].CoveredBy)
	}
	checkOutcomes(t, database, plan.ID)

	startReady(t, svc, plan.ID, map[string]any{"tasks": []map[string]any{{}, {}, {"permission": proto.ModeBypass}}})
	last := saved()
	if last[0].TodoID != trip || last[2].TodoID == "" || !slices.Equal(last[2].After, []string{"todo_shared"}) || last[2].Queue == nil {
		t.Fatalf("the report no longer waits for the shared to-do: todo=%s after=%v queue=%+v error=%s", last[2].TodoID, last[2].After, last[2].Queue, last[2].Error)
	}
	var final partialFeed
	if err := json.Unmarshal(feed("?tail=50"), &final); err != nil || slices.Contains(final.Pending, plan.ID) {
		t.Fatalf("settled plan still pending: %v %v", err, final.Pending)
	}
	if n := len(hub.startedList()); n != 1 {
		t.Fatalf("%d starts while the shared to-do still runs, want 1", n)
	}
	checkOutcomes(t, database, plan.ID, "edited")
}

// heldStartHub refuses every launch, but only once refuse is closed: until then the node has not answered. told closes
// when the clients have the refusal.
type heldStartHub struct {
	*permTestHub
	asked, refuse, told chan struct{}
	once                sync.Once
}

func (h *heldStartHub) Broadcast(ctx context.Context, b assistant.Broadcast) {
	h.permTestHub.Broadcast(ctx, b)
	if p, ok := planBroadcast(b); ok && p.Tasks[0].Error != "" {
		h.once.Do(func() { close(h.told) })
	}
}

func (h *heldStartHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method != w.DeviceSessionStart {
		return h.permTestHub.DeviceCall(ctx, p)
	}
	select {
	case h.asked <- struct{}{}:
	default:
	}
	select {
	case <-h.refuse:
		return nil, errors.New("launcher failed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func planBroadcast(b assistant.Broadcast) (assistant.TaskPlan, bool) {
	var e struct {
		Type string
		Plan assistant.TaskPlan
	}
	err := json.Unmarshal(b.Message, &e)
	return e.Plan, err == nil && e.Type == string(w.TaskPlanChanged)
}

// siblingAfterSettle has the node refuse the running sibling once a settlement is saved, and holds the settlement's
// review record until the clients have that refusal: the widest gap between the save and whatever still follows it.
type siblingAfterSettle struct {
	*db.DB
	hub            *heldStartHub
	settling, held atomic.Bool
}

func (s *siblingAfterSettle) UpdateTaskPlanIfUnchanged(ctx context.Context, id, from, to string, tasks json.RawMessage, at, prev time.Time) (bool, error) {
	ok, err := s.DB.UpdateTaskPlanIfUnchanged(ctx, id, from, to, tasks, at, prev)
	if ok && s.settling.CompareAndSwap(true, false) {
		close(s.hub.refuse)
	}
	return ok, err
}

func (s *siblingAfterSettle) PutSetting(ctx context.Context, key string, value any) error {
	if key == "second_opinion.reviewed.v1" && s.held.CompareAndSwap(false, true) {
		select {
		case <-s.hub.told:
		case <-time.After(20 * time.Second):
			return errors.New("the sibling's refusal never reached the clients")
		}
	}
	return s.DB.PutSetting(ctx, key, value)
}

// The dead end with everything moving at once: a partial start is still launching its ready task, the to-do of the
// deferred one closes elsewhere, and the card settles just as the launch fails. Clients replace the card with each
// broadcast, so no copy may take back what an earlier one showed.
func TestPartialPlanBroadcastsInWriteOrder(t *testing.T) {
	for _, path := range []string{"dismiss", "withdraw", "feed", "list"} {
		t.Run(path, func(t *testing.T) {
			ctx := t.Context()
			hub := &heldStartHub{permTestHub: newPermTestHub(), asked: make(chan struct{}, 1), refuse: make(chan struct{}), told: make(chan struct{})}
			st := &siblingAfterSettle{DB: openIsolatedManagerDB(t), hub: hub}
			if err := st.DB.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "conv1", "done_delay_ms": 1}); err != nil {
				t.Fatal(err)
			}
			made := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
			if err := st.CreateTodo(ctx, db.TodoRow{ID: "todo_shared", Title: "Shared data", Origin: "conv1", CreatedAt: made, UpdatedAt: made}); err != nil {
				t.Fatal(err)
			}
			svc := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
			t.Cleanup(svc.Close)
			svc.SetExtensions(reviewExt{})
			plan := savedEarlier(t, st.DB, createPlanID(t, svc, []map[string]any{
				{"title": "Trip", "prompt": "Plan a trip", "machine": "box", "launcher": "claude", "permission": proto.ModeBypass, "workspace": "scratch"},
				{"title": "Prices", "prompt": "Collect prices", "machine": "box", "launcher": "codex", "permission": proto.ModeBypass, "workspace": "scratch"},
			}), 1, proto.ModeDefault)
			if err := st.AppendFeed(ctx, db.FeedRow{ID: "card", Conversation: "conv1", At: made, Kind: "plan", Ref: plan, Body: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
			reviewPlan(t, st.DB, plan)
			startReady(t, svc, plan, map[string]any{})
			select {
			case <-hub.asked:
			case <-time.After(20 * time.Second):
				t.Fatal("the ready task was not launched")
			}
			if _, _, err := st.EditStartedPlanTask(ctx, plan, 1, func(raw json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`{"reuse_todo":"todo_shared",` + string(raw)[1:]), nil
			}); err != nil {
				t.Fatal(err)
			}
			permHTTP(t, svc, http.MethodPatch, "/api/v1/todos/todo_shared", map[string]any{"done": true}, "", http.StatusOK)
			checkOutcomes(t, st.DB, plan)

			st.settling.Store(true)
			var answer struct {
				Plan  assistant.TaskPlan
				Plans json.RawMessage
			}
			call := func(method, path string) {
				t.Helper()
				if err := json.Unmarshal(permHTTP(t, svc, method, path, nil, "", http.StatusOK), &answer); err != nil {
					t.Fatal(err)
				}
			}
			switch path {
			case "dismiss":
				call(http.MethodPost, "/api/v1/task-plans/"+plan+"/dismiss")
			case "withdraw":
				if out, err := runToolOn(t, svc, "server", "conv1", "task_plan_withdraw", map[string]any{"plan_id": plan, "reason": "Already covered"}); err != nil {
					t.Fatal(out, err)
				}
			case "feed":
				call(http.MethodGet, "/api/v1/assistant/conversations/conv1/feed")
				var plans map[string]assistant.TaskPlan
				if err := json.Unmarshal(answer.Plans, &plans); err != nil {
					t.Fatal(err)
				}
				answer.Plan = plans[plan]
			case "list": // a settled plan leaves the pending list, so there is no copy to be stale
				if call(http.MethodGet, "/api/v1/task-plans"); strings.Contains(string(answer.Plans), plan) {
					t.Fatalf("settled plan still listed: %s", answer.Plans)
				}
			}
			// Clients apply the response over the broadcasts they already have.
			if path == "dismiss" || path == "feed" {
				if got := answer.Plan.Tasks; len(got) != 2 || got[0].Error == "" || !got[1].Skipped {
					t.Fatalf("the response is older than the broadcasts before it: %+v", got)
				}
			}

			if !st.held.Load() {
				t.Fatal("the settlement never reached its review record")
			}
			hub.resumeFakeHub.mu.Lock()
			sent := slices.Clone(hub.broadcasts)
			hub.resumeFakeHub.mu.Unlock()
			settled, failed := false, false
			for i, b := range sent {
				p, ok := planBroadcast(b)
				if !ok || p.ID != plan {
					continue
				}
				trip, prices := p.Tasks[0], p.Tasks[1]
				if settled && !prices.Skipped || failed && trip.Error == "" {
					t.Fatalf("broadcast %d takes back a newer one: settled %v then %v, failed %v then %q", i, settled, prices.Skipped, failed, trip.Error)
				}
				settled, failed = prices.Skipped, trip.Error != ""
			}
			if !settled || !failed {
				t.Fatalf("the clients' last card: settled=%v failed=%v", settled, failed)
			}
			checkOutcomes(t, st.DB, plan, "edited")
		})
	}
}
