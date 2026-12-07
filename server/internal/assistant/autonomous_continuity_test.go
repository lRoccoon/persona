package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type memOwnerDropStore struct {
	*profileTaskStore
	todoStore
	decMu     sync.Mutex
	decisions []db.TodoDecisionRow
}

func (st *memOwnerDropStore) InsertTodoDecision(_ context.Context, row db.TodoDecisionRow) (bool, error) {
	st.decMu.Lock()
	defer st.decMu.Unlock()
	st.decisions = append(st.decisions, row)
	return true, nil
}

func (st *memOwnerDropStore) AppendFeed(context.Context, db.FeedRow) error { return nil }

func (*memOwnerDropStore) AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}

func (st *memOwnerDropStore) ListTodoDecisions(_ context.Context, todoID string, _ bool) ([]db.TodoDecisionRow, error) {
	st.decMu.Lock()
	defer st.decMu.Unlock()
	var rows []db.TodoDecisionRow
	for _, row := range st.decisions {
		if row.TodoID == todoID {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func syntheticInvestigationDeadlockTask(t *testing.T, st Store, makeStale bool, findings []investigationFinding) (*Service, *fakeHub, Todo, *investigationFindings) {
	t.Helper()
	ctx := context.Background()
	s, f := newQuietServiceOn(t, st)
	holdDigest(s)
	raw := json.RawMessage(`{"tasks":[{"title":"Audit script credential hygiene","prompt":"Scan helper scripts and report any issues.","goal":"Audit report delivered","done_when":["Audit report delivered"],"expect_minutes":30,"machine":"box","cwd":"/code/app","readonly":true,"multi_issue_report":true}]}`)
	if _, err := s.toolTaskPlan(ctx, "conv1", raw); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "investigation worker linked", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	worker := todo.Agents[0]

	_ = reportFindings(t, s, todo, findings)
	if makeStale {
		s.supervisedWorking(ctx, todoNow(s, todo.ID))
		if got := todoNow(s, todo.ID).Supervision.Investigation; got == nil || !got.Stale {
			t.Fatalf("expected investigation findings to be stale, got %+v", got)
		}
	}

	// Put the worker idle and place the task in pending_review past decisionSettle (>10m) with no owner card.
	f.setSessions(worker.MachineID, proto.Session{
		SessionID: worker.SessionID,
		MachineID: worker.MachineID,
		Cwd:       "/code/app",
		Agent:     "claude",
		Status:    proto.StatusIdle,
		State:     proto.StateUnread,
		UpdatedAt: time.Now(),
	})
	// First enter pending_review, then age PendingSince past decisionSettle (>10m) in a second write
	// because pendingSince() stamps now on the transition into pending_review.
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.State = reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	agePendingReview(t, s, todo.ID)
	cur := todoNow(s, todo.ID)
	return s, f, cur, cur.Supervision.Investigation
}

func TestTaskScopeInvestigationDeadlockBreakAndEstimateDueGuard(t *testing.T) {
	ctx := context.Background()
	p0Finding := investigationFinding{
		ID:      "sec-plain-token",
		Summary: "Plaintext token in helper script",
		Next:    "Remove plaintext token from helper script and rotate secret",
		Source:  "audit#sec-1",
	}
	secondaryFinding := investigationFinding{
		ID:      "audit-missing-check",
		Summary: "Missing lint guard for secret patterns",
		Next:    "Add pre-commit secret pattern check",
		Source:  "audit#sec-2",
	}

	t.Run("stale_p0_deadlock_done_when_refresh_estimate_refused_and_done_evidence_closure", func(t *testing.T) {
		s, _, todo, report := syntheticInvestigationDeadlockTask(t, nil, true, []investigationFinding{p0Finding})
		briefBefore, ok := s.briefOfTodo(todo.ID)
		if !ok || briefBefore.EstimateDueAt.IsZero() {
			t.Fatalf("expected automatic estimate on planned investigation task, got ok=%v brief=%+v", ok, briefBefore)
		}
		logBefore := briefLogLen(s, todo.ID)
		pendingBefore := *todo.Supervision.PendingSince

		// 1. Reproduce 3-way deadlock preconditions:
		// (i) Direct accepted closure is refused while stale P0 finding is undisposed.
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"checks":  completeReviewChecks(todo),
			"note":    "Attempt to close without resolving P0 finding",
		}); err == nil {
			t.Fatal("undisposed stale P0 finding did not block accepted closure")
		}
		// (ii) Recording done_evidence fails because p0Finding.Next is not yet in done_when.
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID:   p0Finding.ID,
			Done: "Removed plaintext token and rotated secret.",
		}); err == nil || !strings.Contains(err.Error(), "task_scope") {
			t.Fatalf("expected done_evidence to require task_scope done_when alignment, got: %v", err)
		}
		// (iii) Empty or blank dispositions CANNOT clear stale status on a non-empty stale report.
		if _, err := confirmTestFindings(s, todo.ID, report.Version); err == nil {
			t.Fatal("empty dispositions cleared stale investigation findings")
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: p0Finding.ID}); err == nil {
			t.Fatal("blank disposition cleared stale P0 finding")
		}
		if got := todoNow(s, todo.ID).Supervision.Investigation; !got.Stale || got.Confirmed != 0 {
			t.Fatalf("refused stale reviews mutated investigation state: %+v", got)
		}

		// 2. #12648 RED LINE: piggybacking expect_minutes / estimate_due or any other forbidden field is HARD-REFUSED.
		for _, tc := range []struct {
			name string
			args map[string]any
			want string
		}{
			{
				name: "piggyback_expect_minutes_positive",
				args: map[string]any{
					"todo_id":        todo.ID,
					"change":         "Add P0 remediation criterion and extend estimate",
					"why":            "Need more time and align done_when",
					"done_when":      []string{"Audit report delivered", p0Finding.Next},
					"expect_minutes": 120,
				},
				want: "estimate_due",
			},
			{
				name: "piggyback_expect_minutes_zero",
				args: map[string]any{
					"todo_id":        todo.ID,
					"change":         "Add P0 remediation criterion with explicit expect_minutes",
					"why":            "Align done_when",
					"done_when":      []string{"Audit report delivered", p0Finding.Next},
					"expect_minutes": 0,
				},
				want: "estimate_due",
			},
			{
				name: "piggyback_estimate_due_field",
				args: map[string]any{
					"todo_id":      todo.ID,
					"change":       "Add P0 remediation criterion and push estimate_due",
					"why":          "Align done_when",
					"done_when":    []string{"Audit report delivered", p0Finding.Next},
					"estimate_due": time.Now().Add(4 * time.Hour).UTC().Format(time.RFC3339),
				},
				want: "estimate_due",
			},
			{
				name: "piggyback_case_variant_expect_minutes_zero",
				args: map[string]any{
					"todo_id":        todo.ID,
					"change":         "Add P0 remediation criterion with mixed-case expect_minutes",
					"why":            "Align done_when",
					"done_when":      []string{"Audit report delivered", p0Finding.Next},
					"Expect_Minutes": 0,
				},
				want: "estimate_due",
			},
			{
				name: "piggyback_case_variant_expect_minutes_null",
				args: map[string]any{
					"todo_id":        todo.ID,
					"change":         "Add P0 remediation criterion with uppercase null expect_minutes",
					"why":            "Align done_when",
					"done_when":      []string{"Audit report delivered", p0Finding.Next},
					"EXPECT_MINUTES": nil,
				},
				want: "estimate_due",
			},
			{
				name: "piggyback_case_variant_estimate_due_field",
				args: map[string]any{
					"todo_id":      todo.ID,
					"change":       "Add P0 remediation criterion with mixed-case estimate_due",
					"why":          "Align done_when",
					"done_when":    []string{"Audit report delivered", p0Finding.Next},
					"Estimate_Due": time.Now().Add(4 * time.Hour).UTC().Format(time.RFC3339),
				},
				want: "estimate_due",
			},
			{
				name: "estimate_only_no_done_when",
				args: scopeArgs(todo.ID),
				want: "estimate_due",
			},
			{
				name: "piggyback_work_mode",
				args: map[string]any{
					"todo_id":   todo.ID,
					"change":    "Add P0 criterion and change work_mode",
					"why":       "Align done_when",
					"done_when": []string{"Audit report delivered", p0Finding.Next},
					"work_mode": "execute",
				},
				want: "only done_when",
			},
			{
				name: "piggyback_completion_mode",
				args: map[string]any{
					"todo_id":         todo.ID,
					"change":          "Add P0 criterion and change completion_mode",
					"why":             "Align done_when",
					"done_when":       []string{"Audit report delivered", p0Finding.Next},
					"completion_mode": "ready",
				},
				want: "only done_when",
			},
			{
				name: "no_done_when_prose_only",
				args: map[string]any{
					"todo_id": todo.ID,
					"change":  "Prose update without done_when",
					"why":     "Try to snooze review",
				},
				want: "only done_when",
			},
			{
				name: "unchanged_done_when_noop",
				args: map[string]any{
					"todo_id":   todo.ID,
					"change":    "Repeat existing criterion",
					"why":       "No actual criteria change",
					"done_when": []string{"Audit report delivered"},
				},
				want: "unchanged",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				res, err := runJSON(t, s, "conv1", "task_scope", tc.args)
				if err == nil {
					t.Fatalf("expected hard refusal, got success: %s", res)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("refusal %q missing %q", err.Error(), tc.want)
				}
				if got := briefLogLen(s, todo.ID); got != logBefore {
					t.Fatalf("brief was mutated despite refusal: %d -> %d", logBefore, got)
				}
				briefNow, _ := s.briefOfTodo(todo.ID)
				if briefNow.ExpectNow != briefBefore.ExpectNow || !briefNow.EstimateDueAt.Equal(briefBefore.EstimateDueAt) {
					t.Fatalf("estimate mutated despite refusal: before=(%d,%v) after=(%d,%v)",
						briefBefore.ExpectNow, briefBefore.EstimateDueAt, briefNow.ExpectNow, briefNow.EstimateDueAt)
				}
			})
		}

		// 3. Narrow deadlock break: task_scope updating ONLY done_when succeeds and preserves estimate_due & PendingSince.
		res, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
			"todo_id":   todo.ID,
			"change":    "Add P0 secret remediation criterion from investigation finding",
			"why":       "Align done_when so finding done_evidence can be verified and recorded",
			"done_when": []string{"Audit report delivered", p0Finding.Next},
		})
		if err != nil {
			t.Fatalf("done_when-only task_scope on stale investigation failed: %v", err)
		}
		if !strings.Contains(res, "estimate_due preserved") {
			t.Fatalf("expected reply to confirm estimate_due preserved, got: %s", res)
		}
		briefAfter, _ := s.briefOfTodo(todo.ID)
		if briefAfter.ExpectNow != briefBefore.ExpectNow ||
			!briefAfter.EstimateClockAt.Equal(briefBefore.EstimateClockAt) ||
			!briefAfter.EstimateDueAt.Equal(briefBefore.EstimateDueAt) {
			t.Fatalf("done_when exemption mutated estimate: before=(%d,%v,%v) after=(%d,%v,%v)",
				briefBefore.ExpectNow, briefBefore.EstimateClockAt, briefBefore.EstimateDueAt,
				briefAfter.ExpectNow, briefAfter.EstimateClockAt, briefAfter.EstimateDueAt)
		}
		curAfterScope := todoNow(s, todo.ID)
		if curAfterScope.Supervision.PendingSince == nil || !curAfterScope.Supervision.PendingSince.Equal(pendingBefore) {
			t.Fatalf("PendingSince changed on exemption: before=%v after=%v", pendingBefore, curAfterScope.Supervision.PendingSince)
		}
		if !curAfterScope.Supervision.Investigation.Stale {
			t.Fatal("task_scope must never clear stale investigation findings")
		}

		// 4. Undisposed P0 finding STILL blocks closure even after done_when is updated.
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"checks":  completeReviewChecks(curAfterScope),
			"note":    "Attempt closure before recording finding disposition",
		}); err == nil {
			t.Fatal("undisposed P0 finding allowed closure after task_scope")
		}

		// 5. Explicit per-finding done_evidence disposition unlocks compliant closure.
		const evidence = "Verified token removed in commit abc123 and secret rotated in vault."
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict":         reviewFindings,
			"findings_review": findingReview{Version: report.Version, Dispositions: []findingDisposition{{ID: p0Finding.ID, Done: evidence}}},
			"checks":          []ReviewCheck{{Criterion: p0Finding.Next, Met: true, Evidence: evidence}},
		}); err != nil {
			t.Fatalf("explicit done_evidence disposition failed: %v", err)
		}
		if got := todoNow(s, todo.ID).Supervision.Investigation; got.Stale || got.Confirmed != report.Version {
			t.Fatalf("explicit disposition did not confirm findings: %+v", got)
		}
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"checks":  completeReviewChecks(todoNow(s, todo.ID)),
			"note":    "Audit and P0 remediation verified.",
		}); err != nil {
			t.Fatalf("compliant closure after explicit disposition failed: %v", err)
		}
		if closed := todoNow(s, todo.ID); closed.DoneAt == nil || closed.Supervision.State != reviewAccepted {
			t.Fatalf("task did not close cleanly: done_at=%v state=%q", closed.DoneAt, closed.Supervision.State)
		}
	})

	t.Run("pending_finding_action_met_fresh_report_exemption_and_lock_reengages_once_disposed", func(t *testing.T) {
		s, _, todo, report := syntheticInvestigationDeadlockTask(t, nil, false, []investigationFinding{p0Finding})
		// Fresh report with undisposed finding not yet in done_when: done_when-only task_scope is allowed.
		if _, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
			"todo_id":   todo.ID,
			"change":    "Add finding criterion to done_when",
			"why":       "Align done_when for findingActionMet",
			"done_when": []string{"Audit report delivered", p0Finding.Next},
		}); err != nil {
			t.Fatalf("done_when-only task_scope on fresh undisposed finding failed: %v", err)
		}
		// Dispose finding with done_evidence.
		const evidence = "Verified removal and rotation."
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict":         reviewFindings,
			"findings_review": findingReview{Version: report.Version, Dispositions: []findingDisposition{{ID: p0Finding.ID, Done: evidence}}},
			"checks":          []ReviewCheck{{Criterion: p0Finding.Next, Met: true, Evidence: evidence}},
		}); err != nil {
			t.Fatalf("dispose finding: %v", err)
		}
		// Now all findings are current and disposed: #12648 guard MUST re-engage even for done_when-only task_scope!
		if res, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
			"todo_id":   todo.ID,
			"change":    "Try another scope edit after findings resolved",
			"why":       "Should be blocked by #12648",
			"done_when": []string{"Audit report delivered", p0Finding.Next, "Extra unrelated criterion"},
		}); err == nil || !strings.Contains(err.Error(), "no card to answer") {
			t.Fatalf("expected #12648 guard to re-engage once findings resolved, got res=%q err=%v", res, err)
		}
	})

	t.Run("ordinary_non_investigation_task_still_refused_done_when_only", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "Done.")
		agePendingReview(t, s, todo.ID)
		res, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
			"todo_id":   todo.ID,
			"change":    "Change criteria without review",
			"why":       "Ordinary task must not bypass #12648",
			"done_when": []string{"Different criterion"},
		})
		if err == nil || !strings.Contains(err.Error(), "no card to answer") {
			t.Fatalf("non-investigation task bypassed #12648 with done_when-only: res=%q err=%v", res, err)
		}
	})

	t.Run("stale_p0_closure_via_follow_up_todo_id", func(t *testing.T) {
		s, _, todo, report := syntheticInvestigationDeadlockTask(t, nil, true, []investigationFinding{p0Finding})
		// Bogus follow-up ID is rejected.
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: p0Finding.ID, FollowUp: "todo_nonexistent"}); err == nil {
			t.Fatal("nonexistent follow_up_todo_id satisfied stale P0 finding")
		}
		// Valid supervised follow-up bound to p0Finding.Next succeeds.
		follow, err := s.newTodo(ctx, "Remediate plaintext token", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, follow.ID, "conv1", []string{p0Finding.Next}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: p0Finding.ID, FollowUp: follow.ID}); err != nil {
			t.Fatalf("valid follow_up_todo_id disposition failed: %v", err)
		}
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"checks":  completeReviewChecks(todoNow(s, todo.ID)),
			"note":    "Audit delivered; P0 tracked in supervised follow-up.",
		}); err != nil {
			t.Fatalf("closure after follow_up_todo_id disposition failed: %v", err)
		}
		if todoNow(s, todo.ID).DoneAt == nil {
			t.Fatal("parent task did not close")
		}
	})

	t.Run("stale_p0_closure_via_owner_drop_decision_id", func(t *testing.T) {
		pts := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
		s, _, todo, report := syntheticInvestigationDeadlockTask(t, pts, true, []investigationFinding{p0Finding})
		dropStore := &memOwnerDropStore{profileTaskStore: pts}
		s.setStore(func() Store { return dropStore })
		// Forged/unauthenticated decision ID cannot drop P0 finding.
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: p0Finding.ID, Drop: "dec_forged"}); err == nil {
			t.Fatal("forged owner_drop_decision_id dropped stale P0 finding")
		}
		// Record explicit owner-authenticated drop decision.
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/decisions",
			strings.NewReader(`{"question":"Drop investigation finding `+p0Finding.ID+`?","choice":"Drop","reason":"Legacy sandbox fixture retired and revoked."}`))
		req.Header.Set(RoleHeader, roleFull)
		req.Header.Set(assistantwire.PersonHeader, "1")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		var out struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Decision.ID == "" {
			t.Fatalf("owner drop decision failed: %d %s", rec.Code, rec.Body.String())
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: p0Finding.ID, Drop: out.Decision.ID}); err != nil {
			t.Fatalf("authenticated owner_drop_decision_id failed: %v", err)
		}
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"checks":  completeReviewChecks(todoNow(s, todo.ID)),
			"note":    "Closed with owner-approved finding drop.",
		}); err != nil {
			t.Fatalf("closure after owner_drop_decision_id failed: %v", err)
		}
		if todoNow(s, todo.ID).DoneAt == nil {
			t.Fatal("task did not close after owner drop decision")
		}
	})

	t.Run("stale_p0_closure_via_rework_fresh_verification", func(t *testing.T) {
		s, _, todo, report := syntheticInvestigationDeadlockTask(t, nil, true, []investigationFinding{p0Finding})
		// Rework is allowed while findings are stale, prompting fresh worker verification.
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewRework,
			"note":    "Re-verify helper script after token removal and report fresh findings.",
		}); err != nil {
			t.Fatalf("rework on stale investigation failed: %v", err)
		}
		// Worker re-reports after rework: stale clears and version increments, while P0 finding stays tracked.
		fresh := reportFindings(t, s, todoNow(s, todo.ID), []investigationFinding{p0Finding})
		if fresh.Stale || fresh.Version <= report.Version || len(fresh.Items) != 1 {
			t.Fatalf("rework fresh report did not clear stale cleanly: %+v", fresh)
		}
		// Undisposed P0 STILL blocks closure even after fresh report.
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"checks":  completeReviewChecks(todoNow(s, todo.ID)),
		}); err == nil {
			t.Fatal("undisposed P0 allowed closure after rework fresh report")
		}
		// Refresh done_when and dispose with done_evidence -> closes cleanly.
		if _, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
			"todo_id":   todo.ID,
			"change":    "Track P0 remediation criterion",
			"why":       "Verify remediation after rework",
			"done_when": []string{"Audit report delivered", p0Finding.Next},
		}); err != nil {
			t.Fatalf("task_scope after rework failed: %v", err)
		}
		const evidence = "Rework verified clean script and rotated token."
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict":         reviewFindings,
			"findings_review": findingReview{Version: fresh.Version, Dispositions: []findingDisposition{{ID: p0Finding.ID, Done: evidence}}},
			"checks":          []ReviewCheck{{Criterion: p0Finding.Next, Met: true, Evidence: evidence}},
		}); err != nil {
			t.Fatalf("dispose after rework failed: %v", err)
		}
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"checks":  completeReviewChecks(todoNow(s, todo.ID)),
			"note":    "Rework verified and closed.",
		}); err != nil {
			t.Fatalf("closure after rework verification failed: %v", err)
		}
	})

	t.Run("stale_multi_finding_partial_disposition_cannot_clear_stale", func(t *testing.T) {
		s, _, todo, report := syntheticInvestigationDeadlockTask(t, nil, true, []investigationFinding{secondaryFinding, p0Finding})
		follow, err := s.newTodo(ctx, "Add secret lint guard", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, follow.ID, "conv1", []string{secondaryFinding.Next}, 0); err != nil {
			t.Fatal(err)
		}
		// Disposing only the secondary finding while omitting P0 MUST fail and preserve Stale=true.
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: secondaryFinding.ID, FollowUp: follow.ID,
		}); err == nil || !strings.Contains(err.Error(), p0Finding.ID) {
			t.Fatalf("partial stale disposition should refuse missing P0 finding, got: %v", err)
		}
		if got := todoNow(s, todo.ID).Supervision.Investigation; !got.Stale || got.Confirmed != 0 {
			t.Fatalf("partial stale disposition mutated investigation: %+v", got)
		}
		// Refresh done_when for P0, then dispose BOTH findings explicitly -> clears stale and closes!
		if _, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
			"todo_id":   todo.ID,
			"change":    "Add P0 criterion",
			"why":       "Align done_when for P0 finding",
			"done_when": []string{"Audit report delivered", p0Finding.Next},
		}); err != nil {
			t.Fatalf("done_when refresh failed: %v", err)
		}
		const evidence = "Removed plaintext token and rotated secret."
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewFindings,
			"findings_review": findingReview{
				Version: report.Version,
				Dispositions: []findingDisposition{
					{ID: secondaryFinding.ID, FollowUp: follow.ID},
					{ID: p0Finding.ID, Done: evidence},
				},
			},
			"checks": []ReviewCheck{{Criterion: p0Finding.Next, Met: true, Evidence: evidence}},
		}); err != nil {
			t.Fatalf("complete stale multi-finding disposition failed: %v", err)
		}
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"checks":  completeReviewChecks(todoNow(s, todo.ID)),
			"note":    "Both findings explicitly disposed.",
		}); err != nil {
			t.Fatalf("closure after full multi-finding disposition failed: %v", err)
		}
	})

	t.Run("legacy_nil_pending_since_cannot_bypass_12648_in_two_steps", func(t *testing.T) {
		s, _, todo, _ := syntheticInvestigationDeadlockTask(t, nil, true, []investigationFinding{p0Finding})
		briefBefore, ok := s.briefOfTodo(todo.ID)
		if !ok || briefBefore.EstimateDueAt.IsZero() {
			t.Fatalf("expected automatic estimate on planned investigation task, got ok=%v brief=%+v", ok, briefBefore)
		}
		// Simulate a legacy pending_review ledger whose PendingSince is nil and whose settle clock
		// falls back to an aged UpdatedAt past decisionSettle (>10m).
		aged := time.Now().Add(-(decisionSettle + 2*time.Minute)).UTC().Truncate(time.Second)
		s.todos.mu.Lock()
		s.todos.todos[todo.ID].Supervision.PendingSince = nil
		s.todos.todos[todo.ID].Supervision.UpdatedAt = aged
		s.todos.mu.Unlock()

		// Step 1: done_when-only refresh via findingsExempt succeeds and anchors PendingSince to aged UpdatedAt.
		if _, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
			"todo_id":   todo.ID,
			"change":    "Add P0 secret remediation criterion",
			"why":       "Break stale investigation deadlock",
			"done_when": []string{"Audit report delivered", p0Finding.Next},
		}); err != nil {
			t.Fatalf("step 1 done_when refresh on legacy nil PendingSince failed: %v", err)
		}
		afterStep1 := todoNow(s, todo.ID).Supervision
		if afterStep1.PendingSince == nil || !afterStep1.PendingSince.Equal(aged) {
			t.Fatalf("PendingSince was not anchored to prior aged UpdatedAt: got=%v want=%v", afterStep1.PendingSince, aged)
		}
		briefAfterStep1, _ := s.briefOfTodo(todo.ID)
		if briefAfterStep1.ExpectNow != briefBefore.ExpectNow || !briefAfterStep1.EstimateDueAt.Equal(briefBefore.EstimateDueAt) {
			t.Fatalf("step 1 mutated estimate: before=(%d,%v) after=(%d,%v)",
				briefBefore.ExpectNow, briefBefore.EstimateDueAt, briefAfterStep1.ExpectNow, briefAfterStep1.EstimateDueAt)
		}
		logAfterStep1 := briefLogLen(s, todo.ID)

		// Step 2 (immediate): pushing expect_minutes=600 MUST still be hard-refused by #12648.
		for _, tc := range []struct {
			name string
			args map[string]any
		}{
			{
				name: "estimate_only_push",
				args: map[string]any{
					"todo_id":        todo.ID,
					"change":         "Extend estimate right after done_when refresh",
					"why":            "Attempt two-step #12648 bypass",
					"expect_minutes": 600,
				},
			},
			{
				name: "done_when_plus_estimate_push",
				args: map[string]any{
					"todo_id":        todo.ID,
					"change":         "Modify done_when and extend estimate",
					"why":            "Attempt two-step #12648 bypass",
					"done_when":      []string{"Audit report delivered", p0Finding.Next, "Extra check"},
					"expect_minutes": 600,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if res, err := runJSON(t, s, "conv1", "task_scope", tc.args); err == nil || !strings.Contains(err.Error(), "estimate_due") {
					t.Fatalf("step 2 bypassed #12648: res=%q err=%v", res, err)
				}
				if got := briefLogLen(s, todo.ID); got != logAfterStep1 {
					t.Fatalf("step 2 mutated brief despite refusal: %d -> %d", logAfterStep1, got)
				}
				briefNow, _ := s.briefOfTodo(todo.ID)
				if briefNow.ExpectNow != briefBefore.ExpectNow || !briefNow.EstimateDueAt.Equal(briefBefore.EstimateDueAt) {
					t.Fatalf("step 2 mutated estimate despite refusal: before=(%d,%v) after=(%d,%v)",
						briefBefore.ExpectNow, briefBefore.EstimateDueAt, briefNow.ExpectNow, briefNow.EstimateDueAt)
				}
			})
		}
	})

	t.Run("stale_multi_finding_rejects_multiple_wait_targets_without_clearing_stale", func(t *testing.T) {
		s, _, todo, report := syntheticInvestigationDeadlockTask(t, nil, true, []investigationFinding{secondaryFinding, p0Finding})
		if _, err := confirmTestFindings(s, todo.ID, report.Version,
			findingDisposition{ID: secondaryFinding.ID, WaitTarget: "Upstream release sign-off"},
			findingDisposition{ID: p0Finding.ID, WaitTarget: "Security team secret rotation"},
		); err == nil || !strings.Contains(err.Error(), "at most one investigation finding may use wait_target") {
			t.Fatalf("expected multi-wait_target refusal, got: %v", err)
		}
		got := todoNow(s, todo.ID).Supervision.Investigation
		if !got.Stale || got.Confirmed != 0 {
			t.Fatalf("multi-wait_target refusal mutated investigation state: %+v", got)
		}
	})
}

