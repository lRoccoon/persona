//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Decision deadlines (#3127, decision_deadline.go): a decision for the owner may carry a recommended default and a
// deadline; past it unanswered, a reversible one takes the default and records so on its to-do, one that cannot be
// undone is only reminded. Without a deadline nothing changes. All ids are placeholders.

// A reversible decision past its deadline takes the recommendation as the owner's OK would: it goes to the task's agent
// (saying it was taken by default), the ask is passed, and the task no longer waits for the user.
func TestReversibleDecisionTakesTheDefaultAtTheDeadline(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
	reviewTask(t, s, todo.ID, map[string]any{"verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%",
		"deadline": "2h", "reversible": true})
	a := askOf(s, todo.ID)
	if d := time.Until(a.Deadline); d < 119*time.Minute || d > 2*time.Hour || !a.Reversible {
		t.Fatalf("deadline %v (in %v), reversible %v", a.Deadline, d, a.Reversible)
	}
	sent := len(sentToAgent(f))
	s.sweepDecisionDeadlines(time.Now()) // not due yet
	if got := sentToAgent(f)[sent:]; len(got) != 0 || !askOf(s, todo.ID).AcceptedAt.IsZero() {
		t.Fatalf("taken before its deadline: %q", got)
	}
	pastDeadline(t, s, todo.ID)
	s.sweepDecisionDeadlines(time.Now())
	got := sentToAgent(f)[sent:]
	want := i18n.T(s.botLang(context.Background()), "assistant-reports.verdict_default_to_agent", i18n.Args{"option": "先灰度 10%"})
	if len(got) != 1 || got[0] != want {
		t.Fatalf("to the agent: %q, want %q", got, want)
	}
	if a := askOf(s, todo.ID); a.AcceptedAt.IsZero() || !a.ByDefault || a.DueAt.IsZero() {
		t.Fatalf("ask after the deadline: %+v", a)
	}
	if st := todoNow(s, todo.ID).Supervision.State; st == reviewNeedsUser {
		t.Fatalf("still waits for the user: %q", st)
	}
	s.sweepDecisionDeadlines(time.Now().Add(time.Hour))
	if got := sentToAgent(f)[sent:]; len(got) != 1 {
		t.Fatalf("taken twice: %q", got)
	}
}

