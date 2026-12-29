package node

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// session.interrupt must not send Esc to an idle or done Claude pane when no turn or dialog is active (#10827),
// while preserving Esc for working, blocked, unknown, dialog-blocked and open-transcript states. claude.TestEscStops has the rule itself.
func TestInterruptIdleClaudeGuard(t *testing.T) {
	dialog := screenFixture(t, "claude-2.1.316-danger-rm-120.txt")
	empty := screenFixture(t, "claude-2.1.312-empty-162.txt")

	t.Run("idle and done with no open turn press nothing", func(t *testing.T) {
		for _, status := range []string{proto.StatusIdle, proto.StatusDone} {
			t.Run(status, func(t *testing.T) {
				n, f, home := herdrNode(t)
				seedAgents(t, n, f, claudeAgent(sidA, status, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
				writeTranscript(t, home, "/tmp/m", sidA, time.Now(), finishedTurn("/tmp/m")...)
				f.setScreen("w1:p1", empty)
				f.reset()

				res, err := request(t, n, "session.interrupt", map[string]any{"session_id": sidA})
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if res["settled"] != true || res["not_running"] != true {
					t.Fatalf("res = %v, want settled and not_running", res)
				}
				if keys := f.trace("pane.send_keys", "pane.send_input"); len(keys) != 0 {
					t.Fatalf("unexpected keys on %s Claude: %v", status, keys)
				}
			})
		}
	})

	t.Run("working blocked and unknown still send Esc", func(t *testing.T) {
		for _, status := range []string{proto.StatusWorking, proto.StatusBlocked, proto.StatusUnknown} {
			t.Run(status, func(t *testing.T) {
				n, f, home := herdrNode(t)
				seedAgents(t, n, f, claudeAgent(sidA, status, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
				writeTranscript(t, home, "/tmp/m", sidA, time.Now(), finishedTurn("/tmp/m")...)
				f.reset()

				res, err := request(t, n, "session.interrupt", map[string]any{"session_id": sidA})
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if res["not_running"] == true {
					t.Fatalf("res = %v, unexpected not_running for %s", res, status)
				}
				keys := f.trace("pane.send_keys", "pane.send_input")
				if len(keys) != 1 || !strings.Contains(keys[0], "esc") {
					t.Fatalf("keys = %v, want Esc for %s", keys, status)
				}
			})
		}
	})

	t.Run("idle host with dialog on screen still sends Esc", func(t *testing.T) {
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		writeTranscript(t, home, "/tmp/m", sidA, time.Now(), finishedTurn("/tmp/m")...)
		f.setScreen("w1:p1", dialog)
		f.reset()

		res, err := request(t, n, "session.interrupt", map[string]any{"session_id": sidA})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if res["not_running"] == true {
			t.Fatalf("res = %v, dialog should receive Esc", res)
		}
		keys := f.trace("pane.send_keys", "pane.send_input")
		if len(keys) != 1 || !strings.Contains(keys[0], "esc") {
			t.Fatalf("keys = %v, want Esc for dialog", keys)
		}
	})

	t.Run("stale idle host with open transcript turn still sends Esc", func(t *testing.T) {
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		// Written more than hooks.ClaudeFresh ago so liveStatus keeps host's idle, yet the turn has no turn_duration.
		old := time.Now().Add(-5 * time.Minute)
		writeTranscript(t, home, "/tmp/m", sidA, old,
			`{"type":"user","uuid":"u1","timestamp":"`+old.UTC().Format(time.RFC3339)+`","cwd":"/tmp/m","message":{"role":"user","content":"run long test"}}`,
		)
		f.setScreen("w1:p1", empty)
		f.reset()

		res, err := request(t, n, "session.interrupt", map[string]any{"session_id": sidA})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if res["not_running"] == true {
			t.Fatalf("res = %v, open transcript turn should receive Esc", res)
		}
		keys := f.trace("pane.send_keys", "pane.send_input")
		if len(keys) != 1 || !strings.Contains(keys[0], "esc") {
			t.Fatalf("keys = %v, want Esc for open transcript turn", keys)
		}
	})

	t.Run("idle agent discovered only via paneFor refresh presses nothing", func(t *testing.T) {
		n, f, home := herdrNode(t)
		// Snapshot reports the idle Claude, but the live rows cache has not been populated yet.
		f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", "")}, nil))
		writeTranscript(t, home, "/tmp/m", sidA, time.Now(), finishedTurn("/tmp/m")...)
		f.setScreen("w1:p1", empty)
		f.reset()

		res, err := request(t, n, "session.interrupt", map[string]any{"session_id": sidA})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if res["settled"] != true || res["not_running"] != true {
			t.Fatalf("res = %v, want settled and not_running", res)
		}
		if keys := f.trace("pane.send_keys", "pane.send_input"); len(keys) != 0 {
			t.Fatalf("unexpected keys on refreshed idle Claude: %v", keys)
		}
	})
}

func TestInterruptOutsideTmuxClaudeGuard(t *testing.T) {
	dialog := screenFixture(t, "claude-2.1.316-danger-rm-120.txt")
	empty := screenFixture(t, "claude-2.1.312-empty-162.txt")

	t.Run("idle and shell press nothing", func(t *testing.T) {
		for _, status := range []string{"idle", "shell"} {
			t.Run(status, func(t *testing.T) {
				tn := newOwnerTmuxTestNode(t, status, empty, "", false, false)
				res, err := request(t, tn.n, "session.interrupt", map[string]any{"session_id": sidA})
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if res["settled"] != true || res["not_running"] != true {
					t.Fatalf("res = %v, want settled and not_running", res)
				}
				if keys := tn.pane.sentKeys(); len(keys) != 0 {
					t.Fatalf("unexpected keys on %s outside tmux Claude: %v", status, keys)
				}
			})
		}
	})

	t.Run("idle with background command returns turn_over_background without Esc", func(t *testing.T) {
		tn := newOwnerTmuxTestNode(t, "shell", empty, "", false, false)
		now := time.Now().UTC().Format(time.RFC3339)
		writeTranscript(t, tn.n.home, tn.n.home, sidA, time.Now(), append(finishedTurn(tn.n.home),
			`{"type":"assistant","uuid":"a2","timestamp":"`+now+`","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"sleep 600","run_in_background":true}}]}}`,
			`{"type":"user","uuid":"u2","timestamp":"`+now+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"Command running in background with ID: b1. Output is being written to: /tmp/tasks/b1.output"}]}}`,
			`{"type":"system","subtype":"turn_duration","uuid":"d2","parentUuid":"u2","durationMs":1000}`,
		)...)

		_, err := request(t, tn.n, "session.interrupt", map[string]any{"session_id": sidA})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeTurnOverBackground {
			t.Fatalf("err = %v, want %s", err, proto.CodeTurnOverBackground)
		}
		if keys := tn.pane.sentKeys(); len(keys) != 0 {
			t.Fatalf("unexpected keys on outside tmux background-only turn: %v", keys)
		}
	})

	t.Run("busy waiting and dialog still send Esc", func(t *testing.T) {
		for _, tc := range []struct {
			name, status, screen string
		}{
			{"busy", "busy", empty},
			{"waiting", "waiting", empty},
			{"unknown status", "starting", empty},
			{"idle with dialog", "idle", dialog},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tn := newOwnerTmuxTestNode(t, tc.status, tc.screen, "", false, false)
				res, err := request(t, tn.n, "session.interrupt", map[string]any{"session_id": sidA})
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if res["not_running"] == true {
					t.Fatalf("res = %v, unexpected not_running", res)
				}
				keys := tn.pane.sentKeys()
				if len(keys) != 1 || !strings.HasSuffix(keys[0], ":esc") {
					t.Fatalf("keys = %v, want one esc", keys)
				}
			})
		}
	})
}
