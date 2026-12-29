package memoryhost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// A caller-owned deadline (the handoff budget) must not count as a source
// failure: otherwise one short-budget scene trips the shared breaker for the
// main conversation and workers.
func TestFinishReadCallerDeadlineDoesNotCountFailure(t *testing.T) {
	tr := &Tracker{engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	st := tr.sourceState(key, &testRuntime{id: "qa-memory"}, 1, 1)
	lease := memoryReadLease{state: st, ctx: st.lifetime, order: 1}

	tr.finishRead(lease, MemorySourceRead{Err: context.DeadlineExceeded}, false, true, context.DeadlineExceeded)
	tr.mu.Lock()
	failures := st.failures
	retryAt := st.retryAt
	tr.mu.Unlock()
	if failures != 0 || !retryAt.IsZero() {
		t.Fatalf("caller deadline counted as failure: failures=%d retryAt=%v", failures, retryAt)
	}

	// A real connection/protocol error still counts and opens the breaker after
	// the same threshold.
	lease.order = 2
	tr.finishRead(lease, MemorySourceRead{Err: errors.New("connection reset")}, false, true, nil)
	lease.order = 3
	tr.finishRead(lease, MemorySourceRead{Err: errors.New("bad protocol")}, false, true, nil)
	tr.mu.Lock()
	failures = st.failures
	retryAt = st.retryAt
	tr.mu.Unlock()
	if failures != memoryFailuresBeforeBackoff || retryAt.IsZero() {
		t.Fatalf("real failures not counted: failures=%d retryAt=%v", failures, retryAt)
	}
}

// Deadline from the shared source lifetime (for example a settings fence) is
// also not a source failure: it is cancellation, not an answer.
func TestFinishReadSourceCancelDoesNotCountFailure(t *testing.T) {
	tr := &Tracker{engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	st := tr.sourceState(key, &testRuntime{id: "qa-memory"}, 1, 1)
	lease := memoryReadLease{state: st, ctx: st.lifetime, order: 1}

	tr.finishRead(lease, MemorySourceRead{Err: context.Canceled}, false, true, context.Canceled)
	tr.mu.Lock()
	failures := st.failures
	tr.mu.Unlock()
	if failures != 0 {
		t.Fatalf("cancellation counted as failure: %d", failures)
	}
}

func scopeLease(tr *Tracker, key memorySourceKey, hp Runtime, scope MemoryTimeoutScope, order uint64) memoryReadLease {
	st := tr.sourceState(key, hp, 1, 1)
	ss := st.timeoutState(scope)
	return memoryReadLease{state: st, ctx: st.lifetime, order: order, scope: scope, scopeState: ss}
}

func scopeBackoffState(tr *Tracker, key memorySourceKey, scope MemoryTimeoutScope) *memoryScopeBackoff {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	st := tr.entries[key]
	if st == nil || st.timeouts == nil {
		return nil
	}
	return st.timeouts[scope]
}

// The worker handoff opening read owns a short caller budget without a named
// scope: repeated caller deadlines never trip shared or scoped backoff.
func TestHandoffTimeoutsNeverBackOff(t *testing.T) {
	tr := &Tracker{engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	hp := &testRuntime{id: "qa-memory"}
	for i := uint64(1); i <= memoryFailuresBeforeBackoff+1; i++ {
		lease, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeUnspecified, func() bool { return true })
		if err != nil {
			t.Fatalf("handoff read %d refused: %v", i, err)
		}
		tr.finishRead(lease, MemorySourceRead{Err: context.DeadlineExceeded}, true, true, context.DeadlineExceeded)
	}
	tr.mu.Lock()
	st := tr.entries[key]
	sharedFailures, sharedRetry := st.failures, st.retryAt
	tr.mu.Unlock()
	if sharedFailures != 0 || !sharedRetry.IsZero() {
		t.Fatalf("handoff deadlines tripped shared backoff: failures=%d retry=%v", sharedFailures, sharedRetry)
	}
	if got := scopeBackoffState(tr, key, MemoryTimeoutScopeMain); got != nil {
		t.Fatalf("handoff read created a main scope state: %+v", got)
	}
}

// Main-conversation timeouts back off the main scope only; search and
// handoff reads keep working, and shared failure state stays untouched.
func TestMainTimeoutBackoffIsScoped(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	tr := &Tracker{now: func() time.Time { return now }, engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	hp := &testRuntime{id: "qa-memory"}

	for i := 1; i <= memoryFailuresBeforeBackoff; i++ {
		lease, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeMain, func() bool { return true })
		if err != nil {
			t.Fatalf("main read %d refused before backoff: %v", i, err)
		}
		tr.finishRead(lease, MemorySourceRead{Err: context.DeadlineExceeded}, true, true, context.DeadlineExceeded)
	}
	main := scopeBackoffState(tr, key, MemoryTimeoutScopeMain)
	if main == nil || main.failures != memoryFailuresBeforeBackoff || main.retryAt.IsZero() {
		t.Fatalf("main scope not backed off: %+v", main)
	}
	tr.mu.Lock()
	sharedFailures := tr.entries[key].failures
	tr.mu.Unlock()
	if sharedFailures != 0 {
		t.Fatalf("scoped timeouts tripped shared backoff: %d", sharedFailures)
	}

	// Main is blocked while its scope breaker is open.
	if _, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeMain, func() bool { return true }); !errors.Is(err, ErrSourceBackoff) {
		t.Fatalf("main read not refused during scope backoff: %v", err)
	}
	// Search and handoff budgets are independent and still admitted.
	for _, scope := range []MemoryTimeoutScope{MemoryTimeoutScopeSearch, MemoryTimeoutScopeUnspecified} {
		if _, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, scope, func() bool { return true }); err != nil {
			t.Fatalf("scope %q blocked by main backoff: %v", scope, err)
		}
	}
}

