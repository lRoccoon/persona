//go:build !node_shard || node_host

package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/wireids"
)

func testHerdrNode(dir string) *Node {
	return &Node{
		dir:    dir,
		home:   dir,
		logger: log.New(io.Discard, "", 0),
		panes:  panes.SeededForTest(nil, map[string]host.Agent{}, nil),
		hooks:  newHookTurns(),
		cdirs:  newClaudeDirs(),
		state:  newState(),
	}
}

// Pure classic.Host blocked-session discovery/lookup test moved to
// agentexec/termhost/herdr/classic/hostherdr_sessions_blocked_test.go.

func TestBlockedHerdrSessionsPersistAndConfigure(t *testing.T) {
	dir := t.TempDir()
	n := testHerdrNode(dir)

	// Live agent in @agent:w1:p1 is remembered when "agent" is blocked.
	sid := "0e000000-0000-4000-8000-0000000000cc"
	seedLiveAgent(n, sid, host.Agent{PaneID: "@agent:w1:p1", Cwd: "/work/repo"})

	if _, err := request(t, n, "node.configure", map[string]any{"herdr_sessions_blocked": []string{"agent"}}); err != nil {
		t.Fatalf("node.configure: %v", err)
	}
	if !n.herdrSessionBlocked("agent") {
		t.Fatal("agent should be blocked")
	}
	if !n.herdrSessionIDBlocked(sid) {
		t.Fatal("live session in @agent pane should be remembered as blocked")
	}
	if !n.listBlocked(sid, "/work/repo") || !n.restBlocked(sid, "/work/repo", nil) || !n.sessionBlocked(sid, "/work/repo") {
		t.Fatal("listBlocked/restBlocked/sessionBlocked should block remembered session ID")
	}

	// Null or omitted herdr_sessions_blocked leaves the persisted list alone.
	for _, params := range []map[string]any{{"herdr_sessions_blocked": nil}, {"machine_id": "m1"}} {
		if _, err := request(t, n, "node.configure", params); err != nil {
			t.Fatalf("node.configure %v: %v", params, err)
		}
		if !n.herdrSessionBlocked("agent") {
			t.Fatalf("params %v cleared blocked herdr sessions", params)
		}
	}

	// Reload on a fresh node preserves both blocked session names and remembered session IDs.
	again := testHerdrNode(dir)
	again.loadBlockedHerdrSessions()
	if !again.herdrSessionBlocked("agent") || !again.herdrSessionIDBlocked(sid) {
		t.Fatal("reloaded node lost blocked herdr sessions or session IDs")
	}

	// Empty array clears blocks and immediately unblocks remembered session IDs.
	if _, err := request(t, again, "node.configure", map[string]any{"herdr_sessions_blocked": []string{}}); err != nil {
		t.Fatalf("clear node.configure: %v", err)
	}
	if again.herdrSessionBlocked("agent") || again.herdrSessionIDBlocked(sid) {
		t.Fatal("empty herdr_sessions_blocked should clear blocks")
	}
}

func TestBlockedHerdrSessionSkipsHooksAndOutsideClaudes(t *testing.T) {
	dir := t.TempDir()
	n := testHerdrNode(dir)
	n.setBlockedHerdrSessions([]string{"agent"})

	// Hook from @agent:w1:p1 returns nil (passthrough) and remembers the session ID.
	sid := "0e000000-0000-4000-8000-0000000000dd"
	in, _ := json.Marshal(hookInput{
		HookEventName: "PermissionRequest",
		SessionID:     wireids.SessionID(sid),
		Cwd:           "/work/repo",
		ToolName:      "Bash",
	})
	out, err := n.handleHook(context.Background(), sockRequest{Kind: "hook", Pane: "@agent:w1:p1", Input: in})
	if err != nil || out != nil {
		t.Fatalf("blocked hook = %v, %v, want nil, nil", out, err)
	}
	if !n.herdrSessionIDBlocked(sid) {
		t.Fatal("hook session ID in blocked herdr session was not remembered")
	}

	// Outside Claude process running in HERDR_SESSION=agent is skipped and remembered.
	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	paneEnvOfPID = func(pid int) map[string]string {
		if pid == 4242 {
			return map[string]string{herdrPaneEnv: "w2:p1", herdrSessionEnv: "agent"}
		}
		return nil
	}
	sid2 := "0e000000-0000-4000-8000-0000000000ee"
	rows := n.claudeSessions([]claudeProc{{
		pid:        4242,
		SessionID:  sid2,
		Entrypoint: "cli",
		Kind:       "interactive",
		Cwd:        "/work/repo",
		Status:     "busy",
	}}, nil, map[string]bool{}, map[string]bool{}, nil)
	if len(rows) != 0 {
		t.Fatalf("blocked outside claude listed: %+v", rows)
	}
	if !n.herdrSessionIDBlocked(sid2) {
		t.Fatal("outside claude session ID in blocked herdr session was not remembered")
	}

	// Kept sessions remain exempt even if seen in a blocked herdr session.
	n.setKept([]string{sid2})
	if n.herdrSessionIDBlocked(sid2) {
		t.Fatal("kept session should remain exempt")
	}
	_ = time.Second
}
