//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestPureCoreCommitments(t *testing.T) {
	t.Run("DirectionAttribution", testPureCoreDirection)
	t.Run("BriefingSelfCheckAndFleet", testPureCoreBackgroundReads)
	t.Run("SavedPlanAndWorkspaceCleanup", testPureCoreWorkspace)
	t.Run("ExternalRoutesAndLegacyAsks", func(t *testing.T) {
		t.Run("LarkTopicAndInboxReceipt", testPureCoreLarkInbox)
		t.Run("PostClosePRFollowup", testPureCorePRFollowup)
		t.Run("LegacyParentRowAsk", testPureCoreParentAsk)
	})
}

func pureCoreStore(t *testing.T, leaders ...string) *repositorystore.Store {
	t.Helper()
	st := repositorystore.New(taskRecoveryDatabase(t))
	mustDo(t, st.PutSetting(t.Context(), settingsKey, Settings{
		Main: "conv1", Timezone: "UTC", Leaders: leaders, TasksKernel: labsPreference{state: labsOn},
	}))
	mustDo(t, st.PutSetting(t.Context(), modulesKey, ModuleSwitch{Disabled: []string{taskWorkspaceID}}))
	return st
}

// Start with the real module switch and a fresh Service against the persisted ledgers.
func pureCoreEnv(t *testing.T, st *repositorystore.Store, f *fakeHub) *todoEnv {
	t.Helper()
	if f == nil {
		f = newFakeHub().withMachine()
		f.known["conv1"] = true
		f.sessions["box"] = nil
		f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	}
	s := withSettings(t, f, New(Options{
		Hub: f, Store: func() Store { return st }, Logf: testLogf(t),
		ModulesOff: ReadModuleSwitch(t.Context(), st, t.Logf),
	}))
	t.Cleanup(s.waitWorkEvents)
	t.Cleanup(s.stopQuietTimers)
	if !s.view(t.Context(), false).TasksKernel || s.moduleRuntime.Current().Kernel().Loaded(taskWorkspaceID) {
		t.Fatal("Pure Core requires Tasks Kernel on and Task Workspace off")
	}
	e := &todoEnv{t: t, s: s, f: f}
	if w := e.do(http.MethodGet, taskWorkspacePrefix+"/board", ""); w.Code != http.StatusNotFound {
		t.Fatalf("module-off board = %d %s, want 404", w.Code, w.Body)
	}
	return e
}

