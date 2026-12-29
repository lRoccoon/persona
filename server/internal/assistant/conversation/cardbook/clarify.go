package cardbook

import (
	"context"
	"errors"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrCannotAsk: the card is no approval that can be asked about, or it ended.
var ErrCannotAsk = errors.New("this approval cannot take a question")

// ErrQuestionReused: the same client message ID came with another question.
var ErrQuestionReused = errors.New("client_msg_id was already used for a different question")

// Question is the owner's question about an approval, by the client message it came as.
type Question struct{ id, text, origin string }

// NewQuestion is text, sent as client message id from origin.
func NewQuestion(id, text, origin string) Question {
	return Question{id: id, text: text, origin: origin}
}

// Asking is a question on its way to the conversation. Nothing else changes the approval until Asked.
type Asking struct {
	card    *Card
	attempt *ClarifyAttempt
	ix      proto.Interaction
	until   time.Time
}

func (a Asking) Interaction() proto.Interaction { return a.ix }

// First reports that the approval's caller still waits: the question lets it go.
func (a Asking) First() bool { return a.attempt.First }

// KeptUntil is the deadline of a card kept for the owner that nobody asked about yet; zero for any other.
func (a Asking) KeptUntil() time.Time { return a.until }

// AskResult is what Ask found.
type AskResult struct {
	asking Asking
	card   *Card
	gen    uint64
	state  int
}

const (
	askGo = iota
	askSent
	askLate
)

func (r AskResult) Asking() Asking { return r.asking }

// Sent reports that this very question was delivered before.
func (r AskResult) Sent() bool { return r.state == askSent }

// Late is the wait that is over though its timer was late: it is to be ended, and the question refused.
func (r AskResult) Late() (c *Card, gen uint64, late bool) { return r.card, r.gen, r.state == askLate }

// Ask takes q for the approval pending under id, of the occurrence created at at when that is given. Another question
// on its way is waited for; the same one again gets its outcome.
func (b *Book) Ask(ctx context.Context, id string, q Question, at *time.Time) (AskResult, error) {
	for {
		out, running, err := b.ask(id, q, at)
		if running == nil {
			return out, err
		}
		select {
		case <-running.Done:
		case <-ctx.Done():
			return AskResult{}, ctx.Err()
		}
		if running.ClientMsgID == q.id {
			if running.Text != q.text || running.OriginKey != q.origin {
				return AskResult{}, ErrQuestionReused
			}
			return AskResult{state: askSent}, running.Err
		}
	}
}

func (b *Book) ask(id string, q Question, at *time.Time) (AskResult, *ClarifyAttempt, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || at != nil && !c.isOccurrence(*at) || c.prepared == nil || !c.ix.CanClarify {
		return AskResult{}, nil, ErrCannotAsk
	}
	a := c.prepared
	if old, ok := a.deliveries[q.id]; ok {
		if old.Text != q.text || old.OriginKey != q.origin {
			return AskResult{}, nil, ErrQuestionReused
		}
		return AskResult{state: askSent}, nil, nil
	}
	if a.terminal || c.claimed {
		return AskResult{}, nil, ErrCannotAsk
	}
	if a.attempt != nil {
		return AskResult{}, a.attempt, nil
	}
	if now, persistent := time.Now(), persistentProposal(c.ix); a.detachedWaitElapsedLocked(persistent, now) || a.clarifiedElapsedLocked(persistent, now) {
		return AskResult{state: askLate, card: c, gen: a.decisionGen}, nil, nil
	}
	out := Asking{card: c, ix: c.ix, attempt: &ClarifyAttempt{Done: make(chan struct{}), First: !a.clarified, ClientMsgID: q.id, Text: q.text, OriginKey: q.origin}}
	if c.ix.Detachable && a.waiting && a.questionSeq == 0 {
		out.until = a.decisionDeadline
	}
	a.attempt = out.attempt
	return AskResult{asking: out}, nil, nil
}

// Sending marks that the question is being sent: a turn that starts from now may be its answer.
func (b *Book) Sending(a Asking) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a.attempt.Sending = true
}

