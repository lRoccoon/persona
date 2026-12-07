package devices

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func withTransferStepTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	prev := nodeUpdateTransferStepTimeout
	nodeUpdateTransferStepTimeout = d
	t.Cleanup(func() { nodeUpdateTransferStepTimeout = prev })
}

func withDeployTimers(t *testing.T, wait, poll, idle, settle time.Duration) {
	t.Helper()
	prevWait, prevPoll, prevIdle, prevSettle := deployWait, deployPoll, deployTransferIdle, deployTailcatSettle
	deployWait = wait
	deployPoll = poll
	deployTransferIdle = idle
	deployTailcatSettle = settle
	t.Cleanup(func() {
		deployWait = prevWait
		deployPoll = prevPoll
		deployTransferIdle = prevIdle
		deployTailcatSettle = prevSettle
	})
}

func withPackageDownloadIdle(t *testing.T, d time.Duration) {
	t.Helper()
	prev := packageDownloadIdle
	packageDownloadIdle = d
	t.Cleanup(func() { packageDownloadIdle = prev })
}

func TestReplacementProcessReadyMatrix(t *testing.T) {
	p1 := &rpc.Peer{}
	p2 := &rpc.Peer{}
	now := time.Now().UTC()
	instOld := &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: now}
	instNew := &proto.NodeInstance{ID: "inst-new", PID: 100, StartedAt: now.Add(time.Second)}

	cases := []struct {
		name       string
		info       proto.NodeInfo
		record     *nodeDeployRecord
		commitPeer *rpc.Peer
		peer       *rpc.Peer
		preVersion string
		want       bool
	}{
		{
			name:   "nil record fails closed",
			info:   proto.NodeInfo{Version: "v2", Instance: instNew},
			record: nil,
			peer:   p2,
			want:   false,
		},
		{
			name:   "empty target fails closed",
			info:   proto.NodeInfo{Version: "", Instance: instNew},
			record: &nodeDeployRecord{Target: ""},
			peer:   p2,
			want:   false,
		},
		{
			name:   "empty version fails closed",
			info:   proto.NodeInfo{Version: "", Instance: instNew},
			record: &nodeDeployRecord{Target: "v2"},
			peer:   p2,
			want:   false,
		},
		{
			name:   "version mismatch fails",
			info:   proto.NodeInfo{Version: "v1", Instance: instNew},
			record: &nodeDeployRecord{Target: "v2", PreviousInstance: "inst-old"},
			peer:   p2,
			want:   false,
		},
		{
			name:       "same previous instance rejected even on matching version",
			info:       proto.NodeInfo{Version: "v2", Instance: instOld, Protocol: nodeproto.Version, Capabilities: []string{nodeproto.NodeInstance}},
			record:     &nodeDeployRecord{Target: "v2", PreviousInstance: "inst-old"},
			commitPeer: p1,
			peer:       p2,
			preVersion: "v1",
			want:       false,
		},
		{
			name:       "new instance with matching target accepted",
			info:       proto.NodeInfo{Version: "v2", Instance: instNew, Protocol: nodeproto.Version, Capabilities: []string{nodeproto.NodeInstance}},
			record:     &nodeDeployRecord{Target: "v2", PreviousInstance: "inst-old"},
			commitPeer: p1,
			peer:       p2,
			preVersion: "v1",
			want:       true,
		},
		{
			name:       "missing instance when node announces node_instance_v1 rejected",
			info:       proto.NodeInfo{Version: "v2", Protocol: nodeproto.Version, Capabilities: []string{nodeproto.NodeInstance}},
			record:     &nodeDeployRecord{Target: "v2", PreviousInstance: "inst-old"},
			commitPeer: p1,
			peer:       p2,
			preVersion: "v1",
			want:       false,
		},
		{
			name:       "downgrade to pre-instance build with version change on new peer accepted",
			info:       proto.NodeInfo{Version: "v1"},
			record:     &nodeDeployRecord{Target: "v1", PreviousInstance: "inst-old"},
			commitPeer: p1,
			peer:       p2,
			preVersion: "v2",
			want:       true,
		},
		{
			name:       "downgrade without instance on same commitPeer rejected",
			info:       proto.NodeInfo{Version: "v1"},
			record:     &nodeDeployRecord{Target: "v1", PreviousInstance: "inst-old"},
			commitPeer: p1,
			peer:       p1,
			preVersion: "v2",
			want:       false,
		},
		{
			name:       "no previous instance and same version without instance rejected",
			info:       proto.NodeInfo{Version: "v1"},
			record:     &nodeDeployRecord{Target: "v1"},
			commitPeer: p1,
			peer:       p2,
			preVersion: "v1",
			want:       false,
		},
		{
			name:       "no previous instance and same version with valid new instance on new peer accepted",
			info:       proto.NodeInfo{Version: "v1", Instance: instNew},
			record:     &nodeDeployRecord{Target: "v1"},
			commitPeer: p1,
			peer:       p2,
			preVersion: "v1",
			want:       true,
		},
		{
			name:       "legacy upgrade without instance when version changed accepted",
			info:       proto.NodeInfo{Version: "v2"},
			record:     &nodeDeployRecord{Target: "v2"},
			commitPeer: p1,
			peer:       p2,
			preVersion: "v1",
			want:       true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := replacementProcessReady(tc.info, tc.record, tc.commitPeer, tc.peer, tc.preVersion); got != tc.want {
				t.Fatalf("replacementProcessReady = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLinkedDeployRejectsUnreplacedInstanceAndConfirmsReplacement(t *testing.T) {
	t.Run("same instance fails with not_confirmed", func(t *testing.T) {
		withShortDrainTimers(t, 120*time.Millisecond, 10*time.Millisecond, time.Second, time.Second)
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()
		m.mu.Lock()
		m.info.Protocol = nodeproto.Version
		m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
		m.info.Instance = &proto.NodeInstance{ID: "inst-old", PID: 42, StartedAt: time.Now()}
		m.mu.Unlock()

		// Simulate the version reporting new-build while the resident process instance never changed.
		record := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		err := m.performRPCDeployment(ctx, bin, &record)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.not_confirmed_why" {
			t.Fatalf("err = %v, want devices-deploy.not_confirmed_why", err)
		}
		var why *i18n.Message
		if whyErr, ok := msg.Args["why"].(error); !ok || !errors.As(whyErr, &why) || why.Key != "devices-deploy.not_confirmed_instance_unchanged" {
			t.Fatalf("why = %v, want devices-deploy.not_confirmed_instance_unchanged", msg.Args["why"])
		}
		if record.PreviousInstance != "inst-old" {
			t.Fatalf("PreviousInstance = %q, want inst-old", record.PreviousInstance)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 0 {
			t.Fatalf("confirms = %d, want 0 when process instance did not change", n.confirms)
		}
	})

	t.Run("new instance confirms", func(t *testing.T) {
		withShortDrainTimers(t, 2*time.Second, 10*time.Millisecond, time.Second, time.Second)
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()
		m.mu.Lock()
		m.info.Protocol = nodeproto.Version
		m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
		m.info.Instance = &proto.NodeInstance{ID: "inst-old", PID: 42, StartedAt: time.Now()}
		m.mu.Unlock()

		n.committed = make(chan struct{})
		done := make(chan error, 1)
		record := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		go func() { done <- m.performRPCDeployment(ctx, bin, &record) }()

		select {
		case <-n.committed:
		case <-ctx.Done():
			t.Fatalf("commit did not arrive: %v", ctx.Err())
		}
		// While Instance.ID is still inst-old, confirmation must stay pending even though Version already matches.
		if err := waitElapsed(ctx, 50*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			t.Fatalf("deployment finished early before process replacement: %v", err)
		default:
		}
		n.mu.Lock()
		if n.confirms != 0 {
			n.mu.Unlock()
			t.Fatalf("confirmed before instance changed: %d", n.confirms)
		}
		n.mu.Unlock()

		// Replacement process starts with a fresh Instance.ID.
		m.mu.Lock()
		m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 42, StartedAt: time.Now()}
		m.mu.Unlock()

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("expected confirmation after new instance, got %v", err)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for confirmation: %v", ctx.Err())
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 1 {
			t.Fatalf("confirms = %d, want 1", n.confirms)
		}
	})
}

func TestLinkedDeployFreshDeployDoesNotShortCircuitOnMatchingVersion(t *testing.T) {
	withShortDrainTimers(t, 120*time.Millisecond, 10*time.Millisecond, time.Second, time.Second)
	h, m, n, bin := linkedDeployFixture(t, kindLink)
	h.opts.Store = newMemStore()
	m.mu.Lock()
	m.info.Version = h.hubVersion() // already matches target string before deploy starts
	m.info.Protocol = nodeproto.Version
	m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
	m.info.Instance = &proto.NodeInstance{ID: "inst-old", PID: 77, StartedAt: time.Now()}
	m.mu.Unlock()
	// Fresh deploy must enter transfer/begin instead of short-circuiting via "already".
	// Even if commit runs, staying on inst-old must fail confirmation.
	n.stayOld = true

	run, err := m.startRPCDeploymentRun(nodePackage{Version: h.hubVersion(), path: bin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err = m.waitDeploy(ctx, run)
	var msg *i18n.Message
	if !errors.As(err, &msg) || msg.Key != "devices-deploy.not_confirmed_why" {
		t.Fatalf("waitDeploy err = %v, want devices-deploy.not_confirmed_why", err)
	}
	var why *i18n.Message
	if whyErr, ok := msg.Args["why"].(error); !ok || !errors.As(whyErr, &why) || why.Key != "devices-deploy.not_confirmed_instance_unchanged" {
		t.Fatalf("waitDeploy why = %v, want devices-deploy.not_confirmed_instance_unchanged", msg.Args["why"])
	}
	n.mu.Lock()
	begins, commits, confirms := n.begin, n.commits, n.confirms
	n.mu.Unlock()
	if begins != 1 || commits != 1 || confirms != 0 {
		t.Fatalf("begin=%d commits=%d confirms=%d, want 1, 1, 0", begins, commits, confirms)
	}
	var saved nodeDeployRecord
	found, serr := h.opts.Store.Setting(ctx, m.deployRecordKey(), &saved)
	if serr != nil || !found || saved.State != "failed" || saved.PreviousInstance != "inst-old" {
		t.Fatalf("saved = %+v found=%v err=%v", saved, found, serr)
	}
}

func TestLinkedDeployWaitDrainDoesNotConfirmSameInstance(t *testing.T) {
	withShortDrainTimers(t, 2*time.Second, 10*time.Millisecond, 400*time.Millisecond, 5*time.Second)
	h, m, n, bin := linkedDeployFixture(t, kindLink)
	h.opts.Store = newMemStore()
	makeDrainCapable(m)
	m.mu.Lock()
	m.info.Capabilities = append(m.info.Capabilities, nodeproto.NodeInstance)
	m.info.Instance = &proto.NodeInstance{ID: "inst-old", PID: 55, StartedAt: time.Now()}
	m.mu.Unlock()
	n.committed = make(chan struct{})

	run, err := m.startRPCDeploymentRun(nodePackage{Version: h.hubVersion(), path: bin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	outcome := make(chan error, 1)
	go func() { outcome <- m.waitDeploy(ctx, run) }()

	select {
	case <-n.committed:
	case <-ctx.Done():
		t.Fatalf("commit did not arrive: %v", ctx.Err())
	}
	// updatingNode set m.info.Version = "new-build", but Instance.ID is still inst-old:
	// waitNodeDrain must remain in draining and not confirm the unreplaced process.
	waitMachineFast(t, m, 2*time.Second, func(s proto.Machine) bool { return s.Deploying && s.DeployPhase == "draining" })
	if err := waitElapsed(ctx, 60*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if s := m.snapshot(); !s.Deploying || s.DeployPhase != "draining" {
		t.Fatalf("snapshot = %+v, want still draining while instance is unchanged", s)
	}
	n.mu.Lock()
	if n.confirms != 0 {
		n.mu.Unlock()
		t.Fatalf("confirmed same instance during drain: %d", n.confirms)
	}
	n.mu.Unlock()

	if err := n.peer.NotifyContext(ctx, nodeproto.EventRestarting, proto.NodeUpdateDraining{ID: "update-one", Target: "new-build"}); err != nil {
		t.Fatal(err)
	}
	waitMachineFast(t, m, 2*time.Second, func(s proto.Machine) bool { return s.DeployPhase == "confirming" })
	m.mu.Lock()
	m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 55, StartedAt: time.Now()}
	m.mu.Unlock()

	select {
	case err := <-outcome:
		if err != nil {
			t.Fatalf("deploy failed after replacement instance: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for deploy outcome: %v", ctx.Err())
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.confirms != 1 {
		t.Fatalf("confirms = %d, want 1", n.confirms)
	}
}

func TestLinkedDeployReconnectDoesNotConfirmOrClearUnreplacedInstance(t *testing.T) {
	t.Run("failed record persists while previous instance reconnects and clears on new instance", func(t *testing.T) {
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()
		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "failed",
			Error:            "previous attempt did not replace process",
			PreviousInstance: "inst-old",
		}
		if err := m.saveDeployRecord(t.Context(), record); err != nil {
			t.Fatal(err)
		}

		// Same unreplaced instance reconnects reporting target version: must NOT confirm or clear failure.
		m.mu.Lock()
		m.info.Version = h.hubVersion()
		m.info.Protocol = nodeproto.Version
		m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
		m.info.Instance = &proto.NodeInstance{ID: "inst-old", PID: 99, StartedAt: time.Now()}
		info := m.info
		peer := m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(t.Context(), peer, info)
		n.mu.Lock()
		confirms := n.confirms
		n.mu.Unlock()
		if confirms != 0 {
			t.Fatalf("confirms = %d on unreplaced instance, want 0", confirms)
		}
		var saved nodeDeployRecord
		if _, err := h.opts.Store.Setting(t.Context(), m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "failed" || saved.Error != record.Error {
			t.Fatalf("saved = %+v, want failed record preserved", saved)
		}
		if got := m.snapshot().DeployError; got != record.Error {
			t.Fatalf("DeployError = %q, want %q", got, record.Error)
		}

		// After the process is actually replaced (new Instance.ID), reconnect confirms and clears the failure.
		m.mu.Lock()
		m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 101, StartedAt: time.Now()}
		info = m.info
		m.mu.Unlock()
		m.nodeUpdateConnected(t.Context(), peer, info)
		n.mu.Lock()
		confirms = n.confirms
		n.mu.Unlock()
		if confirms != 1 {
			t.Fatalf("confirms = %d after new instance reconnected, want 1", confirms)
		}
		saved = nodeDeployRecord{}
		if _, err := h.opts.Store.Setting(t.Context(), m.deployRecordKey(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.State != "succeeded" || saved.Error != "" {
			t.Fatalf("saved = %+v, want succeeded with empty error", saved)
		}
		if got := m.snapshot().DeployError; got != "" {
			t.Fatalf("DeployError = %q, want empty", got)
		}
	})

	t.Run("queued confirming record does not confirm unreplaced instance", func(t *testing.T) {
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()
		h.cfg.AutoUpdateNodes = false
		record := nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "queued",
			Phase:            "confirming",
			PreviousInstance: "inst-old",
		}
		if err := m.saveDeployRecord(t.Context(), record); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		m.info.Version = h.hubVersion()
		m.info.Protocol = nodeproto.Version
		m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
		m.info.Instance = &proto.NodeInstance{ID: "inst-old", PID: 99, StartedAt: time.Now()}
		info := m.info
		peer := m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(t.Context(), peer, info)
		if m.snapshot().Deploying {
			t.Fatal("started confirmation worker for unreplaced instance")
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 0 {
			t.Fatalf("confirms = %d, want 0", n.confirms)
		}
	})
}

func TestLinkedDeploySlowLinkExceedingLegacyTotalDeadlineSucceeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		withTransferStepTimeout(t, 2*time.Minute)
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()

		// Craft a payload large enough to require > 20 chunks even if chunks grow to 256 KiB;
		// because each chunk takes 45s (well below the 2m step timeout), the adaptive sizer stays at 16 KiB
		// and total transfer duration comfortably exceeds the legacy 15-minute wall-clock timeout.
		payload := bytes.Repeat([]byte("slow-link-binary-chunk!"), (512<<10)/23+1)
		if err := os.WriteFile(bin, payload, 0o755); err != nil {
			t.Fatal(err)
		}
		n.expected = payload
		m.mu.Lock()
		m.info.Protocol = nodeproto.Version
		m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
		m.info.Instance = &proto.NodeInstance{ID: "inst-old", PID: 12, StartedAt: time.Now()}
		m.mu.Unlock()

		baseHandle := n.handle
		var chunkCount atomic.Int64
		n.peer.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.chunk" {
				chunkCount.Add(1)
				if err := waitElapsed(rctx, 45*time.Second); err != nil {
					return nil, err
				}
			}
			if method == "node.update.commit" {
				// Also verify commit retains its own full deployCommitWait budget after a long transfer.
				if err := waitElapsed(rctx, 61*time.Second); err != nil {
					return nil, err
				}
				n.hotCommit = func() {
					m.mu.Lock()
					m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 12, StartedAt: time.Now()}
					m.mu.Unlock()
				}
			}
			return baseHandle(rctx, method, params)
		}

		start := time.Now()
		record := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
		if err := m.performRPCDeployment(t.Context(), bin, &record); err != nil {
			t.Fatalf("slow active transfer failed: %v", err)
		}
		elapsed := time.Since(start)
		if elapsed <= 15*time.Minute {
			t.Fatalf("simulated transfer elapsed = %v, want > 15m to prove legacy deadline is gone", elapsed)
		}
		if chunkCount.Load() < 20 {
			t.Fatalf("chunks = %d, want >= 20", chunkCount.Load())
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 1 || n.aborts != 0 {
			t.Fatalf("confirms=%d aborts=%d, want 1 and 0", n.confirms, n.aborts)
		}
	})
}

func TestLinkedDeployStalledChunkFailsAtStepTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		withTransferStepTimeout(t, 2*time.Minute)
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()

		baseHandle := n.handle
		var calls atomic.Int32
		n.peer.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.chunk" && calls.Add(1) == 2 {
				// Stall indefinitely until the per-step transfer context expires.
				<-rctx.Done()
				return nil, rctx.Err()
			}
			return baseHandle(rctx, method, params)
		}

		start := time.Now()
		record := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
		err := m.performRPCDeployment(t.Context(), bin, &record)
		elapsed := time.Since(start)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.transfer_failed" || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want devices-deploy.transfer_failed wrapping context.DeadlineExceeded", err)
		}
		if elapsed < 2*time.Minute || elapsed >= 3*time.Minute {
			t.Fatalf("elapsed = %v, want ~2m step timeout", elapsed)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.aborts != 1 || n.confirms != 0 {
			t.Fatalf("aborts=%d confirms=%d, want 1 and 0", n.aborts, n.confirms)
		}
	})
}

func TestLinkedDeployCommitRespectsParentCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()
		ctx, cancel := context.WithCancel(t.Context())

		baseHandle := n.handle
		commitEntered := make(chan struct{})
		n.peer.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
			if method == "node.update.commit" {
				close(commitEntered)
				<-rctx.Done()
				return nil, rctx.Err()
			}
			return baseHandle(rctx, method, params)
		}

		go func() {
			<-commitEntered
			cancel()
		}()

		record := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
		_, err := m.transferAndCommitNodeUpdate(ctx, bin, &record, 60)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

func TestDeployScriptReloadsMacLaunchdWithSymlinkAndMultiplePIDs(t *testing.T) {
	pythonPath, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 required for SIGHUP target helper")
	}

	home := t.TempDir()
	realDir := filepath.Join(home, "real-bin")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(home, "link-bin")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	realBin := filepath.Join(realDir, "personad")
	linkBin := filepath.Join(linkDir, "personad")
	if err := os.WriteFile(realBin, []byte("\x7fELF old\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Spawn a real child process that records SIGHUP and exits cleanly.
	hupMarker := filepath.Join(home, "got-hup")
	child := exec.Command(pythonPath, "-c",
		`import os, signal, sys
def on_hup(_s, _f):
    with open(sys.argv[1], "w") as f:
        f.write("HUP\n")
    os._exit(0)
signal.signal(signal.SIGHUP, on_hup)
print("ready", flush=True)
signal.pause()
`, hupMarker)
	childOut, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.Process != nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	line, err := bufio.NewReader(childOut).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("child ready = %q, err = %v", line, err)
	}
	targetPID := child.Process.Pid

	// Build a minimal PATH with POSIX utilities (deliberately omitting systemctl) plus a stub launchctl
	// that returns a symlinked program path and multiple pid lines like macOS `launchctl print`.
	toolDir := t.TempDir()
	for _, tool := range []string{"sh", "mkdir", "dirname", "readlink", "gzip", "chmod", "rm", "head", "ln", "cp", "mv", "id", "sed", "cat"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("missing required tool %s: %v", tool, err)
		}
		if err := os.Symlink(p, filepath.Join(toolDir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	launchctlStub := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "print" ] && [ "$2" = "gui/$(id -u)/com.persona.node" ]; then
cat <<'EOF'
gui/501/com.persona.node = {
	active count = 1
	path = /Users/example/Library/LaunchAgents/com.persona.node.plist
	state = running
	program = %s
	pid = %d
	endpoints = {
		"com.persona.helper" = {
			pid = 999999
		}
	}
}
EOF
exit 0
fi
exit 1
`, linkBin, targetPID)
	if err := os.WriteFile(filepath.Join(toolDir, "launchctl"), []byte(launchctlStub), 0o755); err != nil {
		t.Fatal(err)
	}

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte("#!/bin/sh\necho new-version\n"))
	_ = zw.Close()

	cmd := exec.Command(filepath.Join(toolDir, "sh"), "-c", deployScript(linkBin, false))
	cmd.Env = []string{"HOME=" + home, "PATH=" + toolDir}
	cmd.Stdin = &gz
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("deployScript failed: %v: %s", err, out)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("child did not exit cleanly after SIGHUP: %v", err)
	}
	got, err := os.ReadFile(hupMarker)
	if err != nil || strings.TrimSpace(string(got)) != "HUP" {
		t.Fatalf("hupMarker = %q, err = %v; launchctl SIGHUP was not delivered to PID %d", got, err, targetPID)
	}
}

func newTestPeer(t *testing.T) *rpc.Peer {
	t.Helper()
	a, b := net.Pipe()
	p := rpc.New("test", a)
	t.Cleanup(func() {
		p.Close(nil)
		_ = a.Close()
		_ = b.Close()
	})
	return p
}

func TestWaitDeployedFromRequiresReplacementProcess(t *testing.T) {
	baseTime := time.Now().Add(-time.Minute)

	newTestMachine := func(t *testing.T, info proto.NodeInfo, peer *rpc.Peer) *Machine {
		t.Helper()
		h := newTestDevices(t)
		m := newMachine(h, MachineConfig{ID: "mac-ssh", Name: "Mac", Kind: "ssh"})
		m.online = true
		m.peer = peer
		m.connectedAt = baseTime
		m.info = info
		return m
	}

	t.Run("same pre-deploy peer rejected even on matching version", func(t *testing.T) {
		withDeployTimers(t, 60*time.Millisecond, 10*time.Millisecond, time.Second, time.Millisecond)
		oldPeer := newTestPeer(t)
		m := newTestMachine(t, proto.NodeInfo{
			Version:      "v2",
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old", PID: 10, StartedAt: baseTime},
		}, oldPeer)
		err := m.waitDeployedFrom(t.Context(), "v2", m.deployBaseline())
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.not_restarted" {
			t.Fatalf("err = %v, want devices-deploy.not_restarted", err)
		}
	})

	t.Run("reconnected new peer with same instance rejected as not_restarted", func(t *testing.T) {
		withDeployTimers(t, 60*time.Millisecond, 10*time.Millisecond, time.Second, time.Millisecond)
		oldPeer, newPeer := newTestPeer(t), newTestPeer(t)
		m := newTestMachine(t, proto.NodeInfo{
			Version:      "v2",
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old", PID: 10, StartedAt: baseTime},
		}, oldPeer)
		base := m.deployBaseline()
		m.mu.Lock()
		m.peer = newPeer
		m.connectedAt = time.Now()
		m.mu.Unlock()
		err := m.waitDeployedFrom(t.Context(), "v2", base)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.not_restarted" {
			t.Fatalf("err = %v, want devices-deploy.not_restarted", err)
		}
	})

	t.Run("dev version does not bypass exact target check", func(t *testing.T) {
		withDeployTimers(t, 60*time.Millisecond, 10*time.Millisecond, time.Second, time.Millisecond)
		oldPeer, newPeer := newTestPeer(t), newTestPeer(t)
		m := newTestMachine(t, proto.NodeInfo{
			Version:  "v1",
			Instance: &proto.NodeInstance{ID: "inst-old", PID: 10, StartedAt: baseTime},
		}, oldPeer)
		base := m.deployBaseline()
		m.mu.Lock()
		m.peer = newPeer
		m.connectedAt = time.Now()
		m.info.Version = "dev"
		m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 11, StartedAt: time.Now()}
		m.mu.Unlock()
		err := m.waitDeployedFrom(t.Context(), "v2", base)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.still_old" {
			t.Fatalf("err = %v, want devices-deploy.still_old", err)
		}
	})

	t.Run("legacy node without instance on unchanged version rejected as not_restarted", func(t *testing.T) {
		withDeployTimers(t, 60*time.Millisecond, 10*time.Millisecond, time.Second, time.Millisecond)
		oldPeer, newPeer := newTestPeer(t), newTestPeer(t)
		m := newTestMachine(t, proto.NodeInfo{Version: "v1"}, oldPeer)
		base := m.deployBaseline()
		m.mu.Lock()
		m.peer = newPeer
		m.connectedAt = time.Now()
		m.mu.Unlock()
		err := m.waitDeployedFrom(t.Context(), "v1", base)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.not_restarted" {
			t.Fatalf("err = %v, want devices-deploy.not_restarted", err)
		}
	})

	t.Run("new peer with new instance and exact target version succeeds", func(t *testing.T) {
		withDeployTimers(t, 200*time.Millisecond, 10*time.Millisecond, time.Second, time.Millisecond)
		oldPeer, newPeer := newTestPeer(t), newTestPeer(t)
		m := newTestMachine(t, proto.NodeInfo{
			Version:      "v1",
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old", PID: 10, StartedAt: baseTime},
		}, oldPeer)
		base := m.deployBaseline()
		m.mu.Lock()
		m.peer = newPeer
		m.connectedAt = time.Now()
		m.info.Version = "v2"
		m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 10, StartedAt: time.Now()}
		m.mu.Unlock()
		if err := m.waitDeployedFrom(t.Context(), "v2", base); err != nil {
			t.Fatalf("waitDeployedFrom err = %v, want nil", err)
		}
	})

	t.Run("downgrade to pre-instance build with version change succeeds", func(t *testing.T) {
		withDeployTimers(t, 200*time.Millisecond, 10*time.Millisecond, time.Second, time.Millisecond)
		oldPeer, newPeer := newTestPeer(t), newTestPeer(t)
		m := newTestMachine(t, proto.NodeInfo{
			Version:      "v2",
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old", PID: 10, StartedAt: baseTime},
		}, oldPeer)
		base := m.deployBaseline()
		m.mu.Lock()
		m.peer = newPeer
		m.connectedAt = time.Now()
		m.info = proto.NodeInfo{Version: "v1"}
		m.mu.Unlock()
		if err := m.waitDeployedFrom(t.Context(), "v1", base); err != nil {
			t.Fatalf("downgrade waitDeployedFrom err = %v, want nil", err)
		}
	})
}

func TestIdleContextAndProgressConn(t *testing.T) {
	t.Run("touch extends deadline past idle and stall expires with DeadlineExceeded", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, touch, stop := newIdleContext(t.Context(), 100*time.Millisecond)
			defer stop()
			for range 5 {
				if err := waitElapsed(t.Context(), 60*time.Millisecond); err != nil {
					t.Fatal(err)
				}
				if ctx.Err() != nil {
					t.Fatalf("expired while active: %v", ctx.Err())
				}
				touch()
			}
			if err := waitElapsed(t.Context(), 120*time.Millisecond); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Fatalf("ctx.Err() = %v, want context.DeadlineExceeded", ctx.Err())
			}
		})
	})

	t.Run("parent cancel preserves context.Canceled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			parent, cancel := context.WithCancel(t.Context())
			ctx, _, stop := newIdleContext(parent, time.Minute)
			defer stop()
			cancel()
			if !errors.Is(ctx.Err(), context.Canceled) {
				t.Fatalf("ctx.Err() = %v, want context.Canceled", ctx.Err())
			}
		})
	})

	t.Run("progressConn keeps idle context alive across slow writes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()

			ctx, touch, stop := newIdleContext(t.Context(), 100*time.Millisecond)
			defer stop()
			pc := progressConn{Conn: a, onProgress: touch}

			const chunks = 6
			payload := bytes.Repeat([]byte("x"), chunks*activityChunk)
			readDone := make(chan error, 1)
			go func() {
				buf := make([]byte, activityChunk)
				for remaining := len(payload); remaining > 0; {
					if err := waitElapsed(ctx, 50*time.Millisecond); err != nil {
						readDone <- err
						return
					}
					n, err := b.Read(buf[:min(len(buf), remaining)])
					remaining -= n
					if err != nil {
						readDone <- err
						return
					}
				}
				readDone <- nil
			}()

			if _, err := pc.Write(payload); err != nil {
				t.Fatalf("slow progressConn write failed: %v", err)
			}
			if err := <-readDone; err != nil {
				t.Fatalf("reader err: %v", err)
			}
			if ctx.Err() != nil {
				t.Fatalf("ctx expired despite active progress: %v", ctx.Err())
			}
		})
	})
}

func TestDeploySSHUploadProgressBoundedByInactivity(t *testing.T) {
	pythonPath, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 required for paced fake ssh stdin reader")
	}

	// Incompressible payload much larger than the OS pipe buffer (~64 KiB) so gzipPipe backpressures onto stdin reads
	// while the final pipe-buffer drain stays well below the inactivity timeout.
	raw := make([]byte, 640<<10)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}

	t.Run("slow steady upload exceeding idle timeout succeeds", func(t *testing.T) {
		const idle = time.Second
		withDeployTimers(t, 200*time.Millisecond, 10*time.Millisecond, idle, time.Millisecond)
		dir := t.TempDir()
		bin := filepath.Join(dir, "personad")
		if err := os.WriteFile(bin, raw, 0o755); err != nil {
			t.Fatal(err)
		}
		// Fake ssh reads 16 KiB every 40ms (~1.6s total > 1s idle limit), leaving room for runner scheduling delays.
		sshScript := fmt.Sprintf(`#!%s
import sys, time
while True:
    chunk = sys.stdin.buffer.read(16384)
    if not chunk:
        break
    time.sleep(0.040)
`, pythonPath)
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(sshScript), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

		h := newTestDevices(t)
		m := newMachine(h, MachineConfig{ID: "ssh-slow", Name: "SSH Slow", Kind: "ssh"})
		oldPeer, newPeer := newTestPeer(t), newTestPeer(t)
		m.online = true
		m.peer = oldPeer
		m.connectedAt = time.Now().Add(-time.Minute)
		m.info = proto.NodeInfo{
			Version:      "v1",
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old", PID: 10, StartedAt: time.Now().Add(-time.Minute)},
		}

		// Simulate the new process reconnecting right after ssh finishes.
		go func() {
			for {
				select {
				case <-t.Context().Done():
					return
				case <-m.kick:
					m.mu.Lock()
					m.peer = newPeer
					m.connectedAt = time.Now()
					m.info.Version = "v2"
					m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 10, StartedAt: time.Now()}
					m.mu.Unlock()
					return
				}
			}
		}()

		started := time.Now()
		if err := m.deploy(t.Context(), bin, "v2"); err != nil {
			t.Fatalf("slow SSH upload failed: %v", err)
		}
		if elapsed := time.Since(started); elapsed <= idle {
			t.Fatalf("paced deploy took %v, want more than its %v idle limit", elapsed, idle)
		}
	})

	t.Run("stalled SSH upload fails with DeadlineExceeded", func(t *testing.T) {
		withDeployTimers(t, 200*time.Millisecond, 10*time.Millisecond, 120*time.Millisecond, time.Millisecond)
		dir := t.TempDir()
		bin := filepath.Join(dir, "personad")
		if err := os.WriteFile(bin, raw, 0o755); err != nil {
			t.Fatal(err)
		}
		// Fake ssh stops reading stdin so upload stalls past deployTransferIdle.
		sshScript := fmt.Sprintf(`#!%s
import signal
signal.pause()
`, pythonPath)
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(sshScript), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

		h := newTestDevices(t)
		m := newMachine(h, MachineConfig{ID: "ssh-stall", Name: "SSH Stall", Kind: "ssh"})
		err := m.deploy(t.Context(), bin, "v2")
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.install_failed" || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want devices-deploy.install_failed wrapping context.DeadlineExceeded", err)
		}
	})
}

func TestIdleHTTPClientSlowStreamSucceedsAndStallFails(t *testing.T) {
	t.Run("slow streamed download exceeding idle limit succeeds", func(t *testing.T) {
		const (
			chunks = 6
			step   = 45 * time.Millisecond
			idle   = 150 * time.Millisecond
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			flusher := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			flusher.Flush()
			for i := range chunks {
				if err := waitElapsed(r.Context(), step); err != nil {
					return
				}
				_, _ = fmt.Fprintf(w, "chunk-%d\n", i)
				flusher.Flush()
			}
		}))
		defer srv.Close()

		client := idleHTTPClient(&http.Client{Timeout: 50 * time.Millisecond}, idle)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("Do failed: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("ReadAll failed on active slow stream: %v", err)
		}
		if lines := strings.Count(string(body), "\n"); lines != chunks {
			t.Fatalf("got %d lines (%q), want %d", lines, body, chunks)
		}
	})

	t.Run("stalled response headers fail with DeadlineExceeded", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer func() {
			close(release)
			srv.Close()
		}()

		client := idleHTTPClient(&http.Client{}, 80*time.Millisecond)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
	})

	t.Run("stalled mid-body read fails with DeadlineExceeded", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			flusher := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("first-part"))
			flusher.Flush()
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer func() {
			close(release)
			srv.Close()
		}()

		client := idleHTTPClient(&http.Client{}, 80*time.Millisecond)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("Do failed before body stall: %v", err)
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ReadAll err = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestDownloadPackageUsesInactivityTimeout(t *testing.T) {
	withPackageDownloadIdle(t, 120*time.Millisecond)
	// Verify downloadPackage configures an idleHTTPClient rather than a fixed packageDownload wall-clock timeout
	// by serving a slow gzipped stream whose total transfer exceeds packageDownloadIdle while each chunk advances.
	var payload bytes.Buffer
	zw := gzip.NewWriter(&payload)
	content := bytes.Repeat([]byte("not-a-go-binary-for-mismatch-check"), 128)
	_, _ = zw.Write(content)
	_ = zw.Close()
	gzBytes := payload.Bytes()
	gzSum := sha256.Sum256(gzBytes)
	binSum := sha256.Sum256(content)

	var served atomic.Bool
	var wg sync.WaitGroup
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wg.Add(1)
		defer wg.Done()
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Length", strconv.Itoa(len(gzBytes)))
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		// Drip 5 chunks spaced 45ms apart (~225ms total > 120ms packageDownloadIdle).
		stepSize := max(len(gzBytes)/5, 1)
		for off := 0; off < len(gzBytes); off += stepSize {
			if err := waitElapsed(r.Context(), 45*time.Millisecond); err != nil {
				return
			}
			end := min(off+stepSize, len(gzBytes))
			_, _ = w.Write(gzBytes[off:end])
			flusher.Flush()
		}
		served.Store(true)
	}))
	defer func() {
		srv.Close()
		wg.Wait()
	}()

	d, _, _ := packageDevices(t, "v2", srv.URL)
	pkg := nodePackage{
		Version: "v2",
		Program: nodeproto.ProgramPersonad,
		goos:    "linux",
		arch:    "amd64",
		base:    srv.URL,
		dir:     "v2",
	}
	pkg.file.Name = "personad-linux-amd64.gz"
	pkg.file.Size = int64(len(gzBytes))
	pkg.file.SHA256 = hex.EncodeToString(gzSum[:])
	pkg.file.BinarySHA256 = hex.EncodeToString(binSum[:])

	cacheDir := filepath.Join(identity.NodePackageCacheDir(), "v2")
	err := d.downloadPackage(t.Context(), pkg, filepath.Join(cacheDir, "personad-linux-amd64"), filepath.Join(cacheDir, "entry.json"))
	// The client can read the last byte before the handler marks the stream served: Close waits for the handler to
	// return, so served then says whether every chunk went out (a download cut short ends the handler without it).
	srv.Close()
	// The download itself must finish (failing only later at Go build-info validation, never with DeadlineExceeded).
	if !served.Load() {
		t.Fatalf("download did not finish slow stream: err = %v", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow active package download hit DeadlineExceeded: %v", err)
	}
}
