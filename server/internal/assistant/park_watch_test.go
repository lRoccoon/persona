//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParkWatchPatternAdmissionThroughTools(t *testing.T) {
	for _, tool := range []string{"task_review", "report_to_supervisor", "wait_until"} {
		for trigger, pattern := range map[string]any{"match_any": []string{"success", "failed"}, "match_regex": "success|failed"} {
			t.Run(tool+"/"+trigger, func(t *testing.T) {
				s, _, task := newSupervisedService(t)
				holdDigest(s)
				st := &parkWatchTestStore{memStore: &memStore{}}
				s.setStore(func() Store { return st })
				enableWaitUntilForTest(t, s)
				setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "box" })
				condition := map[string]any{"machine": "box", "command": "gh run list", "trigger": trigger, trigger: pattern}
				if tool == "task_review" {
					s.todos.todos[task.ID].Supervision.Investigation = &investigationFindings{Version: 1, Items: []recordedFinding{{investigationFinding: investigateLogs}}}
					a := parkEvidenceArgs("watch")
					a["waiting_on"] = parkExternalEvent
					a["evidence"].(map[string]any)["watch"] = condition
					if _, err := reviewErr(s, task.ID, a); err != nil {
						t.Fatal(err)
					}
				} else {
					args := map[string]any{"reason": "Build status", "watch": condition}
					if tool == "report_to_supervisor" {
						args = map[string]any{"kind": "blocked", "text": "Waiting for build", "watch": map[string]any{"condition": condition, "until": "1h", "target": "Build", "wake": "Terminal status"}}
					}
					raw, _ := json.Marshal(args)
					if res := s.agentTool(t.Context(), "box", "s1", tool, raw); res.IsError {
						t.Fatal(resultText(res))
					}
				}
				if p := todoNow(s, task.ID).Supervision.parking(); p == nil || p.Evidence == nil || p.Evidence.Watch == nil || p.Evidence.Watch.Trigger != trigger || tool == "task_review" && len(todoNow(s, task.ID).Supervision.Investigation.Items) != 1 {
					t.Fatalf("watch %s not persisted or the unconfirmed finding was not retained", trigger)
				}
			})
		}
	}
}

func TestParkWatchWakeIsRoundScopedAndDoesNotComplete(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	now := time.Now().UTC()
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), WaitingOn: parkExternalEvent, Reason: "Wait for build"})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	row := db.ParkWatchRow{TodoID: task.ID, ParkAt: now.Add(-time.Hour)}
	s.wakeParkWatch(t.Context(), row, parkWatchObservation{Hit: true})
	if todoNow(s, task.ID).Supervision.State != reviewParked {
		t.Fatal("old round woke current park")
	}
	row.ParkAt = now.Truncate(time.Microsecond)
	s.wakeParkWatch(t.Context(), row, parkWatchObservation{Hit: true})
	got := todoNow(s, task.ID)
	if got.Supervision.State != reviewPending || got.DoneAt != nil || !pendingReviewSignal(s, task.ID) {
		t.Fatal("hit must request review without completion")
	}
	s.wakeParkWatch(t.Context(), row, parkWatchObservation{Hit: true})
	got = todoNow(s, task.ID)
	if len(got.Supervision.Reviews) != 1 {
		t.Fatal("duplicate observation wrote another review")
	}
	// A completion racing an in-flight command also revokes its wake authority.
	s.todos.mu.Lock()
	s.todos.todos[task.ID].DoneAt = &now
	s.todos.todos[task.ID].Supervision.State = reviewParked
	s.todos.mu.Unlock()
	s.wakeParkWatch(t.Context(), row, parkWatchObservation{Hit: true})
	if todoNow(s, task.ID).Supervision.State != reviewParked {
		t.Fatal("closed task accepted a late watch wake")
	}
}

type parkWatchTestStore struct {
	*memStore
	row        db.ParkWatchRow
	writes     int
	controlErr error
	granted    map[string]bool // computer + "\n" + command → approved; only a set map keeps ApproveParkWatch's grants
}

