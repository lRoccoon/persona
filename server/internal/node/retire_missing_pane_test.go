package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type missingPaneHost struct {
	bareHost
	host.Organizer
	layout, afterFailure *host.Layout
	failAtKey            int
	keyCount, closeCount int
	failure              error
	snapshotFailure      error
}

func (h *missingPaneHost) Snapshot(context.Context) (*host.Layout, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.layout == nil {
		return nil, h.snapshotFailure
	}
	return h.layout, nil
}

func (h *missingPaneHost) SendKeys(context.Context, host.PaneRef, ...string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.keyCount++
	if h.keyCount == h.failAtKey {
		h.layout = h.afterFailure
		return h.failure
	}
	return nil
}

func (h *missingPaneHost) Close(context.Context, host.PaneRef, string, string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closeCount++
	h.layout = h.afterFailure
	return h.failure
}

func missingPaneNode(t *testing.T) (*Node, *missingPaneHost, host.Agent) {
	t.Helper()
	n, _ := testNode(t)
	a := host.Agent{Agent: "claude", AgentStatus: proto.StatusIdle, PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1",
		AgentSession: &host.AgentSession{Kind: "id", Value: sidA}}
	h := &missingPaneHost{bareHost: bareHost{kind: host.Herdr}, layout: &host.Layout{Agents: []host.Agent{a}, Panes: []host.Agent{a}},
		afterFailure: &host.Layout{}, failure: fmt.Errorf("terminal operation: %w", &herdr.Error{Code: "pane_not_found", Message: "pane w1:p1 not found"})}
	n.hosts = host.NewRegistry(h)
	provenanceHerdr(n)
	n.state.put(sidA, sessionState{Launcher: "cc", Pane: a.PaneID})
	seedLiveAgent(n, sidA, a)
	return n, h, a
}

func TestRetirementHandlesMissingHerdrPaneOverRPC(t *testing.T) {
	for _, tc := range []struct {
		name, method  string
		closeTerminal bool
		failAtKey     int
	}{
		{"legacy stop when the first key finds no pane", "session.stop", false, 1},
		{"guarded stop when the pane disappears between keys", nodeproto.StopIfIdle, false, 2},
		{"guarded close without reaching the tab close", nodeproto.StopIfIdle, true, 1},
		{"guarded close when the pane disappears at close", nodeproto.StopIfIdle, true, 0},
		{"ended terminal close when the pane disappears at close", "session.retire", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, h, _ := missingPaneNode(t)
			h.failAtKey = tc.failAtKey
			clientConn, nodeConn := net.Pipe()
			defer clientConn.Close()
			defer nodeConn.Close()
			client, server := rpc.New("h", clientConn), rpc.New("n", nodeConn)
			server.OnRequest = n.handle
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			go func() { _ = client.Serve(ctx, clientConn) }()
			go func() { _ = server.Serve(ctx, nodeConn) }()
			args := map[string]any{"session_id": sidA, "retire": tc.method != "session.stop", "stop_cause": proto.StopTaskCompleted,
				"close_terminal": tc.closeTerminal, "after_exit": true}
			var got map[string]bool
			if err := client.Call(ctx, tc.method, args, &got); err != nil {
				t.Fatalf("%s for missing pane = %v, %v", tc.method, got, err)
			}
			if got["closed"] != tc.closeTerminal || (!tc.closeTerminal && got["stopped"]) {
				t.Fatalf("%s for missing pane = %v", tc.method, got)
			}
			if _, running := n.agent(sidA); running || n.stopCause(sidA).AllowsSupervisorResume() {
				t.Fatal("absence left a stale running row or granted automatic resume provenance")
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if tc.failAtKey > 0 && (h.keyCount != tc.failAtKey || h.closeCount != 0) {
				t.Fatalf("continued touching a missing pane: keys=%d closes=%d", h.keyCount, h.closeCount)
			}
		})
	}
}

