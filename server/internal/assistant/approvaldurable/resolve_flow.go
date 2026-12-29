// Persona: layer application

package approvaldurable

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ResolvePort is what the resolve/terminal flow takes from the root. It extends
// ClarifyPort with the history, journal, burst and caller-finish effects that
// only the Service can perform. Both are local seams; the Host width test counts
// only an interface literally named Host.
type ResolvePort interface {
	ClarifyPort

	Durable() *Component
	AlreadyAnswered(id, status string, kept proto.Resolution) error
	// TerminalError builds the root's typed terminal receipt for a structured
	// ended reason (HTTP 410 code/reason/localized copy).
	TerminalError(notice cardbook.TerminalNotice) error

	JournalApplying(ctx context.Context, ix proto.Interaction) error
	KeepAlways(ix proto.Interaction, r proto.Resolution)

	RecordEndOccurrenceStrictBy(ix proto.Interaction, status, by string, kept *proto.Resolution) error
	RecordEndBy(id, status, by string, kept *proto.Resolution)
	JournalFinished(ctx context.Context, ix proto.Interaction, status, text string, finalized bool)
	// ClearCardNotice drops a transient coordination notice once its card ends
	// (#35658), so a later render never resurfaces it.
	ClearCardNotice(id string, createdAt time.Time)

	ChannelsEnded(ix proto.Interaction, kept *proto.Resolution)
	CardBurstResolved(ctx context.Context, ix proto.Interaction, kept proto.Resolution, status string)
	InteractionResolvedSoon(ctx context.Context, ix proto.Interaction, r proto.Resolution, status string)

	// FinishPending ends the card once its end was told, unless that was done.
	FinishPending(card *cardbook.Card)
}

// ResolveFlow is the stateless home of prepared-answer resolution and terminal
// publication. The exported alias follows the package's application-record
// convention.
type resolveFlow struct{}

// ResolveFlow is the root package's name for the resolve/terminal flow.
type ResolveFlow = resolveFlow

