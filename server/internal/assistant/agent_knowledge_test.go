//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/kbtools/kbtoolstest"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDispatchedAgentKnowledge(t *testing.T) {
	ctx := t.Context()
	archive := t.TempDir()
	hub := newFakeHub()
	devs := newFleetDevs()
	devs.add("mac", "Computer")
	hub.hello.Assistant.MachineID = "mac"
	hub.hello.Assistant.Machines = []string{"mac", "work"}
	hub.devices = []Device{{ID: "mac", Home: "/home/u"}, {ID: "work"}}
	hub.hello.KB = &assistantwire.KBSettings{}
	hub.hello.Assistant.WorkMachines = []string{"work"}
	store := &memStore{}
	s := withSettings(t, hub, New(Options{
		Hub: hub, Devices: devs, Store: func() Store { return store },
		Logf: testLogf(t), KB: &knowledge.Options{Dir: archive},
	}))
	t.Cleanup(s.knowledge.End)

	task, err := s.createTodo(ctx, "Cross-project lookup", "", "assistant-session", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, machine := range []string{"mac", "work"} {
		if err := s.linkTodoAgent(ctx, task.ID, machine, "worker", task.Title, "/code/app", "codex"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.guestSet(ctx, "mac", "worker-guest", []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead}); err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, task.ID, "mac", "worker-guest", task.Title, "/code/app", "codex"); err != nil {
		t.Fatal(err)
	}

	call := func(t *testing.T, machine, session, name string, args map[string]string) proto.ToolResult {
		raw, _ := json.Marshal(args)
		return platformtest.MCPCall(t, ctx, s.NodeRequest, machine, session, name, string(raw), false)
	}
	write := platformtest.ArchiveWriter(archive)

	const query = "synthesis"
	find := func(t *testing.T, args map[string]string) proto.ToolResult {
		return call(t, "mac", "worker", assistantwire.KBAgentSearch, args)
	}
	kbtoolstest.AssertWorkerTools(t, platformtest.ToolNames(t, ctx, s.NodeRequest, "mac", "worker", false), agentKnowledgeToolNames)

	t.Run("disabled memory preserves tool discovery and arguments", func(t *testing.T) {
		base := localizedMCPTools(toolsNamed([]string{assistantwire.KBAgentSearch}), s.toolLanguage(ctx))[0]
		kbtoolstest.AssertMemoryOffTools(t, s.Tools(ctx), s.sessionMCPTools(ctx, "mac", "worker", false, false), base)
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query, "extra": "ignored"}), `{"paths":[],"truncated":false}`)
	})

	t.Run("worker switch without a primary keeps legacy search", func(t *testing.T) {
		old := s.settings(ctx).AgentMemorySearch
		setSettings(t, s, func(v *Settings) { v.AgentMemorySearch = new(true) })
		defer setSettings(t, s, func(v *Settings) { v.AgentMemorySearch = old })
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query, "extra": "ignored"}), `{"paths":[],"truncated":false}`)
	})
	t.Run("publish, search, read and revoke", func(t *testing.T) {
		defer setSettings(t, s, func(v *Settings) { v.AgentBackgroundSearch = nil })
		kbtoolstest.CheckPublishedNotes(t, archive, agentKnowledgeToolNames, func() {
			setSettings(t, s, func(v *Settings) { v.AgentBackgroundSearch = new(true) })
		}, func(machine, session string) []string {
			return platformtest.ToolNames(t, ctx, s.NodeRequest, machine, session, false)
		}, call)
	})
	t.Run("worker ownership", func(t *testing.T) {
		old := s.ext
		defer func() { s.ext = old }()
		reader := &kbtoolstest.WorkerReader{}
		s.ext = reader
		reader.Load(t, ctx, s.knowledge, s.toolKB)
		if got := resultText(find(t, map[string]string{"query": query, "scope": "memory"})); strings.Contains(got, "synthesis") {
			t.Fatal(got)
		}
		setSettings(t, s, func(v *Settings) { v.MachineID = "mac"; v.AgentMemorySearch = new(true); v.Main = "main" })
		write(t, "projects/example/meta.json", `{"slug":"example"}`)
		env := todoEventEnv{todoEnv: &todoEnv{t: t, s: s, f: hub}}
		env.leaders(task.Origin, "scoped", "worker-guest")
		reader.CheckBoundOpenings(t, archive, s.knowledge, func(tc kbtoolstest.OpeningCase) *memoryapp.Dispatch {
			s.origins.mu.Lock()
			s.origins.m[tc.Source] = &convOrigin{Origin: tc.Kind, MachineID: "mac", Visitor: tc.Visitor}
			s.origins.mu.Unlock()
			s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "mac", SessionID: tc.Source, Space: tc.Space}})
			if space, known := s.conversationSpace(ctx, tc.Source); !known || space != tc.Space {
				t.Fatalf("unexpected source space %q known=%t", space, known)
			}
			s.todos.mu.Lock()
			td := s.todos.todos[task.ID]
			td.Origin, td.Project, td.InboxItem = tc.Source, tc.Project, tc.Inbox
			s.todos.mu.Unlock()
			c := ctx
			if tc.Outward {
				c = withOutwardReader(c)
			}
			bind := func(slug string) {
				editDirections(t, s, func(m map[string]*directionowner.Direction) {
					m[tc.Source] = &directionowner.Direction{Project: slug, By: directionowner.ByUser, MachineID: "mac"}
				})
			}
			if tc.Bound != "" {
				bind(tc.Bound)
			}
			setSettings(t, s, func(v *Settings) {
				v.MemoryApplicability, v.MemoryHandoffStanding = new(tc.Bound != ""), new(tc.Bound != "")
			})
			plan := PlanTask{Cwd: "/unmatched", Title: query, Prompt: "Never disclose API keys or passwords.", TodoID: task.ID, Project: tc.TaskProject, Origin: tc.Explicit}
			d := s.handOffMemory(c, plan, "mac").dispatch
			if tc.Change == "direction" {
				bind("other")
			}
			s.todos.mu.Lock()
			td.Origin, td.Project = tc.AfterPreparation()
			s.todos.mu.Unlock()
			return d
		})
		kbtoolstest.CheckWorkerAccess(t, func(tc kbtoolstest.WorkerAccess) (string, string) {
			s.origins.mu.Lock()
			s.origins.m["worker"] = &convOrigin{Visitor: tc.Guest, MachineID: "mac", Origin: OriginUser}
			s.origins.m[task.Origin] = &convOrigin{Origin: tc.Origin, MachineID: "mac", Visitor: tc.Visitor}
			s.origins.mu.Unlock()
			devs.setSessions("mac", []proto.Session{{SessionID: "worker", Space: tc.Space, Cwd: "/code"}, {SessionID: task.Origin, Assistant: true, Cwd: "/assistant"}})
			s.todos.mu.Lock()
			s.todos.todos[task.ID].Project = tc.Project
			if tc.Closed {
				s.todos.todos[task.ID].DoneAt = new(time.Now())
			}
			s.todos.mu.Unlock()
			var opening string
			if tc.Allow {
				opening = memoryapp.RenderEntries(s.handOffMemory(ctx, PlanTask{OwnerStarted: true, Title: query, Origin: task.Origin, TodoID: task.ID, Project: tc.Project}, "mac").Entries, answerLanguage(s.hello(ctx).Locale))
			}
			return opening, resultText(find(t, map[string]string{"scope": "memory", "query": query}))
		})
	})
}

