//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func ownerAnswerRoute(ctx context.Context, askedAt time.Time) context.Context {
	return withTaskDecisionSend(withOwnerDecisionAnswer(ctx), askedAt)
}

func TestOwnerAnswerResumesStoppedTaskAgent(t *testing.T) {
	for _, released := range []bool{false, true} {
		name := "linked"
		if released {
			name = "released"
		}
		t.Run(name, func(t *testing.T) {
			s, f := newQuietService(t)
			c := stoppedBoxAgent("stop0001")
			f.setSessions("box", c)
			resumingNode(f)
			todo := onBoxTask(t, s, c.SessionID, "conv1", false, "keep the original task")
			if released {
				now := time.Now()
				s.todos.mu.Lock()
				todo = *s.todos.todos[todo.ID]
				todo.Agents[0].ReleasedAt = &now
				s.todos.todos[todo.ID] = &todo
				delete(s.todos.activeBySession, [2]string{"box", c.SessionID})
				s.todos.mu.Unlock()
			}
			ctx := ownerAnswerRoute(t.Context(), time.Now())
			item, err := s.relayToTask(ctx, todo.Origin, todo.ID,
				"The owner chose: continue with the existing implementation.", "Use the original context", nil)
			if err != nil {
				t.Fatal(err)
			}
			if item.ID == "" {
				t.Fatal("the resumed answer returned no feed item")
			}
			starts := startCalls(f)
			if len(starts) != 1 || starts[0]["resume_session_id"] != c.SessionID ||
				starts[0]["resume_automatic"] != true || !strings.Contains(starts[0]["prompt"].(string), "existing implementation") {
				t.Fatalf("resume starts = %v", starts)
			}
			if len(sentToAgent(f)) != 0 {
				t.Fatalf("a resumed answer also went through session.send: %v", sentToAgent(f))
			}
			items, _, _ := s.feed(context.Background(), todo.Origin, time.Time{})
			var body routedFeedBody
			var foundAnswer, resumeNote bool
			for _, it := range items {
				if it.Kind != feedRouted || it.Ref != todo.ID {
					continue
				}
				var candidate routedFeedBody
				_ = json.Unmarshal(it.Body, &candidate)
				if candidate.Relay == routedRelay {
					body, foundAnswer = candidate, true
				}
				if strings.Contains(string(it.Body), "同一个会话") {
					resumeNote = true
				}
			}
			if !foundAnswer || body.Answer != "Use the original context" || body.From != "" ||
				body.Delivery != "resumed_same_session" || body.SessionID != c.SessionID {
				t.Fatalf("answer body = %+v, found = %v", body, foundAnswer)
			}
			if !resumeNote {
				t.Fatal("task history lacks the same-session resume note")
			}
			current := todoNow(s, todo.ID)
			if current.DoneAt != nil || len(current.Agents) != 1 || current.Agents[0].ReleasedAt != nil {
				t.Fatalf("resume did not keep the original task supervised: %+v", current.Agents)
			}
		})
	}
}

func TestDecisionCardHTTPOptionResumesOriginalSession(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "两种走法")
	reviewTask(t, s, todo.ID, rolloutDecision())
	c := stoppedBoxAgent(todo.Agents[0].SessionID)
	f.setSessions("box", c)
	resumingNode(f)
	rec := answerAsk(s, todo.ID, map[string]string{"option": "直接全量"})
	if rec.Code != http.StatusOK {
		t.Fatalf("answer status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resumes []map[string]any
	for _, start := range startCalls(f) {
		if start["resume_session_id"] != nil {
			resumes = append(resumes, start)
		}
	}
	if len(resumes) != 1 || resumes[0]["resume_session_id"] != c.SessionID {
		t.Fatalf("card answer did not resume %s: %v", c.SessionID, resumes)
	}
	items, _, _ := s.feed(context.Background(), todo.Origin, time.Time{})
	var found bool
	for _, it := range items {
		if it.Kind != feedRouted || it.Ref != todo.ID {
			continue
		}
		var raw map[string]any
		_ = json.Unmarshal(it.Body, &raw)
		if raw["relay"] == routedRelay {
			found = true
			if raw["delivery"] != "resumed_same_session" {
				t.Fatalf("card answer receipt = %v", raw)
			}
		}
	}
	if !found {
		t.Fatal("the resumed structured answer is absent from task history")
	}
}

func TestLarkPassWordsResumeStoppedAgent(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "两种走法")
	reviewTask(t, s, todo.ID, rolloutDecision())
	c := stoppedBoxAgent(todo.Agents[0].SessionID)
	f.setSessions("box", c)
	resumingNode(f)
	asked := askOf(s, todo.ID)
	if !s.acceptReply(context.Background(), "om_ok_resume", "OK", false, asked.MessageID) {
		t.Fatal("OK reply was not accepted")
	}
	for _, start := range startCalls(f) {
		if start["resume_session_id"] == c.SessionID {
			return
		}
	}
	t.Fatalf("OK reply did not resume %s: %v", c.SessionID, startCalls(f))
}

