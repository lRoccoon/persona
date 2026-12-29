//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// The apps put a todo in a knowledge-base project and take it out (#2581): by slug or name (a merged project's name
// leads to the one it went into), kept by other edits, cleared by "", refused when no project has that name; a todo
// without one has no project field at all, so older apps read the same JSON.
func TestTodoProjectAPI(t *testing.T) {
	projectStores(t, func(t *testing.T, e *todoEnv) {
		var res struct{ Todo Todo }
		_ = json.Unmarshal(e.must("POST", "/api/v1/todos", `{"title":"Weekly digest","project":"社群运营"}`).Body.Bytes(), &res)
		id := res.Todo.ID
		if res.Todo.Project != "社群运营" {
			t.Fatalf("created: %+v", res.Todo)
		}
		if got, _ := e.todo(id); got.Project != "社群运营" {
			t.Fatalf("listed: %+v", got)
		}

		e.must("PATCH", "/api/v1/todos/"+id, `{"title":"Weekly digest, part two"}`)
		if got, _ := e.todo(id); got.Project != "社群运营" || got.Title != "Weekly digest, part two" {
			t.Fatalf("a title edit moved it: %+v", got)
		}
		e.must("PATCH", "/api/v1/todos/"+id, `{"project":"诊断能力"}`)
		if got, _ := e.todo(id); got.Project != "诊断能力" {
			t.Fatalf("moved: %+v", got)
		}
		e.must("PATCH", "/api/v1/todos/"+id, `{"project":"社区运营"}`)
		if got, _ := e.todo(id); got.Project != "社群运营" {
			t.Fatalf("by a merged project's name: %+v", got)
		}
		if w := e.do("PATCH", "/api/v1/todos/"+id, `{"project":"no such area"}`); w.Code != http.StatusBadRequest ||
			!strings.Contains(w.Body.String(), "no knowledge-base project") {
			t.Fatalf("unknown project: %d %s", w.Code, w.Body)
		}
		if got, _ := e.todo(id); got.Project != "社群运营" {
			t.Fatalf("a refused edit changed it: %+v", got)
		}
		if w := e.do("POST", "/api/v1/todos", `{"title":"Elsewhere","project":"no such area"}`); w.Code != http.StatusBadRequest {
			t.Fatalf("created in an unknown project: %d %s", w.Code, w.Body)
		}
		e.must("PATCH", "/api/v1/todos/"+id, `{"project":""}`)
		if got, _ := e.todo(id); got.Project != "" {
			t.Fatalf("cleared: %+v", got)
		}

		plain := e.create("Water the plants")
		body := e.must("GET", "/api/v1/todos", "").Body.String()
		var raw struct{ Todos []map[string]any }
		_ = json.Unmarshal([]byte(body), &raw)
		for _, td := range raw.Todos {
			if _, has := td["project"]; has {
				t.Fatalf("a todo without a project has the field: %v (%s)", td, plain.ID)
			}
		}
	})
}

// The assistant's tools set, show, filter by and clear a todo's project; an unknown one is refused with what to do.
func TestTodoProjectTools(t *testing.T) {
	projectStores(t, func(t *testing.T, e *todoEnv) {
		res, err := e.tool("todo_create", map[string]any{"title": "Reply to the group", "project": "社群运营"})
		if err != nil || !strings.Contains(res, "project 社群运营") {
			t.Fatalf("create: %s %v", res, err)
		}
		id := idIn(t, res)
		other, err := e.tool("todo_create", map[string]any{"title": "Read the crash report"})
		if err != nil || strings.Contains(other, "project") {
			t.Fatalf("create without: %s %v", other, err)
		}
		if _, err := e.tool("todo_create", map[string]any{"title": "Nowhere", "project": "社群运营二"}); err == nil ||
			!strings.Contains(err.Error(), "kb_list") {
			t.Fatalf("unknown project: %v", err)
		}

		list, err := e.tool("todo_list", map[string]any{"project": "社群运营"})
		if err != nil || !strings.Contains(list, id) || strings.Contains(list, idIn(t, other)) {
			t.Fatalf("filtered: %s %v", list, err)
		}
		if res, err := e.tool("todo_update", map[string]any{"id": idIn(t, other), "project": "诊断能力"}); err != nil ||
			!strings.Contains(res, "project 诊断能力") {
			t.Fatalf("update: %s %v", res, err)
		}
		if res, err := e.tool("todo_update", map[string]any{"id": id, "project": ""}); err != nil || strings.Contains(res, "project") {
			t.Fatalf("cleared: %s %v", res, err)
		}
		if got, _ := e.todo(id); got.Project != "" {
			t.Fatalf("cleared, read back: %+v", got)
		}
	})
}

