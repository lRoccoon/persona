package node

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestWorkerReportQueueReplaysThroughScopedNode(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	req := nodeclient.Request{Kind: "cli.call", Name: "report_to_supervisor", Pane: "worker-pane", Args: json.RawMessage(`{"kind":"done","text":"Investigation ready"}`)}
	if _, err := nodeclient.DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return nil, nodeclient.ErrNoNode }); err != nil {
		t.Fatal(err)
	}
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	n.panes = boundPanes(map[string]string{"worker-pane": "worker-session"})
	// The test worker and the node share one test process. Model the
	// worker as the foreground owner, separate from the node's own tree.
	prev := nodeLineage
	nodeLineage = func() []int { return nil }
	t.Cleanup(func() { nodeLineage = prev })
	seedLiveAgent(n, "worker-session", host.Agent{PaneID: "worker-pane", ForegroundPID: os.Getpid()})
	n.stateReady = make(chan struct{})
	close(n.stateReady)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	nr, nw := io.Pipe()
	hr, hw := io.Pipe()
	n.peer = rpc.New("node", nw)
	manager := rpc.New("manager", hw)
	var calls atomic.Int32
	manager.OnRequest = func(_ context.Context, method string, args json.RawMessage) (any, error) {
		var call struct {
			Name, Session string
			Assistant     bool
		}
		var raw map[string]json.RawMessage
		_ = json.Unmarshal(args, &raw)
		_ = json.Unmarshal(raw["name"], &call.Name)
		_ = json.Unmarshal(raw["session_id"], &call.Session)
		_ = json.Unmarshal(raw["assistant"], &call.Assistant)
		if method != "mcp.call" || call.Name != "report_to_supervisor" || call.Session != "worker-session" || call.Assistant {
			return proto.ErrorResult(proto.ToolErrorDeclined, "wrong scope", 0), nil
		}
		calls.Add(1)
		return proto.TextResult("Delivered to supervisor", false), nil
	}
	go func() { _ = manager.Serve(ctx, nr) }()
	go func() { _ = n.peer.Serve(ctx, hr) }()
	t.Cleanup(func() { _ = nw.Close(); _ = hw.Close() })
	ended := make(chan struct{})
	go func() { defer close(ended); n.retryWorkerReports(ctx) }()
	waitFor(t, "report acknowledgment", func() bool {
		entries, err := os.ReadDir(nodeclient.ReportQueuePath())
		return err == nil && len(entries) == 0
	})
	cancel()
	<-ended
	if calls.Load() != 1 {
		t.Fatalf("report delivered %d times", calls.Load())
	}
}

func TestQueuedReportCannotBorrowWorkerBindingFromAssistant(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	var queued nodeclient.Request
	_, err := nodeclient.DurableReportCall(t.Context(), nodeclient.Request{Kind: "cli.call", Name: "report_to_supervisor", Pane: "worker-pane", Args: json.RawMessage(`{"kind":"done","text":"result"}`)}, func(_ context.Context, raw any) ([]byte, error) {
		queued = raw.(nodeclient.Request)
		return nil, nodeclient.ErrNoNode
	})
	if err != nil {
		t.Fatal(err)
	}
	n, _ := testNode(t)
	n.panes = boundPanes(map[string]string{"worker-pane": "real-worker"})
	n.processes.Register("assistant", "", &assistantProc{id: "assistant", cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}, pidStart: procStartMark(os.Getpid())})
	if n.cliAgentCaller(queued) != "real-worker" {
		t.Fatal("fixture did not resolve forged binding")
	}
	if n.queuedReportCallerAllowed(queued) {
		t.Fatal("queued report bypassed the original Assistant caller boundary")
	}
	queued.Input = nil
	if n.queuedReportCallerAllowed(queued) {
		t.Fatal("missing original caller proof accepted")
	}
}

