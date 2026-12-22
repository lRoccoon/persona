package codexhome

import "time"

// SnapshotFacts is the lock-captured state the rollout-snapshot failure
// classifier and the snapshot-reuse gates decide from. The node gathers these
// under its index lock; the core stays free of maps, pointers and locks.
type SnapshotFacts struct {
	now            time.Time
	refreshStarted time.Time
	grace          time.Duration
	scanBudget     time.Duration

	hasScan    bool
	scanOK     bool
	scanAbsent bool
	freshUntil time.Time

	hasProbe bool
	hasRun   bool
	runStart time.Time
	// sameIndexRun reports the scan run is the one the refresh itself started.
	sameIndexRun bool
}

// NewSnapshotFacts builds the classifier facts.
func NewSnapshotFacts(
	now, refreshStarted time.Time,
	grace, scanBudget time.Duration,
	hasScan, scanOK, scanAbsent bool,
	freshUntil time.Time,
	hasProbe, hasRun bool,
	runStart time.Time,
	sameIndexRun bool,
) SnapshotFacts {
	return SnapshotFacts{
		now: now, refreshStarted: refreshStarted, grace: grace, scanBudget: scanBudget,
		hasScan: hasScan, scanOK: scanOK, scanAbsent: scanAbsent, freshUntil: freshUntil,
		hasProbe: hasProbe, hasRun: hasRun, runStart: runStart, sameIndexRun: sameIndexRun,
	}
}

// ClassifySnapshotFailure returns the stable reason a rollout refresh cannot
// serve its snapshot, or "" when the snapshot is usable. The order matters and
// mirrors the node's original switch: an over-grace refresh wins, then the
// index scan's own state, then a running probe/run.
func ClassifySnapshotFailure(f SnapshotFacts) string {
	if f.now.Sub(f.refreshStarted) >= f.grace {
		return ReasonRefreshPastGrace
	}
	if !f.hasScan {
		return ReasonNoIndexSnapshot
	}
	if !f.scanOK {
		return ReasonSnapshotFailed
	}
	if f.scanAbsent {
		return ReasonSnapshotAbsent
	}
	if f.hasProbe {
		return ReasonProbeRunning
	}
	if !f.hasRun {
		if !verificationUsable(f) {
			return ReasonSnapshotExpired
		}
		return ""
	}
	if !f.sameIndexRun && f.now.Sub(f.runStart) >= f.scanBudget {
		return ReasonStall
	}
	return ""
}

// VerifyStaleGraces is how many refresh graces past its freshness deadline the
// index's last clean verification still vouches for a home while a rollout
// refresh that began inside its own grace is running. The deadline is only the
// ~1s reuse window of a scan result; a list that lands just after it must not
// flag a home unavailable (and force a full session-table resend) merely because
// the refresh, not the index, is the one touching the filesystem. A zero deadline
// is an explicit invalidation and is never tolerated, and a refresh past its grace,
// a failed or absent scan and a running probe are all classified before this check.
const VerifyStaleGraces = 4

// verificationUsable reports whether the index's last clean verification can still
// back the previous rollout snapshot for a refresh already inside its grace.
func verificationUsable(f SnapshotFacts) bool {
	if f.freshUntil.IsZero() {
		return false
	}
	return f.now.Before(f.freshUntil.Add(VerifyStaleGraces * f.grace))
}

// VerifiedHome reports whether the index scan has a completed, present home
// and no probe is running for it.
func VerifiedHome(scanOK, scanAbsent, hasProbe bool) bool {
	return scanOK && !scanAbsent && !hasProbe
}

// CanUseSnapshotForScan gates reusing a rollout snapshot for a scan run: the
// home must be verified, the run must still be the observed one and its age
// inside the grace period.
func CanUseSnapshotForScan(verified, sameRun bool, runAge, grace time.Duration) bool {
	return verified && sameRun && runAge < grace
}

// CanUseSnapshotForBusyCache gates snapshot reuse while the rollout cache lock
// is held: brief contention inside the grace is tolerable, but a contention
// that outlasts grace or a scan run past grace is not.
func CanUseSnapshotForBusyCache(verified bool, held, runAge, grace time.Duration, hasRun bool) bool {
	return verified && held < grace && (!hasRun || runAge < grace)
}
