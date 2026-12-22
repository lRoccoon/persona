//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestInvestigationOwnerCancellationRecordsSourceAndClosesFollowUp(t *testing.T) {
	st := taskRecoveryDatabase(t)
	s, _, parent := findingTaskWithHub(t, st)
	report := reportFindings(t, s, parent, []investigationFinding{investigateLogs})
	ctx := context.Background()
	receiver, err := s.newTodo(ctx, investigateLogs.Next, "", "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, receiver.ID, "conv1", []string{investigateLogs.Next}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmTestFindings(s, parent.ID, report.Version, findingDisposition{ID: investigateLogs.ID, FollowUp: receiver.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, receiver.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": reviewNeedsUser, "why_owner": whyPriority, "reason": "Continue the recovery?", "recommend": "Stop work", "options": []map[string]string{{"label": "Stop work", "leads_to": "Abandon the requested recovery"}, {"label": "Continue", "leads_to": "Keep investigating"}}, "cost_of_waiting": "No dependent work is blocked"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "owner card", func() bool { return askOf(s, receiver.ID) != nil })
	rec := answerAsk(s, receiver.ID, map[string]string{"option": "Stop work"})
	if rec.Code != 200 {
		t.Fatalf("owner answer: %d %s", rec.Code, rec.Body.String())
	}
	rows, err := st.ListTodoDecisions(ctx, receiver.ID, false)
	if err != nil || len(rows) != 1 {
		t.Fatalf("owner ledger: %+v %v", rows, err)
	}
	d := rows[0]
	d.CreatedAt = d.CreatedAt.UTC()
	if _, err := reviewErr(s, receiver.ID, map[string]any{"verdict": reviewCancelled, "note": "Stop work"}); err == nil {
		t.Fatal("a note alone bypassed the finding guard")
	}
	if _, err := reviewErr(s, receiver.ID, map[string]any{"verdict": reviewCancelled, "owner_cancel_decision_id": d.ID, "note": "The owner chose to abandon the recovery."}); err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, receiver.ID)
	if got.DoneAt == nil || got.DoneBy != db.DoneByCancelled {
		t.Fatalf("follow-up not cancelled: %+v", got)
	}
	source := todoNow(s, parent.ID).Supervision.Investigation
	f := source.Items[0]
	if !reflect.DeepEqual(f.OwnerAbandonments[receiver.ID], d) || f.Disposition.FollowUp != receiver.ID || f.Disposition.Done != "" {
		t.Fatalf("source lost binding or fabricated completion: %+v", f)
	}
	if findingActionMet(got.Supervision, f.Next) {
		t.Fatal("abandonment became a completed action")
	}
	currentParent := todoNow(s, parent.ID)
	if err := s.investigationTransitionError(ctx, currentParent, currentParent.Supervision, nil); err != nil {
		t.Fatalf("owner abandonment left the source blocked: %v", err)
	}
	ledgers, err := st.ListTodoSupervision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var persisted investigationFindings
	for _, row := range ledgers {
		if row.TodoID == parent.ID {
			if err := json.Unmarshal(row.InvestigationFindings, &persisted); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(persisted.Items) != 1 || !reflect.DeepEqual(persisted.Items[0].OwnerAbandonments[receiver.ID], d) {
		t.Fatalf("source abandonment not durable: %+v", persisted)
	}
	raw, _ := json.Marshal(map[string]any{"id": receiver.ID})
	out, err := s.toolTodoGet(ctx, "", "conv1", raw)
	if err != nil || !strings.Contains(out, "owner_abandoned_follow_ups") || !strings.Contains(out, d.ID) || !strings.Contains(out, parent.ID) {
		t.Fatalf("binding/decision not readable: %s %v", out, err)
	}
	// Cancellation must not erase the source record, and retries must be idempotent.
	if _, err := reviewErr(s, receiver.ID, map[string]any{"verdict": reviewCancelled, "owner_cancel_decision_id": d.ID, "note": "Same owner choice."}); err != nil {
		t.Fatal(err)
	}
}

func TestInvestigationOwnerCancellationRejectsUnverifiedDecisions(t *testing.T) {
	for _, name := range []string{"agent", "manual without card", "superseded", "before report", "other task", "foreign supervisor"} {
		t.Run(name, func(t *testing.T) {
			s, parent, receiver := receivedFindingReadFixture(t, true)
			pts := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
			store := &memOwnerDropStore{profileTaskStore: pts}
			s.setStore(func() Store { return store })
			d := db.TodoDecisionRow{ID: "dec_owner", TodoID: receiver.ID, Question: "Continue?", Choice: "Stop work", Source: db.DecisionCard, SourceMessage: "question-card", SourceMachine: "box", SourceSession: "agent", CreatedAt: time.Now().UTC()}
			switch name {
			case "agent":
				d.Source = db.DecisionAgent
			case "manual without card":
				d.Source = db.DecisionManual
				d.SourceMachine = ""
				d.SourceSession = ""
				d.SourceMessage = ""
			case "superseded":
				d.SupersededBy = "dec_later"
			case "before report":
				d.CreatedAt = parent.Supervision.Investigation.Items[0].ReportedAt.Add(-time.Minute)
			case "other task":
				d.TodoID = "other"
			case "foreign supervisor":
				s.todos.mu.Lock()
				s.todos.todos[parent.ID].Supervision.Supervisor = "other"
				s.todos.mu.Unlock()
			}
			store.decisions = []db.TodoDecisionRow{d}
			if err := s.recordFollowUpAbandonment(context.Background(), "conv1", receiver, d.ID); err == nil {
				t.Fatal("unverified decision abandoned source")
			}
			if len(todoNow(s, parent.ID).Supervision.Investigation.Items[0].OwnerAbandonments) != 0 {
				t.Fatal("rejected cancellation mutated the source")
			}
		})
	}
	t.Run("archived_parent_supervisor_allowed_for_main", func(t *testing.T) {
		s, parent, receiver := receivedFindingReadFixture(t, true)
		store := &memOwnerDropStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
		s.setStore(func() Store { return store })
		setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
		s.todos.mu.Lock()
		s.todos.todos[parent.ID].Supervision.Supervisor = "archived-dir"
		s.todos.mu.Unlock()
		if _, err := s.setArchived(context.Background(), "server", "archived-dir", true, titleByUser); err != nil {
			t.Fatal(err)
		}
		d := db.TodoDecisionRow{ID: "dec_owner", TodoID: receiver.ID, Question: "Continue?", Choice: "Stop work", Source: db.DecisionCard, SourceMessage: "question-card", SourceMachine: "box", SourceSession: "agent", CreatedAt: time.Now().UTC()}
		store.decisions = []db.TodoDecisionRow{d}
		if err := s.recordFollowUpAbandonment(context.Background(), "conv1", receiver, d.ID); err != nil {
			t.Fatalf("main failed owner abandonment for archived parent: %v", err)
		}
	})
}

func TestTaskDecidedRelayCannotAuthorizeOwnerAbandonment(t *testing.T) {
	for _, recommended := range []bool{false, true} {
		t.Run(map[bool]string{false: "other option", true: "recommended"}[recommended], func(t *testing.T) {
			st := taskRecoveryDatabase(t)
			s, _, parent := findingTaskWithHub(t, st)
			report := reportFindings(t, s, parent, []investigationFinding{investigateLogs})
			ctx := context.Background()
			receiver, err := s.newTodo(ctx, investigateLogs.Next, "", "conv1", "", false)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.superviseTodo(ctx, receiver.ID, "conv1", []string{investigateLogs.Next}, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := confirmTestFindings(s, parent.ID, report.Version, findingDisposition{ID: investigateLogs.ID, FollowUp: receiver.ID}); err != nil {
				t.Fatal(err)
			}
			recommend := "Continue"
			if recommended {
				recommend = "Stop work"
			}
			if _, err := reviewErr(s, receiver.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": reviewNeedsUser, "why_owner": whyPriority, "reason": "Continue the recovery?", "recommend": recommend, "options": []map[string]string{{"label": "Stop work", "leads_to": "Abandon the recovery"}, {"label": "Continue", "leads_to": "Keep investigating"}}, "cost_of_waiting": "No dependent work is blocked"}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "owner card", func() bool { return askOf(s, receiver.ID) != nil })
			raw, _ := json.Marshal(map[string]any{"todo_id": receiver.ID, "option": "Stop work", "said": "The owner told me to stop"})
			if _, err := s.toolTaskDecided(ctx, "server", "conv1", raw); err != nil {
				t.Fatal(err)
			}
			rows, err := st.ListTodoDecisions(ctx, receiver.ID, false)
			if err != nil || len(rows) != 1 || rows[0].SourceMachine != "server" || rows[0].SourceSession != "conv1" {
				t.Fatalf("relay lost its provenance: %+v %v", rows, err)
			}
			if err := s.recordFollowUpAbandonment(ctx, "conv1", todoNow(s, receiver.ID), rows[0].ID); err == nil {
				t.Fatal("an Agent-relayed choice authorized owner abandonment")
			}
			if len(todoNow(s, parent.ID).Supervision.Investigation.Items[0].OwnerAbandonments) != 0 {
				t.Fatal("relayed choice changed source finding")
			}
		})
	}
}
