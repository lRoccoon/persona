package node

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestForceCloseTerminalConfirmation(t *testing.T) {
	for _, status := range []string{proto.StatusBlocked, proto.StatusWorking} {
		t.Run(status, func(t *testing.T) {
			n, f, _ := herdrNode(t)
			f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, status, "w1:p1", "w1:t1", "w1", "/tmp", "")}, nil))
			listSessions(t, n)
			f.reset()
			_, err := request(t, n, "session.close", map[string]any{"session_id": sidA, "force": true})
			if status == proto.StatusWorking {
				if code, _ := refusalOf(t, err); code != "agent_busy" {
					t.Fatalf("working close: %v", err)
				}
				if len(f.trace()) != 0 {
					t.Fatalf("working Agent touched: %v", f.trace())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := f.trace("pane.send_keys", "tab.close")
			if len(got) < 3 || got[0] != sendKeys("w1:p1", "ctrl+c") || got[1] != sendKeys("w1:p1", "ctrl+c") {
				t.Fatalf("close did not cancel: %v", got)
			}
			if !strings.Contains(strings.Join(got, "\n"), "tab.close") {
				t.Fatalf("terminal stayed open: %v", got)
			}
		})
	}
}

// permissionsPicker is Claude Code's /permissions picker as the terminal showed it in #4941: herdr kept the Agent idle.
const permissionsPicker = `⏺ Done.

▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔
   Permissions  Recently blocked  Allow  Ask  Deny  Auto mode  Workspace
   Claude Code won't ask before using allowed tools.
   ╭──────────────────────────────╮
   │ ⌕ Search…                    │
   ╰──────────────────────────────╯
   ❯ 1. Add a new rule…
     2. Agent
     3. Bash
     4. Edit

   Press ↑↓ to navigate · Enter to select · Esc to cancel
`

