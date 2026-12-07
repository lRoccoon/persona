//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// An admission-gate refusal parks the task: it is not failed, gets no failure receipt, and the plan carries the queue.
func TestAdmissionQueueParksInsteadOfFailing(t *testing.T) {
	s, f, d := admissionHub(t)
	busyOverloaded(d)
	// Check the stored plan as the manager publishes each update. Reading just
	// the final card would miss a refusal published before the queue entry.
	var premature atomic.Bool
	f.mu.Lock()
	f.onBroadcast = func() {
		plan, err := s.loadPlan(context.Background(), "plan_q")
		if err == nil {
			task := plan.Tasks[0]
			if task.Placement != nil && task.Queue == nil {
				premature.Store(true)
			}
		}
	}
	f.mu.Unlock()
	p, todo := queuedStart(t, s, "busy")
	if premature.Load() {
		t.Fatal("published a refusal before its queue entry")
	}

	pt := p.Tasks[0]
	if pt.Queue == nil {
		t.Fatal("the refused task must be queued")
	}
	if decision := pt.Placement; decision == nil || decision.Requested != "busy" || decision.Choice != "" ||
		decision.Reason != pt.Queue.Reason || !decision.WaitAt.Equal(pt.Queue.NextAt) {
		t.Fatalf("waiting placement = %+v, queue = %+v", decision, pt.Queue)
	}
	if pt.Queue.Attempt != 1 || pt.Queue.NextAt.IsZero() || pt.Queue.QueuedAt.IsZero() {
		t.Fatalf("bad queue record: %+v", pt.Queue)
	}
	if !strings.Contains(pt.Queue.Reason, admissionText(s, "admission_load", i18nArgsLoad())) {
		t.Fatalf("queue reason must name the load line, got %q", pt.Queue.Reason)
	}
	if todo.DoneAt != nil || todo.StartError != "" {
		t.Fatalf("a queued task must stay open, got done=%v error=%q", todo.DoneAt, todo.StartError)
	}
	if strings.Contains(feedKinds(s, "conv1"), "receipt") {
		t.Fatalf("a queued task must get no receipt: %s", feedKinds(s, "conv1"))
	}
	if starts := taskStartMachines(f); len(starts) != 0 {
		t.Fatalf("a refused start reached a node: %v", starts)
	}
}

// The queued task's card reads as waiting and carries the rendered queue reason (#6909).
func TestAdmissionQueueCardShowsWaiting(t *testing.T) {
	s, _, d := admissionHub(t)
	busyOverloaded(d)
	p, _ := queuedStart(t, s, "busy")

	items := []FeedItem{{ID: "plan", Kind: feedPlan, Ref: p.ID, At: time.Now()}}
	cards, err := s.taskCards(context.Background(), items, map[string]*TaskPlan{p.ID: p})
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 || cards[0].State != "waiting" {
		t.Fatalf("queued card = %+v, want waiting", cards)
	}
	want := admissionText(s, "admission_queued", i18n.Args{"reason": p.Tasks[0].Queue.Reason})
	if cards[0].Reason != want {
		t.Fatalf("card reason = %q, want %q", cards[0].Reason, want)
	}
}

// Once the machine recovers, the next sweep starts the queued task without waiting for NextAt: the refusal's exact
// gate line now passes, so the retry is pulled forward, still through the ordinary async start and the same gate.
func TestAdmissionQueueRetryStartsWhenGateOpens(t *testing.T) {
	s, f, d := admissionHub(t)
	busyOverloaded(d)
	p, _ := queuedStart(t, s, "busy")
	if p.Tasks[0].Queue == nil {
		t.Fatal("precondition: the task is queued")
	}
	nextAt := loadedQueue(t, s, p.ID).NextAt

	s.sweepAdmissionQueue(context.Background()) // the machine is still over every line: nothing starts
	if got := taskStartMachines(f); len(got) != 0 {
		t.Fatalf("a sweep while the gate is shut must not start anything: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q == nil || !q.NextAt.Equal(nextAt) {
		t.Fatalf("the wait must stay untouched while the line is shut: %+v", q)
	}

	// The machine is healthy now while NextAt is still in the future; the sweep pulls the retry forward and it passes
	// the gate.
	busyHealthy(d)
	s.sweepAdmissionQueue(context.Background())
	queueSettle(t, s)
	if got := taskStartMachines(f); len(got) != 1 {
		t.Fatalf("the opened gate must pull the retry forward: %v", got)
	}
	loaded, err := s.loadPlan(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Tasks[0].Queue != nil {
		t.Fatalf("the queue marker must clear once the retry links: %+v", loaded.Tasks[0].Queue)
	}
	if todo := todoNow(s, p.Tasks[0].TodoID); todo.DoneAt != nil || todo.StartError != "" {
		t.Fatalf("the retried task must stay open and un-failed: %+v", todo)
	}
	if strings.Contains(feedKinds(s, "conv1"), "receipt") {
		t.Fatalf("a successful retry must leave no receipt: %s", feedKinds(s, "conv1"))
	}
}

// A task still refused after the queue bounds fails for good, with the ordinary failure receipt.
func TestAdmissionQueueTimeoutFailsWithReceipt(t *testing.T) {
	s, _, d := admissionHub(t)
	busyOverloaded(d)
	p, _ := queuedStart(t, s, "busy")

	if err := s.patchPlanTask(context.Background(), p.ID, 0, func(pt *PlanTask) {
		pt.Queue.Attempt = admissionQueueMaxAttempts
		pt.Queue.QueuedAt = time.Now().Add(-admissionQueueMaxWait - time.Minute)
		pt.Queue.NextAt = time.Now().Add(-time.Second)
	}); err != nil {
		t.Fatal(err)
	}
	s.sweepAdmissionQueue(context.Background())
	waitFor(t, "the over-bounds queued task to fail", func() bool {
		return todoNow(s, p.Tasks[0].TodoID).StartError != ""
	})
	loaded, err := s.loadPlan(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Tasks[0].Queue != nil || loaded.Tasks[0].Error == "" {
		t.Fatalf("after timeout the queue must clear and the error persist: %+v", loaded.Tasks[0])
	}
	if !strings.Contains(feedKinds(s, "conv1"), "receipt") {
		t.Fatalf("the timed-out task must get a failure receipt: %s", feedKinds(s, "conv1"))
	}
}

func TestAdmissionQueueTimeoutCannotFailNewRun(t *testing.T) {
	ctx := t.Context()
	database := todoTestDB(t)
	s, _, devices := admissionHubOn(t, database)
	busyOverloaded(devices)
	plan, todo := queuedStart(t, s, "busy")
	if err := s.failTodo(ctx, todo.ID, "Launch failed", plan.Tasks[0].run); err != nil {
		t.Fatal(err)
	}
	_, run, retried, err := s.reopenFailedTodo(ctx, todo.ID)
	if err != nil || !retried || run == nil {
		t.Fatalf("retry = %v, run = %+v, error = %v", retried, run, err)
	}
	timeOutQueue(t, s, plan.ID)
	loaded, err := s.loadPlan(ctx, plan.ID)
	if err != nil || loaded.Tasks[0].Queue != nil {
		t.Fatalf("obsolete queue was kept: %+v, %v", loaded, err)
	}
	state, err := database.ReadTodoState(ctx, todo.ID)
	if err != nil || state.State.RunEpoch != run.RunEpoch || state.State.ExecutionState != "queued" || state.Legacy.StartError != "" {
		t.Fatalf("the saved queue failed the new attempt: %+v, %v", state, err)
	}
}

// queuedRetryTimedOut runs a supervised task whose start the gate refuses until the queue times out, then a
// task_retry that is queued and times out again for the same reason. It returns the plan and todo, and checks the
// first timeout reached the supervisor before the retry.
func queuedRetryTimedOut(t *testing.T, s *Service, f *fakeHub, d *resourceDevs) (*TaskPlan, Todo) {
	t.Helper()
	busyOverloaded(d)
	p, todo := queuedStart(t, s, "busy")
	if p.Tasks[0].Queue == nil {
		t.Fatal("precondition: the task is queued")
	}
	timeOutQueue(t, s, p.ID)
	waitFor(t, "the first timeout", func() bool { return todoNow(s, todo.ID).DoneAt != nil })
	first := todoNow(s, todo.ID).StartError
	waitFor(t, "the first timeout told", func() bool { return len(f.notices()) == 1 })

	raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "reason": "再试一次"})
	if _, err := s.runTool(context.Background(), "server", "conv1", "task_retry", raw); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the retry to queue again", func() bool {
		loaded, err := s.loadPlan(context.Background(), p.ID)
		return err == nil && loaded.Tasks[0].Queue != nil && todoNow(s, todo.ID).DoneAt == nil
	})
	timeOutQueue(t, s, p.ID)
	waitFor(t, "the retry's timeout", func() bool { return todoNow(s, todo.ID).DoneAt != nil })
	if again := todoNow(s, todo.ID).StartError; again != first {
		t.Fatalf("precondition: the retry must time out for the same reason: %q, then %q", first, again)
	}
	return p, todoNow(s, todo.ID)
}