// On the store, the default taken at the deadline is a decision on the task's to-do that says so: the recommendation, why
// (no answer by the deadline), and not the owner's own (an agent's source).
func TestDefaultTakenAtTheDeadlineIsADecisionOnTheTodo(t *testing.T) {
	database := todoTestDB(t)
	s, f, todo, _, _ := conclusionServiceOn(t, database, false)
	waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
	reviewTask(t, s, todo.ID, map[string]any{"verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%",
		"deadline": "30m", "reversible": true})
	pastDeadline(t, s, todo.ID)
	s.sweepDecisionDeadlines(time.Now())
	list, err := database.ListTodoDecisions(context.Background(), todo.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Choice != "先灰度 10%" || list[0].Question != "先灰度还是直接全量" || list[0].Source != db.DecisionAgent ||
		!strings.Contains(list[0].Reason, "到期按默认执行") {
		t.Fatalf("decisions %+v", list)
	}
}

// A decision that cannot be undone is never taken at its deadline: nothing goes to the agent, it keeps waiting for the
// user, and the user is reminded once (the decision push again, saying it is overdue).
func TestIrreversibleDecisionIsOnlyRemindedAtTheDeadline(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "要删掉旧的生产库表吗？")
	res := reviewTask(t, s, todo.ID, map[string]any{"verdict": "needs_user", "reason": "删不删旧表", "recommend": "删掉旧表",
		"deadline": "1h", "reversible": false})
	if !strings.Contains(res, "cannot be undone") {
		t.Fatalf("task_review does not say it is only reminded: %q", res)
	}
	sent, pushes := len(sentToAgent(f)), deadlinePushes(f, todo.ID)
	pastDeadline(t, s, todo.ID)
	s.sweepDecisionDeadlines(time.Now())
	if got := sentToAgent(f)[sent:]; len(got) != 0 {
		t.Fatalf("an irreversible decision was taken: %q", got)
	}
	a := askOf(s, todo.ID)
	if !a.AcceptedAt.IsZero() || a.ByDefault || a.DueAt.IsZero() {
		t.Fatalf("ask %+v", a)
	}
	if todoNow(s, todo.ID).Supervision.State != reviewNeedsUser {
		t.Fatal("no longer waits for the user")
	}
	// the list keeps the passed deadline beside "never": the row says how long it has waited past it (#18758)
	if listed, ok := s.todoAsks(context.Background())[todo.ID]; !ok || !listed.Deadline.Equal(a.Deadline) || listed.Default != defaultNever {
		t.Fatalf("listed ask after the reminder: %+v, want deadline %s and never", listed.TodoDecisionAsk, a.Deadline)
	}
	if n := deadlinePushes(f, todo.ID); n != pushes+1 {
		t.Fatalf("%d reminder pushes, want 1", n-pushes)
	}
	f.mu.Lock()
	body := f.pushes[len(f.pushes)-1].Body
	f.mu.Unlock()
	if !strings.Contains(body, "撤不回") {
		t.Fatalf("the reminder does not say it is not taken: %q", body)
	}
	s.sweepDecisionDeadlines(time.Now().Add(24 * time.Hour))
	if n := deadlinePushes(f, todo.ID); n != pushes+1 {
		t.Fatalf("reminded %d times, want once", n-pushes)
	}
	// A day later the old round is back for rechecking, not reminded again. Re-issue it with current facts; then the
	// owner can still take it.
	reviewTask(t, s, todo.ID, map[string]any{"verdict": "needs_user", "reason": "删不删旧表", "recommend": "删掉旧表",
		"deadline": "1h", "reversible": false})
	a = askOf(s, todo.ID)
	asked, _ := json.Marshal(a.AskedAt)
	if rec := acceptAt(s, todo.ID, strings.Trim(string(asked), `"`)); rec.Code != 200 {
		t.Fatalf("OK after the deadline: %d %s", rec.Code, rec.Body.String())
	}
	if got := sentToAgent(f)[sent:]; len(got) != 1 || !strings.Contains(got[0], "删掉旧表") {
		t.Fatalf("the owner's OK: %q", got)
	}
}

// An explicit reversible=false keeps the default 24-hour reminder deadline, but never authorizes the recommendation.
// The reason-based safeguards cover irreversible and outward-facing decisions at an explicit deadline too.
func TestNeedsUserDoesNotDefaultWhenRecommendationCannotBeUndone(t *testing.T) {
	for _, tc := range []struct {
		name     string
		whyOwner string
		deadline string
	}{
		{name: "explicit false with default deadline", whyOwner: whyPriority},
		{name: "irreversible with explicit deadline", whyOwner: whyIrreversible, deadline: "1h"},
		{name: "visible to others with explicit deadline", whyOwner: whyVisible, deadline: "1h"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, _, _ := conclusionService(t, false)
			waitsForReview(t, s, f, todo.ID, "The rollout is ready for a decision.")
			args := map[string]any{
				"verdict": "needs_user", "reason": "Choose the rollout", "recommend": "Proceed",
				"why_owner": tc.whyOwner, "reversible": false,
				"options": []map[string]string{{"label": "Proceed", "leads_to": "The recommendation runs"},
					{"label": "Wait", "leads_to": "Nothing changes"}},
				"cost_of_waiting": "The task waits",
			}
			if tc.deadline != "" {
				args["deadline"] = tc.deadline
			}
			res := reviewTask(t, s, todo.ID, args)
			sent, pushes := len(sentToAgent(f)), deadlinePushes(f, todo.ID)
			pastDeadline(t, s, todo.ID)
			s.sweepDecisionDeadlines(time.Now())
			if got := sentToAgent(f)[sent:]; len(got) != 0 {
				t.Fatalf("a decision that cannot be undone was taken by default: %q; task_review result %q", got, res)
			}
			a := askOf(s, todo.ID)
			if !a.AcceptedAt.IsZero() || a.ByDefault || a.DueAt.IsZero() {
				t.Fatalf("ask after the deadline: %+v", a)
			}
			if todoNow(s, todo.ID).Supervision.State != reviewNeedsUser {
				t.Fatal("no longer waits for the user")
			}
			if n := deadlinePushes(f, todo.ID); n != pushes+1 {
				t.Fatalf("%d reminder pushes, want 1", n-pushes)
			}
			if !strings.Contains(res, "cannot be undone") {
				t.Fatalf("task_review does not say it is only reminded: %q", res)
			}
		})
	}
}

