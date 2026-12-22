//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

func findingDropReview(ids []string) map[string]any {
	return map[string]any{
		"verdict": reviewNeedsUser, "headline": "还要继续排查吗？", "why_owner": whyPriority,
		"prior_decision": "none", "new_context": "历史数据已经过期", "cost_of_waiting": "排查会暂停",
		"recommend": "保留", "options": []DecisionOption{
			{Label: "放弃", LeadsTo: "停止排查", DropsFindings: ids},
			{Label: "保留", LeadsTo: "继续排查"},
		},
	}
}

func TestStructuredFindingDropReview(t *testing.T) {
	s, f, todo := findingTaskWithHub(t, todoTestDB(t))
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	args := findingDropReview([]string{"logs"})
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		at := time.Now().Add(time.Second)
		return map[string]any{"items": []proto.Item{
			{ID: "q", Role: "assistant", Kind: proto.KindText, Text: args["headline"].(string), TS: at},
			{ID: "a", Role: "user", Kind: proto.KindText, Text: "放弃", TS: at.Add(time.Second)},
		}}, nil
	})
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	a := askOf(s, todo.ID)
	if a == nil || a.AgentReply != nil || !a.Deadline.IsZero() || a.Reversible || a.Options[1].Label != "放弃" || !slices.Equal(a.Options[1].DropsFindings, []string{"logs"}) {
		t.Fatalf("wrong card after reordering: %+v", a)
	}
	app := s.todoAsks(t.Context())[todo.ID]
	if len(app.Options) != 2 || !strings.Contains(app.Options[1].LeadsTo, "logs") || strings.Contains(app.Options[0].LeadsTo, "logs") || app.Default != defaultNever {
		t.Fatalf("App consent: %+v", app)
	}
	notice := findingDropNotice(s.botLang(t.Context()), 1, a.Options[1])
	card := s.decisionConclusionCard(t.Context(), todo, *a)
	visible := false
	for _, el := range card.Body.Elements {
		if e, ok := el.(map[string]any); ok && e["tag"] == "markdown" && e["content"] == notice {
			visible = true
		}
	}
	if !visible {
		t.Fatalf("missing unfolded notice %q in %v", notice, card.Body.Elements)
	}
	before := len(sentToAgent(f))
	rec := postAcceptFindingDrop(s, todo, a, "放弃", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	rows := issueDecisionRows(t, s, todo.ID)
	if len(rows) != 1 || rows[0].Choice != "放弃" || rows[0].Question != args["headline"] || !slices.Equal(rows[0].DropsFindings, []string{"logs"}) || rows[0].SourceMessage != findingOwnerDecisionPrefix+rows[0].ID {
		t.Fatalf("decision: %+v", rows)
	}
	if len(sentToAgent(f)) != before || askOf(s, todo.ID).TextDelivery != decisionTextRecorded {
		t.Fatal("answer escaped supervisor path")
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: "logs", Drop: rows[0].ID}); err != nil {
		t.Fatal(err)
	}
}

func TestStructuredFindingDropInvalid(t *testing.T) {
	s, todo := findingTask(t, todoTestDB(t))
	if _, err := reviewErr(s, todo.ID, findingDropReview([]string{"logs"})); err == nil {
		t.Fatal("accepted missing report")
	}
	reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	many := make([]string, 31)
	for i := range many {
		many[i] = fmt.Sprintf("id%d", i)
	}
	for _, ids := range [][]string{{"unknown"}, {"logs", "logs"}, {"*"}, {" logs"}, {"logs", "bad id"}, many} {
		if _, err := reviewErr(s, todo.ID, findingDropReview(ids)); err == nil || !strings.Contains(err.Error(), "drops_findings") {
			t.Fatalf("scope %q: %v", ids, err)
		}
	}
	cur := todoNow(s, todo.ID)
	cur.Supervision.Round++
	if err := validateFindingDropOptions(cur, []DecisionOption{{DropsFindings: []string{"logs"}}}, time.Time{}); err == nil {
		t.Fatal("accepted old generation")
	}
	if a := askOf(s, todo.ID); a != nil {
		t.Fatalf("invalid review sent card: %+v", a)
	}
}

func TestStructuredFindingDropLarkAndKeep(t *testing.T) {
	needsLarkLayer(t)
	for _, tc := range []struct {
		label string
		lark  bool
	}{{"放弃", true}, {"保留", true}, {"保留", false}, {"Drop", false}} {
		t.Run(fmt.Sprintf("%s/lark=%t", tc.label, tc.lark), func(t *testing.T) {
			s, f, todo := findingTaskWithHub(t, todoTestDB(t))
			opts := []DecisionOption{{Label: "放弃", DropsFindings: []string{"logs"}, LeadsTo: "不再调查"}, {Label: "保留", LeadsTo: "继续调查"}, {Label: "Drop", LeadsTo: "No scope"}}
			report, a := seedFindingDropAsk(t, s, todo, "放弃", opts)
			s.accept.mu.Lock()
			if tc.label != "Drop" {
				a.Reason = "要继续调查吗？"
			}
			s.accept.mu.Unlock()
			before := len(sentToAgent(f))
			if tc.lark {
				opt := tc.label
				if opt == a.Recommend {
					opt = ""
				}
				resp, err := s.FeishuAction(t.Context(), FeishuAction{Event: findingDropPress(todo, a, opt), VerifiedOwnerButton: true})
				if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
					t.Fatalf("press: %+v %v", resp, err)
				}
			} else if rec := postAskFindingDrop(s, todo, a, fmt.Sprintf(`{"option":%q}`, tc.label), true); rec.Code != http.StatusOK {
				t.Fatal(rec.Body.String())
			}
			rows := issueDecisionRows(t, s, todo.ID)
			if len(rows) != 1 || rows[0].Choice != tc.label || len(sentToAgent(f)) != before || askOf(s, todo.ID).TextDelivery != decisionTextRecorded {
				t.Fatalf("decision: %+v", rows)
			}
			d := rows[0]
			drop := tc.label == "放弃"
			if taskapp.OwnerFindingDrop(d, d.ID, "logs", report.ReportedAt) != drop || taskapp.OwnerFindingDrop(d, d.ID, "other", report.ReportedAt) || !drop && (len(d.DropsFindings) > 0 || d.SourceMessage != "") {
				t.Fatalf("bad scope: %+v", d)
			}
		})
	}
}

