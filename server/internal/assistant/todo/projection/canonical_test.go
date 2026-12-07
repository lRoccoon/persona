package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/state"
	"github.com/nwverse/persona/server/internal/assistant/todo/state/stateadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCanonicalPlacementIgnoresConflictingRuntimeFacts(t *testing.T) {
	var completion state.LegacyCompletion
	var activity state.LegacyActivity
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	canWait, cannotWait := true, false
	cases := []struct {
		record  stateadapt.Record
		section string
		phase   assistantwire.TodoPhase
	}{
		{stateadapt.Record{Lifecycle: "open", ExecutionState: "idle"}, "todo", "todo"},
		{stateadapt.Record{Lifecycle: "open", ExecutionState: "queued"}, "todo", "todo"},
		{stateadapt.Record{Lifecycle: "open", ExecutionState: "running"}, "working", "working"},
		{stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_agent_input", AskID: "card", WaitActor: "supervisor"}, "working", "working"},
		{stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_agent_input", AskID: "card", WaitActor: "owner"}, "needs_you", "needs_you"},
		{stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: "round", CanWait: &canWait}, "needs_you", "needs_you"},
		{stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: "round", CanWait: &cannotWait}, "needs_you", "needs_you"},
		{stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_external", WaitSource: "pull_request", WaitReference: "https://github.com/example/repo/pull/123", Wake: "on_event"}, "waiting", "waiting"},
		{stateadapt.Record{Lifecycle: "open", ExecutionState: "needs_review"}, "pending_review", "working"},
		{stateadapt.Record{Lifecycle: "open", ExecutionState: "start_failed"}, "needs_you", "needs_you"},
		{stateadapt.Record{Lifecycle: "someday", ExecutionState: "running"}, "someday", "someday"},
		{stateadapt.Record{Lifecycle: "delivered", ExecutionState: "idle"}, "done", "done"},
		{stateadapt.Record{Lifecycle: "closed", CloseReason: "accepted", ExecutionState: "idle"}, "done", "done"},
		{stateadapt.Record{Lifecycle: "cancelled", ExecutionState: "running"}, "cancelled", "done"},
	}
	for _, tc := range cases {
		t.Run(tc.record.Lifecycle+"/"+tc.record.ExecutionState+"/"+tc.section, func(t *testing.T) {
			snapshot, err := stateadapt.Restore(tc.record, completion, activity)
			if err != nil {
				t.Fatal(err)
			}
			canonical := stateadapt.DisplayOf(snapshot)
			f := Facts{
				ID: "todo_subject", CreatedAt: now, UpdatedAt: now, TodosV2: true, Canonical: &canonical,
				Agents:   []Agent{{MachineID: "computer", SessionID: "agent"}},
				Sessions: []proto.Session{{MachineID: "computer", SessionID: "agent", Status: proto.StatusWorking}},
				Ask:      &Ask{Outcome: outcomeDecide, AskedAt: now.Add(-time.Hour), Question: "A stale question"},
				Steps:    []Facts{{ID: "todo_child", StartError: "A child failed", CreatedAt: now, UpdatedAt: now}},
			}
			view, _ := ViewsAndWaits([]Facts{f, {ID: "todo_child", PartOf: f.ID, StartError: "A child failed", CreatedAt: now, UpdatedAt: now}}, now)
			placement := place(&f, now)
			if placement.boardSection != tc.section || view[0].Phase != tc.phase || len(view[0].Asks) != 0 {
				t.Fatalf("board section = %q, view = %+v, want %q/%q with no stale action", placement.boardSection, view[0], tc.section, tc.phase)
			}
			if tc.record.Lifecycle == "open" && tc.record.ExecutionState == "queued" &&
				(view[0].Reason != assistantwire.TodoReasonQueued || view[0].Section != assistantwire.TodoListSectionTodo || !view[0].Inactive.IsZero()) {
				t.Fatalf("queued work must be distinct from idle and running: %+v", view[0])
			}
		})
	}
}

