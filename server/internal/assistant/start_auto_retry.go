package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

var startAutoRetryBackoff = []time.Duration{15 * time.Second, 45 * time.Second, 120 * time.Second}

const startAutoRetryReasonsKept = 5

func (s *Service) autoRetryBackoff() []time.Duration {
	if s.startAutoRetry != nil {
		return s.startAutoRetry
	}
	return startAutoRetryBackoff
}

func autoRetryableStart(err error) bool {
	if err == nil {
		return false
	}
	var b *todoStartBlocked
	var d *errDuplicateQueuedStart
	var q *gatewayQuotaWaitError
	var qs *gatewayQueueStateError
	var ws *workspaceBusyQueueError
	var rb *requestBlocked
	var p *taskworkspace.Problem
	var msg *i18n.Message
	wsCode, wsReason := "", ""
	if errors.As(err, &p) {
		wsCode, wsReason = p.Code, p.Reason
	}
	return startfailure.AutoRetryable(err, errors.As(err, &b) || errors.As(err, &d) || errors.As(err, &q) || errors.As(err, &qs) || errors.As(err, &ws) || errors.As(err, &rb) || isAdmissionDenied(err) || errors.Is(err, errGatewayTaskHandled),
		models.StartRefused(err) || models.StartStalled(err) || launcherSpecificFailure(err),
		errors.As(err, &msg) && !errors.Is(err, errMachineOffline),
		taskapp.TransientStartErr(err) || models.StartWaitEnded(err) || errors.Is(err, errMachineOffline) || errors.Is(err, apierr.ErrOffline), wsCode, wsReason)
}

type startAutoRetries struct {
	Count   int       `json:"count"`
	Reasons []string  `json:"reasons,omitempty"`
	At      time.Time `json:"at"`
}

func (s *Service) noteStartAutoRetry(ctx context.Context, id string, n int, err error) {
	reason := clip(oneLine(err.Error()), 200)
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
		if doc.Retries == nil {
			doc.Retries = map[string]*startAutoRetries{}
		}
		if doc.Retries[id] == nil {
			doc.Retries[id] = &startAutoRetries{}
		}
		r := doc.Retries[id]
		r.Count, r.At, r.Reasons = n, time.Now().UTC(), startfailure.AppendAutoRetryReason(r.Reasons, reason, startAutoRetryReasonsKept)
		return true
	})
}

func (s *Service) startAutoRetriesOf(ctx context.Context, id string) (out *startAutoRetries) {
	s.readStuckLedger(ctx, func(doc *stuckLedger) {
		if r := doc.Retries[id]; r != nil {
			cp := *r
			cp.Reasons = append([]string(nil), r.Reasons...)
			out = &cp
		}
	})
	return out
}

func (s *Service) autoRetryStillWanted(id string) bool {
	t, ok := s.todoNow(id)
	return ok && t.DoneAt == nil && !t.Cancelled() && len(activeTodoAgents(t)) == 0
}

func liveWorkspaceSession(c proto.Session) bool {
	return startfailure.LiveWorkspaceSession(c, switchStopped(c))
}

func (s *Service) queryStartOpStatus(ctx context.Context, machineID, opID string) (proto.StartStatus, bool) {
	if machineID == "" || strings.TrimSpace(opID) == "" {
		return proto.StartStatus{}, false
	}
	qctx, cancel := context.WithTimeout(ctx, agentStartListTimeout)
	defer cancel()
	var st proto.StartStatus
	return st, s.call(qctx, machineID, proto.MethodStartStatus, proto.StartStatusParams{OpID: proto.StartOpID(opID)}, &st) == nil && st.State != ""
}

func (t PlanTask) dedicatedWorkspaceDir() (string, bool) {
	p, cr := "", false
	if t.WorkspaceResolved != nil {
		p, cr = t.WorkspaceResolved.Path, t.WorkspaceResolved.Created || t.WorkspaceResolved.Reused
	}
	return startfailure.DedicatedWorkspaceDir(t.Cwd, t.WorkspaceResolved != nil, p, t.usesPreparedWorkspace(),
		t.Workspace != nil && (t.Workspace.Mode == workspaceNew || t.Workspace.Mode == workspaceScratch), cr)
}