func (st *parkWatchTestStore) PutParkWatch(_ context.Context, r db.ParkWatchRow) error {
	st.row = r
	return nil
}
func (st *parkWatchTestStore) ClaimParkWatches(context.Context, time.Time) ([]db.ParkWatchRow, error) {
	return nil, nil
}
func (st *parkWatchTestStore) FinishParkWatch(_ context.Context, r db.ParkWatchRow) (bool, error) {
	st.row = r
	st.writes++
	return true, nil
}
func (st *parkWatchTestStore) ParkWatchApproved(_ context.Context, machine, command string) (bool, error) {
	return st.granted[machine+"\n"+command], nil
}
func (st *parkWatchTestStore) ApproveParkWatch(_ context.Context, machine, command, _ string, _ time.Time) error {
	if st.granted != nil {
		st.granted[machine+"\n"+command] = true
	}
	return nil
}
func (st *parkWatchTestStore) ControlParkWatch(context.Context, string, time.Time, bool, time.Time) (bool, error) {
	return st.controlErr == nil, st.controlErr
}

func TestParkWatchAgentCanParkOnlyItsOwnTaskWithoutOwnerDecision(t *testing.T) {
	st := &parkWatchTestStore{memStore: &memStore{}}
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	request := agentParkWatchRequest{Condition: parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"}, Until: "1h", Target: "Build", Wake: "New result"}
	reviewTask(t, s, task.ID, rolloutDecision())
	s.superviseJudged(t.Context(), task, time.Now(), taskDoneCheck{Verdict: verdictDone}, nil)
	if cur := todoNow(s, task.ID); cur.Supervision.state(cur) != reviewNeedsUser {
		t.Fatal("worker judgment displaced the owner decision")
	}
	s.setStore(func() Store { return st })
	if _, err := s.parkAgentWatch(t.Context(), task, "box", "s1", request, "Waiting for build", time.Now()); err == nil {
		t.Fatal("worker watch displaced the owner decision")
	}
	s.setStore(func() Store { return nil })
	tool(t, s, "task_decided", map[string]any{"todo_id": task.ID, "option": "直接全量", "said": "直接全量", "told_agent": true})
	s.setStore(func() Store { return st })
	if _, err := s.parkAgentWatch(t.Context(), task, "box", "unrelated-session", request, "Waiting for build", time.Now()); err == nil {
		t.Fatal("unrelated agent parked task")
	}
	if _, err := s.parkAgentWatch(t.Context(), task, "box", "s1", request, "Waiting for build", time.Now()); err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, task.ID)
	if got.Supervision.State != reviewParked || got.Supervision.parking().Evidence.Kind != "watch" {
		t.Fatal("own task not parked")
	}
	request.Condition.Command = "rm file"
	if _, err := s.parkAgentWatch(t.Context(), task, "box", "s1", request, "Waiting", time.Now()); err == nil {
		t.Fatal("agent bypassed forbidden classification")
	}
}

func TestParkWatchControlsRejectStaleRound(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	now := time.Now().UTC()
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"}}})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"park_at":"` + now.Add(-time.Hour).Format(time.RFC3339Nano) + `"}`
	for _, action := range []string{"check", "stop"} {
		path := "/api/v1/todos/" + task.ID + "/watch/" + action
		if got := placeDo(s, "", "POST", path, body); got.Code != 409 {
			t.Fatalf("stale %s: %d %s", action, got.Code, got.Body.String())
		}
		if got := placeDo(s, "viewer", "POST", path, body); got.Code != 403 {
			t.Fatalf("viewer controlled watch: %d", got.Code)
		}
	}
}

