package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// startAutoRetryBackoff is the wait before each automatic retry; its length is how many there are.
var startAutoRetryBackoff = []time.Duration{15 * time.Second, 45 * time.Second, 120 * time.Second}

const startAutoRetryReasonsKept = 5

func (s *Service) autoRetryBackoff() []time.Duration {
	if s.startAutoRetry != nil {
		return s.startAutoRetry
	}
	return startAutoRetryBackoff
}

// autoRetryableStart reports whether err is a passing start failure the hub retries automatically.
func autoRetryableStart(err error) bool {
	if err == nil {
		return false
	}
	var (
		blocked    *todoStartBlocked
		duplicate  *errDuplicateQueuedStart
		quota      *gatewayQuotaWaitError
		quotaState *gatewayQueueStateError
		wsWait     *workspaceBusyQueueError
		reqBlocked *requestBlocked
		problem    *taskworkspace.Problem
		msg        *i18n.Message
	)
	excluded := errors.As(err, &blocked) || errors.As(err, &duplicate) || errors.As(err, &quota) || errors.As(err, &quotaState) ||
		errors.As(err, &wsWait) || errors.As(err, &reqBlocked) || isAdmissionDenied(err) || errors.Is(err, errGatewayTaskHandled)
	wsCode, wsReason := "", ""
	if errors.As(err, &problem) {
		wsCode, wsReason = problem.Code, problem.Reason
	}
	return startfailure.AutoRetryable(err, excluded,
		models.StartRefused(err) || models.StartStalled(err) || launcherSpecificFailure(err),
		errors.As(err, &msg) && !errors.Is(err, errMachineOffline),
		taskapp.TransientStartErr(err) || models.StartWaitEnded(err) || errors.Is(err, errMachineOffline) || errors.Is(err, apierr.ErrOffline),
		wsCode, wsReason)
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
		r := doc.Retries[id]
		if r == nil {
			r = &startAutoRetries{}
			doc.Retries[id] = r
		}
		r.Count, r.At = n, time.Now().UTC()
		r.Reasons = startfailure.AppendAutoRetryReason(r.Reasons, reason, startAutoRetryReasonsKept)
		return true
	})
}

func (s *Service) startAutoRetriesOf(ctx context.Context, id string) *startAutoRetries {
	var out *startAutoRetries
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
	if err := s.call(qctx, machineID, proto.MethodStartStatus, proto.StartStatusParams{OpID: proto.StartOpID(opID)}, &st); err != nil {
		return proto.StartStatus{}, false
	}
	return st, st.State != ""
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
	if startfailure.PreLaunchWorkspaceFailure(t.workspaceErrorStage()) || (t.preStartSessionIDs == nil && t.startAttemptAt.IsZero()) {
		return nil
	}
	wsDir, dedicated := t.dedicatedWorkspaceDir()
	matchDir := t.Cwd
	if dedicated {
		matchDir = wsDir
	}
	if strings.TrimSpace(matchDir) == "" {
		return nil
	}
	dirKey, launcher := s.taskDirKey(ctx, m.ID), s.models().StartLauncher(ctx, t.Launcher)
	return startfailure.FilterLateWorkspaceSessions(list, t.TodoID, linked, t.preStartSessionIDs, t.startAttemptAt,
		dedicated, launcher, s.models().LauncherAgent(ctx, m.ID, launcher), func(c proto.Session) bool {
			return liveWorkspaceSession(c) && sessionMatchesTaskDir(dirKey, c, matchDir)
		})
}

