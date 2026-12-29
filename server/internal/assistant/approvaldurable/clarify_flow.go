// Persona: layer application

package approvaldurable

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrApprovalClarifying is the non-final wait outcome: the original tool call returns while the card stays pending
// for the owner's answer.
var ErrApprovalClarifying = errors.New("approval is clarifying")

// This file is what happens around a question on an approval, and around keeping an unanswered one for the owner:
// the journal, the message to the conversation and what the apps are shown. What the card itself goes through is
// decided by cardbook.

// ClarifyPort is what the approval flows take from the root: the cards, and the journal, deadline and notification
// effects. None of them runs under the cards' lock.
type ClarifyPort interface {
	platform.Base

	Cards() *cardbook.Book
	// SessionList is read by the cards under their lock.
	SessionList() cardbook.Sessions
	// Windows are the times an approval is waited for, with what ends them.
	Windows() cardbook.Windows
	// Grace keeps an approval whose hook went away.
	Grace() cardbook.Grace

	WaitingWindow() time.Duration
	PauseBudget() time.Duration
	DispatchConversationScheduled(ctx context.Context, machine, session string) bool

	StartApprovalJournal(ctx context.Context, ix proto.Interaction, waitingUntil time.Time) error
	UpdateInteractionDeadline(ctx context.Context, id string, createdAt time.Time, deadline time.Time) error
	UpdatePreparedExpiry(ctx context.Context, card *cardbook.Card, deadline time.Time) error
	JournalAborted(ctx context.Context, ix proto.Interaction)

	JournalStarted(ctx context.Context, ix proto.Interaction) error
	PrepareClarifySend(ctx context.Context, ix proto.Interaction, text, clientMsgID, cardID string, origin *ClarificationOrigin) (ClarifySend, error)
	UserSpoke(ctx context.Context, machine, session string)
	JustMeSent(machine, session string)
	SameMachine(a, b string) bool
	RandomHex(n int) string
	RelayInDoubt(err error) bool

	ShowCard(ix proto.Interaction)
	ArmPendingReminder(ix proto.Interaction)
}

// ClarifySend is one prepared question delivery: the root builds the wire params
// (which stay out of the durable package) and sends them. StartRun launches the
// Feishu channel watcher when a run was built and the delivery is accepted.
type ClarifySend interface {
	Send(ctx context.Context) error
	StartRun()
	RunID() string
}

// ClarifyFlow is the stateless home of the clarification orchestration. The
// exported alias follows the package's application-record convention.
type clarifyFlow struct{}

// ClarifyFlow is the root package's name for the clarification flow.
type ClarifyFlow = clarifyFlow

// KeepForOwner moves an unanswered card out of the first wait numbered gen and keeps it for the owner. False means it
// ends as it would have: it cannot be kept, or its caller is gone.
func (f ClarifyFlow) KeepForOwner(p ClarifyPort, card *cardbook.Card, gen uint64, onExpiry bool) bool {
	ctx, cards := context.Background(), p.Cards()
	// A scheduled task's own conversation has nobody present to continue the turn between rounds: its card expires at
	// the first window rather than make every later round find the conversation busy.
	if ix, ok := cards.Current(card); ok && ix.Detachable && p.DispatchConversationScheduled(ctx, ix.MachineID, ix.SessionID) {
		return false
	}
	d, ok := cards.DetachWait(card, gen)
	if !ok {
		return false
	}
	ix, deadline := d.Interaction(), time.Now().Add(p.WaitingWindow()).UTC()
	var waitingUntil time.Time
	if ix.Resumable && (ix.Detachable || d.Durable()) {
		waitingUntil = deadline
	}
	err := p.StartApprovalJournal(ctx, ix, waitingUntil)
	if err == nil {
		if err = p.UpdateInteractionDeadline(ctx, ix.ID, ix.CreatedAt, deadline); err == nil && d.Durable() {
			err = p.UpdatePreparedExpiry(ctx, card, deadline)
		}
		if err != nil {
			p.JournalAborted(ctx, ix) // a start that failed left no entry; one that did not is balanced here
		}
	}
	if err != nil {
		cards.KeepWaiting(d)
		if onExpiry {
			p.Logf("approval %s: could not keep the unanswered card waiting, it expires: %v", ix.ID, err)
		} else {
			p.Logf("approval %s: could not detach waiting card on owner message, keeping initial wait: %v", ix.ID, err)
		}
		return false
	}
	shown, release, kept, ended := cards.Detached(d, deadline, p.Windows())
	if !kept {
		// The card is still held, so an answer cannot have the journal say it applies while this entry is taken back.
		p.JournalAborted(ctx, ix)
		cards.KeepWaiting(d)
		return ended // ended or superseded meanwhile: nothing more to do; its caller gone: it expires as before
	}
	p.ShowCard(shown) // the apps keep the card, with its new deadline
	p.ArmPendingReminder(shown)
	close(release)
	return true
}

// WaitOver is the end of the wait numbered gen of a card.
func (f ClarifyFlow) WaitOver(p ResolvePort, card *cardbook.Card, gen uint64) {
	if !p.Cards().WaitOver(card, gen, p.Grace()) || f.KeepForOwner(p, card, gen, true) {
		return
	}
	ResolveFlow{}.End(p, card, cardbook.NewEnding("expired", "", "").WhenWaitOver(gen))
}

