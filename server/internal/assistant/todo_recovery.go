package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type todoRecoveryStore interface {
	todoruntime.RecoveryStore
	RecordTodoActiveCheckpoint(context.Context, db.TodoRecoveryState) error
	ResetTodoRecoveryState(context.Context, string, time.Time) error
}

func (s *Service) todoRecoveryStore() todoRecoveryStore {
	st, _ := s.store().(todoRecoveryStore)
	return st
}

// runtimeBootEpoch is stable for the lifetime of this manager, including in-place restarts.
func (s *Service) runtimeBootEpoch() string {
	if p := s.recoveryBootEpoch.Load(); p != nil {
		return *p
	}
	epoch := "boot_" + randomHex(8)
	s.recoveryBootEpoch.CompareAndSwap(nil, &epoch)
	return *s.recoveryBootEpoch.Load()
}

func (s *Service) supervisedTaskRecoveryEnabled(ctx context.Context) bool {
	cfg := s.settings(ctx)
	return cfg.todosV2On() || cfg.restartAutoResumeOn()
}

// RecordSupervisedTaskActive checkpoints a linked, supervised Agent that is observed working.
func (s *Service) RecordSupervisedTaskActive(ctx context.Context, todoID, machineID, sessionID, boot string) error {
	st := s.todoRecoveryStore()
	if st == nil || !s.supervisedTaskRecoveryEnabled(ctx) {
		return nil
	}
	t, ok, err := s.todo(ctx, todoID)
	if err != nil || !ok {
		return err
	}
	if !activeRecoveryAgent(t, machineID, sessionID) {
		return nil
	}
	return st.RecordTodoActiveCheckpoint(ctx, db.TodoRecoveryState{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID, LastActiveBootEpoch: boot,
	})
}

func (s *Service) ResetSupervisedTaskRecovery(ctx context.Context, todoID string) error {
	if st := s.todoRecoveryStore(); st != nil && s.supervisedTaskRecoveryEnabled(ctx) {
		return st.ResetTodoRecoveryState(ctx, todoID, time.Now().UTC())
	}
	return nil
}

func (s *Service) runRestartRecovery(ctx context.Context, cfg Settings, now time.Time, lists machineSessions) error {
	ctx = db.Background(ctx) // the manager's own work: the background pool (#18578)
	st := s.todoRecoveryStore()
	if st == nil || !cfg.todosV2On() && !cfg.restartAutoResumeOn() {
		return nil
	}
	policy := todoruntime.ReportToSupervisor()
	if cfg.restartAutoResumeOn() {
		policy = todoruntime.AutoResume()
	}
	return todoruntime.SweepRecovery(ctx, st, recoveryDelivery{
		s: s, lists: lists, devices: s.devices(ctx), asks: s.todoAsks(ctx),
	}, policy, s.runtimeBootEpoch(), now)
}

type recoveryDelivery struct {
	s       *Service
	lists   machineSessions
	devices []Device
	asks    map[string]todoAsk
}

func (d recoveryDelivery) RecoveryTarget(ctx context.Context, rec db.TodoRecoveryState) (proto.Session, bool, error) {
	t, ok, err := d.s.todo(ctx, rec.TodoID)
	if err != nil || !ok || !d.taskReady(t, rec) {
		return proto.Session{}, false, err
	}
	if !slices.ContainsFunc(d.devices, func(m Device) bool {
		return m.ID == rec.MachineID && (m.Reachable || m.Online)
	}) {
		return proto.Session{}, false, nil
	}
	list, read := d.lists[rec.MachineID]
	if !read {
		list.list, list.err = d.s.sessions(ctx, rec.MachineID)
		d.lists[rec.MachineID] = list
	}
	if list.err != nil {
		return proto.Session{}, false, nil // this computer has not provided its inventory yet
	}
	for _, c := range list.list {
		if c.SessionID == rec.SessionID && (c.MachineID == "" || c.MachineID == rec.MachineID) {
			c.MachineID = rec.MachineID
			return c, d.sessionReady(c), nil
		}
	}
	return proto.Session{}, !d.s.sessionUnresolvedApproval(proto.Session{MachineID: rec.MachineID, SessionID: rec.SessionID}), nil
}

func (d recoveryDelivery) taskReady(t Todo, rec db.TodoRecoveryState) bool {
	if !activeRecoveryAgent(t, rec.MachineID, rec.SessionID) || d.s.taskStartOnWay(t.ID) {
		return false
	}
	_, asked := d.asks[t.ID]
	return t.Supervision.state(t) == "" && t.Supervision.Waits == nil && !t.planPending && !asked &&
		(t.Check == nil || t.Check.Verdict != verdictNeedsUser && t.Check.Verdict != verdictDone) &&
		(t.Supervision.Progress == nil || t.Supervision.Progress.Kind != "done")
}