func TestStructuredFindingDropRequiresIndividualOwnerPress(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo := findingTaskWithHub(t, todoTestDB(t))
	opts := findingDropReview([]string{"logs"})["options"].([]DecisionOption)
	_, a := seedFindingDropAsk(t, s, todo, "放弃", opts)
	s.accept.mu.Lock()
	a.Reason, a.WhyOwner, a.Reversible, a.Deadline = "还要继续排查吗？", whyPriority, true, time.Now().Add(-time.Hour)
	s.accept.mu.Unlock()
	before := len(sentToAgent(f))
	for _, label := range []string{"放弃", "保留"} {
		if rec := postAcceptFindingDrop(s, todo, a, label, false); rec.Code < 400 {
			t.Fatalf("unverified App: %s", rec.Body.String())
		}
		resp, err := s.FeishuAction(t.Context(), FeishuAction{Event: findingDropPress(todo, a, label)})
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "error" {
			t.Fatalf("unverified Lark: %+v %v", resp, err)
		}
	}
	if rec := postAskFindingDrop(s, todo, a, `{"text":"放弃"}`, true); rec.Code < 400 {
		t.Fatalf("text: %s", rec.Body.String())
	}
	rec := postBatchFindingDrop(s, todo, "放弃", true)
	var batch batchDecisionResponse
	if json.Unmarshal(rec.Body.Bytes(), &batch) != nil || batch.Failed != 1 || batchRecommendEligible(todo, a) {
		t.Fatalf("batch: %s", rec.Body.String())
	}
	round := a.AskedAt.UTC().Format(timeKeyLayout)
	items := mustJSON([]batchDecisionItem{{TodoID: todo.ID, Option: "放弃", ExpectedAskID: askDecisionPrefix + round, ExpectedAskedAt: round}})
	resp := pressBatchCard(t, s, map[string]any{"a": "batch_decide", "label": "Confirm", "items": string(items)}, "om_group")
	if resp.Toast == nil || resp.Toast.Type != "warning" {
		t.Fatalf("Lark batch: %+v", resp)
	}
	for _, told := range []bool{true, false} {
		if _, err := s.toolTaskDecided(t.Context(), "server", "conv1", mustJSON(map[string]any{"todo_id": todo.ID, "option": "放弃", "said": "放弃", "told_agent": told})); err == nil {
			t.Fatal("task_decided succeeded")
		}
	}
	worker := todo.Agents[0]
	at := a.AskedAt.Add(time.Second)
	s.agentDecisionSpoke(t.Context(), SessionRef{MachineID: worker.MachineID, SessionID: worker.SessionID}, at, "放弃")
	s.supervisorDecisionSpoke(t.Context(), SessionRef{MachineID: "server", SessionID: todo.Supervision.Supervisor}, at, "放弃", "fixture")
	if s.supervisorSettlePending(todo.ID, time.Now()) || !s.acceptReply(t.Context(), "om_reply", "放弃", false, a.MessageID) {
		t.Fatal("chat reply bypassed guard")
	}
	if r, err := s.acceptTryAs(t.Context(), todo.ID, "", true); err != nil || r.taken {
		t.Fatalf("default: %+v %v", r, err)
	}
	assertFindingDropStillPending(t, s, todo)
	s.handleTaskDeadline(t.Context(), todo.ID, a.AskedAt, time.Now())
	if len(issueDecisionRows(t, s, todo.ID)) != 0 || !askOf(s, todo.ID).AcceptedAt.IsZero() || len(sentToAgent(f)) != before {
		t.Fatal("automatic settlement or worker delivery")
	}
}

func TestStructuredFindingDropOnlySelectedOption(t *testing.T) {
	s, todo := findingTask(t, todoTestDB(t))
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs,
		{ID: "metrics", Summary: "Missing data", Next: "Restore data", Source: "report#metrics"},
		{ID: "other", Summary: "Other issue", Next: "Check another source", Source: "report#other"}})
	args := findingDropReview([]string{"logs", "metrics"})
	args["options"] = append(args["options"].([]DecisionOption), DecisionOption{Label: "只放弃其他项", LeadsTo: "保留日志和指标", DropsFindings: []string{"other"}})
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	a := askOf(s, todo.ID)
	if rec := postAcceptFindingDrop(s, todo, a, "放弃", true); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	rows := issueDecisionRows(t, s, todo.ID)
	if len(rows) != 1 || !slices.Equal(rows[0].DropsFindings, []string{"logs", "metrics"}) {
		t.Fatalf("wrong selected scope: %+v", rows)
	}
	d := rows[0]
	for _, f := range report.Items {
		if got := taskapp.OwnerFindingDrop(d, d.ID, f.ID, f.ReportedAt); got != (f.ID != "other") {
			t.Errorf("finding %s allowed=%v", f.ID, got)
		}
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: "logs", Drop: d.ID}, findingDisposition{ID: "metrics", Drop: d.ID}, findingDisposition{ID: "other", Drop: d.ID}); err == nil {
		t.Fatal("unselected option released")
	}
}
