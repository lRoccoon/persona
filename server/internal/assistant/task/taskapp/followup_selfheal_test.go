package taskapp_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxfollow"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisionAndRuntimeRecoveryEvents(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	t.Run("supervision transitions from blocked/needs_owner to healthy non-terminal emit recovery", func(t *testing.T) {
		for _, pair := range [][2]string{
			{"needs_user", ""},
			{"needs_user", "rework"},
			{"user_check", ""},
			{"parked", "pending_review"},
			{"timed_out", "rework"},
			{"timeout_closing", ""},
		} {
			ev := taskapp.SupervisionProgressEvent("t1", "Fix checkout", "item-1", pair[0], pair[1], "", now)
			if !ev.Valid() || !ev.IsRecovery() || ev.IsProgress() || ev.IsDone() {
				t.Fatalf("transition %q -> %q: got valid=%t recovery=%t progress=%t done=%t, want recovery event",
					pair[0], pair[1], ev.Valid(), ev.IsRecovery(), ev.IsProgress(), ev.IsDone())
			}
			if !ev.EventAt().Equal(now) || ev.LegacyInboxItem() != "item-1" {
				t.Fatalf("unexpected recovery event metadata: at=%v legacy=%q", ev.EventAt(), ev.LegacyInboxItem())
			}
		}

		// Terminal states must never emit recovery (terminal reconciliation owns them).
		for _, pair := range [][2]string{
			{"needs_user", "accepted"},
			{"parked", "cancelled"},
			{"timed_out", "accepted"},
			{"", "rework"},
			{"pending_review", "rework"},
		} {
			if ev := taskapp.SupervisionProgressEvent("t1", "Fix checkout", "", pair[0], pair[1], "", now); ev.Valid() {
				t.Fatalf("transition %q -> %q unexpectedly emitted event (recovery=%t progress=%t)",
					pair[0], pair[1], ev.IsRecovery(), ev.IsProgress())
			}
		}
	})

	t.Run("runtime transitions from unhealthy to healthy emit recovery", func(t *testing.T) {
		// BlockedReport cleared -> working
		ev1 := taskapp.RuntimeProgressEvent("t1", "T", "item-1",
			true, "Waiting on creds", "", "", false,
			false, "", time.Time{}, "", "", false, now)
		if !ev1.Valid() || !ev1.IsRecovery() || ev1.IsProgress() {
			t.Fatalf("clearing BlockedReport did not emit recovery event")
		}

		// WaitUser cleared -> WaitDate
		ev2 := taskapp.RuntimeProgressEvent("t1", "T", "",
			true, "Need decision", w.WaitUser, "Approve rollout", false,
			false, "", time.Time{}, w.WaitDate, "Scheduled window", false, now)
		if !ev2.Valid() || !ev2.IsRecovery() {
			t.Fatalf("WaitUser -> WaitDate did not emit recovery event")
		}

		// Unobserved WaitExternal -> observed PR CI wait (even when BlockedReport stays non-nil)
		ev3 := taskapp.RuntimeProgressEvent("t1", "T", "",
			true, "Waiting on CI", w.WaitExternal, "Waiting on CI", false,
			true, "CI checks running", now, w.WaitExternal, "CI checks running", true, now)
		if !ev3.Valid() || !ev3.IsRecovery() {
			t.Fatalf("unobserved WaitExternal -> observed WaitExternal did not emit recovery event")
		}

		// WaitDependency -> working
		ev4 := taskapp.RuntimeProgressEvent("t1", "T", "",
			false, "", w.WaitDependency, "Waiting on upstream", false,
			false, "", time.Time{}, "", "", false, now)
		if !ev4.Valid() || !ev4.IsRecovery() {
			t.Fatalf("WaitDependency -> working did not emit recovery event")
		}

		// Healthy -> healthy (or healthy -> observed PR wait) must emit nothing.
		if ev := taskapp.RuntimeProgressEvent("t1", "T", "",
			false, "", "", "", false,
			true, "CI pending", now, w.WaitExternal, "CI pending", true, now); ev.Valid() {
			t.Fatalf("healthy -> observed external wait unexpectedly emitted event")
		}
		if ev := taskapp.RuntimeProgressEvent("t1", "T", "",
			false, "", w.WaitDate, "Release window", false,
			false, "", time.Time{}, "", "", false, now); ev.Valid() {
			t.Fatalf("WaitDate -> working unexpectedly emitted event")
		}
	})
}

