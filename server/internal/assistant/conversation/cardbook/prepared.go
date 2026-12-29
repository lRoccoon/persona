package cardbook

import (
	"context"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

// preparedState is the process-local continuation behind one permission card.
// Its fields are guarded by the card lock except Op and Caller, which are
// immutable. The public interaction carries only CanClarify, never this operation.
//
// The exported Prepared alias keeps the application-layer record shape out of
// the domain-rules record ratchet: callers outside the package name the alias,
// while the concrete struct stays unexported.
type preparedState struct {
	op           approvalops.Operation
	durable      *approvalops.Durable // non-nil once persisted in prepared_approvals (#21461)
	caller       context.Context
	outcome      approvalops.Outcome
	result       proto.Resolution
	err          error
	finished     bool
	reportStatus string
	// FinalStatus is the terminal status the repeat-click replay reports when
	// the outcome status differs from the report classification (e.g. a stale
	// apply reports "stale" but its HTTP status stays "cancelled").
	finalStatus string
	// TerminalErr is the neutral structured terminal receipt (HTTP 410 code /
	// reason / localized copy) replayed to concurrent second clicks. Nil for the
	// idempotent success and ordinary cancellations.
	terminalErr *TerminalNotice

	clarified  bool
	waiting    bool // its decision window ended unanswered and it was kept for the owner (keepWaiting)
	oneShot    bool // origin conversation is offline/unlisted: stays non-clarifiable and never detaches
	ownerSpoke bool // an owner message arrived before startPreparedTimer armed the initial wait
	release    chan struct{}
	attempt    *clarifyAttemptState
	terminal   bool
	deliveries map[string]clarifyDeliveryState

	decisionTimer    *time.Timer
	pauseTimer       *time.Timer
	staleTimer       *time.Timer
	decisionGen      uint64    // bumped whenever decisionTimer is stopped or replaced
	decisionDeadline time.Time // current effective decision deadline while not paused
	remaining        time.Duration
	paused           bool
	pauseStarted     time.Time
	pausedTotal      time.Duration

	// A turn covers only questions accepted before it starts. A question
	// accepted during that turn waits for the next one, as the node queues it.
	questionSeq uint64
	acceptedSeq uint64
	turnSeq     uint64
	answeredSeq uint64
	turnActive  bool
	channelRuns map[string]bool
}

// Prepared is the exported name for the per-card clarification state.
type Prepared = preparedState

type clarifyAttemptState struct {
	Done        chan struct{}
	Err         error
	First       bool
	ClientMsgID string
	Text        string
	OriginKey   string
	Sending     bool
	TurnStarted bool
	TurnEnded   bool
}

// ClarifyAttempt is one in-flight owner question delivery.
type ClarifyAttempt = clarifyAttemptState

type clarifyDeliveryState struct {
	Text      string
	OriginKey string
}

// ClarifyDelivery is a deduplicated question delivery.
type ClarifyDelivery = clarifyDeliveryState

// stopTimersLocked cancels every decision/pause/stale timer. The caller holds
// the card lock.
func (a *Prepared) stopTimersLocked() {
	if a == nil {
		return
	}
	if a.decisionTimer != nil {
		a.decisionTimer.Stop()
		a.decisionTimer = nil
	}
	if a.pauseTimer != nil {
		a.pauseTimer.Stop()
		a.pauseTimer = nil
	}
	if a.staleTimer != nil {
		a.staleTimer.Stop()
		a.staleTimer = nil
	}
}

// detachedWaitElapsedLocked reports whether the retained waiting window has
// passed. Both new questions and decisions claim this window under the cards'
// lock; a late timer cannot extend a released card's deadline.
func (a *Prepared) detachedWaitElapsedLocked(persistent bool, now time.Time) bool {
	return a != nil && a.waiting && !a.paused && !persistent && !a.decisionDeadline.IsZero() &&
		!a.decisionDeadline.After(now)
}

// clarifiedElapsedLocked reports whether a clarified card's decision deadline
// has already elapsed. Once Clarified is set, DetachPreparedGen will never extend
// the card into a waiting window, so DecisionDeadline is a hard cutoff even when
// Waiting is false. The caller holds the card lock.
func (a *Prepared) clarifiedElapsedLocked(persistent bool, now time.Time) bool {
	return a != nil && a.clarified && !a.paused && !persistent && !a.decisionDeadline.IsZero() &&
		!a.decisionDeadline.After(now)
}

// oneShotElapsedLocked reports whether a one-shot prepared card's deadline has
// elapsed. One-shot cards never detach or pause, so a delayed timer must not
// extend execution authority past the card's deadline. The caller holds the
// card lock.
func (a *Prepared) oneShotElapsedLocked(ixExpiresAt time.Time, persistent bool, now time.Time) bool {
	if a == nil || !a.oneShot || persistent {
		return false
	}
	deadline := a.decisionDeadline
	if deadline.IsZero() {
		deadline = ixExpiresAt
	}
	return !deadline.IsZero() && !deadline.After(now)
}

// pauseLocked preserves the remaining decision time and returns the cumulative
// pause-budget expiry the card should publish. Repeated questions while paused
// change neither the remaining time nor the budget. The caller holds the cards'
// mutex.
func (a *Prepared) pauseLocked(ixExpiresAt, now time.Time, budget time.Duration) (time.Time, bool) {
	if a.paused || a.terminal {
		return time.Time{}, false
	}
	if a.decisionDeadline.IsZero() && !ixExpiresAt.IsZero() {
		a.decisionDeadline = ixExpiresAt
	}
	a.remaining = max(0, a.decisionDeadline.Sub(now))
	if a.decisionTimer != nil {
		a.decisionTimer.Stop()
		a.decisionTimer = nil
	}
	a.decisionGen++
	a.paused = true
	a.pauseStarted = now
	return now.Add(budget - a.pausedTotal).UTC(), true
}

// armPauseBudgetLocked schedules the cumulative pause-budget expiry. fire runs
// when the budget elapses; the caller supplies the terminal arbitration.
func (a *Prepared) armPauseBudgetLocked(budget time.Duration, fire func()) {
	left := budget - a.pausedTotal
	if a.paused {
		left -= max(0, time.Since(a.pauseStarted))
	}
	if a.pauseTimer != nil {
		a.pauseTimer.Stop()
	}
	a.pauseTimer = time.AfterFunc(max(0, left), fire)
}

// resumeLocked ends a pause after every accepted question's answer and channel
// run finished, re-arming the decision timer with the preserved remaining time.
// fire receives the fresh decision generation. The caller holds the card lock
// and has already checked the card's identity/claim guards.
func (a *Prepared) resumeLocked(now time.Time, fire func(gen uint64)) (time.Time, bool) {
	if !a.paused || a.terminal || a.attempt != nil || a.questionSeq != a.acceptedSeq ||
		a.acceptedSeq != a.answeredSeq || len(a.channelRuns) != 0 {
		return time.Time{}, false
	}
	a.pausedTotal += max(0, now.Sub(a.pauseStarted))
	a.paused = false
	if a.pauseTimer != nil {
		a.pauseTimer.Stop()
		a.pauseTimer = nil
	}
	if a.decisionTimer != nil {
		a.decisionTimer.Stop()
	}
	a.decisionGen++
	gen := a.decisionGen
	a.decisionDeadline = now.Add(a.remaining).UTC()
	a.decisionTimer = time.AfterFunc(a.remaining, func() { fire(gen) })
	return a.decisionDeadline, true
}

// armStaleTimerLocked schedules the silent drafted-age refresh at the next
// whole-hour mark after CreatedAt (starting at staleAfter). fire refreshes the
// live card. The caller holds the card lock and has checked the claim guard.
func (a *Prepared) armStaleTimerLocked(createdAt time.Time, secret bool, staleAfter time.Duration, persistent bool, now time.Time, fire func()) {
	if a.staleTimer != nil {
		a.staleTimer.Stop()
		a.staleTimer = nil
	}
	if a.terminal || createdAt.IsZero() || secret || staleAfter <= 0 {
		return
	}
	age := now.Sub(createdAt)
	var fireAt time.Time
	if age < staleAfter {
		fireAt = createdAt.Add(staleAfter)
	} else {
		nextHours := int(age/time.Hour) + 1
		fireAt = createdAt.Add(time.Duration(nextHours) * time.Hour)
	}
	if !a.paused && !persistent && !a.decisionDeadline.IsZero() && !fireAt.Before(a.decisionDeadline) {
		return
	}
	a.staleTimer = time.AfterFunc(max(0, fireAt.Sub(now)), fire)
}