// A task_plan task names its project; the todo the task becomes is in it.
func TestTaskPlanProject(t *testing.T) {
	synctest.Test(t, taskPlanProject)
}

func taskPlanProject(t *testing.T) {
	f := newFakeHub()
	f.sessions["box"] = nil
	f.ownModels = true
	f.hello.KB = &KBSettings{}
	// no database (plans live in memory), a knowledge base of its own
	s := withSettings(t, f, New(Options{Hub: f, Logf: testLogf(t), KB: &knowledge.Options{Dir: t.TempDir()}}))
	t.Cleanup(s.knowledge.End)
	if _, err := kbEng(t, s).Apply(kb.KindProject, "诊断能力", kb.Update{Name: "诊断能力", Kind: "long"}); err != nil {
		t.Fatal(err)
	}
	task := readonlyTestTask("")
	task.Project = "no such area"
	if _, err := s.toolTaskPlan(context.Background(), "conv1", readonlyTaskArgs(t, task)); err == nil ||
		!strings.Contains(err.Error(), "task 1") {
		t.Fatalf("unknown project: %v", err)
	}
	task.Project = "诊断能力"
	if _, err := s.toolTaskPlan(context.Background(), "conv1", readonlyTaskArgs(t, task)); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	if todo := onlyTodo(s); todo.Project != "诊断能力" || todo.Origin != "conv1" || len(todo.Agents) != 1 {
		t.Fatalf("task's todo = %+v", todo)
	}
}

// A finished task in a project of its own writes its outcome to that project's timeline, not to the one its agent's
// directory belongs to; with its project gone, to that one as before.
func TestTaskOutcomeGoesToTheTodosProject(t *testing.T) {
	s, f, todo := outcomeEnv(t, todoTestDB(t), outcomeReply)
	f.outcome = `{"outcome":"修好登录页横屏崩溃","links":[]}`
	e := kbEng(t, s)
	if _, err := e.Apply(kb.KindProject, "诊断能力", kb.Update{Name: "诊断能力", Kind: "long"}); err != nil {
		t.Fatal(err)
	}
	slug := "诊断能力"
	moved, err := s.editTodo(context.Background(), todo.ID, db.TodoEdit{Project: &slug})
	if err != nil {
		t.Fatal(err)
	}
	s.recordTaskOutcome(moved, time.Now().UTC())
	if log := e.Store.Log("诊断能力", 10); len(log) != 1 || !strings.Contains(log[0], "结论：修好登录页横屏崩溃") {
		t.Fatalf("its project's log = %v", log)
	}
	if log := e.Store.Log("天气-app", 10); len(log) != 0 {
		t.Fatalf("the directory's project got it too: %v", log)
	}

	gone := moved
	gone.Project = "删掉的项目"
	if got := s.outcomeProjects(context.Background(), e, gone, []outcomeAgent{{MachineID: "box", Cwd: "/code/weather/ios"}}); len(got) != 1 || got[0].Slug != "天气-app" {
		t.Fatalf("with its project gone: %v", got)
	}
}

