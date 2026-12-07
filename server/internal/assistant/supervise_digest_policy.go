package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	defaultSupervisionDigestBatchMinutes  = 10
	defaultSupervisionTodoIntervalMinutes = 10
	defaultSupervisionDedupWindowMinutes  = 30
	maxSupervisionDigestMinutes           = 1440

	supervisionUrgencyRoutine   = "routine"
	supervisionUrgencyImmediate = "immediate"
)

// supervisionDigestPolicy is the routine-wake policy in effect. Enabled is the explicit new master switch. LegacyBatch
// keeps the pre-#24025 manager-configured batch interval working when the master has never been written; an explicit
// false switches all optional per-recipient batching off while retaining the ordinary recipient cooldown.
type supervisionDigestPolicy struct {
	Enabled      bool // the unified policy, not merely the legacy batch interval
	Batch        time.Duration
	TodoInterval time.Duration
	DedupWindow  time.Duration
}

func validSupervisionDigestMinutes(v *int) bool {
	return v == nil || *v >= 0 && *v <= maxSupervisionDigestMinutes
}

// supervisionDigestPolicyOf resolves optional values without changing the unset/default path. Invalid saved values
// fall back to the same behavior as an absent value, as the old batch setting did.
func supervisionDigestPolicyOf(v Settings) supervisionDigestPolicy {
	batchMinutes := supervisionBatchMinutesOf(v)
	if v.SupervisionDigestEnabled == nil {
		return supervisionDigestPolicy{Batch: time.Duration(batchMinutes) * time.Minute}
	}
	if !*v.SupervisionDigestEnabled {
		// An explicit user switch off also disables a legacy manager-pinned interval. The untouched/unset case above
		// is the exact pre-#24025 upgrade path.
		return supervisionDigestPolicy{}
	}
	if v.SupervisionBatchMinutes == nil {
		batchMinutes = defaultSupervisionDigestBatchMinutes
	}
	todoMinutes := defaultSupervisionTodoIntervalMinutes
	if v.SupervisionTodoIntervalMinutes != nil && validSupervisionDigestMinutes(v.SupervisionTodoIntervalMinutes) {
		todoMinutes = *v.SupervisionTodoIntervalMinutes
	}
	dedupMinutes := defaultSupervisionDedupWindowMinutes
	if v.SupervisionDedupWindowMinutes != nil && validSupervisionDigestMinutes(v.SupervisionDedupWindowMinutes) {
		dedupMinutes = *v.SupervisionDedupWindowMinutes
	}
	return supervisionDigestPolicy{
		Enabled:      true,
		Batch:        time.Duration(batchMinutes) * time.Minute,
		TodoInterval: time.Duration(todoMinutes) * time.Minute,
		DedupWindow:  time.Duration(dedupMinutes) * time.Minute,
	}
}

func (s *Service) supervisionDigestPolicy(ctx context.Context) supervisionDigestPolicy {
	return supervisionDigestPolicyOf(s.settings(ctx))
}

// supervisionDigestSwitchOn reports the new unified policy, not the legacy manager-pinned batch. An unset master keeps
// that older batch behavior without making the new switch appear on; turning the new policy on is always explicit.
func supervisionDigestSwitchOn(v Settings) bool {
	return v.SupervisionDigestEnabled != nil && *v.SupervisionDigestEnabled
}

// supervisionBatchViewMinutes exposes the effective merge value while the unified policy is on, so a nil saved value
// reads as its 10-minute default. Off/legacy keep the saved number, including zero.
func supervisionBatchViewMinutes(v Settings, policy supervisionDigestPolicy) int {
	if policy.Enabled {
		return int(policy.Batch / time.Minute)
	}
	return supervisionBatchMinutesOf(v)
}

