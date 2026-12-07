//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type findingTodoStateStore interface {
	ReadTodoState(context.Context, string) (db.TodoStateRow, error)
	WriteTodoState(context.Context, db.TodoStateRow, db.TodoStateRecord, db.TodoStateProjection) error
	CheckTodoAsk(context.Context, string, string) error
}

func issueDecisionRows(t *testing.T, s *Service, id string) []db.TodoDecisionRow {
	t.Helper()
	st := s.todoDB()
	if st == nil {
		t.Fatal("decision store is unavailable")
	}
	rows, err := st.ListTodoDecisions(t.Context(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func seedFindingDropAsk(t *testing.T, s *Service, todo Todo, recommend string, options []DecisionOption) (*investigationFindings, *acceptAsk) {
	t.Helper()
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool {
		v.State = reviewNeedsUser
		return true
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if database, ok := s.store().(findingTodoStateStore); ok {
		prior, err := database.ReadTodoState(context.Background(), todo.ID)
		if err != nil {
			t.Fatal(err)
		}
		next := prior.State
		canWait := false
		next.ExecutionState, next.AskID, next.CanWait, next.WaitActor =
			"waiting_owner", projection.DecisionAskID(at), &canWait, ""
		if err := database.WriteTodoState(context.Background(), prior, next, db.TodoStateProjection{Todo: prior.Legacy}); err != nil {
			t.Fatal(err)
		}
		if err := database.CheckTodoAsk(context.Background(), todo.ID, projection.DecisionAskID(at)); err != nil {
			t.Fatalf("seed finding-drop ask: %v", err)
		}
	}
	a := &acceptAsk{
		MessageID:  "om_finding_drop",
		Messages:   []string{"om_finding_drop"},
		AskedAt:    at,
		Conclusion: true,
		Outcome:    outcomeDecide,
		Reason:     "Drop investigation finding logs?",
		WhyOwner:   whyIrreversible,
		Recommend:  recommend,
		Options:    options,
	}
	s.accept.mu.Lock()
	if !s.accept.loaded {
		s.accept.loaded = true
		s.accept.asks = map[string]*acceptAsk{}
	}
	s.accept.asks[todo.ID] = a
	s.accept.mu.Unlock()
	return report, a
}

func findingDropOptions() []DecisionOption {
	return []DecisionOption{
		{Label: "Keep", LeadsTo: "Keep investigating the missing log"},
		{Label: "Drop", LeadsTo: "Leave this finding as accepted risk"},
	}
}

func postAcceptFindingDrop(s *Service, todo Todo, a *acceptAsk, option string, owner bool) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{
		"asked_at": a.AskedAt.UTC().Format(timeKeyLayout),
		"option":   option,
	})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+url.PathEscape(todo.ID)+"/accept", strings.NewReader(string(body)))
	if owner {
		ownerAppHeaders(r)
	} else {
		r.Header.Set(RoleHeader, roleFull)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec
}

func postAskFindingDrop(s *Service, todo Todo, a *acceptAsk, body string, owner bool) *httptest.ResponseRecorder {
	ask := askDecisionPrefix + a.AskedAt.UTC().Format(timeKeyLayout)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+url.PathEscape(todo.ID)+"/asks/"+url.PathEscape(ask)+"/answer", strings.NewReader(body))
	if owner {
		ownerAppHeaders(r)
	} else {
		r.Header.Set(RoleHeader, roleFull)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec
}

func postBatchFindingDrop(s *Service, todo Todo, option string, owner bool) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(map[string]any{
		"items": []map[string]string{{"todo_id": todo.ID, "option": option}},
	})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/decisions/batch", strings.NewReader(string(raw)))
	if owner {
		ownerAppHeaders(r)
	} else {
		r.Header.Set(RoleHeader, roleFull)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec
}

func TestIssue17981TodoGetPrintsDecisionIDs(t *testing.T) {
	s, todo := findingTask(t, todoTestDB(t))
	st := s.todoDB()
	if st == nil {
		t.Fatal("decision store is unavailable")
	}
	if ok, err := s.insertDecision(t.Context(), st, db.TodoDecisionRow{
		ID: "dec_todo_get_visible", TodoID: todo.ID, Question: "Which path?", Choice: "Keep the safe path",
		Reason: "The safer path is already supported.", Source: db.DecisionManual, CreatedAt: decisionNow(),
	}); err != nil || !ok {
		t.Fatalf("insert decision: ok=%v err=%v", ok, err)
	}
	out, err := s.toolTodoGet(t.Context(), "server", "conv1", mustJSON(map[string]any{"id": todo.ID}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[dec_todo_get_visible]", "Which path?", "Keep the safe path"} {
		if !strings.Contains(out, want) {
			t.Fatalf("todo_get output lacks %q:\n%s", want, out)
		}
	}
}

func TestIssue17981OwnerFindingDropProvenanceRoutes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		recommend string
		answer    func(*Service, Todo, *acceptAsk) *httptest.ResponseRecorder
	}{
		{
			name:      "accept_recommended",
			recommend: "Drop",
			answer: func(s *Service, todo Todo, a *acceptAsk) *httptest.ResponseRecorder {
				return postAcceptFindingDrop(s, todo, a, "Drop", true)
			},
		},
		{
			name:      "accept_plain_ok",
			recommend: "Drop",
			answer: func(s *Service, todo Todo, a *acceptAsk) *httptest.ResponseRecorder {
				return postAcceptFindingDrop(s, todo, a, "", true)
			},
		},
		{
			name:      "accept_other_option",
			recommend: "Keep",
			answer: func(s *Service, todo Todo, a *acceptAsk) *httptest.ResponseRecorder {
				return postAcceptFindingDrop(s, todo, a, "Drop", true)
			},
		},
		{
			name:      "ask_option",
			recommend: "Keep",
			answer: func(s *Service, todo Todo, a *acceptAsk) *httptest.ResponseRecorder {
				return postAskFindingDrop(s, todo, a, `{"option":"Drop"}`, true)
			},
		},
		{
			name:      "ask_text",
			recommend: "Keep",
			answer: func(s *Service, todo Todo, a *acceptAsk) *httptest.ResponseRecorder {
				return postAskFindingDrop(s, todo, a, `{"text":"Drop"}`, true)
			},
		},
		{
			name:      "batch_recommended",
			recommend: "Drop",
			answer: func(s *Service, todo Todo, _ *acceptAsk) *httptest.ResponseRecorder {
				return postBatchFindingDrop(s, todo, "Drop", true)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := findingTaskWithHub(t, todoTestDB(t))
			report, a := seedFindingDropAsk(t, s, todo, tc.recommend, findingDropOptions())
			before := len(f.agentSent)
			rec := tc.answer(s, todo, a)
			if rec.Code != http.StatusOK {
				t.Fatalf("answer = %d %s", rec.Code, rec.Body.String())
			}
			if got := len(f.agentSent); got != before {
				t.Fatalf("finding-drop answer reached the worker: %d sends", got-before)
			}
			rows := issueDecisionRows(t, s, todo.ID)
			if len(rows) != 1 {
				t.Fatalf("decisions = %+v", rows)
			}
			row := rows[0]
			if row.Source != db.DecisionManual || row.Choice != "Drop" ||
				row.SourceMessage != findingOwnerDecisionPrefix+row.ID || strings.TrimSpace(row.Reason) == "" {
				t.Fatalf("drop provenance = %+v", row)
			}
			if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: investigateLogs.ID, Drop: row.ID}); err != nil {
				t.Fatalf("owner-app provenance did not unlock the drop: %v", err)
			}
			got := askOf(s, todo.ID)
			wantNote := i18n.T(s.botLang(t.Context()), "assistant-reports.decision_chosen_for_supervisor",
				i18n.Args{"option": "Drop"})
			if got == nil || got.AcceptedAt.IsZero() || got.TextDelivery != decisionTextRecorded ||
				acceptedNote(s.botLang(t.Context()), got) != wantNote {
				t.Fatalf("card was not marked for supervisor follow-up: %+v", got)
			}
		})
	}
}