// Without a deadline a decision waits as before, however long.
func TestDecisionWithoutDeadlineWaits(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
	reviewTask(t, s, todo.ID, map[string]any{"verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%"})
	sent, pushes := len(sentToAgent(f)), deadlinePushes(f, todo.ID)
	s.sweepDecisionDeadlines(time.Now().Add(400 * 24 * time.Hour))
	a := askOf(s, todo.ID)
	if got := sentToAgent(f)[sent:]; len(got) != 0 || !a.AcceptedAt.IsZero() || !a.DueAt.IsZero() || !a.Deadline.IsZero() {
		t.Fatalf("a decision without a deadline moved: sent %q, ask %+v", got, a)
	}
	if n := deadlinePushes(f, todo.ID); n != pushes {
		t.Fatalf("pushed %d times", n-pushes)
	}
}

// A deadline needs needs_user, a recommendation and whether it can be undone.
func TestTaskReviewDeadlineArguments(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"verdict": "needs_user", "reason": "A 还是 B", "recommend": "A", "deadline": "2h"}, "reversible"},
		{map[string]any{"verdict": "needs_user", "reason": "A 还是 B", "deadline": "2h", "reversible": true}, "recommend"},
		{map[string]any{"verdict": "accepted", "deadline": "2h", "reversible": true}, "needs_user only"},
		{map[string]any{"verdict": "needs_user", "reason": "A 还是 B", "recommend": "A", "deadline": "soon", "reversible": true}, "duration"},
		{map[string]any{"verdict": "needs_user", "reason": "A 还是 B", "recommend": "A", "deadline": "10s", "reversible": true}, "between"},
		// One that cannot be undone, or that others will see, is never taken by default (#3804).
		{map[string]any{"verdict": "needs_user", "reason": "A 还是 B", "recommend": "A", "deadline": "2h", "reversible": true,
			"why_owner": "irreversible"}, "never taken by default"},
		{map[string]any{"verdict": "needs_user", "reason": "A 还是 B", "recommend": "A", "deadline": "2h", "reversible": true,
			"why_owner": "visible_to_others"}, "never taken by default"},
	} {
		tc.args["todo_id"] = todo.ID
		asDecision(tc.args)
		raw, _ := json.Marshal(tc.args)
		if _, err := s.runTool(context.Background(), "server", "conv1", "task_review", raw); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: error %v, want one about %q", tc.args, err, tc.want)
		}
	}
	if a := askOf(s, todo.ID); a != nil {
		t.Fatalf("a refused review left an ask: %+v", a)
	}
}

// ---- ask_user ----

// A reversible question whose card waits until its deadline answers itself with the recommended option when it ends
// unanswered: the tool returns it, saying it was taken by default; its to-do is closed, and nothing else is told.
func TestAskUserTakesTheDefaultAtItsDeadline(t *testing.T) {
	old := askInlineSlack
	askInlineSlack = 2 * time.Minute // the card is expired at once, a minute before its 1m deadline
	t.Cleanup(func() { askInlineSlack = old })
	e := newAskTodoEnv(t, nil)
	ix, text := e.expireWith(strings.Replace(strings.Replace(askDeadlineArgsJSON, "%s", "1m", 1), "%s", "true", 1))
	if d := ix.ExpiresAt.Sub(ix.CreatedAt); d > time.Minute+time.Second {
		t.Fatalf("the card waits %v past its 1m deadline", d)
	}
	if d := ix.Questions[0].Options[0].Description; d == "CI is green" || !strings.HasSuffix(d, "\nCI is green") || ix.Questions[0].Options[0].Label != "Merge" {
		t.Fatalf("the recommended option on the card: %+v", ix.Questions[0].Options[0])
	}
	if !strings.Contains(text, "taken by default") || !strings.Contains(text, "Merge the release PR now? → Merge") {
		t.Fatalf("tool result %q", text)
	}
	todo := e.onlyAskTodo()
	if todo.DoneAt == nil {
		t.Fatal("its to-do is still open")
	}
	if got := e.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("the conversation was told besides the tool result: %q", got)
	}
}