func TestBoundWorkerReportSurvivesReconnect(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		t.Fatal(err)
	}
	n, hub := runtimeNode(t)
	const session = "50000000-0000-4000-8000-000000000001"
	seedLiveAgents(n, map[string]host.Agent{session: {Agent: "codex", PaneID: "w1:p1"}})
	n.state.Sessions[session] = sessionState{TodoCreationID: "todo_example"}
	token := bindReadonlyReport(t, n, "w1:p1", session)
	calls := make(chan json.RawMessage, 3)
	bind := func(h *runtimeHub, offline bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.answer = func(method string, params json.RawMessage) (any, error, bool) {
			if method != "mcp.call" {
				return nil, nil, false
			}
			calls <- params
			if offline {
				return nil, io.ErrUnexpectedEOF, true
			}
			return proto.TextResult("Recorded", false), nil, true
		}
	}
	bind(hub, true)
	r := sockRequest{Kind: "mcp.call", Name: "report_to_supervisor", ReadonlyReportToken: token, Args: json.RawMessage(`{"kind":"done","text":"Complete"}`)}
	res := n.readonlyReportRPC(t.Context(), r).(proto.ToolResult)
	if res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "local delivery queue") {
		t.Fatal("not queued")
	}
	if len(calls) != 1 {
		t.Fatal("missing first delivery attempt")
	}
	first := <-calls
	files, err := os.ReadDir(nodeclient.ReportQueuePath())
	if err != nil || len(files) != 1 {
		t.Fatalf("pending=%d err=%v", len(files), err)
	}
	raw, err := os.ReadFile(filepath.Join(nodeclient.ReportQueuePath(), files[0].Name()))
	if err != nil || bytes.Contains(raw, []byte(token)) || !bytes.Contains(raw, []byte("report_id")) {
		t.Fatal("invalid transport record")
	}
	next, h := runtimeNode(t)
	next.state.Sessions[session] = sessionState{TodoCreationID: "todo_example"}
	bind(h, false)
	for range 2 {
		if err := nodeclient.ReplayReports(t.Context(), next.replayWorkerReport); err != nil {
			t.Fatal(err)
		}
	}
	if len(calls) != 1 || !bytes.Equal(first, <-calls) {
		t.Fatal("replay changed the report or scope")
	}
	if files, err := os.ReadDir(nodeclient.ReportQueuePath()); err != nil || len(files) != 0 {
		t.Fatal("confirmed record left pending")
	}
}

func TestBoundReportStorageFailureIsNotDelivery(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nodeclient.ReportQueuePath(), nil, 0600); err != nil {
		t.Fatal(err)
	}
	n, hub := runtimeNode(t)
	const session = "50000000-0000-4000-8000-000000000001"
	n.panes = boundPanes(map[string]string{"w1:p1": session})
	var calls atomic.Int32
	hub.mu.Lock()
	hub.answer = func(method string, args json.RawMessage) (any, error, bool) {
		calls.Add(1)
		return proto.TextResult("Recorded", false), nil, true
	}
	hub.mu.Unlock()
	result := n.acceptWorkerReport(t.Context(), session, "w1:p1", "", "", json.RawMessage(`{"kind":"progress","text":"Reviewing"}`))
	if !result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "not queued or sent") || calls.Load() != 0 {
		t.Fatalf("unexpected admission: %+v", result)
	}
}

func TestBoundWorkerReportRejectsChangedScope(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		t.Fatal(err)
	}
	n, h := runtimeNode(t)
	const first = "50000000-0000-4000-8000-000000000001"
	n.panes = boundPanes(map[string]string{"w1:p1": first})
	var calls atomic.Int32
	h.mu.Lock()
	h.answer = func(method string, params json.RawMessage) (any, error, bool) { calls.Add(1); return nil, io.EOF, true }
	h.mu.Unlock()
	res := n.acceptWorkerReport(t.Context(), first, "w1:p1", "", "", json.RawMessage(`{"kind":"done","text":"Complete"}`))
	if res.IsError || calls.Load() != 1 {
		t.Fatal("initial report was not accepted")
	}
	n.mu.Lock()
	n.panes.Bind(n.paneGrants(), "w1:p1", "50000000-0000-4000-8000-000000000002")
	n.mu.Unlock()
	if err := nodeclient.ReplayReports(t.Context(), n.replayWorkerReport); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("report reached another assignment")
	}
	entries, err := os.ReadDir(filepath.Join(nodeclient.ReportQueuePath(), "dead-letter"))
	if err != nil || len(entries) != 1 {
		t.Fatal("could not isolate declined report")
	}
}