func TestAcceptedOutcomeDirectionOwnershipSettlementAndPrivacy(t *testing.T) {
	ctx, doneAt := context.Background(), time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	s, f, todo := outcomeEnv(t, todoTestDB(t), outcomeReply)
	e := kbEng(t, s)
	_, _ = e.Apply(kb.KindProject, "社群运营", kb.Update{Name: "社群运营", Kind: "long"})
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "conv1", []string{"lead_dir"} })
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "conv1", Title: "Persona", Assistant: true}, proto.Session{MachineID: "server", SessionID: "lead_dir", Title: "Direction", Assistant: true}, proto.Session{MachineID: "server", SessionID: "conv_health", Title: "Health", Assistant: true, Space: SpaceHealth})
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		m["lead_dir"] = &directionowner.Direction{MachineID: "server", Project: "社群运营", By: directionowner.ByUser}
	})
	todo.Project, todo.Agents, todo.Supervision = "", []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/scratch/unrelated"}}, &Supervision{Supervisor: "lead_dir", Reviews: []TaskReview{{At: doneAt, Verdict: reviewAccepted, Note: "Verified with tests"}}}
	putTodo(s, todo)
	_ = e.AppendProjectMemoryBatch("社群运营", []kb.ProjectMemoryRecord{
		{ID: todo.ID + "/s1/1/0/decision/1", TodoID: todo.ID, Agent: "s1", Type: kb.ProjectMemoryDecision, Question: "Retry mode", Decision: "Bounded backoff", Reason: "Prevent storms", Verification: kb.ProjectMemoryAgentReported, RecordedAt: "2026-12-08T03:00:00Z"},
		{ID: todo.ID + "/s1/1/0", TodoID: todo.ID, Agent: "s1", Type: kb.ProjectMemoryOutcome, Conclusion: "Draft cache fix", Verification: kb.ProjectMemoryAgentReported, RecordedAt: "2026-12-08T03:00:00Z"},
	})
	f.outcome = `{"outcome":"Verified cache fix","links":["https://github.com/o/r/pull/9"],"pitfalls":["Check nil store"]}`
	s.recordTaskOutcome(todo, doneAt)
	if log := e.Store.Log("社群运营", 10); len(log) != 1 || !strings.Contains(log[0], "Verified cache fix") || len(e.Store.Log("天气-app", 10)) != 0 {
		t.Fatalf("logs: dir=%v other=%v", log, e.Store.Log("天气-app", 10))
	}
	block, _ := s.projectContextForTodoSlugs(ctx, "box", "/scratch/unrelated", Todo{Supervision: &Supervision{Supervisor: "lead_dir"}})
	if !strings.Contains(block, "Verified cache fix") || !strings.Contains(block, "Bounded backoff") || !strings.Contains(block, "Check nil store") || !strings.Contains(block, "accepted") || strings.Contains(block, " · agent_reported") {
		t.Fatalf("dispatch block after acceptance:\n%s", block)
	}
	s.tasks.mu.Lock()
	s.tasks.outcomes = nil
	s.tasks.mu.Unlock()
	s.recordTaskOutcome(todo, doneAt)
	// Health space and NoKBWrite-only track still read their own outcome (one model call each), but write no log.md or memory.jsonl.
	privTodo, _ := s.createTodo(ctx, "Secret lab audit", "", "conv_health", "")
	privTodo.Agents, privTodo.Supervision = []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/code/weather/ios"}}, &Supervision{Supervisor: "lead_dir", Reviews: []TaskReview{{At: doneAt, Verdict: reviewAccepted}}}
	putTodo(s, privTodo)
	s.recordTaskOutcome(privTodo, doneAt)
	if len(f.outcomeAsked) != 2 || len(e.Store.Log("天气-app", 10)) != 0 {
		t.Fatalf("replay/health leaked: model=%d log=%v", len(f.outcomeAsked), e.Store.Log("天气-app", 10))
	}
	f2 := newFakeHub().withMachine()
	f2.setSessions("server", proto.Session{MachineID: "server", SessionID: "conv_nokb", Title: "NoKB", Assistant: true, Space: "qa-no-kb"})
	f2.setSessions("box", proto.Session{MachineID: "box", SessionID: "s1", Cwd: "/code/weather/ios", Status: proto.StatusDone, LastText: outcomeReply})
	s2 := newKBServiceOn(t, f2, &trackRegistryStore{memStore: &memStore{}, rows: []db.Track{{Slug: "qa-no-kb", Kind: trackKindSpace, Template: trackTemplateSpace, ConfigOverride: json.RawMessage(`{"usage":[{"scene":"kb_write","category":"*","rule":"deny"}]}`)}}})
	e2 := kbEng(t, s2)
	_, _ = e2.Apply(kb.KindProject, "天气-app", kb.Update{Dirs: []string{"box:/code/weather"}})
	t2, _ := s2.createTodo(ctx, "NoKB track task", "", "conv_nokb", "")
	t2.Agents, t2.Supervision = []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/code/weather/ios"}}, &Supervision{Supervisor: "conv_nokb", Reviews: []TaskReview{{At: doneAt, Verdict: reviewAccepted}}}
	putTodo(s2, t2)
	s2.recordTaskOutcome(t2, doneAt)
	if len(f2.outcomeAsked) != 1 || len(e2.Store.Log("天气-app", 10)) != 0 || len(e2.ProjectMemory("天气-app", 10)) != 0 {
		t.Fatalf("NoKBWrite track leaked model=%d log=%v mem=%v", len(f2.outcomeAsked), e2.Store.Log("天气-app", 10), e2.ProjectMemory("天气-app", 10))
	}
}

