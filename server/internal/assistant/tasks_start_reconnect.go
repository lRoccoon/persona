package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

const reconnectStartQueue = "machine_reconnect"

// taskStartAttempt is saved before the first write and binds all uncertain
// outcomes to the same computer, launcher, and node receipt.
type taskStartAttempt struct {
	Key           proto.StartIdempotencyKey `json:"idempotency_key"`
	Machine       string                    `json:"machine_id"`
	Launcher      string                    `json:"launcher,omitempty"`
	TerminalToken string                    `json:"terminal_token,omitempty"`
	Since         time.Time                 `json:"since"`
}

func (a *taskStartAttempt) expired(now time.Time) bool {
	return a != nil && startfailure.AttemptKeyExpired(true, a.Key, now)
}

func (s *Service) supportsStartIdempotency(m Device) bool {
	physical := s.physicalDevices()
	if d, ok := physical.(nodeAnnouncer); ok && physical.Has(m.ID) {
		return d.NodeAnnounced(m.ID, nodeproto.StartIdempotency)
	}
	return m.StartIdempotency
}

func (s *Service) supportsTodoCreationID(m Device) bool {
	physical := s.physicalDevices()
	if d, ok := physical.(nodeAnnouncer); ok && physical.Has(m.ID) {
		return d.NodeAnnounced(m.ID, nodeproto.TodoCreationID)
	}
	return m.TodoCreationID
}

func (t PlanTask) canWaitForReconnect() bool {
	return t.planID != "" && t.TodoID != "" && t.Machine != "" &&
		t.inPane == "" && !t.usesPreparedWorkspace() && !t.startWithoutReplay()
}

func (s *Service) ensureStartAttempt(ctx context.Context, t *PlanTask, machine, launcher string) error {
	if t.startAttempt != nil {
		if !startfailure.AttemptMatchesBinding(t.startAttempt.Machine, machine, t.startAttempt.Launcher, launcher) {
			return errors.New("the Agent start is already bound to another computer or launcher")
		}
		return nil
	}
	candidate := &taskStartAttempt{Key: proto.NewStartIdempotencyKey(time.Now()), Machine: machine, Launcher: launcher, Since: t.startSince}
	if t.CloseTabOnAccept {
		candidate.TerminalToken = newStartSessionID()
	}
	saved, persisted, persistedOpID := false, (*taskStartAttempt)(nil), ""
	if err := s.patchPlanTask(ctx, t.planID, t.planIndex, func(pt *PlanTask) {
		if pt.TodoID == t.TodoID {
			if pt.startAttempt == nil {
				pt.startAttempt, pt.StartOpID, pt.Machine, pt.run = candidate, string(candidate.Key), machine, t.run
			}
			persisted, persistedOpID = pt.startAttempt, pt.StartOpID
			saved = startfailure.AttemptMatchesBinding(pt.startAttempt.Machine, machine, pt.startAttempt.Launcher, launcher)
		}
	}); err != nil {
		return err
	}
	if !saved {
		return errors.New("the planned Agent start changed before dispatch")
	}
	t.startAttempt, t.StartOpID = persisted, persistedOpID
	return nil
}

// A pre-dispatch offline refusal is safe even on an older node. If the call
// might have arrived, only a start with a durable key can be replayed.
func (s *Service) reconnectStartError(ctx context.Context, t PlanTask, err error) bool {
	if err == nil || !t.canWaitForReconnect() || t.startAttempt == nil && t.StartOpID != "" {
		return false
	}
	immediate, needQueueCap, needMachineDown := startfailure.ReconnectStartMatch(
		err, t.startAttempt != nil, errors.Is(err, errMachineOffline), models.StartWaitEnded(err),
	)
	return immediate || needQueueCap && s.canQueueDisconnectedStart(ctx, t) ||
		needMachineDown && !s.machineUp(context.WithoutCancel(ctx), t.startAttempt.Machine)
}

func (s *Service) canQueueDisconnectedStart(ctx context.Context, t PlanTask) bool {
	if t.startAttempt != nil {
		return true
	}
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartListTimeout)
	defer cancel()
	m, ok := s.reconnectStartMachine(read, t)
	return ok && (m.StartIdempotency || s.supportsStartIdempotency(m))
}

func (t PlanTask) reconnectQueued() bool {
	return t.Queue != nil && t.Queue.Key == reconnectStartQueue
}

func reconnectStartPending(todo Todo, task *PlanTask) bool {
	return task != nil && task.reconnectQueued() && !task.Queue.Claimed && todoWaitsForStart(todo, task.Queue.QueuedAt)
}

