//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func setRestartRecoveryTodosV2(t *testing.T, s *Service, want, expected bool) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"todos_v2": want, "expected_todos_v2": expected})
	if err != nil {
		t.Fatal(err)
	}
	w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", s.managerIdentity(), "full", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT todos_v2=%v: code=%d body=%s", want, w.Code, w.Body.String())
	}
}

func setupSupervisedRecoveryTask(t *testing.T, s *Service, f *fakeHub, title, sessionID, source string, doneWhen []string) Todo {
	t.Helper()
	ctx := context.Background()
	task, err := s.createTodo(ctx, title, "Verify restart recovery behavior.", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, task.ID, "conv1", doneWhen, 0)
	if err := s.linkTodoAgentWithSource(ctx, task.ID, "mac", sessionID, title, "/tmp/work", "claude", "", source, ""); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.sessions == nil {
		f.sessions = make(map[string][]proto.Session)
	}
	f.sessions["mac"] = append(f.sessions["mac"], proto.Session{
		MachineID: "mac",
		SessionID: sessionID,
		Title:     title,
		Cwd:       "/tmp/work",
		Agent:     "claude",
		Status:    proto.StatusIdle,
		UpdatedAt: time.Now().UTC(),
	})
	f.mu.Unlock()
	return todoNow(s, task.ID)
}

func TestRestartRecoveryBootEpochIsStable(t *testing.T) {
	var s Service
	var wg sync.WaitGroup
	var epochs [8]string
	for i := range epochs {
		wg.Go(func() { epochs[i] = s.runtimeBootEpoch() })
	}
	wg.Wait()
	for _, epoch := range epochs {
		if epoch == "" || epoch != epochs[0] {
			t.Fatalf("manager boot epochs = %v", epochs)
		}
	}
	d := recoveryDelivery{s: &Service{}}
	if !d.sessionReady(proto.Session{ModelFallback: &proto.ModelRefusal{Category: proto.ModelRecoveryReasonSafeguards}, TurnError: "API Error: 503 Service Unavailable"}) || d.sessionReady(proto.Session{PendingInteractions: 1}) {
		t.Fatal("unexpected restart recovery sessionReady result")
	}
}

func TestRestartAutoResumeSettingDefaultsOffAndPersists(t *testing.T) {
	s, _ := newQuietServiceOn(t, nil)
	if s.settings(t.Context()).restartAutoResumeOn() {
		t.Fatal("restart auto-resume is on by default")
	}
	w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", `{"restart_auto_resume":true}`)
	if w.Code != http.StatusOK || !s.settings(t.Context()).restartAutoResumeOn() {
		t.Fatalf("PUT did not persist restart_auto_resume: %d %s", w.Code, w.Body.String())
	}
}

func restartRecoveryFixture(t *testing.T) (*Service, *fakeHub, *db.DB, Todo, time.Time) {
	t.Helper()
	db := taskRecoveryDatabase(t)
	s, f := newQuietServiceTimed(t, db, heldSuperviseTimings())
	holdTodoBlockerSweep(t, s)
	task := setupSupervisedRecoveryTask(t, s, f, "Verify the release", "s-recovery", "assistant", []string{"All checks pass."})
	now := time.Now().UTC()
	f.mu.Lock()
	f.devices = []Device{{ID: "mac", Name: "Mac", Online: true, Reachable: true}, {ID: "server", Online: true, Reachable: true}}
	f.sessions["mac"][0].Capabilities = &proto.SessionCapabilities{Send: true, StopCause: proto.StopRestart}
	f.sessions["mac"][0].UpdatedAt = now.Add(-time.Minute)
	f.mu.Unlock()
	return s, f, db, task, now
}

func seedRecoveryCheckpoint(t *testing.T, database *db.DB, task Todo, fromBoot string) {
	t.Helper()
	if err := database.RecordTodoActiveCheckpoint(t.Context(), db.TodoRecoveryState{
		TodoID: task.ID, MachineID: "mac", SessionID: "s-recovery", LastActiveBootEpoch: fromBoot,
	}); err != nil {
		t.Fatal(err)
	}
}

