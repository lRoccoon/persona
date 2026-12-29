package cardbook

import (
	"cmp"
	"context"
	"fmt"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/proto"
)

// Windows are the times an approval is waited for. Expire ends the wait numbered gen of a card; Refresh shows a card
// again as it gets old. Both run on their own, without Book's lock.
type Windows struct {
	first, retained, pause, stale time.Duration
	expire                        func(c *Card, gen uint64)
	overpaused                    func(c *Card)
	refresh                       func(c *Card)
}

// NewWindows is a first wait, the time a card is kept for the owner after it, how long questions may pause it in all,
// and the age from which a card says it is old.
func NewWindows(first, retained, pause, stale time.Duration, expire func(*Card, uint64), overpaused, refresh func(*Card)) Windows {
	return Windows{first: first, retained: retained, pause: pause, stale: stale, expire: expire, overpaused: overpaused, refresh: refresh}
}

// NewPrepared is operation op, which caller waits for. oneShot: nobody is left to talk about it with.
func NewPrepared(caller context.Context, op approvalops.Operation, oneShot bool) *Prepared {
	return &Prepared{op: op, caller: caller, release: make(chan struct{}), deliveries: map[string]clarifyDeliveryState{}, oneShot: oneShot}
}

// NewRetained is op after its caller let go of it: it waits for the owner until deadline.
func NewRetained(caller context.Context, op approvalops.Operation, durable *approvalops.Durable, deadline time.Time) *Prepared {
	a := NewPrepared(caller, op, false)
	a.durable, a.clarified, a.waiting, a.decisionDeadline = durable, true, true, deadline
	close(a.release)
	return a
}

// Persisted gives a the record it was stored as, before its card is registered.
func (a *Prepared) Persisted(d *approvalops.Durable) { a.durable = d }

// Operation is what the owner's answer carries out.
func (a *Prepared) Operation() approvalops.Operation { return a.op }

// LetGo reports whether a's caller was let go, so the owner's answer finds nobody waiting.
func (b *Book) LetGo(a *Prepared) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return a.clarified
}

// ReportAs has a's conversation told status when carrying it out works, instead of the usual word.
func (b *Book) ReportAs(a *Prepared, status string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a.reportStatus = status
}

// Refused ends a without a card.
func (a *Prepared) Refused(r proto.Resolution) {
	a.result, a.outcome = r, approvalops.Outcome{Text: r.Message}
}

// OneShot reports whether nobody is left to talk about a with.
func (a *Prepared) OneShot() bool { return a.oneShot }

// SourceFacts are the source facts an outgoing message was prepared from.
func (a *Prepared) sourceFacts() string {
	switch {
	case a == nil:
	case a.durable != nil:
		return outboundvoice.DurableSourceFacts(a.durable.Meta())
	case a.op.Durable != nil:
		return outboundvoice.DurableSourceFacts(a.op.Durable.Meta())
	}
	return ""
}

func (b *Book) armStaleLocked(c *Card, w Windows) {
	if a := c.prepared; a != nil && !c.claimed {
		a.armStaleTimerLocked(c.ix.CreatedAt, c.ix.Secret, w.stale, persistentProposal(c.ix), time.Now(), func() { w.refresh(c) })
	}
}

// Refresh is c as it is shown once it got older, and plans the next time.
func (b *Book) Refresh(c *Card, w Windows) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a := c.prepared; a == nil || a.terminal || c.claimed || !b.isCurrentLocked(c) {
		return proto.Interaction{}, false
	}
	b.armStaleLocked(c, w)
	return fleetstate.CloneInteraction(c.displayLocked()), true
}

// waitRetainedLocked starts the wait of a card registered for the owner only. One that waited before a restart keeps
// generation 0.
func (b *Book) waitRetainedLocked(c *Card, w Windows, again bool) {
	a := c.prepared
	if a == nil || a.terminal || c.claimed {
		return
	}
	if !again {
		a.decisionGen++
	}
	gen := a.decisionGen
	a.decisionTimer = time.AfterFunc(max(0, time.Until(a.decisionDeadline)), func() { w.expire(c, gen) })
	b.armStaleLocked(c, w)
}