func (t PlanTask) workspaceErrorStage() string {
	if t.WorkspaceError != nil {
		return t.WorkspaceError.Stage
	}
	return ""
}

func (s *Service) findLateWorkspaceSessions(ctx context.Context, m Device, t PlanTask, list []proto.Session, linked map[string]bool) []proto.Session {
	wsDir, dedicated := t.dedicatedWorkspaceDir()
	matchDir := startfailure.WorkspaceMatchDir(t.Cwd, wsDir, dedicated)
	if startfailure.PreLaunchWorkspaceFailure(t.workspaceErrorStage()) || (t.preStartSessionIDs == nil && t.startAttemptAt.IsZero()) || matchDir == "" {
		return nil
	}
	dirKey, launcher := s.taskDirKey(ctx, m.ID), s.models().StartLauncher(ctx, t.Launcher)
	return startfailure.FilterLateWorkspaceSessions(list, t.TodoID, linked, t.preStartSessionIDs, t.startAttemptAt,
		dedicated, launcher, s.models().LauncherAgent(ctx, m.ID, launcher), func(c proto.Session) bool {
			return liveWorkspaceSession(c) && sessionMatchesTaskDir(dirKey, c, matchDir)
		})
}

func (s *Service) checkStartStatus(ctx context.Context, machineID, todoID string, st proto.StartStatus) (sid string, found, pending bool) {
	id, started, pending := startfailure.StartStatusOutcome(st)
	if started {
		if linked, ok := s.knownTodoSessionIDs(ctx, machineID); ok {
			sess, _ := s.session(ctx, machineID, id)
			sess.SessionID = id
			if !startfailure.SessionBelongsToOtherTodo(sess, todoID, linked) {
				return id, true, false
			}
		}
	}
	return "", false, pending
}

func (s *Service) startedMeanwhile(ctx context.Context, t PlanTask) (mid, sid string, found, pending, listed bool) {
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return "", "", false, false, false
	}
	if opID := cmp.Or(t.StartOpID, t.HandoffID); opID != "" {
		if st, ok := s.queryStartOpStatus(ctx, m.ID, opID); ok {
			if id, ok, pend := s.checkStartStatus(ctx, m.ID, t.TodoID, st); ok || pend {
				return m.ID, id, ok, pend, true
			}
		}
	}
	list, err := s.sessions(ctx, m.ID)
	linked, ok := s.knownTodoSessionIDs(ctx, m.ID)
	if err != nil || !ok {
		return "", "", false, false, false
	}
	if id, ok := startfailure.MatchCreationSession(list, t.TodoID, linked); ok {
		return m.ID, id, true, false, true
	}
	if best, ok := startfailure.PickNewestSession(s.findLateWorkspaceSessions(ctx, m, t, list, linked)); ok {
		return m.ID, best.SessionID, true, false, true
	}
	return "", "", false, false, true
}

func (s *Service) adoptReconciled(ctx context.Context, t *PlanTask, m, session string) (string, string, error) {
	if t.Placement == nil {
		t.Placement = newPlacement(m, "enforce")
		t.Placement.TaskID = t.TodoID
	}
	t.Placement.markChosen(m, session)
	s.savePlacement(context.WithoutCancel(ctx), t.Placement)
	return m, session, nil
}

func (t PlanTask) verifiableAttemptLauncher() string {
	al, dl, rl, rr := "", "", "", ""
	if t.startAttempt != nil {
		al = t.startAttempt.Launcher
	}
	if t.Dispatch != nil {
		dl = t.Dispatch.Launcher
	}
	if t.Resolved != nil {
		rl, rr = t.Resolved.LegacyLauncher, t.Resolved.Runtime
	}
	return startfailure.LegacyAttemptLauncher(al, t.Launcher, dl, rl, rr)
}

