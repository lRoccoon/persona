package background

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

type testHost struct{}

func (testHost) TaskFact(string) (TaskFact, bool) {
	return NewTaskFact(false, true, "", 0, time.Time{}), true
}
func (testHost) Logf(string, ...any) {}

func clockAt(at time.Time) func() time.Time { return func() time.Time { return at } }

func TestAuthBreakerTripFallbackSuppressAndRecover(t *testing.T) {
	now := time.Unix(200, 0)
	b := &Book{}
	b.Denied(clockAt(now), "task_review", "s1", testHost{})

	d := b.DecideWake(now, "bg", "todo-1", "sig", "main", false, testHost{})
	if fb := d.Fallback(); fb == nil || d.To() != "main" || fb.Tool() != "task_review" {
		t.Fatalf("first open decision should fall back to main: %+v", d)
	}
	d2 := b.DecideWake(now, "bg", "todo-1", "sig", "main", false, testHost{})
	if fb := d2.Fallback(); fb != nil || d2.To() != "" {
		t.Fatalf("second decision while alerted must suppress: %+v", d2)
	}
	// Progress resets the auth breaker and the signal passes through unchanged.
	b.Progress(b.RoundRef(), "task_review", "todo-1")
	d3 := b.DecideWake(now, "bg", "todo-1", "sig", "main", false, testHost{})
	if fb := d3.Fallback(); fb != nil || d3.To() != "bg" {
		t.Fatalf("after recovery the signal must pass: %+v", d3)
	}
}

func TestAllStoppedBreakerTripsAfterNoOpsAndRecovers(t *testing.T) {
	now := time.Unix(300, 0)
	b := &Book{}
	snap := map[string]Snapshot{"t1": NewSnapshot("k1", false, "", 0, time.Time{})}
	for i := 0; i < NoOpMax; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		b.DeliverRound(at, snap, testHost{})
		b.TurnEnded(at, testHost{})
	}
	d := b.DecideWake(now.Add(time.Second), "bg", "t1", SignalAllStopped, "main", false, testHost{})
	if fb := d.Fallback(); fb == nil || d.To() != "main" || fb.Kind() != prompts.BreakerAllStopped {
		t.Fatalf("all-stopped breaker should fall back once: %+v", d)
	}
	b.Progress(b.RoundRef(), "task_review", "t1")
	if d := b.DecideWake(now.Add(time.Second), "bg", "t1", SignalAllStopped, "main", false, testHost{}); d.Fallback() != nil {
		t.Fatalf("progress must clear the all-stopped breaker: %+v", d)
	}
}

// A tool can outlive its round: the receipt then answers nothing, also while no newer round is open (#48547).
func TestReceiptOfAnEndedRoundChangesNothing(t *testing.T) {
	now := time.Unix(400, 0)
	b := &Book{}
	b.DeliverRound(now, map[string]Snapshot{"t1": NewSnapshot("k1", false, "", 0, time.Time{})}, testHost{})
	ref := b.RoundRef()
	b.TurnEnded(now, testHost{})
	for _, tool := range []string{"supervision_finish", "task_review"} {
		b.Progress(ref, tool, "t1")
		if st := b.rounds.breaker.byTodo["t1"]; st == nil || st.noOps != 1 {
			t.Fatalf("a late %s cleared the ended round's no-op count: %+v", tool, st)
		}
	}
}

// Finishing with no round open is not progress on one, so the authorization backoff stays (#48547).
func TestFinishOutsideARoundKeepsTheAuthBackoff(t *testing.T) {
	now := time.Unix(500, 0)
	b := &Book{}
	b.Denied(clockAt(now), "task_review", "s1", testHost{})
	b.Progress(b.RoundRef(), "supervision_finish", "")
	if br := &b.rounds.breaker; br.authTrips != 1 || br.authUntil.IsZero() || br.lastDeniedTool != "task_review" {
		t.Fatalf("an idle finish cleared the authorization backoff: trips %d until %v tool %q", br.authTrips, br.authUntil, br.lastDeniedTool)
	}
}

// An independent review waits out the backoff: it never falls back to the main conversation, and the one fallback stays
// available to other work (#48845). The all_stopped backoff of its task holds only its all_stopped signal.
func TestAnIndependentReviewWaitsOutTheBackoff(t *testing.T) {
	now := time.Unix(600, 0)
	b := &Book{}
	for range NoOpMax {
		b.DeliverRound(now, map[string]Snapshot{"t1": NewSnapshot("k1", false, "", 0, time.Time{})}, testHost{})
		b.TurnEnded(now, testHost{})
	}
	wake := func(at time.Time, kind string, independent bool) WakeDecision {
		return b.DecideWake(at, "bg", "t1", kind, "main", independent, testHost{})
	}
	held := func(at time.Time, kind string, until time.Time) {
		t.Helper()
		if d := wake(at, kind, true); d.To() != "" || d.Fallback() != nil || !d.HeldUntil().Equal(until) {
			t.Fatalf("%s at %v: %+v, want held until %v", kind, at, d, until)
		}
	}
	stopped := now.Add(BreakerBase)
	held(now, SignalAllStopped, stopped)
	if d := wake(now, "review", true); d.To() != "bg" || !d.HeldUntil().IsZero() {
		t.Fatalf("the task's stop backoff held its review: %+v", d)
	}
	b.Denied(clockAt(now.Add(time.Minute)), "task_review", "s1", testHost{})
	denied := now.Add(time.Minute + BreakerBase)
	held(now.Add(time.Minute), "review", denied)
	held(now.Add(time.Minute), SignalAllStopped, denied)
	if d := wake(now.Add(time.Minute), "review", false); d.To() != "main" || d.Fallback() == nil {
		t.Fatalf("a held review spent the fallback: %+v", d)
	}
	if d := wake(denied, "review", true); d.To() != "bg" || !d.HeldUntil().IsZero() {
		t.Fatalf("still held after the backoff: %+v", d)
	}
}

// A denial can wait for the lock past the end of the backoff it was raised in. The time is read once the lock is held, so
// it backs off again instead of passing for a repeat inside the old window.
func TestADenialIsTimedUnderTheLock(t *testing.T) {
	now := time.Unix(700, 0)
	b := &Book{}
	b.Denied(clockAt(now), "task_review", "s1", testHost{})
	ended := b.rounds.breaker.authUntil
	reads := 0
	b.Denied(func() time.Time {
		reads++
		if b.rounds.mu.TryLock() {
			b.rounds.mu.Unlock()
			t.Error("the time was read before the lock was held")
		}
		return ended
	}, "agent_send", "s1", testHost{})
	if br := &b.rounds.breaker; reads != 1 || br.authTrips != 2 || !br.authUntil.Equal(ended.Add(backoff(2))) || br.lastDeniedTool != "agent_send" {
		t.Fatalf("after the window: %d clock reads, %d trips, until %v, tool %q", reads, br.authTrips, br.authUntil, br.lastDeniedTool)
	}
}