// A task_retry whose start waits in the queue and times out again, for the same gate reason, is still news to the
// supervisor: task_retry promised it how the retry ends (#6027).
func TestAdmissionQueueRetryThatTimesOutTheSameWayIsTold(t *testing.T) {
	s, f, d := supervisedQueueHub(t)
	queuedRetryTimedOut(t, s, f, d)
	waitFor(t, "the retry's timeout told", func() bool { return len(f.notices()) == 2 })
}

// A task_retry that timed out in the queue is given up as any failed retry is: its start reads failed with a gave_up
// step, and the next task_retry reopens the failed task in a new tab rather than retrying a kept tab under a task
// that already ended (#8092).
func TestAdmissionQueueTimedOutRetryIsGivenUp(t *testing.T) {
	s, f, d := supervisedQueueHub(t)
	p, todo := queuedRetryTimedOut(t, s, f, d)
	if r := remedyState(t, s, p.ID); r == nil || r.State != remedyFailed || r.Attempt != 1 || r.Pane != "" {
		t.Fatalf("the timed-out retry's start must read failed: %+v", r)
	}
	waitFor(t, "the gave_up step", func() bool {
		return slices.Contains(remedyHistory(t, s, todo.ID), feedStartRemedy+"/gave_up/hub")
	})

	raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "reason": "再试一次"})
	out, err := s.runTool(context.Background(), "server", "conv1", "task_retry", raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "retry 2 of") {
		t.Fatalf("the second task_retry: %q", out)
	}
	waitFor(t, "the failed task reopened and queued again", func() bool {
		loaded, err := s.loadPlan(context.Background(), p.ID)
		return err == nil && loaded.Tasks[0].Queue != nil && todoNow(s, todo.ID).DoneAt == nil
	})
}

// failedSignalled: a failed-start supervision signal for todo id waits to go out, or went out already.
func failedSignalled(s *Service, id string) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	_, waits := b.pending[id+"|"+sigFailed]
	_, sent := b.sent[id+"|"+sigFailed]
	return waits || sent
}

// passGateThenFail opens the gate on busy, makes its launcher fail, and runs the queue's due retry to its end.
func passGateThenFail(t *testing.T, s *Service, f *fakeHub, d *resourceDevs, p *TaskPlan, todoID string) {
	t.Helper()
	busyHealthy(d)
	f.setFailStart(errors.New("Failed to authenticate"))
	if err := s.patchPlanTask(context.Background(), p.ID, 0, func(pt *PlanTask) { pt.Queue.NextAt = time.Now().Add(-time.Second) }); err != nil {
		t.Fatal(err)
	}
	s.sweepAdmissionQueue(context.Background())
	waitFor(t, "the queued retry to fail", func() bool {
		return strings.Contains(todoNow(s, todoID).StartError, "Failed to authenticate")
	})
	waitFor(t, "the starts to finish their bookkeeping", func() bool { return s.taskStarting.Load() == 0 })
}

// A first start the gate parked whose retry gets past the gate and then fails for another reason is told as a first
// start's failure is: a receipt, the supervisor's signal, no queue record left, and a card that reads failed (#8092).
func TestAdmissionQueueRetryThatFailsPastTheGateIsTold(t *testing.T) {
	s, f, d := admissionHub(t)
	busyOverloaded(d)
	p, todo := queuedStart(t, s, "busy")
	if p.Tasks[0].Queue == nil || todo.DoneAt != nil {
		t.Fatalf("precondition: the open task is queued: %+v", p.Tasks[0].Queue)
	}
	passGateThenFail(t, s, f, d, p, todo.ID)
	if starts := taskStartMachines(f); len(starts) != 1 {
		t.Fatalf("precondition: the retry passed the gate and reached the node once: %v", starts)
	}
	if got := todoNow(s, todo.ID); got.DoneAt == nil {
		t.Fatalf("the task must have failed: %+v", got)
	}
	if kinds := feedKinds(s, "conv1"); strings.Count(kinds, feedReceipt) != 1 {
		t.Errorf("the failed start must leave one receipt: feed = %q", kinds)
	}
	if !failedSignalled(s, todo.ID) {
		t.Errorf("the supervisor must be signalled: pending = %v", pendingKinds(s, todo.ID))
	}
	loaded, err := s.loadPlan(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Tasks[0].Queue != nil {
		t.Errorf("the failed task must not keep its queue record: %+v", loaded.Tasks[0].Queue)
	}
	if card := queuedCard(t, s, p.ID); card.State != "failed" {
		t.Errorf("the card must read failed: %q (%s)", card.State, card.Reason)
	}
}

// The owner's Retry of a failed start that the gate parks, and that then fails past the gate, stays a retry: the first
// failure's receipt is the one receipt, as for a retry that was never queued; its queue record still ends.
func TestAdmissionQueueRetriedStartThatFailsPastTheGateKeepsOneReceipt(t *testing.T) {
	s, f, d := admissionHub(t)
	busyHealthy(d)
	f.setFailStart(errors.New("Failed to authenticate"))
	p, todo := queuedStart(t, s, "busy") // the gate is open; the launcher fails: a failed first start, told
	if todo.DoneAt == nil || strings.Count(feedKinds(s, "conv1"), feedReceipt) != 1 {
		t.Fatalf("precondition: a failed first start with its receipt: %+v, feed = %q", todo, feedKinds(s, "conv1"))
	}
	busyOverloaded(d)
	f.setFailStart(nil)
	if _, err := s.retryTask(context.Background(), todo.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the retry to be queued", func() bool {
		loaded, err := s.loadPlan(context.Background(), p.ID)
		return err == nil && loaded.Tasks[0].Queue != nil
	})
	waitFor(t, "the starts to finish their bookkeeping", func() bool { return s.taskStarting.Load() == 0 })
	passGateThenFail(t, s, f, d, p, todo.ID)
	if got := todoNow(s, todo.ID); got.DoneAt == nil {
		t.Fatalf("the retry must have failed: %+v", got)
	}
	if kinds := feedKinds(s, "conv1"); strings.Count(kinds, feedReceipt) != 1 {
		t.Errorf("a queued retry that fails must not add a second receipt: feed = %q", kinds)
	}
	if card := queuedCard(t, s, p.ID); card.State != "failed" {
		t.Errorf("the card must read failed: %q (%s)", card.State, card.Reason)
	}
}