func TestParkWatchUnsupportedNodeFailsThreeTimesWithoutExecution(t *testing.T) {
	s, f, task := newSupervisedService(t)
	f.answerNode(proto.MethodWatchCheck, func(string, json.RawMessage) (any, error) { return nil, errWatchUnavailable })
	holdDigest(s)
	st := &parkWatchTestStore{memStore: &memStore{}}
	s.setStore(func() Store { return st })
	now := time.Now().UTC()
	spec := &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed", Interval: 60, Timeout: 30}
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: spec}})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	condition, _ := json.Marshal(spec)
	row := db.ParkWatchRow{TodoID: task.ID, ParkAt: now, Condition: condition, Observation: json.RawMessage(`{}`), Until: now.Add(time.Hour)}
	for i := 1; i <= 3; i++ {
		s.checkParkWatch(t.Context(), st, row, now)
		row = st.row
		got := todoNow(s, task.ID)
		if i < 3 && got.Supervision.State != reviewParked {
			t.Fatal("early failure woke supervisor")
		}
	}
	got := todoNow(s, task.ID)
	if got.Supervision.State != reviewPending || got.DoneAt != nil || row.WakeKey != "failures" {
		t.Fatal("third failure did not request review")
	}
	o := got.Supervision.Reviews[len(got.Supervision.Reviews)-1].WatchObservation
	if o == nil || o.Failures != 3 || !o.FailureTold || o.Hit || !strings.Contains(o.FailureMessage(), errWatchUnavailable.Error()) {
		t.Fatal("failure misreported as a hit")
	}
}

func TestAgentWaitWatchFailureEndsAndWakesOriginalWorker(t *testing.T) {
	s, f, task := newSupervisedService(t)
	f.answerNode(proto.MethodWatchCheck, func(string, json.RawMessage) (any, error) { return nil, errWatchUnavailable })
	holdDigest(s)
	enableWaitUntilForTest(t, s)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	st := &parkWatchTestStore{memStore: &memStore{}}
	s.setStore(func() Store { return st })
	now := time.Now().UTC()
	spec := &parkWatch{Machine: "box", Command: "test -e /tmp/marker", Trigger: "exit_code", Interval: 60, Timeout: 15}
	if _, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: spec},
			AgentWait: &agentWaitState{ID: "s1@1", Machine: "box", Session: "s1"}})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	condition, _ := json.Marshal(spec)
	row := db.ParkWatchRow{TodoID: task.ID, ParkAt: now, Condition: condition, Observation: json.RawMessage(`{}`), Until: now.Add(time.Hour)}
	for i := 1; i <= 3; i++ {
		s.checkParkWatch(t.Context(), st, row, now)
		row = st.row
	}
	got := todoNow(s, task.ID)
	r := got.Supervision.Reviews[len(got.Supervision.Reviews)-1]
	if r.AgentWait.Outcome != agentWaitOutcomeFailed || r.AgentWait.Failure == "" || !r.WatchStopped || row.WakeKey != "" || !row.Stopped {
		t.Fatalf("third failure did not durably stop AgentWait: wait=%+v row=%+v", r.AgentWait, row)
	}
	s.sweepAgentWaits(t.Context(), time.Now())
	f.mu.Lock()
	var wakes int
	for _, a := range f.agentSent {
		text, _ := a["text"].(string)
		if a["session_id"] == "s1" && strings.Contains(text, "ended (failed)") && strings.Contains(text, routinecheck.ErrWatchUnavailable.Error()) {
			wakes++
		}
	}
	f.mu.Unlock()
	if wakes != 1 {
		t.Fatalf("failed wakes = %d, want 1", wakes)
	}
	s.sweepAgentWaits(t.Context(), time.Now())
	f.mu.Lock()
	defer f.mu.Unlock()
	wakes = 0
	for _, a := range f.agentSent {
		if text, _ := a["text"].(string); a["session_id"] == "s1" && strings.Contains(text, "ended (failed)") {
			wakes++
		}
	}
	if wakes != 1 {
		t.Fatalf("retry duplicated failed wake: %d", wakes)
	}
}

