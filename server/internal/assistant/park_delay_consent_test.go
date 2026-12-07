//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func internalParkArgs() map[string]any {
	until := time.Now().UTC().Add(12 * time.Hour).Format(time.RFC3339Nano)
	return map[string]any{
		"verdict": "parked", "reason": "Our deployment queue is done for tonight; our next step can wait until morning",
		"waiting_on": "date", "until": until,
		"evidence": map[string]any{"kind": "date", "next_actor": "internal", "target": "our next deployment batch",
			"wake": "The supervisor chooses to continue the remaining deployment batch"},
	}
}

func externalDateParkArgs() map[string]any {
	a := internalParkArgs()
	a["reason"] = "Wait for the announced release window before publishing"
	e := a["evidence"].(map[string]any)
	e["next_actor"], e["target"], e["wake"] = "external", "the announced release window", "The release window opens"
	return a
}

func parkDelayAsk(t *testing.T, s *Service, id string) *acceptAsk {
	t.Helper()
	a := askOf(s, id)
	if a == nil || a.Check != parkDelayCheck || len(a.Options) != 2 {
		t.Fatalf("no postponement consent ask: %+v", a)
	}
	if !a.Deadline.IsZero() || a.Reversible {
		t.Fatalf("postponement consent must never default: deadline=%v reversible=%v", a.Deadline, a.Reversible)
	}
	return a
}

func TestParkDelayConsentExternalDateParksUnchanged(t *testing.T) {
	s, _, todo := newSupervisedServiceOn(t, taskRecoveryDatabase(t))
	if _, err := reviewErr(s, todo.ID, externalDateParkArgs()); err != nil {
		t.Fatalf("external date park refused: %v", err)
	}
	cur := todoNow(s, todo.ID)
	if cur.Supervision.State != reviewParked || cur.Supervision.parking() == nil || askOf(s, todo.ID) != nil {
		t.Fatalf("external wait did not park normally: state=%q parking=%+v ask=%+v", cur.Supervision.State, cur.Supervision.parking(), askOf(s, todo.ID))
	}
}

func TestParkDelayConsentAsksBeforeParking(t *testing.T) {
	s, _, todo := newSupervisedServiceOn(t, taskRecoveryDatabase(t))
	before := len(todoNow(s, todo.ID).Supervision.Reviews)
	out, err := reviewErr(s, todo.ID, internalParkArgs())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "was NOT parked") || !strings.Contains(out, "owner was asked") {
		t.Fatalf("park did not become a consent decision: %q", out)
	}
	cur := todoNow(s, todo.ID)
	if cur.Supervision.State != reviewNeedsUser || cur.Supervision.parking() != nil {
		t.Fatalf("consent call parked: %+v", cur.Supervision)
	}
	if len(cur.Supervision.Reviews) != before+1 || cur.Supervision.Reviews[len(cur.Supervision.Reviews)-1].ParkDelay == nil {
		t.Fatalf("consent review lost its pending park: %+v", cur.Supervision.Reviews)
	}
	parkDelayAsk(t, s, todo.ID)
}

func TestParkDelayConsentAgreeParksOnlyAfterAnswer(t *testing.T) {
	s, _, todo := newSupervisedServiceOn(t, taskRecoveryDatabase(t))
	a := internalParkArgs()
	if _, err := reviewErr(s, todo.ID, a); err != nil {
		t.Fatal(err)
	}
	ask := parkDelayAsk(t, s, todo.ID)
	label := i18nParkDelayLabel(s, true)
	result, err := s.chooseOption(context.Background(), todo.ID, "", label)
	if err != nil || !result.taken {
		t.Fatalf("agree answer: result=%+v err=%v", result, err)
	}
	cur := todoNow(s, todo.ID)
	if cur.Supervision.State != reviewParked || cur.Supervision.parking() == nil {
		t.Fatalf("agreed delay was not parked: state=%q", cur.Supervision.State)
	}
	p := cur.Supervision.parking()
	wantUntil, _ := time.Parse(time.RFC3339Nano, a["until"].(string))
	if !p.Until.Equal(wantUntil) || p.Reason != a["reason"] || p.Evidence == nil || p.Evidence.NextActor != "internal" {
		t.Fatalf("original park was not preserved: %+v", p)
	}
	r := cur.Supervision.Reviews[len(cur.Supervision.Reviews)-2]
	if r.ParkDelay == nil || r.ParkDelay.ConsumedAt == nil || !r.ParkDelay.DidPark {
		t.Fatalf("consent was not recorded: %+v", r.ParkDelay)
	}
	if got := pendingKinds(s, todo.ID); slices.Contains(got, sigCheck) {
		t.Fatalf("agree woke the supervisor as if work should continue: %v", got)
	}
	if ask := askOf(s, todo.ID); ask != nil && ask.AcceptedAt.IsZero() {
		t.Fatal("answered consent card is still pending")
	}
	_ = ask
}