// Asked is how a question ended.
type Asked = asked

type asked struct {
	Err     error
	Ix      proto.Interaction
	Show    *proto.Interaction // the card with its new deadline
	Release chan struct{}      // the caller to let go
}

// Asked ends a question: it reached the conversation, whose run answers it on a channel, or failed with err. An
// accepted question pauses the approval until its answer is in. Whether the session is on a turn is read under the
// same hold: a turn that ends in between would otherwise leave the approval paused for good.
func (b *Book) Asked(a Asking, run string, err error, sessions Sessions, w Windows) Asked {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, p, at := a.card, a.card.prepared, a.attempt
	open := !p.terminal && !c.claimed && b.isCurrentLocked(c)
	if err == nil && !open {
		err = ErrCannotAsk
	}
	out := Asked{Err: err}
	if err == nil {
		if at.First && !p.clarified {
			out.Release = p.release
		}
		before := p.acceptedSeq
		p.clarified = true
		p.questionSeq++
		p.acceptedSeq = p.questionSeq
		var onTurn bool
		sessions.Read(func(states SessionStates) { onTurn = states.OnTurn(c.ix.MachineID, c.ix.SessionID) })
		switch {
		case at.TurnEnded:
			p.turnActive, p.answeredSeq = false, max(p.answeredSeq, p.acceptedSeq)
		case at.TurnStarted, onTurn && !p.turnActive && p.answeredSeq == before:
			// A headless session stays working from the tool call into the answer, with no stop in between.
			p.turnActive, p.turnSeq = true, p.acceptedSeq
		}
		p.deliveries[at.ClientMsgID] = clarifyDeliveryState{Text: at.Text, OriginKey: at.OriginKey}
		if run != "" {
			if p.channelRuns == nil {
				p.channelRuns = map[string]bool{}
			}
			p.channelRuns[run] = true
		}
		paused := b.pauseLocked(c, w)
		b.armStaleLocked(c, w)
		if paused {
			shown := c.ix
			out.Show = &shown
		}
	}
	at.Err, p.attempt = err, nil
	if open && b.resumeLocked(c, w) {
		shown := c.ix
		out.Show = &shown
	}
	close(at.Done)
	out.Ix = c.ix
	return out
}

func (b *Book) pauseLocked(c *Card, w Windows) bool {
	until, ok := c.prepared.pauseLocked(c.ix.ExpiresAt, time.Now(), w.pause)
	if ok {
		c.ix.ExpiresAt = until
		c.prepared.armPauseBudgetLocked(w.pause, func() { w.overpaused(c) })
	}
	return ok
}

// resumeLocked goes on with c's wait once every accepted question was answered.
func (b *Book) resumeLocked(c *Card, w Windows) bool {
	if c.claimed || !b.isCurrentLocked(c) {
		return false
	}
	until, ok := c.prepared.resumeLocked(time.Now(), func(gen uint64) { w.expire(c, gen) })
	if ok {
		c.ix.ExpiresAt = until
	}
	return ok
}

// TurnStarted gives the turn session started the questions accepted before it.
func (b *Book) TurnStarted(machine, session string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cards {
		a := c.prepared
		if a == nil || a.terminal || c.ix.MachineID != machine || c.ix.SessionID != session {
			continue
		}
		if a.attempt != nil && a.attempt.Sending && a.answeredSeq == a.acceptedSeq {
			a.attempt.TurnStarted, a.attempt.TurnEnded = true, false
		}
		if a.clarified && a.acceptedSeq != a.answeredSeq {
			a.turnActive, a.turnSeq = true, a.acceptedSeq
		}
	}
}