// After the scope delay elapses exactly one probe is admitted; a successful
// probe clears the scope breaker.
func TestScopeBackoffAllowsOneProbeAndSuccessClears(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	tr := &Tracker{now: func() time.Time { return now }, engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	hp := &testRuntime{id: "qa-memory"}
	for i := 1; i <= memoryFailuresBeforeBackoff; i++ {
		lease, _ := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeSearch, func() bool { return true })
		tr.finishRead(lease, MemorySourceRead{Err: context.DeadlineExceeded}, true, true, context.DeadlineExceeded)
	}
	// Still inside the delay: refused.
	if _, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeSearch, func() bool { return true }); !errors.Is(err, ErrSourceBackoff) {
		t.Fatalf("read before retryAt admitted: %v", err)
	}
	now = now.Add(time.Second + time.Millisecond)
	probe, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeSearch, func() bool { return true })
	if err != nil {
		t.Fatalf("probe after delay refused: %v", err)
	}
	// A second concurrent probe is refused while the first is outstanding.
	if _, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeSearch, func() bool { return true }); !errors.Is(err, ErrSourceBackoff) {
		t.Fatalf("second probe admitted while one was outstanding: %v", err)
	}
	tr.finishRead(probe, MemorySourceRead{}, true, true, nil)
	main := scopeBackoffState(tr, key, MemoryTimeoutScopeSearch)
	if main.failures != 0 || !main.retryAt.IsZero() || main.probing {
		t.Fatalf("successful probe did not clear scope backoff: %+v", main)
	}
	if _, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeSearch, func() bool { return true }); err != nil {
		t.Fatalf("read after successful probe refused: %v", err)
	}
}

// A canceled scope probe releases its slot without counting a failure.
func TestScopeProbeCancelReleasesSlot(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	tr := &Tracker{now: func() time.Time { return now }, engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	hp := &testRuntime{id: "qa-memory"}
	for i := 1; i <= memoryFailuresBeforeBackoff; i++ {
		lease, _ := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeMain, func() bool { return true })
		tr.finishRead(lease, MemorySourceRead{Err: context.DeadlineExceeded}, true, true, context.DeadlineExceeded)
	}
	now = now.Add(time.Second + time.Millisecond)
	probe, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeMain, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	tr.finishRead(probe, MemorySourceRead{Err: context.Canceled}, true, true, context.Canceled)
	ss := scopeBackoffState(tr, key, MemoryTimeoutScopeMain)
	if ss.probing {
		t.Fatal("canceled probe left probing set")
	}
	if _, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeMain, func() bool { return true }); err != nil {
		t.Fatalf("read after canceled probe refused: %v", err)
	}
}