func findingDropPress(todo Todo, a *acceptAsk, option string) json.RawMessage {
	var press botcard.CardAction
	press.Operator.OpenID = "ou_owner"
	press.Context.MessageID = a.MessageID
	press.Action.Value = map[string]any{"a": "accept", "id": todo.ID, "opt": option}
	return mustJSON(press)
}

func TestFindingDropLarkOwnerButton(t *testing.T) {
	needsLarkLayer(t)
	for _, tc := range []struct{ name, recommend, option string }{
		{"option", "Keep", "Drop"},
		{"recommendation", "Drop", ""},
		{"keep", "Drop", "Keep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := findingTaskWithHub(t, todoTestDB(t))
			report, a := seedFindingDropAsk(t, s, todo, tc.recommend, findingDropOptions())
			before := len(sentToAgent(f))
			resp, err := s.FeishuAction(t.Context(), FeishuAction{Event: findingDropPress(todo, a, tc.option), VerifiedOwnerButton: true})
			if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
				t.Fatalf("owner button response = %+v, err = %v", resp, err)
			}
			rows := issueDecisionRows(t, s, todo.ID)
			if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].Reason == "" {
				t.Fatalf("expected one manual decision with a reason, got %+v", rows)
			}
			row := rows[0]
			if got := askOf(s, todo.ID); got.AcceptedAt.IsZero() || got.TextDelivery != decisionTextRecorded || len(sentToAgent(f)) != before {
				t.Fatalf("decision was not handed back to the supervisor: %+v", got)
			}
			if tc.option == "Keep" {
				if row.Choice != "Keep" || row.SourceMessage != "" {
					t.Fatalf("Keep wrote an unexpected decision: %+v", row)
				}
				return
			}
			_, err = confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: investigateLogs.ID, Drop: row.ID})
			if row.Choice != "Drop" || row.SourceMessage != findingOwnerDecisionPrefix+row.ID || err != nil {
				t.Fatalf("card closed with source_message=%q, choice=%q, findings review=%v", row.SourceMessage, row.Choice, err)
			}
		})
	}
}