// TurnEnded counts the questions of session's turn as answered; the cards whose wait goes on, to be shown.
func (b *Book) TurnEnded(machine, session string, w Windows) []proto.Interaction {
	b.mu.Lock()
	defer b.mu.Unlock()
	var resumed []proto.Interaction
	for _, c := range b.cards {
		a := c.prepared
		if a == nil || a.terminal || c.ix.MachineID != machine || c.ix.SessionID != session {
			continue
		}
		if a.attempt != nil && a.attempt.Sending && a.attempt.TurnStarted {
			a.attempt.TurnEnded = true
		}
		if !a.clarified || !a.turnActive {
			continue
		}
		a.turnActive, a.answeredSeq = false, max(a.answeredSeq, a.turnSeq)
		if b.resumeLocked(c, w) {
			resumed = append(resumed, c.ix)
		}
	}
	return resumed
}

// RunEnded ends channel run run, which answered a question about card id; the card when its wait goes on.
func (b *Book) RunEnded(id, run string, w Windows) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || c.prepared == nil {
		return proto.Interaction{}, false
	}
	delete(c.prepared.channelRuns, run)
	return c.ix, b.resumeLocked(c, w)
}

// NudgeBefore is the deadline the owner of ix is reminded before; false when it is answered, ending or paused.
func (b *Book) NudgeBefore(ix proto.Interaction) (time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[ix.ID]
	if c == nil {
		return ix.ExpiresAt, true // the hub, asked just before, holds it
	}
	a := c.prepared
	return c.ix.ExpiresAt, !c.claimed && c.resolution == nil && (a == nil || !a.terminal && !a.paused)
}

// FirstWait is an approval still in its first wait, numbered gen.
type FirstWait struct {
	card *Card
	gen  uint64
}

func (f FirstWait) Card() *Card        { return f.card }
func (f FirstWait) Generation() uint64 { return f.gen }

// OwnerSpoke is the owner writing in session: the approvals whose first wait is to end, so the turn is free for what
// they wrote. One that is still being announced ends its wait as soon as that starts. on compares computers.
func (b *Book) OwnerSpoke(session string, on func(machine string) bool) []FirstWait {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []FirstWait
	for _, c := range b.cards {
		a := b.openPreparedLocked(c)
		if a == nil || c.ix.SessionID != session || !c.ix.Detachable || a.clarified || a.paused || c.orphaned != nil ||
			a.caller.Err() != nil || !on(c.ix.MachineID) {
			continue
		}
		if a.decisionGen == 0 {
			a.ownerSpoke = true
		} else {
			out = append(out, FirstWait{card: c, gen: a.decisionGen})
		}
	}
	return out
}

// AskedReplacement reports whether approval id was asked about, still waits, and makes way for replacement.
func (b *Book) AskedReplacement(id, replacement string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if id == "" || replacement == "" || c == nil {
		return false
	}
	a := b.openPreparedLocked(c)
	return a != nil && a.clarified && a.questionSeq > 0 && a.op.Replacement == replacement
}

// ---- taking an approval back ----

// Withdrawing is what taking approval id back found.
type Withdrawing = int

const (
	WithdrawNone    Withdrawing = iota // no approval is pending under the ID
	WithdrawSettled                    // it was answered or ended: Wait tells when that is out
	WithdrawWait                       // something changes it right now: Wait, then try again
	WithdrawEngaged                    // the owner is asking about it: it is theirs
	WithdrawHeld                       // it is held for the caller: WithdrawNow or KeepAsked
)

// Withdrawal is approval id held by the conversation that takes it back.
type Withdrawal struct {
	found   Withdrawing
	card    *Card
	fence   *ClarifyAttempt
	ix      proto.Interaction
	durable bool
	wait    <-chan struct{}
}

func (w Withdrawal) Found() Withdrawing             { return w.found }
func (w Withdrawal) Interaction() proto.Interaction { return w.ix }
func (w Withdrawal) Durable() bool                  { return w.durable }
func (w Withdrawal) Wait() <-chan struct{}          { return w.wait }