func startAttemptUnconfirmed(err error) bool {
	return startfailure.AttemptUnconfirmed(err, startResultUnknown(err), nodeDelivered(err))
}

func unconfirmedStartFailure(err error) bool {
	return startAttemptUnconfirmed(err) || taskStartUnconfirmed(err)
}

func definiteRecordedStartFailure(err error) bool {
	return startfailure.AutoRetryClearsRecordedAttempt(true, startfailure.RecordedStartFailure(err), unconfirmedStartFailure(err))
}

func (s *Service) parkReconnectStart(ctx context.Context, t PlanTask, retry bool) bool {
	now := time.Now().UTC()
	var key proto.StartIdempotencyKey
	if t.startAttempt != nil {
		t.startSince, key = t.startAttempt.Since, t.startAttempt.Key
	}
	if todo, ok := s.todoNow(t.TodoID); !ok || !todoWaitsForStart(todo, t.startSince) {
		return false
	}
	expires, ok := startfailure.ReconnectWaitExpiry(t.startAttempt != nil, key, now)
	if !ok {
		return false
	}
	q := &TaskQueue{Key: reconnectStartQueue, QueuedAt: t.startSince, NextAt: expires, Retry: retry,
		Reason: i18n.T(s.lang(ctx), "assistant-tasks.waiting_for_computer"), ReconnectMachine: t.Machine}
	if m, ok := s.reconnectStartMachine(ctx, t); ok {
		q.ReconnectMachine = m.ID
	}
	if !s.replaceTaskQueue(ctx, t, q, queueReconnectWait) {
		return false
	}
	s.todosChanged(ctx)
	return true
}

func todoWaitsForStart(todo Todo, since time.Time) bool {
	return startfailure.TodoWaitsForStart(todo.Origin, todo.StartError, todo.DoneAt != nil, todo.Cancelled(), todoHasActiveAgent(todo), todo.ReopenedAt, since)
}

func (s *Service) checkReconnectTodo(ctx context.Context, t PlanTask) error {
	if todo, ok := s.todoNow(t.TodoID); !ok || !todoWaitsForStart(todo, t.Queue.QueuedAt) {
		return db.ErrTodoCompleted
	}
	_, err := s.queueTodoRun(ctx, t.TodoID, false, t.run)
	if errors.Is(err, db.ErrTodoNotFound) || errors.Is(err, db.ErrTodoRunChanged) || errors.Is(err, db.ErrTodoStateConflict) {
		return db.ErrTodoCompleted
	}
	return err
}

func (s *Service) reconnectStartMachine(ctx context.Context, t PlanTask) (Device, bool) {
	var attemptMachine, queueMachine string
	if t.startAttempt != nil {
		attemptMachine = t.startAttempt.Machine
	}
	if t.reconnectQueued() {
		queueMachine = t.Queue.ReconnectMachine
	}
	target := startfailure.ReconnectStartTarget(t.Machine, t.startAttempt != nil, attemptMachine, t.reconnectQueued(), queueMachine)
	m, ok := s.machineByName(ctx, target)
	if !ok || t.startAttempt != nil && m.ID != target {
		return Device{}, false
	}
	if physical := s.physicalDevices(); physical != nil && physical.Has(m.ID) {
		m.Reachable = slices.Contains(physical.ConnectedNodeIDs(), m.ID)
	}
	return m, true
}

func (s *Service) retryReconnectStarts(ctx context.Context, machine string) {
	if machine == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, taskFailTimeout)
	defer cancel()
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	now := time.Now()
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for i, pt := range p.Tasks {
			if pt.StandingHoldPlanID == "" && pt.reconnectQueued() && !pt.Queue.Claimed && now.Before(pt.Queue.NextAt) {
				if m, ok := s.reconnectStartMachine(ctx, pt); ok && m.ID == machine && m.Reachable {
					s.dispatchReconnectStart(ctx, p, i, pt)
				}
			}
		}
	}
}

func (s *Service) dispatchReconnectStart(ctx context.Context, p *TaskPlan, i int, t PlanTask) bool {
	st, claimed := s.claimTaskStart(t.TodoID)
	if !claimed {
		return false
	}
	t.planID, t.planIndex = p.ID, i
	q := *t.Queue
	q.Claimed = true
	if todo, ok := s.todoNow(t.TodoID); !ok || !todoWaitsForStart(todo, t.Queue.QueuedAt) || !s.replaceTaskQueue(ctx, t, &q, queueDispatch) {
		s.endTaskStart(t.TodoID, st, proto.Session{})
		return false
	}
	s.todosChanged(ctx)
	t.Queue, t.reconnectReplay, t.Machine = &q, true, q.ReconnectMachine
	s.startPlanTaskAsync(p.ID, p.Conversation, i, t, q.Retry, func() {
		defer s.endTaskStart(t.TodoID, st, proto.Session{})
		s.releaseReconnectClaim(s.runCtx(), t)
	})
	return true
}