func TestParkWatchStopRevokesLateWakeEvenWhenJobUpdateFails(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	st := &parkWatchTestStore{memStore: &memStore{}, controlErr: errors.New("job row unavailable")}
	s.setStore(func() Store { return st })
	now := time.Now().UTC()
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"}}})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"park_at":"` + now.Format(time.RFC3339Nano) + `"}`
	response := placeDo(s, "", "POST", "/api/v1/todos/"+task.ID+"/watch/stop", body)
	if response.Code != 204 {
		t.Fatalf("stop: %d %s", response.Code, response.Body.String())
	}
	s.wakeParkWatch(t.Context(), db.ParkWatchRow{TodoID: task.ID, ParkAt: now}, parkWatchObservation{Hit: true})
	got := todoNow(s, task.ID)
	if got.Supervision.State != reviewParked || !got.Supervision.parking().WatchStopped {
		t.Fatal("stopped watch woke supervisor")
	}
}

func TestParkWatchClosedTaskDropsLateWake(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	now := time.Now().UTC()
	s.todos.mu.Lock()
	current := s.todos.todos[task.ID]
	current.DoneAt = &now
	current.Supervision.State = reviewParked
	current.Supervision.Reviews = append(current.Supervision.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour)})
	s.todos.mu.Unlock()
	s.wakeParkWatch(t.Context(), db.ParkWatchRow{TodoID: task.ID, ParkAt: now}, parkWatchObservation{Hit: true})
	if todoNow(s, task.ID).Supervision.State != reviewParked {
		t.Fatal("late watch result revived a closed task")
	}
}

// parkWatchGrantStore is a fleet store that keeps watch command approvals, as park_watch_approvals does.
type parkWatchGrantStore struct {
	*fleetMem
	mu      sync.Mutex
	granted map[string]string // computer + "\n" + command → the card that approved it
}

func (st *parkWatchGrantStore) PutParkWatch(context.Context, db.ParkWatchRow) error { return nil }
func (st *parkWatchGrantStore) ClaimParkWatches(context.Context, time.Time) ([]db.ParkWatchRow, error) {
	return nil, nil
}
func (st *parkWatchGrantStore) FinishParkWatch(context.Context, db.ParkWatchRow) (bool, error) {
	return true, nil
}
func (st *parkWatchGrantStore) ControlParkWatch(context.Context, string, time.Time, bool, time.Time) (bool, error) {
	return true, nil
}
func (st *parkWatchGrantStore) ParkWatchApproved(_ context.Context, machine, command string) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.granted[machine+"\n"+command] != "", nil
}
func (st *parkWatchGrantStore) ApproveParkWatch(_ context.Context, machine, command, id string, _ time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.granted[machine+"\n"+command] = id
	return nil
}
func (st *parkWatchGrantStore) SaveInteractionHandoff(context.Context, proto.Interaction) error {
	return nil
}
func (st *parkWatchGrantStore) grants() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.granted)
}

// parkWatchRouteEnv: lead1 supervises the task, worker-1 and worker-2 work on it on mac, conv1 is the main conversation.
func parkWatchRouteEnv(t *testing.T) (*routeEnv, *parkWatchGrantStore) {
	t.Helper()
	st := &parkWatchGrantStore{fleetMem: newFleetMem(), granted: map[string]string{}}
	e := newRouteEnv(t, st, true)
	t.Cleanup(func() { e.s.askOnPhone(nil) })
	return e, st
}

func agentWatch(command string) agentParkWatchRequest {
	return agentParkWatchRequest{Condition: parkWatch{Machine: "mac", Command: command, Trigger: "changed"}, Until: "1h",
		Target: "CI run of the login fix", Wake: "the run finishes"}
}

// pendingWatchCard is the one watch command card waiting, raised on the apps as the hub raises the manager's cards.
func pendingWatchCard(t *testing.T, e *routeEnv) proto.Interaction {
	t.Helper()
	var cards []proto.Interaction
	for _, ix := range e.s.pendingQuestions() {
		if ix.ToolName == "park_watch" {
			cards = append(cards, ix)
		}
	}
	if len(cards) != 1 {
		t.Fatalf("watch cards waiting = %d, want 1", len(cards))
	}
	e.s.askOnPhone(e.s.pendingQuestions())
	waitFor(t, "card "+cards[0].ID, func() bool { return cardAwaited(e.s, cards[0].ID) }) // the route reads askHoldFor
	return cards[0]
}