func TestOwnerAnswerCodexAppServerOfflineRowResumes(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("codex-app-1")
	c.Agent, c.SourceKind = "codex", "codex_app_server"
	c.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, StopCause: proto.StopRestart}
	f.setSessions("box", c)
	resumingNode(f)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	_, err := s.relayToTask(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Apply the answer in the original Codex thread", "Apply", nil)
	if err != nil {
		t.Fatal(err)
	}
	var resumes []map[string]any
	for _, start := range startCalls(f) {
		if start["resume_session_id"] != nil {
			resumes = append(resumes, start)
		}
	}
	if len(resumes) != 1 || resumes[0]["resume_session_id"] != c.SessionID || len(sentToAgent(f)) != 0 {
		t.Fatalf("Codex app-server offline row: resumes=%v sends=%v", resumes, sentToAgent(f))
	}
}

func TestOwnerAnswerLiveAgentStillUsesDirectSend(t *testing.T) {
	s, f := newQuietService(t)
	c := boxAgent("live0001")
	f.setSessions("box", c)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	ctx := ownerAnswerRoute(t.Context(), time.Now())
	if _, err := s.relayToTask(ctx, todo.Origin, todo.ID, "Apply the chosen option", "Apply", nil); err != nil {
		t.Fatal(err)
	}
	if len(startCalls(f)) != 0 || len(sentToAgent(f)) != 1 {
		t.Fatalf("live route started %v and sent %v", startCalls(f), sentToAgent(f))
	}
}

func TestOwnerAnswerResumeFailureRecordsTakeoverOnly(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedWithCause("userstop1", proto.StopUser)
	f.setSessions("box", c)
	resumingNode(f)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	before := len(startCalls(f))
	_, err := s.relayToTask(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Apply the owner's answer", "Apply", nil)
	if !noAgentCanTake(err) {
		t.Fatalf("expected the existing supervisor fallback, got %v", err)
	}
	if len(startCalls(f)) != before {
		t.Fatalf("an owner-only stop was started anyway: %v", startCalls(f))
	}
	items, _, _ := s.feed(context.Background(), todo.Origin, time.Time{})
	var takeover string
	for _, it := range items {
		if it.Kind != feedRouted || it.Ref != todo.ID {
			continue
		}
		var body struct {
			Text     string `json:"text"`
			Delivery string `json:"delivery"`
		}
		_ = json.Unmarshal(it.Body, &body)
		if body.Delivery == "supervisor_takeover" {
			takeover = body.Text
		}
	}
	if !strings.Contains(takeover, "主管/新 Agent 接手流程") || !strings.Contains(takeover, "stop cause is user") {
		t.Fatalf("takeover reason = %q", takeover)
	}
}

func TestVerificationFeedbackStartsSuccessorAfterDefiniteResumeRefusal(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("stop0001")
	f.setSessions("box", c)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		if params["resume_session_id"] != nil {
			return nil, errors.New("launcher is unavailable")
		}
		return map[string]any{"session": proto.Session{SessionID: "successor1", Agent: "claude"}}, nil
	})
	_, err := s.routeToTaskAs(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Please fix the remaining test failure", "", "", func(cur Todo) bool { return cur.ID == todo.ID })
	if err != nil {
		t.Fatalf("verification feedback did not use its successor fallback: %v", err)
	}
	starts := startCalls(f)
	if len(starts) != 2 || starts[0]["resume_session_id"] != c.SessionID || starts[1]["resume_session_id"] != nil {
		t.Fatalf("expected one failed resume followed by one successor, got %v", starts)
	}
}

