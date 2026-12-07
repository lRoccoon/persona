//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func batchDecisionsRequest(s *Service, role, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/decisions/batch", strings.NewReader(body))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

// newBatchDecisionEnv creates a service with n supervised tasks, each linked to its own active agent.
func newBatchDecisionEnv(t *testing.T, n int) (*Service, *fakeHub, []Todo) {
	t.Helper()
	st := todoTestDB(t)
	s, f := newQuietServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	f.judge = `{"verdict":"done","reason":"The example change is reviewed."}`

	tasks := make([]map[string]any, 0, n)
	for i := range n {
		tasks = append(tasks, map[string]any{
			"title":          fmt.Sprintf("Task %d", i+1),
			"prompt":         fmt.Sprintf("Implement task %d and add tests.", i+1),
			"machine":        "box",
			"cwd":            fmt.Sprintf("/code/app-%d", i+1),
			"readonly":       true,
			"why":            "The example project is on this computer.",
			"done_when":      []string{"Tests pass"},
			"expect_minutes": 30,
		})
	}
	args, err := json.Marshal(map[string]any{"tasks": tasks})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.toolTaskPlan(context.Background(), "conv1", args); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "all task agent links", func() bool {
		s.todos.mu.RLock()
		defer s.todos.mu.RUnlock()
		linked := 0
		for _, td := range s.todos.todos {
			if len(td.Agents) == 1 {
				linked++
			}
		}
		return linked == n
	})
	var todos []Todo
	s.todos.mu.RLock()
	for _, td := range s.todos.todos {
		if len(td.Agents) == 1 {
			todos = append(todos, *td)
		}
	}
	s.todos.mu.RUnlock()
	if len(todos) != n {
		t.Fatalf("got %d linked todos, want %d", len(todos), n)
	}
	return s, f, todos
}

func TestBatchDecisionOptionResumesStoppedAgent(t *testing.T) {
	s, f, todos := newBatchDecisionEnv(t, 1)
	todo := todos[0]
	raiseDecision(t, s, f, todo, todos, releaseDecision())
	stopped := stoppedBoxAgent(todo.Agents[0].SessionID)
	f.setSessions("box", stopped)
	resumingNode(f)
	before := len(startCalls(f))
	body, _ := json.Marshal(batchDecisionRequest{Items: []batchDecisionItem{{
		TodoID: todo.ID, Option: "Wait for Monday", ExpectedAskedAt: askOf(s, todo.ID).AskedAt.Format(timeKeyLayout),
	}}})
	w := batchDecisionsRequest(s, "full", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("batch option status %d: %s", w.Code, w.Body.String())
	}
	var resp batchDecisionResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Succeeded != 1 || resp.Failed != 0 {
		t.Fatalf("batch response: %+v", resp)
	}
	var resumes []map[string]any
	for _, start := range startCalls(f)[before:] {
		if start["resume_session_id"] != nil {
			resumes = append(resumes, start)
		}
	}
	if len(resumes) != 1 || resumes[0]["resume_session_id"] != stopped.SessionID {
		t.Fatalf("batch option resumes = %v, want %s (all new starts: %+v)", resumes, stopped.SessionID, startCalls(f)[before:])
	}
	t.Logf("batch resume prompt: %#v", resumes[0]["prompt"])
}