func TestCanonicalUnseenCompletionAndOwnerDecision(t *testing.T) {
	var noCompletion state.LegacyCompletion
	var noActivity state.LegacyActivity
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	completedAt := now.Add(-time.Hour)
	accepted, err := stateadapt.Restore(stateadapt.Record{}, state.ParseLegacyCompletion(true, "review", false, ""), noActivity)
	if err != nil {
		t.Fatal(err)
	}
	unread := stateadapt.DisplayOf(accepted)
	canWait := false
	askedAt := now.Add(-time.Minute)
	askID := DecisionAskID(askedAt)
	waiting, err := stateadapt.Restore(stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: askID, CanWait: &canWait},
		noCompletion, noActivity)
	if err != nil {
		t.Fatal(err)
	}
	decision := stateadapt.DisplayOf(waiting)
	facts := []Facts{
		{ID: "todo_completed", CreatedAt: completedAt, UpdatedAt: completedAt, DoneAt: &completedAt, DoneBy: "review",
			TodosV2: true, Canonical: &unread, Supervision: &Supervision{State: reviewAccepted}},
		{ID: "todo_decision", CreatedAt: completedAt, UpdatedAt: askedAt, TodosV2: true, Canonical: &decision,
			Supervision: &Supervision{State: reviewNeedsUser},
			Ask:         &Ask{AskedAt: askedAt, Outcome: outcomeDecide, Question: "Which date works?", Verdict: "Confirm the workshop date"}},
	}
	project := func(at time.Time) ([]assistantwire.TodoSummary, []string) {
		views, sections := make([]assistantwire.TodoSummary, len(facts)), make([]string, len(facts))
		VisitRows(facts, at, func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
			views[i], sections[i] = v, section
		})
		return views, sections
	}
	decides := func(at time.Time, views []assistantwire.TodoSummary, sections []string) {
		t.Helper()
		if v := views[1]; sections[1] != "needs_you" || v.Section != assistantwire.TodoListSectionNeedsYou ||
			v.Reason != assistantwire.TodoReasonOwnerDecides || len(v.Asks) != 1 || v.Asks[0].ID != askID {
			t.Fatalf("at %s: owner decision = %s/%+v, want needs_you/owner_decides with ask %q", at, sections[1], v, askID)
		}
		if got := Counts(facts, views).NeedsYou; got != 1 {
			t.Fatalf("at %s: needs_you count = %d, want 1: only the decision waits on the owner", at, got)
		}
	}

	views, sections := project(now)
	if v := views[0]; sections[0] != "done" || v.Phase != assistantwire.TodoPhaseDone ||
		v.Section != assistantwire.TodoListSectionJustFinished || v.Reason != assistantwire.TodoReasonClosedUnseen ||
		v.Line == nil || v.Line.Key != string(assistantwire.TodoLineKeyCompleted) || v.Line.Args["by"] != "review" ||
		v.Seen || len(v.Asks) != 0 || !v.NextChangeAt.Equal(completedAt.Add(24*time.Hour)) {
		t.Fatalf("unseen completion = %s/%+v, want board done, list just_finished/closed_unseen until %s with no asks",
			sections[0], v, completedAt.Add(24*time.Hour))
	}
	decides(now, views, sections)
	if got := Counts(facts, views).Sections.Of(assistantwire.TodoListSectionJustFinished); got != 1 {
		t.Fatalf("just_finished count = %d, want 1", got)
	}

	// A day after the completion, the unseen delivery is Done with how it ended, and nothing else moves.
	later := completedAt.Add(24 * time.Hour)
	views, sections = project(later)
	if v := views[0]; sections[0] != "done" || v.Phase != assistantwire.TodoPhaseDone ||
		v.Section != assistantwire.TodoListSectionDone || v.Reason != assistantwire.TodoReasonCompleted ||
		v.Seen || !v.NextChangeAt.IsZero() {
		t.Fatalf("day-old unseen completion = %s/%+v, want done/completed with no next change", sections[0], v)
	}
	decides(later, views, sections)

	// Seen within the day, before the stored lifecycle catches up, it is Done at once.
	seenAt := now.Add(-time.Minute)
	facts[0].SeenAt = &seenAt
	views, sections = project(now)
	if v := views[0]; sections[0] != "done" || v.Section != assistantwire.TodoListSectionDone || !v.Seen {
		t.Fatalf("seen completion = %s/%+v, want done and seen", sections[0], v)
	}
	decides(now, views, sections)
}