// PausedTooLong ends a card whose questions paused it for as long as they may.
func (f ClarifyFlow) PausedTooLong(p ResolvePort, card *cardbook.Card) {
	ResolveFlow{}.End(p, card, cardbook.NewEnding("expired", "", "").WhenOverpaused(p.PauseBudget()))
}

// StartWait starts a card's first wait after it was registered and announced.
func (f ClarifyFlow) StartWait(p ClarifyPort, card *cardbook.Card) {
	if gen, detach := p.Cards().StartWait(card, p.Windows()); detach {
		go f.KeepForOwner(p, card, gen, false)
	}
}

// OwnerSpoke frees the turn of session for what the owner just wrote there: approvals in their first wait are kept for
// the owner instead. It never blocks or fails the owner's message.
func (f ClarifyFlow) OwnerSpoke(p ClarifyPort, machine, session string) {
	if machine == "" || session == "" {
		return
	}
	for _, w := range p.Cards().OwnerSpoke(session, func(m string) bool { return m == machine || p.SameMachine(m, machine) }) {
		go f.KeepForOwner(p, w.Card(), w.Generation(), false)
	}
}

// ClarifyAt delivers verbatim owner text to the exact originating conversation.
func (f ClarifyFlow) ClarifyAt(p ResolvePort, ctx context.Context, id, text, clientMsgID string, origin *ClarificationOrigin, expected *time.Time) error {
	if err := ValidateClarifyQuestion(text); err != nil {
		return err
	}
	if clientMsgID == "" {
		clientMsgID = "approval-question-" + id + "-" + p.RandomHex(6)
	}
	res, err := p.Cards().Ask(ctx, id, cardbook.NewQuestion(clientMsgID, text, ClarificationOriginKey(origin)), expected)
	if err != nil || res.Sent() {
		return err
	}
	if card, gen, late := res.Late(); late {
		f.WaitOver(p, card, gen)
		return cardbook.ErrCannotAsk
	}
	asking := res.Asking()
	ix, keptUntil := asking.Interaction(), asking.KeptUntil()
	if asking.First() {
		if err := p.JournalStarted(ctx, ix); err != nil {
			return f.asked(p, asking, nil, err)
		}
	}
	// Validate the exact destination before changing expiry or releasing the tool. A missing or ended conversation is
	// refused; there is no main-chat fallback.
	send, err := p.PrepareClarifySend(ctx, ix, text, clientMsgID, id, origin)
	if err != nil {
		return f.asked(p, asking, nil, err)
	}
	// A question needs process-local turn and pause state. Clear the wait marker before sending it, and restore it
	// after a definite rejection.
	if !keptUntil.IsZero() {
		if err := p.JournalStarted(ctx, ix); err != nil {
			return f.asked(p, asking, nil, err)
		}
	}
	p.UserSpoke(ctx, ix.MachineID, ix.SessionID)
	if ix.Private {
		p.JustMeSent(ix.MachineID, ix.SessionID) // the answer's turn is Just me too, though the first one may be over
	}
	p.Cards().Sending(asking)
	if err = send.Send(ctx); err != nil && !p.RelayInDoubt(err) {
		if !keptUntil.IsZero() {
			err = errors.Join(err, p.StartApprovalJournal(context.Background(), ix, keptUntil))
		}
		return f.asked(p, asking, nil, err)
	}
	if err != nil {
		// It may have been accepted. Going back to a blocked tool call could strand the message behind it, so the card
		// counts as asked and the stable message ID deduplicates a retry.
		p.Logf("approval %s: question delivery outcome uncertain; retaining the pending card: %v", id, err)
	}
	return f.asked(p, asking, send, nil)
}

// asked ends a question and tells what it changed.
func (f ClarifyFlow) asked(p ClarifyPort, asking cardbook.Asking, send ClarifySend, err error) error {
	run := ""
	if send != nil {
		run = send.RunID()
	}
	out := p.Cards().Asked(asking, run, err, p.SessionList(), p.Windows())
	if out.Show != nil {
		p.ShowCard(*out.Show)
	}
	if out.Err != nil {
		if asking.First() {
			p.JournalAborted(context.Background(), out.Ix)
		}
		return out.Err
	}
	send.StartRun()
	if out.Release != nil {
		close(out.Release)
	}
	f.OwnerSpoke(p, out.Ix.MachineID, out.Ix.SessionID)
	return nil
}

// TurnEnded counts the questions of a finished turn as answered and shows every card whose wait goes on.
func (f ClarifyFlow) TurnEnded(p ClarifyPort, machine, session string) {
	for _, ix := range p.Cards().TurnEnded(machine, session, p.Windows()) {
		p.ShowCard(ix)
	}
}

// ChannelEnded goes on with the wait once a channel's answer was delivered or its failure reported. Other answers on
// their way keep holding it.
func (f ClarifyFlow) ChannelEnded(p ClarifyPort, id, runID string) {
	if ix, resumed := p.Cards().RunEnded(id, runID, p.Windows()); resumed {
		p.ShowCard(ix)
	}
}