func (d recoveryDelivery) sessionReady(c proto.Session) bool {
	return c.State != proto.StateNeedsYou && !d.s.sessionUnresolvedApproval(c)
}

func (d recoveryDelivery) RecoveryReceipt(ctx context.Context, rec db.TodoRecoveryState) (bool, error) {
	return d.s.todoSessionReceipt(ctx, todoruntime.NewTransport(todoruntime.Worker(), rec.OperationID, rec.MachineID, rec.SessionID))
}

func (d recoveryDelivery) ReportRecovery(ctx context.Context, rec db.TodoRecoveryState) error {
	if err := d.s.enqueueTodoWake(ctx, superviseSignal{
		Todo: rec.TodoID, Kind: sigRecovered, Key: rec.OperationID,
		Machine: rec.MachineID, Session: rec.SessionID, Detail: rec.ReportReason,
	}); err != nil {
		return err
	}
	d.s.logf("restart recovery: todo=%s machine=%s session=%s action=reported attempts=%d",
		rec.TodoID, rec.MachineID, rec.SessionID, rec.RecoveryAttempts)
	return nil
}

func (d recoveryDelivery) ResumeRecovery(ctx context.Context, rec db.TodoRecoveryState, session proto.Session, attempt, limit int) (bool, error) {
	t, ok := d.s.todoNow(rec.TodoID)
	d.asks = d.s.todoAsks(ctx)
	if !ok || !d.taskReady(t, rec) || !d.sessionReady(session) {
		return false, nil
	}
	prompt := formatRestartAutoResumePrompt(attempt, limit)
	err := d.send(ctx, t, rec, session, prompt)
	if err == nil {
		d.s.logf("restart recovery: todo=%s machine=%s session=%s action=resumed attempt=%d",
			rec.TodoID, rec.MachineID, rec.SessionID, attempt)
	}
	return err == nil || sendUnknown(err), err
}

func (d recoveryDelivery) send(ctx context.Context, t Todo, rec db.TodoRecoveryState, session proto.Session, prompt string) error {
	params := sendParams(rec.SessionID, prompt, false)
	params["client_msg_id"] = rec.OperationID
	if stoppedAgent(session) {
		device, ok := d.s.device(ctx, rec.MachineID)
		if !ok || !device.Reachable {
			return rpc.NotSent(machineOffline(device.Name))
		}
		const why = "a Persona manager or computer restart interrupted this supervised task"
		if err := d.s.resumeAllowed(ctx, t.Origin, device, session, why, nil, resumeReview{}); err != nil {
			return rpc.NotSent(err)
		}
		_, err := d.s.resumeAndSend(ctx, t.Origin, device, session, params, why, prompt, "", nil)
		return err
	}
	send, cancel := context.WithTimeout(context.WithoutCancel(ctx), liveSendWait)
	defer cancel()
	if err := d.s.call(send, rec.MachineID, DeviceSessionSend, params, nil); err != nil {
		return err
	}
	if _, err := d.s.appendFeedOnce(send, rec.OperationID, t.Origin, feedRouted, t.ID, map[string]string{
		"text": prompt, "from": routedFromAssistant, "machine_id": rec.MachineID, "session_id": rec.SessionID,
	}); err != nil {
		d.s.logf("task %s: restart recovery feed: %v", t.ID, err)
	}
	return nil
}

func activeRecoveryAgent(t Todo, machine, session string) bool {
	if t.DoneAt != nil || t.Cancelled() || t.Supervision == nil || t.Supervision.State == reviewAccepted ||
		t.Supervision.State == reviewParked || strings.TrimSpace(t.Origin) == "" {
		return false
	}
	a, linked := findActiveLinkedAgent(t, machine, session)
	return linked && !strings.EqualFold(strings.TrimSpace(a.Source), "manual") &&
		slices.ContainsFunc(t.Supervision.DoneWhen, func(criterion string) bool { return strings.TrimSpace(criterion) != "" })
}

func findActiveLinkedAgent(t Todo, machine, session string) (TodoAgent, bool) {
	for _, a := range t.Agents {
		if a.active() && a.MachineID == machine && a.SessionID == session {
			return a, true
		}
	}
	return TodoAgent{}, false
}

func formatRestartAutoResumePrompt(attempt, maxAttempts int) string {
	return fmt.Sprintf(
		"A Persona manager or computer restart interrupted this supervised task (automatic resume attempt %d/%d). "+
			"Verify the workspace, repository and delivery state before continuing. Clean up only stale artifacts from the interrupted run, "+
			"do not repeat completed work, and do not resend an external action whose outcome is uncertain. "+
			"If the current state cannot be proven, report blocked to the supervisor instead of guessing.",
		attempt, maxAttempts,
	)
}
