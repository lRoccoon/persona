//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/proto"
)

// The thinking effort of a Codex thread the phone drives through its app-server (codex_effort.go), against the
// synthetic app-server of codex_remote_test.go.

func joinPane(t *testing.T, n *Node) {
	t.Helper()
	n.joinCodexPanes(context.Background())
	waitFor(t, "joined", func() bool { route, _ := n.codexRoute(remoteRaw); return route == codexRouteAppServer })
}

func threadOf(c *codexRemote, id string) remoteThread {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threads[id]
}

// pendingOf is the choice kept for a session's next turn/start, as stored ("" none; not checked against a connection).
func pendingOf(n *Node, id string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if p := n.modes[id].Codex; p != nil {
		_, effort := p.Values()
		return effort
	}
	return ""
}

// endTurn finishes the pane's running turn, so the phone's next message is a turn/start again.
func endTurn(t *testing.T, f *remoteFixture, c *codexRemote) {
	t.Helper()
	turn := threadOf(c, remoteRaw).turn
	f.push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": remoteRaw, "turn": map[string]any{"id": turn}}})
	waitFor(t, "the turn ends", func() bool { return threadOf(c, remoteRaw).turn == "" })
}

func paneSettings(t *testing.T) codexapptest.RemoteSettings {
	n, f, c := effortPane(t)
	return settingsFixture(n, f, c)
}

func externalSettings(t *testing.T, threads ...string) codexapptest.RemoteSettings {
	n := remoteTestNode(t)
	n.modes = map[string]sessionModes{}
	f, c := connectRemoteFixture(t, n, t.TempDir(), "one", threads...)
	return settingsFixture(n, f, c)
}

func settingsFixture(n *Node, f *remoteFixture, c *codexRemote) codexapptest.RemoteSettings {
	return codexapptest.RemoteSettings{
		ThreadID: remoteRaw, OtherID: remoteOther, Home: f.home,
		JoinPane:     func(t *testing.T) { joinPane(t, n) },
		WriteRollout: func(t *testing.T) { writeRollout(t, n.home, remoteRaw, n.home, time.Now(), time.Now()) },
		Row:          func(t *testing.T, id string) proto.Session { return paneRow(t, n, id) },
		Rows:         n.codexSessions, SessionInfo: n.sessionInfo, SetModes: n.setModes, SendCodex: n.sendCodex,
		Register: func(thread string) string { return n.registerCodex(f.home, thread, "") },
		Reconnect: func(t *testing.T) codexapptest.RemoteSettings {
			peer, remote := connectRemoteFixture(t, n, f.home, "one", remoteRaw)
			return settingsFixture(n, peer, remote)
		},
		SetModel: func(ctx context.Context, id, model, mode, effort string) error {
			_, _, _, err := n.setModelAndModes(ctx, id, model, mode, effort, false, nil)
			return err
		},
		Request: func(t *testing.T, method string, params map[string]any) (map[string]any, error) {
			return request(t, n, method, params)
		},
		Send:    func(ctx context.Context, id, text string) error { return n.send(ctx, id, text, nil, sendOpts{}) },
		Pending: func(id string) string { return pendingOf(n, id) },
		PendingOn: func(id, thread string) string {
			_, effort := n.pendingCodexSettings(id, c, remoteThread{id: thread}, nil).Values()
			return effort
		},
		Code: refusalCode, Wait: waitFor,
		Thread: func(id string) codexapptest.ThreadState {
			th := threadOf(c, id)
			return codexapptest.ThreadState{Model: th.model, Effort: th.effort, Turn: th.turn, Permissions: th.permissions}
		},
		Join: c.join, HasControl: func(id string) bool {
			owner, thread, ok := c.n.codexEffortThread(id)
			return ok && owner == c && thread.permissions.Supported()
		},
		AwaitApproval: func() {
			c.mu.Lock()
			c.asks["waiting"] = &remoteAsk{thread: remoteRaw, cancel: func() {}}
			active := c.threads[remoteRaw]
			active.turn = "existing"
			active.status = proto.StatusBlocked
			c.threads[remoteRaw] = active
			c.mu.Unlock()
		},
		HasAsk: c.hasThreadAsk,
		Guard: func(name string) {
			if name == "readonly" {
				n.state.put(remoteRaw, sessionState{DispatchReadonly: true})
				return
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			th := c.threads[remoteRaw]
			switch name {
			case "missing":
				th.permissions = codex.ThreadPermissions{}
			case "subagent":
				th.parent = remoteOther
			case "sandbox", "profile":
				raw := `{"approvalsReviewer":"user","approvalPolicy":"never","sandbox":{"type":"readOnly"}}`
				if name == "profile" {
					raw = `{"approvalsReviewer":"user","approvalPolicy":"on-request","activePermissionProfile":{"id":"managed"},"sandbox":{"type":"workspaceWrite"}}`
				}
				var reply codex.ThreadReply[remoteThreadData]
				if err := json.Unmarshal([]byte(raw), &reply); err != nil {
					panic(err)
				}
				reply.Observe(&th.permissions)
			}
			c.threads[remoteRaw] = th
		},
		EndTurn: func(t *testing.T) { endTurn(t, f, c) }, Refresh: c.refresh, LoadModels: c.loadModels, Close: c.close,
		Server: codexapptest.SettingsServer{
			Count: f.count, Push: f.push, Sent: f.sent, ReplyCount: f.replyCount,
			Reject: func(method string, code int) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.reject, f.rejectCode, f.drop = method, code, ""
			},
			Drop: func(method string) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.reject, f.drop = "", method
			},
			Hangup: func(method string) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.hangup = method
			},
			Threads: func(ids []string) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.threads = ids
			},
			Catalog: func(models any, model, effort string) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.models, f.threadModel, f.threadEffort = models, model, effort
			},
			SetEffort: func(effort string) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.threadEffort = effort
			},
			SwitchModel: func(model string) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.reject, f.threadModel = "", model
			},
			Respond: func(response func(string, map[string]any) (any, bool)) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.response = response
			},
		},
	}
}

