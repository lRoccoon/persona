//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisorAnswersOptionlessQuestion(t *testing.T) {
	for _, structured := range []bool{false, true} {
		name := "legacy"
		if structured {
			name = "structured"
		}
		t.Run(name, func(t *testing.T) {
			database := todoTestDB(t)
			e := newRouteEnv(t, repositorystore.New(database), true)
			question := "What should I work on next?"
			answer := "Fix delivery ownership, then question routing.\nKeep both PRs Draft."
			done := make(chan error, 1)
			go func() {
				_, err := e.s.toolAskUser(context.Background(), "mac", "worker-1", json.RawMessage(`{"decision_scope":"internal","wait":true,"questions":[{"question":"What should I work on next?"}]}`))
				done <- err
			}()
			var ix proto.Interaction
			waitFor(t, "optionless question", func() bool {
				for _, q := range e.s.pendingQuestions() {
					if q.SessionID == "worker-1" {
						ix = q
						return true
					}
				}
				return false
			})
			e.noticeWith("lead1", "interaction_id="+ix.ID)
			args := map[string]any{"machine": "mac", "session_id": "worker-1", "interaction_id": ix.ID, "reason": "Within the assigned task"}
			if structured {
				args["answer_items"] = []any{map[string]any{"question": question, "options": []string{answer}}}
			} else {
				args["answers"] = map[string]string{question: answer}
			}
			if _, err := runJSON(t, e.s, "lead1", "interaction_answer", args); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			_, resolution, ok := e.s.outcome(ix.ID)
			if !ok || resolution.Answers[question] != answer || resolution.AnsweredBy != proto.AnsweredByAssistant {
				t.Fatalf("answer not preserved with supervisor provenance: %+v", resolution)
			}
			var decisions []db.TodoDecisionRow
			waitFor(t, "supervisor text decision", func() bool {
				decisions, _ = database.ListTodoDecisions(t.Context(), e.todo.ID, false)
				return len(decisions) == 1
			})
			if d := decisions[0]; d.Question != question || d.Choice != answer || d.Source != db.DecisionAgent || d.SourceSession != "lead1" {
				t.Fatalf("wrong decision: %+v", d)
			}
		})
	}
}

func TestOptionlessAnswersRejectEmptyAndMultipleTexts(t *testing.T) {
	for _, answer := range []any{"", " \n ", []string{}, []string{"one", "two"}, 42, nil} {
		ix := askOn("optionless", "Explain the scope", false)
		raw, _ := json.Marshal(map[string]any{"Explain the scope": answer})
		if got, err := interactionAnswers(ix, raw); err == nil {
			t.Fatalf("accepted invalid text %#v: %v", answer, got)
		}
	}
}

func TestOptionlessAnswerDoesNotExpandUnattendedDelegation(t *testing.T) {
	ix := askOn("text-delegate", "Explain the scope", false)
	got := delegateResult(ix, delegateOut{Decision: "answer", Answers: map[string]json.RawMessage{"Explain the scope": json.RawMessage(`"Invent a new scope"`)}}, time.Now(), i18n.Default)
	if got.Answer || got.Ask == nil {
		t.Fatalf("unattended delegation authored free text: %+v", got)
	}
}
