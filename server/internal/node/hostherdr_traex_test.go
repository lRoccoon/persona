//go:build !windows

package node

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Drive session.send through classic herdr's agent.prompt RPC. On Windows herdrHost
// uses a separate paste-and-submit path (windows_prompt_test.go).
func TestHerdrTraexPromptDelivery(t *testing.T) {
	const unnamed = "agent w1:p1 is not an active named agent"
	const box = "──────────────── Task ─\n❯ \x1b[2mImplement {feature}\x1b[0m\n───────────────────────\n" +
		"  model · ~/project · Context 28% left\n  ☢ Full Access (shift+tab to cycle) · ? for shortcuts · ← for agents"
	const text = "Check the changes"
	for _, tc := range []struct {
		name, message, label, foreground, wantCode string
		pending                                    bool
	}{
		{"claimed CLI", unnamed, traexAgent, traexAgent, "", false},
		{"back at shell", unnamed, traexAgent, "bash", notRunning, false},
		{"startup blocked", "agent w1:p1 is blocked during startup and is not ready for prompts", traexAgent, traexAgent, notDelivered, false},
		{"launching", "agent w1:p1 is not ready", traexAgent, traexAgent, notDelivered, false},
		{"foreground changed", "agent w1:p1 is no longer the pane foreground process", traexAgent, traexAgent, notDelivered, false},
		{"managed launch", unnamed, "codex", "codex", notDelivered, true},
		{"pending launch with custom label", unnamed, traexAgent, traexAgent, notDelivered, true},
		{"identity unavailable", unnamed, "", traexAgent, notDelivered, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, _ := herdrNode(t)
			seedLiveAgent(n, threadMain, host.Agent{Agent: traexAgent, PaneID: cxPane, AgentStatus: proto.StatusIdle})
			f.setScreen(cxPane, box)
			f.reply("agent.prompt", herdrFail{Code: "agent_not_ready", Message: tc.message})
			f.reply("agent.get", map[string]any{"agent": map[string]any{"agent": tc.label, "launch_pending": tc.pending, "pane_id": cxPane}})
			f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{map[string]any{"name": tc.foreground}}}})

			// Callers that use hostPrompt directly must retain proof that nothing was typed.
			t.Run("direct prompt", func(t *testing.T) {
				err := n.hostPrompt(t.Context(), cxPane, text)
				canFallback := tc.wantCode == "" || tc.wantCode == notRunning
				if errors.Is(err, host.ErrNoAgent) != canFallback || errors.Is(err, host.ErrAgentBlocked) {
					t.Fatalf("unexpected prompt markers: %v", err)
				}
				if code, data := refusalOf(t, deliveryRefusal(err)); code != notDelivered || data["delivered"] != deliveredNone {
					t.Fatalf("direct prompt = %q %v", code, data)
				}
			})
			f.reset()
			if tc.wantCode == "" {
				// The first confirmation read still sees the paste. Only the next
				// read sees the placeholder after the TUI consumes Enter.
				draft := strings.Replace(box, "\x1b[2mImplement {feature}\x1b[0m", text, 1)
				f.screenSteps(cxPane, func(c herdrCall) bool {
					return c.Method == "pane.send_text" || c.Method == "pane.read"
				}, box, box, draft, box)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			_, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": threadMain, "text": text})
			writes := f.trace("pane.send_text", "pane.send_keys")
			if tc.wantCode != "" {
				code, data := refusalOf(t, err)
				if code != tc.wantCode || data["delivered"] != deliveredNone || len(writes) != 0 {
					t.Fatalf("refusal = %q %v, writes %v", code, data, writes)
				}
				if tc.wantCode == notRunning && data["reason"] != notRunningAgentExited {
					t.Fatalf("shell refusal = %v", data)
				}
				return
			}
			if err != nil {
				t.Fatalf("session.send = %+v, writes %v", err, writes)
			}
			assertTrace(t, f.trace("agent.prompt", "pane.process_info", "pane.send_text", "pane.send_keys"), []string{
				call("agent.prompt", map[string]any{"target": cxPane, "text": text}),
				call("pane.process_info", map[string]any{"pane_id": cxPane}),
				call("pane.send_text", map[string]any{"pane_id": cxPane, "text": pasteStart + text + pasteEnd}),
				sendKeys(cxPane, "enter"),
			})
			reads := f.trace("pane.send_keys", "pane.read")
			if len(reads) < 4 || reads[len(reads)-3] != sendKeys(cxPane, "enter") {
				t.Fatalf("missing composer confirmation after Enter: %v", reads)
			}
		})
	}
}
