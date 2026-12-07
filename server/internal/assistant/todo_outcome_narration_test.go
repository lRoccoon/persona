//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// #25023: a line that only leads into tool calls, which the agent's last turn ended on.
const outcomeLeadIn = "Let me check what's left in the scratch directory before deleting it:"

// outcomeLeadInTurn is a last turn that ends on outcomeLeadIn and the tool calls it introduces, with no text after.
func outcomeLeadInTurn(before ...proto.Item) []proto.Item {
	items := append([]proto.Item{{Kind: proto.KindText, Role: "user", Text: "清理一下临时目录"}}, before...)
	return append(items,
		proto.Item{Kind: proto.KindText, Role: "assistant", Text: outcomeLeadIn},
		proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "Bash", Text: "ls /tmp/scratch"},
		proto.Item{Kind: proto.KindToolResult, Role: "user", Text: "a.txt"},
		proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "Bash", Text: "rm -r /tmp/scratch"},
		proto.Item{Kind: proto.KindToolResult, Role: "user", Text: ""})
}

// outcomeLogs captures what s logs.
func outcomeLogs(s *Service) func() string {
	var mu sync.Mutex
	var lines []string
	s.logf = func(format string, args ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(lines, "\n")
	}
}

// A text followed only by the tool calls it introduces is no reply; an earlier text of the turn that is not one still is,
// and so is a last text no tool call follows, colon or not.
func TestOutcomeTurnReplySkipsLeadIn(t *testing.T) {
	if reply, leadIn := outcomeTurnReply(outcomeLeadInTurn()); reply != "" || !leadIn {
		t.Fatalf("lead-in only = %q, %v; want none", reply, leadIn)
	}
	report := "Done: PR https://github.com/o/r/pull/7 merged, the live check passed.\n\nNothing else is open."
	if reply, leadIn := outcomeTurnReply(outcomeLeadInTurn(proto.Item{Kind: proto.KindText, Role: "assistant", Text: report},
		proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "Bash"})); reply != report || !leadIn {
		t.Fatalf("report before the lead-in = %q, %v", reply, leadIn)
	}
	for _, text := range []string{"Here is what changed:", "修好了，PR 已合并。"} {
		items := []proto.Item{{Kind: proto.KindToolUse, Role: "assistant"}, {Kind: proto.KindText, Role: "assistant", Text: text}}
		if reply, leadIn := outcomeTurnReply(items); reply != text || leadIn {
			t.Fatalf("last text %q = %q, %v", text, reply, leadIn)
		}
	}
	// "：" and "…" lead in as ":" does; a sentence that ends otherwise followed by a tool call is still the reply.
	for text, want := range map[string]bool{"我先看看还剩什么：": true, "Checking the logs…": true, "**Next:**": true, "All done.": false} {
		items := []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: text}, {Kind: proto.KindToolUse, Role: "assistant"}}
		if reply, leadIn := outcomeTurnReply(items); leadIn != want || (reply == "") != want {
			t.Fatalf("%q = %q, %v; want lead-in %v", text, reply, leadIn, want)
		}
	}
}

// The agent's last turn ends on a lead-in and its tool calls: neither the line nor the session list's last_text (the
// same line) becomes what the task came to, for the model or the fallback; with nothing else to read, nothing is
// written, and that is logged.
func TestTaskOutcomeIgnoresLeadInNarration(t *testing.T) {
	database := todoTestDB(t)
	s, f, todo := outcomeEnv(t, database, outcomeReply)
	f.setItems(outcomeLeadInTurn()...)
	f.setSessions("box", proto.Session{SessionID: "s1", Title: "修登录", Cwd: "/code/weather/ios", LastText: outcomeLeadIn})
	logs := outcomeLogs(s)
	s.recordTaskOutcome(todo, time.Now().UTC()) // f.outcome empty: the model would fail
	if list, _ := database.ListTodoDecisions(context.Background(), todo.ID, true); len(list) != 0 {
		t.Fatalf("decisions = %+v, want no conclusion", list)
	}
	if log := kbEng(t, s).Store.Log("天气-app", 10); len(log) != 0 {
		t.Fatalf("log = %v, want no line", log)
	}
	if len(f.outcomeAsked) != 0 || !strings.Contains(logs(), "outcome: no agent reply to read") {
		t.Fatalf("model asked %d times; logs = %q", len(f.outcomeAsked), logs())
	}
}

