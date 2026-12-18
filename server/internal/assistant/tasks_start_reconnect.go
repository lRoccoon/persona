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
	if a == nil {
		return false
	}
	issued, err := a.Key.IssuedAt()
	return err == nil && !now.Before(issued.Add(proto.StartIdempotencyKeep))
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
		if t.startAttempt.Machine != machine {
			return errors.New("the Agent start is already bound to another computer")
		}
		if t.startAttempt.Launcher != "" && launcher != "" && t.startAttempt.Launcher != launcher {
			return errors.New("the Agent start is already bound to another launcher")
		}
		return nil
	}
	candidate := &taskStartAttempt{Key: proto.NewStartIdempotencyKey(time.Now()), Machine: machine, Launcher: launcher, Since: t.startSince}
	if t.CloseTabOnAccept {
		candidate.TerminalToken = newStartSessionID()
	}
	saved := false
	if err := s.patchPlanTask(ctx, t.planID, t.planIndex, func(pt *PlanTask) {
		if pt.TodoID == t.TodoID {
			if pt.startAttempt == nil {
				pt.startAttempt, pt.StartOpID, pt.Machine, pt.run = candidate, string(candidate.Key), machine, t.run
			}
			t.startAttempt, t.StartOpID = pt.startAttempt, pt.StartOpID
			saved = pt.startAttempt.Machine == machine && (pt.startAttempt.Launcher == "" || launcher == "" || pt.startAttempt.Launcher == launcher)
		}
	}); err != nil {
		return err
	}
	if !saved {
		return errors.New("the planned Agent start changed before dispatch")
	}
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

// parkReconnectStart keeps the to-do open. A reconnect or a manual Retry must
// acquire this exact saved entry before using the same launch path.
func (s *Service) parkReconnectStart(ctx context.Context, t PlanTask, retry bool) bool {
	now := time.Now().UTC()
	if t.startAttempt != nil {
		t.startSince = t.startAttempt.Since
	}
	if todo, ok := s.todoNow(t.TodoID); !ok || !todoWaitsForStart(todo, t.startSince) {
		return false
	}
	expires := now.Add(proto.StartIdempotencyKeep)
	if t.startAttempt != nil {
		issued, err := t.startAttempt.Key.IssuedAt()
		if err != nil || !now.Before(issued.Add(proto.StartIdempotencyKeep)) {
			return false
		}
		expires = issued.Add(proto.StartIdempotencyKeep)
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
	return !since.IsZero() && todo.Origin != "" && todo.DoneAt == nil && !todo.Cancelled() && todo.StartError == "" &&
		!todoHasActiveAgent(todo) && (todo.ReopenedAt == nil || !todo.ReopenedAt.After(since))
}

func (s *Service) checkReconnectTodo(ctx context.Context, t PlanTask) error {
	todo, ok := s.todoNow(t.TodoID)
	if !ok || !todoWaitsForStart(todo, t.Queue.QueuedAt) {
		return db.ErrTodoCompleted
	}
	// Recheck the same execution round under the durable to-do lock just
	// before the RPC. Another manager may have closed it since our snapshot.
	_, err := s.queueTodoRun(ctx, t.TodoID, false, t.run)
	if errors.Is(err, db.ErrTodoNotFound) || errors.Is(err, db.ErrTodoRunChanged) || errors.Is(err, db.ErrTodoStateConflict) {
		return db.ErrTodoCompleted
	}
	return err
}

func (s *Service) reconnectStartMachine(ctx context.Context, t PlanTask) (Device, bool) {
	target := t.Machine
	if t.startAttempt != nil {
		target = t.startAttempt.Machine
	} else if t.reconnectQueued() && t.Queue.ReconnectMachine != "" {
		target = t.Queue.ReconnectMachine
	}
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
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return
	}
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for i, pt := range p.Tasks {
			if pt.StandingHoldPlanID != "" || !pt.reconnectQueued() || pt.Queue.Claimed || !time.Now().Before(pt.Queue.NextAt) {
				continue
			}
			if m, ok := s.reconnectStartMachine(ctx, pt); ok && m.ID == machine && m.Reachable {
				s.dispatchReconnectStart(ctx, p, i, pt)
			}
		}
	}
}

func (s *Service) dispatchReconnectStart(ctx context.Context, p *TaskPlan, i int, t PlanTask) bool {
	st, claimed := s.claimTaskStart(t.TodoID)
	if !claimed {
		return false
	}
	todo, ok := s.todoNow(t.TodoID)
	if !ok || !todoWaitsForStart(todo, t.Queue.QueuedAt) {
		s.endTaskStart(t.TodoID, st, proto.Session{})
		return false
	}
	t.planID, t.planIndex = p.ID, i
	q := *t.Queue
	q.Claimed = true
	if !s.replaceTaskQueue(ctx, t, &q, queueDispatch) {
		s.endTaskStart(t.TodoID, st, proto.Session{})
		return false
	}
	s.todosChanged(ctx)
	t.Queue = &q
	t.reconnectReplay = true
	t.Machine = q.ReconnectMachine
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
		q.Claimed = false
		next = &q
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
	// Also pick up a connection established before the queue write or while
	// the manager was stopped. The same durable claim protects both paths.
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
	status, err := s.keyedStartStatus(ctx, m.ID, t.startAttempt.Key)
	return err == nil && status.State == proto.StartStatusStarted && status.SessionID != ""
}

func (s *Service) keyedStartStatus(ctx context.Context, machine string, key proto.StartIdempotencyKey) (proto.StartStatus, error) {
	read, cancel := context.WithTimeout(ctx, agentStartListTimeout)
	defer cancel()
	var status proto.StartStatus
	err := s.call(read, machine, proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: key}, &status)
	return status, err
}

// Only explicit Retry of an expired attempt can replace its key. Recover a
// live session by exact identity, and require positive evidence before retry.
func (s *Service) expiredStartSession(ctx context.Context, t PlanTask, m Device) (proto.Session, error) {
	unknown := retryRefused{i18n.Err("assistant-tasks.start_outcome_unknown")}
	if t.startAttempt.Machine != m.ID || !s.supportsStartIdempotency(m) || !s.currentConnectionListed(m.ID) {
		return proto.Session{}, unknown
	}
	status, err := s.keyedStartStatus(ctx, m.ID, t.startAttempt.Key)
	if err != nil {
		return proto.Session{}, unknown
	}
	if status.State == proto.StartStatusUnknown && status.SessionID == "" && status.RetrySafe {
		// A keyed status distinguishes absence from a pruned or unconfirmed receipt.
		return proto.Session{}, nil
	}
	if status.State != proto.StartStatusStarted || status.SessionID == "" {
		return proto.Session{}, unknown
	}
	a := TodoAgent{MachineID: m.ID, SessionID: status.SessionID.String()}
	row, stopped, listed, err := s.todoAgentStopPresenceRow(ctx, a)
	if err != nil || !s.currentConnectionListed(m.ID) {
		return proto.Session{}, unknown
	}
	if listed {
		if !stopped {
			return row, nil
		}
		return proto.Session{}, nil
	}
	if s.todoAgentConfirmedMissing(ctx, a) {
		return proto.Session{}, nil
	}
	return proto.Session{}, unknown
}