func TestCompactSendFailureDoesNotStartSuccessorOrReleaseLink(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("stop-full")
	c.ContextTokens, c.ContextWindow = 190000, 200000
	f.setSessions("box", c)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	now := time.Now()
	s.todos.mu.Lock()
	current := s.todos.todos[todo.ID]
	current.Agents[0].ReleasedAt = &now
	delete(s.todos.activeBySession, [2]string{"box", c.SessionID})
	s.todos.mu.Unlock()
	f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
		return map[string]any{"session": proto.Session{SessionID: c.SessionID, Agent: "claude"}}, nil
	})
	f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: proto.CodeCompactFailed, Message: "compaction failed"}
	})
	_, err := s.routeToTaskAs(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Please fix the remaining tests", "", "", func(cur Todo) bool { return cur.ID == todo.ID })
	if err == nil || !answerResumePostStartError(err) || answerResumeCanTakeOver(err) {
		t.Fatalf("post-start compaction failure was treated as pre-start: %v", err)
	}
	if len(startCalls(f)) != 1 || len(sentToAgent(f)) != 0 {
		t.Fatalf("post-start failure caused another start/send: starts=%v sends=%v", startCalls(f), sentToAgent(f))
	}
	currentTodo := todoNow(s, todo.ID)
	if len(current.Agents) != 1 || current.Agents[0].ReleasedAt != nil {
		t.Fatalf("resumed Agent link was released: %+v", currentTodo.Agents)
	}
}

func TestFullContextStartRefusalCanFallBack(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("stop-full")
	c.ContextTokens, c.ContextWindow = 190000, 200000
	f.setSessions("box", c)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	now := time.Now()
	s.todos.mu.Lock()
	current := s.todos.todos[todo.ID]
	current.Agents[0].ReleasedAt = &now
	delete(s.todos.activeBySession, [2]string{"box", c.SessionID})
	s.todos.mu.Unlock()
	f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
		return nil, errors.New("launcher is unavailable")
	})
	_, err := s.routeToTaskAs(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Please continue", "", "", func(cur Todo) bool { return cur.ID == todo.ID })
	if err == nil || answerResumePostStartError(err) || !answerResumeCanTakeOver(err) {
		t.Fatalf("definite start refusal was classified as post-start: %v", err)
	}
	starts := startCalls(f)
	if len(starts) != 2 || starts[0]["resume_session_id"] != c.SessionID || starts[1]["resume_session_id"] != nil {
		t.Fatalf("expected failed resume then successor, got %v", starts)
	}
	currentTodo := todoNow(s, todo.ID)
	for _, a := range currentTodo.Agents {
		if a.SessionID == c.SessionID && a.ReleasedAt == nil {
			t.Fatalf("definitely refused start left an active link: %+v", currentTodo.Agents)
		}
	}
}

func TestCompletedNodeWriteUncertainResumeKeepsLink(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("stop0001")
	f.setSessions("box", c)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	now := time.Now()
	s.todos.mu.Lock()
	current := s.todos.todos[todo.ID]
	current.Agents[0].ReleasedAt = &now
	delete(s.todos.activeBySession, [2]string{"box", c.SessionID})
	s.todos.mu.Unlock()
	err := &completedNodeWriteError{error: errors.New("undecodable start answer")}
	f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) { return nil, err })
	_, routeErr := s.relayToTask(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Apply once", "Apply", nil)
	if routeErr == nil || !answerResumeUncertain(routeErr) {
		t.Fatalf("route error = %v, want uncertain", routeErr)
	}
	currentTodo := todoNow(s, todo.ID)
	if len(current.Agents) != 1 || current.Agents[0].ReleasedAt != nil {
		t.Fatalf("uncertain start released the Agent link: %+v", currentTodo.Agents)
	}
}

func TestDeadlineDefaultDoesNotResumeStoppedAgent(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("stop0001")
	f.setSessions("box", c)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	ctx := withTaskDecisionSend(t.Context(), time.Now())
	_, err := s.relayToTask(ctx, todo.Origin, todo.ID, "Default option", "Default", nil)
	if !noAgentCanTake(err) {
		t.Fatalf("default route error = %v", err)
	}
	if len(startCalls(f)) != 0 {
		t.Fatalf("an automatic deadline default resumed the Agent: %v", startCalls(f))
	}
}