// Codex in a pane with no app-server (the terminal route) whose session no Codex 0.169 or later started has no /model
// to type (codex_terminal_modes.go) and says so; a compatible CLI keeps the old refusal. Neither offers efforts.
func TestCodexEffortRefusedOffTheAppServer(t *testing.T) {
	n := remoteTestNode(t)
	n.modes = map[string]sessionModes{}
	codexID, traexID := "11111111-2222-3333-4444-555555555555", "66666666-7777-8888-9999-000000000000"
	writeRollout(t, n.home, codexID, n.home, time.Now(), time.Now())
	dir := filepath.Join(n.traexHome(), "sessions", "2026", "01", "01")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-01-01T00-00-00-"+traexID+".jsonl"), []byte(`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"`+traexID+`"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	seedLiveAgent(n, codexID, host.Agent{Agent: "codex", PaneID: "w1:p1", AgentStatus: proto.StatusIdle})
	seedLiveAgent(n, traexID, host.Agent{Agent: traexAgent, PaneID: "w1:p2", AgentStatus: proto.StatusIdle})
	for _, id := range []string{codexID, traexID} {
		_, err := request(t, n, "session.modes", map[string]any{"session_id": id, "effort": "high"})
		if id == codexID && refusalCode(err) != proto.CodeModesCodexVersion {
			t.Errorf("%s: %v", id, err)
		}
		if id == traexID && (err == nil || !strings.Contains(err.Error(), "Codex / TRAE CLI 的会话不支持")) {
			t.Errorf("%s: %v", id, err)
		}
		if s := paneRow(t, n, id); len(s.Efforts) != 0 {
			t.Errorf("%s offers efforts: %v", id, s.Efforts)
		}
	}
}

func TestCodexEffortOnAJoinedPane(t *testing.T) {
	codexapptest.CheckEffortOnAJoinedPane(t, paneSettings(t))
}

func TestCodexEffortPendingGoesWithTheNextTurn(t *testing.T) {
	codexapptest.CheckEffortPendingGoesWithTheNextTurn(t, paneSettings(t))
}

func TestCodexEffortFailuresKeepNothing(t *testing.T) {
	codexapptest.CheckEffortFailuresKeepNothing(t, paneSettings(t))
}

func TestCodexEffortPendingStaysWithItsConnection(t *testing.T) {
	codexapptest.CheckEffortPendingStaysWithItsConnection(t, externalSettings(t, remoteRaw))
}

func TestCodexEffortFollowsTheModel(t *testing.T) {
	codexapptest.CheckEffortFollowsTheModel(t, externalSettings(t, remoteRaw))
}

func TestCodexAppServerModelSwitchAndPendingFallback(t *testing.T) {
	codexapptest.CheckAppServerModelSwitchAndPendingFallback(t, paneSettings(t))
}

func TestCodexAppServerPendingNoEffortModelClearsThreadEffort(t *testing.T) {
	codexapptest.CheckAppServerPendingNoEffortModelClearsThreadEffort(t, paneSettings(t))
}

func TestCodexAgentPermissionExternalIsolation(t *testing.T) {
	codexapptest.CheckAgentPermissionExternalIsolation(t, externalSettings(t, remoteRaw, remoteOther))
}

func TestCodexAgentPermissionRoundTrip(t *testing.T) {
	codexapptest.CheckAgentPermissionRoundTrip(t, paneSettings)
}

func TestCodexAgentPermissionUnconfirmed(t *testing.T) {
	codexapptest.CheckAgentPermissionUnconfirmed(t, paneSettings)
}

func TestCodexAgentPermissionGuards(t *testing.T) {
	codexapptest.CheckAgentPermissionGuards(t, paneSettings)
}

func TestCodexSettingsReadbackMismatch(t *testing.T) {
	codexapptest.CheckSettingsReadbackMismatch(t, paneSettings)
}