func TestParkDelayConsentNowDoesNotParkAndWakesSupervisor(t *testing.T) {
	s, f, todo := newSupervisedServiceOn(t, taskRecoveryDatabase(t))
	if _, err := reviewErr(s, todo.ID, internalParkArgs()); err != nil {
		t.Fatal(err)
	}
	beforeSends := len(sentToAgent(f))
	label := i18nParkDelayLabel(s, false)
	result, err := s.chooseOption(context.Background(), todo.ID, "", label)
	if err != nil || !result.taken {
		t.Fatalf("now answer: result=%+v err=%v", result, err)
	}
	cur := todoNow(s, todo.ID)
	if cur.Supervision.State == reviewParked || cur.Supervision.parking() != nil {
		t.Fatalf("do-it-now answer parked: %+v", cur.Supervision)
	}
	r := cur.Supervision.Reviews[len(cur.Supervision.Reviews)-1]
	if r.ParkDelay == nil || r.ParkDelay.ConsumedAt == nil || r.ParkDelay.DidPark {
		t.Fatalf("now answer did not consume consent without parking: %+v", r.ParkDelay)
	}
	if !hasPendingKindPrefix(s, todo.ID, sigCheck+":"+checkDecidedReport) {
		t.Fatalf("do-it-now did not wake the supervisor: %v", pendingKinds(s, todo.ID))
	}
	if len(sentToAgent(f)) != beforeSends {
		t.Fatal("consent answer was relayed to the worker as a work instruction")
	}
}

func TestParkDelayConsentFreeTextAndFixedAnswersNeverPark(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer string
	}{
		{"free text", "先继续做，不用等"},
		{"decide yourself", respondDecideYourself},
		{"not what I asked", respondNotAsked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := newSupervisedServiceOn(t, taskRecoveryDatabase(t))
			if _, err := reviewErr(s, todo.ID, internalParkArgs()); err != nil {
				t.Fatal(err)
			}
			asked := askOf(s, todo.ID).AskedAt.Format(timeKeyLayout)
			if tc.answer == respondDecideYourself || tc.answer == respondNotAsked {
				ok, err := s.ownerCannotAnswer(context.Background(), todo.ID, asked, tc.answer)
				if err != nil || !ok {
					t.Fatalf("fixed answer: ok=%v err=%v", ok, err)
				}
			} else {
				if _, err := s.answerDecisionText(context.Background(), todo.ID, asked, tc.answer); err != nil {
					t.Fatal(err)
				}
			}
			cur := todoNow(s, todo.ID)
			if cur.Supervision.State == reviewParked || cur.Supervision.parking() != nil {
				t.Fatalf("%s parked the task without agreeing: %+v", tc.name, cur.Supervision)
			}
		})
	}
}

func TestParkDelayConsentMissingEvidenceAsksInsteadOfHardRefusal(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"no evidence", func(a map[string]any) { delete(a, "evidence") }},
		{"empty target and actor", func(a map[string]any) {
			e := a["evidence"].(map[string]any)
			delete(e, "target")
			delete(e, "next_actor")
		}},
		{"missing actor with an internal target", func(a map[string]any) {
			delete(a["evidence"].(map[string]any), "next_actor")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := newSupervisedServiceOn(t, taskRecoveryDatabase(t))
			a := internalParkArgs()
			tc.edit(a)
			if _, err := reviewErr(s, todo.ID, a); err != nil {
				t.Fatalf("internal delay was hard-refused instead of asked: %v", err)
			}
			cur := todoNow(s, todo.ID)
			if cur.Supervision.State != reviewNeedsUser || cur.Supervision.parking() != nil {
				t.Fatalf("missing-evidence delay did not reach consent: %+v", cur.Supervision)
			}
			parkDelayAsk(t, s, todo.ID)
		})
	}
}