func TestCanonicalIdleReadsOnlyActiveBlocker(t *testing.T) {
	var completion state.LegacyCompletion
	var activity state.LegacyActivity
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	snapshot, err := stateadapt.Restore(stateadapt.Record{Lifecycle: "open", ExecutionState: "idle"}, completion, activity)
	if err != nil {
		t.Fatal(err)
	}
	canonical := stateadapt.DisplayOf(snapshot)
	f := Facts{Canonical: &canonical, CreatedAt: now, UpdatedAt: now,
		ActiveBlockers: []assistantwire.TodoActiveBlocker{
			{Kind: assistantwire.TodoActiveBlockerKindExternalPr, TargetRef: "https://github.com/example/other/pull/123", State: assistantwire.TodoBlockerStateResolved},
			{Kind: assistantwire.TodoActiveBlockerKindExternalPr, TargetRef: "https://github.com/example/target/pull/123", State: assistantwire.TodoBlockerStateActive},
		},
	}
	p := place(&f, now)
	if p.boardSection != "waiting" || p.wait == nil || p.wait.URL != f.ActiveBlockers[1].TargetRef {
		t.Fatalf("placement = %+v, wait = %+v", p, p.wait)
	}
}

func TestCanonicalIdleKeepsExternalRunPresentation(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	f := Facts{TodosV2: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now, Canonical: &assistantwire.TodoDisplayState{
		Section: "todo", Lifecycle: "open", ExecutionState: "idle",
	}}
	f.ExternalRun = &assistantwire.TodoExternalRun{Source: "workflow", RunID: "run-1", UpdatedAt: now, Summary: "Checks"}
	for _, tc := range []struct {
		status       assistantwire.TodoExternalRunStatus
		phase        assistantwire.TodoPhase
		boardSection string
	}{
		{assistantwire.TodoExternalRunStatusRunning, assistantwire.TodoPhaseWorking, "working"},
		{assistantwire.TodoExternalRunStatusWaiting, assistantwire.TodoPhaseNeedsYou, "needs_you"},
		{assistantwire.TodoExternalRunStatusDone, assistantwire.TodoPhaseReady, "pending_review"},
		{assistantwire.TodoExternalRunStatusFailed, assistantwire.TodoPhaseTodo, "todo"},
	} {
		f.ExternalRun.Status = tc.status
		p := place(&f, now)
		if p.Phase != tc.phase || p.boardSection != tc.boardSection {
			t.Fatalf("%s: phase=%q section=%q, want %q/%q", tc.status, p.Phase, p.boardSection, tc.phase, tc.boardSection)
		}
	}
}

