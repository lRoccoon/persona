package supervisequeue

import "time"

// IndependentNotice covers automatic follow-up on tasks that still belong to Main.
// An addressed card, a sender receipt or a decision has a destination of its own.
// A failed start's recipient is a batching stamp written after routing, including on replay.
func IndependentNotice(kind, to, recipient, main, reviewer string) bool {
	// Rechecking the queue stamps a destination on a moved item. Only a
	// failed start for the current reviewer may carry this routing stamp.
	if kind == "failed" && reviewer != "" && to == reviewer && reviewer != main {
		return recipient == "" || recipient == main || recipient == reviewer
	}
	if to != "" && to != main || recipient != "" && kind != "failed" {
		return false
	}
	switch kind {
	case "failed", "started", "report", "review", "review_nudge", "idle", "unjudged", "all_stopped",
		"timed_out", "stalled", "foreground_stalled", "loop_noop", "no_progress", "interrupted",
		"admission_wait", "orphaned", "recovered", "outage_recovery", "stuck", "needs_you",
		"estimate_due", "overdue", "pr_conflict", "draft_pr", "pr_event", "pr_merged",
		"parked_due", "park_contact_due", "park_pr_review_due", "delivery_hold", "cardless_wait",
		"acceptance_recheck", "handoff_result", "stale_todo", "parent_closeout", "blockers_unblocked",
		"write_conflict", "covered_by_done", "inbox", "topic_followup", "todo_ready",
		"recheck", "undecidable", "needs_user_external_info":
		return true
	}
	return false
}

// RetryReceipts is the set of failed starts actually delivered in one reviewer turn.
// Its caller holds the supervision lock. A different relay, recipient or new failure
// invalidates the receipt. A restart without delivery evidence grants no new authority.
type RetryReceipts struct {
	recipient, relay string
	failures         map[string]time.Time
}

func (r *RetryReceipts) Record(recipient, relay, task string, at time.Time) {
	if relay == "" || recipient == "" || task == "" || at.IsZero() {
		return
	}
	if r.relay != relay || r.recipient != recipient {
		*r = RetryReceipts{recipient: recipient, relay: relay, failures: make(map[string]time.Time)}
	}
	r.failures[task] = at
}

func (r *RetryReceipts) Allows(recipient, relay, task string, failedAt time.Time) bool {
	at, ok := r.failures[task]
	return ok && recipient == r.recipient && relay == r.relay && !failedAt.IsZero() && failedAt.Equal(at)
}

// Outcome applies the existing results-and-decisions frequency independently
// of which conversation receives the message.
func Outcome(kind, report string, inboxFailure, healthAdvisory bool) bool {
	switch kind {
	case "report":
		return report == "done" || report == "blocked" || report == "question"
	case "check":
		return report == "decided"
	case "inbox":
		return inboxFailure
	case "stalled":
		return report == "blocked"
	case "foreground_stalled", "no_progress", "leader_stuck", "direction_idle", "estimate_due", "overdue",
		"review_nudge", "started", "parked_summary", "pr_conflict", "draft_pr", "pr_event", "stale_todo":
		return false
	case "covered_by_done":
		return !healthAdvisory
	}
	return true
}