// supersedeLocked claims the older proposal c takes the place of: one asked about, with the same token, in the same
// conversation. A question on its way to it finishes first (wait).
func (b *Book) supersedeLocked(c *Card) (*Card, <-chan struct{}) {
	if c.prepared == nil || c.prepared.oneShot || c.prepared.op.Replacement == "" {
		return nil, nil
	}
	for _, old := range b.cards {
		a := old.prepared
		if a == nil || !a.clarified || old.claimed || a.terminal || a.op.Replacement != c.prepared.op.Replacement ||
			old.ix.MachineID != c.ix.MachineID || old.ix.SessionID != c.ix.SessionID {
			continue
		}
		if a.attempt != nil {
			return nil, a.attempt.Done
		}
		a.reportStatus = "replaced"
		text := fmt.Sprintf("Newer approval %s replaced this proposal. Nothing changed; a decision on the fresh card is required.", c.ix.ID)
		old.endLocked("cancelled", proto.Resolution{Dismiss: true, Reason: "replaced"}, text)
		return old, nil
	}
	return nil, nil
}

// endLocked is the one way a prepared card gets its end: from here nobody else can answer or end it.
func (c *Card) endLocked(status string, r proto.Resolution, text string) {
	a := c.prepared
	c.claimed, a.terminal = true, true
	a.finalStatus, a.result, a.outcome = status, r, approvalops.Outcome{Text: text}
	c.resolution = &r
	c.resolvedLocked()
	a.stopTimersLocked()
}

// openPreparedLocked is c's operation while the card is pending and unanswered.
func (b *Book) openPreparedLocked(c *Card) *Prepared {
	if a := c.prepared; a != nil && !a.terminal && !c.claimed && b.isCurrentLocked(c) {
		return a
	}
	return nil
}

// ---- keeping an unanswered card for the owner ----

// Detaching is a card on its way out of its first wait. No question starts until Detached or KeepWaiting ends it.
type Detaching struct {
	card    *Card
	attempt *ClarifyAttempt
	gen     uint64
	ix      proto.Interaction
	durable bool
}

func (d Detaching) Interaction() proto.Interaction { return d.ix }
func (d Detaching) Durable() bool                  { return d.durable }

// DetachWait takes c out of the wait numbered gen, unless the wait is over or its caller gone. A question on its way
// finishes first.
func (b *Book) DetachWait(c *Card, gen uint64) (Detaching, bool) {
	for {
		d, wait, ok := b.detach(c, gen)
		if wait == nil {
			return d, ok
		}
		<-wait
	}
}

func (b *Book) detach(c *Card, gen uint64) (Detaching, <-chan struct{}, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.openPreparedLocked(c)
	if a == nil || a.oneShot || a.clarified || a.paused || a.decisionGen != gen || a.caller.Err() != nil {
		return Detaching{}, nil, false
	}
	if a.attempt != nil {
		return Detaching{}, a.attempt.Done, false
	}
	a.attempt = &ClarifyAttempt{Done: make(chan struct{}), First: true}
	return Detaching{card: c, attempt: a.attempt, gen: gen, ix: c.ix, durable: a.durable != nil}, nil, true
}

func (d Detaching) endLocked() {
	d.card.prepared.attempt = nil
	close(d.attempt.Done)
}

// KeepWaiting leaves the card in its first wait: it could not be kept, or the journal entry made for it was undone.
func (b *Book) KeepWaiting(d Detaching) {
	b.mu.Lock()
	defer b.mu.Unlock()
	d.endLocked()
}