// acceptReviewed supervises todo under conv1 and accepts it with note and its criteria's evidence (completeReviewChecks).
func acceptReviewed(t *testing.T, s *Service, todo Todo, note string, criteria ...string) {
	t.Helper()
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	s.superviseTodo(ctx, todo.ID, "conv1", criteria, 0)
	args := map[string]any{"todo_id": todo.ID, "verdict": reviewAccepted, "checks": completeReviewChecks(todoNow(s, todo.ID))}
	if note != "" {
		args["note"] = note
	}
	raw, _ := json.Marshal(args)
	if _, err := s.runTool(ctx, "server", "conv1", "task_review", raw); err != nil {
		t.Fatal(err)
	}
	if done := todoNow(s, todo.ID); done.DoneAt == nil || done.DoneBy != db.DoneByReview {
		t.Fatalf("not closed by the review: %+v", done)
	}
	s.tasks.outcomeRuns.Wait()
}

// A task the review accepted: the review's note and evidence go to the model with the replies; a lead-in is not among
// them. Without the model the note is the conclusion, and the fallback says so in the log.
func TestTaskOutcomeReadsAcceptedReview(t *testing.T) {
	const note = "PR #7 合并，线上实测通过，临时目录已清理"
	t.Run("model", func(t *testing.T) {
		s, f, todo := outcomeEnv(t, nil, outcomeReply)
		f.setItems(outcomeLeadInTurn()...)
		f.outcome = `{"outcome":"PR #7 合并并通过线上实测","links":[],"decisions":[],"pitfalls":[]}`
		acceptReviewed(t, s, todo, note, "PR 合并", "线上实测")
		f.mu.Lock()
		asked := append([]modelCall(nil), f.outcomeAsked...)
		f.mu.Unlock()
		if len(asked) != 1 {
			t.Fatalf("model asked %d times", len(asked))
		}
		user := asked[0].User
		for _, want := range []string{"验收通过的评审：", note, "- PR 合并：verified: PR 合并", "- 线上实测：verified: 线上实测"} {
			if !strings.Contains(user, want) {
				t.Fatalf("model input lacks %q:\n%s", want, user)
			}
		}
		if strings.Contains(user, outcomeLeadIn) {
			t.Fatalf("model input carries the lead-in:\n%s", user)
		}
		if log := kbEng(t, s).Store.Log("天气-app", 10); len(log) != 1 || !strings.Contains(log[0], "结论：PR #7 合并并通过线上实测") {
			t.Fatalf("log = %v", log)
		}
	})
	t.Run("fallback", func(t *testing.T) {
		database := todoTestDB(t)
		s, f, todo := outcomeEnv(t, database, outcomeReply)
		f.setItems(outcomeLeadInTurn()...)
		logs := outcomeLogs(s)
		acceptReviewed(t, s, todo, note, "PR 合并") // f.outcome empty: the model fails
		list, _ := database.ListTodoDecisions(context.Background(), todo.ID, true)
		if len(list) != 1 || list[0].Source != db.DecisionOutcome || list[0].Choice != note {
			t.Fatalf("decisions = %+v, want the review's note", list)
		}
		if log := kbEng(t, s).Store.Log("天气-app", 10); len(log) != 1 || !strings.Contains(log[0], "结论："+note) {
			t.Fatalf("log = %v", log)
		}
		if !strings.Contains(logs(), "(the review's note instead)") {
			t.Fatalf("logs = %q", logs())
		}
	})
}

// The done report reaches the outcome model as its one-line Text only: its Detail is the apps' (TaskProgress, #3181),
// so none of it is in the prompt.
func TestTaskOutcomeReportTextNotDetail(t *testing.T) {
	const text, detail = "PR #7 merged, the live check passed", "- Did: private working notes the apps alone show"
	s, f, todo := outcomeEnv(t, nil, outcomeReply)
	f.setItems(outcomeLeadInTurn()...)
	f.outcome = `{"outcome":"PR #7 合并","links":[],"decisions":[],"pitfalls":[]}`
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	s.superviseTodo(context.Background(), todo.ID, "conv1", []string{"PR 合并"}, 0)
	// As report_to_supervisor keeps it: in memory (noteProgress).
	if !s.noteProgress(context.Background(), todo.ID, TaskProgress{Kind: upReportDone, Text: text, Detail: detail, At: time.Now().UTC()}) {
		t.Fatal("the done report was not kept")
	}
	acceptReviewed(t, s, todo, "看过了", "PR 合并")
	f.mu.Lock()
	asked := append([]modelCall(nil), f.outcomeAsked...)
	f.mu.Unlock()
	if len(asked) != 1 {
		t.Fatalf("model asked %d times", len(asked))
	}
	if user := asked[0].User; !strings.Contains(user, "Agent 的完成报告：\n"+text) || strings.Contains(user, "private working notes") {
		t.Fatalf("model input, want the report's Text and none of its Detail:\n%s", user)
	}
}

