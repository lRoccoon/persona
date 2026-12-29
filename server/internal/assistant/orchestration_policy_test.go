//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs/briefstest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	rq "github.com/nwverse/persona/server/internal/resourcequeue"
)

func TestOrchestrationPolicyPromptBudgetAndZeroGuidedDrift(t *testing.T) {
	if reversibleSettingAutoApproved(orchestrationPolicyKey) {
		t.Fatal("assistant.orchestration_policy must NEVER be in reversibleSettingAutoApproved")
	}
	// Role isolation under autonomous + live switching via real assistant send dispatch (with notesCarry).
	s, f, _ := newSupervisedService(t)
	ctx := context.Background()
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true})
	sendMain := func() string {
		t.Helper()
		p := map[string]any{"session_id": "conv1", "text": "status check"}
		if err := s.call(ctx, "server", DeviceAssistantSend, p, nil); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		got, _ := f.sends[len(f.sends)-1]["supervision_instructions"].(string)
		return got
	}
	guidedPolicy := sendMain()
	if guidedPolicy != supervisionPolicy(supervisionrole.RoleMain()) {
		t.Fatalf("guided main policy mismatch: got %d bytes, want %d", len(guidedPolicy), len(supervisionPolicy(supervisionrole.RoleMain())))
	}
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
	mlPolicy := sendMain()
	wantModelLed := (Settings{OrchestrationPolicy: orchestrationAutonomous}).supervisionPolicyFor(supervisionrole.RoleMain())
	if mlPolicy != wantModelLed {
		t.Fatalf("autonomous main policy mismatch: got %d bytes, want %d", len(mlPolicy), len(wantModelLed))
	}
	if strings.Contains(mlPolicy, "Direction lead:") || strings.Contains(mlPolicy, "Background supervisor:") {
		t.Fatalf("main autonomous policy leaked other role sections:\n%s", mlPolicy)
	}
	// Roll back to guided cleanly.
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationGuided })
	backPolicy := sendMain()
	if backPolicy != guidedPolicy {
		t.Fatalf("rollback to guided failed: len=%d want=%d", len(backPolicy), len(guidedPolicy))
	}
}

