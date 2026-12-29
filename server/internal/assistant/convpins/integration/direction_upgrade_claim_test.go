package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type directionTreeResp struct {
	Directions []struct {
		ID        string `json:"id"`
		Secretary bool   `json:"secretary"`
		Running   bool   `json:"running"`
		Tasks     []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"tasks"`
	} `json:"directions"`
	Conversations []struct {
		ID    string `json:"id"`
		Tasks []struct {
			ID string `json:"id"`
		} `json:"tasks"`
	} `json:"conversations"`
}

func doJSON(t *testing.T, svc http.Handler, method, path, body string, wantCode int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != wantCode {
		t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, rec.Code, wantCode, rec.Body.String())
	}
	return rec
}

func readTree(t *testing.T, svc http.Handler) directionTreeResp {
	t.Helper()
	rec := doJSON(t, svc, http.MethodGet, "/api/v1/assistant/directions/tree?conversation_homes=1", "", http.StatusOK)
	var out directionTreeResp
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode direction tree: %v body=%s", err, rec.Body.String())
	}
	return out
}

func todoDirInStore(t *testing.T, st *memTodoStore, id string) (string, bool) {
	t.Helper()
	row, err := st.GetTodo(t.Context(), id)
	if err != nil {
		t.Fatalf("GetTodo(%s): %v", id, err)
	}
	return row.DirectionID, row.DirectionStored
}

func workingAgent(id string) proto.Session {
	s := codingAgent(id, proto.StatusWorking)
	s.State = proto.StateWorking
	return s
}

func TestMakeDirectionClaimsExistingOpenTasksAndShowsRunningInTree(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{"dir-a", "dir-b"})
	now := time.Now().UTC().Truncate(time.Second)
	closedAt := now.Add(-time.Hour)
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "by": "user", "at": now.Add(-time.Hour), "name": "Dir A"},
		"dir-b": map[string]any{"machine_id": "mac", "by": "user", "at": now.Add(-time.Hour), "name": "Dir B"},
	})

	// Seed pre-upgrade tasks opened by ordinary conversation side-0001 (direction_id="" with direction_stored=true).
	rows := []db.TodoRow{
		{ID: "todo_side_sup", Title: "Side working task", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_side_child", Title: "Side child step", PartOf: "todo_side_sup", Origin: "main-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_side_unsup", Title: "Side planned follow-up", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_side_leader", Title: "Side task leader", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_side_worker", Title: "Side worker under leader", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_other_dir", Title: "Explicit other direction", Origin: "side-0001", DirectionID: "dir-b", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_main_sup", Title: "Main supervised from side", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_closed", Title: "Closed side task", Origin: "side-0001", DirectionID: "", DirectionStored: true, DoneAt: &closedAt, CreatedAt: closedAt, UpdatedAt: closedAt},
	}
	for _, row := range rows {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, sup := range []db.TodoSupervisionRow{
		{TodoID: "todo_side_sup", Supervisor: "side-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "todo_side_leader", Supervisor: "side-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "todo_side_worker", Supervisor: "mac/tldr-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "todo_main_sup", Supervisor: "main-0001", SupervisorSource: "explicit", State: "working", UpdatedAt: now},
	} {
		if err := st.PutTodoSupervision(ctx, sup); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_side_sup", "mac", "sidew-001", "Side worker", "/repo", "claude", "", "", "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_side_leader", "mac", "tldr-0001", "Leader", "/repo", "claude", "", "leader", "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_side_worker", "mac", "twrk-0001", "Worker", "/repo", "claude", "", "worker", "todo_side_leader", now); err != nil {
		t.Fatal(err)
	}

	svc, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"), idleAssistant("side-0001"),
		workingAgent("sidew-001"), workingAgent("tldr-0001"), workingAgent("twrk-0001"),
	)

	// Promote side-0001 to a direction through the real HTTP endpoint.
	doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/side-0001/make", `{"title":"Side Direction"}`, http.StatusOK)

	for _, id := range []string{"todo_side_sup", "todo_side_child", "todo_side_unsup", "todo_side_leader", "todo_side_worker"} {
		dir, stored := todoDirInStore(t, st, id)
		if dir != "side-0001" || !stored {
			t.Fatalf("%s direction = (%q, stored=%v), want (side-0001, true)", id, dir, stored)
		}
	}
	if dir, _ := todoDirInStore(t, st, "todo_other_dir"); dir != "dir-b" {
		t.Fatalf("other-direction task changed: %q", dir)
	}
	if dir, _ := todoDirInStore(t, st, "todo_main_sup"); dir != "" {
		t.Fatalf("main-supervised task should not be claimed: %q", dir)
	}
	if dir, _ := todoDirInStore(t, st, "todo_closed"); dir != "" {
		t.Fatalf("closed task should not be claimed: %q", dir)
	}

	tree := readTree(t, svc)
	var sideRunning bool
	var sideIDs, secIDs []string
	foundSide := false
	for _, d := range tree.Directions {
		if d.ID == "side-0001" {
			foundSide = true
			sideRunning = d.Running
			for _, tk := range d.Tasks {
				sideIDs = append(sideIDs, tk.ID)
			}
		}
		if d.Secretary {
			for _, tk := range d.Tasks {
				secIDs = append(secIDs, tk.ID)
			}
		}
	}
	if !foundSide || !sideRunning {
		t.Fatalf("side-0001 node found=%v running=%v tasks=%v", foundSide, sideRunning, sideIDs)
	}
	for _, want := range []string{"todo_side_sup", "todo_side_child", "todo_side_unsup", "todo_side_leader"} {
		if !slices.Contains(sideIDs, want) {
			t.Fatalf("side-0001 tree tasks = %v, missing %s", sideIDs, want)
		}
	}
	if !slices.Contains(secIDs, "todo_main_sup") {
		t.Fatalf("main-supervised task missing from secretary: %v", secIDs)
	}
	if slices.Contains(secIDs, "todo_side_sup") {
		t.Fatalf("claimed task leaked into secretary: %v", secIDs)
	}

	// Explicit manual clear after promotion stays cleared even when /make is invoked again on the active direction.
	doJSON(t, svc, http.MethodPatch, "/api/v1/todos/todo_side_sup", `{"direction_id":""}`, http.StatusOK)
	doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/side-0001/make", `{"title":"Side Direction"}`, http.StatusOK)
	if dir, _ := todoDirInStore(t, st, "todo_side_sup"); dir != "" {
		t.Fatalf("explicitly cleared direction_id was overwritten by idempotent /make: %q", dir)
	}
}

func TestReopenEndedDirectionDoesNotReclaimHandedBackOrClearedTasks(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{"dir-a", "dir-b"})
	now := time.Now().UTC().Truncate(time.Second)
	beforeEnd := now.Add(-10 * time.Minute)
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "by": "user", "at": beforeEnd.Add(-time.Hour), "name": "Dir A"},
		"dir-b": map[string]any{"machine_id": "mac", "by": "user", "at": beforeEnd.Add(-time.Hour), "name": "Dir B"},
	})
	for _, row := range []db.TodoRow{
		{ID: "todo_sup_before", Title: "Supervised before end", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: beforeEnd, UpdatedAt: beforeEnd},
		{ID: "todo_unsup_before", Title: "Unsupervised before end", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: beforeEnd, UpdatedAt: beforeEnd},
	} {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_sup_before", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: beforeEnd,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_sup_before", "mac", "agent-a", "Worker", "/repo", "claude", "", "", "", beforeEnd); err != nil {
		t.Fatal(err)
	}

	svc, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"),
		workingAgent("agent-a"),
	)

	// End dir-a: supervised task transfers to main, unsupervised task loses its direction_id label.
	doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/dir-a/end", "", http.StatusOK)

	if dir, _ := todoDirInStore(t, st, "todo_sup_before"); dir != "" {
		t.Fatalf("ended supervised task kept direction_id %q", dir)
	}
	st.tmu.Lock()
	supAfterEnd := st.sups["todo_sup_before"].Supervisor
	st.tmu.Unlock()
	if supAfterEnd != "main-0001" {
		t.Fatalf("ended supervised task supervisor = %q, want main-0001", supAfterEnd)
	}
	if dir, _ := todoDirInStore(t, st, "todo_unsup_before"); dir != "" {
		t.Fatalf("ended unsupervised task kept direction_id %q", dir)
	}

	// Seed a new task opened in dir-a after it became an ordinary conversation (CreatedAt > EndedAt).
	var dirs map[string]map[string]any
	if _, err := st.Setting(ctx, settings.DirectionsKey, &dirs); err != nil {
		t.Fatal(err)
	}
	afterEndAt := now.Add(2 * time.Second)
	if rec := dirs["dir-a"]; rec != nil {
		rec["ended_at"] = now
		g.Put(t, st, settings.DirectionsKey, dirs)
	}
	const afterEndID = "todo_unsup_after_end"
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: afterEndID, Title: "Unsupervised after end", Origin: "dir-a",
		DirectionID: "", DirectionStored: true, CreatedAt: afterEndAt, UpdatedAt: afterEndAt,
	}); err != nil {
		t.Fatal(err)
	}
	// Restart service so both directions and todos load the post-end state cleanly before reopening.
	svc2, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"),
		workingAgent("agent-a"),
	)
	doJSON(t, svc2, http.MethodPost, "/api/v1/assistant/directions/dir-a/make", `{"title":"Reopened"}`, http.StatusOK)

	if dir, _ := todoDirInStore(t, st, "todo_sup_before"); dir != "" {
		t.Fatalf("reopening reclaimed handed-back supervised task: dir=%q", dir)
	}
	st.tmu.Lock()
	supAfterReopen := st.sups["todo_sup_before"].Supervisor
	st.tmu.Unlock()
	if supAfterReopen != "main-0001" {
		t.Fatalf("reopening stole supervisor from main: %q", supAfterReopen)
	}
	if dir, _ := todoDirInStore(t, st, "todo_unsup_before"); dir != "" {
		t.Fatalf("reopening reclaimed pre-end cleared unsupervised task: dir=%q", dir)
	}
	if dir, _ := todoDirInStore(t, st, afterEndID); dir != "dir-a" {
		t.Fatalf("reopening did not claim new post-end task: dir=%q", dir)
	}

	// Simulate a hub restart after reopening: startup BackfillPromotedDirectionTodos must read the persisted
	// last_ended_at fence and keep the pre-end cleared unsupervised task unassigned, even though its CreatedAt and
	// UpdatedAt (set when end cleared its label) are both earlier than the reopened direction's At.
	var reopenedDirs map[string]map[string]any
	if _, err := st.Setting(ctx, settings.DirectionsKey, &reopenedDirs); err != nil {
		t.Fatal(err)
	}
	if reopenedDirs["dir-a"]["last_ended_at"] == nil {
		t.Fatalf("reopened direction did not persist last_ended_at: %+v", reopenedDirs["dir-a"])
	}
	reopenedDirs["dir-a"]["at"] = afterEndAt.Add(time.Minute)
	g.Put(t, st, settings.DirectionsKey, reopenedDirs)

	// Seed a post-end task created before the reopened At that was somehow left unassigned (stranded): startup backfill
	// should claim it while still fencing out todo_unsup_before (created before last_ended_at).
	const strandedPostEndID = "todo_unsup_after_end_stranded"
	strandedAt := afterEndAt.Add(10 * time.Second)
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: strandedPostEndID, Title: "Stranded post-end unsupervised", Origin: "dir-a",
		DirectionID: "", DirectionStored: true, CreatedAt: strandedAt, UpdatedAt: strandedAt,
	}); err != nil {
		t.Fatal(err)
	}

	svc3, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"),
		workingAgent("agent-a"),
	)
	doJSON(t, svc3, http.MethodGet, "/api/v1/todos", "", http.StatusOK)

	if dir, _ := todoDirInStore(t, st, "todo_unsup_before"); dir != "" {
		t.Fatalf("startup backfill after reopen reclaimed pre-end cleared unsupervised task: dir=%q", dir)
	}
	if dir, _ := todoDirInStore(t, st, "todo_sup_before"); dir != "" {
		t.Fatalf("startup backfill after reopen reclaimed handed-back supervised task: dir=%q", dir)
	}
	if dir, _ := todoDirInStore(t, st, strandedPostEndID); dir != "dir-a" {
		t.Fatalf("startup backfill after reopen missed eligible post-end task: dir=%q", dir)
	}
}

func TestBackfillPromotedDirectionTodosOnLoadReconcilesStrandedButPreservesExplicitClear(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	now := time.Now().UTC().Truncate(time.Second)
	promotedAt := now.Add(-10 * time.Minute)
	beforePromo := promotedAt.Add(-20 * time.Minute)
	afterPromo := promotedAt.Add(5 * time.Minute)

	seedProfileRaw(t, st, "main-0001", []string{"dir-a"})
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "by": "user", "at": promotedAt, "name": "Stranded Direction"},
	})
	for _, row := range []db.TodoRow{
		{ID: "todo_stranded", Title: "Stranded pre-upgrade task", Origin: "dir-a", DirectionID: "", DirectionStored: true, CreatedAt: beforePromo, UpdatedAt: beforePromo},
		{ID: "todo_cleared_after", Title: "Cleared after promotion", Origin: "dir-a", DirectionID: "", DirectionStored: true, CreatedAt: beforePromo, UpdatedAt: afterPromo},
		{ID: "todo_post_promo_nodir", Title: "Directionless post-promotion", Origin: "dir-a", DirectionID: "", DirectionStored: true, CreatedAt: afterPromo, UpdatedAt: afterPromo},
	} {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, sup := range []db.TodoSupervisionRow{
		{TodoID: "todo_stranded", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: beforePromo},
		{TodoID: "todo_cleared_after", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: afterPromo},
		{TodoID: "todo_post_promo_nodir", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: afterPromo},
	} {
		if err := st.PutTodoSupervision(ctx, sup); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_stranded", "mac", "agent-stranded", "Worker", "/repo", "claude", "", "", "", beforePromo); err != nil {
		t.Fatal(err)
	}

	svc, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("dir-a"),
		workingAgent("agent-stranded"),
	)

	// Trigger to-do load via GET /api/v1/todos and check both persisted direction_id and effective_direction_id.
	rec := doJSON(t, svc, http.MethodGet, "/api/v1/todos", "", http.StatusOK)
	var listed struct {
		Todos []struct {
			ID                   string `json:"id"`
			EffectiveDirectionID string `json:"effective_direction_id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	eff := map[string]string{}
	for _, td := range listed.Todos {
		eff[td.ID] = td.EffectiveDirectionID
	}

	if dir, _ := todoDirInStore(t, st, "todo_stranded"); dir != "dir-a" || eff["todo_stranded"] != "dir-a" {
		t.Fatalf("stranded task = (stored=%q, effective=%q), want dir-a", dir, eff["todo_stranded"])
	}
	if dir, _ := todoDirInStore(t, st, "todo_cleared_after"); dir != "" || eff["todo_cleared_after"] != "" {
		t.Fatalf("task explicitly cleared after promotion leaked: stored=%q effective=%q", dir, eff["todo_cleared_after"])
	}
	if dir, _ := todoDirInStore(t, st, "todo_post_promo_nodir"); dir != "" || eff["todo_post_promo_nodir"] != "" {
		t.Fatalf("post-promotion directionless task leaked: stored=%q effective=%q", dir, eff["todo_post_promo_nodir"])
	}

	tree := readTree(t, svc)
	var dirATasks []string
	var dirARunning bool
	for _, d := range tree.Directions {
		if d.ID == "dir-a" {
			dirARunning = d.Running
			for _, tk := range d.Tasks {
				dirATasks = append(dirATasks, tk.ID)
			}
		}
	}
	if !dirARunning || !slices.Equal(dirATasks, []string{"todo_stranded"}) {
		t.Fatalf("dir-a tree after startup backfill: running=%v tasks=%v", dirARunning, dirATasks)
	}
}

func TestApprovedLeadersChangeClaimsExistingOpenTasks(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{})
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: "todo_before_leaders", Title: "Side task before leadersChange", Origin: "side-0001",
		DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_before_leaders", Supervisor: "side-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_before_leaders", "mac", "sidew-201", "Worker", "/repo", "claude", "", "", "", now); err != nil {
		t.Fatal(err)
	}

	host := &node{Node: g.Inventory("mac")}
	host.Rows = []proto.Session{
		idleAssistant("main-0001"), idleAssistant("side-0001"),
		workingAgent("sidew-201"),
	}
	svc := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return st },
		Hub:     host,
		Devices: host.Fleet(),
		Modules: []modapi.Module{},
	})

	raw, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.leaders", "value": []string{"side-0001"}})
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc.Tool(ctx, assistant.ToolCall{
			MachineID: "mac", SessionID: "main-0001", Name: "persona_settings", Arguments: raw,
		})
	}()

	var card proto.Interaction
	select {
	case card = <-host.Cards:
	case res := <-done:
		t.Fatalf("persona_settings returned without approval card: %+v", res)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for assistant.leaders approval card")
	}
	allow := true
	answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
	if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
		t.Fatal(err)
	}
	res := <-done
	if res.IsError {
		t.Fatalf("persona_settings set leaders failed: %+v", res)
	}

	if dir, _ := todoDirInStore(t, st, "todo_before_leaders"); dir != "side-0001" {
		t.Fatalf("leadersChange did not claim task: direction_id=%q", dir)
	}
	tree := readTree(t, svc)
	var sideTasks []string
	var sideRunning bool
	for _, d := range tree.Directions {
		if d.ID == "side-0001" {
			sideRunning = d.Running
			for _, tk := range d.Tasks {
				sideTasks = append(sideTasks, tk.ID)
			}
		}
	}
	if !sideRunning || !slices.Contains(sideTasks, "todo_before_leaders") {
		t.Fatalf("direction tree after leadersChange: running=%v tasks=%v", sideRunning, sideTasks)
	}
}

