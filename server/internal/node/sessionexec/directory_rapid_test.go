package sessionexec

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Property checks for Queue:
//   - operations on one key are strictly serialized (never two holders), while
//     different keys never block each other;
//   - TryTake reports exactly the acquisition state and a released key can be
//     taken again;
//   - Directory.Begin never leaks the input / order / writes placeholders when
//     the ready hook or the admission check fails.

// TestRapidQueueTryTakeLifecycle is a sequential reference model of TryTake:
// the model records which drawn keys are currently held and every TryTake and
// release must agree with it.
func TestRapidQueueTryTakeLifecycle(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var q Queue
		keys := []string{"a", "b", "c"}
		held := map[string]func(){}

		for i := 0; i < rapid.IntRange(1, 120).Draw(t, "steps"); i++ {
			key := rapid.SampledFrom(keys).Draw(t, "key")
			switch rapid.IntRange(0, 2).Draw(t, "op") {
			case 0: // TryTake
				rel, ok := q.TryTake(key)
				if _, isHeld := held[key]; isHeld {
					if ok {
						t.Fatalf("TryTake(%s) succeeded while already held", key)
					}
					if rel != nil {
						t.Fatalf("TryTake(%s) returned a non-nil release while busy", key)
					}
				} else {
					if !ok || rel == nil {
						t.Fatalf("TryTake(%s) ok=%v releaseNil=%v on a free key", key, ok, rel == nil)
					}
					held[key] = rel
				}
			case 1: // release a held key, or probe a free one
				rel, isHeld := held[key]
				if isHeld {
					rel()
					delete(held, key)
				}
				rel2, ok := q.TryTake(key)
				if !ok || rel2 == nil {
					t.Fatalf("key %s not reacquirable after release", key)
				}
				rel2()
				if _, stillHeld := held[key]; stillHeld {
					t.Fatal("model and queue diverged on release")
				}
			default: // Take then release through the blocking API
				if _, isHeld := held[key]; isHeld {
					// The key is busy: a non-blocking TryTake must fail, and the
					// model keeps its existing holder.
					if rel, ok := q.TryTake(key); ok {
						rel()
						t.Fatalf("TryTake acquired held key %s", key)
					}
					continue
				}
				release := q.Take(key)
				if release == nil {
					t.Fatalf("Take(%s) returned nil release", key)
				}
				held[key] = release
				release()
				delete(held, key)
			}
		}
	})
}

// TestRapidQueueSameKeySerializesAndKeysAreIndependent runs a bounded
// concurrent workload and asserts per-key mutual exclusion plus cross-key
// parallel progress.
func TestRapidQueueSameKeySerializesAndKeysAreIndependent(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var q Queue
		const keys = 4
		perKey := rapid.IntRange(2, 10).Draw(t, "perKey")

		var wg sync.WaitGroup
		active := make([]int32, keys)
		maxActive := make([]int32, keys)
		firstEntered := make([]atomic.Bool, keys)
		var violations atomic.Int32
		start := make(chan struct{})
		entered := make(chan struct{}, keys)
		hold := make(chan struct{})

		for k := 0; k < keys; k++ {
			key := string(rune('a' + k))
			for i := 0; i < perKey; i++ {
				wg.Add(1)
				go func(k int, key string) {
					defer wg.Done()
					<-start
					release := q.Take(key)
					cur := atomic.AddInt32(&active[k], 1)
					for {
						old := atomic.LoadInt32(&maxActive[k])
						if cur <= old || atomic.CompareAndSwapInt32(&maxActive[k], old, cur) {
							break
						}
					}
					if cur > 1 {
						violations.Add(1)
					}
					if firstEntered[k].CompareAndSwap(false, true) {
						entered <- struct{}{}
						<-hold
					}
					atomic.AddInt32(&active[k], -1)
					release()
				}(k, key)
			}
		}
		close(start)

		// Wait until every key has an active occupant concurrently, proving
		// cross-key independence while same-key waiters remain blocked.
		deadline := time.After(10 * time.Second)
		for seen := 0; seen < keys; seen++ {
			select {
			case <-entered:
			case <-deadline:
				close(hold)
				t.Fatal("different keys did not make parallel progress")
			}
		}
		close(hold)

		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-deadline:
			t.Fatal("queue workload deadlocked")
		}
		if violations.Load() != 0 {
			t.Fatal("same-key operations overlapped")
		}
		for k := 0; k < keys; k++ {
			if atomic.LoadInt32(&maxActive[k]) != 1 {
				t.Fatalf("key %d max concurrency=%d want 1", k, maxActive[k])
			}
		}

		// Key isolation: holding one key must not block TryTake on another.
		holdA, ok := q.TryTake("isolation-a")
		if !ok {
			t.Fatal("TryTake isolation-a failed on a fresh queue")
		}
		holdB, ok := q.TryTake("isolation-b")
		if !ok {
			t.Fatal("TryTake isolation-b blocked on held isolation-a")
		}
		holdB()
		// The same key is busy while held and free after release.
		if _, ok := q.TryTake("isolation-a"); ok {
			t.Fatal("TryTake succeeded on the held key")
		}
		holdA()
		if rel, ok := q.TryTake("isolation-a"); !ok {
			t.Fatal("key not reacquirable after release")
		} else {
			rel()
		}
	})
}

