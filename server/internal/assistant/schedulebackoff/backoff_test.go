package schedulebackoff_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDelay(t *testing.T) {
	cases := []struct {
		n    int
		want time.Duration
	}{
		{1, 5 * time.Minute},
		{2, 10 * time.Minute},
		{3, 20 * time.Minute},
		{4, 40 * time.Minute},
		{5, time.Hour},
		{6, time.Hour},
		{100, time.Hour},
		{0, 5 * time.Minute}, // a zero count behaves as the first failure
	}
	for _, c := range cases {
		if got := schedulebackoff.Delay(c.n); got != c.want {
			t.Errorf("Delay(%d) = %v, want %v", c.n, got, c.want)
		}
	}
}

func TestIsCode(t *testing.T) {
	for _, code := range []string{
		proto.TurnErrorModelRoute,
		proto.TurnErrorAuthFailed,
		proto.TurnErrorNotLoggedIn,
		proto.TurnErrorModelFallbackUnavailable,
	} {
		if !schedulebackoff.IsCode(code) {
			t.Errorf("IsCode(%q) = false, want true", code)
		}
	}
	for _, code := range []string{
		proto.TurnErrorRateLimited,
		proto.TurnErrorUpstreamUnavailable,
		proto.TurnErrorUsageLimit,
		proto.TurnErrorImagesTooLarge,
		proto.TurnErrorContextTooLong,
		proto.TurnErrorRuntimeStepDesync,
		"",
		"some_other_error",
	} {
		if schedulebackoff.IsCode(code) {
			t.Errorf("IsCode(%q) = true, want false", code)
		}
	}
}

func TestCodePrecedence(t *testing.T) {
	if got := schedulebackoff.Code(proto.TurnErrorAuthFailed, proto.TurnErrorModelRoute); got != proto.TurnErrorAuthFailed {
		t.Fatalf("session code precedence = %q", got)
	}
	if got := schedulebackoff.Code("", proto.TurnErrorModelRoute); got != proto.TurnErrorModelRoute {
		t.Fatalf("text fallback = %q", got)
	}
	if got := schedulebackoff.Code(proto.TurnErrorRateLimited, proto.TurnErrorRateLimited); got != "" {
		t.Fatalf("transient codes must not arm: %q", got)
	}
	// Regression (ma-review P2): a node-resolved transient upstream_unavailable on a 503 whose text also
	// classifies as model_route (#13372) must stay transient so runRecovery and the fixed replay still run.
	if got := schedulebackoff.Code(proto.TurnErrorUpstreamUnavailable, proto.TurnErrorModelRoute); got != "" {
		t.Fatalf("transient session code must not be overridden by text model_route: %q", got)
	}
	if got := schedulebackoff.Code(proto.TurnErrorUpstreamUnavailable, ""); got != "" {
		t.Fatalf("upstream_unavailable alone must not arm backoff: %q", got)
	}
	if got := schedulebackoff.Code(proto.TurnErrorRuntimeStepDesync, proto.TurnErrorModelRoute); got != "" {
		t.Fatalf("non-deterministic session code must be authoritative: %q", got)
	}
	// A deterministic session code wins even if the text classifier says something else.
	if got := schedulebackoff.Code(proto.TurnErrorNotLoggedIn, proto.TurnErrorUpstreamUnavailable); got != proto.TurnErrorNotLoggedIn {
		t.Fatalf("deterministic session code should win: %q", got)
	}
}

func TestAdvanceAndReset(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	var fails int
	var until time.Time

	if code := schedulebackoff.Advance(&fails, &until, "failed", proto.TurnErrorModelRoute, now); code != proto.TurnErrorModelRoute {
		t.Fatalf("first Advance code = %q", code)
	}
	if fails != 1 || !until.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("first advance state fails=%d until=%v", fails, until)
	}
	if code := schedulebackoff.Advance(&fails, &until, "failed", proto.TurnErrorAuthFailed, now.Add(time.Minute)); code != proto.TurnErrorAuthFailed {
		t.Fatalf("second Advance code = %q", code)
	}
	if fails != 2 || !until.Equal(now.Add(time.Minute).Add(10*time.Minute)) {
		t.Fatalf("second advance state fails=%d until=%v", fails, until)
	}

	// Non-failed and non-deterministic outcomes do not move the state.
	beforeFails, beforeUntil := fails, until
	if code := schedulebackoff.Advance(&fails, &until, "ok", proto.TurnErrorModelRoute, now); code != "" || fails != beforeFails || !until.Equal(beforeUntil) {
		t.Fatalf("ok outcome advanced state: code=%q fails=%d until=%v", code, fails, until)
	}
	if code := schedulebackoff.Advance(&fails, &until, "failed", proto.TurnErrorRateLimited, now); code != "" || fails != beforeFails || !until.Equal(beforeUntil) {
		t.Fatalf("transient outcome advanced state: code=%q fails=%d until=%v", code, fails, until)
	}

	schedulebackoff.Reset(&fails, &until)
	if fails != 0 || !until.IsZero() {
		t.Fatalf("Reset left fails=%d until=%v", fails, until)
	}
}

func TestApply(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	var fails int
	until := now.Add(30 * time.Minute)
	fails = 3
	// A terminal success resets the counters.
	if code := schedulebackoff.Apply(&fails, &until, schedulebackoff.StatusOK, "", now); code != "" || fails != 0 || !until.IsZero() {
		t.Fatalf("Apply ok did not reset: code=%q fails=%d until=%v", code, fails, until)
	}
	// A failed deterministic outcome arms; a skipped/transient outcome leaves state.
	if code := schedulebackoff.Apply(&fails, &until, schedulebackoff.StatusFailed, proto.TurnErrorModelRoute, now); code != proto.TurnErrorModelRoute || fails != 1 {
		t.Fatalf("Apply failed deterministic: code=%q fails=%d", code, fails)
	}
	before := until
	if code := schedulebackoff.Apply(&fails, &until, "skipped", "", now); code != "" || !until.Equal(before) || fails != 1 {
		t.Fatalf("Apply skipped changed state: code=%q fails=%d until=%v", code, fails, until)
	}
}

func TestActive(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	if schedulebackoff.Active(time.Time{}, now) {
		t.Error("zero deadline must not be active")
	}
	if !schedulebackoff.Active(now.Add(time.Minute), now) {
		t.Error("future deadline must be active")
	}
	if schedulebackoff.Active(now.Add(-time.Minute), now) {
		t.Error("past deadline must not be active")
	}
}

func TestClampNext(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	deadline := now.Add(5 * time.Minute)
	cases := []struct {
		name    string
		enabled bool
		next    time.Time
		until   time.Time
		want    time.Time
	}{
		{"disabled keeps cadence next", false, now.Add(time.Minute), deadline, now.Add(time.Minute)},
		{"disabled with zero next stays zero", false, time.Time{}, deadline, time.Time{}},
		{"zero cadence next stays zero", true, time.Time{}, deadline, time.Time{}},
		{"earlier next clamped up to deadline", true, now.Add(time.Minute), deadline, deadline},
		{"later cadence next kept (daily after short backoff)", true, now.Add(24 * time.Hour), deadline, now.Add(24 * time.Hour)},
		{"inactive deadline leaves next", true, now.Add(time.Minute), now.Add(-time.Minute), now.Add(time.Minute)},
		{"equal next/deadline unchanged", true, deadline, deadline, deadline},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := schedulebackoff.ClampNext(c.enabled, c.next, c.until, now); !got.Equal(c.want) {
				t.Fatalf("ClampNext = %v, want %v", got, c.want)
			}
		})
	}
}
