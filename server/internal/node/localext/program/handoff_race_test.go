package program

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// handoffPackage builds testPackage under the imessage id; the start names id and command, so only the program id changes.
func handoffPackage(t *testing.T, version string) (proto.PluginNodeProgram, []byte) {
	t.Helper()
	prog, pkg := testPackage(t, version)
	prog.ID = imessagewire.ID
	return prog, pkg
}

// handoffStart is startParams for the imessage id running the fake connector mode.
func handoffStart(version, mode string) proto.PluginNodeStart {
	s := startParams(version, mode)
	s.ID = imessagewire.ID
	s.Name = "Messages"
	return s
}

// TestPluginHandoffCallHandoffLockedExpiry races callHandoff readers with the locked expiry writer under -race.
func TestPluginHandoffCallHandoffLockedExpiry(t *testing.T) {
	h, events := testHost(t)
	t.Cleanup(func() { h.stop(imessagewire.ID) })
	prog, pkg := handoffPackage(t, "1.0.0")
	if err := put(t, h, prog, pkg); err != nil {
		t.Fatal(err)
	}
	st, err := h.start(context.Background(), handoffStart("1.0.0", "imessage"))
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "running" {
		t.Fatalf("imessage package start: %+v", st)
	}
	waitWithin(t, 30*time.Second, "the hand-off package's ready event", func() bool {
		return strings.Contains(events(), `plugin.node.event {"id":"imessage","event":"imessage.ready"`)
	})

	const readers = 8
	const expiryRounds = 1000
	stop := make(chan struct{})
	rctx, rcancel := context.WithCancel(context.Background())
	defer rcancel()
	// Install the clock before any reader goroutine starts; only the atomic switch changes afterwards.
	future := time.Now().Add(2 * time.Hour)
	var ahead atomic.Bool
	h.now = func() time.Time {
		if ahead.Load() {
			return future
		}
		return time.Now()
	}
	var readerWG sync.WaitGroup
	for range readers {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				// Errors are expected while the lease expires and the package is stopped; the race is the target.
				_, _, _ = h.CallHandoff(rctx, proto.PluginNodeCall{ID: proto.PluginNodeExtensionID(imessagewire.ID), Method: "connector.list"})
			}
		}()
	}

	expirerDone := make(chan struct{})
	go func() {
		defer close(expirerDone)
		// A clock two hours ahead makes the run due on every expireLeases pass; the flag is re-armed under h.mu so
		// the production writer performs the locked expired=true write repeatedly against the readers.
		ahead.Store(true)
		for range expiryRounds {
			h.mu.Lock()
			if r := h.running[imessagewire.ID]; r != nil {
				r.expired = false
			}
			h.mu.Unlock()
			h.expireLeases()
		}
		ahead.Store(false)
		close(stop)
	}()
	<-expirerDone
	rcancel()
	readerWG.Wait()
}
