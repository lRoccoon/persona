package cardbook

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidPauseResumeFreezesRemaining drives random pause/resume cycles and
// checks the decision budget is frozen during pause and cumulative paused time
// is conserved.
func TestRapidPauseResumeFreezesRemaining(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Unix(1_700_000_000, 0).UTC()
		window := time.Duration(rapid.Int64Range(1, 120).Draw(t, "windowSec")) * time.Second
		a := &Prepared{decisionDeadline: base.Add(window), remaining: window}
		now := base
		var pausedTotal time.Duration
		cycles := rapid.IntRange(1, 6).Draw(t, "cycles")

		for i := 0; i < cycles; i++ {
			activeAdvance := time.Duration(rapid.Int64Range(0, int64(window/time.Second)+10).Draw(t, "activeAdvanceSec")) * time.Second
			now = now.Add(activeAdvance)
			budget := time.Duration(rapid.Int64Range(1, 300).Draw(t, "budgetSec")) * time.Second

			deadline, ok := a.pauseLocked(time.Time{}, now, budget)
			if !ok {
				t.Fatalf("cycle %d: pause must succeed on an active card", i)
			}
			wantRemaining := max(0, a.decisionDeadline.Sub(now))
			if a.remaining != wantRemaining || a.remaining < 0 {
				t.Fatalf("cycle %d: remaining = %v, want %v", i, a.remaining, wantRemaining)
			}
			if !a.paused {
				t.Fatalf("cycle %d: card must be paused", i)
			}
			wantBudgetDeadline := now.Add(budget - pausedTotal).UTC()
			if !deadline.Equal(wantBudgetDeadline) {
				t.Fatalf("cycle %d: budget deadline %v, want %v", i, deadline, wantBudgetDeadline)
			}

			// A second pause while paused is rejected and changes nothing.
			remBefore, totalBefore, startedBefore := a.remaining, a.pausedTotal, a.pauseStarted
			if _, ok := a.pauseLocked(time.Time{}, now.Add(time.Second), budget); ok {
				t.Fatalf("cycle %d: re-entrant pause must fail", i)
			}
			if a.remaining != remBefore || a.pausedTotal != totalBefore || !a.pauseStarted.Equal(startedBefore) {
				t.Fatalf("cycle %d: rejected pause mutated state", i)
			}

			pauseDur := time.Duration(rapid.Int64Range(0, 60).Draw(t, "pauseDurSec")) * time.Second
			resumeNow := now.Add(pauseDur)
			dl, resumed := a.resumeLocked(resumeNow, func(uint64) {})
			if !resumed {
				t.Fatalf("cycle %d: resume must succeed for a quiescent card", i)
			}
			pausedTotal += pauseDur
			if a.pausedTotal != pausedTotal {
				t.Fatalf("cycle %d: paused total = %v, want %v", i, a.pausedTotal, pausedTotal)
			}
			if a.paused {
				t.Fatalf("cycle %d: card must be active after resume", i)
			}
			wantDeadline := resumeNow.Add(wantRemaining).UTC()
			if !dl.Equal(wantDeadline) || !a.decisionDeadline.Equal(wantDeadline) {
				t.Fatalf("cycle %d: resume deadline %v/%v, want %v", i, dl, a.decisionDeadline, wantDeadline)
			}
			a.stopTimersLocked()
			now = resumeNow
		}
	})
}

// TestRapidDetachedWaitElapsedPredicate is the prepare→waiting transition gate:
// the retained window is elapsed only for a non-persistent, non-paused waiting
// card whose deadline is set and at or before now.
func TestRapidDetachedWaitElapsedPredicate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Unix(1_700_000_000, 0).UTC()
		deadlineSet := rapid.Bool().Draw(t, "deadlineSet")
		offsetSec := rapid.Int64Range(-120, 120).Draw(t, "deadlineOffsetSec")
		a := &Prepared{
			waiting: rapid.Bool().Draw(t, "waiting"),
			paused:  rapid.Bool().Draw(t, "paused"),
		}
		if deadlineSet {
			a.decisionDeadline = now.Add(time.Duration(offsetSec) * time.Second)
		}
		persistent := rapid.Bool().Draw(t, "persistent")

		got := a.detachedWaitElapsedLocked(persistent, now)
		want := a.waiting && !a.paused && !persistent && deadlineSet && !a.decisionDeadline.After(now)
		if got != want {
			t.Fatalf("DetachedWaitElapsedLocked=%v want %v (waiting=%v paused=%v persistent=%v deadlineSet=%v offset=%d)",
				got, want, a.waiting, a.paused, persistent, deadlineSet, offsetSec)
		}
		// A nil card is never elapsed.
		var nilCard *Prepared
		if nilCard.detachedWaitElapsedLocked(persistent, now) {
			t.Fatal("nil prepared card must not be elapsed")
		}
	})
}

