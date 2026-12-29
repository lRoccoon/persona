package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errNativeQuestionUnavailable  = codexq.ErrUnavailable
	errCodexTerminalReview        = codexq.ErrTerminalReview
	errCodexAnswerQueued          = codexq.ErrQueued
	errCodexAnswerUnconfirmed     = codexq.ErrUnconfirmed
	errInvalidCodexQuestionAnswer = codexq.ErrInvalidAnswer
)

// codexCard is the manager's side of answering one Codex card (codexq.DeliveryHooks, codexq.LocalHooks): the card's
// pending entry p, the card ix as it was when the answer started, and the machine its codex.answer goes to.
type codexCard struct {
	s       *Service
	p       *cardbook.Card
	ix      proto.Interaction
	machine string
}

func (s *Service) deliverCodexAnswer(ctx context.Context, card *cardbook.Card, r proto.Resolution, by string) {
	q := s.fleet.cards.QueueOf(card)
	ix := q.Interaction()
	interrupt, recheck, slot := q.Signals()
	codexq.Deliver(ctx, ix, r, by, codexAnswerTimeout, interrupt, recheck, slot, codexCard{s, card, ix, ix.MachineID})
}

func (c codexCard) IsCurrent() bool { return c.s.fleet.cards.IsCurrent(c.p) }

func (c codexCard) Show()   { c.s.showCodexAnswer(c.p) }
func (c codexCard) Rested() { c.s.endDepartedCodexQuestions(c.machine) } // a session that ended during the attempt

func (c codexCard) CallNode(ctx context.Context, params map[string]any) error {
	return c.s.nodeCall(ctx, c.machine, "codex.answer", params, nil)
}

func (c codexCard) SetWait(reason string) bool { return c.s.fleet.cards.NoteWait(c.p, reason) }

func (c codexCard) LogWait(reason string) {
	c.s.logf("Codex answer waiting session=%s card=%s reason=%s", c.ix.SessionID, c.ix.ID, reason)
}

func (c codexCard) MarkFailure(ctx context.Context, code string) {
	c.s.fleet.cards.NoteDeliveryStopped(ctx, c.p, code, nativeCardStore{c.s})
}

func (c codexCard) Finish(res proto.Resolution, who, failure string) {
	c.s.finishCodexAnswer(c.p, res, who, failure)
}

func (s *Service) showCodexAnswer(card *cardbook.Card) {
	if ix, ok := s.fleet.cards.Display(card); ok {
		s.show(ix)
	}
}

func (s *Service) finishCodexAnswer(card *cardbook.Card, r proto.Resolution, by, failure string) {
	ix := s.fleet.cards.Interaction(card)
	if codexq.RetryExpired(ix, failure, time.Now()) {
		return // the expiry pass takes the card once this attempt releases its slot
	}
	if ix.IsNativeCodexQuestion() && failure == "" {
		told := redacted(ix, r)
		s.settleNativeQuestion(card, codexq.Settled(endStatus(r), by, &told))
		return
	}
	status, kept, ok := s.fleet.cards.FinishDelivery(card, r, failure, func() string { return endStatus(r) }, func() proto.Resolution { return redacted(ix, r) })
	if !ok {
		return
	}
	if err := s.recordEndOccurrenceStrictBy(ix, status, by, kept); err != nil {
		s.logf("record Codex answer delivery: %v", err)
	}
	s.notifyCodexSettled(card, ix, status, by, kept)
}

func (s *Service) settleNativeQuestion(card *cardbook.Card, out codexq.Outcome) {
	if !s.fleet.cards.EndNative(card, out, nativeCardStore{s}) {
		return
	}
	if out.Status() == "resolved" {
		ix := s.fleet.cards.Interaction(card)
		s.notifyCodexSettled(card, ix, out.Status(), out.By(), out.Resolution())
		return
	}
	s.finished(card)
}

func (s *Service) notifyCodexSettled(p *cardbook.Card, ix proto.Interaction, status, by string, res *proto.Resolution) {
	if res != nil {
		s.channelsEnded(ix, res)
	}
	s.finished(p)
	// Only the winning settlement owns the receipt. A native inventory update
	// may settle the card on the bus reader, so never wait for a node call here.
	if status == "resolved" && by == db.EndedByAssistant && !(ix.Kind == proto.IxPermission && res != nil && res.Allow != nil && *res.Allow) && res != nil && res.AnsweredBy == proto.AnsweredByAssistant && res.ReceiptMessage != "" {
		go s.deliverAttribution(context.Background(), ix, res.ReceiptMessage, nil)
	}
	if res != nil {
		s.interactionResolvedSoon(context.Background(), InteractionResolved{Interaction: ix, Resolution: *res, Status: status})
	}
}

// nativeCardStore keeps what is decided about a Codex question (cardbook.NativeStore).
type nativeCardStore struct{ s *Service }

func (n nativeCardStore) SaveIntent(ctx context.Context, ix proto.Interaction, intent *db.CodexQuestionIntent) error {
	return codexq.PersistIntent(ctx, historyTimeout, n.s.store(), errNoTable, ix, intent)
}

func (n nativeCardStore) SaveSkip(ctx context.Context, ix proto.Interaction, r proto.Resolution, by string, slots ...chan struct{}) error {
	st := n.s.fleetStore()
	if st == nil {
		return errNoTable
	}
	return codexq.PersistSkip(ctx, st, ix, r, by, historyTimeout, slots...)
}

func (n nativeCardStore) SaveEnd(ix proto.Interaction, out codexq.Outcome) error {
	err := n.s.recordEndOccurrenceStrictBy(ix, out.Status(), out.By(), out.Resolution())
	if err != nil {
		n.s.logf("persist native question receipt: %v", err)
	}
	return err
}