func TestTodoDecisionsBatchDistinctOptions(t *testing.T) {
	ctx := context.Background()
	s, f, todos := newBatchDecisionEnv(t, 2)
	tdA, tdB := todos[0], todos[1]

	raiseDecision(t, s, f, tdA, todos, ryokanDecision())
	raiseDecision(t, s, f, tdB, todos, releaseDecision())

	sentBefore := len(sentToAgent(f))
	body, _ := json.Marshal(batchDecisionRequest{
		Items: []batchDecisionItem{
			{TodoID: tdA.ID, Option: "Ryokan Hanami"},   // recommended option
			{TodoID: tdB.ID, Option: "Wait for Monday"}, // non-recommended option
		},
	})
	w := batchDecisionsRequest(s, "full", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("batch distinct options: got %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp batchDecisionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Succeeded != 2 || resp.Failed != 0 || len(resp.Results) != 2 {
		t.Fatalf("unexpected summary: %+v", resp)
	}
	if !resp.Results[0].OK || resp.Results[0].TodoID != tdA.ID || !resp.Results[1].OK || resp.Results[1].TodoID != tdB.ID {
		t.Fatalf("unexpected results: %+v", resp.Results)
	}

	// Both decisions must be recorded and relayed to their respective Agents, and neither ask still waits.
	sent := sentToAgent(f)[sentBefore:]
	if len(sent) != 2 {
		t.Fatalf("expected 2 agent messages, got %d: %q", len(sent), sent)
	}
	st := s.todoDB()
	decsA, err := st.ListTodoDecisions(ctx, tdA.ID, false)
	if err != nil || len(decsA) != 1 || decsA[0].Choice != "Ryokan Hanami" {
		t.Fatalf("tdA decisions: %+v err=%v", decsA, err)
	}
	decsB, err := st.ListTodoDecisions(ctx, tdB.ID, false)
	if err != nil || len(decsB) != 1 || decsB[0].Choice != "Wait for Monday" {
		t.Fatalf("tdB decisions: %+v err=%v", decsB, err)
	}
	for _, id := range []string{tdA.ID, tdB.ID} {
		if a, err := s.askRound(context.Background(), id, ""); err != nil || a != nil {
			t.Fatalf("todo %s still waiting after batch decision: ask=%v err=%v", id, a, err)
		}
	}
}

func TestTodoDecisionsBatchSharedCustomReply(t *testing.T) {
	ctx := context.Background()
	s, f, todos := newBatchDecisionEnv(t, 2)
	tdA, tdB := todos[0], todos[1]

	raiseDecision(t, s, f, tdA, todos, ryokanDecision())
	raiseDecision(t, s, f, tdB, todos, releaseDecision())

	const sharedReply = "Hold off until next week's planning sync."
	sentBefore := len(sentToAgent(f))
	body, _ := json.Marshal(batchDecisionRequest{
		Items: []batchDecisionItem{
			{TodoID: tdA.ID, Reply: sharedReply},
			{TodoID: tdB.ID, Reply: sharedReply},
		},
	})
	w := batchDecisionsRequest(s, "full", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("batch shared reply: got %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp batchDecisionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Succeeded != 2 || resp.Failed != 0 {
		t.Fatalf("unexpected summary: %+v", resp)
	}

	sent := sentToAgent(f)[sentBefore:]
	if len(sent) != 2 {
		t.Fatalf("expected 2 agent messages, got %d: %q", len(sent), sent)
	}
	st := s.todoDB()
	for _, id := range []string{tdA.ID, tdB.ID} {
		decs, err := st.ListTodoDecisions(ctx, id, false)
		if err != nil || len(decs) != 1 || decs[0].Choice != sharedReply {
			t.Fatalf("todo %s decisions: %+v err=%v", id, decs, err)
		}
		if a, err := s.askRound(context.Background(), id, ""); err != nil || a != nil {
			t.Fatalf("todo %s still waiting: ask=%v err=%v", id, a, err)
		}
	}
}

func TestTodoDecisionsBatchFencesAskRounds(t *testing.T) {
	ctx := t.Context()
	s, f, todos := newBatchDecisionEnv(t, 2)
	replaced, current := todos[0], todos[1]
	raiseDecision(t, s, f, replaced, todos, ryokanDecision())
	raiseDecision(t, s, f, current, todos, releaseDecision())
	oldRound := viewRound(t, s, replaced.ID, askDecisionPrefix)

	// The second question has the same options. Validating the option alone cannot distinguish the rounds.
	next := ryokanDecision()
	next["reason"] = "Which ryokan should we book for the following weekend?"
	if _, err := reviewErr(s, replaced.ID, next); err != nil {
		t.Fatal(err)
	}
	newRound := viewRound(t, s, replaced.ID, askDecisionPrefix)
	if newRound == oldRound {
		t.Fatal("the supervisor did not replace the ask")
	}
	currentRound := viewRound(t, s, current.ID, askDecisionPrefix)
	sentBefore := len(sentToAgent(f))

	body := fmt.Sprintf(`{"items":[
		{"todo_id":%q,"option":"Kaede","expected_ask_id":%q,"expected_asked_at":%q},
		{"todo_id":%q,"option":"Wait for Monday","expected_ask_id":%q}
	]}`, replaced.ID, askDecisionPrefix+oldRound, newRound, current.ID, askDecisionPrefix+currentRound)
	w := batchDecisionsRequest(s, "full", body)
	var mixed batchDecisionResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &mixed) != nil ||
		mixed.Failed != 1 || mixed.Succeeded != 1 || len(mixed.Results) != 2 ||
		mixed.Results[0].Status != http.StatusConflict || !mixed.Results[1].OK {
		t.Fatalf("expected one stale conflict and one successful answer: %d %s", w.Code, w.Body)
	}

	for _, askID := range []string{"", askDecisionPrefix + newRound} {
		body = fmt.Sprintf(`{"items":[{"todo_id":%q,"reply":"Book for the original weekend","expected_asked_at":%q,"expected_ask_id":%q}]}`,
			replaced.ID, oldRound, askID)
		w = batchDecisionsRequest(s, "full", body)
		var stale batchDecisionResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &stale) != nil ||
			stale.Failed != 1 || len(stale.Results) != 1 || stale.Results[0].Status != http.StatusConflict {
			t.Fatalf("expected stale reply conflict: %d %s", w.Code, w.Body)
		}
	}
	if got := len(sentToAgent(f)) - sentBefore; got != 1 {
		t.Fatalf("expected only the current answer to reach its Agent, got %d sends", got)
	}
	if rows, err := s.todoDB().ListTodoDecisions(ctx, replaced.ID, false); err != nil || len(rows) != 0 {
		t.Fatalf("stale answers wrote decisions: %+v, %v", rows, err)
	}
	if got := viewRound(t, s, replaced.ID, askDecisionPrefix); got != newRound {
		t.Fatalf("waiting round is %q, want %q", got, newRound)
	}
	body = fmt.Sprintf(`{"items":[{"todo_id":%q,"reply":"Book for the new weekend","expected_asked_at":%q}]}`, replaced.ID, newRound)
	w = batchDecisionsRequest(s, "full", body)
	var fresh batchDecisionResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &fresh) != nil || fresh.Succeeded != 1 {
		t.Fatalf("expected a timestamp-only answer to the new round to succeed: %d %s", w.Code, w.Body)
	}
}

