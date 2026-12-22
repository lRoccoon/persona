//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func explicitAgyFixture(t *testing.T, tokens, window int32) (*Node, *fakeRuntime, proto.Session) {
	t.Helper()
	n, host, _ := runtimeCompactFixture(t)
	row := proto.Session{
		SessionID: "agy-22222222-3333-4444-5555-666666666666", Cwd: filepath.Join(n.home, "project"),
		Status: proto.StatusIdle, Rev: 1, UpdatedAt: time.Now().UTC(),
		ContextTokens: tokens, ContextWindow: window,
		Capabilities: &proto.SessionCapabilities{Send: true, IdleCompactIfFull: true},
	}
	n.state.put(row.SessionID, sessionState{Launcher: "agy", Cwd: row.Cwd})
	pushAgyRow(t, n, host, row)
	return n, host, row
}

func explicitAgySend(ctx context.Context, n *Node, id string) (any, error) {
	raw, _ := json.Marshal(map[string]any{"session_id": id, "text": "next", "compact_if_full": true, "client_msg_id": "explicit-task"})
	return n.handle(ctx, "session.send", raw)
}

func TestAgyExplicitCompactBoundary(t *testing.T) {
	for _, window := range []int32{0, 100000} {
		n, host, row := explicitAgyFixture(t, 84999, window)
		res, err := explicitAgySend(t.Context(), n, row.SessionID)
		if err != nil || len(host.got("session.send")) != 1 || res.(map[string]any)["compacted"] != nil || !strings.Contains(string(host.got("session.send")[0]), "next") {
			t.Fatalf("window %d: %v %v sends %s", window, res, err, host.got("session.send"))
		}
	}
}

func requireAgyNotSent(t *testing.T, err error) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || deliveredOf(re) != deliveredNone || re.Code != proto.CodeCompactFailed || !(strings.Contains(err.Error(), "not sent") || strings.Contains(err.Error(), "未发送")) {
		t.Fatalf("expected undelivered compact failure, got %v", err)
	}
}

func TestAgyExplicitCompactGuards(t *testing.T) {
	for _, reason := range []string{"old", "busy", "pending", "quota", "slots", "unmanaged", "remote"} {
		t.Run(reason, func(t *testing.T) {
			n, host, row := explicitAgyFixture(t, 85000, 100000)
			id := row.SessionID
			h := n.runtimes.ownerOf(id)
			switch reason {
			case "old":
				row.Capabilities = nil
			case "busy":
				row.Status = proto.StatusWorking
			case "pending":
				n.setPendingInteractionSessions([]string{id})
			case "quota":
				scope := agyIdleQuotaScope(h, row)
				n.agyQuota.Restore(&devicewire.AgyIdleQuotas{Scopes: map[string]devicewire.AgyIdleQuota{scope: {Failures: 1, FailedAt: time.Now()}}}, nil, n.logger)
			case "slots":
				for n.tryAcquireAgyIdleSlot() {
					defer n.releaseAgyIdleSlot()
				}
			case "unmanaged":
				id = "agy-33333333-3333-4444-5555-666666666666"
				row.SessionID = id
			case "remote":
				h.mu.Lock()
				h.hello.Caps.RemoteAgent = true
				h.mu.Unlock()
			}
			row.Rev++
			pushAgyRow(t, n, host, row)
			_, err := explicitAgySend(t.Context(), n, id)
			requireAgyNotSent(t, err)
			if got := host.got("session.send"); len(got) != 0 {
				t.Fatalf("delivered %s", got)
			}
		})
	}
}

func TestAgyExplicitCompactGeneration(t *testing.T) {
	for _, result := range []string{"success", "missing", "close", "cancel", "failure", "pending"} {
		t.Run(result, func(t *testing.T) {
			n, host, row := explicitAgyFixture(t, 85000, 100000)
			id := row.SessionID
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 2)
			send := func() {
				res, err := explicitAgySend(ctx, n, id)
				if err == nil && result == "success" && res.(map[string]any)["compacted"] != true {
					t.Errorf("receipt %v", res)
				}
				done <- err
			}
			go send()
			waitFor(t, "compact or refusal", func() bool { return len(host.got("session.send")) != 0 || len(done) > 0 })
			if len(host.got("session.send")) == 0 {
				t.Fatal(<-done)
			}
			var p struct {
				Text       string
				Generation string `json:"compaction_generation"`
			}
			if err := json.Unmarshal(host.got("session.send")[0], &p); err != nil || p.Text != "/compact" || p.Generation == "" {
				t.Fatalf("compact %s", host.got("session.send"))
			}
			h := n.runtimes.ownerOf(id)
			if n.runtimes.settleGeneration(h, id, "", "stale", true) || n.runtimes.settleCompaction(h, id, "") {
				t.Fatal("accepted stale result")
			}
			row.Rev++
			pushAgyRow(t, n, host, row)
			if !n.runtimes.compacting(id) {
				t.Fatal("idle row released the input")
			}
			event := map[string]any{"session_id": id, "generation": p.Generation, "checkpoint": result != "missing"}
			switch result {
			case "success":
				go func() { _, err := explicitAgySend(ctx, n, id); done <- err }()
			case "cancel":
				cancel()
				requireAgyNotSent(t, <-done)
			case "close":
				n.runtimes.markClosedAtGen(h, id, 0, false)
			case "pending":
				n.setPendingInteractionSessions([]string{id})
			case "failure":
				event["error"] = "compaction interrupted"
			}
			if err := host.peer.Notify("session.compaction.settled", event); err != nil {
				t.Fatal(err)
			}
			if result == "success" {
				for range 2 {
					if err := <-done; err != nil {
						t.Fatal(err)
					}
				}
				if _, err := explicitAgySend(ctx, n, id); err != nil {
					t.Fatal(err)
				}
				got := host.got("session.send")
				if len(got) != 2 || !strings.Contains(string(got[1]), "next") {
					t.Fatalf("sends %s", got)
				}
				return
			}
			if result != "cancel" {
				requireAgyNotSent(t, <-done)
			}
			if result == "missing" || result == "failure" {
				_, err := explicitAgySend(ctx, n, id)
				requireAgyNotSent(t, err)
			}
			waitFor(t, "slot released", func() bool { n.agyIdleMu.Lock(); defer n.agyIdleMu.Unlock(); return n.agyIdleInFlight == 0 })
			if got := host.got("session.send"); len(got) != 1 {
				t.Fatalf("sends %s", got)
			}
		})
	}
}