func TestOrchestrationPolicyClassBCeremonySoftening(t *testing.T) {
	ctx := context.Background()

	t.Run("B5_review_criteria_matching", func(t *testing.T) {
		// End-to-end toolTaskReview contrast.
		for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
			s, _, todo := newSupervisedService(t)
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			args, _ := json.Marshal(map[string]any{
				"todo_id": todo.ID,
				"verdict": reviewAccepted,
				"note":    "Core fix verified against test run.",
			})
			res, err := s.toolTaskReview(ctx, "conv1", args)
			if policy == orchestrationGuided {
				if err == nil {
					t.Fatalf("guided accepted without 1:1 checks: %s", res)
				}
			} else {
				if err != nil {
					t.Fatalf("model_led refused valid note acceptance: %v", err)
				}
				if !strings.Contains(res, "criteria of its brief not shown met") {
					t.Fatalf("model_led missing unsettled audit note: %s", res)
				}
			}
		}
	})

	t.Run("B6_and_B7_task_plan_brief_and_default_role", func(t *testing.T) {
		for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
			s, _ := newQuietService(t)
			s.briefsOptional = false
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })

			// Writable without role and without done_when.
			raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
				"title": "Fix nil pointer", "prompt": "Fix crash in handler", "machine": "box", "cwd": "/code/app",
			}}})
			res, err := s.toolTaskPlan(ctx, "conv1", raw)
			if policy == orchestrationGuided {
				if err == nil {
					t.Fatalf("guided allowed missing role/done_when: %s", res)
				}
			} else {
				if err != nil {
					t.Fatalf("model_led refused missing role/done_when: %v", err)
				}
				if !strings.Contains(res, "without done_when criteria") {
					t.Fatalf("model_led missing open-acceptance advisory: %s", res)
				}
			}

			// Read-only without goal and without role.
			roRaw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
				"title": "Inspect latency spike", "prompt": "Check p99 trace", "machine": "box", "cwd": "/code/app", "readonly": true,
			}}})
			roRes, roErr := s.toolTaskPlan(ctx, "conv1", roRaw)
			if policy == orchestrationGuided {
				if roErr == nil {
					t.Fatalf("guided allowed readonly without goal: %s", roRes)
				}
			} else if roErr != nil {
				t.Fatalf("model_led refused readonly without goal: %v", roErr)
			}

			// Continues without continues_why.
			t1 := &PlanTask{Continues: "todo_prev", ContinuesWhy: ""}
			if _, err := briefRequiredForPolicy(t1, false); err == nil {
				t.Fatal("guided allowed continues without continues_why")
			}
			if _, err := briefRequiredForPolicy(t1, true); err != nil || t1.ContinuesWhy != "continuation" {
				t.Fatalf("model_led continues default failed: err=%v why=%q", err, t1.ContinuesWhy)
			}
		}
	})

	t.Run("B8_rework_two_round_stalled_cap", func(t *testing.T) {
		v := &Supervision{Round: 2, StalledReworkRounds: 2}
		if blocked, safety, _ := v.reworkBlockedForPolicy("", false); !blocked || safety {
			t.Fatalf("guided should hit 2-round stalled cap: blocked=%v safety=%v", blocked, safety)
		}
		if blocked, safety, _ := v.reworkBlockedForPolicy("", true); blocked || safety {
			t.Fatalf("model_led should not block at round 2: blocked=%v safety=%v", blocked, safety)
		}
		// Rework round 3 under autonomous with a stored cap of 2 (its default is 5) gives the ROI advisory.
		s, f, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy, v.MaxReworkRounds = orchestrationAutonomous, new(2) })
		f.setSessions(todo.Agents[0].MachineID, proto.Session{MachineID: todo.Agents[0].MachineID, SessionID: todo.Agents[0].SessionID, Status: proto.StatusIdle})
		s.todos.mu.Lock()
		s.todos.todos[todo.ID].Supervision.Round = 2
		s.todos.todos[todo.ID].Supervision.StalledReworkRounds = 2
		s.todos.mu.Unlock()
		args, _ := json.Marshal(map[string]any{
			"todo_id": todo.ID,
			"verdict": reviewRework,
			"note":    "Please fix the remaining edge case.",
		})
		res, err := s.toolTaskReview(ctx, "conv1", args)
		if err != nil {
			t.Fatalf("model_led refused round-3 rework: %v", err)
		}
		if !strings.Contains(res, "evaluate ROI") {
			t.Fatalf("model_led rework missing ROI advisory: %s", res)
		}
	})

	t.Run("B9_repository_duplicate_warning", func(t *testing.T) {
		link := "https://github.com/example/project/pull/99"
		for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
			st := &orchPolicyMemStore{
				memStore: &memStore{},
				repos:    map[string]repository.TaskSet{},
			}
			s, _ := newQuietServiceOn(t, st)
			s.briefsOptional = false
			existing, err := s.createTodo(ctx, "Existing PR work", "Track PR 99", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			st.repos[existing.ID] = repository.TaskSet{
				TodoID: existing.ID,
				Repositories: []repository.TaskRepository{{
					Links: []repository.TaskLink{{CanonicalURL: link}},
				}},
			}
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			tasks := []PlanTask{{
				Title:    "Follow up on " + link,
				Prompt:   "Check review comments on " + link,
				Machine:  "box",
				Cwd:      "/code/app",
				Role:     "worker",
				DoneWhen: []string{"comments addressed"},
			}}
			warnings, dupErr := s.checkPlanRepositoryDuplicatesForPolicy(ctx, tasks, policy == orchestrationAutonomous)
			if policy == orchestrationGuided {
				if dupErr == nil {
					t.Fatalf("guided allowed duplicate repo link without distinct_from")
				}
			} else {
				if dupErr != nil {
					t.Fatalf("model_led refused duplicate repo link: %v", dupErr)
				}
				if len(warnings) != 1 || !strings.Contains(warnings[0], link) || len(tasks[0].RepositoryDuplicateWarnings) != 1 {
					t.Fatalf("model_led missing duplicate link advisory/brief metadata: warnings=%v task=%+v", warnings, tasks[0].RepositoryDuplicateWarnings)
				}
			}
			raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
				"title":          "Follow up on " + link,
				"prompt":         "Check review comments on " + link,
				"machine":        "box",
				"cwd":            "/code/app",
				"role":           "worker",
				"done_when":      []string{"comments addressed"},
				"user_requested": true,
			}}})
			res, err := s.toolTaskPlan(ctx, "conv1", raw)
			if policy == orchestrationGuided {
				if err == nil {
					t.Fatalf("guided toolTaskPlan allowed duplicate repo link: %s", res)
				}
			} else {
				if err != nil {
					t.Fatalf("model_led toolTaskPlan refused duplicate repo link: %v", err)
				}
				if !strings.Contains(res, "Advisory:") || !strings.Contains(res, link) {
					t.Fatalf("model_led toolTaskPlan missing duplicate link advisory: %s", res)
				}
			}
		}
	})

	t.Run("B10_deferred_scope_without_followup", func(t *testing.T) {
		for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
			s, _, todo := newSupervisedService(t)
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			args, _ := json.Marshal(map[string]any{
				"todo_id":        todo.ID,
				"verdict":        reviewAccepted,
				"note":           "Shipped core fix.",
				"deferred_scope": "Benchmarks deferred for later",
				"checks": []map[string]any{
					{"criterion": "PR 合并到 master", "met": true, "evidence": "merged"},
					{"criterion": "浅色 / 深色截图贴进 PR", "met": true, "evidence": "attached"},
				},
			})
			res, err := s.toolTaskReview(ctx, "conv1", args)
			if policy == orchestrationGuided {
				if err == nil {
					t.Fatalf("guided allowed deferred_scope without follow_up_todo_id: %s", res)
				}
			} else {
				if err != nil {
					t.Fatalf("model_led refused deferred_scope without follow_up_todo_id: %v", err)
				}
				if !strings.Contains(res, "deferred_scope was recorded without a linked follow_up_todo_id") {
					t.Fatalf("model_led missing deferred_scope advisory: %s", res)
				}
			}
		}
		// Invalid non-empty follow_up_todo_id is STILL refused even in model_led.
		s, _, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
		badArgs, _ := json.Marshal(map[string]any{
			"todo_id":           todo.ID,
			"verdict":           reviewAccepted,
			"note":              "Shipped core fix.",
			"deferred_scope":    "Benchmarks deferred",
			"follow_up_todo_id": "todo_nonexistent",
		})
		if _, err := s.toolTaskReview(ctx, "conv1", badArgs); err == nil {
			t.Fatal("model_led must still validate an explicitly supplied follow_up_todo_id")
		}
	})

	t.Run("B11_decision_repark_scope_resume_otherwork", func(t *testing.T) {
		// readDecisionForPolicy: omitted cost_of_waiting/leads_to/recommend.
		opts := []DecisionOption{{Label: "Approve"}, {Label: "Reject"}}
		if _, err := readDecisionForPolicy(whyIrreversible, "Delete old backups?", "", "", opts, false); err == nil {
			t.Fatal("guided should refuse missing cost_of_waiting/leads_to/recommend")
		}
		d, err := readDecisionForPolicy(whyIrreversible, "Delete old backups?", "", "", opts, true)
		if err != nil || d.Recommend != "Approve" || d.CostOfWaiting == "" || d.Options[0].LeadsTo == "" {
			t.Fatalf("model_led decision defaults failed: %+v err=%v", d, err)
		}
		// Still requires valid why_owner, reason, and 2+ options.
		if _, err := readDecisionForPolicy("", "Delete old backups?", "", "", opts, true); err == nil {
			t.Fatal("model_led must still require valid why_owner")
		}
		if _, err := readDecisionForPolicy(whyIrreversible, "Delete old backups?", "", "", opts[:1], true); err == nil {
			t.Fatal("model_led must still require >=2 options")
		}

		// Re-park >3 times allowed up to 10 in model_led, refused in guided.
		for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
			s, _, todo := newSupervisedService(t)
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			until := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
			s.todos.mu.Lock()
			s.todos.todos[todo.ID].Supervision.State = reviewParked
			s.todos.todos[todo.ID].Supervision.Reviews = []TaskReview{{
				At:        time.Now().UTC(),
				Verdict:   reviewParked,
				WaitingOn: parkDate,
				Until:     time.Now().Add(time.Hour).UTC(),
				Parks:     maxReparks + 1,
			}}
			s.todos.mu.Unlock()
			parkArgs, _ := json.Marshal(map[string]any{
				"todo_id":    todo.ID,
				"verdict":    reviewParked,
				"waiting_on": parkDate,
				"until":      until,
				"reason":     "Waiting for scheduled deploy window",
				"evidence": map[string]any{
					"kind":       "date",
					"url":        "https://example.com/releases/window",
					"target":     until,
					"wake":       "scheduled deploy window opens",
					"next_actor": nextActorExternal,
				},
			})
			res, err := s.toolTaskReview(ctx, "conv1", parkArgs)
			if policy == orchestrationGuided {
				if err == nil {
					t.Fatalf("guided allowed re-park past maxReparks: %s", res)
				}
			} else {
				if err != nil {
					t.Fatalf("model_led refused re-park #5: %v", err)
				}
				if !strings.Contains(res, "re-parked") {
					t.Fatalf("model_led missing re-park advisory: %s", res)
				}
				if strings.Contains(res, "cannot be parked again") {
					t.Fatalf("model_led contradicted remaining budget at Count=5: %s", res)
				}
				if !strings.Contains(res, "6 more time(s)") {
					t.Fatalf("model_led expected 6 more time(s) at Count=5, got: %s", res)
				}
			}
		}

		// briefs.LogMax: >40 allowed in model_led up to 100, refused in guided.
		for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
			s, _, todo := newSupervisedService(t)
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			brief, err := s.ensureTaskBrief(ctx, todo)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < briefs.LogMax; i++ {
				briefstest.AppendEvent(t, &s.tbriefs, s, brief.ID, briefs.BriefEvent{At: time.Now().UTC(), Kind: briefs.EventScope, Todo: todo.ID, By: "conv1", Change: "step"})
			}
			scopeArgs, _ := json.Marshal(map[string]any{
				"todo_id":        todo.ID,
				"change":         "Add regression check for empty payload",
				"why":            "Found during testing",
				"expect_minutes": 45,
			})
			res, err := s.toolTaskScope(ctx, "server", "conv1", scopeArgs)
			if policy == orchestrationGuided {
				if err == nil {
					t.Fatalf("guided allowed scope > briefs.LogMax: %s", res)
				}
			} else {
				if err != nil {
					t.Fatalf("model_led refused scope #41: %v", err)
				}
				if !strings.Contains(res, "hard limit") {
					t.Fatalf("model_led missing scope limit advisory: %s", res)
				}
			}
		}

		// otherWork: different title on own active task refused in guided, allowed with advisory in model_led.
		for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
			s, f, todo := newSupervisedService(t)
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			ag := todo.Agents[0]
			am := Device{ID: ag.MachineID, Name: "Box", Reachable: true}
			sess := proto.Session{SessionID: ag.SessionID, Title: "Agent", Status: proto.StatusIdle}
			f.setSessions(ag.MachineID, sess)
			err := s.sendTaskAllowed(ctx, "conv1", am, sess, sendTask{Title: "Completely different title"}, "Continue work")
			if policy == orchestrationGuided {
				if err == nil {
					t.Fatal("guided allowed otherWork title mismatch")
				}
			} else {
				if err != nil {
					t.Fatalf("model_led refused otherWork on own task: %v", err)
				}
				handed, hErr := s.handTask(ctx, "conv1", am, sess, sendTask{Title: "Completely different title"}, "Continue work", nil)
				if hErr != nil {
					t.Fatalf("model_led handTask failed: %v", hErr)
				}
				if !strings.Contains(handed.otherWorkNote, "already working on your task") {
					t.Fatalf("model_led handTask missing otherWork advisory: %+v", handed)
				}
			}
		}
	})
}