func TestCanonicalParentRollsUpWorkingAndWaitingSteps(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	idleCanonical := func() *assistantwire.TodoDisplayState {
		return &assistantwire.TodoDisplayState{Section: "todo", Lifecycle: "open", ExecutionState: "idle"}
	}
	runningCanonical := &assistantwire.TodoDisplayState{Section: "working", Lifecycle: "open", ExecutionState: "running"}
	waitingCanonical := &assistantwire.TodoDisplayState{Section: "waiting", Lifecycle: "open", ExecutionState: "waiting_external"}
	needsYouCanonical := &assistantwire.TodoDisplayState{Section: "needs_you", Lifecycle: "open", ExecutionState: "start_failed"}

	t.Run("working child lifts open idle parent out of todo", func(t *testing.T) {
		parent := Facts{
			ID: "todo_parent", Title: "Parent goal", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour),
			TodosV2: true, Canonical: idleCanonical(),
		}
		child := Facts{
			ID: "todo_child_work", Title: "Server contract", PartOf: parent.ID,
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now, TodosV2: true, Canonical: runningCanonical,
			Agents:   []Agent{{MachineID: "box", SessionID: "run-1"}},
			Sessions: []proto.Session{{MachineID: "box", SessionID: "run-1", Status: proto.StatusWorking, State: proto.StateWorking, Activity: "Running tests", UpdatedAt: now}},
		}
		views, _ := ViewsAndWaits([]Facts{parent, child}, now)
		if views[0].Phase != assistantwire.TodoPhaseWorking || views[0].Section != assistantwire.TodoListSectionWorking {
			t.Fatalf("parent view = %+v, want working/working", views[0])
		}
		if views[0].Steps == nil || views[0].Steps.Total != 1 || views[0].Steps.Done != 0 {
			t.Fatalf("parent steps = %+v, want 0/1", views[0].Steps)
		}
		if views[0].Line == nil || views[0].Line.Args["step"] != child.Title {
			t.Fatalf("parent line = %+v, want step=%q", views[0].Line, child.Title)
		}
		if !views[0].Inactive.IsZero() {
			t.Fatalf("active parent should not be inactive: %+v", views[0])
		}
		counts := Counts([]Facts{parent, child}, views)
		if counts.InProgress != 1 || counts.Sections.Of(assistantwire.TodoListSectionTodo) != 0 || counts.Open != 1 {
			t.Fatalf("counts = %+v, want in_progress=1 todo=0 open=1", counts)
		}
	})

	t.Run("working child takes priority over waiting sibling", func(t *testing.T) {
		parent := Facts{ID: "todo_parent", Title: "Parent goal", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now, TodosV2: true, Canonical: idleCanonical()}
		waitingChild := Facts{
			ID: "todo_child_wait", Title: "Waiting PR", PartOf: parent.ID,
			CreatedAt: now.Add(-90 * time.Minute), UpdatedAt: now, TodosV2: true, Canonical: waitingCanonical,
			ActiveBlockers: []assistantwire.TodoActiveBlocker{{
				Kind: assistantwire.TodoActiveBlockerKindExternalPr, TargetRef: "https://github.com/example/repo/pull/9", State: assistantwire.TodoBlockerStateActive,
			}},
		}
		workingChild := Facts{
			ID: "todo_child_run", Title: "Active fix", PartOf: parent.ID,
			CreatedAt: now.Add(-30 * time.Minute), UpdatedAt: now, TodosV2: true, Canonical: runningCanonical,
			Agents:   []Agent{{MachineID: "box", SessionID: "run-2"}},
			Sessions: []proto.Session{{MachineID: "box", SessionID: "run-2", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now}},
		}
		views, _ := ViewsAndWaits([]Facts{parent, waitingChild, workingChild}, now)
		if views[0].Phase != assistantwire.TodoPhaseWorking || views[0].Section != assistantwire.TodoListSectionWorking {
			t.Fatalf("parent view = %+v, want working over waiting", views[0])
		}
	})

	t.Run("waiting child lifts open idle parent to waiting with step attribution", func(t *testing.T) {
		parent := Facts{ID: "todo_parent", Title: "Parent goal", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now, TodosV2: true, Canonical: idleCanonical()}
		waitingChild := Facts{
			ID: "todo_child_wait", Title: "Waiting PR", PartOf: parent.ID,
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now, TodosV2: true, Canonical: waitingCanonical,
			ActiveBlockers: []assistantwire.TodoActiveBlocker{{
				Kind: assistantwire.TodoActiveBlockerKindExternalPr, TargetRef: "https://github.com/example/repo/pull/9", State: assistantwire.TodoBlockerStateActive,
			}},
		}
		views, waits := ViewsAndWaits([]Facts{parent, waitingChild}, now)
		if views[0].Phase != assistantwire.TodoPhaseWaiting || views[0].Section != assistantwire.TodoListSectionWaiting {
			t.Fatalf("parent view = %+v, want waiting/waiting", views[0])
		}
		if waits[0] == nil || waits[0].Step != waitingChild.Title {
			t.Fatalf("parent wait = %+v, want step=%q", waits[0], waitingChild.Title)
		}
	})

	t.Run("needs_you child surfaces on its own and closed or someday parent stays put", func(t *testing.T) {
		parent := Facts{ID: "todo_parent", Title: "Parent goal", CreatedAt: now, UpdatedAt: now, TodosV2: true, Canonical: idleCanonical()}
		needsYouChild := Facts{ID: "todo_child_ask", Title: "Failed step", PartOf: parent.ID, CreatedAt: now, UpdatedAt: now, TodosV2: true, Canonical: needsYouCanonical, StartError: "boom"}
		views, _ := ViewsAndWaits([]Facts{parent, needsYouChild}, now)
		if views[0].Phase != assistantwire.TodoPhaseTodo || len(views[0].Asks) != 0 {
			t.Fatalf("canonical parent absorbed needs_you step: %+v", views[0])
		}

		somedayParent := Facts{
			ID: "todo_someday", Title: "Later goal", CreatedAt: now, UpdatedAt: now, TodosV2: true,
			Canonical: &assistantwire.TodoDisplayState{Section: "someday", Lifecycle: "someday", ExecutionState: "idle"},
		}
		workingChild := Facts{ID: "todo_child_run", Title: "Active fix", PartOf: somedayParent.ID, CreatedAt: now, UpdatedAt: now, TodosV2: true, Canonical: runningCanonical}
		somedayViews, _ := ViewsAndWaits([]Facts{somedayParent, workingChild}, now)
		if somedayViews[0].Phase != assistantwire.TodoPhaseSomeday {
			t.Fatalf("someday parent changed phase: %+v", somedayViews[0])
		}
	})
}

