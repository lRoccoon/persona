//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func recordedDecisionFixture(t *testing.T) (*Service, *fakeHub, Todo, *db.DB, acceptAsk) {
	t.Helper()
	database := todoTestDB(t)
	s, f, todo := newDecisionAnswerServiceOn(t, database)
	waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
	if _, err := reviewErr(s, todo.ID, ryokanDecision()); err != nil {
		t.Fatal(err)
	}
	a := askOf(s, todo.ID)
	if a == nil {
		t.Fatal("no decision ask")
	}
	return s, f, todo, database, *a
}

func decisionRowsForRound(t *testing.T, database *db.DB, id string, a acceptAsk) []db.TodoDecisionRow {
	t.Helper()
	rows, err := database.ListTodoDecisions(context.Background(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	askID := decisionReceiptKey(a.AskedAt)
	var matched []db.TodoDecisionRow
	for _, row := range rows {
		if row.AskID == askID {
			matched = append(matched, row)
		}
	}
	return matched
}

func assertDecisionRecorded(t *testing.T, s *Service, database *db.DB, todoID string, a acceptAsk) {
	t.Helper()
	rows := decisionRowsForRound(t, database, todoID, a)
	if len(rows) != 1 {
		t.Fatalf("round decisions: %+v", rows)
	}
	if got := askOf(s, todoID); got == nil || got.AcceptedAt.IsZero() || got.Answer == nil {
		t.Fatalf("ask receipt not settled: %+v", got)
	}
	if state := todoNow(s, todoID).Supervision.State; state == reviewNeedsUser {
		t.Fatalf("supervision still needs_user")
	}
	if listedAsk(t, s, todoID) != nil {
		t.Fatal("answered ask still listed")
	}
}

func TestRecordedDecisionDeliverySuccess(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	rec := answerAsk(s, todo.ID, map[string]string{})
	if rec.Code != http.StatusOK {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	if got := askOf(s, todo.ID).Answer; got.Delivery != decisionAnswerSent || got.FeedItemID == "" {
		t.Fatalf("delivery receipt: %+v", got)
	}
	if sends := len(sentToAgent(f)); sends != 1 {
		t.Fatalf("agent sends: %d, want 1", sends)
	}
}

func TestRecordedDecisionUnknownKeepsReceiptAndRetryIsIdempotent(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	failSends(f, context.DeadlineExceeded)
	rec := answerAsk(s, todo.ID, map[string]string{})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("unknown accept: %d %s", rec.Code, rec.Body)
	}
	var reply map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || reply["delivered"] != "pending" {
		t.Fatalf("pending reply: %s", rec.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	if got := askOf(s, todo.ID).Answer; got.Delivery != decisionAnswerPending {
		t.Fatalf("delivery receipt: %+v", got)
	}

	// A repeated click returns the same durable receipt and never inserts a second decision or starts another send.
	before := len(sentToAgent(f))
	again := answerAsk(s, todo.ID, map[string]string{})
	if again.Code != http.StatusAccepted {
		t.Fatalf("repeat accept: %d %s", again.Code, again.Body)
	}
	if rows := decisionRowsForRound(t, database, todo.ID, a); len(rows) != 1 {
		t.Fatalf("duplicate decisions: %+v", rows)
	}
	if sends := len(sentToAgent(f)); sends != before {
		t.Fatalf("repeat caused a send: %d -> %d", before, sends)
	}

	failSends(f, nil)
	f.answerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
		return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
	})
	s.scheduleDecisionAnswer(todo.ID, a.AskedAt)
	waitFor(t, "recorded decision delivery", func() bool {
		got := askOf(s, todo.ID)
		return got != nil && got.Answer != nil && got.Answer.Delivery == decisionAnswerSent
	})
	if sends := len(sentToAgent(f)); sends != before+1 {
		t.Fatalf("retry sends: %d -> %d", before, sends)
	}
	third := answerAsk(s, todo.ID, map[string]string{})
	if third.Code != http.StatusOK {
		t.Fatalf("sent replay: %d %s", third.Code, third.Body)
	}
	if rows := decisionRowsForRound(t, database, todo.ID, a); len(rows) != 1 {
		t.Fatalf("third click duplicated decision: %+v", rows)
	}
}

func TestRecordedDecisionRecoveryAfterRestart(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	failSends(f, context.DeadlineExceeded)
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusAccepted {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	failSends(f, nil)
	restarted := newServiceOn(t, f, database)
	restarted.replayPendingDecisionAnswers(context.Background())
	waitFor(t, "restarted decision delivery", func() bool {
		got := askOf(restarted, todo.ID)
		return got != nil && got.Answer != nil && got.Answer.Delivery == decisionAnswerSent
	})
	assertDecisionRecorded(t, restarted, database, todo.ID, a)
}

func TestRecordedFreeTextRecoveryStaysADirectOwnerMessage(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	text := "Use the smaller rollout and watch the error budget"
	round := viewRound(t, s, todo.ID, askDecisionPrefix)
	body := map[string]string{"text": text}
	raw, _ := json.Marshal(body)
	failSends(f, errors.New("temporary network break"))
	rec := answerTodoAsk(s, todo.ID, askDecisionPrefix+round, string(raw))
	if rec.Code != http.StatusOK {
		t.Fatalf("record text: %d %s", rec.Code, rec.Body)
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Answer != "" || got.Delivery != decisionAnswerPending {
		t.Fatalf("free-text receipt: %+v", got)
	}
	failSends(f, nil)
	if err := s.deliverRecordedDecision(context.Background(), todo.ID, a.AskedAt); err != nil {
		t.Fatal(err)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	feedBody, rawBody := latestRoutedForTodo(t, s, todo.Origin, todo.ID)
	if feedBody.Text != text || feedBody.Relay != "" || feedBody.Answer != "" {
		t.Fatalf("retry changed the owner's words into a relay: %+v", feedBody)
	}
	if _, found := rawBody["relay"]; found {
		t.Fatalf("direct retry feed has relay marker: %v", rawBody)
	}
}

func TestRecordedRecoverySkipsASendAlreadyInFlight(t *testing.T) {
	s, f, todo, _, _ := recordedDecisionFixture(t)
	inFlight := make(chan struct{})
	release := make(chan struct{})
	f.mu.Lock()
	f.beforeSend = func() {
		close(inFlight)
		<-release
	}
	f.mu.Unlock()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- answerAsk(s, todo.ID, map[string]string{}) }()
	<-inFlight
	// The periodic sweep must not be able to claim this round while its first send is still blocked.
	key := decisionAnswerSendKey(todo.ID, askOf(s, todo.ID).AskedAt)
	if s.beginDecisionAnswerSend(key) {
		s.endDecisionAnswerSend(key)
		close(release)
		t.Fatal("recovery could claim a round whose initial send is still in flight")
	}
	close(release)
	if rec := <-done; rec.Code != http.StatusOK {
		t.Fatalf("first send: %d %s", rec.Code, rec.Body)
	}
}

func TestBlockedAsksRouteReceiptStaysPendingOnFirstAnswerAndReplay(t *testing.T) {
	s, f, todo, _, a := recordedDecisionFixture(t)
	failSends(f, &rpc.Error{Code: "dialog_open", Message: "a dialog is open"})
	asked := ownAsk{todo: todo.ID, kind: assistantwire.OwnerAskKindDecision, round: a.AskedAt.Format(timeKeyLayout)}
	for attempt := 0; attempt < 2; attempt++ {
		out := assistantwire.TodoAskAnswered{}
		if err := s.answerDecision(context.Background(), asked, assistantwire.TodoAskAnswer{Option: "Ryokan Hanami"}, &out); err != nil {
			t.Fatalf("answer %d: %v", attempt+1, err)
		}
		if out.Delivered != "pending" {
			t.Fatalf("answer %d delivered = %q, want pending", attempt+1, out.Delivered)
		}
	}
}

func TestRecordedDecisionConfirmedWriteNeverRedelivers(t *testing.T) {
	st := &writeFailStore{DB: todoTestDB(t)}
	s, f, todo := newDecisionAnswerServiceOn(t, st)
	waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
	if _, err := reviewErr(s, todo.ID, ryokanDecision()); err != nil {
		t.Fatal(err)
	}
	a := askOf(s, todo.ID)
	st.failRouted.Store(true)
	rec := answerTodoAsk(s, todo.ID, askDecisionPrefix+a.AskedAt.Format(timeKeyLayout), `{"text":"Ryokan Hanami, please"}`)
	var out assistantwire.TodoAskAnswered
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Delivered != "" {
		t.Fatalf("confirmed write: %d %s", rec.Code, rec.Body)
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery != decisionAnswerSent || got.NeedsReconcile {
		t.Fatalf("confirmed write left pending/reconcile: %+v", got)
	}
	if sends := len(sentToAgent(f)); sends != 1 {
		t.Fatalf("initial sends = %d, want 1", sends)
	}
	st.failRouted.Store(false)
	f.answerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
		return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
	})
	if err := s.deliverRecordedDecision(context.Background(), todo.ID, a.AskedAt); err != nil {
		t.Fatal(err)
	}
	if sends := len(sentToAgent(f)); sends != 1 {
		t.Fatalf("recovery resent confirmed answer: %d sends", sends)
	}
	s.waitWorkEvents()
}
