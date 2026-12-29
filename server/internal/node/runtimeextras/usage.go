package runtimeextras

import (
	"container/list"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	runtimeUsageRetention  = 30 * time.Minute
	runtimeUsageMaxIDs     = 65536
	runtimeUsageMaxPending = 4096
	// runtimeLiveMax bounds accepted-but-not-yet-drained live observations.
	// The node meter drains on its five-second tick, so this only absorbs a
	// burst when the drainer has not run; the oldest events are dropped first.
	runtimeLiveMax = 4096
)

// UsageReports holds a per-request delta, without a replayable local transcript.
// Pending buckets share the file meter's clock and request IDs are scoped to a
// runtime connection.
type UsageReports struct {
	mu      sync.Mutex
	seen    map[runtimeUsageRequest]struct{}
	order   list.List
	pending map[usageKey]proto.UsageReportBucket
	// live buffers one lightweight LiveRate observation per accepted report.
	// It is appended only after the request-id duplicate check passes, so a
	// retried request reaches the five-second window at most once.
	live []liveObservation
}
type runtimeUsageRequest struct {
	serial           int
	session, request string
}
type runtimeUsageSeen struct {
	key runtimeUsageRequest
	at  time.Time
}

type usageKey struct {
	minute                      int64
	model, launcher, agent, dir string
}

// Record admits one validated request. Count its session only after the
// runtime connection's request ID has passed the duplicate check. at is the
// report's own event timestamp (p.TS), used to place its live observation in
// the same five-second bucket a file-metered record would use; now is the
// receipt clock that bounds request-ID retention.
func (u *UsageReports) Record(serial int, session, request string, now, at time.Time, p proto.UsageBucket) {
	u.mu.Lock()
	defer u.mu.Unlock()
	bucketKey := usageKey{p.Minute, p.Model, p.Launcher, p.Agent, p.Dir}
	if _, exists := u.pending[bucketKey]; !exists && len(u.pending) >= runtimeUsageMaxPending {
		return
	}
	if request != "" {
		cutoff := now.Add(-runtimeUsageRetention)
		for first := u.order.Front(); first != nil && !first.Value.(runtimeUsageSeen).at.After(cutoff); first = u.order.Front() {
			delete(u.seen, u.order.Remove(first).(runtimeUsageSeen).key)
		}
		key := runtimeUsageRequest{serial, session, request}
		if _, ok := u.seen[key]; ok {
			return
		}
		if len(u.seen) == runtimeUsageMaxIDs {
			delete(u.seen, u.order.Remove(u.order.Front()).(runtimeUsageSeen).key)
		}
		if u.seen == nil {
			u.seen = map[runtimeUsageRequest]struct{}{}
		}
		u.seen[key] = struct{}{}
		u.order.PushBack(runtimeUsageSeen{key, now})
	}
	if u.pending == nil {
		u.pending = map[usageKey]proto.UsageReportBucket{}
	}
	b := u.pending[bucketKey]
	b.Minute, b.Model, b.Launcher, b.Agent, b.Dir = bucketKey.minute, bucketKey.model, bucketKey.launcher, bucketKey.agent, bucketKey.dir
	b.Add(session, true, proto.UsageCounts{Input: p.Input, Output: p.Output, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, Requests: p.Requests})
	u.pending[bucketKey] = b
	u.appendLiveLocked(liveObservation{
		atNanos:    at.UnixNano(),
		session:    session,
		model:      p.Model,
		launcher:   p.Launcher,
		input:      p.Input,
		cacheWrite: p.CacheWrite,
		cacheRead:  p.CacheRead,
		output:     p.Output,
	})
}

// Flush checks negotiation at send time. A rejected send keeps all the
// pending counts, including session partitions, for the next connection.
func (u *UsageReports) Flush(sessions bool, notify func([]proto.UsageReportBucket) error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.pending) == 0 {
		return
	}
	buckets := slices.Collect(maps.Values(u.pending))
	if !sessions {
		for i := range buckets {
			buckets[i].Sessions = nil
		}
	}
	if notify(buckets) == nil {
		clear(u.pending)
	}
}

