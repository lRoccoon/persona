package pluginlease

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type leaseNoticeHost struct {
	lifecycle sync.Mutex
	mu        sync.Mutex
	running   map[string]int
	expired   map[int]bool
	events    []string
}

func newLeaseNoticeHost() *leaseNoticeHost {
	return &leaseNoticeHost{running: map[string]int{}, expired: map[int]bool{}}
}

func (h *leaseNoticeHost) enqueue(event string, run int) {
	h.mu.Lock()
	h.events = append(h.events, fmt.Sprintf("%s:%d", event, run))
	h.mu.Unlock()
}

// register replaces id's run under the lifecycle lock, as start does, and enqueues its running state.
func (h *leaseNoticeHost) register(id string, run int, expired bool) {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	h.mu.Lock()
	h.running[id] = run
	h.expired[run] = expired
	h.mu.Unlock()
	h.enqueue("running", run)
}

// expire marks id's registered run expired, as expireLeases does under the registry lock.
func (h *leaseNoticeHost) expire(id string) {
	h.mu.Lock()
	if run := h.running[id]; run != 0 {
		h.expired[run] = true
	}
	h.mu.Unlock()
}

func (h *leaseNoticeHost) notice(id string, run int) bool {
	return Notice(&h.lifecycle, func() (func(string, any), bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return func(event string, params any) {
			state, _ := params.(string)
			h.enqueue(event+":"+state, run)
		}, Current(h.running[id], run, h.expired[run])
	}, "plugin.node.state", "lease_expired")
}

func (h *leaseNoticeHost) snapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.events)
}

func waitLeaseNotice(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("lease notice goroutine did not finish")
	}
}

func TestPluginLeaseNoticeReplacedRunIsSilent(t *testing.T) {
	h := newLeaseNoticeHost()
	h.register("notes", 1, false)
	h.expire("notes")
	h.register("notes", 2, false)
	if h.notice("notes", 1) {
		t.Fatal("a replaced run enqueued its lease-expired notice")
	}
	if got, want := h.snapshot(), []string{"running:1", "running:2"}; !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestPluginLeaseNoticeUnreplacedRunStillExpires(t *testing.T) {
	h := newLeaseNoticeHost()
	h.register("notes", 1, false)
	h.expire("notes")
	if !h.notice("notes", 1) {
		t.Fatal("the current expired run did not enqueue its notice")
	}
	if got, want := h.snapshot(), []string{"running:1", "plugin.node.state:lease_expired:1"}; !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestPluginLeaseNoticeGoroutineCompletionOrders(t *testing.T) {
	t.Run("expiry before replacement", func(t *testing.T) {
		h := newLeaseNoticeHost()
		h.register("notes", 1, false)
		h.expire("notes")
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.notice("notes", 1)
		}()
		waitLeaseNotice(t, done)
		h.register("notes", 2, false)
		if got, want := h.snapshot(), []string{"running:1", "plugin.node.state:lease_expired:1", "running:2"}; !slices.Equal(got, want) {
			t.Fatalf("events = %v, want %v", got, want)
		}
	})
	t.Run("replacement before expiry", func(t *testing.T) {
		h := newLeaseNoticeHost()
		h.register("notes", 1, false)
		h.expire("notes")
		h.lifecycle.Lock()
		started := make(chan struct{})
		done := make(chan struct{})
		go func() {
			close(started)
			defer close(done)
			h.notice("notes", 1)
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("lease notice goroutine did not start")
		}
		h.mu.Lock()
		h.running["notes"] = 2
		h.expired[2] = false
		h.mu.Unlock()
		h.enqueue("running", 2)
		h.lifecycle.Unlock()
		waitLeaseNotice(t, done)
		if got, want := h.snapshot(), []string{"running:1", "running:2"}; !slices.Equal(got, want) {
			t.Fatalf("events = %v, want %v", got, want)
		}
	})
}

func TestRapidPluginLeaseNoticeModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		current, target := rapid.IntRange(-2, 4).Draw(rt, "current"), rapid.IntRange(-2, 4).Draw(rt, "target")
		expired := rapid.Bool().Draw(rt, "expired")
		if got, want := Current(current, target, expired), current == target && expired; got != want {
			rt.Fatalf("current predicate = %v, want %v", got, want)
		}
		h := newLeaseNoticeHost()
		var want []string
		runs := 0
		ops := rapid.SliceOfN(rapid.IntRange(0, 2), 1, 40).Draw(rt, "ops")
		flags := rapid.SliceOfN(rapid.Bool(), len(ops), len(ops)).Draw(rt, "flags")
		targets := rapid.SliceOfN(rapid.IntRange(0, 40), len(ops), len(ops)).Draw(rt, "targets")
		for i, op := range ops {
			switch op {
			case 0:
				runs++
				h.register("notes", runs, flags[i])
				want = append(want, fmt.Sprintf("running:%d", runs))
			case 1:
				h.expire("notes")
			case 2:
				target := targets[i]
				if target > 0 && target <= runs {
					h.mu.Lock()
					cur, wasExpired := h.running["notes"], h.expired[target]
					h.mu.Unlock()
					got := h.notice("notes", target)
					wantNotice := target == cur && wasExpired
					if got != wantNotice {
						rt.Fatalf("notice for %d = %v, want %v (current %d, expired %v)", target, got, wantNotice, cur, wasExpired)
					}
					if got {
						want = append(want, fmt.Sprintf("plugin.node.state:lease_expired:%d", target))
					}
				}
			}
			if got := h.snapshot(); !slices.Equal(got, want) {
				rt.Fatalf("events = %v, want %v", got, want)
			}
		}
	})
}