// Detached keeps the card for the owner until deadline and lets its caller go (release, closed by the flow once the
// card was shown). ended says why it did not: the card ended or its wait was started again, rather than its caller
// going away. The detaching then still holds, for the flow to undo its journal entry before KeepWaiting.
func (b *Book) Detached(d Detaching, deadline time.Time, w Windows) (ix proto.Interaction, release chan struct{}, ok, ended bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, a := d.card, d.card.prepared
	if b.openPreparedLocked(c) == nil || a.decisionGen != d.gen {
		return proto.Interaction{}, nil, false, true
	}
	if a.caller.Err() != nil {
		return proto.Interaction{}, nil, false, false
	}
	d.endLocked()
	a.clarified, a.waiting = true, true
	c.ix.ExpiresAt, a.decisionDeadline = deadline, deadline
	if a.decisionTimer != nil {
		a.decisionTimer.Stop()
	}
	a.decisionGen++
	gen := a.decisionGen
	a.decisionTimer = time.AfterFunc(w.retained, func() { w.expire(c, gen) })
	b.armStaleLocked(c, w)
	return c.ix, a.release, true, false
}

// ---- the first wait ----

// StartWait starts c's first wait once it was recorded and announced. detach says the owner wrote meanwhile, so the
// wait numbered gen is to end at once.
func (b *Book) StartWait(c *Card, w Windows) (gen uint64, detach bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.openPreparedLocked(c)
	if a == nil || a.paused || a.clarified {
		return 0, false
	}
	if a.decisionTimer != nil {
		a.decisionTimer.Stop()
		a.decisionTimer = nil
	}
	if persistentProposal(c.ix) {
		a.decisionGen++
		return 0, false
	}
	if !c.ix.ExpiresAt.IsZero() {
		a.decisionDeadline = c.ix.ExpiresAt
	}
	if a.decisionDeadline.IsZero() {
		return 0, false
	}
	a.decisionGen++
	gen = a.decisionGen
	wait := max(0, time.Until(a.decisionDeadline))
	if !a.oneShot {
		wait = min(wait, a.op.InitialWaitOr(w.first))
	}
	a.decisionTimer = time.AfterFunc(wait, func() { w.expire(c, gen) })
	detach = !a.oneShot && a.ownerSpoke && c.ix.Detachable && c.orphaned == nil && a.caller.Err() == nil
	a.ownerSpoke = false
	return gen, detach
}

// WaitOver reports whether the wait numbered gen is still c's, now that its time is up. A resumable card whose hook
// just went away starts its grace period instead, and stays.
func (b *Book) WaitOver(c *Card, gen uint64, g Grace) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := c.prepared
	if a == nil || a.decisionGen != gen {
		return false
	}
	return !(c.ix.Resumable && a.durable == nil && !a.clarified && !c.claimed && b.isCurrentLocked(c) && a.caller.Err() != nil &&
		b.orphanLocked(c, g))
}

// PreparedWait is what an approval's caller waits on.
type PreparedWait struct{ resolved, release <-chan struct{} }

func (w PreparedWait) Resolved() <-chan struct{} { return w.resolved }

// Let is closed once the caller is let go with the card still pending.
func (w PreparedWait) Let() <-chan struct{} { return w.release }

// AwaitPrepared is what to wait for on c.
func (b *Book) AwaitPrepared(c *Card) PreparedWait {
	b.mu.Lock()
	defer b.mu.Unlock()
	return PreparedWait{resolved: c.resolvedLocked(), release: c.prepared.release}
}

// Result is c's operation as it ended for its caller; waiting says the card was kept for the owner instead.
func (a *Prepared) Result(b *Book) (out approvalops.Outcome, r proto.Resolution, waiting bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return a.outcome, a.result, a.waiting, a.err
}

// PreparedResult is Result for the operation of c.
func (b *Book) PreparedResult(c *Card) proto.Resolution {
	_, r, _, _ := c.prepared.Result(b)
	return r
}