func (s *Service) reconcileKeyedOutcome(ctx context.Context, t *PlanTask, fallbackErr error, adoptPlacement bool) (string, string, error) {
	if t.startAttempt != nil {
		if st, err := s.keyedStartStatus(ctx, t.startAttempt.Machine, t.startAttempt.Key); err == nil {
			if session, found, pending := s.checkStartStatus(ctx, t.startAttempt.Machine, t.TodoID, st); found {
				if sess, ok := s.session(ctx, t.startAttempt.Machine, session); ok {
					t.startedAgent = sess.Agent
				}
				if adoptPlacement {
					return s.adoptReconciled(ctx, t, t.startAttempt.Machine, session)
				}
				return t.startAttempt.Machine, session, nil
			} else if pending {
				return "", "", startfailure.WrapStillPending(fallbackErr)
			}
		}
	}
	return "", "", fallbackErr
}

func (s *Service) reconcileUnconfirmedAttempt(ctx context.Context, t *PlanTask, mid, sid string, err error) (string, string, error) {
	if err == nil || errors.Is(err, startfailure.ErrStillPending) || errors.Is(err, startfailure.ErrAttemptSuperseded) ||
		t.startAttempt == nil || !unconfirmedStartFailure(err) || !s.autoRetryStillWanted(t.TodoID) {
		return mid, sid, err
	}
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), t.planStartTimeout())
	defer rcancel()
	return s.reconcileKeyedOutcome(rctx, t, err, true)
}

func (s *Service) autoRetryStart(ctx context.Context, t *PlanTask, retry bool, mid, sid string, err error, cancels *[]context.CancelFunc) (context.Context, string, string, error) {
	backoff := s.autoRetryBackoff()
	if t.startWithoutReplay() {
		return ctx, mid, sid, err
	}
	dispatched, waits := 0, 0
	for err != nil && dispatched < len(backoff) && waits < len(backoff) && autoRetryableStart(err) {
		delay := s.models().StartRetryWait(ctx, t.Machine, t.Launcher, t.Model, t.TodoID, err.Error(), backoff[max(dispatched, waits)], max(backoff[len(backoff)-1], 5*time.Minute), s.triageCfg(ctx), time.Now())
		if !modelretry.WaitRetry(ctx, s.runCtx(), delay) || !s.autoRetryStillWanted(t.TodoID) {
			break
		}
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), t.planStartTimeout())
		*cancels = append(*cancels, rcancel)
		if t.startAttempt != nil && definiteRecordedStartFailure(err) {
			if cerr := s.clearRecordedStartAttempt(rctx, t); cerr != nil {
				if errors.Is(cerr, startfailure.ErrAttemptSuperseded) {
					return rctx, "", "", startfailure.ErrAttemptSuperseded
				}
				break
			}
		} else if t.startAttempt != nil && unconfirmedStartFailure(err) {
			if rm, rsid, rerr := s.reconcileKeyedOutcome(rctx, t, err, true); rerr == nil {
				ctx, mid, sid, err = rctx, rm, rsid, nil
				break
			} else if errors.Is(rerr, startfailure.ErrStillPending) {
				waits++
				continue
			}
		} else if t.startAttempt == nil && startfailure.LaunchCouldHaveStarted(t.StartOpID, t.HandoffID, t.startAttemptAt, t.preStartSessionIDs != nil, t.workspaceErrorStage()) && (unconfirmedStartFailure(err) || t.StartOpID != "") {
			if m, session, found, pending, listed := s.startedMeanwhile(rctx, *t); found {
				ctx = rctx
				mid, sid, err = s.adoptReconciled(ctx, t, m, session)
				break
			} else if pending || !listed {
				waits++
				continue
			}
		}
		prevErr, prevAttempted := err, t.launchAttempted
		var sent atomic.Bool
		t.launchAttempted, ctx, t.autoRetrying = &sent, rctx, true
		mid, sid, err = s.startTaskAgent(ctx, t, retry)
		t.autoRetrying, t.launchAttempted = false, prevAttempted
		if sent.Load() {
			if prevAttempted != nil {
				prevAttempted.Store(true)
			}
			dispatched++
			s.noteStartAutoRetry(context.WithoutCancel(ctx), t.TodoID, dispatched, prevErr)
		} else if err != nil {
			waits++
		}
	}
	if dispatched > 0 {
		if r := s.startAutoRetriesOf(context.WithoutCancel(ctx), t.TodoID); r != nil {
			t.noteWhy(i18n.T(s.lang(ctx), "assistant-tasks.start_auto_retried", i18n.Args{"count": fmt.Sprint(dispatched), "reason": startfailure.LastAutoRetryReason(r.Reasons)}))
		}
	}
	return ctx, mid, sid, err
}