// A task whose todo ended while queued simply drops the queue on the next sweep.
func TestAdmissionQueueDropsEndedTodo(t *testing.T) {
	s, _, d := admissionHub(t)
	busyOverloaded(d)
	p, _ := queuedStart(t, s, "busy")
	if err := s.failTodo(context.Background(), p.Tasks[0].TodoID, "owner gave up"); err != nil {
		t.Fatal(err)
	}
	if err := s.patchPlanTask(context.Background(), p.ID, 0, func(pt *PlanTask) { pt.Queue.NextAt = time.Now().Add(-time.Second) }); err != nil {
		t.Fatal(err)
	}
	s.sweepAdmissionQueue(context.Background())
	loaded, err := s.loadPlan(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Tasks[0].Queue != nil {
		t.Fatalf("the ended task's queue must clear: %+v", loaded.Tasks[0].Queue)
	}
}

// A due retry refused again keeps the first QueuedAt, counts the attempt on and schedules another wait.
func TestAdmissionQueueRepeatedRefusalCountsAttempts(t *testing.T) {
	s, _, d := admissionHub(t)
	busyOverloaded(d)
	p, _ := queuedStart(t, s, "busy")
	first := p.Tasks[0].Queue
	if first == nil || first.Attempt != 1 {
		t.Fatalf("precondition: %+v", first)
	}
	if err := s.patchPlanTask(context.Background(), p.ID, 0, func(pt *PlanTask) { pt.Queue.NextAt = time.Now().Add(-time.Second) }); err != nil {
		t.Fatal(err)
	}
	s.sweepAdmissionQueue(context.Background()) // the gate is still shut: the retry parks again
	waitFor(t, "the second refusal to be recorded", func() bool {
		loaded, err := s.loadPlan(context.Background(), p.ID)
		return err == nil && loaded.Tasks[0].Queue != nil && loaded.Tasks[0].Queue.Attempt == 2
	})
	loaded, err := s.loadPlan(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	q := loaded.Tasks[0].Queue
	if !q.QueuedAt.Equal(first.QueuedAt) {
		t.Fatalf("QueuedAt must be preserved: first=%v now=%v", first.QueuedAt, q.QueuedAt)
	}
	if !q.NextAt.After(time.Now()) {
		t.Fatalf("the next retry must wait: NextAt=%v", q.NextAt)
	}
	if todoNow(s, p.Tasks[0].TodoID).DoneAt != nil {
		t.Fatal("the re-parked task must stay open")
	}
}

func TestIsAdmissionDenied(t *testing.T) {
	s, _, d := admissionHub(t)
	busyOverloaded(d)
	_, err := s.admitTaskStart(context.Background(), admissionPlanTask("busy", machineFixed))
	if err == nil {
		t.Fatal("the overloaded machine must refuse")
	}
	if !isAdmissionDenied(err) {
		t.Fatalf("the gate's refusal must be typed as an admission denial: %v", err)
	}
	if isAdmissionDenied(machineOffline("box")) {
		t.Fatal("an unrelated error must not be classified as an admission denial")
	}
}

// An old started plan with a current queue record must still be a retry candidate (#7405).
func TestAdmissionQueueRetryStartsWhenGateOpensOnOlderPlan(t *testing.T) {
	url := newMigratedDatabase(t, db.ManagerSet)
	database, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	s, f, d := admissionHubOn(t, database)
	busyOverloaded(d)
	p, _ := queuedStart(t, s, "busy")
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `UPDATE task_plans SET created_at = $1 WHERE id = $2`, time.Now().Add(-2*time.Hour), p.ID); err != nil {
		t.Fatal(err)
	}
	busyHealthy(d)
	if err := s.patchPlanTask(context.Background(), p.ID, 0, func(pt *PlanTask) { pt.Queue.NextAt = time.Now().Add(-time.Second) }); err != nil {
		t.Fatal(err)
	}
	s.sweepAdmissionQueue(context.Background())
	waitFor(t, "the old plan's queued task to start", func() bool { return len(taskStartMachines(f)) == 1 })
	waitFor(t, "the old plan's queue to clear", func() bool {
		loaded, err := s.loadPlan(context.Background(), p.ID)
		return err == nil && loaded.Tasks[0].Queue == nil
	})
	if starts := taskStartMachines(f); len(starts) != 1 || starts[0] != "busy" {
		t.Fatalf("the old plan must start exactly once on its machine: %v", starts)
	}
}

// A durable queue record outlives the recent-update window, so a long outage must not abandon it (#7722).
func TestAdmissionQueueTimesOutAfterLookbackDowntime(t *testing.T) {
	url := newMigratedDatabase(t, db.ManagerSet)
	database, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	s, f, d := admissionHubOn(t, database)
	busyOverloaded(d)
	p, _ := queuedStart(t, s, "busy")
	if p.Tasks[0].Queue == nil {
		t.Fatal("precondition: the task is queued")
	}
	aged := time.Now().Add(-2 * time.Hour)
	if err := s.patchPlanTask(context.Background(), p.ID, 0, func(pt *PlanTask) {
		pt.Queue.QueuedAt = aged
		pt.Queue.NextAt = aged
	}); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `UPDATE task_plans SET created_at = $1, updated_at = $1 WHERE id = $2`, aged, p.ID); err != nil {
		t.Fatal(err)
	}

	busyHealthy(d)
	s.sweepAdmissionQueue(context.Background())
	waitFor(t, "the persisted queue to time out after downtime", func() bool {
		return todoNow(s, p.Tasks[0].TodoID).StartError != ""
	})
	wantError := i18n.T(s.lang(context.Background()), "assistant-tasks.admission_queue_timeout", i18n.Args{
		"limit": startfailure.WaitWords(s.lang(context.Background()), admissionQueueMaxWait), "reason": p.Tasks[0].Queue.Reason})
	todo := todoNow(s, p.Tasks[0].TodoID)
	if todo.DoneAt == nil || todo.StartError != wantError {
		t.Fatalf("the durable queue must end with its ordinary timeout: %+v, want %q", todo, wantError)
	}
	loaded, err := s.loadPlan(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Tasks[0].Queue != nil || loaded.Tasks[0].Error != wantError {
		t.Fatalf("the timed-out queue must clear and retain its error: %+v", loaded.Tasks[0])
	}
	if starts := taskStartMachines(f); len(starts) != 0 {
		t.Fatalf("an over-bounds queue must not start an Agent: %v", starts)
	}
	s.sweepAdmissionQueue(context.Background())
	if receipts := strings.Count(feedKinds(s, "conv1"), feedReceipt); receipts != 1 {
		t.Fatalf("the durable queue must produce exactly one failure receipt, got %d", receipts)
	}
}

// queueSettle waits until every async start a sweep launched has finished its queue bookkeeping, using a ticker so
// high-load CI runs do not spin in a hot yield loop while keeping zero fixed sleeps.
func queueSettle(t *testing.T, s *Service) {
	t.Helper()
	if s.taskStarting.Load() == 0 {
		return
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-tick.C:
			if s.taskStarting.Load() == 0 {
				return
			}
		case <-timeout.C:
			t.Fatal("timed out waiting for queued starts to settle")
		}
	}
}

// waitSignal blocks until ch is closed or fails the test after a bounded deadline, without fixed sleeps.
func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	select {
	case <-ch:
	case <-timeout.C:
		t.Fatalf("timed out waiting for %s", what)
	}
}

// withDirectionCap pins an admission setting carrying only a per-direction cap, so the direction line is the only
// gate line in play for the pull-forward tests.
func withDirectionCap(s *Service, byDirection map[string]int) {
	on := true
	s.admission.mu.Lock()
	s.admission.cached = &AdmissionSettings{Enabled: &on, DirectionCapByDirection: byDirection}
	s.admission.at = time.Now()
	s.admission.mu.Unlock()
}

// directionFullQueued parks one task on the direction line: a healthy machine, a cap of one for conv1, and one agent
// of conv1 whose fleet session is working a turn. The returned plan's queue entry has its NextAt in the future.
func directionFullQueued(t *testing.T, s *Service, d *resourceDevs) *TaskPlan {
	t.Helper()
	busyHealthy(d)
	withDirectionCap(s, map[string]int{"conv1": 1})
	runningTask(t, s, "holder", "conv1", "busy", "sh")
	admissionMarkWorking(s, "busy", "sh")
	p, _ := queuedStart(t, s, "busy")
	q := p.Tasks[0].Queue
	if q == nil || q.Key != "assistant-tasks.admission_direction_full" {
		t.Fatalf("precondition: the task waits on the direction line: %+v", q)
	}
	if !q.NextAt.After(time.Now()) {
		t.Fatal("precondition: NextAt is in the future")
	}
	return p
}

// loadedQueue reads plan id's single task's queue record back from the service.
func loadedQueue(t *testing.T, s *Service, id string) *TaskQueue {
	t.Helper()
	loaded, err := s.loadPlan(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return loaded.Tasks[0].Queue
}

// admissionHubWithStore builds an admissionHub backed by st so tests that need stored model profiles or todo-run hooks
// can run entirely in memory.
func admissionHubWithStore(t *testing.T, st Store) (*Service, *fakeHub, *resourceDevs) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.devices = []Device{
		{ID: "busy", Name: "Busy", Home: "/home/me", Online: true, Reachable: true},
		{ID: "idle", Name: "Idle", Home: "/home/me", Online: true, Reachable: true},
	}
	f.sessions["busy"], f.sessions["idle"] = nil, nil
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "work"}}
	s := newServiceOn(t, f, st)
	d := &resourceDevs{
		fleetDevs: newFleetDevs(),
		machines:  map[string]*proto.Machine{},
		samples:   map[string]*proto.MetricSample{},
		versions:  map[string]*bool{},
	}
	d.add("busy", "Busy")
	d.add("idle", "Idle")
	s.devs = d
	on := true
	s.admission.cached = &AdmissionSettings{Enabled: &on}
	s.admission.at = time.Now()
	s.admission.machineClaims = map[string]int{}
	s.admission.directionClaims = map[string]int{}
	return s, f, d
}

