package program

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoundaryBeforeAtAndAfterPluginLeaseDeadline(t *testing.T) {
	base := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	until := leaseDeadline(60, base)
	for _, tc := range []struct {
		name string
		now  time.Time
		want bool
	}{
		{"before", until.Add(-time.Nanosecond), true},
		{"exact", until, false},
		{"after", until.Add(time.Second), false},
		{"missing deadline", base, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deadline := until
			if tc.name == "missing deadline" {
				deadline = time.Time{}
			}
			if got := leaseAlive(false, false, deadline, tc.now); got != tc.want {
				t.Fatalf("Alive at %s = %v, want %v", tc.now, got, tc.want)
			}
		})
	}
}

func TestLateRenewCannotRevive(t *testing.T) {
	base := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	until := leaseDeadline(60, base)
	expired := false
	if next, ok := leaseRenew(&expired, false, until, 60, until.Add(-time.Second)); !ok || !next.Equal(until.Add(59*time.Second)) {
		t.Fatalf("early renewal: %s %v", next, ok)
	}
	expired = false
	if _, ok := leaseRenew(&expired, false, until, 60, until); ok || !expired {
		t.Fatal("a renewal at the exact deadline revived the run")
	}
	if next, ok := leaseRenew(&expired, false, until, 60, until.Add(time.Hour)); ok || !next.IsZero() {
		t.Fatal("a later renewal revived an expired run")
	}
}

func TestAlwaysDoesNotPluginLeaseExpire(t *testing.T) {
	base := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	expired := false
	if leaseExpire(&expired, true, base, base.Add(48*time.Hour)) || expired {
		t.Fatal("an always-on lease expired")
	}
	if _, ok := leaseRenew(&expired, true, base, 60, base.Add(48*time.Hour)); !ok || expired {
		t.Fatal("an always-on renewal was refused")
	}
}

func TestOnlyFirstObserverOwnsStop(t *testing.T) {
	base := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	until := leaseDeadline(60, base)
	now := until.Add(time.Second)
	var mu sync.Mutex
	expired := false
	var stops atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu.Lock()
			owned := leaseExpire(&expired, false, until, now)
			mu.Unlock()
			if owned {
				stops.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := stops.Load(); got != 1 {
		t.Fatalf("stop owners = %d, want exactly one", got)
	}
}

func TestRestartGetsANewGeneration(t *testing.T) {
	base := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	oldUntil := leaseDeadline(60, base)
	oldExpired := false
	if !leaseExpire(&oldExpired, false, oldUntil, oldUntil) {
		t.Fatal("the old generation did not expire at its deadline")
	}
	restartedAt := oldUntil.Add(time.Second)
	newUntil := leaseDeadline(60, restartedAt)
	newExpired := false
	if !leaseAlive(newExpired, false, newUntil, restartedAt) || leaseExpire(&newExpired, false, newUntil, restartedAt) {
		t.Fatal("a fresh start did not get a live deadline")
	}
	if _, ok := leaseRenew(&oldExpired, false, oldUntil, 60, restartedAt); ok {
		t.Fatal("the old generation was renewed after restart")
	}
}
