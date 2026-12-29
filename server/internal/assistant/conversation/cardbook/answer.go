package cardbook

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/actionbatchhost"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Answers only the owner, on a device that may, can give. The routes tell them apart by these values, so there is one of
// each.
var (
	ErrOwnerOnly     = i18n.Err("assistant-owner_only_cards.refused")
	ErrOwnerOutbound = i18n.Err("assistant-standing_authorizations.full_access")
	// ErrHandoffElsewhere: an approval of a hand-off card that did not come from a device the hub vouched for.
	ErrHandoffElsewhere = i18n.Err("hub-secret_handoff.approve_elsewhere")
	// ErrSecretRunEnv: an approval of an env delivery password card whose client did not prove it showed the env warning.
	ErrSecretRunEnv  = i18n.Err("assistant-secret_run.env_elsewhere")
	errStandingLocal = fmt.Errorf("standing authorizations require a hook-waited card")
)

// Answerer is who answers a card, and which occurrence of it they saw.
type Answerer struct {
	by         string
	approver   *assistantwire.HandoffApprover
	standing   bool
	supervisor bool
	facts      string
	saves      func(proto.Interaction) bool
	matches    func(proto.Interaction) bool
}

// NewAnswerer is by, as the history keeps it (interactions.ended_by); matches says whether a card is the one answered.
func NewAnswerer(by string, matches func(proto.Interaction) bool) Answerer {
	return Answerer{by: by, matches: matches}
}

// On is the device the hub vouched for, which may approve a hand-off.
func (a Answerer) On(approver *assistantwire.HandoffApprover) Answerer {
	a.approver = approver
	return a
}

// Standing answers under a standing authorization, saved together with its answer.
func (a Answerer) Standing(on bool) Answerer { a.standing = on; return a }

// Supervising answers as the supervisor of the agent that asked.
func (a Answerer) Supervising(on bool) Answerer { a.supervisor = on; return a }

// Knowing gives the source facts an outgoing message is checked against.
func (a Answerer) Knowing(facts string) Answerer { a.facts = facts; return a }

// Saving keeps the claim on a card that is durable until the answer is saved: Saved or SaveFailed ends it.
func (a Answerer) Saving(durable func(proto.Interaction) bool) Answerer { a.saves = durable; return a }

// Outcome is what an answer came to.
type Outcome = int

const (
	AnswerGone     Outcome = iota // no card is pending under the ID
	AnswerRefused                 // Err says why; the card is as it was
	AnswerPrepared                // a prepared approval: its own flow answers it
	AnswerSaving                  // another answer is being saved: Wait on it
	AnswerSecond                  // another answer was first (First)
	AnswerQueued                  // it waits for Codex; Deliver says to start delivering it, Err is what to tell
	AnswerSkipped                 // the Codex question was skipped, and is out of the book
	AnswerTaken                   // it is the card's answer: the caller carries it out
)

// Answered is an answer's outcome.
type Answered struct {
	outcome Outcome
	card    *Card
	ix      proto.Interaction
	r       proto.Resolution
	first   *proto.Resolution
	saving  *persistence
	older   []*Card
	deliver bool
	err     error
}

func (a Answered) Outcome() Outcome               { return a.outcome }
func (a Answered) Card() *Card                    { return a.card }
func (a Answered) Interaction() proto.Interaction { return fleetstate.CloneInteraction(a.ix) }

// Answer is the answer as it counts: declared fields only, with who set a plan's mode.
func (a Answered) Answer() proto.Resolution { return a.r }
func (a Answered) Err() error               { return a.err }
func (a Answered) Deliver() bool            { return a.deliver }

// First is the earlier answer that counts, with its secrets masked.
func (a Answered) First() (proto.Resolution, bool) {
	if a.first == nil {
		return proto.Resolution{}, false
	}
	return cardanswer.Redacted(a.ix, *a.first), true
}

// Older are the cards of the same Codex question that went with the skipped one.
func (a Answered) Older() []*Card { return a.older }

// Wait waits for the other answer to be saved: retry says its claim was given back.
func (a Answered) Wait() (retry bool, err error) {
	<-a.saving.done
	return a.saving.retry, a.saving.err
}