func TestFindingDropLarkRejectsUnverifiedAndGroupedAnswers(t *testing.T) {
	needsLarkLayer(t)
	s, _, todo := findingTaskWithHub(t, todoTestDB(t))
	_, a := seedFindingDropAsk(t, s, todo, "Drop", findingDropOptions())
	// Make the decision come through every other eligibility check. The finding itself still requires individual review.
	s.accept.mu.Lock()
	a.WhyOwner, a.Reversible, a.Deadline = whyPriority, true, a.AskedAt.Add(time.Hour)
	s.accept.mu.Unlock()
	for _, tc := range []struct {
		name, option, card string
		verified           bool
		want               string
	}{
		{"unverified drop", "Drop", a.MessageID, false, "error"},
		{"unverified keep", "Keep", a.MessageID, false, "error"},
		{"unverified recommendation", "", a.MessageID, false, "error"},
		{"missing message ID", "Drop", "", true, "error"},
		{"stale card", "Drop", "om_stale", true, "info"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var press botcard.CardAction
			press.Context.MessageID = tc.card
			press.Action.Value = map[string]any{"a": "accept", "id": todo.ID, "opt": tc.option, "verified_owner_button": true}
			resp, err := s.FeishuAction(t.Context(), FeishuAction{Event: mustJSON(press), VerifiedOwnerButton: tc.verified})
			if resp == nil || resp.Toast == nil || resp.Toast.Type != tc.want || err != nil {
				t.Fatalf("rejected callback: response=%+v err=%v", resp, err)
			}
			if tc.want == "error" && resp.Toast.Content != i18n.T(s.botLang(t.Context()), "assistant-reports.finding_drop_owner_required") {
				t.Fatalf("the refusal should direct the owner to the app: %+v", resp.Toast)
			}
			assertFindingDropStillPending(t, s, todo)
		})
	}

	round := a.AskedAt.UTC().Format(timeKeyLayout)
	items := mustJSON([]batchDecisionItem{{TodoID: todo.ID, Option: "Drop", ExpectedAskID: askDecisionPrefix + round, ExpectedAskedAt: round}})
	resp := pressBatchCard(t, s, map[string]any{"a": "batch_decide", "label": "Grouped confirmation", "items": string(items)}, "om_group")
	if resp.Toast == nil || resp.Toast.Type != "warning" {
		t.Fatalf("grouped confirmation was not refused: %+v", resp.Toast)
	}
	assertFindingDropStillPending(t, s, todo)
	if rec := postAcceptFindingDrop(s, todo, a, "Drop", true); rec.Code != http.StatusOK {
		t.Fatalf("owner could not answer the retained card: %d %s", rec.Code, rec.Body.String())
	}
}

