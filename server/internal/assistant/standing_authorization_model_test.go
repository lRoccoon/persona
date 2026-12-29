//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStandingAuthorizationConfiguredModelAndFallback(t *testing.T) {
	for _, available := range []bool{true, false} {
		name := "configured_model"
		if !available {
			name = "unavailable_model_reaches_user_and_briefing"
		}
		t.Run(name, func(t *testing.T) {
			database := taskRecoveryDatabase(t)
			e := newRouteEnv(t, database, false)
			t.Cleanup(func() { settleService(t, e.s) })
			e.f.ownModels = true
			saveDispatchAuthorizations(t, database, routeStandingGrant())
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body struct{ Model string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "configured-task-judge" {
					t.Errorf("purpose model selection: %+v %v", body, err)
				}
				if !available {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				reply := `{"within_task":true,"complete":true,"proceed":true,"actions":["merge","verify"],"answers":{},"reason":"Merge the task PR and verify locally."}`
				_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": reply}}})
			}))
			defer srv.Close()
			key, err := e.s.models().SealKey("synthetic-test-key")
			if err != nil {
				t.Fatal(err)
			}
			putLaunchers(t, e.s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "task-judge", Kind: "api", API: "messages", BaseURL: srv.URL, Model: "provider-default"}, KeySealed: key})
			setModel(t, e.s, "agent.delegate", ModelBinding{Provider: "launcher.task-judge", Model: "configured-task-judge"})
			ix := proto.Interaction{ID: "configured-judge-card", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPlan,
				ToolName: "ExitPlanMode", Plan: "Merge the pull request, then run local tests.", CreatedAt: decisionNow(), ExpiresAt: time.Now().Add(time.Hour)}
			p := pendCard(e.s, cardbooktest.Card{Ix: ix})
			e.s.record(ix)
			e.s.announce(ix)
			if calls.Load() == 0 {
				t.Fatal("standing judge did not use the configured purpose provider")
			}
			if available {
				answer, heard := cardbooktest.Heard(t, &e.s.fleet.cards, p)
				if !heard {
					t.Fatal("configured model did not approve the eligible card")
				}
				if answer.Approve == nil || !*answer.Approve || answer.Mode != "default" {
					t.Fatalf("plan resolution: %+v", answer)
				}
				return
			}
			if len(decisionsOf(t, database, e.todo.ID)) != 0 {
				t.Fatal("unavailable model created an automatic decision")
			}
			if _, heard := cardbooktest.Heard(t, &e.s.fleet.cards, p); heard {
				t.Fatal("unavailable model automatically answered the card")
			}
			waitFor(t, "manual fallback push with no supervisor tick (the card must not wait on a supervisor)", func() bool { return e.pushesOf(ix.ID) == 1 })
			if e.s.briefingOn() {
				facts := e.s.briefFactsAt(t.Context(), time.Now().Add(time.Second), "")
				if facts.Confirmations.UserNotified != 1 || facts.Confirmations.AutoAuthorized != 0 || len(facts.Confirmations.Sources) != 1 || facts.Confirmations.Sources[0].Kind != proto.IxPlan {
					t.Fatalf("manual fallback briefing counts: %+v", facts.Confirmations)
				}
				facts.Lang = "en"
				facts.ConfirmationLines = e.s.confirmationLines(i18n.En, e.s.briefConfirmationsAt(t.Context(), time.Now().Add(time.Second), e.s.location(t.Context())))
				_, plain, _ := e.s.briefCard(facts, "Morning briefing", "")
				if !strings.Contains(plain, "1 confirmation cards sent to you") {
					t.Fatalf("manual fallback absent from briefing: %s", plain)
				}
				t.Logf("MODEL_UNAVAILABLE_BRIEFING\n%s", plain)
			}
		})
	}
}

type standingTimeoutModel struct{ calls int }

func (m *standingTimeoutModel) JSON(ctx context.Context, _, _ string, _ any) error {
	m.calls++
	<-ctx.Done()
	return ctx.Err()
}

func TestStandingAuthorizationSlowJudgeReturnsManualCard(t *testing.T) {
	database := taskRecoveryDatabase(t)
	e := newRouteEnv(t, database, false)
	e.s.fleet.judgeWait = time.Second // not the 5 s: what counts is that the card goes on once the route's time is up
	t.Cleanup(func() { settleService(t, e.s) })
	saveDispatchAuthorizations(t, database, routeStandingGrant())
	m := &standingTimeoutModel{}
	e.s.standingJudgeModel = m
	ix := proto.Interaction{ID: "slow-judge-card", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPlan,
		ToolName: "ExitPlanMode", Plan: "Merge the current pull request and verify locally.", CreatedAt: decisionNow(), ExpiresAt: time.Now().Add(time.Hour)}
	p := pendCard(e.s, cardbooktest.Card{Ix: ix})
	e.s.record(ix)
	start := time.Now()
	e.s.announce(ix)
	elapsed := time.Since(start)
	if m.calls != 1 || elapsed > e.s.fleet.judgeWait+3*time.Second {
		t.Fatalf("slow judge blocked manual routing: calls=%d elapsed=%s", m.calls, elapsed)
	}
	t.Logf("Slow judge returned to manual routing after %s", elapsed)
	if _, heard := cardbooktest.Heard(t, &e.s.fleet.cards, p); heard {
		t.Fatal("timed-out judge answered the card")
	}
	waitFor(t, "timeout manual fallback push with no supervisor tick (the card must not wait on a supervisor)", func() bool { return e.pushesOf(ix.ID) == 1 })
	counts := e.s.briefConfirmationsAt(t.Context(), time.Now().Add(time.Second), time.UTC)
	if counts.UserNotified != 1 || counts.AutoAuthorized != 0 {
		t.Fatalf("timeout confirmation counts: %+v", counts)
	}
}