// digestUrgencyWith returns one canWait value per input. Every failure mode is false (wake now): a model cannot decide,
// an item is missing, a number repeats or is out of range, the JSON is unusable, or a verdict has no explanation.
func digestUrgencyWith(ctx context.Context, m jsonModel, lang i18n.Lang, items []supervisionTriageItem) []bool {
	canWait := make([]bool, len(items))
	if len(items) == 0 {
		return canWait
	}
	var reply struct {
		Verdicts []supervisionTriageVerdict `json:"verdicts"`
	}
	input, _ := json.Marshal(items)
	if err := m.JSON(ctx, prompts.RenderSupervisionDigestUrgency(answerLanguage(string(lang))), string(input), &reply); err != nil {
		return canWait
	}
	seen := make([]bool, len(items))
	for _, v := range reply.Verdicts {
		i := v.Number - 1
		if i < 0 || i >= len(items) || seen[i] || strings.TrimSpace(v.Reason) == "" {
			return make([]bool, len(items)) // malformed or duplicate evidence: do not hold anything back
		}
		seen[i] = true
		switch v.Decision {
		case supervisionDefer:
			canWait[i] = true
		case supervisionWake:
			canWait[i] = false
		default:
			return make([]bool, len(items))
		}
	}
	for i := range seen {
		if !seen[i] {
			return make([]bool, len(items))
		}
	}
	return canWait
}

func supervisionTodoIntervalMinutesOf(v Settings) int {
	if v.SupervisionTodoIntervalMinutes != nil && validSupervisionDigestMinutes(v.SupervisionTodoIntervalMinutes) {
		return *v.SupervisionTodoIntervalMinutes
	}
	return defaultSupervisionTodoIntervalMinutes
}

// markDigestPriority marks structured high-priority work before the legacy shared-spacing calculation. Without this,
// an urgent to-do could still wait behind a previous routine message even though the gate would release it later.
func (s *Service) markDigestPriority(list []superviseSignal) []superviseSignal {
	for i, g := range list {
		if g.Todo == "" || g.immediate() || g.digestUrgency == supervisionUrgencyImmediate {
			continue
		}
		if t, ok := s.todoNow(g.Todo); ok && supervisionDigestHighPriority(t) {
			list[i].digestUrgency = supervisionUrgencyImmediate
		}
	}
	return list
}

// refreshPendingDigestPriority rechecks structured priority before the scheduler filters on a previous batch deadline.
// A to-do promoted to P0 while its notice was already held must become immediate without waiting for that deadline.
// Todo reads happen outside b.mu to preserve the existing lock order (todo locks before supervise.mu).
func (s *Service) refreshPendingDigestPriority() {
	b := &s.supervise
	b.mu.Lock()
	list := make([]superviseSignal, 0, len(b.pending))
	for _, g := range b.pending {
		list = append(list, g)
	}
	b.mu.Unlock()
	list = s.markDigestPriority(list)
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range list {
		if g.digestUrgency != supervisionUrgencyImmediate {
			continue
		}
		if cur, ok := b.pending[g.id()]; ok && cur.digestUrgency != supervisionUrgencyImmediate {
			cur.digestUrgency = supervisionUrgencyImmediate
			b.pending[g.id()] = cur
		}
	}
}

// digestWaitForPolicy applies only the gather, explicit NotBefore and each signal's own merge deadline. The legacy
// recipient-wide last-message spacing and cooldown are replaced by the configured merge and same-to-do intervals.
func digestWaitForPolicy(now time.Time, pending []superviseSignal, p superviseTimings) (time.Duration, bool) {
	var due time.Time
	for _, g := range pending {
		at := superviseGatherAt(g, p.gather)
		if g.NotBefore.After(at) {
			at = g.NotBefore
		}
		if !g.digestAtOnce() && g.batchUntil.After(at) {
			at = g.batchUntil
		}
		if due.IsZero() || at.Before(due) {
			due = at
		}
	}
	if due.IsZero() {
		return 0, false
	}
	return max(0, due.Sub(now)), true
}