func assertFindingDropStillPending(t *testing.T, s *Service, todo Todo) {
	t.Helper()
	rows := issueDecisionRows(t, s, todo.ID)
	if got := askOf(s, todo.ID); len(rows) != 0 || got == nil || !got.AcceptedAt.IsZero() || !got.DueAt.IsZero() ||
		got.AgentReply != nil || todoNow(s, todo.ID).Supervision.State != reviewNeedsUser {
		t.Fatalf("answer changed the pending card: decision rows=%d, ask=%+v", len(rows), got)
	}
}

func TestIssue17981FindingDropRejectsForgedProvenance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(*Service, Todo, *acceptAsk) *httptest.ResponseRecorder
	}{
		{
			name: "accept",
			answer: func(s *Service, todo Todo, a *acceptAsk) *httptest.ResponseRecorder {
				return postAcceptFindingDrop(s, todo, a, "Drop", false)
			},
		},
		{
			name: "accept_recommendation",
			answer: func(s *Service, todo Todo, a *acceptAsk) *httptest.ResponseRecorder {
				return postAcceptFindingDrop(s, todo, a, "", false)
			},
		},
		{
			name: "ask",
			answer: func(s *Service, todo Todo, a *acceptAsk) *httptest.ResponseRecorder {
				return postAskFindingDrop(s, todo, a, `{"option":"Drop"}`, false)
			},
		},
		{
			name: "batch",
			answer: func(s *Service, todo Todo, _ *acceptAsk) *httptest.ResponseRecorder {
				return postBatchFindingDrop(s, todo, "Drop", false)
			},
		},
		{
			name: "ask_text",
			answer: func(s *Service, todo Todo, a *acceptAsk) *httptest.ResponseRecorder {
				return postAskFindingDrop(s, todo, a, `{"text":"Please drop it"}`, false)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := findingTaskWithHub(t, todoTestDB(t))
			_, a := seedFindingDropAsk(t, s, todo, "Drop", findingDropOptions())
			rec := tc.answer(s, todo, a)
			assertFindingDropStillPending(t, s, todo)
			if tc.name == "batch" {
				var body batchDecisionResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Failed != 1 || body.Succeeded != 0 {
					t.Fatalf("batch answer = %d %s", rec.Code, rec.Body.String())
				}
			} else if rec.Code < 400 {
				t.Fatalf("unverified answer = %d %s", rec.Code, rec.Body.String())
			}
		})
	}

	for _, name := range []string{"task_decided", "task_decided_already_told"} {
		t.Run(name, func(t *testing.T) {
			s, _, todo := findingTaskWithHub(t, todoTestDB(t))
			seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
			_, err := s.toolTaskDecided(t.Context(), "server", "conv1", mustJSON(map[string]any{
				"todo_id": todo.ID, "option": "Drop", "said": "Drop it", "told_agent": name == "task_decided_already_told",
			}))
			assertFindingDropStillPending(t, s, todo)
			if err == nil {
				t.Fatal("task_decided accepted a claimed owner answer")
			}
		})
	}

	t.Run("agent_chat", func(t *testing.T) {
		s, _, todo := findingTaskWithHub(t, todoTestDB(t))
		_, a := seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
		worker := todo.Agents[0]
		s.agentDecisionSpoke(t.Context(), SessionRef{MachineID: worker.MachineID, SessionID: worker.SessionID}, a.AskedAt.Add(time.Second), "Drop")
		assertFindingDropStillPending(t, s, todo)
	})
	t.Run("supervisor_chat", func(t *testing.T) {
		s, _, todo := findingTaskWithHub(t, todoTestDB(t))
		_, a := seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
		r := SessionRef{MachineID: "server", SessionID: todo.Supervision.Supervisor}
		s.supervisorDecisionSpoke(t.Context(), r, a.AskedAt.Add(time.Second), "Drop", "message_fixture")
		if s.supervisorSettlePending(todo.ID, time.Now()) {
			t.Fatal("a chat message queued a finding-drop answer")
		}
		assertFindingDropStillPending(t, s, todo)
	})

	t.Run("companion_callback", func(t *testing.T) {
		needsLarkLayer(t)
		s, _, todo := findingTaskWithHub(t, todoTestDB(t))
		_, a := seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/feishu/notices/action", strings.NewReader(string(findingDropPress(todo, a, "Drop"))))
		r.Header.Set(RoleHeader, roleFull)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		assertFindingDropStillPending(t, s, todo)
		var out botcard.CardResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil || out.Toast == nil || out.Toast.Type != "error" {
			t.Fatalf("companion response = %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("lark_reply", func(t *testing.T) {
		s, f, todo := findingTaskWithHub(t, todoTestDB(t))
		_, a := seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
		before := len(f.agentSent)
		if !s.acceptReply(t.Context(), "om_finding_drop_reply", "Drop", false, a.MessageID) {
			t.Fatal("the finding-drop reply was not handled")
		}
		if len(f.agentSent) != before {
			t.Fatalf("the finding-drop reply reached the worker: %v", f.agentSent[before:])
		}
		assertFindingDropStillPending(t, s, todo)
	})

	t.Run("automatic_default", func(t *testing.T) {
		s, _, todo := findingTaskWithHub(t, todoTestDB(t))
		report, a := seedFindingDropAsk(t, s, todo, "Drop", findingDropOptions())
		s.accept.mu.Lock()
		a.Reversible, a.Deadline, a.WhyOwner = true, time.Now().UTC().Add(-time.Hour), whyPriority
		s.accept.mu.Unlock()
		result, err := s.acceptTryAs(t.Context(), todo.ID, "", true)
		if err != nil {
			t.Fatalf("automatic default: result=%+v err=%v", result, err)
		}
		if result.taken {
			t.Fatalf("finding-drop decision was taken by default: %+v", result)
		}
		if rows := issueDecisionRows(t, s, todo.ID); len(rows) != 0 {
			t.Fatalf("automatic default recorded a decision: %+v", rows)
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: investigateLogs.ID, Drop: "dec_default"}); err == nil {
			t.Fatal("a nonexistent automatic default satisfied an owner finding drop")
		}
	})
}