func TestParkDelayConsentConditionedOwnNextStepStaysExternal(t *testing.T) {
	for _, reason := range []string{
		"After the upstream release completes we can continue our deployment batch",
		"Resume our work after the release window opens",
		"We can continue once CI passes",
		"我们可以继续，等上游发布窗口打开后再部署", // i18n-ignore: test fixture matching supervisor prose
	} {
		t.Run(reason, func(t *testing.T) {
			s, _, todo := newSupervisedServiceOn(t, taskRecoveryDatabase(t))
			a := externalDateParkArgs()
			a["reason"] = reason
			e := a["evidence"].(map[string]any)
			e["next_actor"], e["target"] = "external", "upstream release 42"
			if _, err := reviewErr(s, todo.ID, a); err != nil {
				t.Fatal(err)
			}
			if cur := todoNow(s, todo.ID); cur.Supervision.State != reviewParked || askOf(s, todo.ID) != nil {
				t.Fatalf("conditioned external wait was converted to consent: reason=%q %+v", reason, cur.Supervision)
			}
		})
	}
}

func TestParkDelayConsentOwnScheduleWordingStillAsks(t *testing.T) {
	p := Parked{WaitingOn: parkDate, Reason: "Resume our work until morning", Evidence: &ParkEvidence{Kind: "date", NextActor: nextActorInternal, Target: "our next step"}}
	if !internalParkDelay(p) {
		t.Fatal("a personal schedule (until morning) must not be treated as an external dependency")
	}
}

func TestParkDelayConsentRecommendedOptionIsFirst(t *testing.T) {
	s, _, todo := newSupervisedServiceOn(t, taskRecoveryDatabase(t))
	if _, err := reviewErr(s, todo.ID, internalParkArgs()); err != nil {
		t.Fatal(err)
	}
	a := parkDelayAsk(t, s, todo.ID)
	if len(a.Options) != 2 || a.Options[0].Label != a.Recommend || string(a.Options[0].ID) != parkDelayOptionNow {
		t.Fatalf("recommended option must be first exactly once: recommend=%q options=%+v", a.Recommend, a.Options)
	}
	if string(a.Options[1].ID) != parkDelayOptionAgree {
		t.Fatalf("agree must be the second option: %+v", a.Options)
	}
	if got := listedAsk(t, s, todo.ID); got["recommend"] != a.Recommend {
		t.Fatalf("projected recommend=%v, want %q", got["recommend"], a.Recommend)
	}
}

func TestParkDelayConsentAnswerSurvivesRestartAndDoesNotReparkTwice(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, _, todo := newSupervisedServiceOn(t, database)
	if _, err := reviewErr(s, todo.ID, internalParkArgs()); err != nil {
		t.Fatal(err)
	}
	label := i18nParkDelayLabel(s, true)
	if _, err := s.chooseOption(context.Background(), todo.ID, "", label); err != nil {
		t.Fatal(err)
	}
	before := len(todoNow(s, todo.ID).Supervision.Reviews)
	again, _ := restartedOn(t, database)
	if err := again.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	cur := todoNow(again, todo.ID)
	if cur.Supervision.State != reviewParked || cur.Supervision.parking() == nil || len(cur.Supervision.Reviews) != before {
		t.Fatalf("consented park lost after restart: state=%q reviews=%d want=%d", cur.Supervision.State, len(cur.Supervision.Reviews), before)
	}
	if result, err := again.chooseOption(context.Background(), todo.ID, "", label); err != nil || result.taken {
		t.Fatalf("a stale consent card was accepted twice: result=%+v err=%v", result, err)
	}
	if after := len(todoNow(again, todo.ID).Supervision.Reviews); after != before {
		t.Fatalf("duplicate answer appended another review: %d -> %d", before, after)
	}
}

func i18nParkDelayLabel(s *Service, agree bool) string {
	a := askOf(s, onlyTodo(s).ID)
	id := parkDelayOptionNow
	if agree {
		id = parkDelayOptionAgree
	}
	for _, o := range a.Options {
		if string(o.ID) == id {
			return o.Label
		}
	}
	return ""
}

func hasPendingKind(s *Service, id, kind string) bool {
	return slices.Contains(pendingKinds(s, id), kind)
}

func hasPendingKindPrefix(s *Service, id, prefix string) bool {
	return slices.ContainsFunc(pendingKinds(s, id), func(kind string) bool { return strings.HasPrefix(kind, prefix) })
}