func (s *Service) checkStartStatus(ctx context.Context, machineID, todoID string, st proto.StartStatus) (sid string, found, pending bool) {
	if st.State == proto.StartStatusPending {
		return "", false, true
	}
	id := strings.TrimSpace(st.SessionID.String())
	if st.State != proto.StartStatusStarted || id == "" {
		return "", false, false
	}
	if linked, ok := s.knownTodoSessionIDs(ctx, machineID); ok {
		sess, _ := s.session(ctx, machineID, id)
		sess.SessionID = id
		if !startfailure.SessionBelongsToOtherTodo(sess, todoID, linked) {
			return id, true, false
		}
	}
	return "", false, false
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

func (s *Service) adoptReconciled(ctx, rctx context.Context, t *PlanTask, m, session string) (context.Context, string, string, error) {
	if t.Placement == nil {
		t.Placement = newPlacement(m, "enforce")
		t.Placement.TaskID = t.TodoID
	}
	t.Placement.markChosen(m, session)
	s.savePlacement(context.WithoutCancel(ctx), t.Placement)
	return rctx, m, session, nil
}

func (s *Service) reconcileKeyedStart(ctx context.Context, t PlanTask) (mid, sid string, found, pending bool) {
	if t.startAttempt == nil {
		return "", "", false, false
	}
	if st, err := s.keyedStartStatus(ctx, t.startAttempt.Machine, t.startAttempt.Key); err == nil {
		id, found, pending := s.checkStartStatus(ctx, t.startAttempt.Machine, t.TodoID, st)
		return t.startAttempt.Machine, id, found, pending
	}
	return "", "", false, false
}

// autoRetryStart runs automatic retries for passing start failures while preserving unknown outcomes and pending ops.
func (s *Service) autoRetryStart(ctx context.Context, t *PlanTask, retry bool, mid, sid string, err error, cancels *[]context.CancelFunc) (context.Context, string, string, error) {
	backoff := s.autoRetryBackoff()
	if t.startWithoutReplay() {
		return ctx, mid, sid, err
	}
	dispatched, pendingWaits := 0, 0
	for err != nil && dispatched < len(backoff) && pendingWaits < len(backoff) && autoRetryableStart(err) {
		delay := s.models().StartRetryWait(ctx, t.Machine, t.Launcher, t.Model, t.TodoID, err.Error(), backoff[max(dispatched, pendingWaits)], max(backoff[len(backoff)-1], 5*time.Minute), s.triageCfg(ctx), time.Now())
		s.logf("task %s: start failed for a passing reason (%v); automatic retry %d of %d in %s", t.TodoID, err, dispatched+1, len(backoff), delay)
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
			if m, session, found, pending := s.reconcileKeyedStart(rctx, *t); found {
				ctx, mid, sid, err = s.adoptReconciled(ctx, rctx, t, m, session)
				break
			} else if pending {
				pendingWaits++
				continue
			}
		} else if t.startAttempt == nil &&
			startfailure.LaunchCouldHaveStarted(t.StartOpID, t.HandoffID, t.startAttemptAt, t.preStartSessionIDs != nil, t.workspaceErrorStage()) &&
			(unconfirmedStartFailure(err) || t.StartOpID != "") {
			m, session, found, pending, listed := s.startedMeanwhile(rctx, *t)
			if found {
				ctx, mid, sid, err = s.adoptReconciled(ctx, rctx, t, m, session)
				break
			}
			if pending || !listed {
				pendingWaits++
				continue
			}
		}
		dispatched++
		s.noteStartAutoRetry(context.WithoutCancel(ctx), t.TodoID, dispatched, err)
		ctx, t.autoRetrying = rctx, true
		mid, sid, err = s.startTaskAgent(ctx, t, retry)
		t.autoRetrying = false
	}
	if err != nil && t.startAttempt != nil && unconfirmedStartFailure(err) && s.autoRetryStillWanted(t.TodoID) {
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), t.planStartTimeout())
		*cancels = append(*cancels, rcancel)
		if m, session, found, pending := s.reconcileKeyedStart(rctx, *t); found {
			ctx, mid, sid, err = s.adoptReconciled(ctx, rctx, t, m, session)
		} else if pending {
			err = startfailure.WrapStillPending(err)
		}
	}
	if dispatched > 0 {
		if r := s.startAutoRetriesOf(context.WithoutCancel(ctx), t.TodoID); r != nil {
			t.noteWhy(i18n.T(s.lang(ctx), "assistant-tasks.start_auto_retried", i18n.Args{"count": fmt.Sprint(dispatched), "reason": startfailure.LastAutoRetryReason(r.Reasons)}))
		}
		if err == nil {
			s.logf("task %s: started after %d automatic retries", t.TodoID, dispatched)
		} else if autoRetryableStart(err) && !errors.Is(err, startfailure.ErrStillPending) {
			s.logf("task %s: automatic retries used up (%d): %v", t.TodoID, dispatched, err)
		}
	}
	return ctx, mid, sid, err
}

func autoRetrySummary(r *startAutoRetries) string {
	if r == nil {
		return ""
	}
	return startfailure.AutoRetrySummary(r.Count, r.Reasons)
}

func (a *taskStartAttempt) keyString() string {
	if a == nil {
		return ""
	}
	return string(a.Key)
}

func sameStartSettlement(pt, t PlanTask) bool {
	return startfailure.SameStartSettlement(pt.TodoID, t.TodoID, pt.run, t.run, pt.startAttempt.keyString(), t.startAttempt.keyString())
}

func (s *Service) startAttemptSuperseded(ctx context.Context, planID string, i int, t PlanTask) bool {
	if planID == "" {
		return false
	}
	p, err := s.loadPlan(ctx, planID)
	return err == nil && (i < 0 || i >= len(p.Tasks) || !sameStartSettlement(p.Tasks[i], t))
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
		if err != nil {
			s.logf("task %s: recorded start attempt %s not cleared: %v", t.TodoID, key, err)
			return err
		}
		if !changed {
			return errors.New("recorded start attempt could not be cleared")
		}
	}
	t.StartOpID, t.startAttempt = "", nil
	return nil
}