func TestOwnerAnswerPreflightTimeoutCanFallBack(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("stop0001")
	c.Archived = true
	f.setSessions("box", c)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	f.answerNode("session.info", func(string, json.RawMessage) (any, error) {
		return nil, context.DeadlineExceeded
	})
	_, err := s.relayToTask(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Apply the answer", "Apply", nil)
	if !noAgentCanTake(err) {
		t.Fatalf("expected the original supervisor fallback after preflight timeout, got %v", err)
	}
	if len(startCalls(f)) != 0 {
		t.Fatalf("session.start was attempted after preflight failure: %v", startCalls(f))
	}
}

func TestPreflightTimeoutIsNotAnUncertainStart(t *testing.T) {
	err := answerResumePreflightError{error: context.DeadlineExceeded}
	if answerResumeUncertain(err) {
		t.Fatal("a preflight timeout was classified as an uncertain start")
	}
	if !answerResumeCanTakeOver(err) {
		t.Fatal("a definite pre-start failure should retain the original fallback")
	}
}

func TestArchivedAgentInfoTimeoutCanFallBack(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("stop0001")
	c.Archived = true
	f.setSessions("box", c)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	f.answerNode("session.info", func(string, json.RawMessage) (any, error) {
		return nil, context.DeadlineExceeded
	})
	_, err := s.relayToTask(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Apply the answer", "Apply", nil)
	if !noAgentCanTake(err) {
		t.Fatalf("preflight timeout did not use the original fallback: %v", err)
	}
}

func TestUncertainOwnerAnswerResumeDoesNotFallBack(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("stop0001")
	f.setSessions("box", c)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) { return nil, nodeAfterWrite })
	_, err := s.relayToTask(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Apply the answer once", "Apply", nil)
	if err == nil || !sendUnknown(err) {
		t.Fatalf("expected an uncertain write error, got %v", err)
	}
	if len(startCalls(f)) != 1 || len(sentToAgent(f)) != 0 {
		t.Fatalf("uncertain resume started %v, sent %v", startCalls(f), sentToAgent(f))
	}
}

func TestOwnerAnswerAliasedOwnAgentResumes(t *testing.T) {
	s, f := newQuietService(t)
	const placeholder = "agy-w1-p1"
	c := stoppedBoxAgent("agy-real-uuid")
	c.Agent = "agy"
	c.SetAliases([]string{placeholder})
	f.setSessions("box", c)
	resumingNode(f)
	todo := onBoxTask(t, s, placeholder, "conv1", false)
	item, err := s.relayToTask(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Apply the answer to the aliased session", "Apply", nil)
	if err != nil {
		t.Fatal(err)
	}
	if item.ID == "" {
		t.Fatal("no answer feed item")
	}
	var resume map[string]any
	for _, start := range startCalls(f) {
		if start["resume_session_id"] != nil {
			resume = start
		}
	}
	if resume == nil || resume["resume_session_id"] != placeholder {
		t.Fatalf("resume = %v, want stored alias %s", resume, placeholder)
	}
	current := todoNow(s, todo.ID)
	if len(current.Agents) != 1 || current.Agents[0].SessionID != placeholder || current.Agents[0].ReleasedAt != nil {
		t.Fatalf("aliased link was not restored: %+v", current.Agents)
	}
}

func TestOwnerAnswerActiveOtherAgentDoesNotStartSuccessor(t *testing.T) {
	s, f := newQuietService(t)
	stopped := stoppedBoxAgent("stop0001")
	live := boxAgent("live0002")
	f.setSessions("box", stopped, live)
	todo := onBoxTask(t, s, stopped.SessionID, "conv1", false)
	if err := s.linkTodoAgent(t.Context(), todo.ID, "box", live.SessionID, "other", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	current := todoNow(s, todo.ID)
	_, _, err := s.resumeForOwnerAnswer(ownerAnswerRoute(t.Context(), time.Now()), current, stopped,
		"Please continue", nil, &ownerDecisionAnswer{})
	if !errors.Is(err, errOwnerAnswerActiveAgent) || answerResumeCanTakeOver(err) {
		t.Fatalf("active-agent conflict was eligible for takeover: %v", err)
	}
	if len(startCalls(f)) != 0 || len(sentToAgent(f)) != 0 {
		t.Fatalf("conflict started %v and sent %v", startCalls(f), sentToAgent(f))
	}
}

func TestOwnerAnswerStoppedPredecessorDoesNotBlockResume(t *testing.T) {
	s, f := newQuietService(t)
	old := stoppedBoxAgent("stop-old")
	old.UpdatedAt = time.Now().Add(-time.Hour)
	newer := stoppedBoxAgent("stop-new")
	newer.UpdatedAt = time.Now()
	f.setSessions("box", old, newer)
	resumingNode(f)
	todo := onBoxTask(t, s, old.SessionID, "conv1", false)
	if err := s.linkTodoAgent(t.Context(), todo.ID, "box", newer.SessionID, "successor", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	// Same-todo successor links leave the stopped predecessor unreleased. That is not a running competitor.
	_, err := s.relayToTask(ownerAnswerRoute(t.Context(), time.Now()), todo.Origin, todo.ID,
		"Apply the answer to the newest stopped session", "Apply", nil)
	if err != nil {
		t.Fatalf("stopped predecessor blocked resume: %v", err)
	}
	var resumes []map[string]any
	for _, start := range startCalls(f) {
		if start["resume_session_id"] != nil {
			resumes = append(resumes, start)
		}
	}
	if len(resumes) != 1 || resumes[0]["resume_session_id"] != newer.SessionID {
		t.Fatalf("resumes = %v, want only %s", resumes, newer.SessionID)
	}
}

func TestUncertainOwnerAnswerWakesWaiterWithoutAnotherDelivery(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("stop0001")
	f.setSessions("box", c)
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	started, release := make(chan struct{}), make(chan struct{})
	f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
		close(started)
		<-release
		return nil, nodeAfterWrite
	})
	type routeResult struct{ err error }
	leader := make(chan routeResult, 1)
	go func() {
		_, err := s.relayToTask(ownerAnswerRoute(context.Background(), time.Now()), todo.Origin, todo.ID,
			"same answer", "Apply", nil)
		leader <- routeResult{err}
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("leader did not reach session.start")
	}
	s.tasks.mu.Lock()
	st := s.tasks.retrying[todo.ID]
	s.tasks.mu.Unlock()
	if st == nil {
		t.Fatal("leader has no in-flight taskStart")
	}
	waiter := make(chan error, 1)
	go func() {
		_, err := s.routeAfterStart(context.Background(), todo.Origin, todo.ID,
			"same answer", routedRelay, "Apply", nil, st)
		waiter <- err
	}()
	close(release)
	leaderErr := (<-leader).err
	if leaderErr == nil || !sendUnknown(leaderErr) {
		t.Fatalf("leader uncertain error = %v", leaderErr)
	}
	select {
	case waitErr := <-waiter:
		if waitErr == nil || !strings.Contains(waitErr.Error(), "没有再发消息") {
			t.Fatalf("waiter error = %v, want uncertain-start refusal", waitErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent waiter did not wake")
	}
	if starts := startCalls(f); len(starts) != 1 {
		t.Fatalf("waiter caused another start: %v", starts)
	}
	if sends := sentToAgent(f); len(sends) != 0 {
		t.Fatalf("waiter resent the answer: %v", sends)
	}
}

func TestDeliveredOwnerAnswerLetsWaiterSendToResumedSession(t *testing.T) {
	s, f := newQuietService(t)
	c := stoppedBoxAgent("stop0001")
	f.setSessions("box", c)
	started, release := make(chan struct{}), make(chan struct{})
	f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
		close(started)
		<-release
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		return map[string]any{"session": proto.Session{SessionID: p["resume_session_id"].(string), Agent: "claude", Status: proto.StatusIdle}}, nil
	})
	todo := onBoxTask(t, s, c.SessionID, "conv1", false)
	leader := make(chan error, 1)
	go func() {
		_, err := s.relayToTask(ownerAnswerRoute(context.Background(), time.Now()), todo.Origin, todo.ID,
			"first answer", "Apply", nil)
		leader <- err
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("leader did not reach session.start")
	}
	s.tasks.mu.Lock()
	st := s.tasks.retrying[todo.ID]
	s.tasks.mu.Unlock()
	if st == nil {
		t.Fatal("leader has no in-flight taskStart")
	}
	waiter := make(chan error, 1)
	go func() {
		_, err := s.routeAfterStart(context.Background(), todo.Origin, todo.ID,
			"second answer", routedRelay, "Apply", nil, st)
		waiter <- err
	}()
	close(release)
	if err := <-leader; err != nil {
		t.Fatalf("leader: %v", err)
	}
	select {
	case err := <-waiter:
		if err != nil {
			t.Fatalf("waiter: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent waiter did not wake")
	}
	sent := sentToAgent(f)
	if len(sent) != 1 || sent[0] != "second answer" {
		t.Fatalf("waiter sends = %v, want one second answer", sent)
	}
}

func TestAnswerResumeTakeOverClassification(t *testing.T) {
	if answerResumeCanTakeOver(nil) || answerResumeCanTakeOver(nodeAfterWrite) ||
		answerResumeCanTakeOver(db.ErrTodoCompleted) || answerResumeCanTakeOver(db.ErrTodoNotFound) ||
		answerResumeCanTakeOver(errAcceptStore) || answerResumeCanTakeOver(errSendNotKept{}) {
		t.Fatal("uncertain or task-state failure was eligible for a second recovery path")
	}
	if !answerResumeCanTakeOver(errors.New("launcher unavailable")) {
		t.Fatal("a definite pre-write refusal should fall back to supervisor handling")
	}
}