func TestCanonicalStartFailedRespectsSupersededSupervisedAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	failedCanonical := func() *assistantwire.TodoDisplayState {
		return &assistantwire.TodoDisplayState{Section: "needs_you", Lifecycle: "open", ExecutionState: "start_failed"}
	}
	runningCanonical := &assistantwire.TodoDisplayState{Section: "working", Lifecycle: "open", ExecutionState: "running"}

	t.Run("superseded by active canonical replacement", func(t *testing.T) {
		failedAt := now.Add(-2 * time.Hour)
		failed := Facts{
			ID: "todo_failed", Title: "Fix payment retry #888", Origin: "conv_main",
			CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "box offline",
			TodosV2: true, Canonical: failedCanonical(),
		}
		active := Facts{
			ID: "todo_active", Title: "Fix payment retry #888", Origin: "conv_main",
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-10 * time.Minute),
			TodosV2: true, Canonical: runningCanonical,
		}
		facts := []Facts{failed, active}
		views := make([]assistantwire.TodoSummary, len(facts))
		sections := make([]string, len(facts))
		VisitRows(facts, now, func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
			views[i], sections[i] = v, section
		})
		if sections[0] != "done" || views[0].Phase != assistantwire.TodoPhaseDone || views[0].Section != assistantwire.TodoListSectionDone ||
			views[0].Reason != assistantwire.TodoReasonSuperseded || len(views[0].Asks) != 0 {
			t.Fatalf("superseded canonical failed start = %s/%+v, want done/superseded with no asks", sections[0], views[0])
		}
		if views[0].Line == nil || views[0].Line.Key != string(assistantwire.TodoLineKeySuperseded) ||
			views[0].Line.Args["todo_id"] != active.ID || views[0].Line.Args["todo_title"] != active.Title {
			t.Fatalf("superseded line = %+v, want todo_id=%q todo_title=%q", views[0].Line, active.ID, active.Title)
		}
		if c := Counts(facts, views); c.NeedsYou != 0 || c.Open != 1 {
			t.Fatalf("counts = %+v, want needs_you=0 open=1", c)
		}
	})

	t.Run("supervised failed start stays working within 48h", func(t *testing.T) {
		failedAt := now.Add(-time.Hour)
		failed := Facts{
			ID: "todo_sup_fail", Title: "Supervised task", Origin: "conv_main",
			CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "box offline",
			Supervision: &Supervision{Supervisor: "conv_main"},
			TodosV2:     true, Canonical: failedCanonical(),
		}
		var gotView assistantwire.TodoSummary
		var gotSection string
		VisitRows([]Facts{failed}, now, func(_ int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
			gotView, gotSection = v, section
		})
		if gotSection != "working" || gotView.Phase != assistantwire.TodoPhaseWorking ||
			gotView.Section != assistantwire.TodoListSectionWorking || gotView.Reason != assistantwire.TodoReasonPersonaWorking ||
			len(gotView.Asks) != 0 || !gotView.NextChangeAt.Equal(failedAt.Add(failedStartFor)) {
			t.Fatalf("supervised canonical start_failed = %s/%+v, want working/persona_working until %s", gotSection, gotView, failedAt.Add(failedStartFor))
		}
	})

	t.Run("expired 48h failed start leaves needs_you", func(t *testing.T) {
		failedAt := now.Add(-49 * time.Hour)
		failed := Facts{
			ID: "todo_old_fail", Title: "Old failed task", Origin: "conv_main",
			CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "box offline",
			TodosV2: true, Canonical: failedCanonical(),
		}
		var gotView assistantwire.TodoSummary
		var gotSection string
		VisitRows([]Facts{failed}, now, func(_ int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
			gotView, gotSection = v, section
		})
		if gotSection != "todo" || gotView.Phase != assistantwire.TodoPhaseTodo ||
			gotView.Section != assistantwire.TodoListSectionTodo || gotView.Reason != assistantwire.TodoReasonRest ||
			len(gotView.Asks) != 0 || gotView.Inactive.IsZero() {
			t.Fatalf("expired canonical start_failed = %s/%+v, want todo/rest inactive with no asks", gotSection, gotView)
		}

		until := now.Add(24 * time.Hour)
		failed.SomedayUntil = &until
		VisitRows([]Facts{failed}, now, func(_ int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
			gotView, gotSection = v, section
		})
		if gotSection != "someday" || gotView.Section != assistantwire.TodoListSectionSomeday || !gotView.NextChangeAt.Equal(until) {
			t.Fatalf("expired someday canonical start_failed = %s/%+v, want someday until %s", gotSection, gotView, until)
		}
	})

	t.Run("fresh unsupervised failed start stays needs_you with retry and 48h boundary", func(t *testing.T) {
		failedAt := now.Add(-time.Hour)
		failed := Facts{
			ID: "todo_fresh_fail", Title: "Fresh failed task", Origin: "conv_main",
			CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "box offline",
			TodosV2: true, Canonical: failedCanonical(),
		}
		v := Views([]Facts{failed}, now)[0]
		if v.Section != assistantwire.TodoListSectionNeedsYou || v.Reason != assistantwire.TodoReasonFailedStart ||
			len(v.Asks) != 1 || v.Asks[0].Kind != assistantwire.OwnerAskKindRetry ||
			!v.NextChangeAt.Equal(failedAt.Add(failedStartFor)) {
			t.Fatalf("fresh canonical start_failed = %+v", v)
		}
	})

	t.Run("superseded canonical failed child counts as done on parent", func(t *testing.T) {
		failedAt := now.Add(-time.Hour)
		parent := Facts{
			ID: "todo_p", Title: "Parent", CreatedAt: failedAt, UpdatedAt: failedAt,
			TodosV2: true, Canonical: &assistantwire.TodoDisplayState{Section: "todo", Lifecycle: "open", ExecutionState: "idle"},
		}
		failedChild := Facts{
			ID: "todo_c1", Title: "Deploy billing worker", PartOf: parent.ID,
			CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "box offline",
			TodosV2: true, Canonical: failedCanonical(),
		}
		activeChild := Facts{
			ID: "todo_c2", Title: "Deploy billing worker", PartOf: parent.ID,
			CreatedAt: now.Add(-30 * time.Minute), UpdatedAt: now,
			TodosV2: true, Canonical: runningCanonical,
		}
		views := Views([]Facts{parent, failedChild, activeChild}, now)
		if views[0].Steps == nil || views[0].Steps.Total != 2 || views[0].Steps.Done != 1 {
			t.Fatalf("parent steps = %+v, want 1/2 (superseded child done)", views[0].Steps)
		}
		if views[1].Reason != assistantwire.TodoReasonSuperseded {
			t.Fatalf("superseded child = %+v", views[1])
		}
	})

	t.Run("superseded canonical start_failed deferred to someday renders as done", func(t *testing.T) {
		failedAt := now.Add(-2 * time.Hour)
		until := now.Add(24 * time.Hour)
		somedayFailed := Facts{
			ID: "todo_someday_fail", Title: "Deploy billing worker", Origin: "conv_main",
			CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "box offline",
			SomedayUntil: &until, TodosV2: true,
			Canonical: &assistantwire.TodoDisplayState{Section: "someday", Lifecycle: "someday", ExecutionState: "start_failed"},
		}
		finished := Facts{
			ID: "todo_done_billing", Title: "Deploy billing worker",
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now, DoneAt: &now, DoneBy: "agent",
			TodosV2: true, Canonical: &assistantwire.TodoDisplayState{Section: "done", Lifecycle: "closed", ExecutionState: "idle"},
		}
		var gotView assistantwire.TodoSummary
		var gotSection string
		VisitRows([]Facts{somedayFailed, finished}, now, func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
			if i == 0 {
				gotView, gotSection = v, section
			}
		})
		if gotSection != "done" || gotView.Phase != assistantwire.TodoPhaseDone ||
			gotView.Section != assistantwire.TodoListSectionDone || gotView.Reason != assistantwire.TodoReasonSuperseded ||
			gotView.Line == nil || gotView.Line.Key != string(assistantwire.TodoLineKeySuperseded) ||
			gotView.Line.Args["todo_id"] != finished.ID || len(gotView.Asks) != 0 {
			t.Fatalf("superseded someday start_failed (finished cover) = %s/%+v (line %+v)", gotSection, gotView, gotView.Line)
		}

		active := Facts{
			ID: "todo_active_billing", Title: "Deploy billing worker",
			CreatedAt: now.Add(-30 * time.Minute), UpdatedAt: now,
			TodosV2: true, Canonical: runningCanonical,
		}
		VisitRows([]Facts{somedayFailed, active}, now, func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
			if i == 0 {
				gotView, gotSection = v, section
			}
		})
		if gotSection != "done" || gotView.Section != assistantwire.TodoListSectionDone ||
			gotView.Reason != assistantwire.TodoReasonSuperseded || gotView.Line == nil ||
			gotView.Line.Args["todo_id"] != active.ID {
			t.Fatalf("superseded someday start_failed (active cover) = %s/%+v (line %+v)", gotSection, gotView, gotView.Line)
		}
	})
}
