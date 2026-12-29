package projection

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NeedsAttention reports whether an open row in Needs you alerts the owner right now.
// A decision due for recheck or held for the briefing (Can wait) stays in its section without alerting the
// owner. A separate live request, delivery approval or carried step still alerts the owner.
func (f *Facts) NeedsAttention(view assistantwire.TodoSummary) bool {
	return f.needsAttentionAsks(view, false)
}

func (f *Facts) ownNeedsAttention(view assistantwire.TodoSummary) bool {
	return f.needsAttentionAsks(view, true)
}

func (f *Facts) ownIndependentAttention(view assistantwire.TodoSummary) bool {
	if f.Quiet || view.Section != assistantwire.TodoListSectionNeedsYou {
		return false
	}
	if f.Delivery != nil && f.Delivery.Owner {
		return true
	}
	for _, ask := range view.Asks {
		if strings.HasPrefix(ask.ID, "step:") {
			continue
		}
		if ask.Kind != assistantwire.OwnerAskKindDecision || ask.Home != assistantwire.OwnerAskHomeTodo {
			return true
		}
	}
	return false
}

func (f *Facts) needsAttentionAsks(view assistantwire.TodoSummary, ownOnly bool) bool {
	if f.Quiet || view.Section != assistantwire.TodoListSectionNeedsYou {
		return false
	}
	held := view.Reason == assistantwire.TodoReasonCanWait ||
		(f.Freshness == assistantwire.TodoFreshnessRecheck && view.Reason == assistantwire.TodoReasonOwnerDecides)
	if !held || (f.Ask == nil && (f.Supervision == nil || f.Supervision.State != reviewNeedsUser)) || (f.Delivery != nil && f.Delivery.Owner) {
		return true
	}
	for _, ask := range view.Asks {
		if ownOnly && strings.HasPrefix(ask.ID, "step:") {
			continue
		}
		if ask.Kind != assistantwire.OwnerAskKindDecision || ask.Home != assistantwire.OwnerAskHomeTodo {
			return true
		}
	}
	return false
}

// RowAttention reports, for each row in a projected list, whether it alerts the owner right now and whether
// a non-quiet Needs you row is suppressed by a recheck decision. For non-canonical parents carrying open
// PartOf steps, carried child decisions are evaluated independently of the parent's own freshness so a current
// child decision still alerts under a recheck parent and a plain parent carrying only recheck children does not.
func RowAttention(list []Facts, views []assistantwire.TodoSummary) (needsAttention, recheckHidden []bool) {
	n := len(list)
	needsAttention = make([]bool, n)
	recheckHidden = make([]bool, n)
	if n == 0 {
		return needsAttention, recheckHidden
	}
	children := map[string][]int{}
	for i := range list {
		f := &list[i]
		if f.PartOf != "" && f.PartOf != f.ID && !outsideDecisionRow(*f) &&
			i < len(views) && views[i].Phase != assistantwire.TodoPhaseDone &&
			views[i].Section == assistantwire.TodoListSectionNeedsYou {
			children[f.PartOf] = append(children[f.PartOf], i)
		}
	}
	for i := range list {
		if i >= len(views) {
			break
		}
		f, v := &list[i], views[i]
		if f.Quiet || v.Section != assistantwire.TodoListSectionNeedsYou {
			continue
		}
		if stepChildren := children[f.ID]; f.Canonical == nil && v.Steps != nil && len(stepChildren) > 0 {
			stepLed := false
			if v.Line != nil {
				_, stepLed = v.Line.Args["step"]
			}
			ownAlerts := f.ownNeedsAttention(v)
			if stepLed {
				ownAlerts = f.ownIndependentAttention(v)
			}
			childAlerts := false
			childRecheck := false
			for _, ci := range stepChildren {
				cf, cv := &list[ci], views[ci]
				if cf.NeedsAttention(cv) {
					childAlerts = true
					break
				}
				if !cf.Quiet && cf.Freshness == assistantwire.TodoFreshnessRecheck {
					childRecheck = true
				}
			}
			needsAttention[i] = ownAlerts || childAlerts
			if !needsAttention[i] {
				recheckHidden[i] = (!stepLed && f.Freshness == assistantwire.TodoFreshnessRecheck) || childRecheck
			}
			continue
		}
		needsAttention[i] = f.NeedsAttention(v)
		recheckHidden[i] = !needsAttention[i] && f.Freshness == assistantwire.TodoFreshnessRecheck
	}
	return needsAttention, recheckHidden
}

// DecisionWaitingSince is when a row's owner wait began: the open ask's asked_at, the latest
// supervision review, else creation for a question-to-do. ok=false when the row does not wait on
// an owner decision.
func DecisionWaitingSince(f *Facts) (time.Time, bool) {
	if f.Ask != nil && !f.Ask.AskedAt.IsZero() {
		return f.Ask.AskedAt, true
	}
	if f.Supervision != nil {
		for i := len(f.Supervision.Reviews) - 1; i >= 0; i-- {
			if at := f.Supervision.Reviews[i].At; !at.IsZero() {
				return at, true
			}
		}
	}
	if f.AskTodo {
		return f.CreatedAt, true
	}
	return time.Time{}, false
}

func (f *Facts) SourceCheck() assistantwire.DecisionCheck {
	if f.Ask == nil {
		return assistantwire.DecisionCheck{}
	}
	return f.Ask.SourceCheck
}

// DecisionFreshnessAt is the shared DecisionFreshness over facts at now for an open owner decision.
// ok=false for a closed row or one that is not waiting on the owner.
func DecisionFreshnessAt(f *Facts, now time.Time) (assistantwire.TodoFreshnessGroup, string, bool) {
	if f.DoneAt != nil {
		return "", "", false
	}
	since, waiting := DecisionWaitingSince(f)
	if !waiting {
		return "", "", false
	}
	group, reason := f.SourceCheck().DecisionFreshness(f.LifecycleState, f.ExpiresAt, since, true, now)
	return group, reason, true
}

// DecisionFreshnessNextChange is the earliest future time the decision freshness group or reason can
// change for f, or zero when it cannot.
func DecisionFreshnessNextChange(f *Facts, now time.Time) time.Time {
	if f.DoneAt != nil {
		return time.Time{}
	}
	since, waiting := DecisionWaitingSince(f)
	return f.SourceCheck().DecisionFreshnessNextChange(f.LifecycleState, f.ExpiresAt, since, now, waiting)
}

// NextChangeBoundary combines the view's next change with the decision freshness boundary for task
// revisions: a revision is stale when either boundary passes.
func NextChangeBoundary(viewNext time.Time, f *Facts, now time.Time) time.Time {
	fresh := DecisionFreshnessNextChange(f, now)
	if viewNext.IsZero() {
		return fresh
	}
	if fresh.IsZero() || viewNext.Before(fresh) {
		return viewNext
	}
	return fresh
}
