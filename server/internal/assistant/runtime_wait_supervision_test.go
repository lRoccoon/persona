package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func runtimeWaitFixture(t *testing.T) (*Service, *fakeHub, Todo, proto.Session, time.Time) {
	t.Helper()
	s, f, task, worker, now := automaticFixture(t, "")
	s.todos.mu.Lock()
	s.todos.activeBySession = map[[2]string]string{{worker.MachineID, worker.SessionID}: task.ID}
	s.todos.todos[task.ID].Agents[0].LinkedAt = now.Add(-2 * time.Hour)
	s.todos.mu.Unlock()
	return s, f, task, worker, now
}

func TestRuntimeSupervisorHandoffWakesImmediately(t *testing.T) {
	for _, tc := range []struct{ name, ref, reason string }{
		{"handoff file", "/tmp/handoff.md", "等主管启动下一轮执行"}, // i18n-ignore: reproduces a localized Agent input.
		{"supervisor reference", "conv1", "The next worker needs to be started"},
		{"supervisor link", "https://example.org/persona/conv1", "The next worker needs to be started"},
		{"plain English", "/tmp/handoff.md", "The supervisor needs to start the next worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task, c, now := runtimeWaitFixture(t)
			c.Status, c.State = proto.StatusWorking, proto.StateWorking
			f.setSessions(c.MachineID, c)
			s.noReportHold = false
			s.signal(superviseSignal{Todo: task.ID, Kind: sigReport, Report: upReportBlocked,
				Key: "prior-blocker", At: now, NotBefore: now.Add(time.Minute)})
			raw, err := json.Marshal(map[string]any{
				"kind": "progress", "text": "The handoff is ready.", "phase": "waiting",
				"wait_state": assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
					Target: assistantwire.TaskWaitTarget{Ref: tc.ref}, Reason: tc.reason},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, raw, now); err != nil {
				t.Fatal(err)
			}
			got := todoNow(s, task.ID)
			if got.WaitState != nil || got.Supervision.parking() != nil {
				t.Fatal("supervisor handoff was left in an external wait")
			}
			s.supervise.mu.Lock()
			g := s.supervise.pending[task.ID+"|"+sigReport+":"+upReportBlocked]
			s.supervise.mu.Unlock()
			if g.Report != upReportBlocked || !g.immediate() || !g.NotBefore.IsZero() || !strings.Contains(g.Detail, tc.reason) {
				t.Fatalf("no immediate actionable supervisor report: %+v", g)
			}
			to := s.routeTo(t.Context(), s.settings(t.Context()), g, func(string) bool { return true })
			if to != task.Supervision.Supervisor {
				t.Fatalf("report route = %q, want %q", to, task.Supervision.Supervisor)
			}
		})
	}
}

func TestDoneWithUnobservedExternalWaitWakesSupervisor(t *testing.T) {
	for _, deadline := range []time.Duration{0, time.Hour} {
		t.Run(deadline.String(), func(t *testing.T) {
			s, f, task := newSupervisedService(t)
			holdDigest(s)
			s.noReportHold = false
			agentTurn(s, f, proto.StatusWorking, "", 0)
			const ref, reason, result = "https://console.example.com/", "Optional manual follow-up", "Checks passed."
			wait := assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
				Target: assistantwire.TaskWaitTarget{Ref: ref}, Reason: reason}
			if deadline != 0 {
				wait.Until = time.Now().Add(deadline)
			}
			a := task.Agents[0]
			raw, _ := json.Marshal(map[string]any{"kind": "done", "phase": "waiting", "text": result, "wait_state": wait,
				"criteria": []map[string]any{
					{"number": 1, "state": "met", "evidence": "Verified the PR merge."},
					{"number": 2, "state": "met", "evidence": "Verified both screenshots."},
				}})
			if _, err := s.reportToSupervisor(t.Context(), a.MachineID, a.SessionID, raw, time.Now()); err != nil {
				t.Fatal(err)
			}
			cur := todoNow(s, task.ID)
			if cur.Phase != assistantwire.TaskPhaseDone || cur.WaitState != nil || cur.runtimeBlock != nil {
				t.Fatalf("done report entered a wait: phase=%s wait=%+v block=%+v", cur.Phase, cur.WaitState, cur.runtimeBlock)
			}

			f.setItems(turnPage("done-turn", result, true)...)
			agentTurn(s, f, proto.StatusDone, result, 0)
			waitFor(t, "review signal", func() bool { return pendingReviewSignal(s, task.ID) })
			cur = todoNow(s, task.ID)
			if cur.Supervision.state(cur) != reviewPending || cur.Supervision.parking() != nil {
				t.Fatalf("expected supervisor review after stop, got %+v", cur.Supervision)
			}
			releaseDigest(s)
			waitFor(t, "review with the done report", func() bool {
				msg := strings.Join(supervisionTo(f, task.Supervision.Supervisor, sigReview), "\n")
				return strings.Contains(msg, "review+report") && strings.Contains(msg, result) &&
					strings.Contains(msg, ref) && strings.Contains(msg, reason)
			})
		})
	}
}

