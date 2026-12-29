package kbtools

import (
	"cmp"
	"context"
	"log"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// Closed reason codes for an automatic memory injection that delivered zero
// entries. They name the stage that dropped the round, never the query text,
// entry content or internal source ids. Logs stay free of user content.
const (
	// Query and scene preflight.
	injectSystemMessage = "system_message"
	injectQueryFiltered = "query_filtered"
	injectCallerDenied  = "caller_denied"
	injectScreenDenied  = "info_screen_denied"
	injectKnowledgeDown = "knowledge_unavailable"
	injectProjectHidden = "project_hidden"

	// Provider read.
	injectTimeout           = "timeout"
	injectSourceBackoff     = "source_backoff"
	injectSourceUnavailable = "source_unavailable"
	injectSourceIncomplete  = "source_incomplete"
	injectSourceEmpty       = "source_empty"

	// Post-read filtering and the shared mutation fence.
	injectCandidatesFiltered = "candidates_filtered"
	injectKBChanged          = "kb_changed_during_read"
	injectEmpty              = "empty"

	injectDelivered = "delivered"
)

// Root assembly gates before MainFacts is called.
const (
	InjectMeetingRoom        = "meeting_room"
	InjectSpacePolicyBlocked = "space_policy_blocked"
	InjectNotEligible        = "not_main_or_leader"
	InjectSpaceScoped        = "space_scoped"
	InjectTopicUnclassified  = "topic_not_classified"
	// Earlier context sections used the whole read budget.
	injectContextTimeout = "context_timeout"
	// Facts were found, then dropped at the final checks.
	InjectAccessChanged     = "access_changed"
	InjectSensitiveFiltered = "sensitive_filtered"
	InjectAlreadyPresent    = "already_injected"
)

type injectTraceKey struct{}

// injectTrace collects one automatic-injection round: the reason it delivered
// nothing, and where its time went. Counts, durations and closed codes only.
type injectTrace struct {
	start  time.Time
	budget time.Duration // left when the round began; the rest went to earlier context

	mu       sync.Mutex
	reason   string
	recent   string    // optional history outcome, independent of the final reason
	branches time.Time // zero until both reads start
	local    injectBranch
	semantic injectBranch
	state    string // how the provider read ended
	asked    int    // bytes of the user's own text
	searched int    // bytes sent to retrieval
}

type injectBranch struct {
	done bool
	took time.Duration
	rows int
}

func (tr *injectTrace) update(change func()) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	change()
}

func (tr *injectTrace) clearReason() { tr.update(func() { tr.reason = "" }) }

func (tr *injectTrace) queries(asked, searched int) {
	tr.update(func() { tr.asked, tr.searched = asked, searched })
}

func (tr *injectTrace) branchesStarted() { tr.update(func() { tr.branches = time.Now() }) }

func (tr *injectTrace) localDone(rows int) {
	tr.update(func() { tr.local = injectBranch{true, time.Since(tr.branches), rows} })
}

func (tr *injectTrace) semanticDone(state string, rows int) {
	tr.update(func() { tr.semantic, tr.state = injectBranch{true, time.Since(tr.branches), rows}, state })
}

func withInjectTrace(ctx context.Context) context.Context {
	if injectTraceFrom(ctx) != nil {
		return ctx
	}
	tr := &injectTrace{start: time.Now()}
	if deadline, ok := ctx.Deadline(); ok {
		tr.budget = time.Until(deadline)
	}
	return context.WithValue(ctx, injectTraceKey{}, tr)
}

func injectTraceFrom(ctx context.Context) *injectTrace {
	tr, _ := ctx.Value(injectTraceKey{}).(*injectTrace)
	return tr
}

// noteInjectReason records the first reason for a zero-entry round. Later
// stages never overwrite an earlier, more specific cause.
func noteInjectReason(ctx context.Context, reason string) {
	if reason == "" {
		return
	}
	if tr := injectTraceFrom(ctx); tr != nil {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if tr.reason == "" {
			tr.reason = reason
		}
	}
}

// BeginAutoInject attaches the per-round trace and returns the function that
// logs the round once, with the number of entries that reached the prompt. A
// nested call joins the outer round, whose owner sees the final count.
func BeginAutoInject(ctx context.Context) (context.Context, func(func(string, ...any), int)) {
	if injectTraceFrom(ctx) != nil {
		return ctx, func(func(string, ...any), int) {}
	}
	ctx = withInjectTrace(ctx)
	return ctx, injectTraceFrom(ctx).finish
}

// NoteAutoInjectReason records a closed reason code on the round trace.
func NoteAutoInjectReason(ctx context.Context, reason string) { noteInjectReason(ctx, reason) }