func TestIssue17981FindingDropHandsBackWithoutStalingReport(t *testing.T) {
	s, f, todo := findingTaskWithHub(t, todoTestDB(t))
	report, a := seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
	s.supervise.mu.Lock()
	s.supervise.stopped = true
	s.supervise.mu.Unlock()
	before := len(f.agentSent)
	rec := postAcceptFindingDrop(s, todo, a, "Drop", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"delivered":"none"`) {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body.String())
	}
	if len(f.agentSent) != before {
		t.Fatalf("finding-drop answer reached the worker: %v", f.agentSent[before:])
	}
	rows := issueDecisionRows(t, s, todo.ID)
	if len(rows) != 1 {
		t.Fatalf("decisions = %+v", rows)
	}
	decisionID := rows[0].ID
	handoffSeen := func() bool {
		if slices.ContainsFunc(f.notices(), func(note string) bool {
			return strings.Contains(note, decisionID) && strings.Contains(note, "Drop")
		}) {
			return true
		}
		s.supervise.mu.Lock()
		defer s.supervise.mu.Unlock()
		for _, g := range s.supervise.pending {
			if g.Todo == todo.ID && g.Kind == sigIdle && g.Handoff && strings.Contains(g.Detail, decisionID) &&
				strings.Contains(g.Detail, "Drop") {
				return true
			}
		}
		for _, list := range s.supervise.queued {
			if slices.ContainsFunc(list, func(g superviseSignal) bool {
				return g.Todo == todo.ID && g.Kind == sigIdle && g.Handoff && strings.Contains(g.Detail, decisionID) &&
					strings.Contains(g.Detail, "Drop")
			}) {
				return true
			}
		}
		return false
	}
	waitFor(t, "the finding-drop supervisor handoff", handoffSeen)
	firstAt := report.Items[0].ReportedAt
	again := reportFindings(t, s, todoNow(s, todo.ID), []investigationFinding{investigateLogs})
	if again.Version != report.Version || !again.Items[0].ReportedAt.Equal(firstAt) {
		t.Fatalf("unchanged report refreshed its finding: before=%s after=%+v", firstAt, again.Items[0].ReportedAt)
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: investigateLogs.ID, Drop: decisionID}); err != nil {
		t.Fatal(err)
	}
}

func TestIssue17981DoneEvidenceUsesScopedSupervisorCheck(t *testing.T) {
	t.Run("direct_without_duplicate_check", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		setFindingTestCriterion(t, s, todo.ID, investigateLogs.Next)
		const evidence = "The request log exists and was inspected."
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewFindings,
			"findings_review": findingReview{Version: report.Version, Dispositions: []findingDisposition{{
				ID: investigateLogs.ID, Done: evidence,
			}}},
		}); err != nil {
			t.Fatal(err)
		}
		got := todoNow(s, todo.ID)
		i := slices.Index(got.Supervision.DoneWhen, investigateLogs.Next)
		if i < 0 || got.Supervision.Criteria[i].State != criterionMet ||
			got.Supervision.Criteria[i].Evidence != evidence ||
			!strings.HasPrefix(got.Supervision.Criteria[i].By, "supervisor:") {
			t.Fatalf("done_evidence was not recorded as a supervisor check: %+v", got.Supervision.Criteria)
		}
	})

	t.Run("unscoped_is_actionable", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		_, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewFindings,
			"findings_review": findingReview{Version: report.Version, Dispositions: []findingDisposition{{
				ID: investigateLogs.ID, Done: "I checked it.",
			}}},
		})
		if err == nil || !strings.Contains(err.Error(), "task_scope") {
			t.Fatalf("unscoped done_evidence error = %v", err)
		}
		if got := todoNow(s, todo.ID).Supervision.Investigation.Items[0].Disposition.Done; got != "" {
			t.Fatalf("refused disposition was written: %q", got)
		}
	})

	t.Run("contradictory_false_check", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		setFindingTestCriterion(t, s, todo.ID, investigateLogs.Next)
		_, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewFindings,
			"findings_review": findingReview{Version: report.Version, Dispositions: []findingDisposition{{
				ID: investigateLogs.ID, Done: "I checked it.",
			}}},
			"checks": []ReviewCheck{{Criterion: investigateLogs.Next, Met: false, Evidence: "Still missing."}},
		})
		if err == nil || !strings.Contains(err.Error(), "met: false") {
			t.Fatalf("contradictory check error = %v", err)
		}
		got := todoNow(s, todo.ID)
		if got.Supervision.Criteria[0].State == criterionMet || got.Supervision.Investigation.Items[0].Disposition.Done != "" {
			t.Fatalf("contradictory review was partially written: %+v", got.Supervision)
		}
	})
}

func TestIssue17981FindingsRequireExplicitOptIn(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	worker := todo.Agents[0]

	empty, _ := json.Marshal(map[string]any{"kind": "done", "text": "No actionable findings.", "findings": []any{}})
	if _, err := s.reportToSupervisor(t.Context(), worker.MachineID, worker.SessionID, empty, time.Now()); err != nil {
		t.Fatalf("empty findings on an ordinary task: %v", err)
	}
	if got := todoNow(s, todo.ID).Supervision.Investigation; got != nil {
		t.Fatalf("empty findings polluted the task: %+v", got)
	}

	nonempty, _ := json.Marshal(map[string]any{
		"kind": "done", "text": "Found one.",
		"findings": []investigationFinding{investigateLogs},
	})
	if _, err := s.reportToSupervisor(t.Context(), worker.MachineID, worker.SessionID, nonempty, time.Now()); err == nil {
		t.Fatalf("non-empty findings on an ordinary task = %v", err)
	}
	if got := todoNow(s, todo.ID).Supervision.Investigation; got != nil {
		t.Fatalf("rejected findings polluted the task: %+v", got)
	}
}

func TestIssue17981SplitAndCrossDirectionFollowUps(t *testing.T) {
	ctx := context.Background()
	s, todo := findingTask(t, todoTestDB(t))
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})

	exact, err := s.newTodo(ctx, "Fix the missing log", "", "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, exact.ID, "conv1", []string{investigateLogs.Next}, 0, "plan"); err != nil {
		t.Fatal(err)
	}

	cross, err := s.newTodo(ctx, "Harden request logging", "Completes: "+investigateLogs.Next, "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, cross.ID, "lead2", []string{"Logging hardening is deployed"}, 0, "plan"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.updateSupervision(ctx, cross.ID, func(v *Supervision) bool {
		v.SupervisorSource = "plan"
		return true
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
		ID: investigateLogs.ID, FollowUps: []string{exact.ID, cross.ID},
	}); err != nil {
		t.Fatalf("split/cross-direction handoff was refused: %v", err)
	}
	stored := todoNow(s, todo.ID).Supervision.Investigation.Items[0].Disposition.FollowUps
	if !slices.Equal(stored, []string{exact.ID, cross.ID}) {
		t.Fatalf("split disposition was not stored: %v", stored)
	}
	if _, err := reviewErr(s, cross.ID, map[string]any{"verdict": reviewCancelled, "note": "Drop the cross-direction follow-up"}); err == nil {
		t.Fatal("cross-direction handoff receiver could be cancelled without evidence")
	}
	if _, err := reviewAs(s, "lead2", cross.ID, map[string]any{
		"verdict": reviewAccepted,
		"checks":  []ReviewCheck{{Criterion: "Logging hardening is deployed", Met: true, Evidence: "deployment logging-hardening-7 is live"}},
	}); err != nil {
		t.Fatalf("normal evidenced accepted closure: %v", err)
	}
	if _, err := reviewErr(s, exact.ID, map[string]any{
		"verdict": reviewAccepted,
		"checks":  []ReviewCheck{{Criterion: investigateLogs.Next, Met: true, Evidence: "The missing request log is present"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteTodo(ctx, todo.ID); err != nil {
		t.Fatalf("parent remained blocked after both split receivers closed: %v", err)
	}
}

func TestIssue17981FollowUpBindingRejectsSpoofAndKeepsLegacy(t *testing.T) {
	ctx := context.Background()

	t.Run("legacy_single_id", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		child, err := s.newTodo(ctx, "Fix the missing log", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, child.ID, "conv1", []string{investigateLogs.Next}, 0, "plan"); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: investigateLogs.ID, FollowUp: child.ID,
		}); err != nil {
			t.Fatalf("legacy follow_up_todo_id broke: %v", err)
		}
	})

	t.Run("part_of_binding_with_own_criteria", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		child, err := s.newTodo(ctx, "Production logging follow-up", "Owned by another direction", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, child.ID, "conv1", []string{"Dedicated logging policy is live"}, 0, "plan"); err != nil {
			t.Fatal(err)
		}
		part := todo.ID
		if _, err := s.editTodo(ctx, child.ID, db.TodoEdit{PartOf: &part}); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: investigateLogs.ID, FollowUps: []string{child.ID},
		}); err != nil {
			t.Fatalf("part_of binding was refused: %v", err)
		}
	})

	t.Run("unrelated_second_receiver_rejects_split", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		good, err := s.newTodo(ctx, "Fix the missing log", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, good.ID, "conv1", []string{investigateLogs.Next}, 0, "plan"); err != nil {
			t.Fatal(err)
		}
		spoof, err := s.newTodo(ctx, "Unrelated production task", "No finding reference", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, spoof.ID, "conv1", []string{"Some unrelated criterion"}, 0, "plan"); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: investigateLogs.ID, FollowUps: []string{good.ID, spoof.ID},
		}); err == nil {
			t.Fatal("an unrelated split receiver was accepted")
		}
	})

	t.Run("single_and_many_are_exclusive", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: investigateLogs.ID, FollowUp: "td_one", FollowUps: []string{"td_two"},
		}); err == nil || !strings.Contains(err.Error(), "follow_up_todo_id") {
			t.Fatalf("mutual exclusion error = %v", err)
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: investigateLogs.ID, FollowUps: []string{"td_two"}, WaitTarget: "another team",
		}); err == nil || !strings.Contains(err.Error(), "only one disposition") {
			t.Fatalf("split plus wait_target error = %v", err)
		}
	})
}

func TestIssue17981UnverifiedFollowUpCannotClose(t *testing.T) {
	ctx := context.Background()
	s, todo := findingTask(t, todoTestDB(t))
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	child, err := s.newTodo(ctx, "Follow-up without evidence", "", "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	part := todo.ID
	if _, err := s.editTodo(ctx, child.ID, db.TodoEdit{PartOf: &part}); err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, child.ID, "conv1", nil, 0, "plan"); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
		ID: investigateLogs.ID, FollowUps: []string{child.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, child.ID, map[string]any{"verdict": reviewAccepted, "note": "No evidence was supplied"}); err == nil {
		t.Fatal("an unverified receiver closed a finding handoff")
	}
}

func TestIssue17981DoneEvidenceFromCrossDirectionFollowUp(t *testing.T) {
	ctx := context.Background()
	s, todo := findingTask(t, todoTestDB(t))
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	child, err := s.newTodo(ctx, "Harden request logging", "Completes: "+investigateLogs.Next, "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	part := todo.ID
	if _, err := s.editTodo(ctx, child.ID, db.TodoEdit{PartOf: &part}); err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, child.ID, "conv1", []string{"Logging policy is deployed"}, 0, "plan"); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, child.ID, map[string]any{
		"verdict": reviewAccepted,
		"checks":  []ReviewCheck{{Criterion: "Logging policy is deployed", Met: true, Evidence: "logging policy rollout completed"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
		ID: investigateLogs.ID, Done: "Completed in " + child.ID,
	}); err != nil {
		t.Fatalf("done_evidence from a bound completed follow-up was refused: %v", err)
	}
}