func TestClaimPromotedDirectionRevalidatesConcurrentTransferToMain(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{})
	now := time.Now().UTC().Truncate(time.Second)

	// Two open tasks supervised by side-0001 before promotion (sorted order: todo_01_first, todo_02_raced).
	for _, row := range []db.TodoRow{
		{ID: "todo_01_first", Title: "First side task", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_02_raced", Title: "Concurrently transferred task", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_03_raced_child", Title: "Child of transferred task", PartOf: "todo_02_raced", Origin: "main-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
	} {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, sup := range []db.TodoSupervisionRow{
		{TodoID: "todo_01_first", Supervisor: "side-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "todo_02_raced", Supervisor: "side-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now},
	} {
		if err := st.PutTodoSupervision(ctx, sup); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_01_first", "mac", "sidew-301", "First", "/repo", "claude", "", "", "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_02_raced", "mac", "sidew-302", "Raced", "/repo", "claude", "", "", "", now); err != nil {
		t.Fatal(err)
	}

	svc, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("side-0001"),
		workingAgent("sidew-301"), workingAgent("sidew-302"),
	)

	// Warm to-dos before hooking EditTodo.
	doJSON(t, svc, http.MethodGet, "/api/v1/todos", "", http.StatusOK)

	// After todo_01_first's EditTodo commits (inside ClaimPromotedDirectionTodos's loop, after the candidate snapshot
	// already captured todo_02_raced and todo_03_raced_child), deterministically force a concurrent agent_transfer of
	// todo_02_raced to main-0001 to complete before todo_02_raced's claim write runs.
	//
	// Ordering trick: todo_01_first's EditTodo releases todos.writing when it finishes; then the next loop iteration
	// calls editTodoChecked -> isLeader -> Setting("assistant.profile") (before re-checking under todos.writing) or
	// triggers a goroutine waiting on transferReady. By spawning agent_transfer in afterEdit and waiting for it inside
	// the next non-transfer Setting read or asserting no EditTodo ever sets direction_id="side-0001" on todo_02_raced
	// after transfer completes, we verify both that revalidation intercepts the stale candidate and that no
	// contradictory (supervisor=main-0001, direction_id=side-0001) state can persist.
	transferDone := make(chan proto.ToolResult, 1)
	var racedEditedAfterTransfer bool
	var transferCommitted bool
	st.tmu.Lock()
	st.afterEdit = func(id string, e db.TodoEdit) {
		if id == "todo_01_first" && e.DirectionID != nil && *e.DirectionID == "side-0001" {
			raw, _ := json.Marshal(map[string]any{
				"machine": "mac", "session_id": "sidew-302", "supervisor": "main-0001",
			})
			go func() {
				res := svc.Tool(ctx, assistant.ToolCall{
					MachineID: "mac", SessionID: "main-0001", Name: "agent_transfer", Arguments: raw,
				})
				st.tmu.Lock()
				transferCommitted = true
				st.tmu.Unlock()
				transferDone <- res
			}()
			return
		}
		if (id == "todo_02_raced" || id == "todo_03_raced_child") && e.DirectionID != nil && *e.DirectionID == "side-0001" {
			st.tmu.Lock()
			if transferCommitted {
				racedEditedAfterTransfer = true
			}
			st.tmu.Unlock()
		}
	}
	st.tmu.Unlock()

	doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/side-0001/make", `{"title":"Side Direction"}`, http.StatusOK)
	res := <-transferDone
	if res.IsError {
		t.Fatalf("concurrent agent_transfer failed: %+v", res)
	}
	st.tmu.Lock()
	staleWrite := racedEditedAfterTransfer
	racedSup := st.sups["todo_02_raced"].Supervisor
	st.tmu.Unlock()
	if staleWrite {
		t.Fatal("stale direction_id write executed after concurrent transfer to main")
	}
	if dir, _ := todoDirInStore(t, st, "todo_01_first"); dir != "side-0001" {
		t.Fatalf("todo_01_first direction = %q, want side-0001", dir)
	}
	racedDir, _ := todoDirInStore(t, st, "todo_02_raced")
	if racedSup != "main-0001" || racedDir != "" {
		t.Fatalf("raced task ended in contradictory state: supervisor=%q direction_id=%q, want (main-0001, \"\")", racedSup, racedDir)
	}
}