// Pull-forward test 1: a queued task whose direction frees starts on the next sweep even though NextAt is still in
// the future, and its queue record is dropped once the start links.
func TestAdmissionQueuePullsForwardWhenDirectionFrees(t *testing.T) {
	s, f, d := admissionHub(t)
	p := directionFullQueued(t, s, d)

	admissionMarkWorking(s, "busy") // the holder's turn ends: no working session remains in the fleet snapshot
	s.sweepAdmissionQueue(context.Background())
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 1 || got[0] != "busy" {
		t.Fatalf("the freed direction must pull exactly one start forward: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q != nil {
		t.Fatalf("the pulled-forward start cleared the gate and dropped its queue: %+v", q)
	}
}

// Pull-forward test 2: while the direction is still full, the sweep starts nothing and leaves NextAt untouched.
func TestAdmissionQueueHoldsWhenDirectionStillFull(t *testing.T) {
	s, f, d := admissionHub(t)
	p := directionFullQueued(t, s, d)
	nextAt := loadedQueue(t, s, p.ID).NextAt

	s.sweepAdmissionQueue(context.Background())

	if got := taskStartMachines(f); len(got) != 0 {
		t.Fatalf("a full direction must not pull a start forward: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q == nil || !q.NextAt.Equal(nextAt) || q.Attempt != 1 {
		t.Fatalf("the wait must stay untouched: %+v", q)
	}
}

// Pull-forward test 3: a process-cap refusal holds while the fleet count is at the cap and is pulled forward once a
// slot frees, never waiting for NextAt.
func TestAdmissionQueuePullsForwardWhenMachineLineFrees(t *testing.T) {
	s, f, d := admissionHub(t)
	healthyIdle(d)
	d.machines["busy"] = admissionMachine(8)
	// Load and memory healthy; the reported process count sits exactly on the default cap of 20.
	d.samples["busy"] = admissionSample(1.0, 16*1024*1024*1024, 2*1024*1024*1024, 20)
	p, _ := queuedStart(t, s, "busy")
	if q := loadedQueue(t, s, p.ID); q == nil || q.Key != "assistant-tasks.admission_procs" {
		t.Fatalf("precondition: parked on the process line: %+v", q)
	}
	nextAt := loadedQueue(t, s, p.ID).NextAt

	s.sweepAdmissionQueue(context.Background()) // the line is still at the cap
	if got := taskStartMachines(f); len(got) != 0 {
		t.Fatalf("a full process line must not pull a start forward: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q == nil || !q.NextAt.Equal(nextAt) {
		t.Fatalf("NextAt must stay untouched while the line is full: %+v", q)
	}

	// Room now: one process against the cap of 20.
	d.samples["busy"] = admissionSample(1.0, 16*1024*1024*1024, 2*1024*1024*1024, 1)
	s.sweepAdmissionQueue(context.Background())
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 1 || got[0] != "busy" {
		t.Fatalf("the freed process line must pull exactly one start forward: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q != nil {
		t.Fatalf("the pulled-forward start cleared the gate and dropped its queue: %+v", q)
	}
}

// Pull-forward test 4: a full launcher-group wait holds while the group is full and starts once a slot frees.
func TestAdmissionQueuePullsForwardWhenGroupFrees(t *testing.T) {
	s, f, d := admissionHub(t)
	p := fullPoolQueued(t, s, d)
	nextAt := loadedQueue(t, s, p.ID).NextAt

	s.sweepAdmissionQueue(context.Background()) // the holder still works a turn
	if got := taskStartMachines(f); len(got) != 0 {
		t.Fatalf("a full group must not pull a start forward: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q == nil || !q.NextAt.Equal(nextAt) {
		t.Fatalf("NextAt must stay untouched while the group is full: %+v", q)
	}

	admissionFleet(s, "idle", fleetRow{"sh", "work-2", false}) // the holder's turn ends: one group slot
	s.sweepAdmissionQueue(context.Background())
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 1 || got[0] != "busy" {
		t.Fatalf("the freed group must pull exactly one start forward: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q != nil {
		t.Fatalf("the pulled-forward start cleared the gate and dropped its queue: %+v", q)
	}
}

// Pull-forward test 5: an empty, wrapper or unknown key never pulls a start forward, even with every real line clear.
func TestAdmissionQueueDoesNotPullForwardUnknownReason(t *testing.T) {
	for _, key := range []string{"", "assistant-tasks.admission_refused", "assistant-tasks.admission_not_a_line"} {
		t.Run("key="+key, func(t *testing.T) {
			s, f, d := admissionHub(t)
			busyOverloaded(d)
			p, _ := queuedStart(t, s, "busy")
			if err := s.patchPlanTask(context.Background(), p.ID, 0, func(pt *PlanTask) {
				pt.Queue.Key = key
			}); err != nil {
				t.Fatal(err)
			}
			nextAt := loadedQueue(t, s, p.ID).NextAt
			busyHealthy(d) // every real gate line passes now

			s.sweepAdmissionQueue(context.Background())

			if got := taskStartMachines(f); len(got) != 0 {
				t.Fatalf("key %q must never pull a start forward: %v", key, got)
			}
			if q := loadedQueue(t, s, p.ID); q == nil || !q.NextAt.Equal(nextAt) || q.Attempt != 1 {
				t.Fatalf("the wait must stay untouched for key %q: %+v", key, q)
			}
		})
	}
}

// Pull-forward test 6: directionLineClear matches placementViolationLocked on main, which refuses whenever
// running >= lim.directionCap: a non-positive limit never reports clear, while a positive limit clears only below cap.
func TestAdmissionQueueDirectionLineClearMatchesGate(t *testing.T) {
	cases := []struct {
		name            string
		inFlight, limit int
		want            bool
	}{
		{"zero limit with nothing running", 0, 0, false},
		{"zero limit under load", 1, 0, false},
		{"negative limit with nothing running", 0, -1, false},
		{"negative limit under load", 7, -1, false},
		{"bounded with room", 0, 1, true},
		{"bounded below a larger cap", 7, 8, true},
		{"bounded at the cap", 1, 1, false},
		{"bounded at a larger cap", 8, 8, false},
		{"bounded over the cap", 9, 8, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := directionLineClear(c.inFlight, c.limit); got != c.want {
				t.Errorf("directionLineClear(inFlight=%d, limit=%d) = %v, want %v", c.inFlight, c.limit, got, c.want)
			}
		})
	}
}

// Pull-forward test 7: an early retry the gate refuses again counts another attempt, clears Claimed, and reschedules
// NextAt, keeping the task queued; while the new line stays shut, another sweep cannot retry it a second time.
func TestAdmissionQueuePullForwardStillRefusedCountsAttempt(t *testing.T) {
	s, f, d := admissionHub(t)
	p := directionFullQueued(t, s, d) // parked on the direction line, NextAt about 90 seconds out
	first := loadedQueue(t, s, p.ID)

	// The direction frees, so the read-only line check pulls the retry forward; the machine is overloaded, so the
	// atomic gate refuses it again on the load line.
	admissionMarkWorking(s, "busy")
	busyOverloaded(d)
	s.sweepAdmissionQueue(context.Background())
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 0 {
		t.Fatalf("a retry refused at the gate must not reach a node: %v", got)
	}
	q := loadedQueue(t, s, p.ID)
	if q == nil || q.Attempt != first.Attempt+1 || q.Claimed {
		t.Fatalf("the second refusal must count one more attempt and clear Claimed: %+v", q)
	}
	if !q.QueuedAt.Equal(first.QueuedAt) {
		t.Fatalf("QueuedAt must be preserved across the re-park: first=%v now=%v", first.QueuedAt, q.QueuedAt)
	}
	if !q.NextAt.After(time.Now()) {
		t.Fatalf("NextAt must be rescheduled into the future: %v", q.NextAt)
	}
	if q.Key != "assistant-tasks.admission_load" {
		t.Fatalf("the re-park must name the machine line now holding the task: %q", q.Key)
	}
	if todoNow(s, p.Tasks[0].TodoID).DoneAt != nil {
		t.Fatal("the re-parked task must stay open")
	}

	// The load line is still shut and NextAt is in the future: a further sweep neither retries nor counts anything.
	s.sweepAdmissionQueue(context.Background())
	if again := loadedQueue(t, s, p.ID); again.Attempt != q.Attempt || !again.NextAt.Equal(q.NextAt) {
		t.Fatalf("the not-yet-due entry must wait untouched: %+v", again)
	}
}

// Pull-forward test 8: a claimed queue entry never starts, even with its line clear: the sweep must not launch the
// same task a second time while its owning start is in flight.
func TestAdmissionQueuePullForwardNeverStartsTwice(t *testing.T) {
	s, f, d := admissionHub(t)
	busyOverloaded(d)
	p, _ := queuedStart(t, s, "busy")
	if err := s.patchPlanTask(context.Background(), p.ID, 0, func(pt *PlanTask) {
		pt.Queue.Claimed = true
	}); err != nil {
		t.Fatal(err)
	}
	nextAt := loadedQueue(t, s, p.ID).NextAt
	busyHealthy(d) // the machine line passes, but the entry is claimed

	s.sweepAdmissionQueue(context.Background())
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 0 {
		t.Fatalf("a claimed entry must not be swept into a second start: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q == nil || !q.Claimed || !q.NextAt.Equal(nextAt) {
		t.Fatalf("the claimed wait must be kept untouched: %+v", q)
	}
}

// While a facts-line retry's session.start is in flight, a second sweep must not dispatch the same queued task a
// second time even though the load line still reads clear; releasing the first start clears the queue.
func TestAdmissionQueueInFlightRetryDoesNotDoubleDispatch(t *testing.T) {
	s, f, d := admissionHub(t)
	busyOverloaded(d)
	p, _ := queuedStart(t, s, "busy")
	if q := loadedQueue(t, s, p.ID); q == nil || q.Key != "assistant-tasks.admission_load" {
		t.Fatalf("precondition: parked on load line: %+v", q)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var firstStart atomic.Bool
	f.mu.Lock()
	f.onStart = func(fh *fakeHub, _ map[string]any) {
		if firstStart.CompareAndSwap(false, true) {
			close(entered)
			// Release fh.mu while suspended so concurrent sweeps can read settings/devices without deadlocking.
			fh.mu.Unlock()
			<-release
			fh.mu.Lock()
		}
	}
	f.mu.Unlock()

	busyHealthy(d)
	s.sweepAdmissionQueue(context.Background())
	waitSignal(t, entered, "first session.start to be in flight")

	if q := loadedQueue(t, s, p.ID); q == nil || !q.Claimed {
		t.Fatalf("in-flight retry must hold Claimed=true: %+v", q)
	}

	// Second sweep while the first session.start is still suspended and the load line still reads clear.
	s.sweepAdmissionQueue(context.Background())
	if got := taskStartMachines(f); len(got) != 1 {
		close(release)
		queueSettle(t, s)
		t.Fatalf("two sweeps dispatched the same queued task %d times: %v", len(got), got)
	}

	close(release)
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 1 || got[0] != "busy" {
		t.Fatalf("expected exactly one session.start after release, got %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q != nil {
		t.Fatalf("queue must clear once the in-flight start finishes: %+v", q)
	}
	if todo := todoNow(s, p.Tasks[0].TodoID); todo.DoneAt != nil || todo.StartError != "" {
		t.Fatalf("task must remain open and un-failed: %+v", todo)
	}
}

// An in-flight retry that gets refused again by the gate resets Claimed to false, allowing a later sweep to pull the
// task forward once the new gate line clears.
func TestAdmissionQueueInFlightReRefusalUnclaimsAndPullsForwardLater(t *testing.T) {
	s, f, d := admissionHub(t)
	p := directionFullQueued(t, s, d)

	entered := make(chan struct{})
	release := make(chan struct{})
	f.mu.Lock()
	f.onDevicesList = func() {
		close(entered)
		<-release
	}
	f.mu.Unlock()

	// Direction frees so the first sweep pulls forward, but machine load is now high so the gate will refuse again.
	admissionMarkWorking(s, "busy")
	busyOverloaded(d)
	s.sweepAdmissionQueue(context.Background())
	waitSignal(t, entered, "first retry to enter placement lookup")

	if q := loadedQueue(t, s, p.ID); q == nil || !q.Claimed {
		close(release)
		queueSettle(t, s)
		t.Fatalf("in-flight retry must hold Claimed=true while suspended: %+v", q)
	}

	// A second sweep while the first retry is still in flight must not dispatch a concurrent attempt.
	s.sweepAdmissionQueue(context.Background())

	close(release)
	queueSettle(t, s)

	q := loadedQueue(t, s, p.ID)
	if q == nil || q.Claimed || q.Attempt != 2 || q.Key != "assistant-tasks.admission_load" || !q.NextAt.After(time.Now()) {
		t.Fatalf("re-refused retry must clear Claimed and park on load line: %+v", q)
	}
	if got := taskStartMachines(f); len(got) != 0 {
		t.Fatalf("re-refused retry must not start a session: %v", got)
	}

	// Once load recovers (while NextAt is still in the future), the next sweep pulls it forward immediately.
	busyHealthy(d)
	s.sweepAdmissionQueue(context.Background())
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 1 || got[0] != "busy" {
		t.Fatalf("freed line after re-refusal must pull forward exactly once: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q != nil {
		t.Fatalf("queue must clear after successful pull-forward: %+v", q)
	}
}

// admissionQueueTestStore wraps profileTaskStore with a TaskPlansQueued implementation that locks planMu, matching
// profileTaskStore's CreateTaskPlan/TaskPlan/UpdateTaskPlan locking under -race.
type admissionQueueTestStore struct {
	*profileTaskStore
}

func newAdmissionQueueTestStore() *admissionQueueTestStore {
	return &admissionQueueTestStore{
		profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
	}
}

func (st *admissionQueueTestStore) TaskPlansQueued(_ context.Context, _ time.Time) ([]db.TaskPlanRow, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	out := make([]db.TaskPlanRow, 0, len(st.plans))
	for _, row := range st.plans {
		row.Tasks = slices.Clone(row.Tasks)
		out = append(out, row)
	}
	return out, nil
}

// When pt.Launcher is empty and pt.Tier resolves to a launcher inside a capped group (while the default launcher is
// ungrouped), sweeps while the group is full must not churn; once the group frees, one sweep pulls the task forward
// immediately.
func TestAdmissionQueueTierGroupRespectsResolvedLauncher(t *testing.T) {
	ctx := context.Background()
	st := newAdmissionQueueTestStore()
	s, f, d := admissionHubWithStore(t, st)
	healthyIdle(d)
	busyHealthy(d)

	// Active profile maps tier "capped" to launcher "work", while default launcher "claude" is NOT in any group.
	if err := st.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1,
		Profiles: []models.ModelProfile{{
			ID:    "perf",
			Name:  "Performance",
			Tiers: map[string]models.ModelTier{"capped": {Launcher: "work"}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "perf"}); err != nil {
		t.Fatal(err)
	}
	one := testPool
	one.Cap = 1
	withLauncherGroups(s, one)
	runningTask(t, s, "holder", "dir-9", "idle", "sh")
	admissionFleet(s, "idle", fleetRow{"sh", "work-2", true})

	todo, err := s.createTodo(ctx, "tier-grouped", "tier-grouped", "conv1", "plan_tier_q")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, "conv1", nil, 0, "")
	task := PlanTask{
		TodoID:        todo.ID,
		Title:         "tier-grouped",
		Prompt:        "do work",
		Machine:       "busy",
		MachinePolicy: machineFixed,
		Cwd:           "/home/me/code/app",
		Tier:          "capped", // Launcher intentionally empty: resolved via tier at dispatch
	}
	p := &TaskPlan{
		ID:           "plan_tier_q",
		Conversation: "conv1",
		State:        planStarted,
		Tasks:        []PlanTask{task},
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}
	if err := s.savePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	s.startPlanTask(p.ID, p.Conversation, 0, task, false)

	loaded, err := s.loadPlan(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	pt := loaded.Tasks[0]
	if pt.Launcher != "" || pt.Tier != "capped" {
		t.Fatalf("precondition: stored task must keep empty Launcher with Tier: launcher=%q tier=%q", pt.Launcher, pt.Tier)
	}
	if pt.Queue == nil || pt.Queue.Key != admissionGroupFullKey || pt.Queue.Attempt != 1 || !pt.Queue.NextAt.After(time.Now()) {
		t.Fatalf("precondition: tier task parked on full group: %+v", pt.Queue)
	}
	nextAt := pt.Queue.NextAt

	// Consecutive sweeps while the tier's launcher group is full must NOT churn (Attempt and NextAt unchanged, 0 starts).
	s.sweepAdmissionQueue(ctx)
	queueSettle(t, s)
	s.sweepAdmissionQueue(ctx)
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 0 {
		t.Fatalf("full tier launcher group must not trigger starts: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q == nil || q.Attempt != 1 || !q.NextAt.Equal(nextAt) || q.Claimed {
		t.Fatalf("full tier launcher group must not churn queue state: %+v", q)
	}

	// Free the group slot: a single sweep must immediately pull the tier task forward before NextAt.
	admissionFleet(s, "idle", fleetRow{"sh", "work-2", false})
	s.sweepAdmissionQueue(ctx)
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 1 || got[0] != "busy" {
		t.Fatalf("freed tier launcher group must pull forward exactly once: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q != nil {
		t.Fatalf("queue must clear after pulled-forward tier start: %+v", q)
	}
}

type failingTodoRunStore struct {
	*admissionQueueTestStore
	failQueueOnce atomic.Bool
}

func (st *failingTodoRunStore) ReadTodoRun(_ context.Context, _ string) (db.TodoRun, error) {
	return db.TodoRun{}, nil
}

func (st *failingTodoRunStore) QueueTodoRun(_ context.Context, _ string, _ bool, expected *db.TodoRun) (db.TodoRun, error) {
	if st.failQueueOnce.CompareAndSwap(true, false) {
		return db.TodoRun{}, errors.New("transient dispatch store error")
	}
	if expected != nil {
		return *expected, nil
	}
	return db.TodoRun{}, nil
}

// If runPlanTaskStart returns early without clearing or re-parking (such as a transient store error in queuePlanTodo),
// the completion hook releases Claimed so the queued task never deadlocks.
func TestAdmissionQueueEarlyReturnReleasesClaim(t *testing.T) {
	ctx := context.Background()
	st := &failingTodoRunStore{admissionQueueTestStore: newAdmissionQueueTestStore()}
	s, f, d := admissionHubWithStore(t, st)
	busyOverloaded(d)
	p, _ := queuedStart(t, s, "busy")
	if q := loadedQueue(t, s, p.ID); q == nil || q.Key != "assistant-tasks.admission_load" {
		t.Fatalf("precondition: parked on load line: %+v", q)
	}

	// Arm a transient QueueTodoRun failure on the first retry, then open the gate.
	st.failQueueOnce.Store(true)
	busyHealthy(d)
	s.sweepAdmissionQueue(ctx)
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 0 {
		t.Fatalf("early-returned retry must not have reached node: %v", got)
	}
	q := loadedQueue(t, s, p.ID)
	if q == nil || q.Claimed || q.Attempt != 1 {
		t.Fatalf("early-returned retry must release Claimed instead of deadlocking: %+v", q)
	}

	// The next sweep succeeds normally once the transient store error has passed.
	s.sweepAdmissionQueue(ctx)
	queueSettle(t, s)

	if got := taskStartMachines(f); len(got) != 1 || got[0] != "busy" {
		t.Fatalf("unclaimed retry must start on the next sweep: %v", got)
	}
	if q := loadedQueue(t, s, p.ID); q != nil {
		t.Fatalf("queue must clear after recovered retry starts: %+v", q)
	}
}

// admissionQueueRestartStore combines heldRestartStore's durable in-memory to-dos/agents with task-plan storage so
// hub restarts can be exercised deterministically across fresh Service instances without Postgres.
type admissionQueueRestartStore struct {
	*heldRestartStore
	planMu sync.Mutex
	plans  map[string]db.TaskPlanRow
}

func newAdmissionQueueRestartStore() *admissionQueueRestartStore {
	return &admissionQueueRestartStore{
		heldRestartStore: newHeldRestartStore(),
		plans:            map[string]db.TaskPlanRow{},
	}
}

func (st *admissionQueueRestartStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	p.Tasks = slices.Clone(p.Tasks)
	st.plans[p.ID] = p
	return nil
}

func (st *admissionQueueRestartStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	p, ok := st.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	p.Tasks = slices.Clone(p.Tasks)
	return &p, nil
}

func (st *admissionQueueRestartStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	p, ok := st.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State, p.Tasks, p.UpdatedAt = to, slices.Clone(tasks), at
	st.plans[id] = p
	return true, nil
}

func (st *admissionQueueRestartStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	var out []db.TaskPlanRow
	for _, row := range st.plans {
		if row.Conversation != conversation {
			continue
		}
		row.Tasks = slices.Clone(row.Tasks)
		out = append(out, row)
	}
	return out, nil
}

func (st *admissionQueueRestartStore) TaskPlansQueued(_ context.Context, _ time.Time) ([]db.TaskPlanRow, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	out := make([]db.TaskPlanRow, 0, len(st.plans))
	for _, row := range st.plans {
		row.Tasks = slices.Clone(row.Tasks)
		out = append(out, row)
	}
	return out, nil
}

func (*admissionQueueRestartStore) AppendFeed(context.Context, db.FeedRow) error { return nil }

func (st *admissionQueueRestartStore) FailTodo(_ context.Context, id, startError string, at time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.todos[id]
	if !ok {
		return nil, nil
	}
	r.DoneAt = &at
	r.StartError = startError
	r.UpdatedAt = at
	st.todos[id] = r
	cp := r
	return &cp, nil
}

// A persisted Claimed=true admission-queue entry left behind when a hub restarts must be unclaimed by startup
// recovery so the new process resumes retrying per NextAt instead of stranding the task forever, while no-replay
// and specialized queue claims stay untouched across restarts.
func TestAdmissionQueueRecoversStaleClaimAfterRestart(t *testing.T) {
	t.Run("unclaims_stale_claim_and_starts_when_gate_opens", func(t *testing.T) {
		ctx := context.Background()
		st := newAdmissionQueueRestartStore()
		old, _, d1 := admissionHubWithStore(t, st)
		busyOverloaded(d1)

		todo, err := old.createTodo(ctx, "Queued task", "Do work", "conv1", "plan_restart_claim")
		if err != nil {
			t.Fatal(err)
		}
		task := admissionPlanTask("busy", machineFixed)
		task.TodoID = todo.ID
		p := &TaskPlan{
			ID:           "plan_restart_claim",
			Conversation: "conv1",
			State:        planStarted,
			Tasks:        []PlanTask{*task},
			CreatedAt:    time.Now().UTC().Add(-2 * time.Minute),
			UpdatedAt:    time.Now().UTC().Add(-2 * time.Minute),
		}
		if err := old.savePlan(ctx, p); err != nil {
			t.Fatal(err)
		}
		old.startPlanTask(p.ID, p.Conversation, 0, *task, false)
		if q := loadedQueue(t, old, p.ID); q == nil || q.Key != "assistant-tasks.admission_load" || q.Claimed {
			t.Fatalf("precondition: parked unclaimed on load line: %+v", q)
		}

		// Persist a stale Claimed=true entry with NextAt pushed out by admissionQueueMaxWait, matching a crash
		// mid-retryQueuedStart in the previous hub process.
		if err := old.patchPlanTask(ctx, p.ID, 0, func(pt *PlanTask) {
			pt.Queue.Claimed = true
			pt.Queue.NextAt = time.Now().UTC().Add(admissionQueueMaxWait)
		}); err != nil {
			t.Fatal(err)
		}

		// Construct a new Service on the same store to simulate a hub restart.
		restarted, f2, d2 := admissionHubWithStore(t, st)
		busyHealthy(d2)

		if err := restarted.recoverTaskStarts(ctx, restarted.tasks.recoverBefore); err != nil {
			t.Fatal(err)
		}
		q := loadedQueue(t, restarted, p.ID)
		if q == nil || q.Claimed || q.Attempt != 1 {
			t.Fatalf("startup recovery must unclaim stale admission-queue entry: %+v", q)
		}
		if q.NextAt.After(time.Now().UTC()) {
			t.Fatalf("stale max-wait NextAt must be pulled back so recovery resumes promptly: %v", q.NextAt)
		}
		if got := taskStartMachines(f2); len(got) != 0 {
			t.Fatalf("recovery itself must not launch before the queue sweep: %v", got)
		}

		restarted.sweepAdmissionQueue(ctx)
		queueSettle(t, restarted)

		if got := taskStartMachines(f2); len(got) != 1 || got[0] != "busy" {
			t.Fatalf("recovered entry must start once on sweep: %v", got)
		}
		if q := loadedQueue(t, restarted, p.ID); q != nil {
			t.Fatalf("queue must clear after recovered start succeeds: %+v", q)
		}
		if got := todoNow(restarted, todo.ID); got.DoneAt != nil || got.StartError != "" || len(got.Agents) != 1 {
			t.Fatalf("recovered todo must stay open with one linked agent: %+v", got)
		}
	})

	t.Run("unclaims_future_next_at_and_resumes_when_due", func(t *testing.T) {
		ctx := context.Background()
		st := newAdmissionQueueRestartStore()
		old, _, d1 := admissionHubWithStore(t, st)
		busyOverloaded(d1)

		todo, err := old.createTodo(ctx, "Queued due task", "Do work", "conv1", "plan_restart_due")
		if err != nil {
			t.Fatal(err)
		}
		task := admissionPlanTask("busy", machineFixed)
		task.TodoID = todo.ID
		nextAt := time.Now().UTC().Add(30 * time.Second)
		task.Queue = &TaskQueue{
			Reason:   "Machine busy",
			Key:      "assistant-tasks.admission_load",
			Attempt:  1,
			QueuedAt: time.Now().UTC().Add(-time.Minute),
			NextAt:   nextAt,
			Claimed:  true,
		}
		p := &TaskPlan{
			ID:           "plan_restart_due",
			Conversation: "conv1",
			State:        planStarted,
			Tasks:        []PlanTask{*task},
			CreatedAt:    time.Now().UTC().Add(-time.Minute),
			UpdatedAt:    time.Now().UTC().Add(-time.Second),
		}
		if err := old.savePlan(ctx, p); err != nil {
			t.Fatal(err)
		}

		restarted, f2, d2 := admissionHubWithStore(t, st)
		busyOverloaded(d2)

		if err := restarted.recoverTaskStarts(ctx, restarted.tasks.recoverBefore); err != nil {
			t.Fatal(err)
		}
		q := loadedQueue(t, restarted, p.ID)
		if q == nil || q.Claimed || !q.NextAt.Equal(nextAt) {
			t.Fatalf("startup recovery must unclaim while preserving in-interval NextAt: %+v", q)
		}

		// Still overloaded and NextAt still in the future: sweep waits without churning.
		restarted.sweepAdmissionQueue(ctx)
		queueSettle(t, restarted)
		if got := taskStartMachines(f2); len(got) != 0 {
			t.Fatalf("shut gate before NextAt must not start: %v", got)
		}

		// Once NextAt arrives and the gate opens, the task starts normally.
		if err := restarted.patchPlanTask(ctx, p.ID, 0, func(pt *PlanTask) {
			pt.Queue.NextAt = time.Now().UTC().Add(-time.Second)
		}); err != nil {
			t.Fatal(err)
		}
		busyHealthy(d2)
		restarted.sweepAdmissionQueue(ctx)
		queueSettle(t, restarted)

		if got := taskStartMachines(f2); len(got) != 1 || got[0] != "busy" {
			t.Fatalf("due recovered entry must start once: %v", got)
		}
		if q := loadedQueue(t, restarted, p.ID); q != nil {
			t.Fatalf("queue must clear once started: %+v", q)
		}
	})

	t.Run("preserves_no_replay_and_specialized_claims_across_restart", func(t *testing.T) {
		ctx := context.Background()
		st := newAdmissionQueueRestartStore()
		old, _, _ := admissionHubWithStore(t, st)
		now := time.Now().UTC()

		cases := []struct {
			name string
			plan string
			make func(*PlanTask)
		}{
			{
				name: "handoff",
				plan: "plan_restart_handoff",
				make: func(pt *PlanTask) {
					pt.HandoffID = "handoff_restart_no_replay"
					pt.Queue = &TaskQueue{
						Reason:   "Machine busy",
						Key:      "assistant-tasks.admission_load",
						Attempt:  1,
						QueuedAt: now.Add(-time.Minute),
						NextAt:   now.Add(-time.Second),
						Claimed:  true,
					}
				},
			},
			{
				name: "gateway_quota",
				plan: "plan_restart_gateway",
				make: func(pt *PlanTask) {
					pt.Queue = &TaskQueue{
						Reason:   "Quota wait",
						Key:      gatewayQuotaWaitKey,
						Attempt:  1,
						QueuedAt: now.Add(-time.Minute),
						NextAt:   now.Add(-time.Second),
						Claimed:  true,
						Gateway: &taskGatewayWait{
							Pool:     models.GatewayQuotaPool{Source: "gw1", Provider: "claude"},
							Launcher: "work",
							Since:    now.Add(-time.Minute),
							Deadline: now.Add(time.Hour),
						},
					}
				},
			},
			{
				name: "workspace_queue",
				plan: "plan_restart_workspace",
				make: func(pt *PlanTask) {
					pt.Queue = &TaskQueue{
						Reason:   "Workspace busy",
						Key:      workspaceQueueKey,
						Attempt:  1,
						QueuedAt: now.Add(-time.Minute),
						NextAt:   now.Add(-time.Second),
						Claimed:  true,
						Workspace: &taskWorkspaceWait{
							Machine: "busy",
							Path:    "/home/me/code/app",
							OwnerID: "todo_owner",
						},
					}
				},
			},
			{
				name: "request_gate",
				plan: "plan_restart_request_gate",
				make: func(pt *PlanTask) {
					pt.RequestGate = "todo_req_root"
					pt.Queue = &TaskQueue{
						Reason:   "Request unconfirmed",
						Key:      requestGateKey,
						Attempt:  1,
						QueuedAt: now.Add(-time.Minute),
						NextAt:   now.Add(-time.Second),
						Claimed:  true,
					}
				},
			},
		}

		for _, tc := range cases {
			todo, err := old.createTodo(ctx, "No-replay "+tc.name, "Do work", "conv1", tc.plan)
			if err != nil {
				t.Fatal(err)
			}
			task := admissionPlanTask("busy", machineFixed)
			task.TodoID = todo.ID
			tc.make(task)
			p := &TaskPlan{
				ID:           tc.plan,
				Conversation: "conv1",
				State:        planStarted,
				Tasks:        []PlanTask{*task},
				CreatedAt:    now.Add(-time.Minute),
				UpdatedAt:    now.Add(-time.Second),
			}
			if err := old.savePlan(ctx, p); err != nil {
				t.Fatal(err)
			}
		}

		restarted, f2, d2 := admissionHubWithStore(t, st)
		busyHealthy(d2)

		if err := restarted.recoverTaskStarts(ctx, restarted.tasks.recoverBefore); err != nil {
			t.Fatal(err)
		}
		restarted.sweepAdmissionQueue(ctx)
		queueSettle(t, restarted)

		if got := taskStartMachines(f2); len(got) != 0 {
			t.Fatalf("no-replay claims must not be replayed across restart: %v", got)
		}
		for _, tc := range cases {
			q := loadedQueue(t, restarted, tc.plan)
			if q == nil || !q.Claimed {
				t.Fatalf("%s claim must stay Claimed=true across restart: %+v", tc.name, q)
			}
		}
	})

	t.Run("clears_stale_claim_for_already_linked_todo_on_restart", func(t *testing.T) {
		ctx := context.Background()
		st := newAdmissionQueueRestartStore()
		old, _, _ := admissionHubWithStore(t, st)
		now := time.Now().UTC()

		todo, err := old.createTodo(ctx, "Already linked", "Do work", "conv1", "plan_restart_linked")
		if err != nil {
			t.Fatal(err)
		}
		if err := old.linkTodoAgent(ctx, todo.ID, "busy", "existing-agent", todo.Title, "/home/me/code/app", "claude"); err != nil {
			t.Fatal(err)
		}
		task := admissionPlanTask("busy", machineFixed)
		task.TodoID = todo.ID
		task.Queue = &TaskQueue{
			Reason:   "Machine busy",
			Key:      "assistant-tasks.admission_load",
			Attempt:  1,
			QueuedAt: now.Add(-time.Minute),
			NextAt:   now.Add(-time.Second),
			Claimed:  true,
		}
		p := &TaskPlan{
			ID:           "plan_restart_linked",
			Conversation: "conv1",
			State:        planStarted,
			Tasks:        []PlanTask{*task},
			CreatedAt:    now.Add(-time.Minute),
			UpdatedAt:    now.Add(-time.Second),
		}
		if err := old.savePlan(ctx, p); err != nil {
			t.Fatal(err)
		}

		restarted, f2, d2 := admissionHubWithStore(t, st)
		busyHealthy(d2)

		if err := restarted.recoverTaskStarts(ctx, restarted.tasks.recoverBefore); err != nil {
			t.Fatal(err)
		}
		restarted.sweepAdmissionQueue(ctx)
		queueSettle(t, restarted)

		if got := taskStartMachines(f2); len(got) != 0 {
			t.Fatalf("already-linked todo must not launch a duplicate start: %v", got)
		}
		if q := loadedQueue(t, restarted, p.ID); q != nil {
			t.Fatalf("stale claim for already-linked todo must be cleared: %+v", q)
		}
	})
}

// queuedHandoffStart persists a pending TodoContextHandoff and parks its handoff PlanTask on busy's load line.
func queuedHandoffStart(t *testing.T, s *Service, d *resourceDevs, planID string, mutate func(*PlanTask, Todo)) (*TaskPlan, Todo, TodoContextHandoff) {
	t.Helper()
	ctx := context.Background()
	busyOverloaded(d)
	todo, err := s.createTodo(ctx, "Handoff queued task", "Continue work", "conv1", planID)
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, "conv1", nil, 0, "")
	saved, created, err := s.persistTodoContextHandoff(ctx, TodoContextHandoff{
		ID:             "handoff_" + planID,
		OperationID:    "op_" + planID,
		TodoID:         todo.ID,
		Summary:        "Carry forward prior findings.",
		DeliveryStatus: handoffDeliveryPending,
		CreatedAt:      time.Now().UTC(),
		UpdatedAt:      time.Now().UTC(),
	})
	if err != nil || !created {
		t.Fatalf("persist handoff: created=%v err=%v", created, err)
	}
	task := admissionPlanTask("busy", machineFixed)
	task.TodoID = todo.ID
	task.HandoffID = saved.ID
	task.HandoffOperationID = saved.OperationID
	if mutate != nil {
		mutate(task, todo)
	}
	p := &TaskPlan{
		ID:           planID,
		Conversation: "conv1",
		State:        planStarted,
		Tasks:        []PlanTask{*task},
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}
	if err := s.savePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	s.startPlanTask(p.ID, p.Conversation, 0, *task, false)
	loaded, err := s.loadPlan(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	q := loaded.Tasks[0].Queue
	if q == nil || q.Key != "assistant-tasks.admission_load" || q.Claimed {
		t.Fatalf("precondition: handoff task parked unclaimed on load line: %+v", q)
	}
	if !loaded.Tasks[0].startWithoutReplay() {
		t.Fatal("precondition: handoff task must have startWithoutReplay=true")
	}
	return loaded, todoNow(s, todo.ID), saved
}

// A no-replay handoff task whose queued retry returns early BEFORE any node launch is attempted (such as a transient
// QueueTodoRun error or a newly enabled request gate) must release or clear its claim instead of wedging forever,
// while an actual unconfirmed node launch must keep Claimed=true and never replay.
func TestAdmissionQueueHandoffEarlyReturnReleasesClaim(t *testing.T) {
	t.Run("transient_queue_todo_run_error_unclaims_and_retries", func(t *testing.T) {
		ctx := context.Background()
		st := &failingTodoRunStore{admissionQueueTestStore: newAdmissionQueueTestStore()}
		s, f, d := admissionHubWithStore(t, st)
		p, _, handoff := queuedHandoffStart(t, s, d, "plan_handoff_run_err", nil)

		// Arm a transient QueueTodoRun error before launch, then open the admission gate.
		st.failQueueOnce.Store(true)
		busyHealthy(d)
		s.sweepAdmissionQueue(ctx)
		queueSettle(t, s)

		if got := taskStartMachines(f); len(got) != 0 {
			t.Fatalf("pre-launch QueueTodoRun failure must not reach node: %v", got)
		}
		q := loadedQueue(t, s, p.ID)
		if q == nil || q.Claimed || q.Attempt != 1 {
			t.Fatalf("handoff pre-launch failure must unclaim so next sweep retries: %+v", q)
		}
		gotHandoff, err := s.getTodoContextHandoff(ctx, handoff.ID)
		if err != nil || gotHandoff == nil || gotHandoff.DeliveryStatus != handoffDeliveryPending {
			t.Fatalf("pre-launch failure must keep handoff pending: %+v err=%v", gotHandoff, err)
		}

		// Next sweep succeeds once the transient store error has passed.
		s.sweepAdmissionQueue(ctx)
		queueSettle(t, s)

		if got := taskStartMachines(f); len(got) != 1 || got[0] != "busy" {
			t.Fatalf("unclaimed handoff retry must start once on next sweep: %v", got)
		}
		if q := loadedQueue(t, s, p.ID); q != nil {
			t.Fatalf("queue must clear after handoff retry succeeds: %+v", q)
		}
		gotHandoff, err = s.getTodoContextHandoff(ctx, handoff.ID)
		if err != nil || gotHandoff == nil || gotHandoff.DeliveryStatus != handoffDeliveryAccepted {
			t.Fatalf("successful handoff retry must record accepted delivery: %+v err=%v", gotHandoff, err)
		}
	})

	t.Run("request_gate_before_dispatch_clears_claim_and_rejects_handoff", func(t *testing.T) {
		ctx := context.Background()
		st := newAdmissionQueueTestStore()
		s, f, d := admissionHubWithStore(t, st)

		root, err := s.createTodo(ctx, "Request root", "Root work", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		prereq, err := s.createTodo(ctx, "Prereq piece", "First step", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		done := true
		if _, err := s.editTodo(ctx, prereq.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}

		p, _, handoff := queuedHandoffStart(t, s, d, "plan_handoff_req_gate", func(pt *PlanTask, _ Todo) {
			pt.PartOf = root.ID
			pt.After = []string{prereq.ID}
		})

		// Enable RequireAcceptedAfter on the request root after the plan was already queued, so
		// runPlanTaskStart hits the pre-dispatch planRequestGate guard without attempting a node launch.
		s.todos.mu.Lock()
		s.todos.todos[root.ID].RequireAcceptedAfter = true
		s.todos.mu.Unlock()

		busyHealthy(d)
		s.sweepAdmissionQueue(ctx)
		queueSettle(t, s)

		if got := taskStartMachines(f); len(got) != 0 {
			t.Fatalf("request-gated handoff must not reach node: %v", got)
		}
		if q := loadedQueue(t, s, p.ID); q != nil {
			t.Fatalf("request-gated handoff must clear its queue claim instead of wedging: %+v", q)
		}
		gotHandoff, err := s.getTodoContextHandoff(ctx, handoff.ID)
		if err != nil || gotHandoff == nil || gotHandoff.DeliveryStatus != handoffDeliveryRejected {
			t.Fatalf("request-gated handoff must record rejected delivery: %+v err=%v", gotHandoff, err)
		}
	})

	t.Run("unconfirmed_node_launch_keeps_claim_and_never_replays", func(t *testing.T) {
		ctx := context.Background()
		st := newAdmissionQueueTestStore()
		s, f, d := admissionHubWithStore(t, st)
		p, _, handoff := queuedHandoffStart(t, s, d, "plan_handoff_unconfirmed", nil)

		f.setFailStart(context.DeadlineExceeded)
		busyHealthy(d)

		s.sweepAdmissionQueue(ctx)
		queueSettle(t, s)

		if got := taskStartMachines(f); len(got) != 1 || got[0] != "busy" {
			t.Fatalf("expected exactly one launch attempt on node: %v", got)
		}
		q := loadedQueue(t, s, p.ID)
		if q == nil || !q.Claimed {
			t.Fatalf("unconfirmed handoff launch must keep Claimed=true: %+v", q)
		}
		gotHandoff, err := s.getTodoContextHandoff(ctx, handoff.ID)
		if err != nil || gotHandoff == nil || gotHandoff.DeliveryStatus != handoffDeliveryUnknown {
			t.Fatalf("unconfirmed handoff launch must record unknown delivery: %+v err=%v", gotHandoff, err)
		}

		// Even after clearing the failure, subsequent sweeps must never replay the unconfirmed handoff.
		f.setFailStart(nil)
		s.sweepAdmissionQueue(ctx)
		queueSettle(t, s)

		if got := taskStartMachines(f); len(got) != 1 {
			t.Fatalf("unconfirmed handoff launch must never replay: %v", got)
		}
		if q := loadedQueue(t, s, p.ID); q == nil || !q.Claimed {
			t.Fatalf("unconfirmed handoff launch must stay Claimed=true: %+v", q)
		}
	})
}

func TestAgentStartAdmissionRefusalCreatesNoTodoOrFeedCard(t *testing.T) {
	ctx := context.Background()
	s, f, d := admissionHubWithStore(t, newAdmissionQueueTestStore())
	busyOverloaded(d)
	f.setSessions("busy")
	args, _ := json.Marshal(map[string]any{"machine": "busy", "cwd": "/code/app", "prompt": "Check the failing unit test."})
	res := s.Tool(ctx, ToolCall{Name: "agent_start", Arguments: args, MachineID: "server", SessionID: "conv1"})
	if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "no agent was started") {
		t.Fatalf("expected pre-admission refusal error, got %+v", res)
	}
	if todoCount(s) != 0 || len(startsOf(f)) != 0 {
		t.Fatalf("pre-admission refusal created %d to-do(s) and %d start(s), want 0", todoCount(s), len(startsOf(f)))
	}
	if items, err := s.rawFeed(ctx, "conv1", time.Time{}); err == nil && len(items) != 0 {
		t.Fatalf("pre-admission refusal wrote feed items: %+v", items)
	}
}

func TestAgentStartQueueRunFailureClosesPreparedTodo(t *testing.T) {
	ctx := context.Background()
	st := &failingTodoRunStore{admissionQueueTestStore: newAdmissionQueueTestStore()}
	s, f, d := admissionHubWithStore(t, st)
	busyHealthy(d)
	f.setSessions("busy")
	st.failQueueOnce.Store(true)
	args, _ := json.Marshal(map[string]any{"machine": "busy", "cwd": "/code/app", "prompt": "Check the failing unit test."})
	res := s.Tool(ctx, ToolCall{Name: "agent_start", Arguments: args, MachineID: "server", SessionID: "conv1"})
	if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "the task could not be queued") {
		t.Fatalf("expected queueTodoRun error, got %+v", res)
	}
	if len(startsOf(f)) != 0 || todoCount(s) != 1 {
		t.Fatalf("got %d starts and %d to-dos, want 0 and 1", len(startsOf(f)), todoCount(s))
	}
	if td := onlyTodo(s); td.DoneAt == nil || td.StartError == "" {
		t.Fatalf("queueTodoRun failure left an orphaned open to-do: %+v", td)
	}
}