func testPureCoreDirection(t *testing.T) {
	const outside, leader = "dir_release", "conv_lead"
	const filed, legacy = "todo_filed", "todo_legacy"
	ctx := t.Context()
	now := time.Now().UTC()
	st := pureCoreStore(t, outside, leader)
	empty := pureCoreEnv(t, st, nil)
	w := empty.must(http.MethodGet, "/api/v1/assistant/north-star?tz=UTC", "")
	sync := pureCoreJSON[NorthStar](t, w.Body.Bytes()).ProactiveSync
	if sync == nil || !sync.Unknown || sync.Rate != nil {
		t.Fatalf("North Star reported a rate without direction records: %s", w.Body)
	}
	mustDo(t, st.CreateOutsideDirection(ctx, outside, db.OutsideDirection{}, map[string]any{
		settings.DirectionsKey: map[string]*directionowner.Direction{
			outside: {Name: "Release", By: directionowner.ByUser, At: now},
			leader:  {Name: "Platform", By: directionowner.ByUser, At: now},
		},
	}))
	mustDo(t, st.CreateTodo(ctx, db.TodoRow{ID: filed, Title: "Check the release", DirectionID: outside, ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}))
	mustDo(t, st.CreateTodo(ctx, db.TodoRow{ID: legacy, Title: "Check the platform", Origin: leader, CreatedAt: now, UpdatedAt: now}))
	var migrated string
	mustDo(t, st.QueryRow(ctx, `UPDATE todos SET direction_stored = false WHERE id = $1 RETURNING id`, legacy).Scan(&migrated))

	e := pureCoreEnv(t, st, nil)
	for _, want := range []struct{ id, direction, label string }{{filed, outside, "Release"}, {legacy, leader, "Platform"}} {
		w := e.must(http.MethodGet, "/api/v1/todos/"+want.id, "")
		item := pureCoreJSON[struct{ Todo listedTodo }](t, w.Body.Bytes()).Todo
		if item.ID != want.id || item.EffectiveDirectionID != want.direction || item.EffectiveDirectionName != want.label {
			t.Fatalf("%s attribution = %q %q, want %q %q", want.id, item.EffectiveDirectionID, item.EffectiveDirectionName, want.direction, want.label)
		}
	}
	w = e.must(http.MethodGet, "/api/v1/assistant/directions/tree", "")
	tree := pureCoreJSON[directionTree](t, w.Body.Bytes())
	if !slices.ContainsFunc(tree.Directions, func(d treeDirection) bool {
		return d.ID == outside && d.External && d.SessionID == "" && d.Name == "Release"
	}) {
		t.Fatalf("saved outside direction missing from the tree: %s", w.Body)
	}
	w = e.must(http.MethodGet, "/api/v1/tasks", "")
	keys := pureCoreJSON[map[string]json.RawMessage](t, w.Body.Bytes())
	flat := pureCoreJSON[assistantwire.TaskList](t, w.Body.Bytes())
	if _, hasBoard := keys["board"]; hasBoard || len(flat.Tasks) != 2 {
		t.Fatalf("expected two tasks and the thin Core list: %s", w.Body)
	}
}

func testPureCoreBackgroundReads(t *testing.T) {
	const lead, parked, deferred, closed = "conv_lead", "todo_waiting", "todo_someday", "todo_finished"
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	before := now.Add(-4 * time.Hour)
	st := pureCoreStore(t, lead)
	for _, row := range []db.TodoRow{
		{ID: parked, Title: "Vendor review", Origin: "conv1", CreatedAt: before, UpdatedAt: before},
		{ID: deferred, Title: "Optional cleanup", Origin: lead, CreatedAt: before, UpdatedAt: before},
		{ID: closed, Title: "Released work", Origin: lead, CreatedAt: before, UpdatedAt: now},
	} {
		mustDo(t, st.CreateTodo(ctx, row))
	}
	reviews, err := json.Marshal([]TaskReview{{
		At: before, Verdict: reviewParked, Until: now.Add(time.Hour), WaitingOn: "vendor", Reason: "Waiting for review", Parks: 1,
	}})
	mustDo(t, err)
	for _, id := range []string{parked, deferred} {
		mustDo(t, st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: id, Supervisor: lead, State: reviewParked, Reviews: reviews, UpdatedAt: before,
		}))
	}
	_, err = st.SetTodoSomeday(ctx, deferred, ptr(db.SomedayNoDate))
	mustDo(t, err)
	_, err = st.LinkTodoAgent(ctx, parked, "box", "agent_waiting", "Vendor Agent", "/code/app", "claude", "", before)
	mustDo(t, err)
	_, err = st.LinkTodoAgent(ctx, closed, "box", "agent_finished", "Release Agent", "/code/app", "claude", "", before)
	mustDo(t, err)
	_, err = st.UpdateTodo(ctx, closed, nil, nil, ptr(true), now)
	mustDo(t, err)

	e := pureCoreEnv(t, st, nil)
	e.f.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "agent_waiting", Status: proto.StatusIdle, UpdatedAt: before},
		proto.Session{MachineID: "box", SessionID: "agent_finished", Status: proto.StatusDone, UpdatedAt: now},
	)
	w := e.must(http.MethodGet, "/api/v1/assistant/self-check?hours=24&lang=en", "")
	stalled := pureCoreJSON[assistantwire.SelfCheckReport](t, w.Body.Bytes()).Hotspots.StalledTasks
	if stalled.Unknown || stalled.Parked != 1 || len(stalled.Samples) != 1 || stalled.Samples[0].TodoID != parked {
		t.Fatalf("self-check stalled tasks = %+v, want the parked task and no Someday task", stalled)
	}
	report := e.s.snapshotWithCards(ctx).Todos
	if report == nil || len(report.Links) != 1 || report.Links[0].TodoID != parked || report.Links[0].SessionID != "agent_waiting" ||
		len(report.Completed) != 1 || report.Completed[0].TodoID != closed || report.Completed[0].SessionID != "agent_finished" {
		t.Fatalf("Fleet task attribution = %+v", report)
	}
	t.Run("BriefingWaits", func(t *testing.T) {
		needsBriefingModule(t)
		directions, _ := e.s.briefDirections(ctx, now, i18n.En, "")
		for _, direction := range directions {
			for _, wait := range direction.Waits {
				if wait.Title == "Vendor review" {
					if direction.ID != lead || wait.Kind != "parked" || wait.WaitingOn != "vendor" {
						t.Fatalf("briefing assigned the parked task to %s: %+v", direction.ID, wait)
					}
					return
				}
			}
		}
		t.Fatalf("briefing omitted the waiting task: %+v", directions)
	})
}

