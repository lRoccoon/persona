package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// decisionAnswerDelivery is the owner-visible transport state of an answer already recorded for one ask round.
type decisionAnswerDelivery string

const (
	decisionAnswerPending decisionAnswerDelivery = "pending"
	decisionAnswerSent    decisionAnswerDelivery = "sent"
	decisionAnswerNone    decisionAnswerDelivery = "none"
	decisionAnswerBlocked decisionAnswerDelivery = "blocked"
)

// decisionAnswerReceipt is the durable outbox entry embedded in the answered ask. The ask round is its idempotency
// key. RelayText and Answer are kept so a manager restart retries exactly the words the owner approved, not a newly
// localized rendering of them.
type decisionAnswerReceipt struct {
	Choice        string                 `json:"choice"`
	Response      string                 `json:"response,omitempty"`
	RelayText     string                 `json:"relay_text"`
	Answer        string                 `json:"answer"`
	SourceReason  string                 `json:"source_reason,omitempty"`
	SourceMessage string                 `json:"source_message,omitempty"`
	SourceMachine string                 `json:"source_machine,omitempty"`
	SourceSession string                 `json:"source_session,omitempty"`
	FeedItemID    string                 `json:"feed_item_id,omitempty"`
	Delivery      decisionAnswerDelivery `json:"delivery"`
	LastError     string                 `json:"last_error,omitempty"`
	// NeedsReconcile means the previous transport outcome may have reached the Agent. Replays must ask echo_status
	// before sending again; an unknown echo result leaves the answer pending rather than risking duplicate input.
	NeedsReconcile bool      `json:"needs_reconcile,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func decisionReceiptKey(askedAt time.Time) string {
	return "todo:decision@" + askedAt.UTC().Format(timeKeyLayout)
}

func decisionAnswerResult(a *acceptAsk) acceptResult {
	if a == nil || a.Answer == nil {
		return acceptResult{}
	}
	result := acceptResult{taken: true}
	switch a.Answer.Delivery {
	case decisionAnswerPending:
		result.delivery = "pending"
	case decisionAnswerBlocked:
		result.delivery = "blocked"
		if a.Answer.LastError != "" {
			result.undelivered = errors.New(a.Answer.LastError)
		}
	case decisionAnswerNone:
		result.delivery = "none"
		if a.Answer.LastError != "" {
			result.undelivered = errors.New(a.Answer.LastError)
		}
	}
	return result
}

// storedDecisionAnswer returns the receipt for asked, even though the round is no longer open. A matching round with
// no receipt is an old answer and keeps the legacy already-handled behavior.
func (s *Service) storedDecisionAnswer(ctx context.Context, id, asked string) (*acceptAsk, error) {
	at, err := time.Parse(timeKeyLayout, asked)
	if err != nil {
		return nil, nil
	}
	a, err := s.acceptAskLocked(id)
	if err != nil || a == nil || a.Answer == nil || !a.AskedAt.Equal(at) {
		return nil, err
	}
	return a, nil
}

func (s *Service) replayDecisionAnswer(ctx context.Context, id, asked, choice string) (acceptResult, bool, error) {
	a, err := s.storedDecisionAnswer(ctx, id, asked)
	if err != nil {
		return acceptResult{}, false, err
	}
	if a == nil {
		return acceptResult{}, false, nil
	}
	if choice == "" {
		choice = a.Recommend // the one-click accept omits option and means this round's recommendation
	}
	if a.Answer.Choice != choice {
		return acceptResult{}, true, errDecisionOption
	}
	if a.Answer.Delivery == decisionAnswerPending || a.Answer.Delivery == decisionAnswerBlocked {
		if err := s.userDecided(ctx, id, a.AskedAt); err != nil && !errors.Is(err, db.ErrTodoStateConflict) {
			return acceptResult{}, true, err
		}
		if s.beginDecisionAnswerSend(decisionAnswerSendKey(id, a.AskedAt)) {
			defer s.endDecisionAnswerSend(decisionAnswerSendKey(id, a.AskedAt))
			if a.Answer.NeedsReconcile {
				seen, unknown, reconcileErr := s.decisionAnswerEcho(ctx, id, a)
				if reconcileErr != nil {
					return acceptResult{}, true, reconcileErr
				}
				if seen {
					receipt := *a.Answer
					receipt.Delivery, receipt.NeedsReconcile, receipt.LastError = decisionAnswerSent, false, ""
					if err := s.updateDecisionAnswerDelivery(ctx, id, a.AskedAt, receipt); err != nil {
						return acceptResult{}, true, err
					}
					return acceptSucceeded(), true, nil
				}
				if unknown {
					return decisionAnswerResult(a), true, nil
				}
			}
			result, err := s.deliverDecisionAnswerOnce(ctx, id, a.AskedAt)
			return result, true, err
		}
	}
	return decisionAnswerResult(a), true, nil
}

// decisionRowForAsk finds the durable row after a crash between inserting it and saving the answered ask.
func decisionRowForAsk(ctx context.Context, st todoStore, id, askID string) (db.TodoDecisionRow, bool, error) {
	if st == nil {
		return db.TodoDecisionRow{}, false, nil
	}
	rows, err := st.ListTodoDecisions(ctx, id, true)
	if err != nil {
		return db.TodoDecisionRow{}, false, err
	}
	for _, row := range rows {
		if row.AskID == askID {
			return row, true, nil
		}
	}
	return db.TodoDecisionRow{}, false, nil
}

func (s *Service) finishDecisionAnswerRecord(ctx context.Context, id string, a acceptAsk, row db.TodoDecisionRow, at time.Time, first bool) error {
	// Persist the owner's answer before the supervision transition. If that transition fails, a retry can replay the
	// receipt and resume here rather than discovering an open round whose decision was already inserted.
	if err := s.saveAnsweredDecision(ctx, id, a, at); err != nil {
		return err
	}
	if !a.ByDefault {
		if _, ok := s.todoNow(id); !ok {
			return db.ErrTodoNotFound
		}
		if err := s.userDecided(ctx, id, a.AskedAt); err != nil && !errors.Is(err, db.ErrTodoStateConflict) {
			return err
		}
		if first && row.ID != "" {
			s.ownerDecided(id, row.ID, a.WhyOwner)
		}
		if first {
			s.decisionsChanged(ctx, id, at)
		}
	}
	return nil
}

func (s *Service) saveAnsweredDecision(ctx context.Context, id string, a acceptAsk, at time.Time) error {
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return errAcceptStore
	}
	cur := b.asks[id]
	if cur == nil || !cur.AskedAt.Equal(a.AskedAt) {
		b.mu.Unlock()
		return errAskStale
	}
	if cur.AcceptedAt.IsZero() {
		cur.AcceptedAt = at
	}
	cur.Chosen = a.Chosen
	cur.OptionTaken = a.OptionTaken
	cur.Response = a.Response
	cur.Answer = a.Answer
	cur.prepared = nil // the answer is now authoritative; never let the pre-send claim overwrite it on save
	switch a.Answer.Delivery {
	case decisionAnswerSent:
		cur.TextDelivery = decisionTextAgent
	case decisionAnswerNone, decisionAnswerBlocked:
		cur.TextDelivery = decisionTextRecorded
	default:
		cur.TextDelivery = ""
	}
	if err := s.saveAcceptErrLocked(ctx); err != nil {
		b.mu.Unlock()
		return fmt.Errorf("%w: %w", errAcceptStore, err)
	}
	cp := *cur
	b.mu.Unlock()
	s.askChanged(ctx)
	s.todoPushOver(id)
	s.updateAskCards(ctx, id, cp)
	return nil
}

// takeRecordedRecommendation commits the owner's recommendation before waiting for the Agent. The initial send stays
// synchronous for the usual fast path; any failure leaves the durable receipt for the background retry instead of
// rolling the owner's answer back. Automatic defaults deliberately retain their separate rollback behavior.
type supervisorDecisionSettlementKey struct{}

func withSupervisorDecisionSettlement(ctx context.Context) context.Context {
	return context.WithValue(ctx, supervisorDecisionSettlementKey{}, true)
}

func supervisorDecisionSettlement(ctx context.Context) bool {
	ok, _ := ctx.Value(supervisorDecisionSettlementKey{}).(bool)
	return ok
}

func (s *Service) takeRecordedDecisionAnswer(ctx context.Context, id string, t Todo, a *acceptAsk, row db.TodoDecisionRow, relayText, answer string) (acceptResult, string, error) {
	// The send used to perform this guard before any durable write. Re-read the todo now: the owner may have closed or
	// reopened it while the session lookup was in flight, after the caller's earlier snapshot.
	// Perform the potentially slow Agent lookup before committing, then re-read the round. The relay repeats its own
	// guard immediately before typing; this preflight closes the usual close/reopen-during-lookup window so a stale
	// answer is not inserted and only then refused.
	s.taskAgents(ctx, t)
	cur, ok := s.todoNow(id)
	if !ok {
		return acceptResult{}, "", db.ErrTodoNotFound
	}
	if acceptAskStale(a, cur) || cur.DoneAt != nil && cur.DoneBy != db.DoneByAuto && cur.DoneBy != db.DoneByReview {
		return acceptResult{}, "", db.ErrTodoCompleted
	}
	askID := decisionReceiptKey(a.AskedAt)
	at := decisionNow()
	if row.ID == "" {
		row.ID = "dec_" + randomHex(8)
	}
	row.TodoID, row.CreatedAt, row.AskID = id, at, askID
	if row.SourceMessage == "" {
		row.SourceMessage = askID
	}
	inserted := true
	st := s.todoDB()
	if st != nil {
		ok, err := s.insertDecision(ctx, st, row)
		if err != nil {
			return acceptResult{}, "", err
		}
		inserted = ok
		if !ok {
			existing, found, findErr := decisionRowForAsk(ctx, st, id, askID)
			if findErr != nil {
				return acceptResult{}, "", findErr
			}
			if found {
				row = existing
			}
		}
	}
	receipt := &decisionAnswerReceipt{Choice: row.Choice, RelayText: relayText, Answer: answer,
		SourceReason: row.Reason, SourceMessage: row.SourceMessage, SourceMachine: row.SourceMachine, SourceSession: row.SourceSession,
		Delivery: decisionAnswerPending, UpdatedAt: at}
	a.Chosen, a.OptionTaken, a.Answer = row.Choice, answer != "", receipt
	a.Response = ""
	if err := s.finishDecisionAnswerRecord(ctx, id, *a, row, at, inserted); err != nil {
		return acceptResult{}, "", err
	}
	if !s.beginDecisionAnswerSend(decisionAnswerSendKey(id, a.AskedAt)) {
		return acceptResult{taken: true, delivery: "pending"}, row.ID, nil
	}
	defer s.endDecisionAnswerSend(decisionAnswerSendKey(id, a.AskedAt))
	result, err := s.deliverDecisionAnswerOnce(ctx, id, a.AskedAt)
	return result, row.ID, err
}

func (s *Service) takeRecordedRecommendation(ctx context.Context, id string, t Todo, a *acceptAsk, row db.TodoDecisionRow, msg string) (acceptResult, error) {
	result, decisionID, err := s.takeRecordedDecisionAnswer(ctx, id, t, a, row, msg, a.Recommend)
	if err == nil {
		if idx := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == a.Recommend }); idx >= 0 {
			s.issueCompositeOneShot(ctx, t, a, idx, decisionID)
		}
	}
	return result, err
}

// deliverDecisionAnswerOnce performs the request's first attempt and translates every outcome into a recorded
// receipt. Only supervision/check state errors return an error; transport failures never undo the answer.
func (s *Service) deliverDecisionAnswerOnce(ctx context.Context, id string, askedAt time.Time) (acceptResult, error) {
	a, err := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout))
	if err != nil || a == nil || a.Answer == nil {
		return acceptResult{}, errAskStale
	}
	t, ok := s.todoNow(id)
	if !ok {
		return acceptResult{}, db.ErrTodoNotFound
	}
	receipt := *a.Answer
	sendCtx := withTaskDecisionSend(ctx, a.AskedAt)
	var item FeedItem
	var sendErr error
	if receipt.Answer == "" {
		item, sendErr = s.routeToTaskChecked(sendCtx, t.Origin, id, receipt.RelayText, func(cur Todo) bool {
			return cur.DoneAt == nil && !acceptAskStale(a, cur)
		})
	} else {
		item, sendErr = s.relayToTask(sendCtx, t.Origin, id, receipt.RelayText, receipt.Answer, func(cur Todo) bool {
			return cur.DoneAt == nil && !acceptAskStale(a, cur)
		})
	}
	if sendErr == nil {
		receipt.Delivery, receipt.LastError, receipt.FeedItemID = decisionAnswerSent, "", item.ID
		if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
			return acceptResult{}, err
		}
		result := acceptSucceeded()
		return result, nil
	}
	s.logf("task %s: conclusion to agent after recorded answer: %v", id, sendErr)
	if decisionWaitsForSupervisor(sendErr) {
		result, err := s.decisionNotDelivered(ctx, id, askedAt, receipt.Choice, sendErr)
		if err != nil {
			return acceptResult{}, err
		}
		receipt.Delivery = decisionAnswerNone
		receipt.LastError = decisionNotDeliveredReason(result.undelivered, s.botLang(ctx))
		if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
			return acceptResult{}, err
		}
		return result, nil
	}
	// A coded terminal refusal stays actionable. It does not auto-retry behind the owner's back: after the terminal is
	// free, repeating this same round resumes the already-recorded answer with the same client message id.
	if nodeRefusal(sendErr) && writeDelivered(sendErr) == "none" {
		receipt.Delivery = decisionAnswerBlocked
		receipt.LastError = decisionNotDeliveredReason(sendErr, s.botLang(ctx))
		if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
			return acceptResult{}, err
		}
		return acceptResult{taken: true, delivery: "blocked", undelivered: sendErr}, nil
	}
	receipt.LastError = clip(oneLine(i18n.Localize(sendErr, s.botLang(ctx))), 300)
	receipt.NeedsReconcile = writeDelivered(sendErr) != "none"
	if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
		return acceptResult{}, err
	}
	// The answer and supervision are already committed. Do not immediately replay an uncertain transport result: the
	// periodic recovery scan and an explicit repeat both reconcile the stable client message id before trying again.
	return decisionAnswerResult(&acceptAsk{Answer: &receipt}), nil
}

// decisionAnswerEcho checks the exact round/message id on the task's current Agent. Known unseen permits a retry;
// unknown keeps the receipt pending. A session/machine lookup failure is also unknown, never proof of non-delivery.
func (s *Service) decisionAnswerEcho(ctx context.Context, id string, a *acceptAsk) (seen, unknown bool, err error) {
	t, ok := s.todoNow(id)
	if !ok || len(t.Agents) == 0 {
		return false, true, nil
	}
	lead := pickTaskAgent(s.taskAgents(ctx, t))
	if lead.SessionID == "" {
		return false, true, nil
	}
	msgID := decisionSendClientMsgID(id, a.AskedAt, lead.SessionID, a.Answer.RelayText)
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var receipt proto.SessionEchoStatus
	callErr := s.call(probeCtx, lead.MachineID, proto.MethodSessionEchoStatus,
		proto.SessionEchoParams{SessionID: wireids.SessionID(lead.SessionID), ClientMsgID: wireids.ClientMsgID(msgID)}, &receipt)
	if callErr != nil || receipt.State == proto.EchoUnknown {
		return false, true, nil
	}
	return receipt.State == proto.EchoSeen, false, nil
}

type decisionAnswerSendBook struct {
	mu      sync.Mutex
	running map[string]bool
}

func (s *Service) scheduleDecisionAnswer(id string, askedAt time.Time) {
	key := id + "@" + askedAt.UTC().Format(time.RFC3339Nano)
	if !s.beginDecisionAnswerSend(key) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		defer s.endDecisionAnswerSend(key)
		if err := s.deliverRecordedDecision(ctx, id, askedAt); err != nil {
			s.logf("task %s: recorded decision delivery: %v", id, err)
		}
	}()
}

func (s *Service) beginDecisionAnswerSend(key string) bool {
	s.decisionSends.mu.Lock()
	defer s.decisionSends.mu.Unlock()
	if s.decisionSends.running == nil {
		s.decisionSends.running = map[string]bool{}
	}
	if s.decisionSends.running[key] {
		return false
	}
	s.decisionSends.running[key] = true
	return true
}

func (s *Service) endDecisionAnswerSend(key string) {
	s.decisionSends.mu.Lock()
	delete(s.decisionSends.running, key)
	s.decisionSends.mu.Unlock()
}

func decisionAnswerSendKey(id string, askedAt time.Time) string {
	return id + "@" + askedAt.UTC().Format(time.RFC3339Nano)
}

// runDecisionAnswerDelivery joins an in-flight retry instead of starting a second send for the same round.
func (s *Service) runDecisionAnswerDelivery(ctx context.Context, id string, askedAt time.Time) (bool, error) {
	key := decisionAnswerSendKey(id, askedAt)
	if !s.beginDecisionAnswerSend(key) {
		return false, nil
	}
	defer s.endDecisionAnswerSend(key)
	_, err := s.deliverDecisionAnswerOnce(ctx, id, askedAt)
	return true, err
}

// deliverRecordedDecision retries the exact committed answer through the same route as the first attempt. In
// particular, free-text answers use the direct owner route; they must not become hub-relayed capsules on retry.
func (s *Service) deliverRecordedDecision(ctx context.Context, id string, askedAt time.Time) error {
	a, err := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout))
	if err != nil || a == nil || a.Answer == nil || a.Answer.Delivery != decisionAnswerPending {
		return err
	}
	if a.Answer.NeedsReconcile {
		seen, unknown, echoErr := s.decisionAnswerEcho(ctx, id, a)
		if echoErr != nil || unknown {
			return echoErr
		}
		if seen {
			receipt := *a.Answer
			receipt.Delivery, receipt.NeedsReconcile, receipt.LastError = decisionAnswerSent, false, ""
			return s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt)
		}
	}
	result, err := s.deliverDecisionAnswerOnce(ctx, id, askedAt)
	if err != nil {
		return err
	}
	if result.delivery == "pending" || result.delivery == "blocked" {
		return nil // the receipt holds the outcome; the next sweep or explicit owner retry may resume it
	}
	return nil
}

func (s *Service) updateDecisionAnswerDelivery(ctx context.Context, id string, askedAt time.Time, receipt decisionAnswerReceipt) error {
	receipt.UpdatedAt = time.Now().UTC()
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return errAcceptStore
	}
	cur := b.asks[id]
	if cur == nil || !cur.AskedAt.Equal(askedAt) || cur.Answer == nil {
		b.mu.Unlock()
		return nil
	}
	cur.Answer = &receipt
	switch receipt.Delivery {
	case decisionAnswerSent:
		cur.TextDelivery = decisionTextAgent
	case decisionAnswerNone, decisionAnswerBlocked:
		cur.TextDelivery = decisionTextRecorded
	default:
		cur.TextDelivery = ""
	}
	if err := s.saveAcceptErrLocked(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	cp := *cur
	b.mu.Unlock()
	s.askChanged(ctx)
	s.updateAskCards(ctx, id, cp)
	return nil
}

// replayPendingDecisionAnswers resumes durable outbox entries after a manager restart. Only answered rounds with an
// explicit receipt are eligible; historical asks and automatic defaults retain their old recovery paths.
func (s *Service) replayPendingDecisionAnswers(ctx context.Context) {
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return
	}
	var pending [][2]any
	for id, a := range b.asks {
		if a != nil && a.Answer != nil && a.Answer.Delivery == decisionAnswerPending {
			pending = append(pending, [2]any{id, a.AskedAt})
		}
	}
	b.mu.Unlock()
	for _, item := range pending {
		s.scheduleDecisionAnswer(item[0].(string), item[1].(time.Time))
	}
}