// HoldToWithdraw keeps everyone else off approval id while its record is withdrawn.
func (b *Book) HoldToWithdraw(id string) Withdrawal {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || c.prepared == nil {
		return Withdrawal{}
	}
	a := c.prepared
	out := Withdrawal{card: c, ix: c.ix, durable: a.durable != nil}
	switch {
	case a.terminal || c.claimed:
		out.found, out.wait = WithdrawSettled, c.resolved
	case a.attempt != nil && a.attempt.ClientMsgID == "" && a.attempt.Text == "":
		out.found, out.wait = WithdrawWait, a.attempt.Done
	case a.attempt != nil || a.paused || a.turnActive || a.questionSeq > a.answeredSeq || a.acceptedSeq > a.answeredSeq || len(a.channelRuns) > 0:
		out.found = WithdrawEngaged
	default:
		out.fence = &ClarifyAttempt{Done: make(chan struct{})}
		out.found, a.attempt = WithdrawHeld, out.fence
	}
	return out
}

// KeepAsked lets the approval go again: it could not be withdrawn.
func (b *Book) KeepAsked(w Withdrawal) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if w.card.prepared.attempt == w.fence {
		w.card.prepared.attempt = nil
	}
	close(w.fence.Done)
}

// WithdrawNow ends the held approval as withdrawn, telling its caller text.
func (b *Book) WithdrawNow(w Withdrawal, text string) *Card {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, a := w.card, w.card.prepared
	if a.attempt == w.fence {
		a.attempt = nil
	}
	r := proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn}
	a.reportStatus, c.endedBy = "cancelled", db.EndedByWithdrawn
	a.terminalErr = TerminalNoticeFor(c.ix, "cancelled", r, nil)
	c.endLocked("cancelled", r, text)
	close(w.fence.Done)
	return c
}

// ---- closing what a restart left ----

// Recovering is what closing a journaled approval found.
type Recovering = int

const (
	RecoverAbsent    Recovering = iota // no such card is pending: absent closed its record
	RecoverPrepared                    // it is a live approval: end it as any other
	RecoverInstalled                   // it was claimed with the journaled end: publish it
)

// ErrBeingAnswered: the owner's answer to the card is not written yet; closing it is tried again later.
var ErrBeingAnswered = errors.New("the card has an owner claim still finalizing")

// Recover gives card id the end its journal tells. absent closes the record of a card that is not pending, under the
// same hold: a restore reads the record under it too, and cannot bring back what is being closed. It must not call Book.
func (b *Book) Recover(id string, isIt func(proto.Interaction) bool, status, report, by, text string, r proto.Resolution, absent func() error) (*Card, proto.Interaction, Recovering, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || !isIt(c.ix) {
		return nil, proto.Interaction{}, RecoverAbsent, absent()
	}
	if c.claimed {
		return nil, proto.Interaction{}, RecoverAbsent, ErrBeingAnswered
	}
	if c.prepared != nil {
		return c, c.ix, RecoverPrepared, nil
	}
	c.prepared = &Prepared{clarified: true, reportStatus: report}
	c.endedBy, c.expired = by, status == "expired"
	c.endLocked(status, r, text)
	return c, c.ix, RecoverInstalled, nil
}

// SavedExpiry is approval c with its stored record, for moving the record's deadline.
func (b *Book) SavedExpiry(c *Card) (ix proto.Interaction, d approvalops.Durable, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.prepared == nil || c.prepared.durable == nil {
		return proto.Interaction{}, approvalops.Durable{}, false
	}
	return c.ix, *c.prepared.durable, true
}

// ExpirySaved keeps the record as it was stored with its new deadline.
func (b *Book) ExpirySaved(c *Card, d *approvalops.Durable) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.prepared != nil && c.prepared.durable != nil {
		c.prepared.durable = d
	}
}