func (s *Service) failStartAttempt(ctx context.Context, planID string, i int, t PlanTask, reason string) (bool, error) {
	if planID != "" {
		s.tasks.planEdits.acquire(planID)
		defer s.tasks.planEdits.release(planID)
	}
	var superseded bool
	var storeFail func(time.Time) (*db.TodoRow, error)
	if fs, ok := s.store().(interface {
		FailTodoForPlanTask(context.Context, string, string, time.Time, string, int, string, ...*db.TodoRun) (*db.TodoRow, error)
	}); ok && planID != "" {
		storeFail = func(now time.Time) (*db.TodoRow, error) {
			return fs.FailTodoForPlanTask(ctx, t.TodoID, reason, now, planID, i, t.startAttempt.keyString(), t.run)
		}
	}
	_, err := s.failTodoWithStore(ctx, t.TodoID, reason, func(Todo) bool {
		superseded = storeFail == nil && s.startAttemptSuperseded(ctx, planID, i, t)
		return !superseded
	}, storeFail, t.run)
	if errors.Is(err, db.ErrStartAttemptSuperseded) {
		return true, nil
	}
	return superseded, err
}

func autoRetrySummary(r *startAutoRetries) string {
	if r != nil {
		return startfailure.AutoRetrySummary(r.Count, r.Reasons)
	}
	return ""
}

func (a *taskStartAttempt) keyString() string {
	if a != nil {
		return string(a.Key)
	}
	return ""
}

func sameStartSettlement(pt, t PlanTask) bool {
	return startfailure.SameStartSettlement(pt.TodoID, t.TodoID, pt.run, t.run, pt.startAttempt.keyString(), t.startAttempt.keyString())
}

func (s *Service) startAttemptSuperseded(ctx context.Context, planID string, i int, t PlanTask) bool {
	if p, err := s.loadPlan(ctx, planID); planID != "" && err == nil {
		return i < 0 || i >= len(p.Tasks) || !sameStartSettlement(p.Tasks[i], t)
	}
	return false
}

func (s *Service) clearRecordedStartAttempt(ctx context.Context, t *PlanTask) error {
	if t == nil || t.startAttempt == nil {
		return nil
	}
	key := t.startAttempt.Key
	if t.planID != "" {
		changed, err := s.patchPlanTaskOptsChecked(ctx, t.planID, t.planIndex, nil, func(pt *PlanTask) error {
			if pt.TodoID != t.TodoID || pt.startAttempt == nil || pt.startAttempt.Key != key {
				return startfailure.ErrAttemptSuperseded
			}
			pt.StartOpID, pt.startAttempt = "", nil
			return nil
		})
		if err != nil || !changed {
			s.logf("task %s: recorded start attempt %s not cleared (changed=%v err=%v)", t.TodoID, key, changed, err)
			return cmp.Or(err, errors.New("recorded start attempt could not be cleared"))
		}
	}
	t.StartOpID, t.startAttempt = "", nil
	return nil
}