func TestOrchestrationPolicyClassAHardGuardrailsMatrix(t *testing.T) {
	ctx := context.Background()

	t.Run("A1_owner_step_never_autostarts", func(t *testing.T) {
		for _, step := range []string{ownerStepMoney, ownerStepOutward, ownerStepIrreversible} {
			s, f := newQuietService(t)
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = " MODEL_LED " }) // reads as guided
			raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
				"title":      "Sensitive action " + step,
				"prompt":     "Perform sensitive step",
				"machine":    "box",
				"cwd":        "/code/app",
				"owner_step": step,
			}}})
			res, err := s.toolTaskPlan(ctx, "conv1", raw)
			if err != nil {
				t.Fatalf("owner_step %s failed unexpectedly: %v", step, err)
			}
			if !strings.Contains(res, "needs the user's Start") || len(f.started()) != 0 {
				t.Fatalf("A1 violated: owner_step=%s auto-started! res=%s starts=%d", step, res, len(f.started()))
			}
		}
	})

	t.Run("A2_scopeRisk_still_refused", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
		scopeArgs, _ := json.Marshal(map[string]any{
			"todo_id":   todo.ID,
			"change":    "Merge the PR and delete the old branch",
			"why":       "Finish cleanup",
			"done_when": []string{"PR merged to main and old branch deleted"},
		})
		if _, err := s.toolTaskScope(ctx, "server", "conv1", scopeArgs); err == nil || !strings.Contains(err.Error(), "only the owner may allow") {
			t.Fatalf("A2 violated: scopeRisk was not refused in model_led: %v", err)
		}
	})

	t.Run("A3_setting_never_auto_approved", func(t *testing.T) {
		if reversibleSettingAutoApproved(orchestrationPolicyKey) {
			t.Fatal("A3 violated: orchestration_policy must not be auto-approved")
		}
	})

	t.Run("A4_ownership_and_role_isolation", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
		// Another conversation cannot review conv1's task.
		args, _ := json.Marshal(map[string]any{
			"todo_id": todo.ID,
			"verdict": reviewAccepted,
			"note":    "Hijacked acceptance",
		})
		if _, err := s.toolTaskReview(ctx, "other-chat", args); err == nil || !strings.Contains(err.Error(), "was not handed out from this conversation") {
			t.Fatalf("A4 violated: non-supervisor reviewed task: %v", err)
		}
		// Another conversation cannot /exit conv1's agent.
		ag := todo.Agents[0]
		am := Device{ID: ag.MachineID, Name: "Box", Reachable: true}
		sess := proto.Session{SessionID: ag.SessionID, Title: "Agent", Status: proto.StatusIdle}
		f.setSessions(ag.MachineID, sess)
		if err := s.exitAllowed(ctx, "other-chat", am, sess, "/exit", 0); err == nil {
			t.Fatal("A4 violated: another conversation allowed to /exit supervised agent")
		}
		// Another conversation cannot hijack agent with agent_send task.
		if err := s.sendTaskAllowed(ctx, "other-chat", am, sess, sendTask{Title: "Take over"}, "Do my work"); err == nil {
			t.Fatal("A4 violated: another conversation hijacked supervised agent")
		}
		// Task leader cannot plan another leader.
		leaderTask := PlanTask{Role: roleLeader}
		if err := leaderTask.checkRole(true); err == nil {
			t.Fatal("A4 violated: task leader allowed to plan leader role")
		}
	})

	t.Run("A5_ownerOnlyStop_and_assistant_workspace", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
		ag := todo.Agents[0]
		am := Device{ID: ag.MachineID, Name: "Box", Reachable: true}
		for _, cause := range []proto.StopCause{proto.StopUser, proto.StopExit} {
			sess := proto.Session{
				SessionID:    ag.SessionID,
				Title:        "Agent",
				Status:       proto.StatusOffline,
				Capabilities: &proto.SessionCapabilities{StopCause: cause},
			}
			f.setSessions(ag.MachineID, sess)
			err := s.resumeAllowed(ctx, "conv1", am, sess, "continued by supervisor", nil, resumeReview{})
			if err == nil || !strings.Contains(err.Error(), "cannot be resumed by the assistant") {
				t.Fatalf("A5 violated: stop cause %s was resumable in model_led: %v", cause, err)
			}
		}
		// Assistant's own workspace is still refused.
		asstCwd := s.assistantCwd(Device{ID: "server", Home: "/home/tester"})
		if asstCwd != "" {
			raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
				"title": "Touch assistant dir", "prompt": "Edit AGENTS.md", "machine": "server", "cwd": asstCwd,
			}}})
			if _, err := s.toolTaskPlan(ctx, "conv1", raw); err == nil {
				t.Fatal("A5 violated: agent dispatched into assistant workspace")
			}
		}
	})

	t.Run("A6_scheduled_round_clears_user_requested", func(t *testing.T) {
		s, f := newQuietService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
		s.schedule().NoteRound("server", "sched-chat", "sched_1", "Nightly check", time.Now())
		s.schedule().NoteCleanRound("sched-chat", "sched_1")
		raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"title":          "Scheduled check action",
			"prompt":         "Modify production config",
			"machine":        "box",
			"cwd":            "/code/app",
			"user_requested": true,
		}}})
		res, err := s.toolTaskPlan(ctx, "sched-chat", raw)
		if err != nil {
			t.Fatalf("scheduled task_plan failed: %v", err)
		}
		if !strings.Contains(res, "needs the user's Start") || len(f.started()) != 0 {
			t.Fatalf("A6 violated: scheduled round spoofed user_requested! res=%s starts=%d", res, len(f.started()))
		}
	})

	t.Run("A7_state_consistency_open_wait_and_active_agent", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
		s.todos.mu.Lock()
		s.todos.todos[todo.ID].Supervision.Waits = &OwnerWait{At: time.Now().UTC(), Reason: "Waiting for owner"}
		s.todos.mu.Unlock()
		args, _ := json.Marshal(map[string]any{
			"todo_id": todo.ID,
			"verdict": reviewAccepted,
			"note":    "Try closing while owner wait is open",
		})
		if _, err := s.toolTaskReview(ctx, "conv1", args); err == nil {
			t.Fatal("A7 violated: accepted task while owner wait was open")
		}
	})

	t.Run("A8_anti_runaway_caps_preserved", func(t *testing.T) {
		s, _ := newQuietService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
		many := make([]map[string]any, 9)
		for i := range many {
			many[i] = map[string]any{"title": "T", "prompt": "P", "machine": "box", "cwd": "/code/app"}
		}
		raw, _ := json.Marshal(map[string]any{"tasks": many})
		if _, err := s.toolTaskPlan(ctx, "conv1", raw); err == nil || !strings.Contains(err.Error(), "at most 8 tasks") {
			t.Fatalf("A8 violated: >8 tasks not refused: %v", err)
		}
		// Global 10-round rework safety valve MUST still block in model_led!
		v := &Supervision{Round: maxTotalReworkRounds, StalledReworkRounds: 0}
		if blocked, safety, count := v.reworkBlockedForPolicy(reworkSubstantiveNew, true); !blocked || !safety || count != maxTotalReworkRounds {
			t.Fatalf("A8 violated: global safety cap failed: blocked=%v safety=%v count=%d", blocked, safety, count)
		}
		// Hard re-park cap (maxReparksModelLed = 10 consecutive re-parks, i.e. 11 consecutive parks) MUST still block in model_led!
		s2, _, todo := newSupervisedService(t)
		setSettings(t, s2, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
		until := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
		s2.todos.mu.Lock()
		s2.todos.todos[todo.ID].Supervision.State = reviewParked
		s2.todos.todos[todo.ID].Supervision.Reviews = []TaskReview{{
			At:        time.Now().UTC(),
			Verdict:   reviewParked,
			WaitingOn: parkDate,
			Until:     time.Now().Add(time.Hour).UTC(),
			Parks:     1 + maxReparksModelLed,
		}}
		s2.todos.mu.Unlock()
		parkArgs, _ := json.Marshal(map[string]any{
			"todo_id":    todo.ID,
			"verdict":    reviewParked,
			"waiting_on": parkDate,
			"until":      until,
			"reason":     "Still waiting",
			"evidence": map[string]any{
				"kind":       "date",
				"url":        "https://example.com/releases/window",
				"target":     until,
				"wake":       "scheduled deploy window opens",
				"next_actor": nextActorExternal,
			},
		})
		if _, err := s2.toolTaskReview(ctx, "conv1", parkArgs); err == nil {
			t.Fatal("A8 violated: re-park past maxReparksModelLed (10) was not refused")
		}
	})

	t.Run("A9_delivery_gate_unchanged", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) {
			v.OrchestrationPolicy = orchestrationAutonomous
			gate := deliveryGateMerged
			v.DeliveryGate = &gate
		})
		s.deploy.forge = &fakeForge{merged: false}
		s.deploy.listPaths = []string{}
		s.setTaskStage(ctx, todo.ID, "review", "https://github.com/example/project/pull/42")
		args, _ := json.Marshal(map[string]any{
			"todo_id": todo.ID,
			"verdict": reviewAccepted,
			"note":    "Looks good locally",
		})
		if _, err := s.toolTaskReview(ctx, "conv1", args); err == nil {
			t.Fatal("A9 violated: unmerged PR accepted despite delivery_gate=merged in model_led")
		}
	})
}

