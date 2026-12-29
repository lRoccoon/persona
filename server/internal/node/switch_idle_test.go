package node

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSwitchRejectsMissingAuthorityAndUnlistedRuntime(t *testing.T) {
	n := new(Node)
	if n.verifySwitchIdle(t.Context()) {
		t.Fatal("missing sources declared idle")
	}
	b := &runtimeRegistry{conns: map[int]*runtimeConn{1: {ready: true}}}
	if b.switchPeers() != nil {
		t.Fatal("unlisted runtime declared idle")
	}
	b.conns = nil
	turn := &agy.WorkTurn{InFlight: 1}
	b.agyWork = map[string]*agy.WorkTurn{"conversation": turn}
	if b.switchPeers() != nil {
		t.Fatal("unlisted AGY turn did not block")
	}
	turn.InFlight = 0
	turn.Active = true
	if b.switchPeers() != nil {
		t.Fatal("settling AGY turn did not block")
	}
	turn.Active = false
	if b.switchPeers() == nil {
		t.Fatal("settled turn still blocking")
	}
}

func TestSwitchIgnoresOnlyQuiescentPackageOnlyConnections(t *testing.T) {
	c := newPipeRuntimeConn(t, nil)
	b := &runtimeRegistry{conns: map[int]*runtimeConn{1: c}}
	c.updateOnly = true
	if p := b.switchPeers(); p == nil || len(p) != 0 {
		t.Fatal("package-only companion required a list")
	}
	c.updateOnly = false
	c.ready, c.sessionsListed = true, true
	if b.switchPeers() != nil {
		t.Fatal("unannounced probe allowed")
	}
	c.hello.Caps.CheckIdle = true
	if p := b.switchPeers(); len(p) != 1 || p[c] != c.peer {
		t.Fatal("ready peer omitted")
	}
}

// stopHerdr leaves n with nothing going on, a herdr whose command says that no server runs, and the hosts others. It
// returns that herdr's socket.
func stopHerdr(t *testing.T, n *Node, others ...host.Host) (socket string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake herdr is a shell script")
	}
	dir := t.TempDir()
	socket = filepath.Join(dir, "herdr.sock")
	bin := writeExecutable(t, filepath.Join(dir, "herdr"), `#!/bin/sh
echo '{"error":{"code":"server_not_running","message":"no herdr server is running"}}' >&2
exit 1
`)
	n.hosts.Set(append(herdrHosts(&herdr.Client{Bin: bin, Socket: socket}).All(), others...)...)
	n.stateReady = make(chan struct{})
	close(n.stateReady)
	n.runtimes = newRuntimeRegistry()
	n.eng.botmuxSaid.Store(true)
	n.resetSignals()
	return socket
}

// Without a herdr server a computer has no herdr terminals and can say it is idle; work anywhere else counts as ever.
func TestSwitchIdleWithoutAHerdrServer(t *testing.T) {
	in := func(kind, pane, status string) *inventoryHost {
		return &inventoryHost{bareHost: bareHost{kind: kind}, agents: []host.Agent{claudeIn(pane, sidB, status)}}
	}
	for _, tc := range []struct {
		name   string
		claude string            // what Claude Code's own record says of a claude process; "": there is none
		env    map[string]string // the terminal it runs in; nil: one of the user's
		other  *inventoryHost    // another terminal host of the computer
		last   string            // what herdr last said of an agent, before it stopped
		idle   bool
	}{
		{name: "nothing runs", idle: true},
		{name: "a claude at rest in a terminal of the user's", claude: "idle", idle: true},
		{name: "a claude at work in a terminal of the user's", claude: "busy"},
		{name: "a claude at rest in tmux", claude: "idle", env: map[string]string{tmuxEnv: "/tmp/tmux-501/default,1,0"}, idle: true},
		{name: "a claude at work in tmux", claude: "busy", env: map[string]string{tmuxEnv: "/tmp/tmux-501/default,1,0"}},
		{name: "an agent at rest in herdr-core", other: in(host.HerdrCore, "herdr-core:t1", proto.StatusIdle), idle: true},
		{name: "an agent at work in herdr-core", other: in(host.HerdrCore, "herdr-core:t1", proto.StatusWorking)},
		{name: "an agent at rest in Orca", other: in(host.Orca, orcaPane, proto.StatusIdle), idle: true},
		{name: "an agent at work in Orca", other: in(host.Orca, orcaPane, proto.StatusWorking)},
		{name: "an agent waiting in Orca", other: in(host.Orca, orcaPane, proto.StatusBlocked)},
		{name: "herdr stopped with an agent at rest", last: proto.StatusIdle, idle: true},
		{name: "herdr stopped with an agent at work", last: proto.StatusWorking}, // the row stays until herdr runs again
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, cwd := codexHistoryNode(t)
			var others []host.Host
			if tc.other != nil {
				others = append(others, tc.other)
			}
			stopHerdr(t, n, others...)
			if tc.last != "" {
				seedHostAnswer(n, host.Herdr, 1, []host.Agent{claudeIn("w1:p1", sidB, tc.last)}, nil)
			}
			if pid := os.Getpid(); tc.claude != "" {
				writeTranscript(t, n.home, cwd, sidA, time.Now(), `{"type":"custom-title","customTitle":"x"}`)
				writeFile(t, filepath.Join(mkdir(t, filepath.Join(n.home, ".claude", "sessions")), fmt.Sprintf("%d.json", pid)), fmt.Sprintf(
					`{"pid":%d,"sessionId":%q,"cwd":%q,"entrypoint":"cli","kind":"interactive","status":%q,"statusUpdatedAt":%d}`,
					pid, sidA, cwd, tc.claude, time.Now().UnixMilli()))
			}
			paneEnvOfPID = func(int) map[string]string { return tc.env } // herdrNode puts it back
			if got := n.verifySwitchIdle(t.Context()); got != tc.idle {
				t.Fatalf("idle = %t, want %t", got, tc.idle)
			}
		})
	}
}

