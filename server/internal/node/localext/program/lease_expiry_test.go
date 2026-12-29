package program

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestLeaseExpiryWithoutNotifyCannotRevive is the internal half of the root end-to-end lease test: no event
// channel, a zero deadline, expiry, a late renewal that must not revive, and calls rejected as not running.
func TestLeaseExpiryWithoutNotifyCannotRevive(t *testing.T) {
	h, _ := testHost(t)
	h.mu.Lock()
	h.notify = nil // a node without a connected hub has no notification channel
	h.mu.Unlock()

	prog, pkg := testPackage(t, "1.0.0")
	if err := put(t, h, prog, pkg); err != nil {
		t.Fatal(err)
	}
	params := startParams("1.0.0", "rpc")
	st, err := h.start(context.Background(), params)
	if err != nil || st.State != "running" {
		t.Fatalf("start: %+v %v", st, err)
	}
	h.mu.Lock()
	first := h.running["notes"].proc
	h.mu.Unlock()

	renewed := startParams("1.0.0", "rpc")
	renewed.LeaseSeconds = 60
	if _, err := h.start(context.Background(), renewed); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	sameProcess := h.running["notes"].proc == first
	h.running["notes"].leaseUntil = time.Time{}
	h.mu.Unlock()
	if !sameProcess {
		t.Fatal("the same start renewed without restarting the process")
	}

	h.expireLeases() // reaps the due run; with notify nil it only stops the process
	renew := proto.PluginNodeRenew{IDs: []proto.PluginNodeExtensionID{"notes"}, LeaseSeconds: 1800}
	h.renew(renew)
	if got := h.status().Programs; len(got) != 1 || got[0].State != StateLeaseExpired {
		t.Fatalf("status after a late renew: %+v", got)
	}

	_, err = h.call(context.Background(), proto.PluginNodeCall{ID: "notes", Method: "demo.echo"})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != CodeNotRunning {
		t.Fatalf("call after expiry: %v, want %s", err, CodeNotRunning)
	}

	// Only a fresh start recovers the run; the renewal above did not.
	if st, err := h.start(context.Background(), renewed); err != nil || st.State != "running" {
		t.Fatalf("fresh start: %+v %v", st, err)
	}
	if _, err := h.syncRequest(proto.PluginNodeSync{Installed: []string{"notes"}}); err != nil {
		t.Fatal(err)
	}
	h.renew(renew)
	if got := h.status().Programs; len(got) != 0 {
		t.Fatalf("late renew after withdrawal: %+v", got)
	}
}