func TestDirectionForTodoAndProjectPrecedence(t *testing.T) {
	s, ctx := projectEnv(t, nil).s, context.Background()
	e := kbEng(t, s)
	other, _ := e.Store.Project("诊断能力")
	other.Dirs = []string{"box:/code/other"}
	_ = e.Store.PutProject(other)
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main", []string{"lead"} })
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		m["lead"] = &directionowner.Direction{Project: "社群运营", By: directionowner.ByUser}
	})

	worker := Todo{ID: "worker", Supervision: &Supervision{Supervisor: "lead"}}
	if id, d, ok := s.directionForTodo(ctx, worker); !ok || id != "lead" || d.Project != "社群运营" {
		t.Fatalf("direct direction = %q, %+v, %v", id, d, ok)
	}
	leader := Todo{ID: "leader-task", Supervision: &Supervision{Supervisor: "lead"},
		Agents: []TodoAgent{{MachineID: "box", SessionID: "leader1", Source: sourceLeader}}}
	putTodo(s, leader)
	worker.Supervision.Supervisor = leaderRef("box", "leader1")
	putTodo(s, worker)
	if err := s.superviseTodo(ctx, worker.ID, worker.Supervision.Supervisor, nil, 0); err != nil || s.todoForPlanContext(&PlanTask{TodoID: worker.ID}).DirectionID != "lead" {
		t.Fatalf("task-leader supervision did not store its direction: %v", err)
	}
	worker.Project = "诊断能力"
	if got := s.projectsForTask(ctx, e, worker, "box", "/code/other"); len(got) != 1 || got[0].Slug != "诊断能力" {
		t.Fatalf("todo.Project must beat direction and cwd: %+v", got)
	}
	worker.Project = ""
	if got := s.projectsForTask(ctx, e, worker, "box", "/code/other"); len(got) != 1 || got[0].Slug != "社群运营" {
		t.Fatalf("direction must beat cwd: %+v", got)
	}
	setSettings(t, s, func(v *Settings) { v.Leaders = nil })
	if _, _, ok := s.directionForTodo(ctx, worker); ok {
		t.Fatal("a former leader must not provide a direction")
	}
	if got := s.projectsForTask(ctx, e, worker, "box", "/code/other"); len(got) != 1 || got[0].Slug != "诊断能力" {
		t.Fatalf("cwd fallback = %+v", got)
	}
}

func TestPlanContextUsesCurrentTodoProject(t *testing.T) {
	env := projectEnv(t, nil)
	putTodo(env.s, Todo{ID: "worker", Project: "诊断能力", Supervision: &Supervision{Supervisor: "lead"}})
	got := env.s.todoForPlanContext(&PlanTask{TodoID: "worker", Project: "社群运营"})
	if got.Project != "诊断能力" {
		t.Fatalf("a stale plan project overrode the live todo: %+v", got)
	}
}

func TestDirectionForTodoRejectsAmbiguousLeaderHistory(t *testing.T) {
	env := projectEnv(t, nil)
	s := env.s
	ctx := context.Background()
	e := kbEng(t, s)
	other, _ := e.Store.Project("诊断能力")
	other.Dirs = []string{"box:/code/other"}
	if err := e.Store.PutProject(other); err != nil {
		t.Fatal(err)
	}
	setSettings(t, s, func(v *Settings) { v.Main = "main"; v.Leaders = []string{"lead-a", "lead-b"} })
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		m["lead-a"] = &directionowner.Direction{Project: "社群运营", By: directionowner.ByUser}
		m["lead-b"] = &directionowner.Direction{Project: "诊断能力", By: directionowner.ByUser}
	})
	released := time.Now()
	putTodo(s, Todo{ID: "old-leader", Supervision: &Supervision{Supervisor: "lead-a"},
		Agents: []TodoAgent{{MachineID: "box", SessionID: "leader1", Source: sourceLeader, ReleasedAt: &released}}})
	putTodo(s, Todo{ID: "current-leader", Supervision: &Supervision{Supervisor: "lead-b"},
		Agents: []TodoAgent{{MachineID: "box", SessionID: "leader1", Source: sourceLeader}}})
	worker := Todo{ID: "worker", Supervision: &Supervision{Supervisor: leaderRef("box", "leader1")}}
	if _, _, ok := s.directionForTodo(ctx, worker); ok {
		t.Fatal("two different leader directions must not be chosen by map order")
	}
	if got := s.projectsForTask(ctx, e, worker, "box", "/code/other"); len(got) != 1 || got[0].Slug != "诊断能力" {
		t.Fatalf("ambiguous direction must leave the cwd fallback: %+v", got)
	}
}