// A real provider error trips the shared breaker for every scope.
func TestRealErrorBacksOffEveryScope(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	tr := &Tracker{now: func() time.Time { return now }, engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	hp := &testRuntime{id: "qa-memory"}
	for i := 1; i <= memoryFailuresBeforeBackoff; i++ {
		lease, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, MemoryTimeoutScopeMain, func() bool { return true })
		if err != nil {
			t.Fatalf("read %d refused: %v", i, err)
		}
		tr.finishRead(lease, MemorySourceRead{Err: errors.New("connection reset")}, true, true, nil)
	}
	for _, scope := range []MemoryTimeoutScope{MemoryTimeoutScopeMain, MemoryTimeoutScopeSearch, MemoryTimeoutScopeUnspecified} {
		if _, err := tr.beginRead(key, hp, 1, 1, tr.engines, true, true, scope, func() bool { return true }); !errors.Is(err, ErrSourceBackoff) {
			t.Fatalf("scope %q not blocked by shared breaker: %v", scope, err)
		}
	}
}

// An older read finishing late must not overwrite a newer scope timeout result.
func TestOutOfOrderScopeFinishKeepsNewerResult(t *testing.T) {
	tr := &Tracker{engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	hp := &testRuntime{id: "qa-memory"}
	old := scopeLease(tr, key, hp, MemoryTimeoutScopeMain, 1)
	newer := scopeLease(tr, key, hp, MemoryTimeoutScopeMain, 2)
	tr.finishRead(newer, MemorySourceRead{Err: context.DeadlineExceeded}, true, true, context.DeadlineExceeded)
	// The old successful read arrives after the newer timeout.
	tr.finishRead(old, MemorySourceRead{}, true, true, nil)
	ss := scopeBackoffState(tr, key, MemoryTimeoutScopeMain)
	if ss.failures != 1 {
		t.Fatalf("late success overwrote newer failure: failures=%d", ss.failures)
	}
	if !ss.retryAt.IsZero() {
		t.Fatalf("late success cleared newer backoff: retryAt=%v", ss.retryAt)
	}
}

// A later handoff read (order 2) timing out must not advance the shared
// settled watermark, so the earlier main read (order 1) still counts its
// own timeout in the main scope when it finishes afterwards.
func TestHandoffTimeoutDoesNotShadowEarlierMainTimeout(t *testing.T) {
	tr := &Tracker{engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	hp := &testRuntime{id: "qa-memory"}
	mainLease := scopeLease(tr, key, hp, MemoryTimeoutScopeMain, 1)
	handoffLease := scopeLease(tr, key, hp, MemoryTimeoutScopeUnspecified, 2)

	tr.finishRead(handoffLease, MemorySourceRead{Err: context.DeadlineExceeded}, true, true, context.DeadlineExceeded)
	tr.finishRead(mainLease, MemorySourceRead{Err: context.DeadlineExceeded}, true, true, context.DeadlineExceeded)

	ss := scopeBackoffState(tr, key, MemoryTimeoutScopeMain)
	if ss == nil || ss.failures != 1 {
		t.Fatalf("earlier main timeout was shadowed by handoff: %+v", ss)
	}
	tr.mu.Lock()
	st := tr.entries[key]
	sharedSettled, sharedFailures := st.settled, st.failures
	tr.mu.Unlock()
	if sharedSettled != 0 || sharedFailures != 0 {
		t.Fatalf("handoff timeout advanced shared state: settled=%d failures=%d", sharedSettled, sharedFailures)
	}
}

// Same ordering, but the earlier main read succeeds after the handoff
// timeout: its success must clear the main scope and reset shared state.
func TestHandoffTimeoutDoesNotShadowEarlierMainSuccess(t *testing.T) {
	tr := &Tracker{engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	hp := &testRuntime{id: "qa-memory"}
	mainLease := scopeLease(tr, key, hp, MemoryTimeoutScopeMain, 1)
	handoffLease := scopeLease(tr, key, hp, MemoryTimeoutScopeUnspecified, 2)

	tr.finishRead(handoffLease, MemorySourceRead{Err: context.DeadlineExceeded}, true, true, context.DeadlineExceeded)
	tr.finishRead(mainLease, MemorySourceRead{}, true, true, nil)

	ss := scopeBackoffState(tr, key, MemoryTimeoutScopeMain)
	if ss == nil || ss.failures != 0 || !ss.retryAt.IsZero() || ss.settled != 1 {
		t.Fatalf("earlier main success did not clear its scope: %+v", ss)
	}
	tr.mu.Lock()
	st := tr.entries[key]
	sharedSettled, sharedFailures := st.settled, st.failures
	tr.mu.Unlock()
	if sharedSettled != 1 || sharedFailures != 0 {
		t.Fatalf("main success did not advance shared settled: settled=%d failures=%d", sharedSettled, sharedFailures)
	}
}

// A later read canceled before the provider answered must not advance either
// watermark; the earlier read's outcome is still accounted.
func TestCanceledLaterReadDoesNotShadowEarlierResult(t *testing.T) {
	tr := &Tracker{engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	hp := &testRuntime{id: "qa-memory"}
	earlier := scopeLease(tr, key, hp, MemoryTimeoutScopeSearch, 1)
	later := scopeLease(tr, key, hp, MemoryTimeoutScopeSearch, 2)

	tr.finishRead(later, MemorySourceRead{Err: context.Canceled}, true, true, context.Canceled)
	tr.finishRead(earlier, MemorySourceRead{Err: errors.New("connection reset")}, true, true, nil)

	tr.mu.Lock()
	st := tr.entries[key]
	settled, failures := st.settled, st.failures
	tr.mu.Unlock()
	if settled != 1 || failures != 1 {
		t.Fatalf("canceled later read shadowed earlier real error: settled=%d failures=%d", settled, failures)
	}
}

// A later main timeout must not shadow the earlier search read's real error:
// scopes have independent watermarks, and the shared breaker still counts.
func TestMainTimeoutDoesNotShadowEarlierSearchError(t *testing.T) {
	tr := &Tracker{engines: &Config{}}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	hp := &testRuntime{id: "qa-memory"}
	searchLease := scopeLease(tr, key, hp, MemoryTimeoutScopeSearch, 1)
	mainLease := scopeLease(tr, key, hp, MemoryTimeoutScopeMain, 2)

	tr.finishRead(mainLease, MemorySourceRead{Err: context.DeadlineExceeded}, true, true, context.DeadlineExceeded)
	tr.finishRead(searchLease, MemorySourceRead{Err: errors.New("bad protocol")}, true, true, nil)

	tr.mu.Lock()
	st := tr.entries[key]
	sharedFailures := st.failures
	tr.mu.Unlock()
	if sharedFailures != 1 {
		t.Fatalf("earlier search error was shadowed by main timeout: shared failures=%d", sharedFailures)
	}
	search := scopeBackoffState(tr, key, MemoryTimeoutScopeSearch)
	if search == nil || search.failures != 0 || search.settled != 1 {
		t.Fatalf("search scope should only settle a real error without timeout count: %+v", search)
	}
	main := scopeBackoffState(tr, key, MemoryTimeoutScopeMain)
	if main == nil || main.failures != 1 || main.settled != 2 {
		t.Fatalf("main timeout state wrong: %+v", main)
	}
}

// A backoff skip must be visible in logs with extension/contribution only,
// never the query, entry text or provider error body.
func TestMemoryReadsBackoffSkipLogsReasonWithoutContent(t *testing.T) {
	h := testService(t)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	h.sources.tracker.now = func() time.Time { return now }

	var logMu sync.Mutex
	var logs []string
	h.sources.logf = func(format string, args ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
	}

	const secret = "super-secret-memory-body-xyz"
	calls := 0
	h.sources.tracker.openCaller = func(string) Caller {
		return hookMemoryCaller{call: func(_ context.Context, _ string, _ any, _ any) error {
			calls++
			return errors.New("connection refused " + secret)
		}}
	}

	bounds := memoryTestBounds()
	for i := 0; i < memoryFailuresBeforeBackoff; i++ {
		reads := h.MemorySourceReads(context.Background(), bounds)
		if len(reads) != 1 || reads[0].Err == nil {
			t.Fatalf("pull %d failed: %+v", i, reads)
		}
	}
	if calls != memoryFailuresBeforeBackoff {
		t.Fatalf("provider calls=%d, want %d", calls, memoryFailuresBeforeBackoff)
	}

	logMu.Lock()
	logs = nil
	logMu.Unlock()

	reads := h.MemorySourceReads(context.Background(), bounds)
	if len(reads) != 1 || !errors.Is(reads[0].Err, ErrSourceBackoff) {
		t.Fatalf("want ErrSourceBackoff, got %+v", reads)
	}

	logMu.Lock()
	defer logMu.Unlock()
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "backing off") || !strings.Contains(joined, "qa-memory") || !strings.Contains(joined, "memory") {
		t.Fatalf("backoff skip not logged with reason: %q", joined)
	}
	if strings.Contains(joined, secret) || strings.Contains(joined, "connection refused") {
		t.Fatalf("backoff log leaked provider error body: %q", joined)
	}
}