// Local carries the answer out on the card's own dialog; false when a hook waits for it instead.
func (a Answered) Local(ctx context.Context) (func() error, bool) {
	answer := a.card.local
	if answer == nil {
		return nil, false
	}
	return func() error { return answer(ctx, a.r) }, true
}

func refused(err error) Answered { return Answered{outcome: AnswerRefused, err: err} }

// admitLocked is why r may not settle c. Who may answer comes first, then what the answer says.
func (c *Card) admitLocked(ctx context.Context, r proto.Resolution, who Answerer) error {
	ix := c.ix
	assistant := r.AnsweredBy == proto.AnsweredByAssistant
	if (ix.TerminalOnly || c.nativeTerminalOnly) && !cardanswer.HandsBack(ix, r) {
		return cardanswer.ReadOnly(ix)
	}
	// A custody-chain denial can bypass routing. Refuse it before an owner-only observer request is claimed.
	if assistant && (c.handedToOwner || c.native == nil && screencard.NativePermission(ix) ||
		who.supervisor && c.native != nil && !r.ValidSupervisorPermissionDecision(c.native.declineOkay)) {
		return cardanswer.ErrHandedToOwner
	}
	if assistant && !r.Dismiss && ix.Kind != proto.IxPermission && cardpolicy.CodexObserverCard(ix) {
		return cardpolicy.ErrOnlyTheirAnswer
	}
	return nil
}

func (c *Card) validateLocked(ctx context.Context, r proto.Resolution, who Answerer) error {
	ix := c.ix
	if !who.matches(ix) {
		return fmt.Errorf("interaction %s is %w", ix.ID, cardanswer.ErrNotPending)
	}
	if ix.ToolName == "collab_send" && r.Allow != nil && (!devicewire.IsOwnerAnswer(ctx) || who.standing || r.AnsweredBy != "" ||
		r.Always || r.AlwaysAllow != nil || r.Remembered) {
		return ErrOwnerOutbound
	}
	if !actionbatchhost.Permitted(ctx, ix, r) {
		return ErrOwnerOnly
	}
	if !proto.SecretHandoffDeclines(r) {
		if ix.ToolName == proto.SecretHandoffTool && (!who.approver.AllowsHandoff() || who.standing) {
			return ErrHandoffElsewhere // a channel, the assistant, a remembered answer, an older hub: a no only
		}
		if proto.SecretRunEnvInteraction(ix) && (!who.approver.AllowsSecretRunEnv() || who.standing) {
			return ErrSecretRunEnv // an older client would show no env warning before its Run
		}
	}
	return nil
}

func (c *Card) checkContentLocked(r proto.Resolution, facts string) error {
	ix := c.ix
	if !c.claimed {
		if err := cardanswer.ValidateDecision(c.displayLocked(), r); err != nil {
			return err
		}
	}
	if !cardanswer.EditedAnswerAllowed(ix, r, outboundtext.MaxMessageBytes) {
		return cardanswer.ErrInvalidEditedAnswer
	}
	if err := cardanswer.ValidateSenderSelection(ix, r); err != nil {
		return err
	}
	if err := outboundvoice.ValidateVoiceGateResolution(ix, r, facts); err != nil {
		return err
	}
	if ix.Kind == proto.IxElicitation && !r.Dismiss && r.Action != "accept" && r.Action != "decline" && r.Action != "cancel" {
		return cardanswer.ErrInvalidElicitation
	}
	if r.Allow != nil && *r.Allow {
		for _, f := range ix.Fields {
			if !f.Optional && strings.TrimSpace(r.Values[f.Key]) == "" {
				return fmt.Errorf("%w: %w", cardanswer.ErrMissingField, i18n.Err("hub-hub.fill_in", i18n.Args{"field": f.Label}))
			}
		}
	}
	return nil
}