func noWatchCard(e *routeEnv) bool {
	for _, ix := range e.s.pendingQuestions() {
		if ix.ToolName == "park_watch" {
			return false
		}
	}
	return true
}

func watchAnswer(ix proto.Interaction, allow bool) map[string]any {
	return map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": allow,
		"reason": "Checked the command"}
}

// An Agent's read-only watch query goes to its task's supervisor, not to the owner and not back to the Agent; the
// supervisor's approval is kept and reused by the next watch of the same command on the same computer.
func TestParkWatchReadOnlyQueryIsReviewedByTheSupervisorFirst(t *testing.T) {
	e, st := parkWatchRouteEnv(t)
	ctx := t.Context()
	const command = "gh pr checks 42 --repo example/project"
	if _, err := e.s.parkAgentWatch(ctx, e.todo, "mac", "worker-1", agentWatch(command), "Waiting for CI", time.Now()); err == nil ||
		!strings.Contains(err.Error(), "pending approval") || strings.Contains(err.Error(), "ask_user_withdraw") {
		t.Fatalf("unapproved watch (an Agent has no withdraw tool): %v", err)
	}
	ix := pendingWatchCard(t, e)
	if ix.SessionID != "worker-1" || ix.MachineID != "mac" || ix.DecisionClass.Valid() || questionOwnerSource(ix) != "" {
		t.Fatalf("card raised as the owner's, or not as the asker's: %+v", ix)
	}
	waitFor(t, "the supervisor reviews the watch", func() bool { return hasRelayFrom(e.s, "lead1", "park_watch_approval", "interaction_id="+ix.ID) })
	if _, err := e.s.parkAgentWatch(ctx, e.todo, "mac", "worker-2", agentWatch(command), "Waiting for CI", time.Now()); err == nil || !strings.Contains(err.Error(), ix.ID) || strings.Contains(err.Error(), "withdraw") {
		t.Fatalf("the same command on the same computer did not wait on the card already up: %v", err)
	}
	if e.pushesOf(ix.ID) != 0 || !e.lastShown(ix.ID).Delegating {
		t.Fatal("the owner was asked before the reviewer")
	}
	if _, err := runJSON(t, e.s, "worker-1", "interaction_answer", watchAnswer(ix, true)); err == nil {
		t.Fatal("the asker approved its own watch command")
	}
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", watchAnswer(ix, true)); err != nil {
		t.Fatalf("the reviewer could not approve a read-only query: %v", err)
	}
	waitFor(t, "the reviewer's approval is kept", func() bool { return st.grants() == 1 })
	waitFor(t, "the card ends", func() bool { return noWatchCard(e) })
	if _, err := e.s.parkAgentWatch(ctx, e.todo, "mac", "worker-1", agentWatch(command), "Waiting for CI", time.Now()); err != nil {
		t.Fatalf("an approved command was asked again: %v", err)
	}
	if !noWatchCard(e) || e.pushesOf(ix.ID) != 0 {
		t.Fatal("an approved command raised another card")
	}
}