// AnswerPrepared claims an approval for answer r, rechecks and applies it through its operation, and tells what came
// of it. Clarification, a proxy's answer or a remembered grant is never an Allow. matches says whether a card is the
// one answered; standing that a standing authorization answers.
func (f ResolveFlow) AnswerPrepared(p ResolvePort, ctx context.Context, card *cardbook.Card,
	r proto.Resolution, remember, standing bool, matches func(proto.Interaction) bool) error {
	cards := p.Cards()
	// A caller that is gone for good cannot execute this card. Retire it before validating fields, so a delayed cleanup
	// never turns its stale Allow into a 502.
	if cards.CallerGone(card, matches) {
		if f.EndCtx(p, ctx, card, cardbook.NewEnding("cancelled", "caller_gone", "The caller stopped waiting; nothing was executed.").WhenCallerGone(matches)) {
			if notice := cards.Notice(card); notice != nil {
				return p.TerminalError(*notice) // what a concurrent click would replay
			}
			v := cards.Interaction(card)
			return fmt.Errorf("interaction %s is %w", v.ID, cardanswer.ErrNotPending)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	v := cards.Interaction(card)
	// A detachable command is the one approval a remembered Always may answer: before release its hook executes once
	// under the new rule; after it Apply only records that the call is covered, and grants nothing.
	if standing || r.Remembered && !v.Detachable {
		return errors.New("a standing or remembered authorization cannot approve a prepared card")
	}
	if !cardanswer.EditedAnswerAllowed(v, r, outboundtext.MaxMessageBytes) {
		return cardanswer.ErrInvalidEditedAnswer
	}
	if err := cardanswer.ValidateSenderSelection(v, r); err != nil {
		return err
	}
	if err := outboundvoice.ValidateVoiceGateResolution(v, r, cards.SourceFacts(card)); err != nil {
		return err
	}
	for _, field := range v.Fields {
		if r.Allow != nil && *r.Allow && !field.Optional && strings.TrimSpace(r.Values[field.Key]) == "" {
			return fmt.Errorf("%w: %w", cardanswer.ErrMissingField, i18n.Err("hub-hub.fill_in", i18n.Args{"field": field.Label}))
		}
	}
	r.Values = cardanswer.DeclaredValues(v, r.Values)
	r = cardanswer.Honest(v, r)
	var refuse error
	if r.UserAllowed() && p.Hello(ctx).Assistant.DRQuarantine {
		refuse = ErrDRQuarantined
	}
	res := cards.Decide(ctx, card, r, textfmt.CmpOr(cardanswer.EndedBy("", &r), db.EndedBy(ctx)), matches, refuse)
	switch res.Deciding() {
	case cardbook.DecideNot:
		return res.Err()
	case cardbook.DecideExpired:
		ClarifyFlow{}.WaitOver(p, card, res.Generation())
		return fmt.Errorf("interaction %s is %w", v.ID, cardanswer.ErrNotPending)
	case cardbook.DecideOver:
		if notice := res.Notice(); notice != nil {
			return p.TerminalError(*notice)
		}
		status, kept := res.First()
		return p.AlreadyAnswered(v.ID, status, kept)
	}
	d := res.Decision()
	end := f.carryOut(p, ctx, d, r)
	r = cards.Decided(d, end.status, end.report, end.text, end.r, end.notice, end.err)
	_ = f.Publish(p, card, end.status)
	if remember && end.err == nil && r.UserAllowed() {
		p.KeepAlways(d.Interaction(), r)
	}
	if end.notice != nil {
		return p.TerminalError(*end.notice)
	}
	return nil
}

// carried is what carrying a decision out came to: the history's status, the one its conversation is told, the words
// for that, and the receipt of an end with a reason of its own.
type carried struct {
	status, report, text string
	r                    proto.Resolution
	notice               *cardbook.TerminalNotice
	err                  error
}

func (f ResolveFlow) carryOut(p ResolvePort, ctx context.Context, d cardbook.Decision, r proto.Resolution) carried {
	ix, op, durable := d.Interaction(), d.Operation(), d.Durable()
	out := carried{status: cardanswer.EndStatus(r), r: r, text: textfmt.CmpOr(op.Unanswered, prompts.RenderSettingUnanswered())}
	out.report = out.status
	switch {
	case r.UserDenied():
		out.report, out.text = "denied", textfmt.CmpOr(op.Denied, "The user declined the change: nothing changed.")
		if note := outboundtext.SanitizeOwnerDenyNote(r.Message, cardpolicy.ClarifyQuestionRunes); note != "" {
			out.text += " Owner note: " + note
		}
		p.Durable().Finish(ctx, ix, durable, db.PreparedApprovalDenied)
		return out
	case !r.UserAllowed():
		if r.Allow != nil {
			// An assistant's or a supervisor's Allow is neither the owner's Allow nor their Deny.
			out.report, out.text = "cancelled", textfmt.CmpOr(op.Unanswered, "The approval ended without a fresh owner Allow; nothing changed.")
		}
		p.Durable().Finish(ctx, ix, durable, db.PreparedApprovalCancelled)
		return out
	}
	out.report = "resolved"
	applyCtx := ctx
	if caller := d.Caller(); !d.Clarified() && caller != nil {
		// Until it is asked about, the caller owns the apply and its going away means no change. After that the caller
		// has rightly returned, and the owner's action supplies the context.
		applyCtx = caller
		if err := caller.Err(); err != nil {
			out.status, out.report = "cancelled", "cancelled"
			out.r = proto.Resolution{Dismiss: true, Reason: "caller_gone"}
			out.text = fmt.Sprintf("The change was approved after its caller stopped waiting: nothing changed (%v).", err)
			out.notice = cardbook.TerminalNoticeFor(ix, out.status, out.r, nil)
			p.Durable().Finish(ctx, ix, durable, db.PreparedApprovalCancelled)
			return out
		}
	}
	if durable != nil && (durable.Private() || ix.Private) && r.Remembered {
		out.err = fmt.Errorf("%w: private approval requires a fresh owner decision", approvalops.ErrNotApplied)
	}
	if out.err == nil && durable != nil {
		out.err = p.Durable().Claim(ctx, ix, durable)
	}
	if out.err == nil && d.Clarified() {
		if err := p.JournalApplying(ctx, ix); err != nil {
			// An uncertain earlier apply may already have executed: that failure is kept as it is, and grants nothing.
			if out.err = err; !errors.Is(err, ErrExecutionUncertain) {
				out.err = fmt.Errorf("%w: the approval journal could not record execution: %v", approvalops.ErrNotApplied, err)
			}
		}
	}
	if out.err == nil {
		// The operation rechecks the current state immediately before its one apply.
		out.text, out.err = op.Apply(applyCtx, r)
	}
	if out.err == nil {
		p.Durable().Finish(ctx, ix, durable, db.PreparedApprovalCompleted)
		return out
	}
	// One classifier maps stale, withdrawn, not applied and uncertain to status, words, receipt and the row's end
	// (#35653, #35658).
	var code, reason, finish string
	var msg error
	out.status, out.report, out.r, out.text, code, reason, msg, finish, out.err = ClassifyPreparedApplyError(out.err, r, fleetview.EndedError)
	if code != "" {
		out.notice = &cardbook.TerminalNotice{ID: ix.ID, Status: out.status, Code: code, Reason: reason, Msg: msg, Kept: cardanswer.Redacted(ix, out.r)}
	}
	if finish != "" {
		p.Durable().Finish(ctx, ix, durable, finish)
	}
	return out
}

// usualEnd words an approval that ended without an answer.
func usualEnd(op approvalops.Operation, status string) string {
	if status == "expired" {
		return "The approval window ended before the owner answered; nothing was executed."
	}
	return textfmt.CmpOr(op.Unanswered, prompts.RenderSettingUnanswered())
}

// End ends an approval without an answer and tells it; false when it was answered, ended or replaced first, or e does
// not hold any more.
func (f ResolveFlow) End(p ResolvePort, card *cardbook.Card, e cardbook.Ending) bool {
	return f.EndCtx(p, context.Background(), card, e)
}

// EndCtx is End for a caller that waits for a question on its way only as long as ctx.
func (f ResolveFlow) EndCtx(p ResolvePort, ctx context.Context, card *cardbook.Card, e cardbook.Ending) bool {
	if !p.Cards().EndPrepared(ctx, card, e, usualEnd) {
		return false
	}
	_ = f.Publish(p, card, e.Status())
	return true
}

// EndApproval ends card if it is an approval. False means it is none, and the caller ends the card as any other; one
// that someone else is ending is theirs to tell.
func (f ResolveFlow) EndApproval(p ResolvePort, card *cardbook.Card, e cardbook.Ending) bool {
	if !p.Cards().IsApproval(card) {
		return false
	}
	f.End(p, card, e)
	return true
}

// Publish tells an approval's end once and hands its caller the result. The journal has the result before the card
// goes, so a restart cannot lose it.
func (f ResolveFlow) Publish(p ResolvePort, card *cardbook.Card, status string) error {
	pub, ok := p.Cards().Publish(card, status)
	if !ok {
		return nil
	}
	bg, ix, r := context.Background(), pub.Ix, pub.Result
	withdrawn := status == "cancelled" && r.Dismiss && r.Reason == proto.DismissedWithdrawn
	if pub.Op.Discard != nil {
		go pub.Op.Discard(bg, pub.Report)
	}
	p.ClearCardNotice(ix.ID, ix.CreatedAt)
	if pub.Durable != nil && !withdrawn {
		p.Durable().Finish(bg, ix, pub.Durable, TerminalState(pub.Report))
	}
	var kept *proto.Resolution
	if status != "expired" {
		told := cardanswer.Redacted(ix, r)
		kept = &told
	}
	by := pub.By
	if status == "expired" || by == "" {
		by = cardanswer.EndedBy(status, kept)
	}
	var historyErr error
	if !pub.Clarified {
		p.RecordEndBy(ix.ID, status, by, kept)
	} else {
		if historyErr = p.RecordEndOccurrenceStrictBy(ix, status, by, kept); historyErr != nil {
			p.Logf("record approval occurrence outcome: %v", historyErr)
		}
		switch {
		case !withdrawn:
			// The delivery retries an entry that is not final before it hands off or removes the result, so a failed history
			// write cannot leave a pending row without its journal.
			p.JournalFinished(bg, ix, pub.Report, pub.Text, historyErr == nil)
		case historyErr == nil:
			p.JournalAborted(bg, ix) // a withdrawn card is not a result to send back (#35551)
		}
	}
	if kept != nil {
		p.ChannelsEnded(ix, kept)
		p.CardBurstResolved(bg, ix, *kept, status)
		p.InteractionResolvedSoon(bg, ix, *kept, status)
	}
	p.Cards().Deliver(card, r)
	p.FinishPending(card)
	return historyErr
}

// Await waits for an approval's end, or for its caller to be let go with the card still pending. Every waiter hears
// the end; an auxiliary one, which only looks on, leaves without ending anything.
func (f ResolveFlow) Await(p ResolvePort, ctx context.Context, card *cardbook.Card, auxiliary bool) (proto.Resolution, error) {
	cards := p.Cards()
	wait := cards.AwaitPrepared(card)
	ended := func() (proto.Resolution, error) {
		r := cards.PreparedResult(card)
		p.FinishPending(card)
		return r, nil
	}
	over := func() bool {
		select {
		case <-wait.Resolved():
			return true
		default:
			return false
		}
	}
	// An end that is out counts before a release left closed by an earlier question.
	if over() {
		return ended()
	}
	select {
	case <-wait.Resolved():
		return ended()
	case <-wait.Let():
		if over() {
			return ended()
		}
		return proto.Resolution{}, ErrApprovalClarifying
	case <-ctx.Done():
	}
	settled, kept := cards.CallerLeft(card, auxiliary, p.Grace())
	if settled {
		<-wait.Resolved() // a claim made as the caller left wins: wait for what it came to
		return ended()
	}
	if kept {
		return proto.Resolution{Dismiss: true}, nil
	}
	f.End(p, card, cardbook.NewEnding("cancelled", "caller_gone", "The approval was cancelled before the owner answered; nothing changed."))
	return proto.Resolution{}, ctx.Err()
}