func seedModelLedBacklog(s *Service, origin, blockedByID string) {
	now := time.Now().UTC()
	add := func(id, title, todoOrigin, prio string, offset time.Duration, mutate func(*Todo)) {
		td := &Todo{
			ID:        id,
			Title:     title,
			Origin:    todoOrigin,
			Priority:  prio,
			CreatedAt: now.Add(offset),
			UpdatedAt: now.Add(offset),
		}
		if mutate != nil {
			mutate(td)
		}
		s.todos.mu.Lock()
		s.todos.todos[id] = td
		s.todos.mu.Unlock()
	}
	add("todo_ready_norm", "Backfill telemetry checks", origin, "", -40*time.Minute, nil)
	add("todo_ready_high", "Fix flaky smoke test", origin, "high", -10*time.Minute, nil)
	if blockedByID != "" {
		add("todo_dep_blocked", "Depends on waiting task", origin, "high", -50*time.Minute, func(td *Todo) {
			td.After = []string{blockedByID}
		})
	}
	add("todo_other_dir", "Unrelated direction item", "lead-other", "high", -60*time.Minute, nil)
}

func validNeedsUserReviewArgs(todoID, reason string, canWait bool) map[string]any {
	return map[string]any{
		"todo_id":         todoID,
		"verdict":         reviewNeedsUser,
		"why_owner":       "priority",
		"reason":          reason,
		"recommend":       "Proceed with option A",
		"cost_of_waiting": "Delays next release window",
		"can_wait":        canWait,
		"options": []map[string]string{
			{"label": "Proceed with option A", "leads_to": "Ships fix in current milestone"},
			{"label": "Defer to next cycle", "leads_to": "Keeps current behavior unchanged"},
		},
	}
}