// A supervising conversation's own watch goes to the reviewer above it; it cannot answer its own card, a reviewer's
// decline authorizes nothing and never reaches the owner.
func TestParkWatchSupervisorWatchGoesAboveItAndADeclineAuthorizesNothing(t *testing.T) {
	e, st := parkWatchRouteEnv(t)
	a := parkEvidenceArgs("external_event")
	a["todo_id"] = e.todo.ID
	ev := a["evidence"].(map[string]any)
	ev["kind"] = "watch"
	delete(ev, "url")
	ev["watch"] = map[string]any{"machine": "mac", "command": "kubectl get pods -n app", "trigger": "changed", "interval_s": 60, "timeout_s": 10}
	if _, err := runJSON(t, e.s, "lead1", "task_review", a); err == nil || !strings.Contains(err.Error(), "pending approval") {
		t.Fatalf("unapproved watch: %v", err)
	}
	ix := pendingWatchCard(t, e)
	if ix.SessionID != "lead1" || ix.DecisionClass.Valid() {
		t.Fatalf("card = %+v", ix)
	}
	waitFor(t, "the main conversation reviews the leader's watch", func() bool { return hasRelayFrom(e.s, "conv1", "park_watch_approval", "interaction_id="+ix.ID) })
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", watchAnswer(ix, true)); err == nil {
		t.Fatal("the leader approved its own watch command")
	}
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", watchAnswer(ix, false)); err != nil {
		t.Fatalf("the reviewer could not decline: %v", err)
	}
	waitFor(t, "the declined card ends", func() bool { return noWatchCard(e) })
	if st.grants() != 0 || e.pushesOf(ix.ID) != 0 {
		t.Fatalf("decline granted=%d pushes=%d", st.grants(), e.pushesOf(ix.ID))
	}
}

// A command that is not a read-only query is the owner's: the reviewer cannot allow it, hands it to the owner with
// ask_escalate, and the owner's allow is kept.
func TestParkWatchOwnerOnlyCommandIsEscalatedByTheReviewer(t *testing.T) {
	e, st := parkWatchRouteEnv(t)
	const command = "custom-cli jobs list | head -n 5"
	if _, err := e.s.parkAgentWatch(t.Context(), e.todo, "mac", "worker-1", agentWatch(command), "Waiting for CI", time.Now()); err == nil {
		t.Fatal("unapproved watch parked")
	}
	ix := pendingWatchCard(t, e)
	waitFor(t, "the supervisor reviews it first", func() bool { return hasRelayFrom(e.s, "lead1", "park_watch_approval", "interaction_id="+ix.ID) })
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", watchAnswer(ix, true)); err == nil || !strings.Contains(err.Error(), "ask_escalate") {
		t.Fatalf("the reviewer allowed an owner-only command: %v", err)
	}
	if st.grants() != 0 {
		t.Fatal("refused allow granted the command")
	}
	if _, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "interaction_id": ix.ID, "why_owner": "priority",
		"reason": "The watch pipes its output and only the owner allows that", "recommend": "Allow"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the owner sees it", func() bool { got, ok := e.shown(ix.ID); return ok && !got.Delegating })
	yes := true
	if err := e.s.resolveApproved(context.Background(), ix.ID, proto.Resolution{Allow: &yes}, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the owner's allow is kept", func() bool { return st.grants() == 1 })
}

// A card the reviewer leaves past its hold becomes the owner's in the app, without a push.
func TestParkWatchReviewerTimeoutHandsTheCardToTheOwnersApp(t *testing.T) {
	e, _ := parkWatchRouteEnv(t)
	if _, err := e.s.parkAgentWatch(t.Context(), e.todo, "mac", "worker-1", agentWatch("custom-cli jobs get 7"), "Waiting for CI", time.Now()); err == nil {
		t.Fatal("unapproved watch parked")
	}
	ix := pendingWatchCard(t, e)
	waitFor(t, "routed", func() bool { return hasRelayFrom(e.s, "lead1", "park_watch_approval", "interaction_id="+ix.ID) })
	e.s.askTick(ix.ExpiresAt.Add(-time.Second))
	if e.lastShown(ix.ID).Delegating {
		t.Fatal("the card is still held by the reviewer past its hold")
	}
	if _, ok := e.s.fleet.cards.AnswersFrom(ix.ID, "lead1", false); ok {
		t.Fatal("the reviewer can still answer after the owner's app took it")
	}
	if e.pushesOf(ix.ID) != 0 {
		t.Fatal("timeout pushed the owner")
	}
}

