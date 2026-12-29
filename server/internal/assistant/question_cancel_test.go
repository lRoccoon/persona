//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantAskUserCancelReturnsNoAnswer(t *testing.T) {
	s := newTestService(t, newFakeHub())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		text, err := s.toolAskUser(ctx, "mac", "conversation", json.RawMessage(`{"prior_decision":"none","new_context":"new case","why_owner":"priority","questions":[{"recommend":"Yes","question":"Which color?"}]}`))
		done <- result{text, err}
	}()
	var ix proto.Interaction
	for ctx.Err() == nil {
		if qs := s.pendingQuestions(); len(qs) == 1 {
			ix = qs[0]
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !ix.CanCancel {
		t.Fatal("question cancellation unavailable")
	}
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: ix.ID, Answer: json.RawMessage(`{"cancel":true}`)}); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || !strings.Contains(r.text, "without answering") || strings.Contains(r.text, "The user answered:") {
		t.Fatalf("result: %+v", r)
	}
	if len(s.pendingQuestions()) != 0 {
		t.Fatal("closed question reappeared")
	}
}

func TestQuestionCancelReleasesWaiterAndReplaysWithoutAnswer(t *testing.T) {
	ft, ix, _ := answerFleet(t)
	ix.CanCancel = true
	card := pendCard(ft.s, cardbooktest.Card{Ix: ix})
	h := ft.s.fleetHandler(http.NotFoundHandler())
	for attempt := 0; attempt < 2; attempt++ {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+ix.ID+"/resolve", strings.NewReader(`{"cancel":true}`)))
		if w.Code != http.StatusOK {
			t.Fatalf("attempt %d: %d %s", attempt, w.Code, w.Body.String())
		}
	}
	if r, heard := cardbooktest.Heard(t, &ft.s.fleet.cards, card); !heard {
		t.Fatal("runtime waiter was not released")
	} else if !r.IsQuestionCancel() {
		t.Fatalf("runtime received an answer: %+v", r)
	}
	if r, heard := cardbooktest.Heard(t, &ft.s.fleet.cards, card); heard {
		t.Fatalf("duplicate runtime resolution: %+v", r)
	}
	if _, pending := ft.s.pendingIx(ix.ID); pending {
		t.Fatal("cancelled question remains pending")
	}
	status, r, ended := ft.s.outcome(ix.ID)
	if status != "cancelled" || !ended || !r.IsQuestionCancel() {
		t.Fatalf("reconnect outcome: %s %+v %v", status, r, ended)
	}
	ix.Resumable = true
	res, err := ft.s.waitInteraction(context.Background(), ix)
	if err != nil || !res.IsQuestionCancel() {
		t.Fatalf("replayed question: %+v %v", res, err)
	}
	if _, pending := ft.s.pendingIx(ix.ID); pending {
		t.Fatal("old question reappeared")
	}
}

func TestQuestionCancelRejectsUnsupportedAndMixedActions(t *testing.T) {
	for _, tc := range []struct {
		name, kind, body string
		supported        bool
	}{
		{"old node", proto.IxQuestion, `{"cancel":true}`, false},
		{"approval", proto.IxPermission, `{"cancel":true}`, true},
		{"answer", proto.IxQuestion, `{"cancel":true,"answers":{"q":"yes"}}`, true},
		{"dismiss", proto.IxQuestion, `{"cancel":true,"dismiss":true}`, true},
		{"keys", proto.IxQuestion, `{"cancel":true,"keys":["esc"]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft, ix, _ := answerFleet(t)
			ix.Kind, ix.CanCancel = tc.kind, tc.supported
			card := pendCard(ft.s, cardbooktest.Card{Ix: ix})
			w := httptest.NewRecorder()
			ft.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+ix.ID+"/resolve", strings.NewReader(tc.body)))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			if _, pending := ft.s.pendingIx(ix.ID); !pending {
				t.Fatal("rejection consumed interaction")
			}
			if r, heard := cardbooktest.Heard(t, &ft.s.fleet.cards, card); heard {
				t.Fatalf("rejection reached runtime: %+v", r)
			}
		})
	}
}

func TestClaimedQuestionCancellationSurvivesDisconnectAndExpiry(t *testing.T) {
	ft := newFleetTest(t)
	st := &slowEndMem{fleetMem: ft.st, entered: make(chan struct{}), release: make(chan struct{})}
	s := New(Options{Hub: ft.f, Store: func() Store { return st }, Logf: t.Logf, Devices: ft.d})
	ix := resumable("cancel-race")
	ix.Kind, ix.CanCancel = proto.IxQuestion, true
	ix.ExpiresAt = time.Now().Add(100 * time.Millisecond)
	s.record(ix)
	p := pendCard(s, cardbooktest.Card{Ix: ix})
	result := make(chan error, 1)
	go func() { result <- s.resolve(ix.ID, proto.Resolution{Cancel: true}) }()
	<-st.entered // resolve claimed the card, but its outcome has not been persisted
	answers := make(chan proto.Resolution, 3)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []context.Context{ctx, context.Background(), context.Background()} {
		go func(c context.Context) { r, _ := s.await(c, p); answers <- r }(c)
	}
	// Both a disconnected waiter and overlapping waiters whose deadline expires
	// must leave the claimed cancellation as the only history write.
	time.Sleep(150 * time.Millisecond) // sleep-ok: outlasts the card's 100 ms expiry while the cancellation is held; moved unchanged from question_cancel_race_test.go (#22704)
	writes := st.written()
	close(st.release)
	if len(writes) != 1 || writes[0] != "cancelled" {
		t.Fatalf("competing outcome writes: %v", writes)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		select {
		case r := <-answers:
			if !r.IsQuestionCancel() {
				t.Fatalf("waiter received %+v", r)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("overlapping waiter remained blocked")
		}
	}
	status, r, ended := s.outcome(ix.ID)
	if status != "cancelled" || !ended || !r.IsQuestionCancel() {
		t.Fatalf("replay: %s %+v %v", status, r, ended)
	}
}
