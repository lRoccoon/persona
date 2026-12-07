//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCoreTaskWritesShareTheTodoLedger(t *testing.T) {
	e, st := topologyPostgres(t)
	setSettings(t, e.s, func(v *Settings) { v.TasksKernel.state = labsOff })
	const tasks = "/api/v1/tasks"
	if w := e.do(http.MethodPost, tasks, `{"title":"Disabled task"}`); w.Code != http.StatusConflict {
		t.Fatalf("disabled create: %d %s", w.Code, w.Body)
	}
	enableCoreTaskReads(t, e.s)
	created := decodeTaskReply[assistantwire.TaskWriteReply](t, e.must(http.MethodPost, tasks, `{"title":"Review the schedule","notes":"Initial draft"}`)).Task
	if created.ID == "" || created.Manager != assistantwire.AssistantID {
		t.Fatalf("create receipt: %+v", created)
	}
	id := created.ID.String()
	old, core := "/api/v1/todos/"+id, tasks+"/"+id
	edit := `{"notes":"Revised draft"}`
	for range 2 { // Replay the same queued legacy edit.
		legacy := decodeTaskReply[todoWriteResponse](t, e.must(http.MethodPatch, old, edit))
		if legacy.Todo == nil || legacy.Todo.ID != id || legacy.Todo.Notes != "Revised draft" {
			t.Fatalf("legacy edit receipt: %+v", legacy.Todo)
		}
	}
	quiet := decodeTaskReply[assistantwire.TaskWriteReply](t, e.must(http.MethodPut, core+"/quiet", `{"quiet":true}`)).Task
	if !quiet.Quiet {
		t.Fatalf("quiet receipt: %+v", quiet)
	}
	done := decodeTaskReply[assistantwire.TaskWriteReply](t, e.must(http.MethodPatch, core, `{"done":true}`)).Task
	state := decodeTaskReply[taskDetails](t, e.must(http.MethodGet, core, "")).Task
	if state.Phase != assistantwire.CoreTaskPhaseDone || state.Notes != "Revised draft" || !state.Quiet ||
		done.DoneAt.IsZero() || state.DoneAt == nil || !state.DoneAt.Equal(done.DoneAt) {
		t.Fatalf("Core detail after alternating writes: %+v, receipt %+v", state, done)
	}
	row, err := st.GetTodo(t.Context(), id)
	if err != nil || row.DoneAt == nil || !row.DoneAt.Equal(state.DoneAt.Truncate(time.Microsecond)) ||
		row.Notes != state.Notes || !row.Quiet || row.ItemType != db.ItemTypeTask {
		t.Fatalf("persisted row: %+v (%v)", row, err)
	}
	seen := decodeTaskReply[assistantwire.TaskWriteReply](t, e.must(http.MethodPut, core+"/seen", "")).Task
	unseen := decodeTaskReply[todoWriteResponse](t, e.must(http.MethodDelete, old+"/seen", "")).Todo
	if seen.SeenAt.IsZero() || unseen == nil || unseen.SeenAt != nil || !unseen.UpdatedAt.Equal(seen.UpdatedAt) ||
		!seen.UpdatedAt.Equal(row.UpdatedAt) {
		t.Fatalf("seen and undo changed update time or failed to persist: %+v, %+v, %v", seen, unseen, row.UpdatedAt)
	}
	e.must(http.MethodPatch, old, `{"done":false}`)
	restored := decodeTaskReply[assistantwire.TaskWriteReply](t, e.must(http.MethodPut, core+"/quiet", `{"quiet":false}`)).Task
	if restored.Quiet || !restored.DoneAt.IsZero() || restored.ReopenedAt.IsZero() {
		t.Fatalf("reopen and quiet undo: %+v", restored)
	}
	e.must(http.MethodDelete, core, "")
	if w := e.do(http.MethodGet, old, ""); w.Code != http.StatusNotFound {
		t.Fatalf("deleted Task survived on the legacy route: %d %s", w.Code, w.Body)
	}
}

func TestCoreTaskWriteRoutesRequireTheKernel(t *testing.T) {
	e := newTodoEnv(t, nil)
	setSettings(t, e.s, func(v *Settings) { v.TasksKernel.state = labsOff })
	for _, pattern := range assistantwire.TaskWriteRoutes {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{id}", "todo_example", "{ask}", "ask", "{did}", "dec_example",
			"{mid}", "computer", "{sid}", "session", "{gid}", "blk_example").Replace(path)
		w := e.do(method, path, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), assistantwire.CodeTaskContractsUnavailable) {
			t.Errorf("%s %s with Tasks Kernel off: %d %s", method, path, w.Code, w.Body)
		}
	}
}