// The conversation that asked can withdraw its own unapproved card; nobody else can, and the card leaves the apps.
func TestParkWatchAskerWithdrawsItsOwnCard(t *testing.T) {
	e, st := parkWatchRouteEnv(t)
	a := parkEvidenceArgs("external_event")
	a["todo_id"] = e.todo.ID
	ev := a["evidence"].(map[string]any)
	ev["kind"] = "watch"
	delete(ev, "url")
	ev["watch"] = map[string]any{"machine": "mac", "command": "custom-cli jobs get 9", "trigger": "changed", "interval_s": 60, "timeout_s": 10}
	if _, err := runJSON(t, e.s, "lead1", "task_review", a); err == nil || !strings.Contains(err.Error(), "ask_user_withdraw") {
		t.Fatalf("unapproved watch does not say how to withdraw it: %v", err)
	}
	ix := pendingWatchCard(t, e)
	if _, err := runJSON(t, e.s, "conv1", "ask_user_withdraw", map[string]any{"interaction_id": ix.ID}); err == nil {
		t.Fatal("another conversation withdrew the card")
	}
	out, err := runJSON(t, e.s, "lead1", "ask_user_withdraw", map[string]any{"interaction_id": ix.ID, "reason": "No longer needed"})
	if err != nil || !strings.Contains(out, "Withdrew") {
		t.Fatalf("withdraw: %q %v", out, err)
	}
	waitFor(t, "the withdrawn card leaves the apps", func() bool { _, ok := e.s.pendingIx(ix.ID); return !ok && noWatchCard(e) })
	if st.grants() != 0 {
		t.Fatal("withdrawn card granted the command")
	}
}

// The card's first screen says the direction, the task, the computer and the exact command, and what the watch waits
// for, in each language.
func TestParkWatchCardSaysWhatItIsFor(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			e, _ := parkWatchRouteEnv(t)
			e.f.mu.Lock()
			e.f.hello.Locale = string(lang)
			e.f.mu.Unlock()
			const command = "gh pr checks 42 --repo example/project"
			if _, err := e.s.parkAgentWatch(t.Context(), e.todo, "mac", "worker-1", agentWatch(command), "Waiting for CI", time.Now()); err == nil {
				t.Fatal("unapproved watch parked")
			}
			ix := pendingWatchCard(t, e)
			want := i18n.T(lang, "assistant-schedule.watch_review_reviewer", i18n.Args{"direction": e.s.parkWatchDirection(t.Context(), e.todo),
				"task": e.todo.Title, "computer": "Mac", "command": command, "waiting": "CI run of the login fix · the run finishes"})
			if ix.Summary != want {
				t.Fatalf("summary =\n%s\nwant\n%s", ix.Summary, want)
			}
			for _, want := range []string{e.todo.Title, "Mac", command, "CI run of the login fix", "the run finishes"} {
				if !strings.Contains(ix.Summary, want) {
					t.Fatalf("summary lacks %q:\n%s", want, ix.Summary)
				}
			}
			var in map[string]any
			if json.Unmarshal(ix.ToolInput, &in) != nil || in["machine"] != "mac" || in["command"] != command {
				t.Fatalf("binding = %s", ix.ToolInput)
			}
		})
	}
}