func TestDoneWithObservedExternalWaitKeepsWaiting(t *testing.T) {
	const pr = "https://github.com/example/app/pull/12"
	commit := strings.Repeat("a", 40)
	for _, tc := range []struct{ name, ref, reason, boundPR string }{
		{"bound PR", pr, "Wait for the PR to merge", pr},
		{"issue", "https://github.com/example/app/issues/42", "Wait for the issue to close", ""},
		{"deployment", commit, "Wait for local_hub deployment of nwverse/persona to contain commit " + commit, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, task, c, now := runtimeWaitFixture(t)
			if tc.boundPR != "" {
				s.setTaskStage(t.Context(), task.ID, "develop", tc.boundPR)
			}
			wait := assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
				Target: assistantwire.TaskWaitTarget{Ref: tc.ref}, Reason: tc.reason}
			raw, _ := json.Marshal(map[string]any{"kind": "done", "phase": "waiting", "text": "My part is done.", "wait_state": wait})
			if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, raw, now); err != nil {
				t.Fatal(err)
			}
			got := todoNow(s, task.ID)
			if got.Phase != assistantwire.TaskPhaseWaiting || got.WaitState == nil || *got.WaitState != wait {
				t.Fatalf("observed wait changed: phase=%s wait=%+v", got.Phase, got.WaitState)
			}
			if park, ok := runtimeCloseoutPark(got, now); !ok || park.Evidence.Target != wait.Target.Ref {
				t.Fatalf("observed wait cannot park: %+v", park)
			}
		})
	}
}

func TestDoneWithUnobservedExternalWaitCannotBackfillPark(t *testing.T) {
	s, _, task, c, now := runtimeWaitFixture(t)
	wait := assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
		Target: assistantwire.TaskWaitTarget{Ref: "https://console.example.com/"}, Reason: "Manual follow-up", Until: now.Add(time.Hour)}
	raw, _ := json.Marshal(map[string]any{"kind": "progress", "phase": "waiting", "text": "Waiting for verification.", "wait_state": wait})
	if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, raw, now); err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, task.ID)
	if _, ok := runtimeCloseoutPark(got, now); !ok {
		t.Fatal("expected the timer-only progress wait to qualify for parking")
	}
	s.noteProgress(t.Context(), task.ID, TaskProgress{Kind: upReportDone, At: now})
	got = todoNow(s, task.ID)
	if park, ok := runtimeCloseoutPark(got, now); ok {
		t.Fatalf("legacy done report qualified for parking: %+v", park)
	}
	if _, changed := s.backfillCloseout(t.Context(), got, machineSessions{c.MachineID: {list: []proto.Session{c}}}, now); changed {
		t.Fatal("backfill admitted a legacy done report with a timer-only wait")
	}
}

func TestDoneWithObservedExternalWaitBindsDeliveryPRChecks(t *testing.T) {
	st := newMemRepoStore()
	s, _, task := newSupervisedServiceOn(t, st)
	holdDigest(s)
	ctx := t.Context()
	const pr = "https://github.com/example/app/pull/12"
	if _, err := st.SetTodoRepositoryLinks(ctx, task.ID, "repo_example_app", repository.LinksInput{
		Links: []repository.LinkInput{{URL: pr, Role: repository.LinkRoleDelivery}},
	}); err != nil {
		t.Fatal(err)
	}
	const checks = pr + "/checks?check_run_id=42"
	now := time.Now()
	wait := assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Until: now.Add(time.Hour),
		Target: assistantwire.TaskWaitTarget{Ref: checks}, Reason: "Wait for the checks to finish"}
	raw, _ := json.Marshal(map[string]any{
		"kind": "done", "phase": "waiting", "text": "My part is done.", "delivery_pr": pr, "wait_state": wait,
	})
	a := task.Agents[0]
	if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, raw, now); err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, task.ID)
	if got.PRURL != pr || got.Phase != assistantwire.TaskPhaseWaiting ||
		got.WaitState == nil || got.WaitState.Target.Ref != checks || !got.WaitState.Until.Equal(wait.Until) {
		t.Fatalf("delivery PR or checks wait was lost: pr=%q phase=%s wait=%+v", got.PRURL, got.Phase, got.WaitState)
	}
}