// A reversible question whose deadline is after the card's wait becomes a to-do as before; at the deadline the sweep
// records the default on it, closes it and tells the asking conversation it was taken by default.
func TestAskTodoTakesTheDefaultAtALaterDeadline(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	_, text := e.expireWith(strings.Replace(strings.Replace(askDeadlineArgsJSON, "%s", "6h", 1), "%s", "true", 1))
	if !strings.Contains(text, "taken by default") || !strings.Contains(text, "new message") {
		t.Fatalf("tool result %q", text)
	}
	todo := e.onlyAskTodo()
	e.s.sweepDecisionDeadlines(time.Now())
	if cur := e.get(todo.ID); cur == nil || cur.DoneAt != nil {
		t.Fatal("closed before its deadline")
	}
	e.s.sweepDecisionDeadlines(time.Now().Add(7 * time.Hour))
	waitFor(t, "the to-do closed", func() bool { cur := e.get(todo.ID); return cur != nil && cur.DoneAt != nil })
	got := e.told("c1x1x1")
	if len(got) != 1 || !strings.Contains(got[0], "按你推荐的默认选项") || !strings.Contains(got[0], "Merge") {
		t.Fatalf("told %q", got)
	}
	e.s.sweepDecisionDeadlines(time.Now().Add(8 * time.Hour))
	if got := e.told("c1x1x1"); len(got) != 1 {
		t.Fatalf("told twice: %q", got)
	}
}

// On the store the default is a decision on the question's to-do, saying it was taken at the deadline.
func TestAskTodoDefaultIsADecision(t *testing.T) {
	database := todoTestDB(t)
	e := newAskTodoEnv(t, database)
	e.expireWith(strings.Replace(strings.Replace(askDeadlineArgsJSON, "%s", "6h", 1), "%s", "true", 1))
	todo := e.onlyAskTodo()
	e.s.sweepDecisionDeadlines(time.Now().Add(7 * time.Hour))
	waitFor(t, "the to-do closed", func() bool { cur := e.get(todo.ID); return cur != nil && cur.DoneAt != nil })
	waitFor(t, "its default recorded, after the close (askround.FinishDefault)", func() bool { return len(decisionsOf(t, database, todo.ID)) > 0 })
	list, err := database.ListTodoDecisions(context.Background(), todo.ID, true)
	if err != nil || len(list) != 1 || list[0].Choice != "Merge" || list[0].Source != db.DecisionAgent || !strings.Contains(list[0].Reason, "到期按默认执行") {
		t.Fatalf("decisions %+v %v", list, err)
	}
	if got := e.told("c1x1x1"); len(got) != 1 {
		t.Fatalf("told %q", got)
	}
}

// A question that cannot be undone is never answered by default: past its deadline it stays an open to-do, the tool
// says nothing was taken, and the owner is pushed one reminder.
func TestIrreversibleAskUserIsOnlyReminded(t *testing.T) {
	old := askInlineSlack
	askInlineSlack = 2 * time.Minute // the card is expired at once, a minute before its 1m deadline
	t.Cleanup(func() { askInlineSlack = old })
	e := newAskTodoEnv(t, nil)
	pushes := func() int { e.f.mu.Lock(); defer e.f.mu.Unlock(); return len(e.f.pushes) }
	before := pushes()
	_, text := e.expireWith(strings.Replace(strings.Replace(askDeadlineArgsJSON, "%s", "1m", 1), "%s", "false", 1))
	if !strings.Contains(text, "cannot be undone") || !strings.Contains(text, "nothing was taken") {
		t.Fatalf("tool result %q", text)
	}
	todo := e.onlyAskTodo()
	if todo.DoneAt != nil {
		t.Fatal("closed")
	}
	if n := pushes() - before; n != 1 {
		t.Fatalf("%d reminders, want 1", n)
	}
	e.f.mu.Lock()
	last := e.f.pushes[len(e.f.pushes)-1]
	e.f.mu.Unlock()
	if last.Level != "P0" || !strings.HasPrefix(last.RelatedKey, "ask-overdue:") {
		t.Fatalf("an overdue decision of the owner's is P0: level %q key %q", last.Level, last.RelatedKey)
	}
	e.s.sweepDecisionDeadlines(time.Now().Add(48 * time.Hour))
	if n := pushes() - before; n != 1 {
		t.Fatalf("%d reminders after the sweep, want 1", n)
	}
	if got := e.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("told %q", got)
	}
	if cur := e.get(todo.ID); cur == nil || cur.DoneAt != nil {
		t.Fatal("no longer waits")
	}
}