// A conversation with no reviewer apart from itself keeps the owner card it had before reviewers.
func TestParkWatchWithoutAnyReviewerKeepsTheOwnerCard(t *testing.T) {
	e, _ := parkWatchRouteEnv(t)
	setSettings(t, e.s, func(v *Settings) { v.Main, v.Leaders = "", nil })
	err := e.s.approveParkWatch(t.Context(), parkWatchAsk{Todo: e.todo, Machine: "server", Session: "side-conv"},
		&parkWatch{Machine: "mac", Command: "custom-cli jobs get 3", Trigger: "changed"})
	if err == nil || !strings.Contains(err.Error(), "pending approval") {
		t.Fatalf("unapproved watch: %v", err)
	}
	var ix proto.Interaction
	for _, q := range e.s.pendingQuestions() {
		if q.ToolName == "park_watch" {
			ix = q
		}
	}
	if ix.SessionID != "side-conv" || ix.DecisionClass != proto.DecisionDirection || questionOwnerSource(ix) == "" {
		t.Fatalf("owner card = %+v", ix)
	}
	if !strings.Contains(ix.Summary, "custom-cli jobs get 3") || ix.Summary != e.s.parkWatchSummary(t.Context(),
		parkWatchAsk{Todo: e.todo}, &parkWatch{Machine: "mac", Command: "custom-cli jobs get 3"}, "") {
		t.Fatalf("owner card says a reviewer checks it first:\n%s", ix.Summary)
	}
	if _, reviewed := parkWatchReviewInput(ix); reviewed {
		t.Fatal("an owner card was taken for a reviewed one")
	}
}

// wakeParkWatch (a watch hit) and applyParkWakeOn (a named external reply waking a someone_else park) tag the review
// they raise as a park wake before gathering, persistence and dedup see it, so an unchanged worker answer cannot
// swallow the new round (#26188).
func TestParkWakesTagTheirReview(t *testing.T) {
	parkAt := time.Now().UTC()
	wakeOn := &schedule.TaskWakeOn{Source: "larkx", Chat: "c1", Since: parkAt.Add(-time.Hour)}
	replies := &schedule.TaskWakeReplies{At: time.Now(), IDs: []string{"m1"}, Text: "done"}
	for _, tc := range []struct {
		park TaskReview
		wake func(s *Service, id string)
	}{
		{TaskReview{At: parkAt, Verdict: reviewParked, Until: parkAt.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch",
			Watch: &parkWatch{Machine: "box", Command: "x", Trigger: "changed"}}}, func(s *Service, id string) {
			s.wakeParkWatch(t.Context(), db.ParkWatchRow{TodoID: id, ParkAt: parkAt}, parkWatchObservation{Hit: true})
		}},
		{TaskReview{At: parkAt, Verdict: reviewParked, WaitingOn: parkSomeoneElse, Evidence: &ParkEvidence{Kind: "wake_on",
			WakeOn: wakeOn}}, func(s *Service, id string) { s.applyParkWakeOn(t.Context(), id, parkAt, wakeOn, replies, time.Now()) }},
	} {
		s, _, task := newSupervisedService(t)
		holdDigest(s)
		if _, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
			v.State, v.Reviews = reviewParked, append(v.Reviews, tc.park)
			return true
		}); err != nil {
			t.Fatal(err)
		}
		tc.wake(s, task.ID)
		if g, ok := reviewSignal(s, task.ID); !ok || !g.ParkWake {
			t.Fatalf("%s park: review %+v (gathered %v) lacks the ParkWake marker", tc.park.Evidence.Kind, g, ok)
		}
	}
}

// The ParkWake marker survives digest merging (a wake coalesced with a sibling keeps its new-round identity) and the
// durable relay and outbox JSON; a row an older hub wrote has none (rolling upgrade).
func TestParkWakeMarkerSurvivesMergeAndJSON(t *testing.T) {
	marked := superviseSignal{Todo: "todo_watch", Kind: sigReview, Key: "review@old", ParkWake: true}
	if got := mergeTwoSignals(marked, superviseSignal{Todo: "todo_watch", Kind: sigReview, Key: "review@new"}); !got.ParkWake {
		t.Fatal("merge dropped the ParkWake marker")
	}
	var got, legacy superviseSignal
	if raw, err := json.Marshal(marked); err != nil || json.Unmarshal(raw, &got) != nil || !got.ParkWake {
		t.Fatalf("park wake round trip: %s -> %+v, %v", raw, got, err)
	}
	if err := json.Unmarshal([]byte(`{"Todo":"t","Kind":"review","Key":"k"}`), &legacy); err != nil || legacy.ParkWake {
		t.Fatalf("legacy signal must default ParkWake false: %+v err=%v", legacy, err)
	}
}