func supervisionDedupWindowMinutesOf(v Settings) int {
	if v.SupervisionDedupWindowMinutes != nil && validSupervisionDigestMinutes(v.SupervisionDedupWindowMinutes) {
		return *v.SupervisionDedupWindowMinutes
	}
	return defaultSupervisionDedupWindowMinutes
}

// supervisionDigestHighPriority reports whether a to-do's saved priority means P0 for wake merging. The stored vocabulary
// is high/normal/low; some newer projections also accept urgent. This never infers urgency from free-form message text.
func supervisionDigestHighPriority(t Todo) bool {
	switch strings.ToLower(strings.TrimSpace(t.Priority)) {
	case "high", "urgent", "p0":
		return true
	}
	return false
}

// supervisionDigestMustWake applies the deterministic P0 rule and, for notices whose urgency is still unknown, the
// small-model rule. Unknown, invalid, timed-out or failed model judgments return true: uncertainty always wakes.
// Return and Decision signals are never sent to the model; they already bypass every routine window.
// supervisionDigestKnownRoutine is the deterministic routine allowlist. Only notices outside it need the small model;
// in particular a common no-progress sweep must not become immediate merely because no model is configured.
func supervisionDigestKnownRoutine(g superviseSignal) bool {
	switch g.Kind {
	case sigNoProgress, sigLoopNoop, sigParkedSummary:
		return true
	case sigStalled:
		return !g.reportedBlock()
	case sigUnjudged:
		return g.JudgeDown
	case sigCheck:
		return g.Report == checkNoProgressReport
	}
	return false
}

func (s *Service) supervisionDigestMustWake(ctx context.Context, list []superviseSignal) (bool, []superviseSignal) {
	next := make([]superviseSignal, len(list))
	copy(next, list)
	unknown := 0
	for i, g := range next {
		if g.immediate() {
			return true, next
		}
		if g.Todo != "" {
			if t, ok := s.todoNow(g.Todo); ok && supervisionDigestHighPriority(t) {
				return true, next
			}
		}
		if g.digestUrgency == "" && supervisionDigestKnownRoutine(g) {
			next[i].digestUrgency = supervisionUrgencyRoutine
		}
		if next[i].digestUrgency == "" {
			unknown++
		} else if next[i].digestUrgency == supervisionUrgencyImmediate {
			return true, next
		}
	}
	if unknown == 0 {
		return false, next
	}
	items := make([]supervisionTriageItem, 0, unknown)
	index := make([]int, 0, unknown)
	for i, g := range next {
		if g.immediate() || g.digestUrgency != "" {
			continue
		}
		title := ""
		if t, ok := s.todoNow(g.Todo); ok {
			title = t.Title
		}
		detail := clip(oneLine(g.Detail), 240)
		if detail == "" {
			detail = clip(oneLine(g.Ask), 240)
		}
		kind := g.Kind
		if g.Report != "" {
			kind += ":" + g.Report
		}
		index = append(index, i)
		items = append(items, supervisionTriageItem{Number: len(items) + 1, Signal: kind,
			Title: clip(oneLine(title), 120), Detail: detail, Minutes: g.Minutes})
	}
	modelCtx, cancel := context.WithTimeout(ctx, supervisionTriageTimeout)
	defer cancel()
	lang := i18n.Resolve(s.hello(ctx).Locale)
	model := s.digestUrgencyModel
	if model == nil {
		model = s.models().PurposeModelFor("inbox.triage", "supervision_triage")
	}
	verdicts := digestUrgencyWith(modelCtx, model, lang, items)
	for n, canWait := range verdicts {
		if n >= len(index) {
			break
		}
		if canWait {
			next[index[n]].digestUrgency = supervisionUrgencyRoutine
		} else {
			next[index[n]].digestUrgency = supervisionUrgencyImmediate
		}
	}
	for _, g := range next {
		if g.immediate() || g.digestUrgency != supervisionUrgencyRoutine {
			return true, next
		}
	}
	return false, next
}
