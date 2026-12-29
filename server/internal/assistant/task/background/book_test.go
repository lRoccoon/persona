package background

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// reviewer is a registered reviewer whose health and starts a test controls.
type reviewer struct {
	mu     sync.Mutex
	id     string
	sick   bool
	starts atomic.Int32
}

func (r *reviewer) set(id string, sick bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.id, r.sick = id, sick
}

func (r *reviewer) snapshot() (string, func() bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, healthy := r.id, r.id != "" && !r.sick
	return id, func() bool { return healthy }
}

func TestConcurrentStartsShareOneFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, r, release := &Book{}, &reviewer{}, make(chan struct{})
		start := func(string) (string, error) {
			r.starts.Add(1)
			<-release
			r.set("bg", false)
			return "bg", nil
		}
		cancelled, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() {
			if id, err := b.ResolveReviewer(cancelled, time.Minute, r.snapshot, start); id != "" || !errors.Is(err, context.Canceled) {
				t.Errorf("cancelled caller got %q, %v", id, err)
			}
		})
		for range 32 {
			wg.Go(func() {
				if id, err := b.ResolveReviewer(t.Context(), time.Minute, r.snapshot, start); id != "bg" || err != nil {
					t.Errorf("caller got %q, %v", id, err)
				}
			})
		}
		synctest.Wait()
		cancel() // one caller gives up; the start the others wait for goes on
		synctest.Wait()
		close(release)
		wg.Wait()
		if n := r.starts.Load(); n != 1 {
			t.Fatalf("%d starts, want 1", n)
		}
	})
}

func TestStartCooldownFollowsOnlyAFailure(t *testing.T) {
	b, r := &Book{}, &reviewer{}
	var fail error
	resolve := func(cooldown time.Duration) (string, error) {
		return b.ResolveReviewer(t.Context(), cooldown, r.snapshot, func(string) (string, error) {
			r.starts.Add(1)
			return "bg", fail
		})
	}
	want := func(when string, starts int32) {
		t.Helper()
		if n := r.starts.Load(); n != starts {
			t.Fatalf("%s: %d starts, want %d", when, n, starts)
		}
	}
	_, _ = resolve(time.Hour)
	fail = errors.New("no computer")
	if _, err := resolve(time.Hour); !errors.Is(err, fail) {
		t.Fatalf("the failure was not reported: %v", err)
	}
	want("right after a success", 2)
	if id, err := resolve(time.Hour); id != "" || err != nil {
		t.Fatalf("in the cooldown: %q, %v", id, err)
	}
	want("in the cooldown", 2)
	_, _ = resolve(time.Nanosecond) // over by now
	want("after the cooldown", 3)
}

// A caller whose settings read predates another start's registration must read again, not start a second reviewer.
func TestStartFinishedSinceTheSettingsReadIsNotRepeated(t *testing.T) {
	b, r := &Book{}, &reviewer{id: "old", sick: true}
	start := func(string) (string, error) {
		r.starts.Add(1)
		r.set("new", false)
		return "new", nil
	}
	var once sync.Once
	stale := func() (string, func() bool) {
		id, probe := r.snapshot()
		return id, func() bool {
			healthy := probe()
			once.Do(func() { // another caller's start begins and finishes during this probe
				if id, err := b.ResolveReviewer(t.Context(), time.Minute, r.snapshot, start); id != "new" || err != nil {
					t.Errorf("the other caller got %q, %v", id, err)
				}
			})
			return healthy
		}
	}
	if id, err := b.ResolveReviewer(t.Context(), time.Minute, stale, start); id != "new" || err != nil {
		t.Fatalf("the stale caller got %q, %v", id, err)
	}
	if n := r.starts.Load(); n != 1 {
		t.Fatalf("%d starts, want 1", n)
	}
}

// While a check decides whether the reviewer can go on, and may retire it, no start is admitted.
func TestNoStartIsAdmittedDuringAReviewerCheck(t *testing.T) {
	b, r := &Book{}, &reviewer{}
	resolved := make(chan struct{})
	b.CheckReviewer(func() (string, string) {
		go func() {
			defer close(resolved)
			_, _ = b.ResolveReviewer(t.Context(), time.Minute, r.snapshot, func(string) (string, error) {
				r.starts.Add(1)
				return "bg", nil
			})
		}()
		select {
		case <-resolved:
			t.Error("a start was admitted during the check")
		case <-time.After(20 * time.Millisecond):
		}
		b.MarkRetired("old")
		return "", "old"
	})
	<-resolved
	if got := b.RetiredIDs(); len(got) != 1 || got[0] != "old" || r.starts.Load() != 1 {
		t.Fatalf("retired %v, %d starts", got, r.starts.Load())
	}
}

func TestBackoffGrowsAndCaps(t *testing.T) {
	prev := time.Duration(0)
	for trips := 1; trips <= 8; trips++ {
		d := backoff(trips)
		if d < prev || d > BreakerMax {
			t.Fatalf("backoff %d = %v after %v, cap %v", trips, d, prev, BreakerMax)
		}
		prev = d
	}
}