func TestBacklogHintModelLedParkedAndNeedsUser(t *testing.T) {
	ctx := context.Background()

	t.Run("parked_triggers_backlog_hint_when_below_cap", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
		seedModelLedBacklog(s, "conv1", todo.ID)
		startsBefore := len(f.started())

		res, err := reviewErr(s, todo.ID, waitingPark())
		if err != nil {
			t.Fatalf("park failed: %v", err)
		}
		for _, want := range []string{
			"Open unstarted backlog in this direction (2 ready, active agents 0 (unlimited)):",
			"todo_ready_high",
			"todo_ready_norm",
			"This task is now waiting (parked)",
		} {
			if !strings.Contains(res, want) {
				t.Fatalf("parked backlog hint missing %q:\n%s", want, res)
			}
		}
		for _, banned := range []string{"todo_dep_blocked", "todo_other_dir"} {
			if strings.Contains(res, banned) {
				t.Fatalf("parked backlog hint leaked excluded todo %q:\n%s", banned, res)
			}
		}
		if strings.Index(res, "todo_ready_high") > strings.Index(res, "todo_ready_norm") {
			t.Fatalf("high-priority ready item must sort first:\n%s", res)
		}
		if len(f.started()) != startsBefore {
			t.Fatalf("backlog hint must not auto-dispatch agents, got %d new starts", len(f.started())-startsBefore)
		}
	})

	t.Run("needs_user_triggers_backlog_hint_when_below_cap", func(t *testing.T) {
		for _, canWait := range []bool{false, true} {
			name := "immediate"
			if canWait {
				name = "can_wait_held"
			}
			t.Run(name, func(t *testing.T) {
				s, f, todo := newSupervisedService(t)
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
				seedModelLedBacklog(s, "conv1", todo.ID)
				startsBefore := len(f.started())

				res, err := reviewErr(s, todo.ID, validNeedsUserReviewArgs(todo.ID, "Choose rollout scope", canWait))
				if err != nil {
					t.Fatalf("needs_user failed: %v", err)
				}
				for _, want := range []string{
					"Open unstarted backlog in this direction (2 ready, active agents 0 (unlimited)):",
					"todo_ready_high",
					"todo_ready_norm",
					"This task is now waiting (needs_user)",
				} {
					if !strings.Contains(res, want) {
						t.Fatalf("needs_user backlog hint missing %q:\n%s", want, res)
					}
				}
				if strings.Contains(res, "todo_dep_blocked") || strings.Contains(res, "todo_other_dir") {
					t.Fatalf("needs_user backlog hint leaked excluded todos:\n%s", res)
				}
				if len(f.started()) != startsBefore {
					t.Fatalf("backlog hint must not auto-dispatch agents, got %d new starts", len(f.started())-startsBefore)
				}
			})
		}
	})

	t.Run("respects_active_at_or_above_cap_no_hint_until_headroom_opens", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		capOne := 1
		setSettings(t, s, func(v *Settings) {
			v.OrchestrationPolicy = orchestrationModelLed
		})
		s.admission.mu.Lock()
		s.admission.cached = &AdmissionSettings{DirectionCap: &capOne}
		s.admission.at = time.Now()
		s.admission.mu.Unlock()
		seedModelLedBacklog(s, "conv1", todo.ID)

		// Seed another active working task in the same direction so active == 1 == capLimit.
		now := time.Now().UTC()
		s.todos.mu.Lock()
		s.todos.todos["todo_other_active"] = &Todo{
			ID:        "todo_other_active",
			Title:     "Active sibling task",
			Origin:    "conv1",
			CreatedAt: now.Add(-5 * time.Minute),
			UpdatedAt: now.Add(-5 * time.Minute),
			Agents:    []TodoAgent{{MachineID: "box", SessionID: "sess-active-1"}},
			Supervision: &Supervision{
				Supervisor: "conv1",
				DoneWhen:   []string{"Sibling done"},
			},
		}
		s.todos.mu.Unlock()
		admissionFleet(s, "box", fleetRow{id: "sess-active-1", working: true})
		if got := s.directionInFlight(ctx, "conv1"); got != 1 {
			t.Fatalf("expected active=1, got %d", got)
		}

		// Park while active == capLimit (1/1): MUST suppress hint.
		resPark, err := reviewErr(s, todo.ID, waitingPark())
		if err != nil {
			t.Fatalf("park at full cap failed: %v", err)
		}
		if strings.Contains(resPark, "Open unstarted backlog") {
			t.Fatalf("parked hint fired despite active >= capLimit:\n%s", resPark)
		}

		// Transition to needs_user while still at full cap (1/1): MUST also suppress hint.
		resNeeds, err := reviewErr(s, todo.ID, validNeedsUserReviewArgs(todo.ID, "Confirm rollout order", false))
		if err != nil {
			t.Fatalf("needs_user at full cap failed: %v", err)
		}
		if strings.Contains(resNeeds, "Open unstarted backlog") {
			t.Fatalf("needs_user hint fired despite active >= capLimit:\n%s", resNeeds)
		}

		// Once the sibling stops working (active drops to 0 < 1), a subsequent park triggers the hint cleanly
		// (verifying suppressed calls did not burn the dedup window).
		admissionFleet(s, "box", fleetRow{id: "sess-active-1", working: false})
		resOpen, err := reviewErr(s, todo.ID, waitingPark())
		if err != nil {
			t.Fatalf("park after headroom opened failed: %v", err)
		}
		if !strings.Contains(resOpen, "Open unstarted backlog in this direction (2 ready, active agents 0/1):") {
			t.Fatalf("expected backlog hint once active < capLimit:\n%s", resOpen)
		}
	})

	t.Run("unlimited_cap_emits_wait_hint_with_active_sibling", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
		seedModelLedBacklog(s, "conv1", todo.ID)
		now := time.Now().UTC()
		s.todos.mu.Lock()
		s.todos.todos["todo_other_active"] = &Todo{
			ID:        "todo_other_active",
			Title:     "Active sibling task",
			Origin:    "conv1",
			CreatedAt: now.Add(-5 * time.Minute),
			UpdatedAt: now.Add(-5 * time.Minute),
			Agents:    []TodoAgent{{MachineID: "box", SessionID: "sess-active-1"}},
			Supervision: &Supervision{
				Supervisor: "conv1",
				DoneWhen:   []string{"Sibling done"},
			},
		}
		s.todos.mu.Unlock()
		admissionFleet(s, "box", fleetRow{id: "sess-active-1", working: true})
		if got := s.directionInFlight(ctx, "conv1"); got != 1 {
			t.Fatalf("expected one active sibling, got %d", got)
		}

		res, err := reviewErr(s, todo.ID, waitingPark())
		if err != nil {
			t.Fatalf("park with unlimited direction cap failed: %v", err)
		}
		if !strings.Contains(res, "Open unstarted backlog in this direction (2 ready, active agents 1 (unlimited)):") {
			t.Fatalf("unlimited direction cap must retain the wait hint with active work:\n%s", res)
		}
	})

	t.Run("deduplicates_repeated_transitions_and_allows_after_reset_or_cooldown", func(t *testing.T) {
		s, f, todo1 := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
		seedModelLedBacklog(s, "conv1", "")

		// Add a second supervised task (with an attached worker so it is not an unstarted backlog item)
		// in the same direction to verify per-direction dedup.
		todo2, err := s.newTodo(ctx, "Second supervised task", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, todo2.ID, "conv1", []string{"Second done"}, 30); err != nil {
			t.Fatal(err)
		}
		s.todos.mu.Lock()
		s.todos.todos[todo2.ID].Agents = []TodoAgent{{MachineID: "box", SessionID: "s2"}}
		s.todos.mu.Unlock()
		f.setSessions("box",
			proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle},
			proto.Session{SessionID: "s2", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle},
		)

		var mu sync.Mutex
		now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		s.backlogHintNow = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			mu.Lock()
			now = now.Add(d)
			mu.Unlock()
		}

		// 1. First park on todo1 emits backlog hint.
		res1, err := reviewErr(s, todo1.ID, waitingPark())
		if err != nil {
			t.Fatalf("first park: %v", err)
		}
		if !strings.Contains(res1, "Open unstarted backlog") {
			t.Fatalf("first park did not emit backlog hint:\n%s", res1)
		}

		// 2. Immediate re-park on todo1 is deduplicated (no spam).
		advance(10 * time.Second)
		res2, err := reviewErr(s, todo1.ID, waitingPark())
		if err != nil {
			t.Fatalf("re-park: %v", err)
		}
		if strings.Contains(res2, "Open unstarted backlog") {
			t.Fatalf("repeated park on same task spammed backlog hint:\n%s", res2)
		}

		// 3. Immediate switch of todo1 to needs_user with unchanged backlog is also deduplicated.
		advance(10 * time.Second)
		res3, err := reviewErr(s, todo1.ID, validNeedsUserReviewArgs(todo1.ID, "Decide fallback", false))
		if err != nil {
			t.Fatalf("needs_user after park: %v", err)
		}
		if strings.Contains(res3, "Open unstarted backlog") {
			t.Fatalf("rapid park->needs_user on same task with unchanged backlog spammed hint:\n%s", res3)
		}

		// 4. Parking sibling todo2 seconds later with identical backlog and identical active count is deduplicated per direction.
		advance(10 * time.Second)
		res4, err := reviewErr(s, todo2.ID, waitingPark())
		if err != nil {
			t.Fatalf("sibling park: %v", err)
		}
		if strings.Contains(res4, "Open unstarted backlog") {
			t.Fatalf("rapid sibling park with identical backlog spammed per-direction hint:\n%s", res4)
		}

		// 5. Adding a brand-new ready backlog item changes the digest, so a new wait transition surfaces it immediately.
		advance(10 * time.Second)
		s.todos.mu.Lock()
		s.todos.todos["todo_ready_fresh"] = &Todo{
			ID:        "todo_ready_fresh",
			Title:     "Newly unblocked cleanup",
			Origin:    "conv1",
			Priority:  "high",
			CreatedAt: now,
			UpdatedAt: now,
		}
		s.todos.mu.Unlock()
		res5, err := reviewErr(s, todo2.ID, validNeedsUserReviewArgs(todo2.ID, "Confirm fresh direction step", false))
		if err != nil {
			t.Fatalf("needs_user after new backlog item: %v", err)
		}
		if !strings.Contains(res5, "todo_ready_fresh") {
			t.Fatalf("expected changed ready backlog digest to re-emit hint:\n%s", res5)
		}

		// 6. Rework clears per-task dedup stamp; once direction cooldown elapses, parking todo1 again fires cleanly.
		if _, err := reviewErr(s, todo1.ID, map[string]any{"verdict": reviewRework, "note": "Continue with updated plan"}); err != nil {
			t.Fatalf("rework todo1: %v", err)
		}
		advance(backlogHintDirCooldown + time.Second)
		res6, err := reviewErr(s, todo1.ID, waitingPark())
		if err != nil {
			t.Fatalf("park todo1 after rework: %v", err)
		}
		if !strings.Contains(res6, "Open unstarted backlog") {
			t.Fatalf("expected hint after rework cleared task dedup and dir cooldown elapsed:\n%s", res6)
		}

		// 7. After task cooldown expires, re-parking todo1 fires again.
		advance(backlogHintTaskCooldown + time.Second)
		res7, err := reviewErr(s, todo1.ID, waitingPark())
		if err != nil {
			t.Fatalf("park todo1 after task cooldown: %v", err)
		}
		if !strings.Contains(res7, "Open unstarted backlog") {
			t.Fatalf("expected hint after task cooldown expired:\n%s", res7)
		}
	})

	t.Run("stays_off_when_guided", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		seedModelLedBacklog(s, "conv1", todo.ID)

		resPark, err := reviewErr(s, todo.ID, waitingPark())
		if err != nil {
			t.Fatalf("guided park: %v", err)
		}
		if strings.Contains(resPark, "Open unstarted backlog") {
			t.Fatalf("guided park emitted backlog hint:\n%s", resPark)
		}
		resNeeds, err := reviewErr(s, todo.ID, validNeedsUserReviewArgs(todo.ID, "Guided decision", false))
		if err != nil {
			t.Fatalf("guided needs_user: %v", err)
		}
		if strings.Contains(resNeeds, "Open unstarted backlog") {
			t.Fatalf("guided needs_user emitted backlog hint:\n%s", resNeeds)
		}
	})

	t.Run("cap_one_excludes_just_waiting_task_own_working_agent", func(t *testing.T) {
		for _, verdict := range []string{reviewParked, reviewNeedsUser} {
			t.Run(verdict, func(t *testing.T) {
				s, _, todo := newSupervisedService(t)
				capOne := 1
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
				s.admission.mu.Lock()
				s.admission.cached = &AdmissionSettings{DirectionCap: &capOne}
				s.admission.at = time.Now()
				s.admission.mu.Unlock()
				seedModelLedBacklog(s, "conv1", todo.ID)

				// Mark the task's own agent as working: true so directionInFlight starts at 1 == capLimit.
				admissionFleet(s, "box", fleetRow{id: todo.Agents[0].SessionID, working: true})
				if got := s.directionInFlight(ctx, "conv1"); got != 1 {
					t.Fatalf("expected active=1 before %s, got %d", verdict, got)
				}

				args := waitingPark()
				if verdict == reviewNeedsUser {
					args = validNeedsUserReviewArgs(todo.ID, "Confirm deployment choice", false)
				}
				res, err := reviewErr(s, todo.ID, args)
				if err != nil {
					t.Fatalf("%s failed: %v", verdict, err)
				}
				// directionIdle must already exclude the newly parked / needs_user task before supervisorBacklogHintOnWait runs.
				if got := s.directionInFlight(ctx, "conv1"); got != 0 {
					t.Fatalf("expected active=0 after %s, got %d", verdict, got)
				}
				for _, want := range []string{
					"Open unstarted backlog in this direction (2 ready, active agents 0/1):",
					"This task is now waiting (" + verdict + ")",
					"todo_ready_high",
				} {
					if !strings.Contains(res, want) {
						t.Fatalf("%s with own agent working missing %q:\n%s", verdict, want, res)
					}
				}
			})
		}
	})

	t.Run("agent_send_handoff_triggers_wait_backlog_hint", func(t *testing.T) {
		s, _, origin, _, receiving := handoffTestTodos(t, nil)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
		seedModelLedBacklog(s, "conv1", origin.ID)

		args, _ := json.Marshal(map[string]any{
			"machine":    "box",
			"session_id": "receiver",
			"text":       "Please run the release check.",
			"handoff": map[string]string{
				"todo_id":           origin.ID,
				"receiving_todo_id": receiving.ID,
				"head":              strings.Repeat("b", 40),
				"check":             handoffCheck,
				"until":             "2h",
			},
		})
		res, err := s.runTool(ctx, "server", "conv1", "agent_send", args)
		if err != nil {
			t.Fatalf("agent_send handoff failed: %v", err)
		}
		for _, want := range []string{
			"confirmed for " + origin.ID,
			"Open unstarted backlog in this direction (2 ready, active agents 0 (unlimited)):",
			"todo_ready_high",
			"This task is now waiting (parked)",
		} {
			if !strings.Contains(res, want) {
				t.Fatalf("agent_send handoff reply missing %q:\n%s", want, res)
			}
		}
	})

	t.Run("rework_cap_escalation_to_needs_user_triggers_wait_backlog_hint", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
		seedModelLedBacklog(s, "conv1", todo.ID)

		s.todos.mu.Lock()
		s.todos.todos[todo.ID].Supervision.Round = maxTotalReworkRounds
		s.todos.mu.Unlock()

		args := validNeedsUserReviewArgs(todo.ID, "Hit rework ceiling; choose how to continue", false)
		args["verdict"] = reviewRework
		args["note"] = "Needs owner decision after hitting rework cap"
		res, err := reviewErr(s, todo.ID, args)
		if err != nil {
			t.Fatalf("rework cap escalation to needs_user failed: %v", err)
		}
		if got := todoNow(s, todo.ID).Supervision.State; got != reviewNeedsUser {
			t.Fatalf("expected escalated state %q, got %q", reviewNeedsUser, got)
		}
		for _, want := range []string{
			"overall rework safety cap 10",
			"Open unstarted backlog in this direction (2 ready, active agents 0 (unlimited)):",
			"todo_ready_high",
			"This task is now waiting (needs_user)",
		} {
			if !strings.Contains(res, want) {
				t.Fatalf("rework-cap escalation reply missing %q:\n%s", want, res)
			}
		}
	})

	t.Run("backlog_hint_book_enforces_hard_cap_during_bursts", func(t *testing.T) {
		s, _, _ := newSupervisedService(t)
		now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		s.backlogHintNow = func() time.Time { return now }

		// Keep the entire burst strictly inside both backlogHintDirCooldown (2m) and
		// backlogHintTaskCooldown (10m) so eviction exercises the hard cap rather than TTL expiry.
		const extra = 25
		total := backlogHintMaxEntries + extra
		for i := range total {
			dir := fmt.Sprintf("dir-%03d", i)
			todoID := fmt.Sprintf("todo-%03d", i)
			if !s.allowWaitBacklogHint(dir, todoID, reviewParked, "digest", 0) {
				t.Fatalf("fresh entry %d unexpectedly suppressed", i)
			}
			now = now.Add(100 * time.Millisecond)
		}

		s.backlogHints.mu.Lock()
		taskCount := len(s.backlogHints.byTask)
		dirCount := len(s.backlogHints.byDir)
		_, oldestTaskPresent := s.backlogHints.byTask["dir-000|todo-000"]
		_, oldestDirPresent := s.backlogHints.byDir["dir-000"]
		lastKey := fmt.Sprintf("dir-%03d|todo-%03d", total-1, total-1)
		_, newestTaskPresent := s.backlogHints.byTask[lastKey]
		_, newestDirPresent := s.backlogHints.byDir[fmt.Sprintf("dir-%03d", total-1)]
		s.backlogHints.mu.Unlock()

		if taskCount != backlogHintMaxEntries || dirCount != backlogHintMaxEntries {
			t.Fatalf("backlogHintBook size after unexpired burst: byTask=%d byDir=%d want=%d",
				taskCount, dirCount, backlogHintMaxEntries)
		}
		if oldestTaskPresent || oldestDirPresent {
			t.Fatalf("oldest entries were not evicted during burst: task=%v dir=%v", oldestTaskPresent, oldestDirPresent)
		}
		if !newestTaskPresent || !newestDirPresent {
			t.Fatalf("newest entries missing after burst eviction: task=%v dir=%v", newestTaskPresent, newestDirPresent)
		}
	})
}