func TestPauseResumeClockRollbackPreservesBudget(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()
	budget := 10 * time.Minute
	a := &Prepared{decisionDeadline: base.Add(time.Hour), remaining: time.Hour}

	if _, ok := a.pauseLocked(time.Time{}, base, budget); !ok {
		t.Fatal("PauseLocked failed")
	}
	// Simulate wall clock stepping backwards by 5 minutes before resume.
	rollbackNow := base.Add(-5 * time.Minute)
	if _, ok := a.resumeLocked(rollbackNow, func(uint64) {}); !ok {
		t.Fatal("ResumeLocked failed")
	}
	a.stopTimersLocked()
	if a.pausedTotal < 0 {
		t.Fatalf("PausedTotal became negative after clock rollback: %v", a.pausedTotal)
	}
	nextDeadline, ok := a.pauseLocked(time.Time{}, rollbackNow.Add(time.Second), budget)
	if !ok {
		t.Fatal("second PauseLocked failed")
	}
	if maxAllowed := rollbackNow.Add(time.Second + budget); nextDeadline.After(maxAllowed) {
		t.Fatalf("clock rollback inflated pause budget deadline to %v (> %v)", nextDeadline, maxAllowed)
	}
}

// TestRapidPauseResumeClockBounds verifies that pause/resume under arbitrary
// forward and backward wall-clock jumps keeps PausedTotal monotonic non-negative
// and never inflates the cumulative pause budget.
func TestRapidPauseResumeClockBounds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Unix(1_700_000_000, 0).UTC()
		window := time.Duration(rapid.Int64Range(1, 300).Draw(t, "windowSec")) * time.Second
		budget := time.Duration(rapid.Int64Range(1, 600).Draw(t, "budgetSec")) * time.Second
		a := &Prepared{decisionDeadline: base.Add(window), remaining: window}
		now := base
		prevPausedTotal := time.Duration(0)

		cycles := rapid.IntRange(1, 8).Draw(t, "cycles")
		for i := 0; i < cycles; i++ {
			stepBefore := time.Duration(rapid.Int64Range(-120, 120).Draw(t, "stepBeforeSec")) * time.Second
			now = now.Add(stepBefore)
			deadline, ok := a.pauseLocked(time.Time{}, now, budget)
			if !ok {
				t.Fatalf("cycle %d: expected PauseLocked to succeed", i)
			}
			if a.remaining < 0 {
				t.Fatalf("cycle %d: negative remaining %v", i, a.remaining)
			}
			if deadline.After(now.Add(budget)) {
				t.Fatalf("cycle %d: pause deadline %v exceeded now+budget %v", i, deadline, now.Add(budget))
			}

			// Allow negative deltas to model NTP/wall-clock rollback during pause.
			pauseDelta := time.Duration(rapid.Int64Range(-300, 300).Draw(t, "pauseDeltaSec")) * time.Second
			resumeNow := now.Add(pauseDelta)
			if _, ok := a.resumeLocked(resumeNow, func(uint64) {}); !ok {
				t.Fatalf("cycle %d: expected ResumeLocked to succeed", i)
			}
			a.stopTimersLocked()
			if a.pausedTotal < 0 || a.pausedTotal < prevPausedTotal {
				t.Fatalf("cycle %d: PausedTotal regressed from %v to %v (delta=%v)", i, prevPausedTotal, a.pausedTotal, pauseDelta)
			}
			prevPausedTotal = a.pausedTotal
			now = resumeNow
		}
	})
}