// CallerLeft is an approval's caller going away: settled says an end is on its way to it, kept that the card stays for
// its hook to come back. auxiliary callers only looked on, and leave the card as it is.
func (b *Book) CallerLeft(c *Card, auxiliary bool, g Grace) (settled, kept bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := c.prepared
	if c.claimed || a.terminal {
		return true, false
	}
	return false, auxiliary || c.ix.Resumable && a.durable == nil && b.isCurrentLocked(c) && b.orphanLocked(c, g)
}

// ---- answering and ending an approval ----

// Decision is an owner's answer that won an approval.
type Decision struct {
	card      *Card
	op        *Prepared
	ix        proto.Interaction
	clarified bool
	caller    context.Context
}

func (d Decision) Interaction() proto.Interaction   { return d.ix }
func (d Decision) Clarified() bool                  { return d.clarified }
func (d Decision) Caller() context.Context          { return d.caller }
func (d Decision) Operation() approvalops.Operation { return d.op.op }
func (d Decision) Durable() *approvalops.Durable    { return d.op.durable }

// Deciding is what an answer to an approval found.
type Deciding = int

const (
	DecideWon     Deciding = iota // the answer is the approval's: carry it out, then Decided
	DecideOver                    // it ended before: Notice or First tells how
	DecideExpired                 // its time was up, though its timer was late
	DecideNot                     // Err says why; nothing changed
)

// DecideResult is the outcome of Decide.
type DecideResult struct {
	deciding Deciding
	decision Decision
	gen      uint64
	notice   *TerminalNotice
	status   string
	first    proto.Resolution
	err      error
}

func (r DecideResult) Deciding() Deciding { return r.deciding }
func (r DecideResult) Decision() Decision { return r.decision }
func (r DecideResult) Generation() uint64 { return r.gen }
func (r DecideResult) Err() error         { return r.err }

// Notice is the receipt of an end that has a reason of its own.
func (r DecideResult) Notice() *TerminalNotice { return r.notice }

// First is the status and answer that count instead, with secrets masked.
func (r DecideResult) First() (status string, kept proto.Resolution) { return r.status, r.first }

// Decide claims approval c for answer r by who. An end being published, and a question on its way, are waited for, so
// the answer finds what they came to. refuse is why the owner may not execute anything now, nil when they may.
func (b *Book) Decide(ctx context.Context, c *Card, r proto.Resolution, by string, matches func(proto.Interaction) bool, refuse error) DecideResult {
	for {
		out, wait := b.decide(c, r, by, matches, refuse)
		if wait == nil {
			return out
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return DecideResult{deciding: DecideNot, err: ctx.Err()}
		}
	}
}

func (b *Book) decide(c *Card, r proto.Resolution, by string, matches func(proto.Interaction) bool, refuse error) (DecideResult, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, ix := c.prepared, c.ix
	no := func(err error) (DecideResult, <-chan struct{}) {
		return DecideResult{deciding: DecideNot, err: err}, nil
	}
	switch {
	case c.handedToOwner && r.AnsweredBy == proto.AnsweredByAssistant:
		return no(cardanswer.ErrHandedToOwner)
	case a == nil || !matches(ix):
		return no(fmt.Errorf("interaction %s is %w", ix.ID, cardanswer.ErrNotPending))
	case b.openPreparedLocked(c) == nil:
		if a.terminal && c.resolved != nil {
			select {
			case <-c.resolved:
			default:
				return DecideResult{}, c.resolved // wait for the truth rather than tell a half-written end
			}
		}
		kept := r
		if c.resolution != nil {
			kept = *c.resolution
		}
		return DecideResult{deciding: DecideOver, notice: a.terminalErr, status: cmp.Or(a.finalStatus, cardanswer.EndStatus(kept)),
			first: cardanswer.Redacted(ix, kept)}, nil
	case a.attempt != nil:
		return DecideResult{}, a.attempt.Done
	}
	now, persistent := time.Now(), persistentProposal(ix)
	if a.detachedWaitElapsedLocked(persistent, now) || a.clarifiedElapsedLocked(persistent, now) || a.oneShotElapsedLocked(ix.ExpiresAt, persistent, now) {
		return DecideResult{deciding: DecideExpired, gen: a.decisionGen}, nil
	}
	if refuse != nil {
		return no(refuse)
	}
	c.claimLocked(r, by, false)
	a.terminal = true
	a.stopTimersLocked()
	return DecideResult{deciding: DecideWon, decision: Decision{card: c, op: a, ix: ix, clarified: a.clarified, caller: a.caller}}, nil
}