func TestRetirementMissingPaneRespectsLiveSessionsAndTransientErrors(t *testing.T) {
	for _, name := range []string{"busy before stop", "moved and busy", "target reused", "snapshot unavailable", "key unavailable", "other not found"} {
		t.Run(name, func(t *testing.T) {
			n, h, a := missingPaneNode(t)
			h.failAtKey = 2
			var wantCode string
			var wantErr error
			switch name {
			case "busy before stop":
				a.AgentStatus = proto.StatusBlocked
				h.layout = &host.Layout{Agents: []host.Agent{a}}
				wantCode = notRetirable
			case "moved and busy":
				a.PaneID, a.AgentStatus = "w1:p2", proto.StatusWorking
				h.afterFailure = &host.Layout{Agents: []host.Agent{a}}
				wantCode = "agent_busy"
			case "target reused":
				h.afterFailure = &host.Layout{Panes: []host.Agent{{PaneID: a.PaneID}}}
				wantCode = "agent_busy"
			case "snapshot unavailable":
				h.afterFailure, h.snapshotFailure = nil, context.DeadlineExceeded
				wantErr = context.DeadlineExceeded
			case "key unavailable":
				h.failure = errors.New("temporary terminal failure: pane_not_found: pane w1:p1 not found")
				wantErr = h.failure
			case "other not found":
				h.failure = &herdr.Error{Code: "agent_not_found", Message: "the agent is not listed"}
				wantErr = h.failure
			}
			got, err := request(t, n, nodeproto.StopIfIdle, map[string]any{
				"session_id": sidA, "retire": true, "stop_cause": proto.StopTaskCompleted,
			})
			if got["stopped"] != false || err == nil || n.stopCause(sidA).AllowsSupervisorResume() {
				t.Fatalf("unconfirmed stop accepted: %v %v", got, err)
			}
			if wantCode != "" {
				if code, _ := refusalOf(t, err); code != wantCode {
					t.Fatalf("refusal = %v, want code %q", err, wantCode)
				}
			} else if !errors.Is(err, wantErr) {
				t.Fatalf("stop error = %v, want %v", err, wantErr)
			}
			if name == "busy before stop" && h.keyCount != 0 {
				t.Fatalf("busy Agent received %d interrupts", h.keyCount)
			}
		})
	}
}

func TestGuardedRetirementChecksUpdatedAtBeforeTryingToClose(t *testing.T) {
	n, h, a := missingPaneNode(t)
	a.LastTextAt = time.Now()
	h.layout = &host.Layout{Agents: []host.Agent{a}}
	_, err := request(t, n, "session.retire_guarded", map[string]any{
		"session_id": sidA, "close_terminal": true, "expected_updated_at": a.LastTextAt.Add(-time.Minute),
		"expected_pane_id": a.PaneID,
	})
	if code, _ := refusalOf(t, err); code != notRetirable || h.keyCount != 0 || h.closeCount != 0 {
		t.Fatalf("newer activity did not prevent retirement: err=%v keys=%d closes=%d", err, h.keyCount, h.closeCount)
	}
}

func TestRetirementMissingPanePreservesOtherToolOwnership(t *testing.T) {
	n, h, _ := missingPaneNode(t)
	n.runtimes = newRuntimeRegistry()
	nodeConn, runtimeConn := net.Pipe()
	defer nodeConn.Close()
	defer runtimeConn.Close()
	rt := n.runtimes.add(rpc.New("runtime", nodeConn))
	rt.ready = true
	rt.hello = runtimeHello{Runtime: opencodeRuntimeID, Agent: opencodeAgent}
	const id = "opencode-ses-live"
	n.runtimes.setSessions(rt, []proto.Session{{SessionID: id, Agent: opencodeAgent, Status: proto.StatusWorking}})
	for _, tc := range []struct{ method, code string }{{"session.stop", noTerminal}, {nodeproto.StopIfIdle, notRetirable}} {
		_, err := request(t, n, tc.method, map[string]any{"session_id": id, "retire": tc.method == nodeproto.StopIfIdle, "stop_cause": proto.StopIdle})
		if code, _ := refusalOf(t, err); code != tc.code {
			t.Fatalf("%s changed the other tool's refusal: %v", tc.method, err)
		}
	}
	if h.keyCount != 0 || h.closeCount != 0 {
		t.Fatal("an external runtime session reached the terminal host")
	}
}