func TestMakeDirectionAttachesSupervisionToClaimedUnsupervisedAgentTask(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{"dir-a"})
	now := time.Now().UTC().Truncate(time.Second)
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "by": "user", "at": now.Add(-time.Hour), "name": "Dir A"},
	})

	// Seed an open unsupervised quiet task with an idle finished linked worker, plus a plain unsupervised checklist
	// to-do with no linked agent.
	for _, row := range []db.TodoRow{
		{ID: "todo_unsup_agent", Title: "Finished quiet worker", Origin: "side-0001", Quiet: true, DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_unsup_plain", Title: "Plain checklist item", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
	} {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_unsup_agent", "mac", "done-worker", "Worker", "/repo", "claude", "", "", "", now); err != nil {
		t.Fatal(err)
	}

	idleWorker := codingAgent("done-worker", proto.StatusIdle)
	idleWorker.State = proto.StateIdle
	svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("side-0001"), idleWorker)

	doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/side-0001/make", `{"title":"Promoted Side"}`, http.StatusOK)

	if dir, _ := todoDirInStore(t, st, "todo_unsup_agent"); dir != "side-0001" {
		t.Fatalf("todo_unsup_agent direction = %q, want side-0001", dir)
	}
	if dir, _ := todoDirInStore(t, st, "todo_unsup_plain"); dir != "side-0001" {
		t.Fatalf("todo_unsup_plain direction = %q, want side-0001", dir)
	}

	st.tmu.Lock()
	agentSup, hasAgentSup := st.sups["todo_unsup_agent"]
	_, hasPlainSup := st.sups["todo_unsup_plain"]
	st.tmu.Unlock()
	if !hasAgentSup || agentSup.Supervisor != "side-0001" || agentSup.SupervisorSource != "plan" {
		t.Fatalf("claimed unsupervised agent task supervision = (ok=%v, %+v), want supervisor=side-0001 source=plan", hasAgentSup, agentSup)
	}
	if hasPlainSup {
		t.Fatal("claimed plain checklist to-do without active agents should stay unsupervised")
	}

	// Verify startup backfill also attaches supervision to a stranded unsupervised agent task for an active direction
	// (created strictly before dir-a's promotion timestamp).
	strandedAt := now.Add(-2 * time.Hour)
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: "todo_stranded_agent", Title: "Stranded worker before promotion", Origin: "dir-a", Quiet: true,
		DirectionID: "", DirectionStored: true, CreatedAt: strandedAt, UpdatedAt: strandedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_stranded_agent", "mac", "done-worker-2", "Worker 2", "/repo", "claude", "", "", "", strandedAt); err != nil {
		t.Fatal(err)
	}
	idleWorker2 := codingAgent("done-worker-2", proto.StatusIdle)
	idleWorker2.State = proto.StateIdle
	svc2, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("side-0001"), idleWorker, idleWorker2)
	doJSON(t, svc2, http.MethodGet, "/api/v1/todos", "", http.StatusOK)

	if dir, _ := todoDirInStore(t, st, "todo_stranded_agent"); dir != "dir-a" {
		t.Fatalf("backfilled todo_stranded_agent direction = %q, want dir-a", dir)
	}
	st.tmu.Lock()
	strandedSup, hasStrandedSup := st.sups["todo_stranded_agent"]
	st.tmu.Unlock()
	if !hasStrandedSup || strandedSup.Supervisor != "dir-a" || strandedSup.SupervisorSource != "plan" {
		t.Fatalf("backfilled unsupervised agent task supervision = (ok=%v, %+v), want supervisor=dir-a source=plan", hasStrandedSup, strandedSup)
	}
}