// Decided puts what carrying the decision out came to on its card.
func (b *Book) Decided(d Decision, status, report, text string, r proto.Resolution, notice *TerminalNotice, err error) proto.Resolution {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, a := d.card, d.op
	if c.ix.Detachable && d.clarified && r.UserAllowed() && err == nil {
		r.ApprovalID = c.ix.ID // a late Allow is a grant to continue, never leave to run the original call again
	}
	if err == nil && r.UserAllowed() {
		report = cmp.Or(a.reportStatus, report)
	}
	a.outcome, a.err, a.result = approvalops.Outcome{Text: text}, err, r
	a.finalStatus, a.reportStatus, a.terminalErr = status, report, notice
	c.resolution = &r
	c.answeredBy, c.answeredReason, c.expired = r.AnsweredBy, r.Reason, false
	return r
}

// CallerGone reports whether c's caller stopped waiting without a way to come back, so nothing can be executed.
func (b *Book) CallerGone(c *Card, matches func(proto.Interaction) bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.callerGoneLocked(matches)
}

func (c *Card) callerGoneLocked(matches func(proto.Interaction) bool) bool {
	a := c.prepared
	return a != nil && matches(c.ix) && !c.ix.Resumable && !a.clarified && a.caller != nil && a.caller.Err() != nil
}

// Ending is how an approval ends without an answer.
type Ending struct {
	status, report, text, by string
	r                        proto.Resolution
	only                     func(c *Card) bool
}

// NewEnding ends an approval with status (its history's), telling its caller text ("" for the usual words).
func NewEnding(status, reason, text string) Ending {
	return Ending{status: status, text: text, r: proto.Resolution{Dismiss: true, Reason: reason}}
}

// Status is the history's status of the end.
func (e Ending) Status() string { return e.status }

// By is who ended it, for the history, and Reported how its conversation is told.
func (e Ending) By(by string) Ending            { e.by = by; return e }
func (e Ending) Reported(status string) Ending  { e.report = status; return e }
func (e Ending) With(r proto.Resolution) Ending { e.r = r; return e }

// WhenWaitOver ends it only while the wait numbered gen is its wait and no question paused it.
func (e Ending) WhenWaitOver(gen uint64) Ending {
	e.only = func(c *Card) bool { return !c.prepared.paused && c.prepared.decisionGen == gen }
	return e
}

// WhenOverpaused ends it only once questions paused it for longer than budget.
func (e Ending) WhenOverpaused(budget time.Duration) Ending {
	e.only = func(c *Card) bool {
		a := c.prepared
		return a.paused && a.pausedTotal+max(0, time.Since(a.pauseStarted)) >= budget
	}
	return e
}

// UnlessKept leaves an approval whose turn was let go: a computer cannot take the decision away from the owner then.
func (e Ending) UnlessKept() Ending {
	e.only = func(c *Card) bool { return !c.ix.Detachable || !c.prepared.waiting }
	return e
}

// WhenCallerGone ends it only while CallerGone holds.
func (e Ending) WhenCallerGone(matches func(proto.Interaction) bool) Ending {
	e.only = func(c *Card) bool { return c.callerGoneLocked(matches) }
	return e
}

// EndPrepared ends approval c as e says, after a question on its way; false when it was ended, answered or replaced
// first, e does not hold, or ctx ended. usual words the end when e does not.
func (b *Book) EndPrepared(ctx context.Context, c *Card, e Ending, usual func(op approvalops.Operation, status string) string) bool {
	for {
		won, wait := b.endPrepared(c, e, usual)
		if wait == nil {
			return won
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return false
		}
	}
}