// Cache-read attribution states are fixed log words, not a named type: this
// library package starts at zero app-named-primitive ratchet allowance. A
// missing field is "unknown": an absent integer decoded as zero must not be
// reported as a confirmed zero cache read (#41268 PR 1).
const (
	// CacheReadUnknown: the runtime/adapter omitted cache_read_input_tokens.
	CacheReadUnknown = "unknown"
	// CacheReadExplicitZero: the upstream explicitly reported cache_read_input_tokens=0.
	CacheReadExplicitZero = "explicit_zero"
	// CacheReadReported: the upstream reported a positive cache read.
	CacheReadReported = "reported"
)

// CacheTotal sums input plus present cache fields; a missing field contributes
// zero, matching the decoded integer totals of older adapters.
func CacheTotal(input int, read, created *int) int {
	total := input
	if read != nil {
		total += *read
	}
	if created != nil {
		total += *created
	}
	return total
}

// CacheReadAttribution classifies the presence and value of
// cache_read_input_tokens.
func CacheReadAttribution(read *int) (state string, tokens int) {
	if read == nil {
		return CacheReadUnknown, 0
	}
	if *read == 0 {
		return CacheReadExplicitZero, 0
	}
	return CacheReadReported, *read
}

// CacheWriteAttribution reports whether cache_creation_input_tokens was
// present and its amount: the cold prefill written for a prefix that was not
// cached. A missing field is unknown (known=false), not a confirmed zero write.
func CacheWriteAttribution(created *int) (known bool, tokens int) {
	if created == nil {
		return false, 0
	}
	return true, *created
}

// Session-kind vocabulary for the cold-start attribution line.
const (
	SessionMain       = "main"
	SessionLeader     = "leader"
	SessionSpace      = "space"
	SessionBackground = "background"
	SessionOrdinary   = "ordinary"
)

// ClassifySessionKind derives the closed session-kind vocabulary from the
// manager-attested role and the directory/background flags.
func ClassifySessionKind(main, leader, space, background bool) string {
	switch {
	case background:
		return SessionBackground
	case main:
		return SessionMain
	case leader:
		return SessionLeader
	case space:
		return SessionSpace
	default:
		return SessionOrdinary
	}
}

// Worker start kinds name how a process came to serve a request.
const (
	// WorkerColdStart: a new process for a first request.
	WorkerColdStart = "cold_start"
	// WorkerRunnerHandover: an existing runner-hosted process taken over hot.
	WorkerRunnerHandover = "runner_handover"
	// WorkerReuse: the request went into the live process, not its first request.
	WorkerReuse = "reuse"
	// WorkerPostEvictionRestart: a new process after the previous one was evicted.
	WorkerPostEvictionRestart = "post_eviction_restart"
)

// ClassifyWorkerStart maps the facts to the closed start-kind vocabulary. A
// non-first request is reuse regardless of the process's origin; runner
// handover outranks a remembered exit because the runner still owns the
// predecessor process.
func ClassifyWorkerStart(firstRequest, runnerHandover bool, exitReason string) string {
	if !firstRequest {
		return WorkerReuse
	}
	if runnerHandover {
		return WorkerRunnerHandover
	}
	if exitReason != "" {
		return WorkerPostEvictionRestart
	}
	return WorkerColdStart
}

// Worker exit reasons are fixed words used in attribution logs. They never
// carry user text, tool arguments, prompts or secrets.
const (
	WorkerExitIdle       = "idle"
	WorkerExitCapacity   = "capacity"
	WorkerExitEnvChanged = "env_changed"
)

// Categories attribution kinds classify the difference between the
// attestation a live process started with and the categories currently
// required. They classify only; the node's categoriesStricter still owns
// every security decision.
const (
	CategoriesUnknown           = "unknown"
	CategoriesAddedRestrictions = "added_restrictions"
	CategoriesRelaxed           = "relaxed"
	CategoriesUnchanged         = "unchanged"
)

// ClassifyCategoriesTransition compares the live process's start attestation
// (have*) with the currently required one (want*) and returns the kind plus
// added/removed category tokens.
func ClassifyCategoriesTransition(haveValue string, haveKnown bool, wantValue string, wantKnown bool) (kind string, added, removed []string) {
	if !wantKnown || !haveKnown {
		return CategoriesUnknown, nil, nil
	}
	if wantValue == haveValue {
		return CategoriesUnchanged, nil, nil
	}
	haveList := splitCategoryTokens(haveValue)
	wantList := splitCategoryTokens(wantValue)
	for _, c := range wantList {
		if !slices.Contains(haveList, c) {
			added = append(added, c)
		}
	}
	for _, c := range haveList {
		if !slices.Contains(wantList, c) {
			removed = append(removed, c)
		}
	}
	if len(added) > 0 {
		return CategoriesAddedRestrictions, added, removed
	}
	return CategoriesRelaxed, nil, removed
}