func TestHandoffRevokedBeforeNodeStart(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		ctx := t.Context()
		s, f := defaultsHub(t)
		f.mu.Lock()
		f.hello.KB = &assistantwire.KBSettings{}
		f.hello.Assistant.MachineID = "box"
		f.hello.Assistant.Machines = []string{"box"}
		f.mu.Unlock()
		s.knowledge = newKnowledge(s, &knowledge.Options{Dir: t.TempDir()})
		t.Cleanup(s.knowledge.End)
		reader := &kbtoolstest.WorkerReader{}
		s.ext = reader
		setSettings(t, s, func(v *Settings) { v.MachineID = "box"; v.Main = "owner"; v.AgentMemorySearch = new(true) })
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "box", SessionID: "owner"}})
		reader.Load(t, ctx, s.knowledge, s.toolKB)
		f.answerNodeLoopback(DeviceSessionsList, func(_ string, _ json.RawMessage) (any, error) {
			if revoke && reader.Read.Load() {
				setSettings(t, s, func(v *Settings) { v.AgentMemorySearch = new(false) })
			}
			return map[string]any{"sessions": []proto.Session{{SessionID: "owner", Assistant: true}}}, nil
		})
		task := PlanTask{Title: "synthesis", Prompt: "prepare delivery", Cwd: "/Users/me/code", Machine: "box", Launcher: "claude", Origin: "owner", OwnerStarted: true}
		if _, _, err := s.startTaskAgent(ctx, &task, false); err != nil {
			t.Fatal(err)
		}
		got := startsOf(f)[0]["prompt"].(string)
		if !reader.Read.Load() || s.workerMemoryEnabled(ctx) == revoke || strings.Contains(got, "Shared synthesis") == revoke || !strings.Contains(got, task.Prompt) {
			t.Fatalf("revoke=%t read=%t enabled=%t shared=%t", revoke, reader.Read.Load(), s.workerMemoryEnabled(ctx), strings.Contains(got, "Shared synthesis"))
		}
	}
}