// #4941: the row is blocked because the terminal shows a dialog herdr does not report. The first forced close goes
// through without herdr being told; a working Agent with the same screen is still refused and left alone.
func TestForceCloseDialogHerdrCallsIdle(t *testing.T) {
	for name, agent := range map[string]map[string]any{
		proto.StatusIdle:    claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp", ""),
		proto.StatusWorking: claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", "/tmp", ""),
		// herdr says idle, Claude Code's spinner in the title says it works (agent_status.go).
		"idle spinning": claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp", "◐ Fixing the tests"),
	} {
		t.Run(name, func(t *testing.T) {
			n, f, _ := herdrNode(t)
			f.reply("session.snapshot", snapshot(nil, nil, []any{agent}, nil))
			f.setScreen("w1:p1", permissionsPicker)
			listSessions(t, n)
			f.reset()
			_, err := request(t, n, "session.close", map[string]any{"session_id": sidA, "force": true})
			got := withoutAgentReports(f.trace())
			if name != proto.StatusIdle {
				if code, _ := refusalOf(t, err); code != "agent_busy" {
					t.Fatalf("working close: %v", err)
				}
				if all := strings.Join(got, "\n"); strings.Contains(all, "send_keys") || strings.Contains(all, "tab.close") {
					t.Fatalf("working Agent touched: %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("first forced close: %v", err)
			}
			all := strings.Join(got, "\n")
			cancels := 0
			for _, call := range got {
				if call == sendKeys("w1:p1", "ctrl+c") {
					cancels++
				}
			}
			if cancels != 2 || !strings.Contains(all, "tab.close") {
				t.Fatalf("terminal stayed open or was not cancelled twice: %v", got)
			}
			if strings.Contains(all, "enter") {
				t.Fatalf("a forced close pressed Enter into the dialog: %v", got)
			}
		})
	}
}

// A host may still say working after an allow its Claude did not take, or after a first prompt a dialog
// kept out. The row is already blocked; the first forced close uses the dialog on the current screen and
// never sends Enter. With the dialog gone, it is refused.
func TestForceCloseDialogAfterUnacceptedAllowOrLostPrompt(t *testing.T) {
	for name, setup := range map[string]func(*Node){
		"unaccepted allow": func(n *Node) {
			n.allowed.m = map[string]*allowWatch{sidA: {head: "Permissions"}}
		},
		"lost first prompt": func(n *Node) {
			n.lostFirst.set(sidA, lostDialog, time.Now())
		},
		"lost work-agent first prompt": func(n *Node) {
			n.lostFirst.set(sidA, lostWorkDialog(), time.Now())
		},
	} {
		t.Run(name, func(t *testing.T) {
			n, f, _ := herdrNode(t)
			f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", "/tmp", "")}, nil))
			f.setScreen("w1:p1", permissionsPicker)
			listSessions(t, n)
			setup(n)
			f.reset()
			_, err := request(t, n, "session.close", map[string]any{"session_id": sidA, "force": true})
			if err != nil {
				t.Fatalf("first forced close: %v", err)
			}
			got := withoutAgentReports(f.trace())
			all := strings.Join(got, "\n")
			cancels := 0
			for _, call := range got {
				if call == sendKeys("w1:p1", "ctrl+c") {
					cancels++
				}
			}
			if cancels != 2 || !strings.Contains(all, "tab.close") || strings.Contains(all, "enter") {
				t.Fatalf("forced close did not cancel twice and close without Enter: %v", got)
			}
		})
	}
}

// The cached allow or lost-first reason is not enough: if the dialog is gone from the screen now, the
// forced close is still refused.
func TestForceCloseStaleAllowNeedsCurrentDialog(t *testing.T) {
	n, f, _ := herdrNode(t)
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", "/tmp", "")}, nil))
	f.setScreen("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
	listSessions(t, n)
	n.allowed.m = map[string]*allowWatch{sidA: {head: "Permissions"}}
	f.reset()
	_, err := request(t, n, "session.close", map[string]any{"session_id": sidA, "force": true})
	if code, _ := refusalOf(t, err); code != "agent_busy" {
		t.Fatalf("stale allow close: %v", err)
	}
	if got := strings.Join(f.trace(), "\n"); strings.Contains(got, "send_keys") || strings.Contains(got, "tab.close") {
		t.Fatalf("stale allow touched the terminal: %s", got)
	}
}

// A resting Claude with no dialog on its screen is not waiting for confirmation: still refused.
func TestForceCloseIdleWithoutDialog(t *testing.T) {
	n, f, _ := herdrNode(t)
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp", "")}, nil))
	f.setScreen("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
	listSessions(t, n)
	f.reset()
	_, err := request(t, n, "session.close", map[string]any{"session_id": sidA, "force": true})
	if code, _ := refusalOf(t, err); code != "agent_busy" {
		t.Fatalf("idle close without a dialog: %v", err)
	}
	if got := strings.Join(f.trace(), "\n"); strings.Contains(got, "tab.close") {
		t.Fatalf("idle Agent closed: %s", got)
	}
}

func TestForceCloseRestingHerdrCodexHooksReview(t *testing.T) {
	n, f, _ := codexNode(t, proto.StatusIdle)
	a := n.panes.View().Agent(cxID)
	a.WorkspaceID, a.TabID = "w1", "w1:t1"
	seedLiveAgent(n, cxID, a)
	f.reply("pane.list", map[string]any{"panes": []map[string]any{{"id": cxPane, "tab_id": a.TabID}}})
	f.setScreen(cxPane, codexHooksReviewScreen)

	if _, err := request(t, n, "session.close", map[string]any{"session_id": cxID, "force": true}); err != nil {
		t.Fatalf("force close with hooks review: %v", err)
	}
	want := []string{
		sendKeys(cxPane, "ctrl+c"),
		sendKeys(cxPane, "ctrl+c"),
		call("tab.close", map[string]any{"tab_id": a.TabID}),
	}
	got := f.trace("pane.send_keys", "pane.send_text", "pane.send_input", "tab.close", "pane.close", "workspace.close")
	if !slices.Equal(got, want) {
		t.Fatalf("force close actions = %v, want %v", got, want)
	}
}

func TestForceCloseStaleHerdrCodexHooksReview(t *testing.T) {
	n, f, _ := codexNode(t, proto.StatusIdle)
	n.dialogs.m = map[string]*paneDialog{cxPane: {at: time.Now(), head: "Hooks need review", session: cxID}}
	f.setScreen(cxPane, "• The report mentioned Hooks need review.\n\n"+cxEmpty)

	_, err := request(t, n, "session.close", map[string]any{"session_id": cxID, "force": true})
	if code, _ := refusalOf(t, err); code != "agent_busy" {
		t.Fatalf("force close after hooks review cleared: %v", err)
	}
	if calls := f.calls(); len(calls) != 1 || calls[0].Method != "pane.read" {
		t.Fatalf("expected only a fresh screen read, got %v", calls)
	}
}

func TestForceCloseHerdrCodexHooksReviewFollowsTurnOver(t *testing.T) {
	rolloutTime := time.Now().Add(-time.Minute)
	t.Run("completed_turn", func(t *testing.T) {
		n, f, rollout := codexNode(t, proto.StatusWorking,
			`{"timestamp":"2026-11-01T13:40:30.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-a"}}`)
		if err := os.Chtimes(rollout, rolloutTime, rolloutTime); err != nil {
			t.Fatal(err)
		}
		a := n.panes.View().Agent(cxID)
		a.WorkspaceID, a.TabID = "w1", "w1:t1"
		seedLiveAgent(n, cxID, a)
		f.reply("pane.list", map[string]any{"panes": []map[string]any{{"id": cxPane, "tab_id": a.TabID}}})
		f.setScreen(cxPane, codexHooksReviewScreen)

		n.sessionList(t.Context(), false)
		n.dialogs.mu.Lock()
		dlg := n.dialogs.m[cxPane]
		if dlg != nil {
			dlg.at = time.Now().Add(-time.Minute)
		}
		n.dialogs.mu.Unlock()
		if dlg == nil {
			t.Fatal("list did not schedule a hooks review probe after the turn completed")
		}
		waitFor(t, "blocked Codex hooks review after turn completion", func() bool {
			for _, row := range n.sessionList(t.Context(), false) {
				if row.SessionID == cxID && row.Status == proto.StatusBlocked && row.AttentionReason == "Hooks need review" {
					return true
				}
			}
			return false
		})

		f.reset()
		if _, err := request(t, n, "session.close", map[string]any{"session_id": cxID, "force": true}); err != nil {
			t.Fatalf("force close with hooks review after turn completion: %v", err)
		}
		want := []string{
			sendKeys(cxPane, "ctrl+c"),
			sendKeys(cxPane, "ctrl+c"),
			call("tab.close", map[string]any{"tab_id": a.TabID}),
		}
		got := f.trace("pane.send_keys", "pane.send_text", "pane.send_input", "tab.close", "pane.close", "workspace.close")
		if !slices.Equal(got, want) {
			t.Fatalf("force close actions = %v, want %v", got, want)
		}
	})

	t.Run("open_turn", func(t *testing.T) {
		n, f, rollout := codexNode(t, proto.StatusWorking,
			`{"timestamp":"2026-11-01T13:40:30.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-a"}}`)
		if err := os.Chtimes(rollout, rolloutTime, rolloutTime); err != nil {
			t.Fatal(err)
		}
		f.setScreen(cxPane, codexHooksReviewScreen)

		_, err := request(t, n, "session.close", map[string]any{"session_id": cxID, "force": true})
		if code, _ := refusalOf(t, err); code != "agent_busy" {
			t.Fatalf("force close while working: %v", err)
		}
		if got := f.trace(); len(got) != 0 {
			t.Fatalf("force close touched a working terminal: %v", got)
		}
	})
}

func TestForceCloseRuntimeConfirmation(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := dshHello()
	hello["caps"].(map[string]any)["close"] = true
	host := dialRuntime(t, n, hello)
	for _, status := range []string{proto.StatusBlocked, proto.StatusWorking} {
		_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "confirm-runtime", "status": status}}})
		waitFor(t, "current runtime status", func() bool { return listed(t, n)["confirm-runtime"].Status == status })
		_, err := nodeCall(t, n, "session.close", map[string]any{"session_id": "confirm-runtime", "force": true})
		if status == proto.StatusBlocked && err != nil {
			t.Fatal(err)
		}
		if status == proto.StatusWorking && err == nil {
			t.Fatal("working runtime was force-closed")
		}
	}
	calls := host.got("session.close")
	if len(calls) != 1 {
		t.Fatalf("runtime closes: %s", calls)
	}
	var params struct {
		Force bool `json:"force"`
	}
	_ = json.Unmarshal(calls[0], &params)
	if !params.Force {
		t.Fatal("runtime did not get guarded close")
	}
}