func (s *Service) releaseReconnectClaim(ctx context.Context, t PlanTask) {
	var next *TaskQueue
	if todo, ok := s.todoNow(t.TodoID); ok && todoWaitsForStart(todo, t.Queue.QueuedAt) {
		q := *t.Queue
		q.Claimed, next = false, &q
	}
	if s.replaceTaskQueue(ctx, t, next, queueReconnectWait) {
		s.todosChanged(ctx)
	}
}

func (s *Service) sweepReconnectStart(ctx context.Context, p *TaskPlan, i int, t PlanTask, now time.Time) {
	if t.Queue.Claimed {
		return
	}
	t.planID, t.planIndex = p.ID, i
	if todo, ok := s.todoNow(t.TodoID); !ok || !todoWaitsForStart(todo, t.Queue.QueuedAt) {
		s.replaceTaskQueue(ctx, t, nil, queueCAS)
		return
	}
	if !now.Before(t.Queue.NextAt) {
		claim := *t.Queue
		claim.Claimed = true
		if s.replaceTaskQueue(ctx, t, &claim, queueDispatch) {
			t.Queue = &claim
			s.failQueuedStart(ctx, p, i, t, &claim)
			s.releaseReconnectClaim(ctx, t)
		}
		return
	}
	if m, ok := s.reconnectStartMachine(ctx, t); ok && m.Reachable {
		s.dispatchReconnectStart(ctx, p, i, t)
	}
}

func (s *Service) retryReconnectStart(ctx context.Context, p *TaskPlan, i int) (json.RawMessage, bool, error) {
	t := p.Tasks[i]
	m, ok := s.reconnectStartMachine(ctx, t)
	if !ok {
		return nil, false, errTaskNotRetryable
	}
	if !m.Reachable {
		return nil, false, machineOffline(m.Name)
	}
	started := !t.Queue.Claimed && time.Now().Before(t.Queue.NextAt) && s.dispatchReconnectStart(ctx, p, i, t)
	view, err := s.todoView(ctx, t.TodoID)
	return view, started, err
}

func (s *Service) startNodeReachable(ctx context.Context, machine string) {
	s.invalidateDevicesList()
	s.retryReconnectStarts(ctx, s.canonical(machine))
}

func (s *Service) startAlreadyReceived(ctx context.Context, m Device, t PlanTask) bool {
	if t.startAttempt == nil || !s.supportsStartIdempotency(m) {
		return false
	}
	st, err := s.keyedStartStatus(ctx, m.ID, t.startAttempt.Key)
	return err == nil && st.State == proto.StartStatusStarted && st.SessionID != ""
}

func (s *Service) keyedStartStatus(ctx context.Context, machine string, key proto.StartIdempotencyKey) (proto.StartStatus, error) {
	read, cancel := context.WithTimeout(ctx, agentStartListTimeout)
	defer cancel()
	var st proto.StartStatus
	return st, s.call(read, machine, proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: key}, &st)
}

func (s *Service) expiredStartSession(ctx context.Context, t PlanTask, m Device) (proto.Session, error) {
	unknown := retryRefused{i18n.Err("assistant-tasks.start_outcome_unknown")}
	if t.startAttempt.Machine != m.ID || !s.supportsStartIdempotency(m) || !s.currentConnectionListed(m.ID) {
		return proto.Session{}, unknown
	}
	status, err := s.keyedStartStatus(ctx, m.ID, t.startAttempt.Key)
	retrySafe, sid, known := startfailure.ExpiredStartStatus(status)
	if err != nil || !known {
		return proto.Session{}, unknown
	}
	if retrySafe {
		return proto.Session{}, nil
	}
	a := TodoAgent{MachineID: m.ID, SessionID: sid}
	row, stopped, listed, err := s.todoAgentStopPresenceRow(ctx, a)
	if err != nil || !s.currentConnectionListed(m.ID) {
		return proto.Session{}, unknown
	}
	if listed && !stopped {
		return row, nil
	}
	if listed || s.todoAgentConfirmedMissing(ctx, a) {
		return proto.Session{}, nil
	}
	return proto.Session{}, unknown
}