func TestMakeDirectionClaimAttachmentPreservesConcurrentExplicitTransfer(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{})
	now := time.Now().UTC().Truncate(time.Second)

	// Open unsupervised agent task eligible for claim and post-claim supervision attachment.
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: "todo_raced_claim", Title: "Unsupervised worker raced by transfer", Origin: "side-0001", Quiet: true,
		DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_raced_claim", "mac", "race-worker", "Worker", "/repo", "claude", "", "", "", now); err != nil {
		t.Fatal(err)
	}

	svc, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("side-0001"),
		workingAgent("race-worker"),
	)
	// Warm to-dos before hooking Setting reads.
	doJSON(t, svc, http.MethodGet, "/api/v1/todos", "", http.StatusOK)

	// Right after ClaimPromotedDirectionTodos commits direction_id="side-0001" for todo_raced_claim and enters
	// SuperviseClaimedDirectionTasks, inspect() reads todoNow (Supervision == nil) and calls reporterOf(), which reads
	// assistant.task_reporters. Intercept that exact Setting read right before superviseTodoGuarded executes and
	// run an explicit agent_transfer to main-0001 synchronously.
	//
	// Because superviseTodoGuarded serializes with routingMu and checks t.Supervision == nil inside the write lock,
	// it must leave the explicit transfer to main-0001 and cleared direction_id="" completely intact.
	var claimCommitted bool
	var transferRan bool
	var transferRes proto.ToolResult
	st.tmu.Lock()
	st.afterEdit = func(id string, e db.TodoEdit) {
		if id == "todo_raced_claim" && e.DirectionID != nil && *e.DirectionID == "side-0001" {
			st.tmu.Lock()
			claimCommitted = true
			st.tmu.Unlock()
		}
	}
	st.onSetting = func(key string) error {
		if key != "assistant.task_reporters" {
			return nil
		}
		st.tmu.Lock()
		shouldRun := claimCommitted && !transferRan
		if shouldRun {
			transferRan = true
		}
		st.tmu.Unlock()
		if !shouldRun {
			return nil
		}
		raw, _ := json.Marshal(map[string]any{
			"machine": "mac", "session_id": "race-worker", "supervisor": "main-0001",
		})
		transferRes = svc.Tool(ctx, assistant.ToolCall{
			MachineID: "mac", SessionID: "main-0001", Name: "agent_transfer", Arguments: raw,
		})
		return nil
	}
	st.tmu.Unlock()

	doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/side-0001/make", `{"title":"Promoted Side"}`, http.StatusOK)

	if !transferRan {
		t.Fatal("expected concurrent agent_transfer hook to fire between inspect and superviseTodoGuarded")
	}
	if transferRes.IsError {
		t.Fatalf("concurrent agent_transfer failed: %+v", transferRes)
	}
	st.tmu.Lock()
	gotSup, hasSup := st.sups["todo_raced_claim"]
	st.tmu.Unlock()
	gotDir, _ := todoDirInStore(t, st, "todo_raced_claim")
	if !hasSup || gotSup.Supervisor != "main-0001" || gotSup.SupervisorSource != "explicit" || gotDir != "" {
		t.Fatalf("claim attachment clobbered concurrent transfer: hasSup=%v sup=%+v dir=%q, want supervisor=main-0001 source=explicit dir=\"\"",
			hasSup, gotSup, gotDir)
	}
}