func TestRuntimeExternalWaitDeliversParkedDue(t *testing.T) {
	for _, tc := range []struct {
		name     string
		explicit time.Duration
		legacy   bool
	}{
		{name: "standard recheck", explicit: 2 * time.Hour},
		{name: "explicit", explicit: 20 * time.Minute},
		{name: "already expired before restart", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task, c, now := runtimeWaitFixture(t)
			at := now
			if tc.legacy {
				at = now.Add(-3 * time.Hour)
			}
			wait := assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
				Target: assistantwire.TaskWaitTarget{Ref: "deploy-123"},
				Reason: "The supervisor said to wait for the deployment to finish"}
			deadline := at.Add(2 * time.Hour)
			if tc.explicit != 0 {
				deadline = at.Add(tc.explicit)
				wait.Until = deadline
			}
			if tc.legacy {
				s.todos.mu.Lock()
				row := s.todos.todos[task.ID]
				row.Phase, row.WaitState, row.runtimeAt = assistantwire.TaskPhaseWaiting, &wait, at
				s.todos.mu.Unlock()
			} else {
				c.UpdatedAt = now.Add(time.Minute)
				f.setSessions(c.MachineID, c)
				raw, err := json.Marshal(map[string]any{"kind": "progress", "text": "A deployment is running.", "wait_state": wait})
				if err != nil {
					t.Fatal(err)
				}
				for _, reportAt := range []time.Time{at, at.Add(time.Minute)} {
					if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, raw, reportAt); err != nil {
						t.Fatal(err)
					}
					got := todoNow(s, task.ID)
					if got.WaitState == nil || !got.WaitState.Until.Equal(deadline) {
						t.Fatalf("runtime deadline should be %v after report at %v, got %+v", deadline, reportAt, got.WaitState)
					}
				}
			}
			current, _ := s.backfillCloseout(t.Context(), todoNow(s, task.ID), machineSessions{"box": {list: []proto.Session{c}}}, now.Add(2*time.Minute))
			p := current.Supervision.parking()
			if p == nil || !p.Until.Equal(deadline) {
				t.Fatalf("unobserved wait did not enter deadline supervision: %+v", p)
			}
			if g := watchSignals(current, nil, deadline.Add(-time.Nanosecond)); len(g) != 0 {
				t.Fatalf("early wake: %+v", g)
			}
			due := watchSignals(current, nil, deadline)
			if len(due) != 1 || due[0].Kind != sigParkedDue {
				t.Fatalf("missing parked_due at deadline: %+v", due)
			}
			entry, ok := s.digestEntry(t.Context(), due[0], "")
			if !ok || entry.Parked == nil || entry.Parked.Reason != wait.Reason {
				t.Fatalf("parked_due lost the reported wait: %+v, ok=%v", entry, ok)
			}
			s.parkedDueTold(t.Context(), due)
			if g := watchSignals(todoNow(s, task.ID), nil, deadline); len(g) != 0 {
				t.Fatalf("already delivered reminder was raised again immediately: %+v", g)
			}
		})
	}
}