// planModeLocked gives an approved plan the mode its session goes on in, read under the same hold as the claim: the
// session's next list may change it.
func (c *Card) planModeLocked(ctx context.Context, r *proto.Resolution, sessions Sessions) {
	if c.ix.Kind != proto.IxPlan {
		return
	}
	r.ModeActor = devicewire.ModeActorOf(ctx)
	if r.ModeActor == nil && r.AnsweredBy == proto.AnsweredByAssistant {
		r.ModeActor = devicewire.AssistantModeActor()
	}
	if r.Approve == nil || !*r.Approve {
		return
	}
	sessions.Read(func(states SessionStates) {
		readOnly, mode := states.PlanState(c.ix.MachineID, c.ix.SessionID)
		r.Mode = cardanswer.ResolveActiveAnswerPlanMode(c.ix.PlanThen, mode, r.AnsweredBy, true, readOnly, r.Mode)
	})
}

// Answer takes r as card id's answer. A card with its own dialog leaves the book now; one a hook waits for stays
// claimed until its answer is saved and told.
func (b *Book) Answer(ctx context.Context, id string, r proto.Resolution, who Answerer, sessions Sessions, store NativeStore) Answered {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil {
		return Answered{outcome: AnswerGone}
	}
	if err := c.admitLocked(ctx, r, who); err != nil {
		return refused(err)
	}
	if c.prepared != nil {
		return Answered{outcome: AnswerPrepared, card: c, ix: fleetstate.CloneInteraction(c.ix), r: r}
	}
	if err := c.validateLocked(ctx, r, who); err != nil {
		return refused(err)
	}
	if !c.claimed && c.ix.ToolName == proto.SecretHandoffTool && reflect.ValueOf(r).IsZero() {
		deny := false // a vouched-for device's legacy empty hand-off answer is a decline
		r.Allow = &deny
	}
	if err := c.checkContentLocked(r, who.facts); err != nil {
		return refused(err)
	}
	r.Values = cardanswer.DeclaredValues(c.ix, r.Values)
	r = cardanswer.Honest(c.ix, r)
	c.planModeLocked(ctx, &r, sessions)
	switch {
	case c.persisting != nil:
		return Answered{outcome: AnswerSaving, card: c, saving: c.persisting}
	case c.claimed:
		// Answered a moment ago: the first answer is the one the hook and the history get.
		out := Answered{outcome: AnswerSecond, card: c, ix: fleetstate.CloneInteraction(c.ix), first: c.resolution}
		if c.resolution == nil {
			out.outcome = AnswerGone
		}
		return out
	}
	queue := codexq.NewPendingState(c.ix, c.codex, c.nativeSourceUnknown, c.stopReminderLocked, &c.answerDelivery, &c.answerIntent,
		&c.answerWaitReason, &c.answerInterrupt, &c.answerRecheck, &c.answerSlot, &c.answerInterruptRequested)
	if handled, deliver, err := codexq.HandleQueuedResolve(ctx, queue, r, who.by, who.standing, store.SaveIntent); handled {
		return Answered{outcome: AnswerQueued, card: c, r: r, deliver: deliver, err: err}
	}
	if c.local != nil && who.standing {
		return refused(errStandingLocal)
	}
	if c.codex && c.ix.IsNativeCodexQuestion() && r.Cancel {
		ix := fleetstate.CloneInteraction(c.ix)
		older, err := b.skipLocked(ctx, c, r, who.by, store)
		if err != nil {
			return refused(err)
		}
		return Answered{outcome: AnswerSkipped, card: c, ix: ix, r: r, older: older}
	}
	out := Answered{outcome: AnswerTaken, card: c, ix: fleetstate.CloneInteraction(c.ix), r: r}
	if c.local != nil {
		b.removeLocked(c)
		switch {
		case c.ix.Kind != proto.IxScreen:
		case r.Dismiss: // handed back to the computer: the dialog stays, and the next list must not ask it again
			b.screens.HandBack(id, c.ix.MachineID, c.ix.SessionID, c.screen, time.Now())
		default: // marked before the keys go: the node's next list may come while they are on the way (#4391)
			b.screens.MarkAnswered(id, c.ix.MachineID, c.ix.SessionID, c.screen, c.ix.CreatedAt)
		}
	} else {
		c.claimLocked(r, who.by, who.standing || who.saves != nil && who.saves(c.ix))
		if c.native != nil && who.supervisor {
			c.native.supervised.Store(true)
		}
	}
	c.creditLocked(r)
	return out
}