// LocalPrimaryMemory reports whether the configured primary memory engine is
// a loopback-only provider. Nil, missing or unknown owners fail closed.
func LocalPrimaryMemory(owner any) bool {
	type localPrimaryReader interface {
		LocalPrimaryMemory() bool
	}
	reader, ok := owner.(localPrimaryReader)
	return ok && reader.LocalPrimaryMemory()
}

// LeaderRecallAllowed reports whether an owner-leader direction with a
// non-empty history category may recall. Sensitive directions stay blocked
// unless the primary engine is confirmed loopback-only; per-entry filtering
// still applies downstream.
func LeaderRecallAllowed(topicEmpty, local bool) bool {
	return topicEmpty || local
}

// AssemblyGateReason classifies the pre-provider assembly gates without
// evaluating the provider read. The order mirrors mainFactsSection.
// pendingClear lets a leader follow-up whose single history row was confirmed
// clear proceed while classification is still pending; a post-read recheck
// still discards the section if tagging settles on a sensitive category.
// localLoopback lets a direction whose history carries sensitive categories
// proceed when the primary engine is loopback-only; entries are filtered per
// entry downstream.
func AssemblyGateReason(meeting, spaceBlocked, topicKnown, main, leader, inSpace, pendingClear, localLoopback bool) string {
	switch {
	case meeting:
		return InjectMeetingRoom
	case spaceBlocked:
		return InjectSpacePolicyBlocked
	case !topicKnown && !(leader && (pendingClear || localLoopback)):
		return InjectTopicUnclassified
	case inSpace:
		return InjectSpaceScoped
	case !main && !leader:
		return InjectNotEligible
	default:
		return ""
	}
}

// DropAutoInject records why the round ends here and returns its empty result.
// An earlier, more specific reason is kept.
func DropAutoInject(ctx context.Context, reason string) (string, []proto.TurnMemoryInjection) {
	noteInjectReason(ctx, reason)
	return "", nil
}

// NoteEmpty returns entries and records the filter that removed the last one.
func NoteEmpty(ctx context.Context, reason string, entries []memoryapp.Entry) []memoryapp.Entry {
	if len(entries) == 0 {
		noteInjectReason(ctx, reason)
	}
	return entries
}

// AutoInjectQuery keeps machine-generated turns out of both entity and main
// fact retrieval. Older nodes omit the kind and keep their existing behavior.
func AutoInjectQuery(query, kind string, logf func(string, ...any)) string {
	if query != "" && (kind == proto.SourceSupervision || kind == proto.SourceNotice) {
		emitAutoInject(logf, injectSystemMessage, 0)
		return ""
	}
	return query
}

// AutoInjectExhausted reports and logs a turn whose earlier context sections
// left no time for recall. Otherwise that turn would be missing from the logs.
func AutoInjectExhausted(ctx context.Context, logf func(string, ...any)) bool {
	if ctx.Err() == nil {
		return false
	}
	emitAutoInject(logf, injectContextTimeout, memoryapp.MainReadTimeout)
	return true
}

func (tr *injectTrace) reasonOr(fallback string) string {
	if tr == nil {
		return fallback
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.reason != "" {
		return tr.reason
	}
	return fallback
}

func (tr *injectTrace) finish(logf func(string, ...any), entries int) {
	if tr == nil {
		return
	}
	if logf == nil {
		logf = log.Printf
	}
	elapsed := time.Since(tr.start)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	reason := tr.reason
	if entries > 0 {
		reason = injectDelivered
	} else if reason == "" {
		reason = injectEmpty
	}
	recent := ""
	if tr.recent != "" {
		recent = " recent=" + tr.recent
	}
	if tr.branches.IsZero() {
		logf("memory auto_inject entries=%d reason=%s elapsed_ms=%d%s", entries, reason, elapsed.Milliseconds(), recent)
		return
	}
	reads := max(tr.local.took, tr.semantic.took)
	prep := tr.branches.Sub(tr.start)
	logf("memory auto_inject entries=%d reason=%s elapsed_ms=%d budget_ms=%d prep_ms=%d local_ms=%d semantic_ms=%d finish_ms=%d semantic=%s local_rows=%d semantic_rows=%d query_bytes=%d searched_bytes=%d%s",
		entries, reason, elapsed.Milliseconds(), tr.budget.Milliseconds(), prep.Milliseconds(),
		tr.local.ms(), tr.semantic.ms(), (elapsed - prep - reads).Milliseconds(), cmp.Or(tr.state, semanticUnavailable),
		tr.local.rows, tr.semantic.rows, tr.asked, tr.searched, recent)
}

// ms is -1 for a read that never finished or was not started.
func (b injectBranch) ms() int64 {
	if !b.done {
		return -1
	}
	return b.took.Milliseconds()
}

func emitAutoInject(logf func(string, ...any), reason string, elapsed time.Duration) {
	(&injectTrace{start: time.Now().Add(-elapsed), reason: reason}).finish(logf, 0)
}
