package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// delegationMachineTrust gives s devices with machine at trust. The environment's todo link started a token send to
// the machine, which reads s.devs (#6545), and its first publish started the backfill's read of the to-dos, whose own
// publish reads them too (#16344): the devices are swapped only once both are done.
func delegationMachineTrust(t *testing.T, s *Service, machine, trust string) {
	t.Helper()
	tokenSendDone(t, s, machine)
	waitFor(t, "the backfill's read of the to-dos", s.spaceBackfillScanIdle)
	d := newFleetDevs()
	d.add(machine, "Computer").trust = trust
	s.devs = d
}

// tokenSendDone waits until no todo-token send to machine runs (syncTodoTokens). The send clears sending under ts.mu
// after its last read, so what the test writes next comes after it.
func tokenSendDone(t *testing.T, s *Service, machine string) {
	t.Helper()
	ts := s.tokenSyncOf(machine)
	deadline := time.Now().Add(5 * time.Second)
	for {
		ts.mu.Lock()
		sending := ts.sending
		ts.mu.Unlock()
		if !sending {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the todo-token send to %s did not end", machine)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDelegationProjectContextTreatsLegacyWorkAsPersonal(t *testing.T) {
	for _, trust := range []string{"", "personal", "work"} {
		t.Run("trust="+trust, func(t *testing.T) {
			s, f, _ := outcomeEnv(t, nil, outcomeReply)
			delegationMachineTrust(t, s, "box", trust)
			ctx := context.Background()
			const prompt = "Add dark mode"
			args, _ := json.Marshal(map[string]string{"machine": "box", "cwd": "/code/weather", "prompt": prompt})
			if _, err := s.runTool(ctx, "server", "conv9", "agent_start", args); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			if len(f.starts) != 1 {
				t.Fatalf("starts = %+v", f.starts)
			}
			got, _ := f.starts[0]["prompt"].(string)
			f.mu.Unlock()
			if !strings.Contains(got, "<persona-context") {
				t.Fatalf("trust %q computer lost project context: %q", trust, got)
			}
			// The app's new-Agent handoff uses the same policy as agent_start.
			other, err := s.createTodo(ctx, "Add dark mode", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			handoff, err := s.TodoHandoff(ctx, TodoHandoff{TodoID: other.ID, Text: prompt, New: true,
				MachineID: "box", Cwd: "/code/weather"})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(handoff.Text, "<persona-context") {
				t.Fatalf("trust %q handoff lost project context = %q", trust, handoff.Text)
			}
		})
	}
}

func TestAssistantStartAllowsLegacyWorkMachine(t *testing.T) {
	for _, guest := range []bool{false, true} {
		f := newFakeHub().withMachine()
		f.hello.Assistant.WorkMachines = []string{"server"}
		s := newStorelessService(t, f)
		delegationMachineTrust(t, s, "server", "work")
		p := StartParams{Text: "Request", Untitled: true, MachineID: "server"}
		if guest {
			p.GuestTools = []string{}
		}
		if _, err := s.Start(context.Background(), p); err != nil {
			t.Fatalf("guest=%v: start error = %v", guest, err)
		}
		if _, err := s.prepareSpace(context.Background(), "server", ""); err != nil {
			t.Fatalf("prepare error = %v", err)
		}
	}
}

func TestInboxAgentTreatsLegacyWorkAsPersonal(t *testing.T) {
	for _, trust := range []string{"", "personal", "work"} {
		for _, explicit := range []bool{false, true} {
			t.Run("trust="+trust+"/explicit="+map[bool]string{true: "true", false: "false"}[explicit], func(t *testing.T) {
				h := agentHub(t)
				h.enableTwin()
				machine := "server"
				cfg := InboxAgentConfig{Enabled: true}
				if explicit {
					machine, cfg.Machine = "twin", "twin"
					h.f.setSessions(machine)
				}
				delegationMachineTrust(t, h.Service, machine, trust)
				it := actionItem("event", time.Now())
				it.Agent = &InboxAgent{State: AgentRunning, ProcessingTurn: "machine-trust"}
				h.Service.inbox.Hold()
				h.Service.inbox.look().Items()[it.ID] = it
				h.Service.inbox.Release()
				mid, sid, err := h.Service.startInboxAgent(context.Background(), cfg, it, "Handle this message")
				if err != nil || mid != machine || sid == "" || h.f.made != 1 {
					t.Fatalf("trust %q start: %s/%s, %v", trust, mid, sid, err)
				}
			})
		}
	}
}

func TestInboxResumesOnLegacyWorkMachine(t *testing.T) {
	h := agentHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	ctx := context.Background()
	twin := proto.Session{SessionID: "twin-session", MachineID: "work", Assistant: true, Status: proto.StatusIdle}
	h.f.setSessions("work", twin)
	delegationMachineTrust(t, h.Service, "work", "work")
	h.Service.devs.(*fleetDevs).setSessions("work", []proto.Session{twin})
	if m, ok := h.Service.fleetMachine("work"); !ok || m.ID != "work" {
		t.Fatalf("legacy work machine missing from fleet: m=%+v ok=%v", m, ok)
	}
	now := time.Now()
	it := actionItem("event", now)
	it.Agent = &InboxAgent{State: AgentRunning, MachineID: "work", SessionID: "twin-session", StartedAt: &now}
	it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingLooking, MachineID: "work", SessionID: "twin-session"}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	it.Tell(inboxNote{Name: prompts.NoteInstructed, Text: "Update"}, true, now)
	h.Service.inbox.Release()
	h.Service.originSet(ctx, "work", "twin-session", OriginInbox, it.ID, "")
	if _, found := h.Service.conversationsByEvent(ctx)[it.ID]; !found {
		t.Fatal("legacy work conversation not eligible for adoption")
	}
	h.Service.deliverNotes(ctx, it)
	h.f.mu.Lock()
	sent := append([]map[string]any(nil), h.f.agentSent...)
	h.f.mu.Unlock()
	if len(sent) != 1 || sent[0]["session_id"] != "twin-session" || !strings.Contains(sent[0]["text"].(string), "Update") {
		t.Fatalf("failed to resume legacy work conversation: agentSent=%+v, handling=%+v", sent, it.Handling)
	}
	if it.Agent == nil || it.Agent.MachineID != "work" || it.Agent.SessionID != "twin-session" || len(it.Agent.Lost) != 0 || len(it.Agent.Pending) != 0 {
		t.Fatalf("legacy work conversation lost or undelivered: agent=%+v", it.Agent)
	}
	if it.Handling == nil || it.Handling.State == HandlingFailed {
		t.Fatalf("legacy work conversation failed: handling=%+v", it.Handling)
	}
	// A running twin on a legacy work computer stays listed and active across sweeps.
	h.Service.sweepInboxAgents(ctx, InboxAgentConfig{Enabled: true}, now)
	if it.Handling == nil || it.Handling.State != HandlingLooking || it.Agent.MachineID != "work" || it.Agent.SessionID != "twin-session" {
		t.Fatalf("sweep dropped legacy work conversation: agent=%+v handling=%+v", it.Agent, it.Handling)
	}
}
