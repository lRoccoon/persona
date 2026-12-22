package codexhome

import (
	"testing"
	"time"
)

// A rollout refresh that just began must keep serving the previous snapshot when the
// index's ~1s reuse window lapsed a moment ago, so a routine refresh is not reported as
// an unavailable home (which would resend the whole session table).
func TestClassifySnapshotFailureToleratesRecentlyLapsedFreshWindow(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	const grace = DefaultGrace
	facts := func(refreshAge time.Duration, scanOK, absent bool, freshUntil time.Time, probe bool) SnapshotFacts {
		return NewSnapshotFacts(now, now.Add(-refreshAge), grace, DefaultScanWait,
			true, scanOK, absent, freshUntil, probe, false, time.Time{}, false)
	}
	cases := []struct {
		name  string
		facts SnapshotFacts
		want  string
	}{
		{"window lapsed one second ago", facts(0, true, false, now.Add(-time.Second), false), ""},
		{"window lapsed one grace ago", facts(time.Second, true, false, now.Add(-grace), false), ""},
		{"verification just inside the stale bound", facts(0, true, false, now.Add(-VerifyStaleGraces*grace+time.Millisecond), false), ""},
		{"verification at the stale bound", facts(0, true, false, now.Add(-VerifyStaleGraces*grace), false), ReasonSnapshotExpired},
		{"verification far too old", facts(0, true, false, now.Add(-time.Hour), false), ReasonSnapshotExpired},
		{"explicitly invalidated verification", facts(0, true, false, time.Time{}, false), ReasonSnapshotExpired},
		{"refresh stalled past grace", facts(grace, true, false, now.Add(-time.Second), false), ReasonRefreshPastGrace},
		{"last scan failed", facts(0, false, false, time.Time{}, false), ReasonSnapshotFailed},
		{"home confirmed absent", facts(0, true, true, now.Add(-time.Second), false), ReasonSnapshotAbsent},
		{"probe running", facts(0, true, false, now.Add(-time.Second), true), ReasonProbeRunning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifySnapshotFailure(tc.facts); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

// No scan at all and a refresh with no earlier verified scan stay unavailable.
func TestClassifySnapshotFailureNeedsAVerifiedScan(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := NewSnapshotFacts(now, now, DefaultGrace, DefaultScanWait,
		false, false, false, time.Time{}, false, false, time.Time{}, false)
	if got := ClassifySnapshotFailure(f); got != ReasonNoIndexSnapshot {
		t.Fatalf("reason = %q, want %q", got, ReasonNoIndexSnapshot)
	}
}