func (c *Card) claimLocked(r proto.Resolution, by string, saving bool) {
	c.claimed, c.resolution, c.endedBy = true, &r, by
	if saving {
		c.persisting, c.persistenceErr = &persistence{done: make(chan struct{})}, nil
	}
	c.resolvedLocked()
}

func (c *Card) creditLocked(r proto.Resolution) {
	c.answeredBy, c.answeredReason = r.AnsweredBy, r.Reason
	if r.AnsweredBy != "" {
		c.answeredWith = r.Answers
	}
}

// unclaimLocked gives the claim back: the card waits for an answer again.
func (c *Card) unclaimLocked() {
	c.claimed, c.resolution = false, nil
	c.answeredBy, c.answeredReason, c.answeredWith = "", "", nil
}

func (c *Card) endSavingLocked(err error, retry bool) bool {
	p := c.persisting
	if p == nil {
		return false
	}
	p.err, p.retry = err, retry
	c.persisting = nil
	close(p.done)
	return true
}

func (c *Card) wakeSavedLocked() {
	if c.persistenceWake != nil {
		close(c.persistenceWake)
		c.persistenceWake = make(chan struct{})
	}
}

// EndedBy is who gave the answer claimed on c.
func (b *Book) EndedBy(c *Card) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.endedBy
}

// Saved ends the save of c's claimed answer. A failed save gives the claim back, and err to every waiter.
func (b *Book) Saved(c *Card, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil && c.persisting != nil {
		c.unclaimLocked()
		c.persistenceErr = err
	}
	c.endSavingLocked(err, false)
}

// Deliver hands c's saved answer to whoever waits on it.
func (b *Book) Deliver(c *Card, r proto.Resolution) {
	b.mu.Lock()
	defer b.mu.Unlock()
	close(c.resolvedLocked())
	select {
	case c.done <- r:
	default:
	}
}

// ClaimProposal claims the owner's decision on proposal ix before it is saved, so its time running out waits for the
// decision instead of recording a competing end.
func (b *Book) ClaimProposal(ix proto.Interaction, r proto.Resolution, who Answerer) (*Card, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[ix.ID]
	if c == nil || !ownerProposal(c.ix) || !who.matches(c.ix) || c.claimed || c.persisting != nil {
		return nil, cardanswer.ErrNotPending
	}
	c.claimLocked(r, who.by, true)
	c.creditLocked(r)
	c.wakeSavedLocked()
	return c, nil
}

// HoldsProposal reports whether c still waits for the owner's decision claimed on it.
func (b *Book) HoldsProposal(c *Card) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.isCurrentLocked(c) && c.claimed
}

// ReleaseProposal gives the claim on c back after its decision was refused: the card waits for the owner again.
func (b *Book) ReleaseProposal(c *Card, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.persisting == nil {
		return
	}
	c.unclaimLocked()
	c.endedBy = ""
	c.endSavingLocked(err, true)
	c.wakeSavedLocked()
}

// AbandonProposal wakes the waiters of c as the process stops with the decision's outcome unknown. The claim stays, so
// no expiry is written over it, and a restart reads what was saved.
func (b *Book) AbandonProposal(c *Card, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.persisting == nil {
		return
	}
	c.resolution = nil
	c.answeredBy, c.answeredReason, c.answeredWith = "", "", nil
	c.persistenceErr = err
	c.endSavingLocked(err, false)
	c.wakeSavedLocked()
}

// SettleProposal puts the decision that was saved on c, which may be another than the one claimed; its card and who
// gave it. ProposalSaved then lets the waiters go.
func (b *Book) SettleProposal(c *Card, r proto.Resolution) (proto.Interaction, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c.resolution = &r
	c.answeredBy, c.answeredReason, c.answeredWith = r.AnsweredBy, r.Reason, r.Answers
	return fleetstate.CloneInteraction(c.ix), c.endedBy
}

// ProposalSaved ends the save of the decision SettleProposal put on c.
func (b *Book) ProposalSaved(c *Card) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.endSavingLocked(nil, false) {
		c.wakeSavedLocked()
	}
}

// Dismiss lets the hook that waits on c go, its card having been answered in the terminal.
func (b *Book) Dismiss(c *Card) {
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case c.done <- proto.Resolution{Dismiss: true}:
	default:
	}
}