func splitCategoryTokens(value string) []string {
	if value == "" {
		return nil
	}
	return strings.Split(value, ",")
}

// FormatCategoriesAttribution renders the privacy-safe categories line
// suffix: classification, known state, token-name summaries and the live
// strictness result. No prompt, tool arguments or user text is accepted.
func FormatCategoriesAttribution(kind string, known bool, added, removed []string, stricterLive bool) string {
	return fmt.Sprintf("kind=%s known=%t added=[%s] removed=[%s] stricter_live=%t",
		kind, known, strings.Join(added, ","), strings.Join(removed, ","), stricterLive)
}

// CategoriesAttribution classifies the start-to-required categories change
// and renders its summary in one call for the node log.
func CategoriesAttribution(haveValue string, haveKnown bool, wantValue string, wantKnown bool, stricterLive bool) string {
	kind, added, removed := ClassifyCategoriesTransition(haveValue, haveKnown, wantValue, wantKnown)
	return FormatCategoriesAttribution(kind, wantKnown, added, removed, stricterLive)
}

// CategoriesChangeWord keeps the node's existing refusal word ("are not known
// yet" or "grew") and appends the privacy-safe attribution suffix.
func CategoriesChangeWord(haveValue string, haveKnown bool, wantValue string, wantKnown bool, stricterLive bool) string {
	word := "grew"
	if !wantKnown {
		word = "are not known yet"
	}
	return word + " " + CategoriesAttribution(haveValue, haveKnown, wantValue, wantKnown, stricterLive)
}

// workerExit is the bounded attribution record of one worker exit. Its fields
// are unexported: the library package has no app-exported-record allowance.
type workerExit struct {
	reason string
	at     time.Time
	idleMS int64
	// detail is a fixed sub-reason word (for example "compacted_before_release");
	// callers must not put free-form message text in it.
	detail string
}

const workerAttributionMax = 512

// workerAttributions keeps the last exit per session in memory only, so the
// first request of the replacement process can name its predecessor. It is
// not a log or a durable store.
type workerAttributions struct {
	mu        sync.Mutex
	exits     map[string]workerExit
	exitOrder list.List // *list.Element of session id, oldest first
}

var defaultWorkerAttributions = newWorkerAttributions()

func newWorkerAttributions() *workerAttributions {
	return &workerAttributions{exits: map[string]workerExit{}}
}

// RecordWorkerExit remembers an eviction for session.
func RecordWorkerExit(session, reason string, at time.Time, idleMS int64, detail string) {
	if session == "" || reason == "" {
		return
	}
	defaultWorkerAttributions.recordExit(session, workerExit{reason: reason, at: at, idleMS: idleMS, detail: detail})
}

func (a *workerAttributions) recordExit(session string, exit workerExit) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.exits[session]; !ok {
		a.exitOrder.PushBack(session)
		for a.exitOrder.Len() > workerAttributionMax {
			oldest := a.exitOrder.Remove(a.exitOrder.Front()).(string)
			delete(a.exits, oldest)
		}
	}
	a.exits[session] = exit
}

// ConsumeWorkerStart classifies the request that starts a process's first
// turn and consumes the predecessor's exit record. runnerHandover is the
// process's own runner marker. Non-first requests do not consume anything.
func ConsumeWorkerStart(session string, runnerHandover, firstRequest bool) (kind, exitReason string, idleMS int64, hadExit bool) {
	return defaultWorkerAttributions.consumeStart(session, runnerHandover, firstRequest)
}

func (a *workerAttributions) consumeStart(session string, runnerHandover, firstRequest bool) (string, string, int64, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !firstRequest {
		return ClassifyWorkerStart(false, false, ""), "", 0, false
	}
	if runnerHandover {
		return ClassifyWorkerStart(true, true, ""), "", 0, false
	}
	if exit, ok := a.exits[session]; ok {
		delete(a.exits, session)
		a.removeExitOrderLocked(session)
		return ClassifyWorkerStart(true, false, exit.reason), exit.reason, exit.idleMS, true
	}
	return ClassifyWorkerStart(true, false, ""), "", 0, false
}