func (b *Book) endPrepared(c *Card, e Ending, usual func(approvalops.Operation, string) string) (bool, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.openPreparedLocked(c)
	if a == nil {
		return false, nil
	}
	if a.attempt != nil {
		return false, a.attempt.Done
	}
	if e.only != nil && !e.only(c) {
		return false, nil
	}
	if e.text == "" {
		e.text = usual(a.op, e.status)
	}
	if e.by != "" {
		c.endedBy = e.by
	}
	if e.report != "" {
		a.reportStatus = e.report
	}
	c.expired = e.status == "expired"
	a.terminalErr = TerminalNoticeFor(c.ix, e.status, e.r, nil)
	c.endLocked(e.status, e.r, e.text)
	return true, nil
}

// IsApproval reports whether c is an approval, which its own flow ends.
func (b *Book) IsApproval(c *Card) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.prepared != nil
}

// Notice is the receipt of c's end.
func (b *Book) Notice(c *Card) *TerminalNotice {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.prepared == nil {
		return nil
	}
	return c.prepared.terminalErr
}

// SourceFacts are the source facts approval c was prepared from.
func (b *Book) SourceFacts(c *Card) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.prepared.sourceFacts()
}

// SourceFactsOf is SourceFacts for the card pending under id.
func (b *Book) SourceFactsOf(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.cards[id]; c != nil {
		return c.prepared.sourceFacts()
	}
	return ""
}

// Publication is an approval's end, taken once by whoever tells it.
type Publication = publication

type publication struct {
	Ix        proto.Interaction
	Op        approvalops.Operation
	Durable   *approvalops.Durable
	Result    proto.Resolution
	Text      string
	Report    string
	By        string
	Clarified bool
	card      *Card
}

// Publish takes c's end to be told; false when someone took it.
func (b *Book) Publish(c *Card, status string) (*Publication, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := c.prepared
	if a == nil || a.finished {
		return nil, false
	}
	a.finished = true
	a.finalStatus = cmp.Or(a.finalStatus, status)
	if status == "expired" && !a.clarified {
		// The call still waits, so its result is the one place that names the card; a clarified one is told by its journal.
		a.outcome.Text = cardpolicy.ApprovalResultTextWithSummary(c.ix.ID, status, cardpolicy.SafeInteractionSummary(c.ix), a.outcome.Text)
	}
	return &Publication{Ix: c.ix, Op: a.op, Durable: a.durable, Result: a.result, Text: a.outcome.Text, Report: cmp.Or(a.reportStatus, status),
		By: c.endedBy, Clarified: a.clarified, card: c}, true
}

// SendApproval is an open approval of an outgoing message; kept says its caller was let go.
type SendApproval struct {
	ix      proto.Interaction
	durable *approvalops.Durable
	kept    bool
}

func (s SendApproval) Interaction() proto.Interaction { return s.ix }
func (s SendApproval) Durable() *approvalops.Durable  { return s.durable }
func (s SendApproval) Kept() bool                     { return s.kept }

// SendApprovals are the open approvals of messages to be sent by tool.
func (b *Book) SendApprovals(tool string) []SendApproval {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []SendApproval
	for _, c := range b.cards {
		if a := c.prepared; a != nil && c.ix.ToolName == tool && !a.terminal && !c.claimed {
			out = append(out, SendApproval{ix: c.ix, durable: cmp.Or(a.durable, a.op.Durable), kept: a.waiting || a.clarified})
		}
	}
	return out
}

// NoteOnApproval runs note while approval id, of the occurrence created at at, is open, and is the card as it is shown
// then. note must not call Book.
func (b *Book) NoteOnApproval(id string, at time.Time, note func()) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || !c.isOccurrence(at) || b.openPreparedLocked(c) == nil {
		return proto.Interaction{}, false
	}
	note()
	return c.displayLocked(), true
}