// The owner answering the decision's card with a choice of their own ends its deadline, even when that answer did not
// reach the agent: the recommendation they turned down is never taken by default afterwards.
func TestOwnersOwnAnswerEndsTheDeadline(t *testing.T) {
	needsLarkLayer(t)
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("send fails %v", fail), func(t *testing.T) {
			s, f, todo, _, _ := conclusionService(t, false)
			waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
			reviewTask(t, s, todo.ID, map[string]any{"verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%",
				"deadline": "2h", "reversible": true})
			a := askOf(s, todo.ID)
			if fail {
				f.mu.Lock()
				f.failSend = errors.New("node down")
				f.mu.Unlock()
			}
			if !s.acceptReply(context.Background(), "om_mine", "直接全量", false, a.MessageID) {
				t.Fatal("the reply was not taken as the decision's")
			}
			f.mu.Lock()
			f.failSend = nil
			f.mu.Unlock()
			sent := len(sentToAgent(f))
			s.accept.mu.Lock()
			if cur := s.accept.asks[todo.ID]; cur != nil {
				cur.Deadline = time.Now().Add(-time.Minute)
			}
			s.accept.mu.Unlock()
			s.sweepDecisionDeadlines(time.Now())
			for _, m := range sentToAgent(f)[sent:] {
				if strings.Contains(m, "先灰度 10%") {
					t.Fatalf("the recommendation the owner turned down was taken: %q", m)
				}
			}
		})
	}
}

// A default that does not reach the agent is not retried every minute (it may have reached it after all): the owner is
// reminded instead and can still take it.
func TestFailedDefaultRemindsInsteadOfRetrying(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
	reviewTask(t, s, todo.ID, map[string]any{"verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%",
		"deadline": "2h", "reversible": true})
	pastDeadline(t, s, todo.ID)
	pushes := deadlinePushes(f, todo.ID)
	f.mu.Lock()
	f.failSend = errors.New("node down")
	f.mu.Unlock()
	s.sweepDecisionDeadlines(time.Now())
	f.mu.Lock()
	f.failSend = nil
	f.mu.Unlock()
	a := askOf(s, todo.ID)
	if !a.AcceptedAt.IsZero() || a.ByDefault || a.DueAt.IsZero() {
		t.Fatalf("ask after a failed default: %+v", a)
	}
	// still the owner's, and the list says so beside the passed deadline (#18758)
	if listed, ok := s.todoAsks(context.Background())[todo.ID]; !ok || !listed.Deadline.Equal(a.Deadline) || listed.Default != defaultNever {
		t.Fatalf("listed ask after a failed default: %+v, want deadline %s and never", listed.TodoDecisionAsk, a.Deadline)
	}
	if n := deadlinePushes(f, todo.ID); n != pushes+1 {
		t.Fatalf("%d reminders, want 1", n-pushes)
	}
	sent := len(sentToAgent(f))
	s.sweepDecisionDeadlines(time.Now().Add(time.Hour))
	if got := sentToAgent(f)[sent:]; len(got) != 0 {
		t.Fatalf("retried: %q", got)
	}
}

// A question's default cut off before it went (the assistant stopped after claiming it) goes on the next sweep.
func TestInterruptedAskDefaultResumes(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	e.expireWith(strings.Replace(strings.Replace(askDeadlineArgsJSON, "%s", "6h", 1), "%s", "true", 1))
	todo := e.onlyAskTodo()
	e.s.askTodos.mu.Lock()
	e.s.askTodos.list[0].DueAt, e.s.askTodos.list[0].ByDefault = time.Now(), true // claimed long ago, never sent
	e.s.askTodos.mu.Unlock()
	e.s.sweepDecisionDeadlines(time.Now().Add(7 * time.Hour))
	waitFor(t, "the to-do closed", func() bool { cur := e.get(todo.ID); return cur != nil && cur.DoneAt != nil })
	if got := e.told("c1x1x1"); len(got) != 1 || !strings.Contains(got[0], "按你推荐的默认选项") {
		t.Fatalf("told %q", got)
	}
}

