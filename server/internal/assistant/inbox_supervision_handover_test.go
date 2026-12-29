//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// An owner-confirmed Inbox Agent belongs to main's supervision, not to the read-only handling conversation. Moving
// supervision must not detach the item's own Agent lifecycle: its start note, stop record, and recap still reach the item.
func TestInboxConfirmedAgentIsSupervisedByMainAndKeepsRecap(t *testing.T) {
	h, _, it := handledHub(t)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)
	ctx := context.Background()
	setSettings(t, h.Service, func(v *Settings) { v.MachineID, v.Main = "server", "conv1" })
	h.Service.originSet(ctx, "server", "s1", OriginInbox, it.ID, "")
	h.f.startReply = func(_ map[string]any, sess *proto.Session) *proto.StartInstead {
		sess.SessionID = "agent1000001"
		return nil
	}
	h.f.setSessions("server",
		proto.Session{SessionID: "s1", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	if _, err := suggestTool(t, h, `{"kind":"agent","text":"Inspect the request and report the result"}`); err != nil {
		t.Fatal(err)
	}
	code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
	if code != 200 {
		t.Fatalf("confirm Agent: %d %v", code, out)
	}

	todo := onlyTodo(h.Service)
	if todo.Origin != "s1" || todo.Supervision == nil || todo.Supervision.Supervisor != "conv1" {
		t.Fatalf("confirmed Inbox Agent ownership = origin %q, supervision %+v; want supervisor conv1", todo.Origin, todo.Supervision)
	}
	h.Service.inbox.Hold()
	if it.Handling == nil || it.Handling.State != HandlingAgent {
		h.Service.inbox.Release()
		t.Fatalf("confirmed Agent handling = %+v, want HandlingAgent", it.Handling)
	}
	h.Service.inbox.Release()
	toldConv(t, h, "Inspect the request and report the result")

	h.f.setSessions("server",
		proto.Session{SessionID: "s1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "agent1000001", MachineID: "server", Status: proto.StatusIdle,
			LastText: "The request is resolved", UpdatedAt: time.Now().UTC()},
	)
	h.Service.inboxAgentTurnSettled(ctx, "server", "agent1000001")
	told := toldConv(t, h, "The request is resolved")
	if !strings.Contains(told, "inbox_suggest") {
		t.Fatalf("Agent stop did not ask the Inbox conversation for a recap:\n%s", told)
	}
	snapshot := inboxAgentStoppedSnapshot(t, h, it)
	if snapshot.Handling == nil || snapshot.Handling.State != HandlingLooking || inboxAgentStoppedCount(&snapshot) != 1 {
		t.Fatalf("Agent stop bookkeeping = handling %+v, stops %d; want HandlingLooking and one stop",
			snapshot.Handling, inboxAgentStoppedCount(&snapshot))
	}
	if !snapshot.LinksAgent("server", "agent1000001") {
		t.Fatal("the Inbox item lost its Agent chain link")
	}
}

func TestPlanTaskSupervisorUsesSideEligibility(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*testing.T, context.Context, *Service, *fakeHub, *proto.Session)
		want    string
	}{
		{name: "live side", want: "side1"},
		{name: "Inbox", want: "conv1", prepare: func(_ *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *proto.Session) {
			s.originSet(ctx, "server", "side1", OriginInbox, "item-1", "")
		}},
		{name: "Inbox origin on another machine", want: "side1", prepare: func(_ *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *proto.Session) {
			s.originSet(ctx, "other", "side1", OriginInbox, "item-1", "")
		}},
		{name: "legacy Inbox origin without machine", want: "conv1", prepare: func(_ *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *proto.Session) {
			s.originSet(ctx, "", "side1", OriginInbox, "item-1", "")
		}},
		{name: "origin store unknown", want: "conv1", prepare: func(_ *testing.T, _ context.Context, s *Service, _ *fakeHub, _ *proto.Session) {
			st := s.store()
			s.setStore(func() Store { return originErrorStore{st} })
			s.origins.mu.Lock()
			s.origins.loaded, s.origins.m = false, nil
			s.origins.mu.Unlock()
		}},
		{name: "archive ledger", want: "conv1", prepare: func(t *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *proto.Session) {
			if _, err := s.archive().Set(ctx, "server", "side1", true, titleByUser); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "listed archived", want: "conv1", prepare: func(_ *testing.T, _ context.Context, _ *Service, _ *fakeHub, c *proto.Session) {
			c.Archived = true
		}},
		{name: "listed deleted", want: "conv1", prepare: func(_ *testing.T, _ context.Context, _ *Service, _ *fakeHub, c *proto.Session) {
			c.SetDeleted(true)
		}},
		{name: "guest", want: "conv1", prepare: func(t *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *proto.Session) {
			if err := s.guestSet(ctx, "server", "side1", nil); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "reporting conversation keeps its topology", prepare: func(_ *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *proto.Session) {
			s.markReporter(ctx, "server", "side1")
		}},
		{name: "space conversation supervises its own", want: "side1", prepare: func(_ *testing.T, _ context.Context, _ *Service, _ *fakeHub, c *proto.Session) {
			c.Space = "health"
		}},
		{name: "Lark Agent origin", want: "side1", prepare: func(_ *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *proto.Session) {
			s.originSet(ctx, "server", "side1", OriginLarkAgent, "", "extension")
		}},
		{name: "extension origin", want: "side1", prepare: func(_ *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *proto.Session) {
			s.originSet(ctx, "server", "side1", OriginExtension, "", "extension")
		}},
		{name: "current leader", want: "side1", prepare: func(_ *testing.T, _ context.Context, s *Service, _ *fakeHub, _ *proto.Session) {
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"side1"} })
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, f := sideDispatchEnv(t)
			ctx := context.Background()
			c := proto.Session{SessionID: "side1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
				SourceKind: proto.SourceRuntime, Capabilities: &proto.SessionCapabilities{SupervisionPolicy: true}}
			if tc.prepare != nil {
				tc.prepare(t, ctx, s, f, &c)
			}
			f.setSessions("server",
				proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, c)
			got, err := s.planTaskSupervisor(ctx, "side1", PlanTask{})
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("planTaskSupervisor = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSupervisionDigestWaitsForIneligibleSideConversation(t *testing.T) {
	tests := []struct {
		name       string
		source     string
		prepare    func(*testing.T, context.Context, *Service, *fakeHub, *sideFeedStore, *proto.Session)
		wantTarget string
	}{
		{name: "live side", source: "plan", wantTarget: "side1"},
		{name: "live legacy side", wantTarget: "side1"},
		{name: "Inbox", source: "plan", prepare: func(_ *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *sideFeedStore, _ *proto.Session) {
			s.originSet(ctx, "server", "side1", OriginInbox, "item-1", "")
		}},
		{name: "legacy Inbox", prepare: func(_ *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *sideFeedStore, _ *proto.Session) {
			s.originSet(ctx, "server", "side1", OriginInbox, "item-1", "")
		}},
		{name: "origin store unknown", source: "plan", prepare: func(_ *testing.T, _ context.Context, s *Service, _ *fakeHub, st *sideFeedStore, _ *proto.Session) {
			s.setStore(func() Store { return originErrorStore{st} })
			s.origins.mu.Lock()
			s.origins.loaded, s.origins.m = false, nil
			s.origins.mu.Unlock()
		}},
		{name: "archive ledger", source: "plan", prepare: func(t *testing.T, ctx context.Context, s *Service, _ *fakeHub, _ *sideFeedStore, _ *proto.Session) {
			if _, err := s.archive().Set(ctx, "server", "side1", true, titleByUser); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "listed archived", source: "plan", prepare: func(_ *testing.T, _ context.Context, _ *Service, _ *fakeHub, _ *sideFeedStore, c *proto.Session) {
			c.Archived = true
		}},
		{name: "listed archived after point lookup misses", source: "plan", prepare: func(_ *testing.T, _ context.Context, _ *Service, f *fakeHub, _ *sideFeedStore, c *proto.Session) {
			c.Archived = true
			f.answerNode(DeviceSessionGet, func(_ string, _ json.RawMessage) (any, error) {
				return map[string]any{"ok": false}, nil
			})
		}},
		{name: "listed deleted", source: "plan", prepare: func(_ *testing.T, _ context.Context, _ *Service, _ *fakeHub, _ *sideFeedStore, c *proto.Session) {
			c.SetDeleted(true)
		}},
		{name: "leader with origin store unknown", source: "plan", wantTarget: "side1", prepare: func(t *testing.T, _ context.Context, s *Service, _ *fakeHub, st *sideFeedStore, _ *proto.Session) {
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"side1"} })
			s.setStore(func() Store { return originErrorStore{st} })
			s.origins.mu.Lock()
			s.origins.loaded, s.origins.m = false, nil
			s.origins.mu.Unlock()
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := &sideFeedStore{}
			s, f := newQuietServiceOn(t, st)
			ctx := context.Background()
			c := proto.Session{SessionID: "side1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
				SourceKind: proto.SourceRuntime, Capabilities: &proto.SessionCapabilities{SupervisionPolicy: true}}
			if tc.prepare != nil {
				tc.prepare(t, ctx, s, f, st, &c)
			}
			f.setSessions("server",
				proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, c)
			putTodo(s, Todo{ID: "todo_side", Origin: "side1", Supervision: &Supervision{Supervisor: "side1", SupervisorSource: tc.source}})
			cfg := s.settings(ctx)
			for _, kind := range []string{sigAllStopped, sigOverdue, sigOwnerPresent} {
				g := superviseSignal{Todo: "todo_side", Kind: kind, Key: "legacy-" + kind}
				if got := s.digestTarget(ctx, cfg, g); got != tc.wantTarget {
					t.Errorf("digestTarget(%s) = %q, want %q", kind, got, tc.wantTarget)
				}
				if got := s.recheckDigestTarget(ctx, cfg, g); got != tc.wantTarget {
					t.Errorf("recheckDigestTarget(%s) = %q, want %q", kind, got, tc.wantTarget)
				}
				if got := s.routeTo(ctx, cfg, g, func(string) bool { return true }); got != tc.wantTarget {
					t.Errorf("routeTo(%s) = %q, want %q", kind, got, tc.wantTarget)
				}
			}
		})
	}
}