func TestTaskIsHealthyAndEvaluateTaskFollowRecovery(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-5 * time.Minute)
	stale := now.Add(-3 * time.Hour)

	t.Run("TaskIsHealthyForFollow rejects every unhealthy shape", func(t *testing.T) {
		if !taskapp.TaskIsHealthyForFollow(true, true, "", "rework", false, false, "", "", false) {
			t.Fatalf("healthy rework task reported unhealthy")
		}
		if !taskapp.TaskIsHealthyForFollow(true, true, "", "", false, false, "", w.WaitDate, false) {
			t.Fatalf("healthy WaitDate task reported unhealthy")
		}
		if !taskapp.TaskIsHealthyForFollow(true, true, "", "", false, true, "", w.WaitExternal, true) {
			t.Fatalf("healthy observed WaitExternal task reported unhealthy")
		}

		unhealthy := []struct {
			name string
			ok   bool
		}{
			{"closed", taskapp.TaskIsHealthyForFollow(false, true, "", "", false, false, "", "", false)},
			{"ineligible", taskapp.TaskIsHealthyForFollow(true, false, "", "", false, false, "", "", false)},
			{"start_error", taskapp.TaskIsHealthyForFollow(true, true, "boom", "", false, false, "", "", false)},
			{"supervision needs_user", taskapp.TaskIsHealthyForFollow(true, true, "", "needs_user", false, false, "", "", false)},
			{"supervision parked", taskapp.TaskIsHealthyForFollow(true, true, "", "parked", false, false, "", "", false)},
			{"supervision waits", taskapp.TaskIsHealthyForFollow(true, true, "", "", true, false, "", "", false)},
			{"runtimeBlock", taskapp.TaskIsHealthyForFollow(true, true, "", "", false, true, "", "", false)},
			{"waiting_kind owner_decision", taskapp.TaskIsHealthyForFollow(true, true, "", "", false, false, db.WaitingKindOwnerDecision, "", false)},
			{"waiting_kind owner_action", taskapp.TaskIsHealthyForFollow(true, true, "", "", false, false, db.WaitingKindOwnerAction, "", false)},
			{"wait_user", taskapp.TaskIsHealthyForFollow(true, true, "", "", false, false, "", w.WaitUser, false)},
			{"wait_dependency", taskapp.TaskIsHealthyForFollow(true, true, "", "", false, false, "", w.WaitDependency, false)},
			{"unobserved wait_external", taskapp.TaskIsHealthyForFollow(true, true, "", "", false, false, "", w.WaitExternal, false)},
		}
		for _, tc := range unhealthy {
			if tc.ok {
				t.Fatalf("case %q unexpectedly reported healthy", tc.name)
			}
		}
	})

	t.Run("EvaluateTaskFollowRecovery distinguishes active progress from dead or stalled tasks", func(t *testing.T) {
		// Dead idle / not_started / stopped task -> healthy=true, activelyAdvancing=false!
		for _, phase := range []w.TaskPhase{"", w.TaskPhase("not_started"), w.TaskPhase("stopped")} {
			snap := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
				WithRuntime(phase, "", false, false, recent)
			healthy, active, _ := taskapp.EvaluateTaskFollowRecovery(snap, now)
			if !healthy || active {
				t.Fatalf("phase %q: got healthy=%t active=%t, want (true, false)", phase, healthy, active)
			}
		}

		// Working phase with durable runtimeAt -> active + progressAt == recent.
		snapWorking := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithRuntime(w.TaskPhaseWorking, "", false, false, recent)
		healthy, active, progAt := taskapp.EvaluateTaskFollowRecovery(snapWorking, now)
		if !healthy || !active || !progAt.Equal(recent) {
			t.Fatalf("working phase: got (%t, %t, %v), want (true, true, %v)", healthy, active, progAt, recent)
		}

		// Active supervision state (rework / pending_review) with durable supervision timestamps -> active.
		pendingSince := recent
		for _, sup := range []string{"rework", "pending_review"} {
			snap := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
				WithSupervision(sup, false, &pendingSince, nil, time.Time{}, []time.Time{recent})
			healthy, active, progAt := taskapp.EvaluateTaskFollowRecovery(snap, now)
			if !healthy || !active || !progAt.Equal(recent) {
				t.Fatalf("supervision %q: got (%t, %t, %v), want (true, true, %v)", sup, healthy, active, progAt, recent)
			}
		}

		// pending_review without fresh durable PendingSince/reviewTimes/deliveryAt must NOT advance progressAt
		// (housekeeping Supervision.UpdatedAt such as CardlessToldAt is excluded).
		snapHousekeeping := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithSupervision("pending_review", false, &stale, nil, time.Time{}, []time.Time{stale})
		if h, a, p := taskapp.EvaluateTaskFollowRecovery(snapHousekeeping, now); !h || !a || !p.Equal(stale) {
			t.Fatalf("pending_review housekeeping check: got (%t, %t, %v), want (true, true, %v)", h, a, p, stale)
		}

		// Healthy WaitDate and observed WaitExternal -> active.
		snapDate := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithRuntime(w.TaskPhaseWaiting, w.WaitDate, false, false, recent)
		if h, a, p := taskapp.EvaluateTaskFollowRecovery(snapDate, now); !h || !a || !p.Equal(recent) {
			t.Fatalf("WaitDate: got (%t, %t, %v)", h, a, p)
		}
		snapObs := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithRuntime(w.TaskPhaseWaiting, w.WaitExternal, true, true, recent)
		if h, a, p := taskapp.EvaluateTaskFollowRecovery(snapObs, now); !h || !a || !p.Equal(recent) {
			t.Fatalf("observed WaitExternal: got (%t, %t, %v)", h, a, p)
		}

		// Active non-stalled agent with durable ActivityAt -> active; volatile StateSince alone is ignored!
		actAt := recent
		volatileSince := now.Add(-time.Second)
		activeAgent := proto.Session{
			SessionID:  "s1",
			State:      proto.StateWorking,
			ActivityAt: &actAt,
			StateSince: volatileSince,
			UpdatedAt:  stale,
		}
		snapAgent := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithAgents(nil, []proto.Session{activeAgent}, false, 30*time.Minute)
		healthy, active, progAt = taskapp.EvaluateTaskFollowRecovery(snapAgent, now)
		if !healthy || !active || !progAt.Equal(actAt) {
			t.Fatalf("active agent: got (%t, %t, %v), want (true, true, %v)", healthy, active, progAt, actAt)
		}

		// Stalled working agent (past stallLimit with no alive background work) -> NOT actively advancing,
		// AND stalled session timestamps must NOT advance progressAt, even when Phase == working!
		stalledAgent := proto.Session{
			SessionID:  "s2",
			State:      proto.StateWorking,
			UpdatedAt:  stale,
			StateSince: volatileSince,
		}
		snapStalled := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithRuntime(w.TaskPhaseWorking, "", false, false, time.Time{}).
			WithAgents(nil, []proto.Session{stalledAgent}, false, 30*time.Minute)
		healthy, active, progAt = taskapp.EvaluateTaskFollowRecovery(snapStalled, now)
		if !healthy || active || !progAt.IsZero() {
			t.Fatalf("stalled agent with working phase: got (%t, %t, %v), want (true, false, zero)", healthy, active, progAt)
		}

		// Stopped (idle) agent with recent UpdatedAt while Phase == working or Supervision == rework ->
		// NOT actively advancing and stopped session timestamp MUST NOT advance progressAt!
		stoppedAgent := proto.Session{
			SessionID: "s_stop",
			State:     proto.StateIdle,
			UpdatedAt: recent,
		}
		snapStoppedPhase := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithRuntime(w.TaskPhaseWorking, "", false, false, stale).
			WithSupervision("rework", false, nil, nil, time.Time{}, []time.Time{stale}).
			WithAgents(nil, []proto.Session{stoppedAgent}, false, 30*time.Minute)
		healthy, active, progAt = taskapp.EvaluateTaskFollowRecovery(snapStoppedPhase, now)
		if !healthy || active || !progAt.Equal(stale) {
			t.Fatalf("stopped agent with working/rework: got (%t, %t, %v), want (true, false, %v)", healthy, active, progAt, stale)
		}

		// Stopped agent during pending_review IS allowed (review awaits supervisor, not running agent),
		// using pendingSince/reviewTimes rather than stopped agent's UpdatedAt.
		snapStoppedPending := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithSupervision("pending_review", false, &recent, nil, time.Time{}, nil).
			WithAgents(nil, []proto.Session{{SessionID: "s_stop_rev", State: proto.StateIdle, UpdatedAt: now}}, false, 30*time.Minute)
		healthy, active, progAt = taskapp.EvaluateTaskFollowRecovery(snapStoppedPending, now)
		if !healthy || !active || !progAt.Equal(recent) {
			t.Fatalf("stopped agent in pending_review: got (%t, %t, %v), want (true, true, %v)", healthy, active, progAt, recent)
		}

		// Errored agent (TurnError != "") with recent UpdatedAt while Phase == working -> UNHEALTHY!
		erroredAgent := proto.Session{
			SessionID: "s_err",
			State:     proto.StateIdle,
			TurnError: "rate_limit",
			UpdatedAt: recent,
		}
		snapErrored := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithRuntime(w.TaskPhaseWorking, "", false, false, recent).
			WithAgents(nil, []proto.Session{erroredAgent}, false, 30*time.Minute)
		if h, a, p := taskapp.EvaluateTaskFollowRecovery(snapErrored, now); h || a || !p.IsZero() {
			t.Fatalf("errored agent must fail closed: got (%t, %t, %v), want (false, false, zero)", h, a, p)
		}

		// Unreachable agent machine (agentReadFailed == true) fails closed unless task is in verifiable healthyWait!
		snapUnreachable := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithRuntime(w.TaskPhaseWorking, "", false, false, recent).
			WithAgents(nil, nil, true, 30*time.Minute)
		if h, a, _ := taskapp.EvaluateTaskFollowRecovery(snapUnreachable, now); h || a {
			t.Fatalf("unreachable agent machine on working task must fail closed: got (%t, %t)", h, a)
		}
		snapUnreachableWait := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithRuntime(w.TaskPhaseWaiting, w.WaitDate, false, false, recent).
			WithAgents(nil, nil, true, 30*time.Minute)
		if h, a, p := taskapp.EvaluateTaskFollowRecovery(snapUnreachableWait, now); !h || !a || !p.Equal(recent) {
			t.Fatalf("unreachable agent machine with verifiable WaitDate: got (%t, %t, %v), want (true, true, %v)", h, a, p, recent)
		}

		// Live agent in StateNeedsYou or PendingInteractions > 0 -> task is UNHEALTHY!
		needsYou := proto.Session{SessionID: "s3", State: proto.StateNeedsYou, UpdatedAt: recent}
		snapNeedsYou := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithRuntime(w.TaskPhaseWorking, "", false, false, recent).
			WithAgents(nil, []proto.Session{needsYou}, false, 30*time.Minute)
		if h, a, _ := taskapp.EvaluateTaskFollowRecovery(snapNeedsYou, now); h || a {
			t.Fatalf("StateNeedsYou agent must mark task unhealthy: got (%t, %t)", h, a)
		}
		pendingInt := proto.Session{SessionID: "s4", State: proto.StateWorking, PendingInteractions: 1, UpdatedAt: recent}
		snapPending := taskapp.NewTaskRecoverySnapshot(true, true, "", "").
			WithRuntime(w.TaskPhaseWorking, "", false, false, recent).
			WithAgents(nil, []proto.Session{pendingInt}, false, 30*time.Minute)
		if h, a, _ := taskapp.EvaluateTaskFollowRecovery(snapPending, now); h || a {
			t.Fatalf("PendingInteractions agent must mark task unhealthy: got (%t, %t)", h, a)
		}

		// AgentsHealthyForRecovery helper (live recovery gate).
		if taskapp.AgentsHealthyForRecovery([]proto.Session{needsYou}, false, "", false) {
			t.Fatalf("AgentsHealthyForRecovery allowed StateNeedsYou")
		}
		if taskapp.AgentsHealthyForRecovery([]proto.Session{pendingInt}, false, "", false) {
			t.Fatalf("AgentsHealthyForRecovery allowed PendingInteractions > 0")
		}
		if taskapp.AgentsHealthyForRecovery(nil, true, "", false) {
			t.Fatalf("AgentsHealthyForRecovery allowed agentReadFailed without healthyWait")
		}
		if !taskapp.AgentsHealthyForRecovery(nil, true, w.WaitDate, false) {
			t.Fatalf("AgentsHealthyForRecovery rejected agentReadFailed with verifiable WaitDate")
		}
		if !taskapp.AgentsHealthyForRecovery([]proto.Session{{SessionID: "s_arch", State: proto.StateNeedsYou, Archived: true}}, false, "", false) {
			t.Fatalf("AgentsHealthyForRecovery did not ignore archived session")
		}
	})
}

