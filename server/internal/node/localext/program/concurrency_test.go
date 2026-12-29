package program

import (
	"context"
	"io"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestStartConcurrentAcquireAndRenewNoRace exercises the two reads that used to happen outside h.mu:
// the connection-bound Builtins snapshot in run and the old spec copy on version replacement. Concurrent
// Acquire rebinds the builtins/notify/caller and renew mutates LeaseSeconds while a replacement start
// copies the previous spec.
func TestStartConcurrentAcquireAndRenewNoRace(t *testing.T) {
	h, _ := testHost(t)
	dataDir := filepath.Dir(h.dir)
	for _, version := range []string{"1.0.0", "1.1.0"} {
		prog, pkg := testPackage(t, version)
		if err := put(t, h, prog, pkg); err != nil {
			t.Fatal(err)
		}
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	// A replacement start holds lifecycle but not h.mu across its unlocked window; renew ignores lifecycle.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			h.renew(proto.PluginNodeRenew{IDs: []proto.PluginNodeExtensionID{"notes"}, LeaseSeconds: 60})
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			// A fresh connection rebinds the whole Builtins implementation under h.mu.
			Acquire(dataDir, t.Logf, rpc.New("test", io.Discard), testBuiltins{})
		}
	}()

	ctx := context.Background()
	versions := []string{"1.0.0", "1.1.0"}
	for i := range 8 {
		version := versions[i%2]
		st, err := h.start(ctx, startParams(version, "rpc"))
		if err != nil {
			t.Fatalf("start %s: %v", version, err)
		}
		if st.State != "running" {
			t.Fatalf("start %s state %+v", version, st)
		}
	}
	close(stop)
	wg.Wait()
	t.Cleanup(func() { h.stop("notes") })
}
