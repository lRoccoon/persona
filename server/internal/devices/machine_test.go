package devices

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestFakeNode is not a test: run as a subprocess (PERSONA_FAKE_NODE=1) it is a node on stdio answering every call.
func TestFakeNode(t *testing.T) {
	if os.Getenv("PERSONA_FAKE_NODE") != "1" {
		t.Skip("helper process")
	}
	p := rpc.New("n", os.Stdout)
	p.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return map[string]any{"pid": os.Getpid()}, nil
	}
	_ = p.Serve(context.Background(), os.Stdin)
	os.Exit(0)
}

// "Reconnect" closed the peer but kept waiting for the ssh process to end, which it never did: the machine stayed
// online with every call failing (rpc: connection closed) until the hub restarted (2026-10-31, found sending a
// message during a reconnect). A reconnect must end in a new, working connection.
func TestReconnectGivesAWorkingConnection(t *testing.T) {
	h := newTestDevices(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box", Kind: "local"})
	var started atomic.Int32
	m.nodeCmd = func(ctx context.Context) *exec.Cmd {
		started.Add(1)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFakeNode$")
		cmd.Env = append(os.Environ(), "PERSONA_FAKE_NODE=1")
		return cmd
	}
	runMachine(t, m)
	pid := func() (int, error) {
		var out struct {
			PID int `json:"pid"`
		}
		cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer ccancel()
		err := m.call(cctx, "ping", map[string]any{}, &out)
		return out.PID, err
	}
	waitPID := func(not int) int {
		deadline := time.Now().Add(15 * time.Second)
		var err error
		for time.Now().Before(deadline) {
			var p int
			if p, err = pid(); err == nil && p != not {
				return p
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("no working connection (last error %v, %d node processes started)", err, started.Load())
		return 0
	}
	first := waitPID(0)
	m.reconnect()
	if _, err := pid(); err != nil && !errors.Is(err, rpc.ErrClosed) && !errors.Is(err, errOffline) {
		t.Fatalf("during the reconnect: %v", err)
	}
	if second := waitPID(first); second == first {
		t.Fatal("still the old node")
	}
}

func assertSSHIsolationOptions(t *testing.T, what string, args []string) {
	t.Helper()
	wantOpts := []string{"ControlMaster=no", "ControlPath=none", "ClearAllForwardings=yes"}
	for _, opt := range wantOpts {
		found := false
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-o" && args[i+1] == opt {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s: ssh args %q missing -o %s", what, args, opt)
		}
	}
}

func TestHubSSHInvocationsDisableMultiplexingAndForwardings(t *testing.T) {
	t.Run("machine command", func(t *testing.T) {
		m := &Machine{cfg: MachineConfig{ID: "box", Kind: "ssh", SSHHost: "box.example"}}
		cmd := m.command(context.Background())
		assertSSHIsolationOptions(t, "Machine.command", cmd.Args)
	})

	t.Run("link switch ssh", func(t *testing.T) {
		d := newTestDevices(t)
		var captured []string
		d.switches.run = func(_ context.Context, _ string, argv []string, _ io.Reader, _ io.Writer) (int, error) {
			captured = append([]string(nil), argv...)
			return 0, nil
		}
		r := &linkSwitchRun{d: d, rec: linkSwitchRecord{MachineID: "box", SSHHost: "box.example", Operation: "ls_test"}}
		exit, _ := r.ssh(context.Background(), "probe", "true", nil, time.Second)
		if exit != 0 {
			t.Fatalf("linkSwitchRun.ssh exit = %d, want 0", exit)
		}
		assertSSHIsolationOptions(t, "linkSwitchRun.ssh", captured)
	})

	t.Run("tailcat directWorks", func(t *testing.T) {
		dir := t.TempDir()
		argsFile := filepath.Join(dir, "ssh-args.txt")
		script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + argsFile + "'\nexit 0\n"
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		m := &Machine{cfg: MachineConfig{ID: "box", Kind: "ssh", SSHHost: "box.example"}}
		if err := m.directWorks(context.Background()); err != nil {
			t.Fatalf("directWorks: %v", err)
		}
		raw, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		assertSSHIsolationOptions(t, "Machine.directWorks", strings.Split(strings.TrimSpace(string(raw)), "\n"))
	})
}

func TestMachineCallMarksPreWriteOfflineAndClosedPeerNotSent(t *testing.T) {
	t.Run("offline_nil_peer", func(t *testing.T) {
		d := newTestDevices(t)
		m := newMachine(d, MachineConfig{ID: "off", Name: "off"})
		err := m.call(t.Context(), "session.start", map[string]any{}, nil)
		if !errors.Is(err, apierr.ErrOffline) || !errors.Is(err, rpc.ErrNotSent) {
			t.Fatalf("offline nil peer err = %v, want apierr.ErrOffline + rpc.ErrNotSent", err)
		}
	})

	t.Run("reloading_nil_peer", func(t *testing.T) {
		d := newTestDevices(t)
		m := newMachine(d, MachineConfig{ID: "reload", Name: "reload"})
		m.mu.Lock()
		m.reloadUntil = time.Now().Add(time.Minute)
		m.mu.Unlock()
		err := m.callOnce(t.Context(), "session.start", map[string]any{}, nil, nil)
		if !errors.Is(err, apierr.ErrReconnecting) || !errors.Is(err, rpc.ErrNotSent) {
			t.Fatalf("reloading nil peer err = %v, want apierr.ErrReconnecting + rpc.ErrNotSent", err)
		}
	})

	t.Run("closed_peer_before_write", func(t *testing.T) {
		d := newTestDevices(t)
		m := newMachine(d, MachineConfig{ID: "closed", Name: "closed"})
		clientConn, serverConn := net.Pipe()
		p := rpc.New("closed", clientConn)
		served := make(chan struct{})
		go func() {
			_ = p.Serve(context.Background(), clientConn)
			close(served)
		}()
		_ = serverConn.Close()
		_ = clientConn.Close()
		<-served
		<-p.Done()
		m.mu.Lock()
		m.peer = p
		m.mu.Unlock()
		err := m.call(t.Context(), "session.start", map[string]any{}, nil)
		if !errors.Is(err, apierr.ErrOffline) || !errors.Is(err, rpc.ErrNotSent) {
			t.Fatalf("closed peer before write err = %v, want apierr.ErrOffline + rpc.ErrNotSent", err)
		}
	})

	t.Run("written_then_dropped_mid_flight_not_marked_not_sent", func(t *testing.T) {
		d := newTestDevices(t)
		m := newMachine(d, MachineConfig{ID: "drop", Name: "drop"})
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()
		p := rpc.New("drop", clientConn)
		go func() { _ = p.Serve(context.Background(), clientConn) }()
		// Simulate a node that receives the written request frame and drops the link before replying.
		readStarted := make(chan struct{})
		go func() {
			buf := make([]byte, 4096)
			if n, _ := serverConn.Read(buf); n > 0 {
				close(readStarted)
			}
			_ = serverConn.Close()
		}()
		m.mu.Lock()
		m.peer = p
		m.info = proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: nodeproto.Announced}
		m.mu.Unlock()
		err := m.callOnce(t.Context(), "session.start", map[string]any{}, nil, nil)
		select {
		case <-readStarted:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected request bytes to be written before drop; callOnce err = %v", err)
		}
		if err == nil {
			t.Fatal("expected mid-flight disconnect error, got nil")
		}
		if errors.Is(err, rpc.ErrNotSent) {
			t.Fatalf("mid-flight disconnect after request was written must not be marked rpc.ErrNotSent: %v", err)
		}
	})
}