func testPureCoreWorkspace(t *testing.T) {
	ctx := t.Context()
	st := pureCoreStore(t)
	e := pureCoreEnv(t, st, nil)
	e.f.mu.Lock()
	e.f.devices = []Device{{ID: "box", Name: "box", Home: "/home/example", Reachable: true, ClaudeVersion: "2.1.0"}}
	e.f.mu.Unlock()
	seedContainerCatalog(t, st,
		struct{ id, url string }{"repo_web", "https://github.com/example/web"},
		struct{ id, url string }{"repo_api", "https://github.com/example/api"},
	)
	h := workspaceTestHarnessOn(st, e.s, e.f)
	const args = `{"tasks":[{"title":"Coordinate a release","prompt":"Check both repositories","role":"worker","machine":"box","permission":"bypassPermissions","why":"Both repositories are on this computer","done_when":["Both release checks pass"],"workspace":{"container":{"selected_repo_ids":["repo_web","repo_api"],"host":"herdr"}}}]}`
	// Keep the plan pending for the restart and explicit start below.
	_, err := e.s.toolTaskPlan(autonomy.WithExternalDataTurnContext(ctx), "conv1", json.RawMessage(args))
	mustDo(t, err)
	plan := readonlyFeedPlan(t, e.s, "conv1")
	e = pureCoreEnv(t, st, e.f)
	planPath := "/api/v1/task-plans/" + plan.ID
	w := e.must(http.MethodGet, planPath, "")
	saved := pureCoreJSON[struct{ Plan TaskPlan }](t, w.Body.Bytes()).Plan
	if saved.State != planOpen || len(saved.Tasks) != 1 {
		t.Fatalf("saved plan was lost: %s", w.Body)
	}
	task := saved.Tasks[0]
	if task.ReservedTodoID == "" || task.ReservedTodoID != plan.Tasks[0].ReservedTodoID || task.WorkspaceResolved == nil ||
		task.WorkspaceResolved.Path != plan.Tasks[0].Cwd || len(task.WorkspaceResolved.Repositories) != 2 {
		t.Fatalf("saved workspace preview was lost: %+v", task)
	}
	for i, want := range []string{"repo_api", "repo_web"} {
		if got := task.WorkspaceResolved.Repositories[i].RepoID; got != want {
			t.Fatalf("saved repository %d = %q, want %q", i, got, want)
		}
	}

	e.must(http.MethodPost, planPath+"/start", `{}`)
	waitFor(t, "the saved workspace plan to start", func() bool {
		todo, ok := e.s.todoNow(task.ReservedTodoID)
		return ok && len(todo.Agents) == 1 && e.s.taskStarting.Load() == 0
	})
	head, err := st.TaskWorkspace(ctx, task.ReservedTodoID, "")
	mustDo(t, err)
	if head == nil || head.State != "ready" || head.Revision == 0 || len(head.Repositories) != 2 || len(head.Uses) != 1 {
		t.Fatalf("running workspace head = %+v", head)
	}

	// The Node retains this operation across Manager restarts. It confirms cancellation and cleanup after the session stops.
	for _, step := range []struct{ action, state string }{{"cancel", "cancelled"}, {"cleanup", "removed"}} {
		e.f.answerNode(taskworkspace.MethodPrefix+step.action, func(_ string, raw json.RawMessage) (any, error) {
			var req taskworkspace.Request
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.OperationID != head.OperationID || req.WorkspaceID != head.WorkspaceID {
				return nil, fmt.Errorf("wrong workspace operation: %s on %s", req.OperationID, req.WorkspaceID)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			record := h.physical[req.OperationID]
			record.State = step.state
			if step.state == "removed" {
				record.Cleanup = &taskworkspace.CleanupResult{Removed: true}
			}
			return *record, nil
		})
	}
	e.f.setSessions("box")
	e = pureCoreEnv(t, st, e.f)
	base := "/api/v1/tasks/" + task.ReservedTodoID + "/backend-workspace"
	payload := fmt.Sprintf(`{"operation_id":%q}`, head.OperationID)
	w = e.must(http.MethodPost, base+"/cancel", payload)
	cancelled := pureCoreJSON[taskworkspace.Record](t, w.Body.Bytes())
	if cancelled.State != "cancelled" || cancelled.Error != nil {
		t.Fatalf("workspace cancellation = %s", w.Body)
	}
	e.must(http.MethodPost, base+"/cleanup", payload)
	removed, err := st.TaskWorkspace(ctx, task.ReservedTodoID, head.OperationID)
	mustDo(t, err)
	if removed == nil || removed.WorkspaceID != head.WorkspaceID || removed.Revision <= head.Revision || removed.State != "removed" ||
		removed.Cleanup == nil || !removed.Cleanup.Removed || len(removed.Uses) != 0 {
		t.Fatalf("persisted workspace cleanup = %+v", removed)
	}
	current, err := st.TaskWorkspace(ctx, task.ReservedTodoID, "")
	mustDo(t, err)
	if current == nil || current.OperationID != removed.OperationID || current.Revision != removed.Revision || current.State != "removed" {
		t.Fatalf("workspace head did not follow the cleaned operation: %+v", current)
	}
}

func testPureCoreLarkInbox(t *testing.T) {
	const targetID, chat, thread = "todo_topic", "oc_release", "omt_release"
	st := pureCoreStore(t)
	e := pureCoreEnv(t, st, nil)
	in := newFakeInbox()
	in.svc = e.s
	in.model = fakeModel(t, fmt.Sprintf(`{"results":[{"disposition":"assign","action_owner":{"kind":"todo","id":%q}}]}`, targetID))
	e.f.mu.Lock()
	e.f.inbox = in
	e.f.mu.Unlock()
	f := externalRoutingFixture{Service: e.s, store: st, hub: e.f}
	target := f.todo(t, targetID, "topic_agent")
	other := e.create("Other work")
	peer := pureCoreEnv(t, st, e.f)
	// Cache the rows before the first binding, so PostgreSQL must reject the duplicate.
	peer.must(http.MethodGet, "/api/v1/todos/"+other.ID, "")
	body := fmt.Sprintf(`{"channel":"feishu","chat_id":%q,"thread_id":%q}`, chat, thread)
	e.must(http.MethodPut, "/api/v1/todos/"+string(target.ID)+"/thread", body)
	if w := peer.do(http.MethodPut, "/api/v1/todos/"+other.ID+"/thread", body); w.Code != http.StatusConflict {
		t.Fatalf("duplicate Lark topic = %d %s, want 409", w.Code, w.Body)
	}
	if found, err := st.TodoOfThread(t.Context(), "feishu", chat, thread); err != nil || found != string(target.ID) {
		t.Fatalf("Lark topic maps to %q (%v), want %s", found, err, target.ID)
	}
	ref := assistantwire.ExternalRef{Provider: "lark", Container: externalNode("chat", chat), Item: externalNode("thread", thread)}
	f.bind(t, ref, target, externalRealtime())
	source := assistantwire.InboxSource{ID: "larkcli", Things: []connector.InboxThing{{
		Thread: "larkcli:chat:" + chat + ":thread:" + thread, Last: "om_release_update",
		Title: "Release update", Preview: "The release needs a decision", At: time.Now(),
		Tags: []connector.Tag{{Key: connector.TagSender, Value: "ou_reviewer"}},
	}}}
	f.sweep(t, f.collect(t, source))
	owners, err := st.RecentExternalInboxOwners(t.Context(), ref, "")
	mustDo(t, err)
	if len(owners) != 1 || !owners[0].Delivered || owners[0].Target.ID != target.ID || owners[0].Session != "conv1" {
		t.Fatalf("Inbox delivery receipt = %+v", owners)
	}
	waitFor(t, "the Inbox supervisor relay to drain", func() bool { return len(queuedRelays(e.s, "conv1")) == 0 })
	e = pureCoreEnv(t, st, e.f)
	lark := larkHost{channelData: channelData{s: e.s}}
	mustDo(t, lark.EnsureTodosLoaded(t.Context()))
	if got, ok := lark.TodoOfThread(chat, thread); !ok || got.ID != string(target.ID) {
		t.Fatalf("Lark route after Manager restart = %+v, %t", got, ok)
	}
	f.Service = e.s
	f.sweep(t, f.collect(t, source))
	if notices := e.f.notices(); len(notices) != 1 || !strings.Contains(notices[0], "<persona_inbox_event>") ||
		len(f.sent()) != 0 || len(f.feed(t, target)) != 1 {
		t.Fatalf("replayed Inbox event did not keep one supervisor delivery and receipt: notices %v, agent sends %v, feed %+v", notices, f.sent(), f.feed(t, target))
	}
}

func testPureCorePRFollowup(t *testing.T) {
	ctx := t.Context()
	st := pureCoreStore(t)
	e := pureCoreEnv(t, st, nil)
	task, err := e.s.createTaskTodo(ctx, "Ship a change", "Verify the release", "conv1", "", "")
	mustDo(t, err)
	e.s.superviseTodo(ctx, task.ID, "conv1", []string{"Release checks pass"}, 0)
	setDeliveryGate(t, e.s, deliveryGateOff)
	forge := &statusForge{status: TodoPRStatus{State: "open", HeadOID: "release-head"}}
	e.s.deploy.forge = forge
	e.s.setTaskStage(ctx, task.ID, "review", fupPR)
	_, err = runJSON(t, e.s, "conv1", "task_review", map[string]any{
		"todo_id": task.ID, "verdict": "accepted", "link": fupPR, "note": "Checks passed",
		"checks": []ReviewCheck{{Criterion: "Release checks pass", Met: true, Evidence: "Release smoke test passed"}},
	})
	mustDo(t, err)
	if rows := followupRows(t, e.s); len(rows) != 1 || rows[0].TodoID != task.ID || rows[0].PRURL != fupPR {
		t.Fatalf("closing the task did not retain its open PR: %+v", rows)
	}

	e = pureCoreEnv(t, st, e.f)
	e.s.deploy.forge = forge
	now := time.Now().UTC().Add(time.Minute)
	forge.status = TodoPRStatus{State: "merged", HeadOID: "release-head", terminalAt: now}
	e.s.sweepPRFollowups(ctx, now)
	if rows := followupRows(t, e.s); len(rows) != 0 {
		t.Fatalf("merged PR still has a follow-up subscription: %+v", rows)
	}
	closed, err := st.GetTodo(ctx, task.ID)
	mustDo(t, err)
	if closed.DoneAt == nil {
		t.Fatal("post-close PR follow-up reopened the task")
	}
	if notices := laterFor(e.s, "conv1"); !slices.ContainsFunc(notices, func(msg relayMsg) bool {
		return msg.Tool == prFollowupTool && strings.Contains(msg.Text, fupPR)
	}) {
		t.Fatalf("post-close follow-up did not report the merged PR: %+v", notices)
	}
}

func testPureCoreParentAsk(t *testing.T) {
	ctx := t.Context()
	st := pureCoreStore(t)
	const parent, child = "todo_parent", "todo_step"
	now := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	mustDo(t, st.CreateTodo(ctx, db.TodoRow{ID: parent, Title: "Release", CreatedAt: now, UpdatedAt: now}))
	mustDo(t, st.CreateTodo(ctx, db.TodoRow{ID: child, Title: "Choose the rollout", Origin: "conv1", PartOf: parent, CreatedAt: now, UpdatedAt: now}))
	_, err := st.LinkTodoAgent(ctx, child, "box", "rollout_agent", "Release Agent", "/code/app", "claude", "", now)
	mustDo(t, err)
	options := []DecisionOption{{Label: "Staged"}, {Label: "All at once"}}
	reviews, err := json.Marshal([]TaskReview{{
		At: now, Verdict: reviewNeedsUser, Reason: "Which rollout?", Recommend: "Staged",
		Options: options,
	}})
	mustDo(t, err)
	mustDo(t, st.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: child, Supervisor: "conv1", State: reviewNeedsUser, Reviews: reviews, UpdatedAt: now}))
	mustDo(t, st.PutSetting(ctx, acceptancetest.Key, map[string]*acceptance.Ask{
		child: {AskedAt: now, Conclusion: true, Outcome: acceptance.OutcomeDecide, NoCard: true, Reason: "Which rollout?",
			Recommend: "Staged", Options: options, MachineID: "box", SessionID: "rollout_agent"},
	}))
	e := pureCoreEnv(t, st, nil)
	setTodosV2Enabled(t, e.s, false)
	e.f.setSessions("box", proto.Session{MachineID: "box", SessionID: "rollout_agent", Status: proto.StatusIdle})
	prefix := askStepPrefix + child + "/" + askDecisionPrefix
	ask := prefix + viewRound(t, e.s, parent, prefix)
	setTodosV2Enabled(t, e.s, true)
	e = pureCoreEnv(t, st, e.f)
	wrongRound := prefix + now.Add(-time.Second).Format(timeKeyLayout)
	if w := answerTodoAsk(e.s, parent, wrongRound, `{"option":"Staged"}`); w.Code != http.StatusConflict {
		t.Fatalf("old parent-row answer for a different round = %d %s, want 409", w.Code, w.Body)
	}
	w := answerTodoAsk(e.s, parent, ask, `{"option":"Staged"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("answer saved parent-row ask = %d %s", w.Code, w.Body)
	}
	answered := pureCoreJSON[assistantwire.TodoAskAnswered](t, w.Body.Bytes())
	if answered.Ask != ask || answered.Outcome != "answered" || slices.Contains(rowAsks(t, e.s, child), strings.TrimPrefix(ask, askStepPrefix+child+"/")) {
		t.Fatalf("answer did not settle the original child round: %s", w.Body)
	}
	if sent := sentToAgent(e.f); len(sent) != 1 || !strings.Contains(sent[0], "Staged") {
		t.Fatalf("child Agent did not receive the answer: %v", sent)
	}
}