func TestMainRoutedDigestWaitsForUnknownSideOrigin(t *testing.T) {
	for _, tc := range []struct {
		name          string
		source        string
		kind          string
		wantRecovered string
	}{
		{name: "assigned failed start", source: "plan", kind: sigFailed, wantRecovered: "side1"},
		{name: "assigned started", source: "plan", kind: sigStarted, wantRecovered: "side1"},
		{name: "legacy failed start", kind: sigFailed, wantRecovered: "conv1"},
		{name: "legacy started", kind: sigStarted, wantRecovered: "conv1"},
		{name: "legacy escalated", kind: sigEscalated, wantRecovered: "conv1"},
		{name: "legacy leader stuck", kind: sigLeaderStuck, wantRecovered: "conv1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &sideFeedStore{}
			s, f := newQuietServiceOn(t, st)
			ctx := context.Background()
			f.setSessions("server",
				proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				proto.Session{SessionID: "side1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
					SourceKind: proto.SourceRuntime, Capabilities: &proto.SessionCapabilities{SupervisionPolicy: true}})
			putTodo(s, Todo{ID: "todo_side", Origin: "side1", Supervision: &Supervision{Supervisor: "side1", SupervisorSource: tc.source}})
			cfg := s.settings(ctx)
			g := superviseSignal{Todo: "todo_side", Kind: tc.kind, Key: "main-routed"}
			checks := []struct {
				name  string
				route func() string
			}{
				{name: "digestTarget", route: func() string { return s.digestTarget(ctx, cfg, g) }},
				{name: "recheckDigestTarget", route: func() string { return s.recheckDigestTarget(ctx, cfg, g) }},
				{name: "routeTo", route: func() string { return s.routeTo(ctx, cfg, g, func(string) bool { return true }) }},
			}

			s.setStore(func() Store { return originErrorStore{st} })
			s.origins.mu.Lock()
			s.origins.loaded, s.origins.m = false, nil
			s.origins.mu.Unlock()
			for _, check := range checks {
				if got := check.route(); got != "" {
					t.Errorf("%s with unknown origin = %q, want waiting", check.name, got)
				}
			}

			s.setStore(func() Store { return st })
			for _, check := range checks {
				if got := check.route(); got != tc.wantRecovered {
					t.Errorf("%s after origin recovery = %q, want %q", check.name, got, tc.wantRecovered)
				}
			}
		})
	}
}