// The accepted review gave only evidence and the agent nothing but a lead-in: the model is asked, and when it fails
// nothing is left to fall back on, so no conclusion is written (no row, no timeline line) and the log says why.
func TestTaskOutcomeNothingUsableWritesNoConclusion(t *testing.T) {
	database := todoTestDB(t)
	s, f, todo := outcomeEnv(t, database, outcomeReply)
	f.setItems(outcomeLeadInTurn()...)
	logs := outcomeLogs(s)
	acceptReviewed(t, s, todo, "", "PR 合并")
	if list, _ := database.ListTodoDecisions(context.Background(), todo.ID, true); len(list) != 0 {
		t.Fatalf("decisions = %+v, want none", list)
	}
	if log := kbEng(t, s).Store.Log("天气-app", 10); len(log) != 0 {
		t.Fatalf("log = %v, want no line", log)
	}
	f.mu.Lock()
	asked := len(f.outcomeAsked)
	f.mu.Unlock()
	if asked != 1 || !strings.Contains(logs(), "and nothing to fall back on: no conclusion recorded") {
		t.Fatalf("model asked %d times; logs = %q", asked, logs())
	}
}

// Every use of the fallback is logged with why: a paused model too (it used to say nothing), a failing one, and one
// that gave no outcome; the model's own outcome logs nothing.
func TestTaskOutcomeFallbackLogged(t *testing.T) {
	for _, c := range []struct {
		name string
		out  taskOutcome
		err  error
		want string
	}{
		{"paused", taskOutcome{}, &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota, Until: time.Now().Add(time.Hour)}},
			"outcome: the model is paused (the latest reply instead)"},
		{"failed", taskOutcome{}, errors.New("no model"), "outcome: no model (the latest reply instead)"},
		{"empty", taskOutcome{Outcome: " "}, nil, "outcome: the model gave no outcome (the latest reply instead)"},
		{"model", taskOutcome{Outcome: "修好了"}, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, todo := outcomeEnv(t, nil, outcomeReply)
			logs := outcomeLogs(s)
			s.tasks.outcomeAsk = func(context.Context, prompts.TodoOutcomeInput) (taskOutcome, error) { return c.out, c.err }
			s.recordTaskOutcome(todo, time.Now().UTC())
			log := kbEng(t, s).Store.Log("天气-app", 10)
			if len(log) != 1 {
				t.Fatalf("log = %v", log)
			}
			if c.want == "" {
				if strings.Contains(logs(), "instead") || !strings.Contains(log[0], "结论：修好了") {
					t.Fatalf("model's outcome: logs = %q, log = %v", logs(), log)
				}
				return
			}
			if !strings.Contains(logs(), c.want) || !strings.Contains(log[0], "结论：修好了：登录页") {
				t.Fatalf("logs = %q, log = %v; want %q", logs(), log, c.want)
			}
		})
	}
}

// The fallback reads the newest reply, else the done report, else the review's note; nothing when all are empty.
func TestFallbackOutcomeOrder(t *testing.T) {
	closing := outcomeClose{Note: "note", Report: "report", Checks: []prompts.TodoOutcomeCheck{{Criterion: "c", Evidence: "e"}}}
	for _, c := range []struct {
		agents     []outcomeAgent
		closing    outcomeClose
		text, from string
	}{
		{[]outcomeAgent{{Text: "reply"}}, closing, "reply", "the latest reply"},
		{nil, closing, "report", "the done report"},
		{nil, outcomeClose{Note: "note"}, "note", "the review's note"},
		{nil, outcomeClose{Checks: closing.Checks}, "", ""},
	} {
		if text, from := fallbackOutcome(c.agents, c.closing); text != c.text || from != c.from {
			t.Fatalf("fallbackOutcome(%+v, %+v) = %q, %q; want %q, %q", c.agents, c.closing, text, from, c.text, c.from)
		}
	}
}