// TestRapidBeginFailureReleasesAllPlaceholders draws the failure point
// (ready hook vs admission check vs stale connection) and proves no input,
// order or writes reservation survives, so a later Begin can proceed.
func TestRapidBeginFailureReleasesAllPlaceholders(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		for attempt := 0; attempt < rapid.IntRange(1, 12).Draw(t, "attempts"); attempt++ {
			var d Directory
			id := rapid.SampledFrom([]string{"s", "other"}).Draw(t, "id")
			failure := rapid.IntRange(0, 2).Draw(t, "failure")

			// Publish a route fence so an epoch admission can go stale.
			route := proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "pane"}
			d.Routes().Advance(id, route, "p:5")

			var adm Admission
			var ready func() error
			switch failure {
			case 0: // ready hook fails.
				adm = Admission{routes: d.Routes(), session: id, route: route, epoch: "p:5"}
				ready = func() error { return errors.New("startup failed") }
			case 1: // admission epoch is behind the fence.
				adm = Admission{routes: d.Routes(), session: id, route: route, epoch: "p:2"}
				ready = nil
			case 2: // connection generation was replaced.
				old := d.Connect(context.Background())
				d.Connect(context.Background())
				adm = Admission{connection: old, routes: d.Routes(), session: id}
				ready = nil
			}

			release, err := d.Begin(context.Background(), id, adm, ready)
			if err == nil {
				if release != nil {
					release()
				}
				t.Fatalf("attempt %d failure=%d: Begin unexpectedly succeeded", attempt, failure)
			}
			if release != nil {
				t.Fatal("Begin returned a release alongside an error")
			}

			if pending := d.Input().Pending(id); pending != 0 {
				t.Fatalf("input placeholder leaked: pending=%d", pending)
			}
			if ch := d.order.tailOf(id); ch != nil {
				t.Fatal("order tail placeholder leaked after failed Begin")
			}
			if ch := d.writes.tailOf(id); ch != nil {
				t.Fatal("writes tail placeholder leaked after failed Begin")
			}

			// The same session must be usable again immediately.
			okAdm := Admission{routes: d.Routes(), session: id, route: route, epoch: "p:6"}
			finish, err := d.Begin(context.Background(), id, okAdm, nil)
			if err != nil {
				t.Fatalf("recovery Begin after failure=%d: %v", failure, err)
			}
			if d.Input().Pending(id) != 1 {
				t.Fatal("successful Begin did not register the input arrival")
			}
			finish()
			if d.Input().Pending(id) != 0 {
				t.Fatal("successful Begin release did not clear input")
			}
			if ch := d.order.tailOf(id); ch != nil {
				t.Fatal("order tail leaked after successful Begin")
			}
			if ch := d.writes.tailOf(id); ch != nil {
				t.Fatal("writes tail leaked after successful Begin")
			}
		}
	})
}