func (a *workerAttributions) removeExitOrderLocked(session string) {
	for el := a.exitOrder.Front(); el != nil; el = el.Next() {
		if el.Value.(string) == session {
			a.exitOrder.Remove(el)
			return
		}
	}
}

// ResetWorkerAttributions clears the process-wide attribution state. Tests
// use it to isolate sessions; production never calls it.
func ResetWorkerAttributions() {
	defaultWorkerAttributions = newWorkerAttributions()
}

// RequestAttribution is the fixed, privacy-safe field set for one request's
// cold-start/cache attribution line. Every value is an enum, count, duration
// or process identity mark; no prompt, tool argument or user text is accepted.
// Fields are unexported and constructed through NewRequestAttribution so the
// library package adds no app-exported-record allowance.
type RequestAttribution struct {
	firstRequest     bool
	startKind        string
	sessionKind      string
	runtime          string
	generation       string
	contextTokens    int
	cacheReadState   string
	cacheReadTokens  int
	cacheWriteKnown  bool
	cacheWriteTokens int
	exitReason       string
	idleMS           int64
}

// NewRequestAttribution builds the attribution line from fixed values only.
func NewRequestAttribution(
	firstRequest bool,
	startKind, sessionKind, runtime, generation string,
	contextTokens int,
	cacheReadState string, cacheReadTokens int,
	cacheWriteKnown bool, cacheWriteTokens int,
	exitReason string, idleMS int64,
) RequestAttribution {
	return RequestAttribution{
		firstRequest:     firstRequest,
		startKind:        startKind,
		sessionKind:      sessionKind,
		runtime:          runtime,
		generation:       generation,
		contextTokens:    contextTokens,
		cacheReadState:   cacheReadState,
		cacheReadTokens:  cacheReadTokens,
		cacheWriteKnown:  cacheWriteKnown,
		cacheWriteTokens: cacheWriteTokens,
		exitReason:       exitReason,
		idleMS:           idleMS,
	}
}

// Fields renders the stable key=value suffix used by the node's request log.
func (a RequestAttribution) Fields() string {
	writeState := "unknown"
	if a.cacheWriteKnown {
		writeState = "reported"
	}
	exitReason := a.exitReason
	if exitReason == "" {
		exitReason = "none"
	}
	return fmt.Sprintf(
		"first_request=%t start_type=%s session_type=%s runtime=%s generation=%s context_tokens=%d cache_read=%d cache_read_state=%s cache_write=%d cache_write_state=%s exit_reason=%s idle_ms=%d",
		a.firstRequest, a.startKind, a.sessionKind, a.runtime, a.generation, a.contextTokens,
		a.cacheReadTokens, a.cacheReadState, a.cacheWriteTokens, writeState, exitReason, a.idleMS,
	)
}

// RequestAttributionFields consumes the process start/exit state for this
// request and returns the stable attribution suffix. Every argument is a
// fixed enum, count, duration or identity mark; no free-form text is accepted.
func RequestAttributionFields(
	session string,
	firstRequest, runnerHandover, main, leader, inSpace, background bool,
	runtime, generation string,
	inputTokens int,
	cacheRead, cacheCreate *int,
) string {
	readState, readTokens := CacheReadAttribution(cacheRead)
	writeKnown, writeTokens := CacheWriteAttribution(cacheCreate)
	startKind, exitReason, idleMS, _ := ConsumeWorkerStart(session, runnerHandover, firstRequest)
	sessionKind := ClassifySessionKind(main, leader, inSpace, background)
	return NewRequestAttribution(
		firstRequest, startKind, sessionKind, runtime, generation, inputTokens,
		readState, readTokens, writeKnown, writeTokens, exitReason, idleMS,
	).Fields()
}

// FirstTokenReader is the node's TTFT tracker entry point.
type FirstTokenReader func(id string, now time.Time, promptID string) (int64, bool)

// LogFirstToken records the first streaming token and logs TTFT with runtime
// and process generation when the tracker reports it.
func LogFirstToken(first FirstTokenReader, logger *log.Logger, id, runtime, generation string) {
	if first == nil {
		return
	}
	ms, ok := first(id, time.Now(), "")
	if !ok || logger == nil {
		return
	}
	shortID := id
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	logger.Printf("assistant %s: first token ttft_ms=%d runtime=%s generation=%s", shortID, ms, runtime, generation)
}
