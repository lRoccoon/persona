package taskapp

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	reworkExternalInput  = "external_input"
	reworkSubstantiveNew = "substantive_new"
	reworkRepeatedError  = "repeated_error"
	reworkLowROIEdge     = "low_roi_edge"
	maxTotalReworkRounds = 10
	reviewPendingState   = "pending_review"
)

// ValidReworkKind reports whether kind is an accepted task_review(verdict="rework") rework_kind value.
func ValidReworkKind(kind string) bool {
	switch kind {
	case "", reworkExternalInput, reworkSubstantiveNew, reworkRepeatedError, reworkLowROIEdge:
		return true
	default:
		return false
	}
}

// IsStalledReworkKind reports whether kind counts toward the tight stalled/low-ROI rework cap.
func IsStalledReworkKind(kind string) bool {
	return kind != reworkExternalInput && kind != reworkSubstantiveNew
}

// ReworkBlocked reports whether a rework of kind hits the safety ceiling or stalled rework cap.
func ReworkBlocked(round, stalled, limit int, kind string, modelLed bool) (blocked, safetyCap bool, count int) {
	if round >= maxTotalReworkRounds {
		return true, true, round
	}
	if !modelLed && IsStalledReworkKind(kind) && stalled >= limit {
		return true, false, stalled
	}
	return false, false, 0
}

// ApplyReworkAccounting computes the next total and consecutive stalled rework counts for kind.
func ApplyReworkAccounting(round, curStalled int, kind string) (nextRound, nextStalled int) {
	nextRound = round + 1
	switch kind {
	case reworkExternalInput:
		return nextRound, curStalled
	case reworkSubstantiveNew:
		return nextRound, 0
	default:
		return nextRound, curStalled + 1
	}
}

// StalledReworkRounds reconstructs the effective consecutive stalled/low-ROI rework count from persisted review history.
func StalledReworkRounds(
	round, storedStalled, reviewCount int,
	reviewAt func(i int) (verdict string, userCheck bool, reworkKind string, revRound, revStalled int),
) int {
	if round <= 0 {
		return 0
	}
	found := false
	var lastKind string
	var lastRound, lastStalled int
	for i := reviewCount - 1; i >= 0; i-- {
		verdict, userCheck, reworkKind, revRound, revStalled := reviewAt(i)
		if (verdict == "accepted" && !userCheck) || verdict == "cancelled" {
			break
		}
		if verdict == "rework" {
			found, lastKind, lastRound, lastStalled = true, reworkKind, revRound, revStalled
			break
		}
	}
	if !found {
		return max(storedStalled, round)
	}
	base := lastStalled
	if lastKind == "" && lastStalled == 0 {
		base = max(1, lastRound)
	}
	if round > lastRound {
		base += round - lastRound
	}
	return max(storedStalled, base)
}

// CleanDoneWhen normalizes a task's criteria: trimmed single-line, deduplicated, up to 6 entries of 200 runes.
func CleanDoneWhen(list []string) []string {
	out := []string{}
	for _, c := range list {
		c = textfmt.Clip(textfmt.OneLine(c), 200)
		if c != "" && !slices.Contains(out, c) && len(out) < 6 {
			out = append(out, c)
		}
	}
	return out
}

// PendingSince tracks when a supervision ledger entered pending_review across state transitions.
func PendingSince(before, after string, since *time.Time, now time.Time) *time.Time {
	switch {
	case after != reviewPendingState:
		return nil
	case before != reviewPendingState:
		return &now
	}
	return since
}

// ReviewSince is when a task in pending_review began to wait for its review: since (its PendingSince), or its last
// update on a ledger without one. The morning briefing and the Today card say the same (#25119).
func ReviewSince(since *time.Time, updated time.Time) time.Time {
	if since != nil {
		return *since
	}
	return updated
}

// WaitingSince is when a task its agents hold for the owner (its state needs_you or interrupted) began to wait (#25119):
// the earliest state_since (updated_at where the hub has none) of the agents that need the owner, else of those a turn
// error stopped and no usage limit holds, as the task's state tells them. Zero when none does.
func WaitingSince(agents []proto.Session, now time.Time) (at time.Time) {
	for _, owner := range []bool{true, false} {
		for _, c := range agents {
			holds := c.State == proto.StateNeedsYou
			if !owner {
				holds = c.TurnError != "" && !usagelimit.Waiting(c, now)
			}
			if since := cmp.Or(c.StateSince, c.UpdatedAt); holds && (at.IsZero() || since.Before(at)) {
				at = since
			}
		}
		if !at.IsZero() {
			return at
		}
	}
	return at
}

// CardlessToldSince retains a card-less hand-back stamp only within the same pending_review round.
func CardlessToldSince(before, after string, told *time.Time) *time.Time {
	if after != reviewPendingState || before != reviewPendingState {
		return nil
	}
	return told
}

// SupervisionEffectiveState returns the effective review state for a task given its closed and parking state.
func SupervisionEffectiveState(state string, done, hasParking bool) string {
	if state == "user_check" && done {
		return "accepted"
	}
	if state == "parked" && (done || !hasParking) {
		return ""
	}
	if !done && (state == "accepted" || state == "cancelled") {
		return ""
	}
	return state
}

// TaskHealthByState maps a task's effective supervision state to its prompt snapshot health label and rank.
func TaskHealthByState(state string, triageNeedsUser bool, parkedHealth func() string) (label string, rank int, ok bool) {
	switch state {
	case "user_check":
		return "待你验收", 0, true // i18n-ignore: the snapshot is the assistant's prompt
	case "needs_user":
		if triageNeedsUser {
			return "等你处理", 0, true // i18n-ignore: the snapshot is the assistant's prompt
		}
	case reviewPendingState:
		return "已交付·待看", 1, true // i18n-ignore: the snapshot is the assistant's prompt
	case "accepted":
		return "已验收", 8, true // i18n-ignore: the snapshot is the assistant's prompt
	case "cancelled":
		return "已取消", 8, true // i18n-ignore: the snapshot is the assistant's prompt
	case "parked":
		return parkedHealth(), 6, true
	}
	return "", 0, false
}

// TaskHealthByAgents checks live agent sessions for owner-wait or stall conditions in snapshot health order.
func TaskHealthByAgents(
	agents []proto.Session,
	now time.Time,
	stallLimit time.Duration,
	aliveBackground func(proto.Session, time.Time) bool,
	lastProgress func(proto.Session) time.Time,
	humanDuration func(time.Duration) string,
) (label string, rank int, ok bool) {
	for _, c := range agents {
		if c.State == proto.StateNeedsYou || c.PendingInteractions > 0 {
			if wait := now.Sub(cmp.Or(c.StateSince, c.UpdatedAt)); wait >= time.Minute {
				return "等回答 " + humanDuration(wait), 0, true // i18n-ignore: the snapshot is the assistant's prompt
			}
			return "等回答", 0, true // i18n-ignore: the snapshot is the assistant's prompt
		}
	}
	for _, c := range agents {
		if c.State != proto.StateWorking || aliveBackground(c, now) {
			continue
		}
		moved := lastProgress(c)
		if still := now.Sub(moved); !moved.IsZero() && still >= stallLimit {
			return "卡住 " + humanDuration(still), 2, true // i18n-ignore: the snapshot is the assistant's prompt
		}
	}
	return "", 0, false
}