func recoveryState(t *testing.T, database *db.DB, todoID string) db.TodoRecoveryState {
	t.Helper()
	rec, found, err := database.GetTodoRecoveryState(t.Context(), todoID)
	if err != nil || !found {
		t.Fatalf("recovery checkpoint found=%t, err=%v", found, err)
	}
	return rec
}

func recoveryReports(t *testing.T, s *Service) []superviseSignal {
	t.Helper()
	box, ok := s.todoOutbox()
	if !ok {
		t.Fatal("missing Outbox")
	}
	pending, err := box.Pending(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var reports []superviseSignal
	for _, e := range pending {
		if e.Key().Purpose() == todoruntime.RestartRecovery() {
			var signal superviseSignal
			if err := e.Decode(&signal); err != nil {
				t.Fatal(err)
			}
			reports = append(reports, signal)
		}
	}
	return reports
}

func TestRestartRecoveryPostgresPolicySwitch(t *testing.T) {
	s, f, database, task, now := restartRecoveryFixture(t)
	setTodosV2Enabled(t, s, false)
	if err := s.RecordSupervisedTaskActive(t.Context(), task.ID, "mac", "s-recovery", "boot-before"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := database.GetTodoRecoveryState(t.Context(), task.ID); err != nil || found {
		t.Fatalf("both flags off wrote a checkpoint: found=%t err=%v", found, err)
	}
	seedRecoveryCheckpoint(t, database, task, "boot-before")
	s.superviseWatch(t.Context(), now)
	if len(recoveryReports(t, s)) != 0 || len(sentToAgent(f)) != 0 {
		t.Fatal("both flags off must leave a prior checkpoint dormant")
	}

	setRestartRecoveryTodosV2(t, s, true, false)
	s.superviseWatch(t.Context(), now)
	reports := recoveryReports(t, s)
	if len(reports) != 1 || reports[0].Todo != task.ID || reports[0].Machine != "mac" ||
		reports[0].Session != "s-recovery" || recoveryState(t, database, task.ID).RecoveryAttempts != 0 || len(sentToAgent(f)) != 0 {
		t.Fatalf("report-only recovery = %+v, sends = %v", reports, sentToAgent(f))
	}

	// Changing policy cannot dispatch a second action for the interruption already reported.
	setSettings(t, s, func(v *Settings) { yes := true; v.RestartAutoResume = &yes })
	s.superviseWatch(t.Context(), now)
	if len(recoveryReports(t, s)) != 1 || len(sentToAgent(f)) != 0 {
		t.Fatal("the reported interruption was dispatched again")
	}
	reportKey := wakeDeliveryKey(reports[0])
	sendV2WakeupDigest(t, s)
	waitFor(t, "supervisor receipt for the original interruption", func() bool {
		return todoDeliveryState(t, s, reportKey) == todoruntime.Acked()
	})
	if got := wakeupDigests(f, "conv1", task.ID, sigRecovered); len(got) != 1 {
		t.Fatalf("supervisor received %d restart reports, want one", len(got))
	}

	// A new node interruption uses the new policy, even on the legacy to-do track.
	setRestartRecoveryTodosV2(t, s, false, true)
	next := now.Add(2 * time.Hour)
	f.mu.Lock()
	f.sessions["mac"][0].UpdatedAt = next.Add(-time.Minute)
	f.mu.Unlock()
	s.superviseWatch(t.Context(), next)
	s.superviseWatch(t.Context(), next)
	if sent := sentToAgent(f); len(sent) != 1 || !strings.Contains(sent[0], "attempt 1/2") {
		t.Fatalf("automatic recovery = %v", sent)
	}
	if rec := recoveryState(t, database, task.ID); rec.RecoveryAttempts != 1 || rec.OperationID != "" {
		t.Fatalf("resumed checkpoint = %+v", rec)
	}
}

func TestRestartRecoveryPostgresMachineReconnect(t *testing.T) {
	s, f, database, task, now := restartRecoveryFixture(t)
	seedRecoveryCheckpoint(t, database, task, "boot-before")
	if err := s.linkTodoAgentWithSource(t.Context(), task.ID, "other", "s-recovery", "Sibling Agent", "/work/app", "claude", "", "assistant", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSupervisedTaskActive(t.Context(), task.ID, "other", "s-recovery", "boot-before"); err != nil {
		t.Fatal(err)
	}
	s.superviseWatch(t.Context(), now)
	if reports := recoveryReports(t, s); len(reports) != 1 || reports[0].Machine != "mac" {
		t.Fatalf("reachable computer's report while the sibling was offline = %+v", reports)
	}

	f.mu.Lock()
	f.devices = append(f.devices, Device{ID: "other", Online: true, Reachable: true})
	f.sessions["other"] = []proto.Session{}
	f.mu.Unlock()
	s.superviseWatch(t.Context(), now)
	s.superviseWatch(t.Context(), now)
	reports := recoveryReports(t, s)
	if len(reports) != 2 || reports[1].Machine != "other" || !strings.Contains(reports[1].Detail, "missing") || len(sentToAgent(f)) != 0 {
		t.Fatalf("reconnected computer with empty inventory = %+v, sends = %v", reports, sentToAgent(f))
	}
}

func TestRestartRecoveryPostgresEligibility(t *testing.T) {
	for _, reason := range []string{"pending review", "needs user", "parked", "pending card", "concluded", "closed", "manual", "user stopped", "working"} {
		t.Run(reason, func(t *testing.T) {
			s, f, database, task, now := restartRecoveryFixture(t)
			ctx := t.Context()
			setSettings(t, s, func(v *Settings) { yes := true; v.RestartAutoResume = &yes })
			seedRecoveryCheckpoint(t, database, task, "boot-before")
			switch reason {
			case "pending review", "needs user", "parked":
				s.updateSupervision(ctx, task.ID, func(v *Supervision) bool {
					v.State = map[string]string{"pending review": reviewPending, "needs user": reviewNeedsUser, "parked": reviewParked}[reason]
					return true
				})
			case "pending card":
				s.fleet.mu.Lock()
				s.fleet.interactions = map[string]*pending{"card": {ix: proto.Interaction{
					ID: "card", MachineID: "mac", SessionID: "s-recovery", Kind: proto.IxQuestion,
				}}}
				s.fleet.mu.Unlock()
			case "concluded":
				s.storeTaskCheck(ctx, task.ID, &TodoCheck{Verdict: verdictDone, At: now})
			case "closed":
				w := todoHandoffHTTPReq(t, s, "PATCH", "/api/v1/todos/"+task.ID, `{"done":true}`, "full")
				if w.Code != http.StatusOK {
					t.Fatalf("finish to-do: %d %s", w.Code, w.Body.String())
				}
			case "manual":
				s.todos.mu.Lock()
				s.todos.todos[task.ID].Agents[0].Source = "manual"
				s.todos.mu.Unlock()
			case "user stopped":
				f.mu.Lock()
				f.sessions["mac"][0].Capabilities.StopCause = proto.StopUser
				f.mu.Unlock()
			case "working":
				f.mu.Lock()
				f.sessions["mac"][0].Status = proto.StatusWorking
				f.mu.Unlock()
			}
			if err := s.runRestartRecovery(ctx, s.settings(ctx), now, machineSessions{}); err != nil {
				t.Fatal(err)
			}
			if len(recoveryReports(t, s)) != 0 || len(sentToAgent(f)) != 0 || recoveryState(t, database, task.ID).OperationID != "" {
				t.Fatalf("recovery dispatched despite %s", reason)
			}
		})
	}
	t.Run("safety refusal stays eligible for restart recovery", func(t *testing.T) {
		s, f, database, task, now := restartRecoveryFixture(t)
		seedRecoveryCheckpoint(t, database, task, "boot-before")
		f.mu.Lock()
		f.sessions["mac"][0].ModelFallback = &proto.ModelRefusal{Category: proto.ModelRecoveryReasonSafeguards}
		f.mu.Unlock()
		if err := s.runRestartRecovery(t.Context(), s.settings(t.Context()), now, machineSessions{}); err != nil || len(recoveryReports(t, s)) != 1 {
			t.Fatalf("restart recovery after safety refusal: err=%v reports=%+v", err, recoveryReports(t, s))
		}
	})
}

func TestRestartRecoveryPostgresAttemptBudgetAndCooldown(t *testing.T) {
	s, f, database, task, now := restartRecoveryFixture(t)
	seedRecoveryCheckpoint(t, database, task, s.runtimeBootEpoch())
	setSettings(t, s, func(v *Settings) { yes := true; v.RestartAutoResume = &yes })
	var operationIDs []string
	f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			ClientMsgID string `json:"client_msg_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		operationIDs = append(operationIDs, p.ClientMsgID)
		switch len(operationIDs) {
		case 1:
			return nil, errors.New("device refused the message")
		case 2:
			return nil, context.DeadlineExceeded
		default:
			return map[string]any{"ok": true}, nil
		}
	})
	sweep := func(at time.Time) error {
		return s.runRestartRecovery(t.Context(), s.settings(t.Context()), at, machineSessions{})
	}
	if err := sweep(now); err == nil {
		t.Fatal("expected the definite refusal")
	}
	if rec := recoveryState(t, database, task.ID); rec.RecoveryAttempts != 0 || rec.OperationID == "" || rec.OperationID != operationIDs[0] {
		t.Fatalf("definitely refused delivery = %+v", rec)
	}
	if err := sweep(now); err == nil {
		t.Fatal("expected the unconfirmed delivery error")
	}
	if rec := recoveryState(t, database, task.ID); rec.RecoveryAttempts != 1 || rec.OperationID != "" || operationIDs[0] != operationIDs[1] {
		t.Fatalf("unconfirmed recovery = %+v, operation IDs = %v", rec, operationIDs)
	}
	newInterruption := func(when time.Time) {
		f.mu.Lock()
		f.sessions["mac"][0].UpdatedAt = when
		f.mu.Unlock()
	}
	newInterruption(now.Add(time.Minute))
	if err := sweep(now.Add(2 * time.Minute)); err != nil || len(operationIDs) != 2 {
		t.Fatalf("cooldown = %v, sends = %v", err, operationIDs)
	}
	if err := sweep(now.Add(2 * time.Hour)); err != nil || len(operationIDs) != 3 || operationIDs[1] == operationIDs[2] {
		t.Fatalf("next interruption = %v, operation IDs = %v", err, operationIDs)
	}
	newInterruption(now.Add(3 * time.Hour))
	if err := sweep(now.Add(4 * time.Hour)); err != nil || len(operationIDs) != 3 {
		t.Fatalf("attempt limit = %v, sends = %v", err, operationIDs)
	}
	if reports := recoveryReports(t, s); len(reports) != 1 || !strings.Contains(reports[0].Detail, "2-attempt limit") {
		t.Fatalf("attempt-limit report = %+v", reports)
	}
}

func TestRestartRecoveryPostgresStoppedSessionKeepsDeliveryIdentity(t *testing.T) {
	s, f, database, task, now := restartRecoveryFixture(t)
	f.mu.Lock()
	f.sessions["mac"][0].Status = proto.StatusInterrupted
	f.sessions["mac"][0].Capabilities = &proto.SessionCapabilities{Read: true, StopCause: proto.StopRestart}
	f.mu.Unlock()
	seedRecoveryCheckpoint(t, database, task, "older-boot")
	setSettings(t, s, func(v *Settings) { yes := true; v.RestartAutoResume = &yes })
	f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
		return nil, context.DeadlineExceeded
	})
	sweep := func(at time.Time) error {
		return s.runRestartRecovery(t.Context(), s.settings(t.Context()), at, machineSessions{})
	}
	if err := sweep(now); err == nil {
		t.Fatal("expected an unconfirmed start result")
	}
	if err := sweep(now.Add(2 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	starts := startCalls(f)
	if len(starts) != 1 || starts[0]["resume_session_id"] != "s-recovery" ||
		!strings.HasPrefix(fmt.Sprint(starts[0]["client_msg_id"]), "restart-recovery:") {
		t.Fatalf("resume did not use the recorded session and delivery identity: %v", starts)
	}
	if row := recoveryState(t, database, task.ID); row.RecoveryAttempts != 1 || row.OperationID != "" {
		t.Fatalf("unconfirmed resume = %+v", row)
	}
}
