package inboxautoagent

import (
	"time"
)

// ReconcileSuggestionAutoStart computes whether an existing kind="agent" suggestion's auto_start_at / auto_start_paused
// fields need an update after a config or policy change.
func ReconcileSuggestionAutoStart(allowed, twinNever bool, pauseReason string, hasDeadline bool, currentPaused string) (clearDeadline bool, nextPaused string, changed bool) {
	if twinNever {
		allowed, pauseReason = false, ""
	}
	if !allowed {
		if hasDeadline || currentPaused != pauseReason {
			return true, pauseReason, true
		}
		return false, currentPaused, false
	}
	if currentPaused != "" {
		return false, "", true
	}
	return false, "", false
}

// CollectDebounceWake scans deadlines for an independent periodic sweep: it keeps any strictly future
// deadline armed on alarm and wakes wakeNow once when at least one deadline is already due.
func CollectDebounceWake(alarm *WakeAlarm, deadlines []time.Time, now time.Time, wakeNow func()) {
	dueNow, earliest := NextDebounceWake(deadlines, now)
	alarm.Sync(earliest, now, wakeNow)
	if dueNow && wakeNow != nil {
		wakeNow()
	}
}

// SyncFutureDebounceWake arms alarm only for the earliest deadline strictly after now (or stops alarm
// when none remain). It never invokes wakeNow synchronously for already-expired deadlines, preventing
// tight re-entry loops when a debounced item is held by concurrency, delivery backoff, or reply_policy.
func SyncFutureDebounceWake(alarm *WakeAlarm, deadlines []time.Time, now time.Time, wakeNow func()) {
	_, earliest := NextDebounceWake(deadlines, now)
	alarm.Sync(earliest, now, wakeNow)
}

// CollectMapDeadlines extracts active deadlines from a map of items.
func CollectMapDeadlines[K comparable, V any](items map[K]V, extract func(V) (time.Time, bool)) []time.Time {
	var out []time.Time
	for _, it := range items {
		if ts, ok := extract(it); ok && !ts.IsZero() {
			out = append(out, ts)
		}
	}
	return out
}

// EvaluateAutoStartBlocked reports whether a due auto-start suggestion must be cleared rather than launched,
// and what pause reason (if any) should be persisted on the suggestion card.
func EvaluateAutoStartBlocked(allowed, twinNever, visExcluded, legacyBlocked, policyBlocked bool, pauseReason, itemLast, lastAutoStartOf string) (blocked bool, persistedPause string) {
	blocked = !allowed || twinNever || visExcluded || legacyBlocked || policyBlocked || (itemLast != "" && itemLast == lastAutoStartOf)
	if blocked && !allowed && !twinNever {
		persistedPause = pauseReason
	}
	return blocked, persistedPause
}

// RunDueAutoStartSweep filters due auto-start candidates, refreshes config per step, and dispatches
// eligible items while keeping the auto-start wake alarm aligned with remaining future deadlines.
func RunDueAutoStartSweep[C any, Cfg any](
	cands []C,
	atOf func(C) time.Time,
	idOf func(C) string,
	now time.Time,
	running int,
	fetchCfg func() (Cfg, bool),
	enabledOf func(Cfg) bool,
	concurrencyOf func(Cfg) int,
	onDisabled func(),
	syncWake func(Cfg),
	runOne func(C, Cfg),
) {
	if len(cands) == 0 {
		return
	}
	freshCfg, ok := fetchCfg()
	if !ok {
		return
	}
	if !enabledOf(freshCfg) {
		onDisabled()
		return
	}
	defer syncWake(freshCfg)
	due := DueCandidates(cands, atOf, idOf, now, running, concurrencyOf(freshCfg), MaxPerSweep)
	for i, cand := range due {
		stepCfg := freshCfg
		if i > 0 {
			if stepCfg, ok = fetchCfg(); !ok {
				return
			}
			if !enabledOf(stepCfg) {
				onDisabled()
				return
			}
		}
		runOne(cand, stepCfg)
	}
}