// TestCloseWaitsForTheSendsWriteLock pins the lock ordering behind the management entry's close: a close requested
// while an in-flight send holds the session's write queue must not touch the terminal until that holder releases.
//
// The black-box sessionops case cannot observe the wait itself: while blocked on the write queue the close makes no
// terminal or manager call. This white-box case uses the close's earlier recovery-queue take as the deterministic
// arrival signal (session.close takes Recovery immediately before Writes), then keeps the write holder taken for a
// short observation window and classifies every herdr call via the fake hook: a terminal call before the holder
// releases is a crossing and fails. The window only bounds the negative assertion; arrival is event-driven. If
// session.close stopped taking the write lock, its terminal-tail read and first Ctrl+C reach the hook within
// milliseconds and the case fails on every run (verified with a repeated mutation).
func TestCloseWaitsForTheSendsWriteLock(t *testing.T) {
	n, f, cwd := herdrNode(t)
	f.reply("session.snapshot", snapshot(nil, nil,
		[]any{claudeAgent(sidA, "idle", "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
	listSessions(t, n)
	f.reset()

	// Hold the write queue exactly as an in-flight send does after inputTurn.
	holderRelease := n.execution().Writes().Take(sidA)
	released := make(chan struct{})

	// crossing records any herdr call the close makes before the holder releases.
	crossing := make(chan string, 8)
	f.after(func(c herdrCall) {
		select {
		case <-released:
		default:
			select {
			case crossing <- c.Method:
			default:
			}
		}
	})

	closed := make(chan error, 1)
	go func() {
		_, err := request(t, n, "session.close", map[string]any{"session_id": sidA})
		closed <- err
	}()

	// Deterministic arrival: session.close takes the recovery queue before the write queue. A non-blocking probe finds
	// the close's entry ahead once it has arrived; before that the queue is empty and the probe reserves/releases its
	// own entry.
	waitWithin(t, 5*time.Second, "the close to reach its queue takes", func() bool {
		release, got := n.execution().Recovery().TryTake(sidA)
		if got {
			release()
			return false
		}
		return true
	})

	// Negative observation window: a correctly serialized close is parked on the write queue and makes no herdr call.
	// A bypass reaches the terminal within this window and is reported by the hook.
	select {
	case method := <-crossing:
		t.Fatalf("the close reached the terminal (%s) while the in-flight send still held the write lock", method)
	case <-time.After(300 * time.Millisecond):
	}

	// Release the send's lock; open the gate first so calls after acquiring the queue count as legal.
	close(released)
	holderRelease()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("session.close after release: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the close did not finish after the write lock was released")
	}

	select {
	case method := <-crossing:
		t.Fatalf("the close reached the terminal (%s) before the write-lock holder released", method)
	default:
	}

	want := []string{
		sendKeys("w1:p1", "ctrl+c"),
		sendKeys("w1:p1", "ctrl+c"),
		`tab.close {"tab_id":"w1:t1"}`,
	}
	assertTrace(t, f.trace("pane.send_keys", "tab.close"), want)
}