func TestTerminalQueueRecoveryCoalescingAndMarkMerge(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	t.Run("terminal outranks all non-terminal while progress and recovery coalesce per kind without clobbering each other", func(t *testing.T) {
		var q taskapp.TerminalQueue
		gate := make(chan struct{})
		started := make(chan struct{})
		var mu sync.Mutex
		var seen []taskapp.TerminalEvent

		run := func(ev taskapp.TerminalEvent) {
			if ev.TaskID() == "t_blocker" {
				close(started)
				<-gate
				return
			}
			mu.Lock()
			seen = append(seen, ev)
			mu.Unlock()
		}

		// Occupy worker with a blocker event on another task.
		q.Enqueue(taskapp.NewRecoveryEvent("t_blocker", "Blocker", "", now), run)
		<-started

		// t1: terminal done, then progress + recovery -> neither overwrites terminal!
		q.Enqueue(taskapp.NewTerminalEvent("t1", "Done task", "ok", "", now, false, ""), run)
		q.Enqueue(taskapp.NewProgressEvent("t1", "Done task", "blocked", "", "k1", now.Add(time.Second), inboxfollow.TaskProgressKindBlocked()), run)
		q.Enqueue(taskapp.NewRecoveryEvent("t1", "Done task", "", now.Add(2*time.Second)), run)

		// t2: blocked(k1) + blocked(k2) + recovery -> blocked coalesces to k2 AND coexists with recovery!
		q.Enqueue(taskapp.NewProgressEvent("t2", "T2", "blocked", "", "k1", now, inboxfollow.TaskProgressKindBlocked()), run)
		q.Enqueue(taskapp.NewProgressEvent("t2", "T2", "blocked2", "", "k2", now.Add(time.Second), inboxfollow.TaskProgressKindBlocked()), run)
		q.Enqueue(taskapp.NewRecoveryEvent("t2", "T2", "", now.Add(2*time.Second)), run)

		// t3: recovery + blocked(k3) -> BOTH coexist without recovery clobbering blocked (dual-block overlap)!
		q.Enqueue(taskapp.NewRecoveryEvent("t3", "T3", "", now), run)
		q.Enqueue(taskapp.NewProgressEvent("t3", "T3", "needs_owner", "", "k3", now.Add(time.Second), inboxfollow.TaskProgressKindNeedsOwner()), run)

		// t4: blocked + recovery + terminal done -> terminal overrides AND clears BOTH non-terminal slots!
		q.Enqueue(taskapp.NewProgressEvent("t4", "T4", "blocked", "", "k4", now, inboxfollow.TaskProgressKindBlocked()), run)
		q.Enqueue(taskapp.NewRecoveryEvent("t4", "T4", "", now.Add(time.Second)), run)
		q.Enqueue(taskapp.NewTerminalEvent("t4", "T4", "done", "", now.Add(2*time.Second), false, ""), run)

		close(gate)
		q.Wait()

		byID := map[string][]taskapp.TerminalEvent{}
		for _, ev := range seen {
			byID[ev.TaskID()] = append(byID[ev.TaskID()], ev)
		}
		if len(byID["t1"]) != 1 || !byID["t1"][0].IsDone() {
			t.Fatalf("t1 terminal event was corrupted: %+v", byID["t1"])
		}
		if len(byID["t2"]) != 2 || !byID["t2"][0].IsProgress() || byID["t2"][0].TransitionKey() != "k2" || !byID["t2"][1].IsRecovery() {
			t.Fatalf("t2 expected [progress(k2), recovery], got %+v", byID["t2"])
		}
		if len(byID["t3"]) != 2 || !byID["t3"][0].IsRecovery() || !byID["t3"][1].IsProgress() || byID["t3"][1].TransitionKey() != "k3" {
			t.Fatalf("t3 expected [recovery, progress(k3)], got %+v", byID["t3"])
		}
		if len(byID["t4"]) != 1 || !byID["t4"][0].IsDone() || byID["t4"][0].IsRecovery() {
			t.Fatalf("t4 terminal event did not clear both progress & recovery slots: %+v", byID["t4"])
		}
	})

	t.Run("ReconcileTaskRecovery and ReconcileFollowUpAskTasks enforce link confirmation", func(t *testing.T) {
		var gotIDs []string
		ev := taskapp.NewRecoveryEvent("t1", "Task 1", "item_legacy_backlink", now)
		taskapp.ReconcileTaskRecovery(context.Background(), nil, ev, true, []taskapp.RecoveryCandidate{
			taskapp.NewRecoveryCandidate("item_legacy_ptr", true),
			taskapp.NewRecoveryCandidate("item_legacy_backlink", false),
			taskapp.NewRecoveryCandidate("item_unconfirmed", false),
		}, func(_ taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string) {
			if san.ChainKey != "assistant-inbox_chain.task_event_resumed" {
				t.Fatalf("unexpected recovery ChainKey: %q", san.ChainKey)
			}
			gotIDs = ids
		})
		if len(gotIDs) != 2 || gotIDs[0] != "item_legacy_backlink" || gotIDs[1] != "item_legacy_ptr" {
			t.Fatalf("confirmed recovery IDs = %v, want [item_legacy_backlink item_legacy_ptr]", gotIDs)
		}

		// Periodic reconciliation skips dead/idle tasks before calling apply.
		called := 0
		taskapp.ReconcileFollowUpAskTasks(context.Background(), nil, map[string][]taskapp.RecoveryCandidate{
			"t_idle":   {taskapp.NewRecoveryCandidate("item_1", true)},
			"t_active": {taskapp.NewRecoveryCandidate("item_2", true)},
		}, now, func(taskID string) (string, string, taskapp.TaskRecoverySnapshot, bool) {
			if taskID == "t_idle" {
				return "Idle", "", taskapp.NewTaskRecoverySnapshot(true, true, "", "").
					WithRuntime(w.TaskPhase("stopped"), "", false, false, now.Add(-time.Minute)), true
			}
			return "Active", "", taskapp.NewTaskRecoverySnapshot(true, true, "", "").
				WithRuntime(w.TaskPhaseWorking, "", false, false, now.Add(-time.Minute)), true
		}, func(taskID string, _ inboxfollowadapt.Record, ids []string, active bool, progressAt time.Time) {
			called++
			if taskID != "t_active" || !active || len(ids) != 1 || ids[0] != "item_2" || progressAt.IsZero() {
				t.Fatalf("unexpected periodic apply: task=%q active=%t ids=%v at=%v", taskID, active, ids, progressAt)
			}
		})
		if called != 1 {
			t.Fatalf("periodic apply called %d times, want 1", called)
		}
	})
}
