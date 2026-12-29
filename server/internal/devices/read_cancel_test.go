package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestReadCallCancelPropagatesToNodeAndRejectsWrites verifies that devices.read_call cancels
// the remote node handler immediately when the manager caller cancels, and refuses mutating
// node methods (#18578).
func TestReadCallCancelPropagatesToNodeAndRejectsWrites(t *testing.T) {
	d := newTestDevices(t)
	m := newMachine(d, MachineConfig{ID: "box-rc", Name: "BoxRC", Kind: "ssh"})

	hubConn, nodeConn := net.Pipe()
	defer hubConn.Close()
	defer nodeConn.Close()

	mgrPeer := rpc.New("hub", hubConn)
	nodePeer := rpc.New("node", nodeConn)
	mgrPeer.Cancels = map[string]bool{}
	for _, rm := range devicewire.ReadCallMethods() {
		mgrPeer.Cancels[rm] = true
	}

	started := make(chan struct{})
	nodeCancelled := make(chan struct{})
	nodePeer.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "git.status" {
			return map[string]any{}, nil
		}
		close(started)
		<-ctx.Done()
		close(nodeCancelled)
		return nil, ctx.Err()
	}

	serveCtx, cancelServe := context.WithCancel(context.Background())
	defer cancelServe()
	go mgrPeer.Serve(serveCtx, hubConn)
	go nodePeer.Serve(serveCtx, nodeConn)

	m.mu.Lock()
	m.peer = mgrPeer
	m.online = true
	m.mu.Unlock()
	m.firstOnce.Do(func() { close(m.first) })
	d.mu.Lock()
	d.byID[m.cfg.ID] = m
	d.mu.Unlock()

	// 1. Mutating methods must be rejected by devices.read_call.
	writeParams, _ := json.Marshal(devicewire.NodeCall{MachineID: "box-rc", Method: "session.send", Params: json.RawMessage(`{}`)})
	if _, handled, err := d.Request(context.Background(), devicewire.MethodReadCall, writeParams); !handled || err == nil {
		t.Fatalf("expected devices.read_call to reject session.send, got handled=%v err=%v", handled, err)
	}

	// 2. Read-only method cancellation must reach the node immediately.
	callCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	readParams, _ := json.Marshal(devicewire.NodeCall{MachineID: "box-rc", Method: "git.status", Params: json.RawMessage(`{}`)})
	go func() {
		_, _, err := d.Request(callCtx, devicewire.MethodReadCall, readParams)
		done <- err
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("node did not receive git.status")
	}

	cancel()

	select {
	case <-nodeCancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("node git.status handler was not cancelled after client cancel")
	}

	select {
	case err := <-done:
		if err == nil || (!errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "context canceled")) {
			t.Fatalf("Request returned %v, want context canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("devices.read_call did not return after cancel")
	}
}

func TestLauncherCheckCancelKeepsOrdinaryRouting(t *testing.T) {
	const method = "launchers.check"
	if devicewire.BusMethod(method).Name != devicewire.MethodCall || devicewire.IsReadCallMethod(method) {
		t.Fatal("a launcher check can make a model request and must use the ordinary call route")
	}
	for _, tc := range []struct {
		name      string
		timeoutMS int64
	}{{"cancel", 0}, {"deadline", 500}} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDevices(t)
			n := &testNode{fileStarted: make(chan struct{}), fileCancelled: make(chan struct{})}
			connectedMachine(t, d, "box", n)
			params, _ := json.Marshal(devicewire.NodeCall{MachineID: "box", Method: method, TimeoutMS: tc.timeoutMS, Params: json.RawMessage(`{"name":"fixture"}`)})
			if _, handled, err := d.Request(t.Context(), devicewire.MethodReadCall, params); !handled || err == nil {
				t.Fatal("devices.read_call admitted a launcher check")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, _, err := d.Request(ctx, devicewire.MethodCall, params)
				done <- err
			}()
			select {
			case <-n.fileStarted:
			case err := <-done:
				t.Fatalf("check ended before reaching the node: %v", err)
			case <-time.After(3 * time.Second):
				t.Fatal("node did not receive the check")
			}
			if tc.timeoutMS == 0 {
				cancel()
			}
			select {
			case <-n.fileCancelled:
			case <-time.After(3 * time.Second):
				t.Fatal("node did not observe cancellation")
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("cancelled check succeeded")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("manager did not stop waiting")
			}
		})
	}
}