func TestCoreTaskCompletionUsesTheActiveWorkConfirmation(t *testing.T) {
	st := repositorystore.New(todoTestDB(t))
	e := newRouteEnv(t, st, false)
	enableCoreTaskReads(t, e.s)
	agent := e.agents[0]
	agent.Loop = closeTestLoop(t, time.Now(), "cron")
	e.d.setSessions("mac", []proto.Session{agent})
	todo := todoNow(e.s, e.todo.ID)
	confirmActiveTaskClose(t, e.s, todo, http.MethodPatch, "/api/v1/todos/"+todo.ID, `{"done":true}`, agent.Title, false)
	w := confirmActiveTaskClose(t, e.s, todo, http.MethodPatch, "/api/v1/tasks/"+todo.ID, `{"done":true}`, agent.Title, true)
	reply := decodeTaskReply[assistantwire.TaskWriteReply](t, w).Task
	row, err := st.GetTodo(t.Context(), todo.ID)
	if err != nil || row.DoneAt == nil || reply.DoneAt.IsZero() || !row.DoneAt.Equal(reply.DoneAt.Truncate(time.Microsecond)) {
		t.Fatalf("completion was not committed after confirmation: %+v, %+v (%v)", reply, row, err)
	}
}

func TestCoreTaskWritesRespectExtensionVisibility(t *testing.T) {
	e, _ := topologyPostgres(t)
	enableCoreTaskReads(t, e.s)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
	e.sessions("server", scopeListed()[:2]...)
	hidden, err := e.s.createTaskTodo(t.Context(), "Private task", "", "h0", "", "")
	if err != nil {
		t.Fatal(err)
	}
	visible, err := e.s.createTaskTodo(t.Context(), "Visible task", "", "conv1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	core := "/api/v1/tasks/"
	legacy := "/api/v1/todos/"
	body := `{"title":"Extension edit"}`
	for _, prefix := range []string{legacy, core} {
		missing := e.doAs(roleExtension, http.MethodPatch, prefix+"missing", body)
		private := e.doAs(roleExtension, http.MethodPatch, prefix+hidden.ID, body)
		if private.Code != http.StatusNotFound || private.Code != missing.Code {
			t.Fatalf("%s exposed private task: %d %s", prefix, private.Code, private.Body)
		}
		if prefix == core && private.Body.String() != missing.Body.String() {
			t.Fatalf("Core write distinguishes a private task from a missing one: %s vs %s", private.Body, missing.Body)
		}
	}
	if w := e.doAs(roleExtension, http.MethodPatch, core+visible.ID, body); w.Code != http.StatusOK {
		t.Fatalf("extension could not edit a visible task: %d %s", w.Code, w.Body)
	}
	for _, route := range []struct{ method, suffix string }{
		{http.MethodGet, "/decisions"}, {http.MethodPost, "/decisions"},
		{http.MethodPut, "/agents/server/worker"}, {http.MethodDelete, "/agents/server/worker"},
		{http.MethodPut, "/external-run"}, {http.MethodDelete, "/external-run"},
	} {
		missing := e.doAs(roleExtension, route.method, core+"missing"+route.suffix, "")
		private := e.doAs(roleExtension, route.method, core+hidden.ID+route.suffix, "")
		if private.Code != http.StatusNotFound || missing.Code != private.Code || private.Body.String() != missing.Body.String() {
			t.Fatalf("%s %s distinguishes a private task from a missing one: %d %s vs %d %s", route.method, route.suffix, private.Code, private.Body, missing.Code, missing.Body)
		}
	}
	for _, suffix := range []string{"/links", "/gates", "/handoffs"} {
		if w := e.doAs(roleExtension, http.MethodGet, core+visible.ID+suffix, ""); w.Code != http.StatusForbidden {
			t.Fatalf("extension could read private task records at %s: %d %s", suffix, w.Code, w.Body)
		}
	}
}

func TestCoreTaskDecisionsAndExternalRunsShareLegacyState(t *testing.T) {
	e, _ := topologyPostgres(t)
	enableCoreTaskReads(t, e.s)
	td := e.create("Publish package")
	old, core := "/api/v1/todos/"+td.ID, "/api/v1/tasks/"+td.ID
	type decisionReply struct {
		Decision db.TodoDecisionRow `json:"decision"`
		Inserted bool               `json:"inserted"`
	}
	first := decodeTaskReply[decisionReply](t, e.must(http.MethodPost, old+"/decisions", `{"question":"Destination","choice":"Staging"}`))
	next := decodeTaskReply[decisionReply](t, e.must(http.MethodPost, core+"/decisions", `{"question":"Destination","choice":"Release"}`))
	if !first.Inserted || !next.Inserted || first.Decision.ID == next.Decision.ID {
		t.Fatalf("missing decision write receipts: %+v, %+v", first, next)
	}
	e.must(http.MethodPatch, core+"/decisions/"+next.Decision.ID, fmt.Sprintf(`{"supersedes_id":%q}`, first.Decision.ID))
	legacyDecisions := e.must(http.MethodGet, old+"/decisions", "")
	coreDecisions := e.must(http.MethodGet, core+"/decisions", "")
	if coreDecisions.Body.String() != legacyDecisions.Body.String() ||
		!strings.Contains(coreDecisions.Body.String(), next.Decision.ID) || strings.Contains(coreDecisions.Body.String(), `"choice":"Staging"`) {
		t.Fatalf("decision reports disagree: %s vs %s", coreDecisions.Body, legacyDecisions.Body)
	}
	const running = `{"source":"runner","run_id":"build-1","status":"running","updated_at":"2026-11-26T10:01:00Z"}`
	const waiting = `{"source":"runner","run_id":"build-1","status":"waiting","updated_at":"2026-11-26T10:02:00Z"}`
	created := decodeTaskReply[assistantwire.TaskExternalRunReply](t, e.must(http.MethodPut, core+"/external-run", running))
	e.must(http.MethodPut, old+"/external-run", waiting)
	replayed := decodeTaskReply[assistantwire.TaskExternalRunReply](t, e.must(http.MethodPut, core+"/external-run", waiting))
	if !created.Changed || replayed.Changed || replayed.Task.ExternalRun == nil ||
		replayed.Task.ExternalRun.Status != assistantwire.TaskExternalRunStatusWaiting {
		t.Fatalf("external run receipts: %+v, %+v", created, replayed)
	}
	if w := e.do(http.MethodPut, core+"/external-run", running); w.Code != http.StatusConflict {
		t.Fatalf("stale external status was taken: %d %s", w.Code, w.Body)
	}
	removed := decodeTaskReply[assistantwire.TaskExternalRunReply](t, e.must(http.MethodDelete, core+"/external-run", ""))
	legacy := decodeTaskReply[todoWriteResponse](t, e.must(http.MethodGet, old, ""))
	if !removed.Changed || removed.Task.ExternalRun != nil || legacy.Todo == nil || legacy.Todo.ExternalRun != nil {
		t.Fatalf("external run survived removal: %+v, %+v", removed, legacy.Todo)
	}
}

func TestCoreTaskGateCommandsUsePersistedBlockers(t *testing.T) {
	e, st := topologyPostgres(t)
	enableCoreTaskReads(t, e.s)
	setBlockersTodosV2Flag(t, e.s, false, true)
	upstream, downstream := e.create("Prepare package"), e.create("Publish package")
	path := "/api/v1/tasks/" + downstream.ID + "/gates"
	manual := decodeTaskReply[assistantwire.TaskGateReply](t, e.must(http.MethodPost, path, `{"kind":"manual_wait","target":"approval"}`)).Gate
	dependency := decodeTaskReply[assistantwire.TaskGateReply](t, e.must(http.MethodPost, path,
		fmt.Sprintf(`{"kind":"todo_done","target":%q}`, upstream.ID))).Gate
	if manual.ID == "" || dependency.ID == "" || dependency.EdgeEpoch == 0 {
		t.Fatalf("gates were not bound: %+v, %+v", manual, dependency)
	}
	if w := e.do(http.MethodPost, path+"/"+string(dependency.ID)+"/satisfy", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("manual satisfaction bypassed a prerequisite: %d %s", w.Code, w.Body)
	}
	e.must(http.MethodPost, path+"/"+string(manual.ID)+"/satisfy", "")
	e.must(http.MethodDelete, "/api/v1/todos/"+upstream.ID, "")
	ready, err := e.s.taskTodoReadiness(t.Context(), downstream, PlanTask{TodoID: downstream.ID})
	if err != nil || ready.ready() {
		t.Fatalf("deleted prerequisite released the Task: %+v (%v)", ready, err)
	}
	gates := decodeTaskReply[assistantwire.TaskGatesReply](t, e.must(http.MethodGet, path, "")).Gates
	got := make(map[assistantwire.TodoBlockerID]assistantwire.TaskGateRecord)
	for _, gate := range gates {
		got[gate.ID] = gate
	}
	if got[manual.ID].State != assistantwire.TaskGateSatisfied || got[manual.ID].ResolvedAt.IsZero() ||
		got[dependency.ID].State != assistantwire.TaskGateActive {
		t.Fatalf("unexpected stored gate states: %+v", gates)
	}
	e.must(http.MethodDelete, path+"/"+string(dependency.ID), "")
	rows, err := st.ListTodoBlockersByTodo(t.Context(), downstream.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("persisted gate rows: %+v (%v)", rows, err)
	}
	ready, err = e.s.taskTodoReadiness(t.Context(), downstream, PlanTask{TodoID: downstream.ID})
	if err != nil || !ready.ready() {
		t.Fatalf("explicit gate removal did not release the Task: %+v (%v)", ready, err)
	}
	setBlockersTodosV2Flag(t, e.s, true, false)
	legacyPath := "/api/v1/todos/" + downstream.ID + "/blockers"
	legacy := decodeTaskReply[addTodoBlockerResponse](t, e.must(http.MethodPost, legacyPath, `{"kind":"manual_wait","target_ref":"review"}`))
	e.must(http.MethodPost, path+"/"+string(legacy.Blocker.ID)+"/satisfy", "")
	gates = decodeTaskReply[assistantwire.TaskGatesReply](t, e.must(http.MethodGet, path, "")).Gates
	for _, gate := range gates {
		if gate.ID == legacy.Blocker.ID && gate.State == assistantwire.TaskGateSatisfied {
			return
		}
	}
	t.Fatalf("Core command did not satisfy the legacy gate: %+v", gates)
}

func TestCoreTaskLinkCommandsKeepReferencesOutOfAcceptance(t *testing.T) {
	e, st := topologyPostgres(t)
	enableCoreTaskReads(t, e.s)
	td, other := e.create("Publish draft"), e.create("Other task")
	core := "/api/v1/tasks/" + td.ID
	path := core + "/links"
	const body = `{"kind":"pull_request","external_ref":"example/project#3","url":"https://github.com/example/project/pull/3","meta":{"open":true}}`
	link := decodeTaskReply[assistantwire.TaskLinkReply](t, e.must(http.MethodPost, path, body)).Link
	if link.ID == "" || link.Role != assistantwire.TaskLinkRoleReference || !json.Valid(link.Meta) {
		t.Fatalf("new link: %+v", link)
	}
	if w := e.do(http.MethodPost, path, body); w.Code != http.StatusConflict {
		t.Fatalf("duplicate association: %d %s", w.Code, w.Body)
	}
	if w := e.do(http.MethodDelete, "/api/v1/tasks/"+other.ID+"/links?id="+string(link.ID), ""); w.Code != http.StatusNotFound {
		t.Fatalf("different task can remove this link: %d %s", w.Code, w.Body)
	}
	update := fmt.Sprintf(`{"id":%q,"role":"reference","delivery_state":"verified"}`, link.ID)
	if w := e.do(http.MethodPut, path, update); w.Code != http.StatusBadRequest {
		t.Fatalf("reference accepted delivery state: %d %s", w.Code, w.Body)
	}
	update = fmt.Sprintf(`{"id":%q,"role":"reference","label":"Background reading"}`, link.ID)
	e.must(http.MethodPut, path, update)
	got := decodeTaskReply[assistantwire.TaskLinksReply](t, e.must(http.MethodGet, path, "")).Links
	detail := decodeTaskReply[taskDetails](t, e.must(http.MethodGet, core, ""))
	prs, issues, _, _, err := e.s.todoLinkedDeliveryRefs(t.Context(), td.ID, "")
	if len(got) != 1 || len(detail.Links) != 1 || got[0].Label != "Background reading" || detail.Links[0].Label != got[0].Label ||
		len(prs) != 0 || len(issues) != 0 || err != nil {
		t.Fatalf("reference leaked into acceptance or was not saved: %+v, %+v, %v, %v (%v)", got, detail.Links, prs, issues, err)
	}
	e.must(http.MethodDelete, path+"?id="+string(link.ID), "")
	if rows, err := st.TaskLinks().ListForTask(t.Context(), td.ID, nil); err != nil || len(rows) != 0 {
		t.Fatalf("removed link remained in PostgreSQL: %+v (%v)", rows, err)
	}
}