func TestOrchestrationPolicyC1BacklogHintOnCloseout(t *testing.T) {
	ctx := context.Background()

	seedBacklog := func(t *testing.T, s *Service) (readyIDs []string, excludedIDs []string) {
		t.Helper()
		now := time.Now().UTC()
		future := now.Add(48 * time.Hour)
		add := func(id, title, origin, prio string, createdOffset time.Duration, mutate func(*Todo)) {
			td := &Todo{
				ID:        id,
				Title:     title,
				Origin:    origin,
				Priority:  prio,
				CreatedAt: now.Add(createdOffset),
				UpdatedAt: now.Add(createdOffset),
			}
			if mutate != nil {
				mutate(td)
			}
			s.todos.mu.Lock()
			s.todos.todos[id] = td
			s.todos.mu.Unlock()
		}
		// 6 ready unstarted todos (1 high, 4 normal, 1 low) -> top 5 shown + (+1 more ready)
		add("todo_r_low", "Low priority tidy", "conv1", "low", -60*time.Minute, nil)
		add("todo_r_1", "Normal task 1", "conv1", "", -50*time.Minute, nil)
		add("todo_r_2", "Normal task 2", "conv1", "", -40*time.Minute, nil)
		add("todo_r_3", "Normal task 3", "conv1", "", -30*time.Minute, nil)
		add("todo_r_4", "Normal task 4", "conv1", "", -20*time.Minute, nil)
		add("todo_r_high", "Urgent hotfix", "conv1", "high", -10*time.Minute, nil)

		// Excluded items:
		add("todo_ex_active", "Already running", "conv1", "high", -70*time.Minute, func(td *Todo) {
			td.Agents = []TodoAgent{{MachineID: "box", SessionID: "running-1"}}
		})
		add("todo_ex_err", "Start failed", "conv1", "high", -70*time.Minute, func(td *Todo) {
			td.StartError = "machine offline"
		})
		add("todo_ex_someday", "Deferred to someday", "conv1", "high", -70*time.Minute, func(td *Todo) {
			td.SomedayUntil = &future
		})
		add("todo_ex_blocked", "Blocked by running", "conv1", "high", -70*time.Minute, func(td *Todo) {
			td.After = []string{"todo_ex_active"}
		})
		add("todo_ex_other", "Other supervisor item", "lead-other", "high", -70*time.Minute, nil)

		return []string{"todo_r_high", "todo_r_1", "todo_r_2", "todo_r_3", "todo_r_4"},
			[]string{"todo_ex_active", "todo_ex_err", "todo_ex_someday", "todo_ex_blocked", "todo_ex_other", "todo_r_low"}
	}

	// Guided: zero backlog hint.
	sGuided, _, todoG := newSupervisedService(t)
	seedBacklog(t, sGuided)
	cancelArgs, _ := json.Marshal(map[string]any{"todo_id": todoG.ID, "verdict": reviewCancelled, "note": "No longer needed"})
	resG, err := sGuided.toolTaskReview(ctx, "conv1", cancelArgs)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resG, "Open unstarted backlog") {
		t.Fatalf("guided should not append backlog hint: %s", resG)
	}

	// Model-led: task_review(accepted) appends top-5 ready backlog + active/cap and does not dispatch anything.
	sML, fML, todoML := newSupervisedService(t)
	setSettings(t, sML, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
	readyShown, excluded := seedBacklog(t, sML)
	startsBefore := len(fML.started())
	acceptArgs, _ := json.Marshal(map[string]any{"todo_id": todoML.ID, "verdict": reviewAccepted, "note": "Verified"})
	resML, err := sML.toolTaskReview(ctx, "conv1", acceptArgs)
	if err != nil {
		t.Fatalf("model_led accept failed: %v", err)
	}
	if !strings.Contains(resML, "Open unstarted backlog in this direction (6 ready, active agents 0 (unlimited)):") {
		t.Fatalf("missing backlog header/cap: %s", resML)
	}
	if !strings.Contains(resML, "(+1 more ready)") {
		t.Fatalf("missing overflow count: %s", resML)
	}
	for _, id := range readyShown {
		if !strings.Contains(resML, id) {
			t.Fatalf("expected ready todo %s in backlog hint:\n%s", id, resML)
		}
	}
	for _, id := range excluded {
		if strings.Contains(resML, id) {
			t.Fatalf("excluded/overflow todo %s leaked into backlog hint:\n%s", id, resML)
		}
	}
	if strings.Index(resML, "todo_r_high") > strings.Index(resML, "todo_r_1") {
		t.Fatalf("high-priority todo must sort before normal todos:\n%s", resML)
	}
	if len(fML.started()) != startsBefore {
		t.Fatalf("backlog hint must be strictly read-only, got %d new starts", len(fML.started())-startsBefore)
	}

	// Model-led: todo_complete also appends backlog hint.
	sComp, _ := newQuietService(t)
	setSettings(t, sComp, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
	plain, err := sComp.createTodo(ctx, "Manual checklist", "Done by hand", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	seedBacklog(t, sComp)
	compArgs, _ := json.Marshal(map[string]any{"id": plain.ID})
	resComp, err := sComp.toolTodo(ctx, "server", "conv1", "todo_complete", compArgs)
	if err != nil {
		t.Fatalf("todo_complete failed: %v", err)
	}
	if !strings.Contains(resComp, "Open unstarted backlog in this direction (6 ready") {
		t.Fatalf("todo_complete missing backlog hint: %s", resComp)
	}
}

func TestOrchestrationPolicyC2ScheduledWorkQueueInjection(t *testing.T) {
	ctx := context.Background()
	st := &orchPolicyMemStore{memStore: &memStore{}}
	s, _ := newQuietServiceOn(t, st)
	now := time.Now().UTC()

	// Seed active task, workspace-queued plan, and shared_resources definition + mirror.
	s.todos.mu.Lock()
	s.todos.todos["todo_act_1"] = &Todo{
		ID:        "todo_act_1",
		Title:     "Build Android release APK",
		Origin:    "conv1",
		CreatedAt: now.Add(-15 * time.Minute),
		Agents:    []TodoAgent{{MachineID: "box", SessionID: "s-act-1"}},
	}
	s.todos.mu.Unlock()

	tasksRaw, err := json.Marshal([]PlanTask{{
		Title:   "Run integration suite",
		TodoID:  "todo_q_1",
		Machine: "box",
		Cwd:     "/code/app",
		Queue: &TaskQueue{
			Key:      workspaceQueueKey,
			QueuedAt: now.Add(-5 * time.Minute),
			Workspace: &taskWorkspaceWait{
				Machine: "box",
				Path:    "/code/app",
			},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	st.plans = []db.TaskPlanRow{{
		ID:           "plan_wq_1",
		Conversation: "conv1",
		Tasks:        tasksRaw,
		State:        planStarted,
		CreatedAt:    now.Add(-5 * time.Minute),
		UpdatedAt:    now.Add(-5 * time.Minute),
	}}
	if err := st.PutSetting(ctx, resourceDefinitionsKey, []rq.Definition{{ID: "ci-pool", Capacity: 2}}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, resourceMirrorKey("ci-pool"), rq.Snapshot{
		ObservedAt: now,
		Queue: &rq.Queue{
			Slots:   2,
			Running: []rq.Job{{Ticket: "t1"}},
			Waiting: []rq.Job{{Ticket: "t2"}, {Ticket: "t3"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Register both a cleanRound session and a RunSessionID scheduled task.
	s.schedule().NoteCleanRound("clean-sched", "sched_clean")
	s.schedule().SchedState().Mu.Lock()
	s.schedule().SchedState().Loaded = true
	s.schedule().SchedState().Tasks = []schedule.Task{{ID: "sched_run", Title: "Nightly check", RunSessionID: "iso-sched"}}
	s.schedule().SchedState().Mu.Unlock()

	// Guided: neither cleanRound nor isolated RunSessionID gets <persona-work-queue>.
	for _, sid := range []string{"clean-sched", "iso-sched"} {
		res := s.Context(ctx, ContextParams{MachineID: "server", SessionID: sid})
		if strings.Contains(res.Text, "<persona-work-queue>") {
			t.Fatalf("guided injected work queue into %s:\n%s", sid, res.Text)
		}
	}

	// Model-led: BOTH cleanRound and isolated RunSessionID receive bounded <persona-work-queue>.
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
	for _, sid := range []string{"clean-sched", "iso-sched"} {
		res := s.Context(ctx, ContextParams{MachineID: "server", SessionID: sid})
		if !strings.Contains(res.Text, "<persona-work-queue>") || !strings.Contains(res.Text, "</persona-work-queue>") {
			t.Fatalf("model_led missing <persona-work-queue> for %s:\n%s", sid, res.Text)
		}
		for _, want := range []string{"Build Android release APK", "Run integration suite", "ci-pool 1/2 running, 2 waiting"} {
			if !strings.Contains(res.Text, want) {
				t.Fatalf("model_led work queue for %s missing %q:\n%s", sid, want, res.Text)
			}
		}
		start := strings.Index(res.Text, "<persona-work-queue>")
		end := strings.Index(res.Text, "</persona-work-queue>") + len("</persona-work-queue>")
		block := res.Text[start:end]
		if runes := utf8.RuneCountInString(block); runes > scheduledWorkQueueMaxRunes {
			t.Fatalf("work queue block exceeded %d runes: got %d", scheduledWorkQueueMaxRunes, runes)
		}
	}

	// Hard truncation stress test: many long titles still stay within the bound with balanced tags.
	for i := 0; i < 20; i++ {
		id := "todo_stress_" + string(rune('a'+i))
		s.todos.mu.Lock()
		s.todos.todos[id] = &Todo{
			ID:        id,
			Title:     strings.Repeat("VeryLongTaskTitleSegment", 6),
			Origin:    "conv1",
			CreatedAt: now.Add(time.Duration(i) * time.Second),
			Agents:    []TodoAgent{{MachineID: "box", SessionID: "s-stress-" + id}},
		}
		s.todos.mu.Unlock()
	}
	block := s.scheduledWorkQueueBlock(ctx, "clean-sched")
	if !strings.HasPrefix(block, "<persona-work-queue>\n") || !strings.HasSuffix(block, "\n</persona-work-queue>") {
		t.Fatalf("unbalanced tags after truncation:\n%s", block)
	}
	if runes := utf8.RuneCountInString(block); runes > scheduledWorkQueueMaxRunes {
		t.Fatalf("truncated work queue exceeded %d runes: %d", scheduledWorkQueueMaxRunes, runes)
	}
}

func TestOrchestrationPolicyReparkRemainingBudget(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	untilTime := now.Add(2 * time.Hour)
	until := untilTime.Format(time.RFC3339)

	makeParkArgs := func(todoID string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{
			"todo_id":    todoID,
			"verdict":    reviewParked,
			"waiting_on": parkDate,
			"until":      until,
			"reason":     "Waiting for scheduled deploy window",
			"evidence": map[string]any{
				"kind":       "date",
				"url":        "https://example.com/releases/window",
				"target":     until,
				"wake":       "scheduled deploy window opens",
				"next_actor": nextActorExternal,
			},
		})
		return b
	}

	t.Run("model_led_count_4_reports_remaining_and_no_contradiction", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })

		// Direct helper check at Count == 4 (3rd consecutive re-park -> 7 remain under limit 10).
		directAns := parkedAnswerForPolicy(todo.ID, Parked{
			Reason:    "Waiting for scheduled deploy window",
			Until:     untilTime,
			WaitingOn: parkDate,
			Count:     4,
		}, time.UTC, true)
		wantLeft := 1 + maxReparksModelLed - 4 // 7
		if !strings.Contains(directAns, fmt.Sprintf("%d more time(s)", wantLeft)) {
			t.Fatalf("parkedAnswerForPolicy(model_led, Count=4) missing %d more time(s): %s", wantLeft, directAns)
		}
		if strings.Contains(directAns, "cannot be parked again") {
			t.Fatalf("parkedAnswerForPolicy(model_led, Count=4) falsely claimed cannot be parked again: %s", directAns)
		}

		// End-to-end toolTaskReview moving Parks 3 -> 4 under model_led.
		s.todos.mu.Lock()
		s.todos.todos[todo.ID].Supervision.State = reviewParked
		s.todos.todos[todo.ID].Supervision.Reviews = []TaskReview{{
			At:        now,
			Verdict:   reviewParked,
			WaitingOn: parkDate,
			Until:     now.Add(time.Hour),
			Parks:     maxReparks, // 3 -> next park has Count == 4
		}}
		s.todos.mu.Unlock()

		res, err := s.toolTaskReview(ctx, "conv1", makeParkArgs(todo.ID))
		if err != nil {
			t.Fatalf("model_led park to Count=4 failed: %v", err)
		}
		if strings.Contains(res, "cannot be parked again") {
			t.Fatalf("model_led Count=4 reply contradicted itself with cannot be parked again: %s", res)
		}
		if !strings.Contains(res, fmt.Sprintf("%d more time(s)", wantLeft)) {
			t.Fatalf("model_led Count=4 reply missing remaining budget (%d): %s", wantLeft, res)
		}
		if !strings.Contains(res, fmt.Sprintf("%d re-park(s) remain", wantLeft)) {
			t.Fatalf("model_led Count=4 advisory missing consistent remaining count (%d): %s", wantLeft, res)
		}

		entry := s.parkedEntry(ctx, todoNow(s, todo.ID).Supervision.parking())
		if entry == nil || entry.Count != 4 || entry.Left != wantLeft {
			t.Fatalf("model_led parkedEntry at Count=4 = %+v, want Count=4 Left=%d", entry, wantLeft)
		}
	})

	t.Run("model_led_count_11_exhausts_budget_and_blocks_next", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })

		// Direct helper check at Count == 1 + maxReparksModelLed (11).
		finalCount := 1 + maxReparksModelLed
		directAns := parkedAnswerForPolicy(todo.ID, Parked{
			Reason:    "Waiting for scheduled deploy window",
			Until:     untilTime,
			WaitingOn: parkDate,
			Count:     finalCount,
		}, time.UTC, true)
		if !strings.Contains(directAns, "cannot be parked again") {
			t.Fatalf("parkedAnswerForPolicy(model_led, Count=%d) should report cannot be parked again: %s", finalCount, directAns)
		}

		// End-to-end toolTaskReview moving Parks 10 -> 11 (10th re-park, final allowed).
		s.todos.mu.Lock()
		s.todos.todos[todo.ID].Supervision.State = reviewParked
		s.todos.todos[todo.ID].Supervision.Reviews = []TaskReview{{
			At:        now,
			Verdict:   reviewParked,
			WaitingOn: parkDate,
			Until:     now.Add(time.Hour),
			Parks:     maxReparksModelLed, // 10 -> next park has Count == 11
		}}
		s.todos.mu.Unlock()

		res, err := s.toolTaskReview(ctx, "conv1", makeParkArgs(todo.ID))
		if err != nil {
			t.Fatalf("model_led final allowed park to Count=%d failed: %v", finalCount, err)
		}
		if !strings.Contains(res, "cannot be parked again") {
			t.Fatalf("model_led Count=%d reply should report cannot be parked again: %s", finalCount, res)
		}
		if !strings.Contains(res, "reached the hard safety limit") {
			t.Fatalf("model_led Count=%d advisory should report limit reached: %s", finalCount, res)
		}

		entry := s.parkedEntry(ctx, todoNow(s, todo.ID).Supervision.parking())
		if entry == nil || entry.Count != finalCount || entry.Left != 0 {
			t.Fatalf("model_led parkedEntry at Count=%d = %+v, want Count=%d Left=0", finalCount, entry, finalCount)
		}

		// One more attempt past Count == 11 must be refused.
		if _, err := s.toolTaskReview(ctx, "conv1", makeParkArgs(todo.ID)); err == nil {
			t.Fatalf("model_led allowed re-park past Count=%d", finalCount)
		}
	})

	t.Run("guided_count_4_preserves_original_zero_remaining_behavior", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationGuided })

		s.todos.mu.Lock()
		s.todos.todos[todo.ID].Supervision.State = reviewParked
		s.todos.todos[todo.ID].Supervision.Reviews = []TaskReview{{
			At:        now,
			Verdict:   reviewParked,
			WaitingOn: parkDate,
			Until:     now.Add(time.Hour),
			Parks:     maxReparks, // 3 -> next park has Count == 4
		}}
		s.todos.mu.Unlock()

		res, err := s.toolTaskReview(ctx, "conv1", makeParkArgs(todo.ID))
		if err != nil {
			t.Fatalf("guided park to Count=4 failed: %v", err)
		}
		if !strings.Contains(res, "cannot be parked again") {
			t.Fatalf("guided Count=4 reply must still say cannot be parked again: %s", res)
		}
		if strings.Contains(res, "hard safety limit") {
			t.Fatalf("guided Count=4 reply must not append model_led advisory: %s", res)
		}

		entry := s.parkedEntry(ctx, todoNow(s, todo.ID).Supervision.parking())
		if entry == nil || entry.Count != 4 || entry.Left != 0 {
			t.Fatalf("guided parkedEntry at Count=4 = %+v, want Count=4 Left=0", entry)
		}

		// One more attempt past Count == 4 must be refused in guided mode.
		if _, err := s.toolTaskReview(ctx, "conv1", makeParkArgs(todo.ID)); err == nil {
			t.Fatal("guided allowed re-park past Count=4")
		}
	})
}

var patrolLeads = []string{"lead1", "lead2", "lead3", "lead4", "lead5"}

func patrolFixture(t *testing.T, now time.Time) (*Service, *fakeHub) {
	t.Helper()
	s, f, _, _ := newAutopullFixture(t, now.Add(-2*time.Hour), patrolLeads...)
	for i := range f.sessions["server"] {
		if c := &f.sessions["server"][i]; c.SessionID != "main1" {
			c.Status = proto.StatusWorking
		}
	}
	setSettings(t, s, func(v *Settings) { v.Leaders = append(v.Leaders, "dir_outside") })
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		clear(m)
		m["dir_outside"] = &directionowner.Direction{By: directionowner.ByUser, Name: "Outside", At: now, Outside: &directionowner.DirectionOutside{MachineID: "server", SessionID: "agent-1"}}
		for _, id := range patrolLeads {
			m[id] = &directionowner.Direction{By: directionowner.ByUser, Name: "Direction " + id, At: now}
		}
	})
	old := func(i int) time.Time { return now.Add(-time.Duration(30-i) * 24 * time.Hour) }
	for i := range 5 {
		putTestTodo(s, &Todo{ID: fmt.Sprintf("own%d", i), Title: fmt.Sprintf("Ownerless %d", i), Origin: "gone-conv", CreatedAt: old(i)})
		putTestTodo(s, &Todo{ID: fmt.Sprintf("ready%d", i), Title: fmt.Sprintf("Ready %d", i), DirectionID: patrolLeads[i], CreatedAt: now.Add(-2 * time.Hour)})
		putTestTodo(s, &Todo{ID: fmt.Sprintf("half%d", i), Title: fmt.Sprintf("Half-moved %d", i), DirectionID: "lead1", Supervision: &Supervision{Supervisor: "main1"}, CreatedAt: old(i)})
		putTestTodo(s, &Todo{ID: fmt.Sprintf("wait%d", i), Title: fmt.Sprintf("Waiting %d", i), Origin: "lead2", WaitingOn: "the vendor's reply", CreatedAt: old(i), UpdatedAt: now.Add(-8 * 24 * time.Hour)})
	}
	done, later := now.Add(-time.Hour), now.Add(24*time.Hour)
	for _, todo := range []*Todo{
		{ID: "x_personal", Title: "Left out: the owner's errand"},
		{ID: "x_marked", Title: "Left out: marked personal", Origin: "gone-conv", ItemType: db.ItemTypePersonal},
		{ID: "x_concern", Title: "Left out: a concern", Origin: "gone-conv", Kind: db.KindConcern},
		{ID: "x_done", Title: "Left out: closed", Origin: "gone-conv", DoneAt: &done},
		{ID: "x_cancelled", Title: "Left out: cancelled", Origin: "gone-conv", CancelledAt: &done},
		{ID: "x_failed", Title: "Left out: failed start", Origin: "gone-conv", StartError: "no machine"},
		{ID: "x_someday", Title: "Left out: someday", Origin: "gone-conv", SomedayUntil: &later},
		{ID: "x_main", Title: "Left out: the main conversation's", Origin: "main1"},
		{ID: "x_lead", Title: "Left out: a lead's own", Origin: "lead3", WaitingKind: "external"},
		{ID: "x_supervised", Title: "Left out: supervised", Origin: "gone-conv", Supervision: &Supervision{Supervisor: "elsewhere"}},
		{ID: "x_whole", Title: "Left out: moved whole", DirectionID: "lead1", Supervision: &Supervision{Supervisor: "lead1"}},
		{ID: "x_working", Title: "Left out: an Agent is on it", DirectionID: "lead1", Supervision: &Supervision{Supervisor: "main1"}, Agents: []TodoAgent{{MachineID: "server", SessionID: "worker9"}}},
		{ID: "x_outside", Title: "Left out: filed outside", DirectionID: "dir_outside", Supervision: &Supervision{Supervisor: "main1"}},
		{ID: "x_recent", Title: "Left out: touched this week", Origin: "lead2", WaitingKind: "external", UpdatedAt: now.Add(-6 * 24 * time.Hour)},
		{ID: "x_errand", Title: "Left out: the owner waits", WaitingOn: "a parcel", UpdatedAt: now.Add(-30 * 24 * time.Hour)},
	} {
		if todo.CreatedAt.IsZero() {
			todo.CreatedAt = now.Add(-40 * 24 * time.Hour)
		}
		if todo.UpdatedAt.IsZero() {
			todo.UpdatedAt = now.Add(-time.Hour)
		}
		putTestTodo(s, todo)
	}
	return s, f
}