func TestAskUserDeadlineInputAndNoDeadline(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	args := `{"deadline":3600,"reversible":true,"questions":[{"question":"Q","recommend":"A","options":[{"label":"A"},{"label":"B"}]}]}`
	if _, err := e.s.toolAskUser(context.Background(), "server", "c1x1x1", json.RawMessage(args)); err == nil {
		t.Fatal("a numeric deadline was accepted")
	}
	if qs := e.s.pendingQuestions(); len(qs) != 0 {
		t.Fatalf("a refused question is out: %+v", qs)
	}
	ix, _ := e.expire()
	if got := ix.ExpiresAt.Sub(ix.CreatedAt); got != askUserWait {
		t.Fatalf("card waits %v, want %v", got, askUserWait)
	}
	if string(ix.ToolInput) != askTodoArgs {
		t.Fatalf("arguments rewritten: %s", ix.ToolInput)
	}
	if ix.Questions[0].Options[0].Description != "CI is green" || ix.Questions[0].Options[1].Description != "until the review is in" {
		t.Fatalf("options %+v", ix.Questions[0].Options)
	}
	todo := e.onlyAskTodo()
	e.s.sweepDecisionDeadlines(time.Now().Add(29 * 24 * time.Hour))
	if cur := e.get(todo.ID); cur == nil || cur.DoneAt != nil {
		t.Fatal("closed")
	}
	if got := e.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("told %q", got)
	}
}

// A default whose direct send times out is queued for the asking conversation, so it counts as sent; what records
// that (the decisions, the answer, closing the to-do) must not run on the send's spent context, or the store keeps the
// question claimed but unanswered and a restart sends the default a second time (#22438).
func TestTimedOutDefaultSendIsStillRecorded(t *testing.T) {
	database := todoTestDB(t)
	e := newAskTodoEnv(t, database)
	e.expireWith(strings.Replace(strings.Replace(askDeadlineArgsJSON, "%s", "6h", 1), "%s", "true", 1))
	todo := e.onlyAskTodo()
	old := askDefaultSendWait
	askDefaultSendWait = 300 * time.Millisecond
	t.Cleanup(func() { askDefaultSendWait = old })
	e.f.mu.Lock()
	e.f.assistantSendHangs = true
	e.f.mu.Unlock()
	e.s.askTodoDue(context.Background(), todo.ID, false, time.Now().Add(7*time.Hour))
	waitFor(t, "the to-do closed by its default", func() bool { cur := e.get(todo.ID); return cur != nil && cur.DoneAt != nil })
	e.f.mu.Lock()
	e.f.assistantSendHangs = false
	e.f.mu.Unlock()
	waitFor(t, "its default recorded, after the close (askround.FinishDefault)", func() bool { return len(decisionsOf(t, database, todo.ID)) > 0 })
	if rows, err := database.ListTodoDecisions(context.Background(), todo.ID, true); err != nil || len(rows) != 1 || rows[0].Source != db.DecisionAgent {
		t.Fatalf("decisions after the timed-out send: %+v, %v", rows, err)
	}
	// A restarted service reads the question as answered, so no sweep claims its default again (a claim is saved before
	// its send goes out, so a second one would show here whatever the delivery's timing).
	again := newAskTodoEnv(t, database)
	later := time.Now().Add(8 * time.Hour)
	stored, ok := again.s.askTodoOf(context.Background(), todo.ID)
	if !ok || stored.AnsweredAt.IsZero() || askTodoDeadlineDue(stored, later) {
		t.Fatalf("stored after the timed-out send: %+v (found %v)", stored, ok)
	}
	again.s.sweepAskDeadlines(later)
	if a, _ := again.s.askTodoOf(context.Background(), todo.ID); !a.ClaimedAt.IsZero() || !a.DueAt.Equal(stored.DueAt) {
		t.Fatalf("the default was claimed again after a restart: %+v", a)
	}
}