func TestTodoDecisionsBatchPartialSuccess(t *testing.T) {
	ctx := context.Background()
	s, f, todos := newBatchDecisionEnv(t, 4)
	validTodo := todos[0]
	noPendingTodo := todos[1]
	closedTodo := todos[2]
	badOptionTodo := todos[3]

	raiseDecision(t, s, f, validTodo, todos, ryokanDecision())
	raiseDecision(t, s, f, badOptionTodo, todos, releaseDecision())

	// Mark closedTodo as done.
	if _, err := s.editTodo(ctx, closedTodo.ID, todoDoneEdit(true)); err != nil {
		t.Fatal(err)
	}

	sentBefore := len(sentToAgent(f))
	body, _ := json.Marshal(batchDecisionRequest{
		Items: []batchDecisionItem{
			{TodoID: "todo_missing", Option: "Ryokan Hanami"},
			{TodoID: validTodo.ID, Option: "Kaede"},
			{TodoID: noPendingTodo.ID, Reply: "Proceed anyway"},
			{TodoID: closedTodo.ID, Reply: "Reopen?"},
			{TodoID: badOptionTodo.ID, Option: "Nonexistent Option"},
		},
	})
	w := batchDecisionsRequest(s, "full", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("partial success: got %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp batchDecisionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Succeeded != 1 || resp.Failed != 4 || len(resp.Results) != 5 {
		t.Fatalf("unexpected summary: %+v", resp)
	}

	// Verify order and per-item status codes.
	want := []struct {
		id     string
		ok     bool
		status int
	}{
		{"todo_missing", false, http.StatusNotFound},
		{validTodo.ID, true, 0},
		{noPendingTodo.ID, false, http.StatusConflict},
		{closedTodo.ID, false, http.StatusConflict},
		{badOptionTodo.ID, false, http.StatusBadRequest},
	}
	for i, exp := range want {
		got := resp.Results[i]
		if got.TodoID != exp.id || got.OK != exp.ok || got.Status != exp.status {
			t.Errorf("results[%d] = %+v, want id=%q ok=%v status=%d", i, got, exp.id, exp.ok, exp.status)
		}
		if !exp.ok && got.Error == "" {
			t.Errorf("results[%d] failed without error message: %+v", i, got)
		}
	}

	// Valid item was delivered and recorded; badOptionTodo's pending decision remains open.
	if gotSent := len(sentToAgent(f)) - sentBefore; gotSent != 1 {
		t.Fatalf("expected 1 agent message for the valid item, got %d", gotSent)
	}
	if a, err := s.askRound(context.Background(), validTodo.ID, ""); err != nil || a != nil {
		t.Fatalf("validTodo still waiting: ask=%v err=%v", a, err)
	}
	if a, err := s.askRound(context.Background(), badOptionTodo.ID, ""); err != nil || a == nil {
		t.Fatalf("badOptionTodo should still be waiting after invalid option: ask=%v err=%v", a, err)
	}
}

func TestTodoDecisionsBatchValidationAndPermissions(t *testing.T) {
	s, f, todos := newBatchDecisionEnv(t, 1)
	td := todos[0]
	raiseDecision(t, s, f, td, todos, ryokanDecision())

	// Non-full roles must be rejected with 403.
	for _, role := range []string{"read", "watch", "answer"} {
		w := batchDecisionsRequest(s, role, fmt.Sprintf(`{"items":[{"todo_id":%q,"option":"Kaede"}]}`, td.ID))
		if w.Code != http.StatusForbidden {
			t.Fatalf("role %q: got %d, want 403: %s", role, w.Code, w.Body.String())
		}
	}

	// Build a >50 items payload.
	tooMany := make([]batchDecisionItem, maxBatchDecisionItems+1)
	for i := range tooMany {
		tooMany[i] = batchDecisionItem{TodoID: fmt.Sprintf("todo_%03d", i), Option: "Yes"}
	}
	rawTooMany, _ := json.Marshal(batchDecisionRequest{Items: tooMany})
	longReply, _ := json.Marshal(batchDecisionRequest{
		Items: []batchDecisionItem{{TodoID: td.ID, Reply: strings.Repeat("a", decisionTextMax+1)}},
	})

	badCases := []struct {
		name string
		body string
	}{
		{"invalid json", `{not-json`},
		{"empty items", `{"items":[]}`},
		{"too many items", string(rawTooMany)},
		{"empty todo_id", `{"items":[{"todo_id":"   ","option":"Kaede"}]}`},
		{"duplicate todo_id", fmt.Sprintf(`{"items":[{"todo_id":%q,"option":"Kaede"},{"todo_id":%q,"option":"Tsuki"}]}`, td.ID, td.ID)},
		{"blank option and reply (must never auto-pick)", fmt.Sprintf(`{"items":[{"todo_id":%q,"option":"  ","reply":""}]}`, td.ID)},
		{"both option and reply set", fmt.Sprintf(`{"items":[{"todo_id":%q,"option":"Kaede","reply":"custom"}]}`, td.ID)},
		{"reply exceeds max length", string(longReply)},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			w := batchDecisionsRequest(s, "full", tc.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s: got %d, want 400: %s", tc.name, w.Code, w.Body.String())
			}
		})
	}

	// Pending decision must remain untouched after all rejected requests.
	if a, err := s.askRound(context.Background(), td.ID, ""); err != nil || a == nil {
		t.Fatalf("decision should still be pending after 400/403 rejections: ask=%v err=%v", a, err)
	}
}

func TestTodoDecisionsBatchSingleEndpointZeroRegression(t *testing.T) {
	ctx := context.Background()
	s, f, todos := newBatchDecisionEnv(t, 1)
	td := todos[0]
	raiseDecision(t, s, f, td, todos, ryokanDecision())

	round := viewRound(t, s, td.ID, askDecisionPrefix)
	sentBefore := len(sentToAgent(f))
	rec := answerTodoAsk(s, td.ID, askDecisionPrefix+round, `{"option":"Tsuki"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("single ask answer: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(sentToAgent(f)) != sentBefore+1 {
		t.Fatalf("expected 1 agent message from single ask answer, got %d", len(sentToAgent(f))-sentBefore)
	}
	decs, err := s.todoDB().ListTodoDecisions(ctx, td.ID, false)
	if err != nil || len(decs) != 1 || decs[0].Choice != "Tsuki" {
		t.Fatalf("single decision record mismatch: %+v err=%v", decs, err)
	}
}
