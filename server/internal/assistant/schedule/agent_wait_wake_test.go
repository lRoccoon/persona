package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgentWaitWakeRefusedThenConfirmed(t *testing.T) {
	for _, outcome := range []string{"hit", "timeout"} {
		t.Run(outcome, func(t *testing.T) {
			b := platformtest.NewBase(t)
			target := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusDone}
			id, text := "wait-until:original", "wait ended: "+outcome
			blocked, queued, delivered := true, false, false
			var ids []string
			b.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
				p := params.(map[string]any)
				if machine != "box" || p["session_id"] != "worker" {
					t.Fatalf("wrong target: %s %v", machine, p)
				}
				switch method {
				case "session.items":
					items := []proto.Item{{Role: "user", ClientMsgID: "another-message"}}
					if queued {
						items = append(items, proto.Item{Role: "user", ClientMsgID: id, Queued: true})
					}
					if delivered {
						items = append(items, proto.Item{Role: "user", ClientMsgID: id})
					}
					return map[string]any{"items": items}, nil
				case "session.send":
					if p["text"] != text {
						t.Fatalf("wake changed: %v", p)
					}
					ids = append(ids, p["client_msg_id"].(string))
					if blocked {
						return nil, &rpc.Error{Code: "dialog_open", Message: "picker", Data: json.RawMessage(`{"delivered":"none","dialog":"Approaching rate limits"}`)}
					}
					queued = true
					return map[string]any{"ok": true, "queued": true}, nil
				default:
					t.Fatalf("unexpected call: %s", method)
				}
				return nil, nil
			})
			for i := 0; i < 2; i++ {
				err := SendAgentWaitWake(t.Context(), b, target, id, text, i > 0)
				var re *rpc.Error
				if !errors.As(err, &re) || re.Code != "dialog_open" {
					t.Fatalf("lost refusal: %v", err)
				}
			}
			blocked = false
			if SendAgentWaitWake(t.Context(), b, target, id, text, true) == nil {
				t.Fatal("queued is not delivered")
			}
			if SendAgentWaitWake(t.Context(), b, target, id, text, true) == nil || len(ids) != 3 {
				t.Fatal("resent a queued wake")
			}
			delivered = true
			for i := 0; i < 2; i++ {
				if err := SendAgentWaitWake(t.Context(), b, target, id, text, true); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Equal(ids, []string{id, id, id}) {
				t.Fatalf("changed IDs or repeated delivery: %v", ids)
			}
		})
	}
}

// A wake into a nearly full conversation asks the node to compact it first, as agent_send already does (#32334). The
// compaction takes minutes, so this send cannot keep the ordinary 90-second wake wait; a conversation with room left
// keeps it and asks for nothing.
func TestAgentWaitWakeAsksANearlyFullConversationToCompactFirst(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tokens int32
		window int32
		want   bool
	}{
		{"nearly full", 190_000, 200_000, true},
		{"unsupported agy", 190_000, 200_000, false},
		{"idle agy", 190_000, 200_000, true},
		{"assistant agy", 190_000, 200_000, true},
		{"room left", 120_000, 200_000, false},
		{"unknown window", 190_000, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := platformtest.NewBase(t)
			target := proto.Session{MachineID: "box", SessionID: "worker", ContextTokens: tc.tokens, ContextWindow: tc.window}
			switch tc.name {
			case "unsupported agy":
				target.Agent = "agy"
			case "assistant agy":
				target.Agent, target.Assistant = "agy", true
			case "idle agy":
				target.Agent, target.SourceKind, target.Status = "agy", proto.SourceRuntime, proto.StatusIdle
				target.Capabilities = &proto.SessionCapabilities{Send: true, IdleCompactIfFull: true}
			}
			var sent map[string]any
			var deadline time.Time
			b.HandleCalls(func(ctx context.Context, machine, method string, params any) (any, error) {
				if machine != "box" || method != "session.send" {
					t.Fatalf("unexpected call: %s to %s", method, machine)
				}
				sent = params.(map[string]any)
				deadline, _ = ctx.Deadline()
				return map[string]any{"ok": true}, nil
			})
			if err := SendAgentWaitWake(t.Context(), b, target, "wait-until:x", "the wait ended", false); err != nil {
				t.Fatal(err)
			}
			if got, _ := sent["compact_if_full"].(bool); got != tc.want {
				t.Fatalf("compact_if_full = %v, want %v: %v", got, tc.want, sent)
			}
			if (sent["require_idle_compact"] == true) != (tc.name == "idle agy") {
				t.Fatalf("unexpected strict marker: %v", sent)
			}
			wait := time.Until(deadline)
			if tc.want && wait < 10*time.Minute {
				t.Fatalf("wake wait %s does not cover a compaction", wait)
			}
			if !tc.want && wait > 2*time.Minute {
				t.Fatalf("ordinary wake wait grew to %s", wait)
			}
		})
	}
}

// A refusal that names a permanent cause cannot be replayed: the wake reports it so the caller stops, while the
// transient upstream and network failures keep the ordinary retry (#32334).
func TestAgentWaitWakeClassifiesPermanentRefusals(t *testing.T) {
	for _, tc := range []struct {
		name      string
		message   string
		permanent bool
	}{
		{"bare status", "400 INVALID_ARGUMENT: messages: text content blocks must be non-empty", true},
		{"status only", "INVALID_ARGUMENT", true},
		{"context too long", "context_length_exceeded: the model's context window is full", true},
		{"signed out", "401 invalid_api_key", true},
		{"peer closed", "connection reset by peer", false},
		{"rate limited", "429 rate limit exceeded", false},
		{"upstream", "503 service unavailable", false},
		{"unauthorized", "401", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := platformtest.NewBase(t)
			target := proto.Session{MachineID: "box", SessionID: "worker"}
			b.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
				if machine != "box" || method != "session.send" {
					t.Fatalf("unexpected call: %s to %s", method, machine)
				}
				return nil, errors.New(tc.message)
			})
			err := SendAgentWaitWake(t.Context(), b, target, "wait-until:x", "the wait ended", false)
			if err == nil {
				t.Fatal("a refused wake was reported as delivered")
			}
			if got := errors.Is(err, ErrWakeRefused); got != tc.permanent {
				t.Fatalf("permanent = %v, want %v: %v", got, tc.permanent, err)
			}
		})
	}
}