// A conversation put in a knowledge-base project hands its project down (#31854): todo_create without a project
// inherits it, an explicit project still wins, the Tasks board's "By project" groups the to-do under it, and an
// unbound conversation inherits nothing.
func TestConversationProjectInheritedByTodoCreate(t *testing.T) {
	projectStores(t, func(t *testing.T, e *todoEnv) {
		if _, changed, err := e.s.convProjects.Bind(t.Context(), convProjectHost{e.s}, "server", "conv1", "社区运营", titleByUser); err != nil || !changed {
			t.Fatalf("bind: %v %v", changed, err)
		}
		if got := e.s.convProjects.Project(t.Context(), e.s.store(), "conv1"); got != "社群运营" {
			t.Fatalf("a merged project's name binds to the one it went into, got %q", got)
		}

		res, err := e.tool("todo_create", map[string]any{"title": "Draft the weekly post"})
		if err != nil || !strings.Contains(res, "project 社群运营") {
			t.Fatalf("inherited: %s %v", res, err)
		}
		res, err = e.tool("todo_create", map[string]any{"title": "Check the probe", "project": "诊断能力"})
		if err != nil || !strings.Contains(res, "project 诊断能力") {
			t.Fatalf("explicit project: %s %v", res, err)
		}

		list := readTodoBoardForTest(t, e)
		if list.Board == nil {
			t.Fatal("no board")
		}
		grouped := map[string]int{}
		for _, g := range list.Board.ProjectGroups {
			grouped[g.Project] += len(g.TodoIds)
		}
		if grouped["社群运营"] != 1 || grouped["诊断能力"] != 1 {
			t.Fatalf("board project groups: %+v", list.Board.ProjectGroups)
		}

		if _, changed, err := e.s.convProjects.Bind(t.Context(), convProjectHost{e.s}, "server", "conv1", "", titleByUser); err != nil || !changed {
			t.Fatalf("unbind: %v %v", changed, err)
		}
		res, err = e.tool("todo_create", map[string]any{"title": "Water the plants"})
		if err != nil || strings.Contains(res, "project ") {
			t.Fatalf("an unbound conversation inherited a project: %s %v", res, err)
		}
	})
}

// conversation_tags_set binds and unbinds a conversation's project, alone or with its tags; conversations_list shows it.
func TestConversationProjectTool(t *testing.T) {
	e := projectEnv(t, nil)
	e.f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	res, err := e.tool("conversation_tags_set", map[string]any{"id": "conv1", "project": "诊断能力"})
	if err != nil || !strings.Contains(res, "project 诊断能力") {
		t.Fatalf("bind: %s %v", res, err)
	}
	if res, err = e.tool("conversations_list", map[string]any{}); err != nil || !strings.Contains(res, "project: 诊断能力") {
		t.Fatalf("list: %s %v", res, err)
	}
	if res, err = e.tool("conversation_tags_set", map[string]any{"id": "conv1", "tags": []string{"ops"}, "project": ""}); err != nil ||
		!strings.Contains(res, "no project") || !strings.Contains(res, "ops") {
		t.Fatalf("tags and unbind: %s %v", res, err)
	}
	if _, err = e.tool("conversation_tags_set", map[string]any{"id": "conv1"}); err == nil {
		t.Fatal("neither tags nor project was accepted")
	}
}

// A task_plan task that names no project goes in the planning conversation's project (#31854).
func TestTaskPlanInheritsConversationProject(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeHub()
		f.sessions["box"] = nil
		f.ownModels = true
		f.hello.KB = &KBSettings{}
		s := withSettings(t, f, New(Options{Hub: f, Logf: testLogf(t), KB: &knowledge.Options{Dir: t.TempDir()}}))
		t.Cleanup(s.knowledge.End)
		if _, err := kbEng(t, s).Apply(kb.KindProject, "诊断能力", kb.Update{Name: "诊断能力", Kind: "long"}); err != nil {
			t.Fatal(err)
		}
		s.convProjects.Install(map[string]string{"conv1": "诊断能力"})
		if _, err := s.toolTaskPlan(context.Background(), "conv1", readonlyTaskArgs(t, readonlyTestTask(""))); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if todo := onlyTodo(s); todo.Project != "诊断能力" || todo.Origin != "conv1" {
			t.Fatalf("task's todo = %+v", todo)
		}
	})
}
