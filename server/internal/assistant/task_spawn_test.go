//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs/briefstest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func spawnFixture(t *testing.T, launcher, mode string) (*Service, *fakeHub, Todo) {
	t.Helper()
	return spawnFixtureOn(t, launcher, mode, nil)
}

func spawnFixtureOn(t *testing.T, launcher, mode string, store Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, store)
	// Install metadata before any asynchronous dispatch starts using the hub.
	s.hub = &hubOver{Hub: f, deviceCall: (&taskHandoffTestHub{Hub: f, info: map[string]proto.NodeInfo{"box": {Executable: "/test/persona-node"}}}).deviceCall}
	todo := startTaskLeader(t, s, f)
	// An ordinary worker, not a task leader, may split sessions within its existing assignment.
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Agents[0].Source = "manual"
	s.todos.mu.Unlock()
	f.launcherList = []proto.Launcher{{Name: launcher, Agent: launcher}}
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s1", Agent: launcher, Launcher: launcher,
		Cwd: "/code/app", PermissionMode: mode, Status: proto.StatusWorking})
	return s, f, todo
}

const spawnArgs = `{"title":"Check the regression","prompt":"Inspect the tests and return the command and result."}`

func TestTaskSpawnStaysOnCallersSupervisedTodo(t *testing.T) {
	s, f, before := spawnFixture(t, "codex", "plan")
	briefstest.ReplaceRecord(t, &s.tbriefs, s, before.ID, func(rec *briefs.BriefRecord) {
		rec.OutOfBounds = []string{"Do not change the wire schema."}
	})
	tools := s.sessionMCPTools(t.Context(), "box", "s1", false, false)
	if !toolListed(tools, "task_spawn") || toolListed(tools, "task_plan") {
		t.Fatalf("ordinary task Agent's tools: %+v", tools)
	}
	res := s.mcpCall(t.Context(), "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
	if res.IsError {
		t.Fatal(res.Content)
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	after := onlyTodo(s)
	if after.ID != before.ID || after.Supervision.Supervisor != "conv1" || len(after.Agents) != 2 {
		t.Fatalf("spawn changed the task or its supervision: %+v", after)
	}
	a := after.Agents[1]
	if a.Source != "spawned" || a.Via != "box/s1" || a.SessionID != "s2" || out["session_id"] != a.SessionID ||
		out["todo_id"] != before.ID || out["supervisor"] != "conv1" || out["parent"] != "box/s1" {
		t.Fatalf("child link/receipt: %+v, %+v", a, out)
	}
	start := f.starts[len(f.starts)-1]
	if start["launcher"] != "codex" || start["cwd"] != "/code/app" || start["permission_mode"] != "plan" {
		t.Fatalf("child escaped the parent's machine/directory/permission: %+v", start)
	}
	prompt, _ := start["prompt"].(string)
	for _, guard := range []string{"task_spawn", "create_thread", "~/.persona/hub.json", "/api/v1", "never read", "- Do not change the wire schema.\n"} {
		if !strings.Contains(prompt, guard) {
			t.Errorf("assignment lacks %q: %s", guard, prompt)
		}
	}
}

func spawnKBFixture(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	f.hello.KB = &KBSettings{}
	s := withSettings(t, f, New(Options{Hub: f, Logf: testLogf(t), KB: &knowledge.Options{Dir: t.TempDir()}}))
	t.Cleanup(s.knowledge.End)
	shortSupervise(t, s)
	f.setHello(func(h *Hello) { h.Assistant.MachineID = "server" })
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	f.known["conv1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s.hub = &hubOver{Hub: f, deviceCall: (&taskHandoffTestHub{Hub: f, info: map[string]proto.NodeInfo{"box": {Executable: "/test/persona-node"}}}).deviceCall}
	todo := startTaskLeader(t, s, f)
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Agents[0].Source = "manual"
	s.todos.mu.Unlock()
	f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s1", Agent: "codex", Launcher: "codex",
		Cwd: "/code/app", PermissionMode: "plan", Status: proto.StatusWorking})
	return s, f, todo
}

func TestTaskSpawnExplicitProjectAndDirectionBeatForeignCwd(t *testing.T) {
	for _, ownership := range []string{"todo", "direction"} {
		t.Run(ownership, func(t *testing.T) {
			s, f, todo := spawnKBFixture(t)
			ctx := context.Background()
			e := kbEng(t, s)
			if _, err := e.Apply(kb.KindProject, "explicit", kb.Update{Kind: "long"}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Apply(kb.KindProject, "cwd-project", kb.Update{Dirs: []string{"box:/code/app"}}); err != nil {
				t.Fatal(err)
			}
			if err := e.Store.PutSummary(kb.KindProject, "explicit", "Explicit direction summary"); err != nil {
				t.Fatal(err)
			}
			if err := e.AppendProjectMemory("explicit", kb.ProjectMemoryRecord{ID: "before/outcome", Type: kb.ProjectMemoryOutcome,
				Conclusion: "Explicit direction outcome", Verification: kb.ProjectMemoryAgentReported, RecordedAt: "2026-11-20T01:00:00Z"}); err != nil {
				t.Fatal(err)
			}
			if err := e.AppendProjectMemory("explicit", kb.ProjectMemoryRecord{ID: "before/decision", Type: kb.ProjectMemoryDecision,
				Question: "Which project?", Decision: "Use the explicit direction", Reason: "Ownership is explicit",
				Verification: kb.ProjectMemoryAgentReported, RecordedAt: "2026-11-20T01:01:00Z"}); err != nil {
				t.Fatal(err)
			}
			if err := e.AppendProjectMemory("explicit", kb.ProjectMemoryRecord{ID: "before/pitfall", Type: kb.ProjectMemoryPitfall,
				Conclusion: "Do not infer ownership from cwd", Verification: kb.ProjectMemoryAgentReported}); err != nil {
				t.Fatal(err)
			}
			p, _ := e.Store.Project("cwd-project")
			p.OneLine = "Wrong cwd-only project"
			if err := e.Store.PutProject(p); err != nil {
				t.Fatal(err)
			}
			if ownership == "todo" {
				s.todos.mu.Lock()
				s.todos.todos[todo.ID].Project = "explicit"
				s.todos.mu.Unlock()
			} else {
				setSettings(t, s, func(v *Settings) { v.Main = "main"; v.Leaders = []string{"conv1"} })
				editDirections(t, s, func(m map[string]*directionowner.Direction) {
					m["conv1"] = &directionowner.Direction{Project: "explicit", By: directionowner.ByUser}
				})
			}
			f.setLocale("en")
			res := s.mcpCall(ctx, "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
			if res.IsError {
				t.Fatal(res.Content)
			}
			start := f.starts[len(f.starts)-1]
			prompt, _ := start["prompt"].(string)
			for _, want := range []string{"Explicit direction summary", "Explicit direction outcome", "Use the explicit direction",
				"Ownership is explicit", "Do not infer ownership from cwd", "agent_reported", "not supervisor-accepted"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("first prompt lacks %q: %s", want, prompt)
				}
			}
			if strings.Contains(prompt, "Wrong cwd-only project") || start["cwd"] != "/code/app" {
				t.Fatalf("cwd overrode explicit ownership or was changed: %+v", start)
			}

			after := onlyTodo(s)
			child := after.Agents[1]
			f.outcome = `{"outcome":"child finished","decisions":[{"question":"Where does this belong?","choice":"Still the explicit project","reason":"The child inherited it"}],"pitfalls":["Foreign cwd must not win"]}`
			s.recordWorkerOutcome(ctx, after, "box", child.SessionID, "/code/app", 9, 1, "", true, "child finished", nil)
			records := e.ProjectMemory("explicit", 30)
			found := false
			for _, record := range records {
				if record.Conclusion == "child finished" && record.Agent == child.SessionID {
					found = true
				}
			}
			if !found {
				t.Fatalf("child outcome did not reach the explicit project: %+v", records)
			}
			if got := e.ProjectMemory("cwd-project", 30); len(got) != 0 {
				t.Fatalf("foreign cwd project received the child outcome: %+v", got)
			}
		})
	}
}

func TestTaskSpawnRefusesUnscopedArgumentsAndCallers(t *testing.T) {
	s, f, _ := spawnFixture(t, "codex", "plan")
	n := len(f.starts)
	args := json.RawMessage(`{"title":"x","prompt":"x","todo_id":"another"}`)
	if res := s.mcpCall(t.Context(), "box", "s1", "task_spawn", args, false); !res.IsError || len(f.starts) != n || len(onlyTodo(s).Agents) != 1 {
		t.Fatalf("unscoped arguments started a session: %s", res.Content)
	}
	for _, state := range []string{"unlinked", "other-machine", "released", "done", "unsupervised"} {
		t.Run(state, func(t *testing.T) {
			s, f, todo := spawnFixture(t, "codex", "plan")
			mid, sid := "box", "s1"
			s.todos.mu.Lock()
			switch state {
			case "unlinked":
				sid = "unrelated"
			case "other-machine":
				mid = "other"
			case "released":
				delete(s.todos.activeBySession, [2]string{mid, sid})
			case "done":
				now := time.Now()
				s.todos.todos[todo.ID].DoneAt = &now
			case "unsupervised":
				s.todos.todos[todo.ID].Supervision = nil
			}
			s.todos.mu.Unlock()
			n := len(f.starts)
			if res := s.mcpCall(context.Background(), mid, sid, "task_spawn", json.RawMessage(spawnArgs), false); !res.IsError ||
				len(f.starts) != n || toolListed(s.sessionMCPTools(context.Background(), mid, sid, false, false), "task_spawn") {
				t.Fatalf("unscoped caller accepted: %+v", res)
			}
		})
	}
}

func TestTaskSpawnDoesNotElevatePermissions(t *testing.T) {
	for _, tc := range []struct{ launcher, mode, ceiling, want string }{
		{"codex", "plan", "full", "plan"},
		{"claude", "default", "full", "default"},
		{"codex", "default", "workspace", "default"},
		{"claude", "bypassPermissions", "workspace", "default"},
		{"claude", "plan", "full", "plan"},
		{"codex", "", "full", "bypassPermissions"}, // the original assignment's persisted mode
	} {
		t.Run(tc.launcher+"/"+tc.mode, func(t *testing.T) {
			s, f, _ := spawnFixture(t, tc.launcher, tc.mode)
			s.recordCustodyResolvedLaunch(t.Context(), "box", "s1", assistantwire.ResolvedLaunchWire{Runtime: tc.launcher, Capability: tc.ceiling}, launchCustodyMeta{})
			res := s.mcpCall(t.Context(), "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
			if res.IsError {
				t.Fatal(res.Content)
			}
			if got := f.starts[len(f.starts)-1]["permission_mode"]; got != tc.want {
				t.Fatalf("child mode = %v, want %s", got, tc.want)
			}
		})
	}
}

// A spawned child is the one bounded layer (#11999): discovery hides task_spawn and a direct call is refused
// before any start or link, so a second layer cannot be formed even with repeated attempts.
func TestTaskSpawnRefusesASpawnedCaller(t *testing.T) {
	s, f, todo := spawnFixture(t, "codex", "plan")
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Agents[0].Source = sourceSpawned
	s.todos.mu.Unlock()
	ctx := context.Background()
	if tools := s.sessionMCPTools(ctx, "box", "s1", false, false); toolListed(tools, "task_spawn") {
		t.Fatalf("task_spawn listed for a spawned caller: %+v", tools)
	}
	n := len(f.starts)
	res := s.mcpCall(ctx, "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
	if !res.IsError || len(f.starts) != n || len(onlyTodo(s).Agents) != 1 {
		t.Fatalf("spawned caller was accepted: %+v starts=%d agents=%d", res, len(f.starts), len(onlyTodo(s).Agents))
	}
	if !strings.Contains(res.Content[0].Text, "one supervised handoff layer") {
		t.Fatalf("refusal should name the layer limit: %s", res.Content[0].Text)
	}
	// A repeated attempt stays refused and still starts nothing.
	if res = s.mcpCall(ctx, "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false); !res.IsError || len(f.starts) != n {
		t.Fatalf("repeated spawned attempt changed state: %+v starts=%d", res, len(f.starts))
	}
}

// The candidate prompt must not copy the caller's persisted assignment verbatim (#11999). Exact trimmed equality
// is the only refusal rule; a bounded narrowing with background kept still starts.
func TestTaskSpawnRefusesVerbatimParentPrompt(t *testing.T) {
	parentPrompt := "把登录改造拆成几块交给 worker 做"
	cases := []struct {
		name   string
		prompt string
		want   bool // true = refused
	}{
		{"identical", parentPrompt, true},
		{"only surrounding whitespace differs", "  \n" + parentPrompt + "\t ", true},
		{"narrowed bounded subtask", parentPrompt + "；只做登录页布局，补测试并回报命令与结果", false},
		{"different task", "检查 CI 日志并回报失败步骤", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := spawnFixture(t, "codex", "plan")
			ctx := context.Background()
			if err := s.patchPlanTask(ctx, todo.PlanID, 0, func(task *PlanTask) {
				task.Prompt = parentPrompt
			}); err != nil {
				t.Fatal(err)
			}
			n := len(f.starts)
			args := json.RawMessage(`{"title":"bounded part","prompt":` + mustJSONString(t, tc.prompt) + `}`)
			res := s.mcpCall(ctx, "box", "s1", "task_spawn", args, false)
			if tc.want {
				if !res.IsError || len(f.starts) != n || len(onlyTodo(s).Agents) != 1 {
					t.Fatalf("verbatim prompt accepted: %+v starts=%d agents=%d", res, len(f.starts), len(onlyTodo(s).Agents))
				}
				if !strings.Contains(res.Content[0].Text, "identical to the parent assignment") {
					t.Fatalf("refusal should explain the verbatim rule: %s", res.Content[0].Text)
				}
			} else if res.IsError || len(f.starts) != n+1 {
				t.Fatalf("bounded prompt refused or not started: %+v starts=%d", res, len(f.starts))
			}
		})
	}
}

// Without a resolvable PlanTask the comparison falls back to the persisted Todo.Notes (#11999).
func TestTaskSpawnComparesTodoNotesWithoutPlan(t *testing.T) {
	s, f, todo := spawnFixture(t, "codex", "plan")
	ctx := context.Background()
	if err := s.patchPlanTask(ctx, todo.PlanID, 0, func(task *PlanTask) { task.TodoID = "" }); err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Notes = "legacy notes: investigate the flaky queue"
	s.todos.mu.Unlock()
	n := len(f.starts)
	args := json.RawMessage(`{"title":"x","prompt":"  legacy notes: investigate the flaky queue  "}`)
	if res := s.mcpCall(ctx, "box", "s1", "task_spawn", args, false); !res.IsError || len(f.starts) != n {
		t.Fatalf("identical Notes prompt accepted: %+v starts=%d", res, len(f.starts))
	}
	// A narrowed prompt passes even when Notes and the candidate share background wording.
	args = json.RawMessage(`{"title":"x","prompt":"legacy notes: investigate the flaky queue; only inspect the retry path and return the root cause"}`)
	if res := s.mcpCall(ctx, "box", "s1", "task_spawn", args, false); res.IsError || len(f.starts) != n+1 {
		t.Fatalf("narrowed Notes prompt refused: %+v", res)
	}
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTaskSpawnUsesRoleAndKeepsCallerAuthority(t *testing.T) {
	store := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
	s, f, _ := spawnFixtureOn(t, "claude", "plan", store)
	ctx := context.Background()
	f.mu.Lock()
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "codex", Agent: "codex"})
	f.mu.Unlock()
	if err := store.PutSetting(ctx, "model_tiers", map[string]any{"tiers": map[string]models.ModelTier{
		"specialist": {Launcher: "codex", DisplayName: "Evidenced review", Prompt: "Include the evidence.", PermissionMode: "bypassPermissions"},
	}}); err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"title":"Review","prompt":"Check the report.","tier":"@specialist","effort":"high"}`)
	initial := len(startsOf(f))
	if _, err := s.taskSpawn(ctx, "box", "s1", args); err == nil || len(startsOf(f)) != initial {
		t.Fatalf("the default-off spawn accepted role arguments: %v", err)
	}
	if schema := string(s.spawnTools(ctx, "box", "s1")[0].InputSchema); strings.Contains(schema, `"tier"`) {
		t.Fatalf("the default-off spawn advertised a role: %s", schema)
	}
	setCollaborationRoles(t, s, true)
	reply, err := s.taskSpawn(ctx, "box", "s1", args)
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Session string                           `json:"session_id"`
		Launch  assistantwire.ResolvedLaunchWire `json:"launch"`
	}
	if err := json.Unmarshal([]byte(reply), &receipt); err != nil {
		t.Fatal(err)
	}
	starts := startsOf(f)
	start := starts[len(starts)-1]
	if start["launcher"] != "codex" || start["permission_mode"] != "plan" || start["cwd"] != "/code/app" {
		t.Fatalf("role dispatch did not preserve the parent's authority and directory: %+v", start)
	}
	prompt, _ := start["prompt"].(string)
	if !strings.Contains(prompt, "Include the evidence.\n\nCheck the report.") {
		t.Fatalf("role instruction missing or out of order in %q", prompt)
	}
	if receipt.Session != "s2" || receipt.Launch.Preset != "specialist" || receipt.Launch.RequestedPreset != "specialist" ||
		receipt.Launch.LegacyLauncher != "codex" || receipt.Launch.Effort != "high" {
		t.Fatalf("unexpected dispatch receipt: %s", reply)
	}
	if _, err := s.taskSpawn(ctx, "box", "s1", json.RawMessage(`{"title":"Review","prompt":"Check the report.","tier":"unknown-role"}`)); err == nil {
		t.Fatal("an unknown collaboration role started a child")
	}
	if len(startsOf(f)) != len(starts) {
		t.Fatal("a refused role reached the launcher")
	}
}

// A child task_spawn starts takes the model of its parent's original assignment while the parent still runs on that
// assignment's launcher (named, or the default one); a parent switched to another launcher, or one that is no agent of
// the assignment (the assignment belongs to another machine), passes on the model it reports.
func TestTaskSpawnModelFollowsTheAssignment(t *testing.T) {
	for _, tc := range []struct {
		name, agent, assigned, want string
		otherMachineAssignment      bool
	}{
		{"same launcher", "claude", "claude", "relay/model-x-1m", false},
		{"launcher switched", "codex", "claude", "upstream/model-x", false},
		{"default launcher", "claude", "", "relay/model-x-1m", false},
		// A first-layer caller whose persisted assignment belongs to another machine is not that assignment's
		// agent: model inheritance falls back to the parent session instead of the assignment's model (#11999).
		{"not the assignment's agent", "claude", "claude", "upstream/model-x", true}, // otherMachineAssignment
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := spawnFixture(t, tc.agent, "default")
			ctx := context.Background()
			if tc.assigned == "" {
				if got := s.models().StartLauncher(ctx, ""); got != "claude" {
					t.Fatalf("fixture default launcher = %q, want claude for the empty-assignment-launcher case", got)
				}
			}
			f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s1", Agent: tc.agent, Launcher: tc.agent,
				Cwd: "/code/app", PermissionMode: "default", Model: "upstream/model-x", Status: proto.StatusWorking})
			if err := s.patchPlanTask(ctx, todo.PlanID, 0, func(task *PlanTask) {
				task.Launcher, task.Model = tc.assigned, "relay/model-x-1m"
				if tc.otherMachineAssignment {
					task.Machine = "other-machine"
				}
			}); err != nil {
				t.Fatal(err)
			}
			res := s.mcpCall(ctx, "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
			if res.IsError {
				t.Fatal(res.Content)
			}
			if got := f.starts[len(f.starts)-1]["model"]; got != tc.want {
				t.Fatalf("child model = %v, want %s", got, tc.want)
			}
		})
	}
}

// Exercise the supervised call through the node start, including the distinction between a
// missing requested_model on an older node and an explicit launcher default on a newer one.
func TestTaskSpawnStartsWithTheParentsLaunchModel(t *testing.T) {
	const reply = "claude-opus-5-5"
	requested, launcherDefault := "relay/model-x-1m", ""
	row := proto.AgentModel{ID: "relay/model-x-1m", Resolved: reply}
	var gatewayRow proto.AgentModel
	if err := json.Unmarshal([]byte(`{"id":"relay/model-x-1m","resolved":"claude-opus-5-5","resolved_offered":true}`), &gatewayRow); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                   string
		requested              *string
		assignment             string
		assignmentDefault      bool
		otherMachineAssignment bool
		catalog                []proto.AgentModel
		want                   string
	}{
		{name: "node records the requested id", requested: &requested, want: requested},
		{name: "node records the launcher default", requested: &launcherDefault},
		{name: "older node uses the assignment launcher default", assignmentDefault: true},
		// A first-layer caller whose current assignment belongs to another machine is not that assignment's
		// agent, so its own requested model survives (#11999: keep this coverage on a non-spawned caller).
		{name: "non-assignment agent keeps its own request", requested: &requested, assignment: "relay/someone-else", otherMachineAssignment: true, want: requested},
		{name: "original assignment wins", requested: &requested, assignment: "relay/planned", want: "relay/planned"},
		{name: "older node reports a unique resolution", catalog: []proto.AgentModel{row}, want: row.ID},
		{name: "gateway independently lists the exact reply", catalog: []proto.AgentModel{gatewayRow}, want: reply},
		{name: "older node reports an offered id", catalog: []proto.AgentModel{row, {ID: reply}}, want: reply},
		{name: "two routes resolve to the same reply", catalog: []proto.AgentModel{row, {ID: "relay/other", Resolved: reply}}, want: reply},
		{name: "two context windows resolve to the same reply", catalog: []proto.AgentModel{row, {ID: row.ID + "[1m]", Resolved: reply}}, want: reply},
		{name: "dynamic tier is not an exact source", catalog: []proto.AgentModel{{ID: "opusplan", Resolved: reply}}, want: reply},
		{name: "only native default is reported", catalog: []proto.AgentModel{{ID: "default", Resolved: reply, Default: true}}, want: reply},
		{name: "model list unknown", want: reply},
		{name: "model absent from the list", catalog: []proto.AgentModel{{ID: "unrelated"}}, want: reply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := spawnFixtureOn(t, "claude", "plan", &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}})
			ctx := context.Background()
			setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.claude", Model: "an-unrelated-task-default", Effort: "low"})
			f.agentModels = map[string][]proto.AgentModel{"claude": tc.catalog}
			f.setSessions("box", proto.Session{SessionID: "s1", Agent: "claude", Launcher: "claude", Cwd: "/code/app",
				PermissionMode: "plan", Model: reply, RequestedModel: tc.requested, Effort: "high", Status: proto.StatusWorking})
			if err := s.patchPlanTask(ctx, todo.PlanID, 0, func(task *PlanTask) {
				task.Launcher, task.Model = "claude", tc.assignment
				task.LauncherDefaultModel = tc.assignmentDefault
				if tc.otherMachineAssignment {
					task.Machine = "other-machine"
				}
			}); err != nil {
				t.Fatal(err)
			}
			res := s.mcpCall(ctx, "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
			if res.IsError {
				t.Fatal(res.Content)
			}
			start := f.starts[len(f.starts)-1]
			if got, _ := start["model"].(string); got != tc.want || start["launcher"] != "claude" || start["permission_mode"] != "plan" {
				t.Fatalf("child model=%q launcher=%v permissions=%v; want %q, claude, plan", got, start["launcher"], start["permission_mode"], tc.want)
			}
			if tc.assignmentDefault || tc.requested == &launcherDefault {
				want := map[string]any{}
				if err := s.models().FinishModel(ctx, "agent.new", want, ModelBinding{Provider: "launcher.claude", Effort: "high"}); err != nil {
					t.Fatal(err)
				}
				ordinary := map[string]any{"launcher": "claude", "effort": "high"}
				if err := s.models().ApplyModel(ctx, "agent.new", ordinary); err != nil {
					t.Fatal(err)
				}
				if start["model"] != nil || start["effort"] != "high" || start["model_fingerprint"] != want["model_fingerprint"] ||
					ordinary["model"] != "an-unrelated-task-default" || ordinary["model_fingerprint"] == start["model_fingerprint"] {
					t.Fatalf("launcher default start %+v, expected fingerprint %v; ordinary start %+v", start, want["model_fingerprint"], ordinary)
				}
			}
		})
	}
}

func TestTaskSpawnKeepsExactGatewayID(t *testing.T) {
	const name, reply, route = "test-relay", "upstream/model-x", "relay/model-x-1m"
	modelList := []proto.ProviderModel{{ID: reply}}
	presetModels := []extwire.ProviderModel{{ID: reply}}
	for _, tc := range []struct {
		name, kind, presetKind string
		models                 []proto.ProviderModel
	}{
		{name: "provider catalog", kind: "launcher", models: modelList},
		{name: "Messages API catalog", kind: "api", models: modelList},
		{name: "associated launcher preset", kind: "launcher", presetKind: "launcher"},
		{name: "associated Messages API preset", kind: "api", presetKind: "api"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, f, todo := spawnFixtureOn(t, name, "plan", &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}})
			provider := models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: name, Kind: tc.kind, API: "messages",
				BaseURL: "https://relay.example.invalid", Models: tc.models}}
			if tc.presetKind != "" {
				provider.Preset = "plugin/relay"
				f.presets = []models.LauncherPreset{{ID: provider.Preset, Kind: tc.presetKind, API: "messages", Models: presetModels}}
			}
			putLaunchers(t, s, provider)
			if tc.kind == "api" {
				f.launcherList = append(f.launcherList, proto.Launcher{Name: "claude", Agent: "claude", Source: "zshrc"})
			} // #40806: API gateway launcher is not the machine's own CLI
			f.agentModels = map[string][]proto.AgentModel{name: {{ID: route, Resolved: reply}}}
			f.setSessions("box", proto.Session{SessionID: "s1", Agent: "claude", Launcher: name, Cwd: "/code/app", PermissionMode: "plan", Host: "herdr", Model: reply, Status: proto.StatusWorking})
			if err := s.patchPlanTask(ctx, todo.PlanID, 0, func(p *PlanTask) { p.Launcher, p.Model = name, "" }); err != nil {
				t.Fatal(err)
			}
			result := s.mcpCall(ctx, "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
			if result.IsError {
				t.Fatal(result.Content)
			}
			start := f.starts[len(f.starts)-1]
			if start["model"] != reply || start["launcher"] != name || start["permission_mode"] != "plan" {
				t.Fatalf("session.start model=%v, launcher=%v, permission=%v", start["model"], start["launcher"], start["permission_mode"])
			}
		})
	}
}

func TestTaskSpawnAmbiguousContinuationAssignmentStaysReadOnly(t *testing.T) {
	s, f, todo := spawnFixture(t, "codex", "")
	ctx := context.Background()
	if err := s.patchPlanTask(ctx, todo.PlanID, 0, func(task *PlanTask) { task.TodoID = "" }); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"continuation-a", "continuation-b"} {
		plan := &TaskPlan{ID: id, Conversation: todo.Origin, State: planStarted,
			Tasks: []PlanTask{{TodoID: todo.ID, Machine: "box", Permission: "bypassPermissions"}}}
		if err := s.savePlan(ctx, plan); err != nil {
			t.Fatal(err)
		}
	}
	res := s.mcpCall(ctx, "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
	if res.IsError {
		t.Fatal(res.Content)
	}
	if got := f.starts[len(f.starts)-1]["permission_mode"]; got != "plan" {
		t.Fatalf("ambiguous current assignments elevated the child to %v", got)
	}
	if _, _, _, err := s.remedyOf(ctx, todo.ID); !errors.Is(err, errTaskNotInPlan) {
		t.Fatalf("ambiguous current assignments did not fail retry/remedy closed: %v", err)
	}
}

func TestTaskSpawnAllowsLegacyWorkTrust(t *testing.T) {
	s, f, _ := spawnFixture(t, "codex", "plan")
	waitFor(t, "leader dispatch to finish before replacing devices", func() bool { return s.taskStarting.Load() == 0 })
	f.setHello(func(h *Hello) { h.Assistant.WorkMachines = []string{"box"} })
	delegationMachineTrust(t, s, "box", "work")
	s.devs.(*fleetDevs).setSessions("box", f.sessions["box"])
	ctx := context.Background()
	n := len(f.starts)
	if !toolListed(s.sessionMCPTools(ctx, "box", "s1", false, false), "task_spawn") {
		t.Fatal("legacy work-trust computer did not list task_spawn")
	}
	if res := s.mcpCall(ctx, "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false); res.IsError || len(f.starts) != n+1 {
		t.Fatalf("legacy work-trust dispatch failed: %+v starts=%d", res, len(f.starts))
	}
}

func TestTaskSpawnFailureDoesNotLeaveAnUntrackedChild(t *testing.T) {
	for _, fail := range []string{"start", "task-closed"} {
		t.Run(fail, func(t *testing.T) {
			s, f, todo := spawnFixture(t, "codex", "plan")
			if fail == "start" {
				f.failStart = errors.New("start refused")
			} else {
				f.onStart = func(_ *fakeHub, _ map[string]any) {
					s.todos.mu.Lock()
					now := time.Now()
					s.todos.todos[todo.ID].DoneAt = &now
					s.todos.mu.Unlock()
				}
			}
			res := s.mcpCall(context.Background(), "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
			if !res.IsError || len(onlyTodo(s).Agents) != 1 {
				t.Fatalf("failed start/link not reported: %+v", res)
			}
			if fail == "task-closed" && !strings.Contains(res.Content[0].Text, "was not linked") {
				t.Fatalf("child cleanup not reported: %+v", res)
			}
			if fail == "task-closed" && countDeviceCalls(f, "box", deviceSessionStop) == 0 {
				t.Fatal("unlinked child was not stopped")
			}
		})
	}
}

func TestNativeSidecarAncestryAloneDoesNotLinkATodo(t *testing.T) {
	s, _, todo := spawnFixture(t, "codex", "plan")
	s.autoLinkTodos("box", []proto.Session{{SessionID: "sidecar", Agent: "codex", IsSubagent: true,
		ParentSessionID: "s1", RootSessionID: "s1", Cwd: "/code/app"}})
	if len(onlyTodo(s).Agents) != 1 {
		t.Fatal("display ancestry silently became task membership")
	}
	s.autoLinkTodos("box", []proto.Session{{SessionID: "tracked", Agent: "codex",
		SpawnFrom: todo.ID + "@box/s1", Cwd: "/code/app"}})
	if a := onlyTodo(s).Agents; len(a) != 2 || a[1].Source != "spawned" || a[1].Via != "box/s1" {
		t.Fatalf("explicit spawned marker was not attributed: %+v", a)
	}
}

func TestTaskSpawnCodexEffortSkipsParentRouteNotice(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mode         string
		wantFallback any
	}{
		{name: "plan", mode: "plan", wantFallback: nil},
		{name: "bypassPermissions", mode: "bypassPermissions", wantFallback: proto.CodexFallbackAnnounced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, f, todo := spawnFixture(t, "codex", tc.mode)
			f.setSessions("box", proto.Session{
				MachineID: "box", SessionID: "s1", Agent: "codex", Launcher: "codex",
				Cwd: "/code/app", PermissionMode: tc.mode, Effort: "high", Status: proto.StatusWorking,
			})
			beforeStarts := len(startsOf(f))
			f.onStart = func(f *fakeHub, params map[string]any) {
				f.failStart = nil
				if params["codex_effort_fallback"] == proto.CodexFallbackNotify {
					f.failStart = &rpc.Error{Code: proto.CodeCodexEffortTerminal}
				}
			}
			res := s.mcpCall(ctx, "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
			if res.IsError {
				t.Fatalf("task_spawn failed: %+v", res.Content)
			}
			added := startsOf(f)[beforeStarts:]
			if len(added) != 1 {
				t.Fatalf("expected single start without preflight refusal, got %d (%v)", len(added), added)
			}
			if added[0]["codex_effort_fallback"] != tc.wantFallback {
				t.Fatalf("codex_effort_fallback=%v, want %v", added[0]["codex_effort_fallback"], tc.wantFallback)
			}
			for _, conv := range []string{todo.Origin, todo.Supervision.Supervisor} {
				if conv == "" {
					continue
				}
				items, err := s.rawFeed(ctx, conv, time.Time{})
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range items {
					if item.Kind == feedNotice && item.Ref == todo.ID {
						t.Fatalf("%s: spawned subagent emitted parent codex notice: %+v", conv, item)
					}
				}
			}
		})
	}
}