func idleRestartNode(t *testing.T) (*Node, *fakeHerdr, string) {
	t.Helper()
	n, f, home := restartedNode(t)
	n.codices = newCodexRegistry()
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
	fixtureCodexIndex(n.codices)
	n.configureCodex(proto.CodexConfig{})
	n.stateReady, n.runtimes = make(chan struct{}), newRuntimeRegistry()
	close(n.stateReady)
	n.eng.botmuxSaid.Store(true)
	n.resetSignals()
	return n, f, home
}

// The check only looks: a session the computer's restart cut off stays as it was listed, and holds nothing back.
func TestSwitchIdleAfterARestartWithoutHerdr(t *testing.T) {
	n, _, _ := idleRestartNode(t)
	stopHerdr(t, n)
	for range 2 {
		if !n.verifySwitchIdle(t.Context()) {
			t.Fatal("not idle")
		}
		notInterrupted(t, n, cachedSessions(n), "after the check")
	}
}

// #47641: verifySwitchIdle passes when RestartGone is attested, fails closed on scan error, and strips runtime RestartGone.
func TestVerifySwitchIdleRestartGone(t *testing.T) {
	for _, tc := range []struct {
		name              string
		asst, corrupt, ok bool
	}{{"agent", false, false, true}, {"assistant", true, false, true}, {"corrupt fail-closed", false, true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := idleRestartNode(t)
			st := n.state.Sessions[sidA]
			st.RuntimeAssistant = tc.asst
			n.state.Sessions[sidA] = st
			if tc.corrupt {
				writeFile(t, filepath.Join(mkdir(t, filepath.Join(home, ".claude", "sessions")), "23456.json"), "{corrupt")
			}
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			if r := restartRow(t, n, listSessions(t, n)); n.verifySwitchIdle(t.Context()) != tc.ok || r.Status != proto.StatusInterrupted || r.RestartGone() != tc.ok {
				t.Fatalf("want idle/restart_gone=%t, got status=%q restart_gone=%v", tc.ok, r.Status, r.RestartGone())
			}
		})
	}
	n, _, _ := idleRestartNode(t)
	h := n.runtimes.add(newPipeRuntimeConn(t, nil).peer)
	h.ready = true
	forged := proto.Session{SessionID: sidA, Status: proto.StatusInterrupted, SourceKind: proto.SourceRuntime}
	forged.SetRestartGone(true)
	n.runtimes.setSessions(h, []proto.Session{forged})
	if got := n.runtimes.appendSessions(nil); len(got) != 1 || got[0].RestartGone() {
		t.Fatalf("runtime kept RestartGone: %+v", got)
	}
}

// What cleans up after a session goes on refusing without a herdr server: a wrong "nothing runs there" deletes files
// somebody still works on. And a server that only lost its socket file, which herdr calls stopped, is no idle computer.
func TestNoHerdrServerIsNoEvidenceForCleanUp(t *testing.T) {
	n, _, cwd := codexHistoryNode(t)
	socket := stopHerdr(t, n)
	if !n.verifySwitchIdle(t.Context()) {
		t.Fatal("the idle check does not take it for no terminals")
	}
	if err := n.refreshHostInventory(t.Context(), true); err == nil || errors.Is(err, host.ErrNotRunning) {
		t.Fatalf("the strict inventory: %v, want it refused", err)
	}
	if n.workspaceLaunchStopped(t.Context(), cwd, sidA, true, false) || (localWorkspaceHost{n}).Refresh(t.Context()) == nil {
		t.Fatal("a launch was called stopped, or a workspace removal went on")
	}
	if runtime.GOOS != "linux" {
		return // elsewhere the system is asked for herdr's processes, and this one is not called herdr
	}
	server, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	if n.verifySwitchIdle(t.Context()) {
		t.Fatal("idle while a herdr server runs that nobody can ask")
	}
}