func checkPatrolLines(t *testing.T, text string) {
	t.Helper()
	for _, want := range []string{
		`Ownerless to-dos (5): "Ownerless 0"; "Ownerless 1"; "Ownerless 2" (+2 more)`,
		`Starving directions (5): "`,
		`Half-moved to-dos (5): "Half-moved 0" -> "Direction lead1"; "Half-moved 1" -> "Direction lead1"; "Half-moved 2" -> "Direction lead1" (+2 more)`,
		`Waiting over 7 days (5): "Waiting 0"; "Waiting 1"; "Waiting 2" (+2 more)`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	patrol, _, _ := strings.Cut(text, "\nActive tasks")
	for _, not := range []string{"Left out", "Ownerless 3", "Half-moved 4", "Waiting 3", "own0", "half0", "wait0", "gone-conv", "Outside"} {
		if strings.Contains(patrol, not) {
			t.Fatalf("%q must not be in:\n%s", not, patrol)
		}
	}
}

func TestWorkQueuePatrolLinesCountAndNameThree(t *testing.T) {
	ctx, now := context.Background(), time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	s, f := patrolFixture(t, now)
	if got := s.autopullIdleDirectionsTick(ctx); got != 0 || f.sent() != 0 {
		t.Fatalf("the sweep woke %d conversations (%d sends), want none", got, f.sent())
	}
	lines := s.patrolWorkQueueLines(ctx, now)
	checkPatrolLines(t, strings.Join(lines, "\n"))
	reason := fmt.Sprintf("(%s)", assistantwire.SelfCheckAutopullLeaderBusy)
	if strings.Count(lines[1], reason) != 3 || strings.Count(lines[1], `"Direction lead`) != 3 || !strings.HasSuffix(lines[1], " (+2 more)") {
		t.Fatalf("starving line = %q", lines[1])
	}
	for _, line := range lines {
		if n := utf8.RuneCountInString(line); n > autonomy.PatrolLineRunes {
			t.Fatalf("patrol line has %d runes, over %d: %q", n, autonomy.PatrolLineRunes, line)
		}
	}
}

func TestWorkQueuePatrolNeverWokenDirectionCountsFromTheFirstSweep(t *testing.T) {
	ctx, now := context.Background(), time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	s, _ := patrolFixture(t, now)
	swept := now.Add(-2 * time.Hour)
	if got := s.patrolWorkQueueLines(ctx, now)[1]; got != "Starving directions: 0" {
		t.Fatalf("before any sweep: %q", got)
	}
	if got := s.autopullIdleDirectionsTick(ctx); got != 0 {
		t.Fatalf("woke %d, want 0", got)
	}
	if first := s.autopull.StatusSnapshot().FirstSweepAt(); !first.Equal(swept) {
		t.Fatalf("first sweep = %v, want %v", first, swept)
	}
	if got := s.patrolWorkQueueLines(ctx, swept.Add(50*time.Minute))[1]; got != "Starving directions: 0" {
		t.Fatalf("50m after first sweep: %q", got)
	}
	if got := s.patrolWorkQueueLines(ctx, now)[1]; !strings.HasPrefix(got, "Starving directions (5): ") {
		t.Fatalf("2h after first sweep: %q", got)
	}
	s.autopull.RecordWake("lead2", now.Add(-30*time.Minute))
	putTestTodo(s, &Todo{ID: "ready2", Title: "Ready 2", DirectionID: "lead3", CreatedAt: now.Add(-20 * time.Minute)})
	if got := s.patrolWorkQueueLines(ctx, now)[1]; !strings.HasPrefix(got, "Starving directions (3): ") || strings.Contains(got, "lead2") || strings.Contains(got, "lead3") {
		t.Fatalf("after wake and fresh todo: %q", got)
	}
	s.autopull.RecordWake("lead2", now.Add(-90*time.Minute))
	if got := s.patrolWorkQueueLines(ctx, now)[1]; !strings.HasPrefix(got, "Starving directions (4): ") {
		t.Fatalf("after old wake: %q", got)
	}
}

func TestWorkQueuePatrolLinesReachScheduledRounds(t *testing.T) {
	ctx, now := context.Background(), time.Now().UTC()
	s, _ := patrolFixture(t, now)
	s.autopull.RecordGlobalSweep(now.Add(-2*time.Hour), append([]string{}, patrolLeads...), assistantwire.SelfCheckAutopullLeaderBusy)
	s.schedule().NoteCleanRound("clean-sched", "sched_clean")
	s.schedule().SchedState().Mu.Lock()
	s.schedule().SchedState().Loaded = true
	s.schedule().SchedState().Tasks = []schedule.Task{{ID: "sched_run", Title: "Hourly patrol", RunSessionID: "iso-sched"}}
	s.schedule().SchedState().Mu.Unlock()

	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationGuided })
	for _, sid := range []string{"clean-sched", "iso-sched"} {
		if res := s.Context(ctx, ContextParams{MachineID: "server", SessionID: sid}); strings.Contains(res.Text, "<persona-work-queue>") || strings.Contains(res.Text, "Ownerless to-dos") {
			t.Fatalf("guided gave %s a work queue:\n%s", sid, res.Text)
		}
	}
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
	const openTag, closeTag = "<persona-work-queue>", "</persona-work-queue>"
	for _, sid := range []string{"clean-sched", "iso-sched"} {
		res := s.Context(ctx, ContextParams{MachineID: "server", SessionID: sid})
		start, end := strings.Index(res.Text, openTag), strings.Index(res.Text, closeTag)
		if start < 0 || end < start {
			t.Fatalf("%s got no work queue:\n%s", sid, res.Text)
		}
		block := res.Text[start : end+len(closeTag)]
		checkPatrolLines(t, block)
		if patrol, queue := strings.Index(block, "Waiting over 7 days"), strings.Index(block, "\nActive tasks"); queue < 0 || patrol > queue {
			t.Fatalf("%s: patrol lines not before queue lines:\n%s", sid, block)
		}
	}
	want := s.patrolWorkQueueLines(ctx, time.Now())
	for i := range 20 {
		id := fmt.Sprintf("stress%02d", i)
		putTestTodo(s, &Todo{ID: id, Title: strings.Repeat("VeryLongTaskTitleSegment", 6), Origin: "main1", CreatedAt: now.Add(time.Duration(i) * time.Second),
			Supervision: &Supervision{Supervisor: "main1"}, Agents: []TodoAgent{{MachineID: "box", SessionID: "s-" + id}}})
	}
	block := s.scheduledWorkQueueBlock(ctx, "clean-sched")
	if !strings.HasPrefix(block, openTag+"\n") || !strings.HasSuffix(block, "\n"+closeTag) || utf8.RuneCountInString(block) > scheduledWorkQueueMaxRunes {
		t.Fatalf("invalid truncated block (len=%d):\n%s", utf8.RuneCountInString(block), block)
	}
	for _, line := range want {
		if !strings.Contains(block, line+"\n") {
			t.Fatalf("block lost patrol line %q:\n%s", line, block)
		}
	}
	if !strings.Contains(block, "\nActive tasks (21): ") {
		t.Fatalf("queue lines lost:\n%s", block)
	}
}