func TestConcurrentTodoCreateAndMakeDirectionClaimsInFlightTask(t *testing.T) {
	ctx := t.Context()
	for iter := range 5 {
		st := newMemTodoStore()
		seedProfileRaw(t, st, "main-0001", []string{})

		svc, _ := newHandoffService(t, st,
			idleAssistant("main-0001"), idleAssistant("side-0001"),
		)
		// Warm to-dos before hooking store writes.
		doJSON(t, svc, http.MethodGet, "/api/v1/todos", "", http.StatusOK)

		inCreate := make(chan db.TodoRow, 1)
		directionsSaved := make(chan struct{})
		var closeSaved sync.Once
		var releaseOnce sync.Once
		releaseCreate := make(chan struct{})

		st.tmu.Lock()
		st.beforeCreate = func(row db.TodoRow) {
			inCreate <- row
			<-releaseCreate
		}
		st.afterPutSetting = func(key string) {
			if key == settings.DirectionsKey {
				closeSaved.Do(func() { close(directionsSaved) })
			}
		}
		st.tmu.Unlock()

		title := fmt.Sprintf("Concurrent direction task %d", iter)
		rawCreate, _ := json.Marshal(map[string]any{
			"title":           title,
			"conversation_id": "side-0001",
		})
		createDone := make(chan proto.ToolResult, 1)
		go func() {
			createDone <- svc.Tool(ctx, assistant.ToolCall{
				MachineID: "mac", SessionID: "side-0001", Name: "todo_create", Arguments: rawCreate,
			})
		}()

		var row db.TodoRow
		select {
		case row = <-inCreate:
		case <-time.After(5 * time.Second):
			t.Fatalf("iter %d: timed out waiting for in-flight CreateTodo", iter)
		}
		if row.DirectionID != "" || !row.DirectionStored {
			releaseOnce.Do(func() { close(releaseCreate) })
			t.Fatalf("iter %d: expected pre-promotion CreateTodo row to have unassigned direction, got (%q, stored=%v)", iter, row.DirectionID, row.DirectionStored)
		}

		makeDone := make(chan struct{})
		go func() {
			defer close(makeDone)
			doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/side-0001/make", `{"title":"Promoted Side"}`, http.StatusOK)
		}()

		select {
		case <-directionsSaved:
		case <-time.After(5 * time.Second):
			releaseOnce.Do(func() { close(releaseCreate) })
			t.Fatalf("iter %d: timed out waiting for makeDirection to persist directions", iter)
		}
		releaseOnce.Do(func() { close(releaseCreate) })

		select {
		case res := <-createDone:
			if res.IsError {
				t.Fatalf("iter %d: todo_create failed: %+v", iter, res)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("iter %d: timed out waiting for todo_create", iter)
		}
		select {
		case <-makeDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("iter %d: timed out waiting for makeDirection", iter)
		}

		if dir, stored := todoDirInStore(t, st, row.ID); dir != "side-0001" || !stored {
			t.Fatalf("iter %d: concurrent task %s stranded with direction=(%q, stored=%v), want (side-0001, true)", iter, row.ID, dir, stored)
		}
		tree := readTree(t, svc)
		var sideTasks, secTasks []string
		for _, d := range tree.Directions {
			for _, tk := range d.Tasks {
				if d.ID == "side-0001" {
					sideTasks = append(sideTasks, tk.ID)
				}
				if d.Secretary {
					secTasks = append(secTasks, tk.ID)
				}
			}
		}
		if !slices.Contains(sideTasks, row.ID) || slices.Contains(secTasks, row.ID) {
			t.Fatalf("iter %d: concurrent task %s placed wrong in tree: side=%v sec=%v", iter, row.ID, sideTasks, secTasks)
		}
	}
}

func TestApprovedLeadersChangeRecordsDirectionSynchronouslyAndPreservesReopenFence(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{})
	now := time.Now().UTC().Truncate(time.Second)
	endedAt := now.Add(-10 * time.Minute)
	preEndAt := endedAt.Add(-5 * time.Minute)
	postEndAt := endedAt.Add(2 * time.Minute)

	// dir-reopen was previously ended; side-fresh has never been recorded as a direction before.
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"dir-reopen": map[string]any{
			"machine_id": "mac",
			"by":         "user",
			"at":         preEndAt.Add(-time.Hour),
			"ended_at":   endedAt,
			"name":       "Reopened Direction",
		},
	})
	for _, row := range []db.TodoRow{
		{ID: "todo_pre_end", Title: "Cleared before end", Origin: "dir-reopen", DirectionID: "", DirectionStored: true, CreatedAt: preEndAt, UpdatedAt: endedAt},
		{ID: "todo_post_end", Title: "Created after end", Origin: "dir-reopen", DirectionID: "", DirectionStored: true, CreatedAt: postEndAt, UpdatedAt: postEndAt},
	} {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	host := &node{Node: g.Inventory("mac")}
	host.Rows = []proto.Session{
		idleAssistant("main-0001"), idleAssistant("side-fresh"), idleAssistant("dir-reopen"),
	}
	svc := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return st },
		Hub:     host,
		Devices: host.Fleet(),
		Modules: []modapi.Module{},
	})

	raw, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.leaders", "value": []string{"side-fresh", "dir-reopen"}})
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc.Tool(ctx, assistant.ToolCall{
			MachineID: "mac", SessionID: "main-0001", Name: "persona_settings", Arguments: raw,
		})
	}()

	var card proto.Interaction
	select {
	case card = <-host.Cards:
	case res := <-done:
		t.Fatalf("persona_settings returned without approval card: %+v", res)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for assistant.leaders approval card")
	}
	allow := true
	answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
	if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
		t.Fatal(err)
	}
	if res := <-done; res.IsError {
		t.Fatalf("persona_settings set leaders failed: %+v", res)
	}

	// Both newly added leaders must be recorded synchronously in assistant.directions before any async directionsSync runs.
	var dirs map[string]struct {
		MachineID   string     `json:"machine_id"`
		By          string     `json:"by"`
		At          time.Time  `json:"at"`
		EndedAt     *time.Time `json:"ended_at"`
		LastEndedAt *time.Time `json:"last_ended_at"`
	}
	if ok, err := st.Setting(ctx, settings.DirectionsKey, &dirs); err != nil || !ok {
		t.Fatalf("read assistant.directions: ok=%v err=%v", ok, err)
	}
	fresh, ok := dirs["side-fresh"]
	if !ok || fresh.MachineID != "mac" || fresh.By != "user" || fresh.At.IsZero() || fresh.EndedAt != nil {
		t.Fatalf("side-fresh direction record not saved synchronously: ok=%v rec=%+v", ok, fresh)
	}
	reopen, ok := dirs["dir-reopen"]
	if !ok || reopen.EndedAt != nil || reopen.LastEndedAt == nil || !reopen.LastEndedAt.Equal(endedAt) || !reopen.At.After(endedAt) {
		t.Fatalf("dir-reopen direction record not reopened synchronously with fresh At and LastEndedAt: ok=%v rec=%+v", ok, reopen)
	}

	if dir, _ := todoDirInStore(t, st, "todo_pre_end"); dir != "" {
		t.Fatalf("leadersChange reopen reclaimed pre-end cleared task: direction_id=%q", dir)
	}
	if dir, _ := todoDirInStore(t, st, "todo_post_end"); dir != "dir-reopen" {
		t.Fatalf("leadersChange reopen missed post-end task: direction_id=%q", dir)
	}

	// Restart backfill must also keep todo_pre_end unassigned using the synchronously persisted LastEndedAt fence.
	svc2, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("side-fresh"), idleAssistant("dir-reopen"),
	)
	doJSON(t, svc2, http.MethodGet, "/api/v1/todos", "", http.StatusOK)
	if dir, _ := todoDirInStore(t, st, "todo_pre_end"); dir != "" {
		t.Fatalf("startup backfill after leadersChange reopen reclaimed pre-end task: direction_id=%q", dir)
	}
}