func TestStoppedReportedBlockReachesDirectionSupervisor(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wait      *assistantwire.TaskWaitState
		delay     time.Duration
		immediate bool
	}{
		{"no target", nil, time.Hour, true},
		{"unsupported check and lock", &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
			Target: assistantwire.TaskWaitTarget{Ref: "https://checks.example.org/runs/421?state=pending"},
			Reason: "Wait for the check and shared deployment lock to clear"}, time.Hour, false},
		{"file lock", &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
			Target: assistantwire.TaskWaitTarget{Ref: "file:///tmp/release.lock"},
			Reason: "Wait for the shared deployment lock"}, time.Hour, false},
		{"opaque work item", &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
			Target: assistantwire.TaskWaitTarget{Ref: "release-42"}, Reason: "Wait for the release"},
			time.Hour, false},
		{"explicit deadline", &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDate,
			Reason: "Recheck after the release window"}, 90 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task, c, at := runtimeWaitFixture(t)
			ctx := t.Context()
			s.noReportHold = false
			f.setSessions("server", proto.Session{MachineID: "server", SessionID: "direction1",
				Assistant: true, State: proto.StateIdle, Status: proto.StatusIdle})
			s.todos.mu.Lock()
			s.todos.todos[task.ID].Supervision.Supervisor = "direction1"
			s.todos.mu.Unlock()

			deadline := at.Add(tc.delay)
			wait := tc.wait
			if wait != nil && !tc.immediate {
				copy := *wait
				copy.Until = deadline
				wait = &copy
			}
			c.State, c.Status = proto.StateWorking, proto.StatusWorking
			f.setSessions(c.MachineID, c)
			raw, err := json.Marshal(map[string]any{"kind": "blocked", "phase": "waiting",
				"text": "Waiting for external work", "wait_state": wait})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.reportToSupervisor(ctx, c.MachineID, c.SessionID, raw, at); err != nil {
				t.Fatal(err)
			}
			s.supervise.mu.Lock()
			report := s.supervise.pending[task.ID+"|"+sigReport+":"+upReportBlocked]
			s.supervise.mu.Unlock()
			if report.Report != upReportBlocked || report.NotBefore.IsZero() != tc.immediate {
				t.Fatalf("blocked report was not queued with the expected hold: %+v", report)
			}
			if to := s.routeTo(ctx, s.settings(ctx), report, func(string) bool { return true }); to != "direction1" {
				t.Fatalf("report routed to %q", to)
			}

			c.State, c.Status, c.UpdatedAt = proto.StateIdle, proto.StatusDone, at.Add(time.Minute)
			f.setSessions(c.MachineID, c)
			cur := todoNow(s, task.ID)
			if tc.immediate && s.parkCloseout(ctx, cur, c, c.UpdatedAt) {
				t.Fatal("an unobserved blocker entered automatic parking")
			}
			if tc.immediate && wait == nil && cur.Phase == assistantwire.TaskPhaseWaiting {
				t.Fatal("a missing target left the task waiting")
			}
			reason := "Waiting for external work"
			if wait != nil {
				reason = wait.Reason
			}
			if health, _ := taskHealth(cur, []proto.Session{c}, at.In(time.FixedZone("local", 8*3600))); !strings.Contains(health, reason) ||
				!strings.Contains(health, at.Add(8*time.Hour).Format("15:04")) {
				t.Fatalf("snapshot lost the blocker or start time: %q", health)
			}
			if early := watchSignals(cur, []proto.Session{c}, deadline.Add(-time.Nanosecond)); len(early) != 0 {
				t.Fatalf("premature recheck: %+v", early)
			}
			got := watchSignals(cur, []proto.Session{c}, deadline)
			if len(got) != 1 || got[0].Kind != sigStalled || got[0].Detail != reason || !got[0].immediate() ||
				!supervisionSignalAllowed(supervisionModeOutcomes, got[0]) {
				t.Fatalf("missing actionable stalled signal: %+v", got)
			}
			if to := s.routeTo(ctx, s.settings(ctx), got[0], func(string) bool { return true }); to != "direction1" {
				t.Fatalf("stalled routed to %q", to)
			}
			if _, ok := s.digestEntry(ctx, got[0], ""); !ok {
				t.Fatal("current blocked deadline was discarded by the digest")
			}
			// A second sweep produces the same signal identity. A resumed turn invalidates it even if it was queued.
			repeat := watchSignals(cur, []proto.Session{c}, deadline.Add(time.Minute))
			if len(repeat) != 1 || repeat[0].Key != got[0].Key {
				t.Fatalf("unstable deadline signal: %+v", repeat)
			}
			s.taskRuntimeWorking(ctx, cur, deadline.Add(time.Minute))
			if _, ok := s.digestEntry(ctx, got[0], ""); ok {
				t.Fatal("the old block was still deliverable after work resumed")
			}
		})
	}
}

func TestUnobservedTicketDeadlineWakesSupervisor(t *testing.T) {
	for _, kind := range []string{upReportProgress, upReportBlocked} {
		t.Run(kind, func(t *testing.T) {
			s, f, task, c, at := runtimeWaitFixture(t)
			deadline := at.Add(5 * time.Minute)
			raw, _ := json.Marshal(map[string]any{"kind": kind, "text": "The external result cannot be observed; recheck it read-only.", "wait_state": assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetURL, Ref: "https://release.example.org/tickets/42"}, Reason: "Recheck the external approval and release state read-only", Until: deadline}})
			c.Status, c.State = proto.StatusWorking, proto.StateWorking
			f.setSessions(c.MachineID, c)
			for _, reportAt := range []time.Time{at, at.Add(time.Minute)} {
				if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, raw, reportAt); err != nil {
					t.Fatal(err)
				}
			}
			c.Status, c.State, c.UpdatedAt = proto.StatusDone, proto.StateIdle, at.Add(2*time.Minute)
			f.setSessions(c.MachineID, c)
			cur, _ := s.backfillCloseout(t.Context(), todoNow(s, task.ID), machineSessions{c.MachineID: {list: []proto.Session{c}}}, c.UpdatedAt)
			if p := cur.Supervision.parking(); p == nil || !p.Until.Equal(deadline) || p.WaitingOn != parkExternalEvent {
				t.Fatalf("unobserved ticket lost its timed recheck: %+v", p)
			}
			g, ok := parkedDueSignal(cur, deadline)
			if !ok {
				t.Fatal("ticket recheck stayed silent at its deadline")
			}
			if to := s.routeTo(t.Context(), s.settings(t.Context()), g, func(string) bool { return true }); to != task.Supervision.Supervisor {
				t.Fatalf("recheck routed to %q", to)
			}
		})
	}
}