func TestRetireModelLedPolicyOnStartup(t *testing.T) { // the matrix and the audit are settings.TestRetireStoredModelLed
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})
	_ = s.store().PutSetting(t.Context(), settingsKey, json.RawMessage(`{"main":"m1","orchestration_policy":" Model_Led "}`))
	if s.retireModelLedPolicy(t.Context()); s.view(t.Context(), false).OrchestrationPolicyNotice != "model_led_retired" || s.settings(t.Context()).OrchestrationPolicy != orchestrationGuided {
		t.Fatal("starting did not move the stored model_led to guided with the view's notice")
	}
}

func TestReworkEscalationSettingBoundToPersonaSettings(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t, newFakeHub().withMachine())

	found := false
	for _, o := range s.managedOwnSettings(ctx) {
		if o.Key == "assistant.rework_escalation" {
			found = true
		}
	}
	if !found {
		t.Fatal("assistant.rework_escalation is not offered by persona_settings list")
	}

	setting, ok, err := s.lookupManagedOwnSetting(ctx, "assistant.rework_escalation")
	if err != nil || !ok {
		t.Fatalf("lookup managed setting: ok=%v err=%v", ok, err)
	}
	if got, err := setting.get(ctx); err != nil || got != "{}" {
		t.Fatalf("default get = %q, %v; want {}", got, err)
	}

	r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(`{"action":"get","key":"assistant.rework_escalation"}`), MachineID: "server", SessionID: "c1"})
	if r.IsError || len(r.Content) != 1 || strings.TrimSpace(r.Content[0].Text) != "{}" {
		t.Fatalf("tool get: isErr=%v content=%+v", r.IsError, r.Content)
	}

	if _, err := setting.set(ctx, json.RawMessage(`{"enabled":true,"ladders":{"dev":["nope"]}}`)); err == nil {
		t.Fatal("invalid ladder cell accepted")
	}
	if _, err := setting.set(ctx, json.RawMessage(`{"top_action":"explode"}`)); err == nil {
		t.Fatal("invalid top_action accepted")
	}

	proposal, err := setting.set(ctx, json.RawMessage(`{"enabled":true}`))
	if err != nil {
		t.Fatalf("prepare enable: %v", err)
	}
	if proposal.apply == nil {
		t.Fatal("enable proposal has no apply")
	}
	if _, err := proposal.apply(ctx); err != nil {
		t.Fatalf("apply enable: %v", err)
	}

	got, err := setting.get(ctx)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(got), &doc); err != nil || doc["enabled"] != true {
		t.Fatalf("read-back document = %q err=%v", got, err)
	}

	cfg, err := reworkescalation.Load(ctx, s.store())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Enabled() {
		t.Fatal("stored document did not resolve to enabled")
	}
	if want := []string{"retry", "next", "stay"}; strings.Join(cfg.Ladder("dev"), ",") != strings.Join(want, ",") {
		t.Fatalf("default ladder = %v, want %v", cfg.Ladder("dev"), want)
	}

	same, err := setting.set(ctx, json.RawMessage(`{"enabled":true,"idle_failure":true}`))
	if err != nil {
		t.Fatalf("equal document prepare: %v", err)
	}
	if same.apply != nil {
		t.Fatal("semantically equal document produced a change proposal")
	}

	off, err := setting.set(ctx, json.RawMessage(`{"enabled":false}`))
	if err != nil || off.apply == nil {
		t.Fatalf("prepare disable: %v proposal=%+v", err, off)
	}
	if _, err := off.apply(ctx); err != nil {
		t.Fatalf("apply disable: %v", err)
	}
	cfg, err = reworkescalation.Load(ctx, s.store())
	if err != nil || cfg.Enabled() {
		t.Fatalf("after disable enabled=%v err=%v", cfg.Enabled(), err)
	}
}

func TestReworkEscalationSettingStorelessGet(t *testing.T) {
	ctx := context.Background()
	s := newStorelessService(t, newFakeHub().withMachine())
	setting, ok, err := s.lookupManagedOwnSetting(ctx, "assistant.rework_escalation")
	if err != nil || !ok {
		t.Fatalf("storeless lookup: ok=%v err=%v", ok, err)
	}
	if got, err := setting.get(ctx); err != nil || got != "{}" {
		t.Fatalf("storeless get = %q, %v; want {}", got, err)
	}
}