func TestMaxReworkRoundsConfigAndEnforcement(t *testing.T) {
	ctx := context.Background()

	t.Run("http_default_validation_persistence_and_read_clamping", func(t *testing.T) {
		st := &memStore{}
		f := newFakeHub().withMachine()
		f.settings = nil
		s := newServiceOn(t, f, st)

		// Default is 2 when unset.
		w, view := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", "assistant", "full", "")
		if w.Code != http.StatusOK || view.MaxReworkRounds != maxReworkRounds {
			t.Fatalf("default view: status=%d max_rework_rounds=%d want %d", w.Code, view.MaxReworkRounds, maxReworkRounds)
		}

		// Invalid values (including case-variant keys) are rejected with 400 and leave saved settings untouched.
		before, _ := s.savedSettings(ctx)
		for _, bad := range []string{`0`, `-1`, `11`, `999`, `null`, `"4"`, `2.5`, `true`, `{}`} {
			w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "assistant", "full",
				`{"max_rework_rounds":`+bad+`,"notes":"must not save"}`)
			if got, _ := s.savedSettings(ctx); w.Code != http.StatusBadRequest || !reflect.DeepEqual(got, before) {
				t.Fatalf("invalid max_rework_rounds=%s: status=%d saved=%+v", bad, w.Code, got)
			}
		}
		for _, rawBody := range []string{
			`{"Max_Rework_Rounds":null,"notes":"must not save"}`,
			`{"MAX_REWORK_ROUNDS":null,"notes":"must not save"}`,
			`{"Max_Rework_Rounds":0,"notes":"must not save"}`,
		} {
			w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "assistant", "full", rawBody)
			if got, _ := s.savedSettings(ctx); w.Code != http.StatusBadRequest || !reflect.DeepEqual(got, before) {
				t.Fatalf("case-variant invalid body %s: status=%d saved=%+v", rawBody, w.Code, got)
			}
		}

		// Explicit target and role checks apply.
		for _, tc := range []struct {
			path, target, role string
			status             int
		}{
			{"/api/v1/assistant", "", "full", http.StatusBadRequest},
			{"/api/v1/assistant", "m-other", "full", http.StatusForbidden},
			{"/api/v1/assistant", "assistant", "answer", http.StatusForbidden},
			{"/api/v1/assistant", "assistant", "extension", http.StatusForbidden},
		} {
			w, _ := permissionSettingsRequest(t, s, "PUT", tc.path, tc.target, tc.role, `{"max_rework_rounds":4}`)
			if got, _ := s.savedSettings(ctx); w.Code != tc.status || !reflect.DeepEqual(got, before) {
				t.Fatalf("scope %+v: status=%d saved=%+v", tc, w.Code, got)
			}
		}

		// Valid values within [1, maxTotalReworkRounds] persist across reload.
		for _, want := range []int{1, 4, 5, maxTotalReworkRounds, maxReworkRounds} {
			body, _ := json.Marshal(map[string]any{"max_rework_rounds": want})
			w, view := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "assistant", "full", string(body))
			if w.Code != http.StatusOK || view.MaxReworkRounds != want {
				t.Fatalf("save %d: status=%d got=%d", want, w.Code, view.MaxReworkRounds)
			}
			s = newServiceOn(t, f, st)
			if got := s.view(ctx, false).MaxReworkRounds; got != want {
				t.Fatalf("reload %d: got=%d", want, got)
			}
		}

		// Direct out-of-range stored values fail-safe: <=0 defaults to 2; >maxTotalReworkRounds clamps to maxTotalReworkRounds.
		tooHigh := 999
		setSettings(t, s, func(v *Settings) { v.MaxReworkRounds = &tooHigh })
		if got := s.maxReworkRounds(ctx); got != maxTotalReworkRounds {
			t.Fatalf("stored 999 did not clamp to %d: got %d", maxTotalReworkRounds, got)
		}
		if got := s.view(ctx, false).MaxReworkRounds; got != maxTotalReworkRounds {
			t.Fatalf("view did not clamp 999 to %d: got %d", maxTotalReworkRounds, got)
		}
		zero := 0
		setSettings(t, s, func(v *Settings) { v.MaxReworkRounds = &zero })
		if got := s.maxReworkRounds(ctx); got != maxReworkRounds {
			t.Fatalf("stored 0 did not default to %d: got %d", maxReworkRounds, got)
		}
		neg := -5
		setSettings(t, s, func(v *Settings) { v.MaxReworkRounds = &neg })
		if got := s.maxReworkRounds(ctx); got != maxReworkRounds {
			t.Fatalf("stored -5 did not default to %d: got %d", maxReworkRounds, got)
		}
	})

	t.Run("persona_settings_mcp_requires_owner_confirmation", func(t *testing.T) {
		if reversibleSettingAutoApproved(maxReworkRoundsKey) {
			t.Fatal("assistant.max_rework_rounds must not be auto-approved")
		}
		if got := settingTitles[maxReworkRoundsKey]; got != "title_max_rework_rounds" {
			t.Fatalf("settingTitles[%q] = %q, want title_max_rework_rounds", maxReworkRoundsKey, got)
		}
		yes := true
		f := newFakeHub().withMachine()
		f.hello.Assistant.AutoApproveReversibleSettings = true
		s := newTestService(t, f)
		toolCall := func(args string) proto.ToolResult {
			return s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "c1", Arguments: json.RawMessage(args)})
		}
		listed := toolCall(`{"action":"list","query":"assistant.max_rework_rounds"}`)
		if listed.IsError || !strings.Contains(listed.Content[0].Text, maxReworkRoundsKey) {
			t.Fatalf("persona_settings list missing %s: %+v", maxReworkRoundsKey, listed)
		}
		if r := toolCall(`{"action":"get","key":"assistant.max_rework_rounds"}`); r.IsError || r.Content[0].Text != "2" {
			t.Fatalf("default get = %+v, want 2", r)
		}
		for _, bad := range []string{`0`, `-1`, `11`, `null`, `"4"`, `2.5`} {
			r := toolCall(`{"action":"set","key":"assistant.max_rework_rounds","value":` + bad + `}`)
			if !r.IsError || len(s.pendingQuestions()) != 0 {
				t.Fatalf("invalid MCP set %s: %+v", bad, r)
			}
		}
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- toolCall(`{"action":"set","key":"assistant.max_rework_rounds","value":5}`)
		}()
		card, ok := awaitCard(s)
		if !ok {
			t.Fatal("no owner confirmation card for assistant.max_rework_rounds")
		}
		if s.maxReworkRounds(ctx) != maxReworkRounds || !strings.Contains(card.Summary, "2") || !strings.Contains(card.Summary, "5") {
			t.Fatalf("unexpected card before approval: val=%d card=%+v", s.maxReworkRounds(ctx), card)
		}
		rawAns, _ := json.Marshal(proto.Resolution{Allow: &yes})
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: rawAns}); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-done:
			if r.IsError {
				t.Fatalf("approved set failed: %+v", r)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("persona_settings set did not return")
		}
		if r := toolCall(`{"action":"get","key":"assistant.max_rework_rounds"}`); r.IsError || r.Content[0].Text != "5" {
			t.Fatalf("after approval get = %+v, want 5", r)
		}
	})

	t.Run("guided_honors_configured_cap_and_clamps_to_hard_safety_ceiling", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		four := 4
		setSettings(t, s, func(v *Settings) { v.MaxReworkRounds = &four })

		// 4 stalled reworks all succeed under MaxReworkRounds=4.
		for i := 1; i <= 4; i++ {
			waitsForReview(t, s, f, todo.ID, "attempt")
			res := reviewTask(t, s, todo.ID, map[string]any{
				"verdict":     reviewRework,
				"rework_kind": reworkRepeatedError,
				"note":        "still missing fix",
			})
			if !strings.Contains(res, "Rework round") || !strings.Contains(res, "of 4") {
				t.Fatalf("round %d reply = %q, want 'of 4'", i, res)
			}
			v := todoNow(s, todo.ID).Supervision
			if v.Round != i || v.stalledReworkRounds() != i {
				t.Fatalf("round %d: round=%d stalled=%d", i, v.Round, v.stalledReworkRounds())
			}
		}

		// 5th stalled rework is refused naming cap 4.
		waitsForReview(t, s, f, todo.ID, "attempt 5")
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict":     reviewRework,
			"rework_kind": reworkRepeatedError,
			"note":        "try a 5th time",
		}); err == nil || !strings.Contains(err.Error(), "sent back 4 times already (stalled/low-ROI cap 4): another stalled/low-ROI rework") {
			t.Fatalf("5th stalled rework error = %v", err)
		}

		// Even if MaxReworkRounds is force-set above maxTotalReworkRounds (e.g. 50), hard cap 10 STILL stops round 11!
		fifty := 50
		setSettings(t, s, func(v *Settings) { v.MaxReworkRounds = &fifty })
		for i := 5; i <= maxTotalReworkRounds; i++ {
			waitsForReview(t, s, f, todo.ID, "attempt")
			reviewTask(t, s, todo.ID, map[string]any{
				"verdict":     reviewRework,
				"rework_kind": reworkRepeatedError,
				"note":        "bounded rework",
			})
		}
		waitsForReview(t, s, f, todo.ID, "attempt 11")
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict":     reviewRework,
			"rework_kind": reworkRepeatedError,
			"note":        "must hit hard safety cap",
		}); err == nil || !strings.Contains(err.Error(), "overall rework safety cap 10") {
			t.Fatalf("11th rework with MaxReworkRounds=50 must hit safety cap 10, got: %v", err)
		}
	})

	t.Run("model_led_raises_roi_discouragement_threshold_and_keeps_safety_cap", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		five := 5
		setSettings(t, s, func(v *Settings) {
			v.OrchestrationPolicy = orchestrationModelLed
			v.MaxReworkRounds = &five
		})

		// Rounds 1..4 produce NO ROI discouragement note when MaxReworkRounds=5.
		for i := 1; i <= 4; i++ {
			waitsForReview(t, s, f, todo.ID, "attempt")
			res := reviewTask(t, s, todo.ID, map[string]any{
				"verdict": reviewRework,
				"note":    "iterate on fix",
			})
			if strings.Contains(res, "evaluate ROI") {
				t.Fatalf("round %d under MaxReworkRounds=5 should not trigger ROI discouragement:\n%s", i, res)
			}
		}

		// Round 5 crosses the configured threshold and includes the ROI reminder.
		waitsForReview(t, s, f, todo.ID, "attempt 5")
		res5 := reviewTask(t, s, todo.ID, map[string]any{
			"verdict": reviewRework,
			"note":    "iterate round 5",
		})
		if !strings.Contains(res5, "evaluate ROI") || !strings.Contains(res5, "round 5/10") {
			t.Fatalf("round 5 under MaxReworkRounds=5 missing ROI reminder:\n%s", res5)
		}

		// Overall safety cap (10) remains unbreakable in model_led.
		s.todos.mu.Lock()
		s.todos.todos[todo.ID].Supervision.Round = maxTotalReworkRounds
		s.todos.mu.Unlock()
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewRework,
			"note":    "exceed hard cap",
		}); err == nil || !strings.Contains(err.Error(), "overall rework safety cap 10") {
			t.Fatalf("model_led 11th rework did not hit hard cap 10: %v", err)
		}
	})

	t.Run("autoreview_respects_configured_max_rework_rounds", func(t *testing.T) {
		s, f, todo, n := autoReviewTask(t, nil)
		four := 4
		setSettings(t, s, func(v *Settings) { v.MaxReworkRounds = &four })
		if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
			v.State, v.Round, v.StalledReworkRounds = reviewRework, maxReworkRounds, maxReworkRounds
			return true
		}); err != nil {
			t.Fatal(err)
		}
		reviewWorkerTurn(s, f, proto.StatusWorking, "")
		reviewWorkerTurn(s, f, proto.StatusDone, "Updated patch")
		waitFor(t, "reviewer started", func() bool { return autoReviewOf(s, todo.ID).SessionID != "" })
		a := autoReviewOf(s, todo.ID)
		n.answer(f, a.SessionID, "P0 app/handler.go:19 nil deref\n<review-findings count=\"1\" blocking=\"1\"/>")
		s.autoReviewTurnEnded(ctx, "box", a.SessionID)

		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewRework || v.Round != 3 || v.StalledReworkRounds != 3 || len(sentToAgent(f)) != 1 {
			t.Fatalf("autoreview did not use configured MaxReworkRounds=4: state=%q round=%d stalled=%d sent=%d",
				v.State, v.Round, v.StalledReworkRounds, len(sentToAgent(f)))
		}
	})

	t.Run("lowered_cap_error_displays_actual_sent_back_count", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		four := 4
		setSettings(t, s, func(v *Settings) { v.MaxReworkRounds = &four })

		for i := 1; i <= 3; i++ {
			waitsForReview(t, s, f, todo.ID, "attempt")
			reviewTask(t, s, todo.ID, map[string]any{
				"verdict":     reviewRework,
				"rework_kind": reworkRepeatedError,
				"note":        "still short",
			})
		}
		// Lower max_rework_rounds below the already-recorded stalled rework count (3 -> cap 2).
		two := 2
		setSettings(t, s, func(v *Settings) { v.MaxReworkRounds = &two })
		waitsForReview(t, s, f, todo.ID, "attempt 4")
		_, err := reviewErr(s, todo.ID, map[string]any{
			"verdict":     reviewRework,
			"rework_kind": reworkRepeatedError,
			"note":        "try after lowering cap",
		})
		if err == nil {
			t.Fatal("expected refusal after lowering max_rework_rounds below prior stalled count")
		}
		want := "sent back 3 times already (stalled/low-ROI cap 2): another stalled/low-ROI rework"
		if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "a third") {
			t.Fatalf("unexpected lowered-cap refusal error: %v", err)
		}
	})

	t.Run("leader_rework_model_led_past_rework_cap_shows_hard_safety_max", func(t *testing.T) {
		s, f := newQuietService(t)
		two := 2
		setSettings(t, s, func(v *Settings) {
			v.OrchestrationPolicy = orchestrationModelLed
			v.MaxReworkRounds = &two
		})
		startTaskLeader(t, s, f)
		w := planWorker(t, s, f, nil)

		reviewWorker := func(note string) proto.ToolResult {
			t.Helper()
			raw, _ := json.Marshal(map[string]any{
				"todo_id": w.ID,
				"verdict": reviewRework,
				"note":    note,
			})
			return s.mcpCall(ctx, "box", "s1", "task_review", raw, false)
		}
		for i := 1; i <= 2; i++ {
			res := reviewWorker("iterate worker fix")
			if res.IsError {
				t.Fatalf("leader rework round %d failed: %+v", i, res)
			}
		}
		// Round 3 exceeds reworkCap (2) under model_led: must display maxTotalReworkRounds (10), never "3 of 2".
		res3 := reviewWorker("iterate worker fix round 3")
		if res3.IsError {
			t.Fatalf("leader model_led rework round 3 failed: %+v", res3)
		}
		text := res3.Content[0].Text
		if !strings.Contains(text, "Rework round 3 of 10") || strings.Contains(text, "of 2") {
			t.Fatalf("unexpected leader model_led round 3 message: %q", text)
		}
	})
}
