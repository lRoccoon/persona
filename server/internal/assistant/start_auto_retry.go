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
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// A task start that fails for a passing reason (timeout, dropped link, busy node, transient 404/429/5xx) is retried
// automatically with jittered, cancellable backoff (honoring Retry-After hints) up to len(startAutoRetryBackoff) times.
// Definite failures go to the supervisor at once (stuck_watch.go). Starts with unknown results reconcile against the
// machine's session list first so a retry never opens a duplicate Agent.

// startAutoRetryBackoff is the wait before each automatic retry; its length is how many there are.
var startAutoRetryBackoff = []time.Duration{15 * time.Second, 45 * time.Second, 120 * time.Second}

// startAutoRetryReasonsKept bounds the failure reasons kept for one to-do.
const startAutoRetryReasonsKept = 5

func (s *Service) autoRetryBackoff() []time.Duration {
	if s.startAutoRetry != nil {
		return s.startAutoRetry
	}
	return startAutoRetryBackoff
}

// autoRetryableStart: err is a failed start the hub retries by itself (see above). The waits and gates a start can
// stop on (blockers, admission, a busy workspace, a gateway's quota) are not failures and never come here retried.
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
	)
	if errors.As(err, &blocked) || errors.As(err, &duplicate) || errors.As(err, &quota) || errors.As(err, &quotaState) || errors.As(err, &wsWait) ||
		errors.As(err, &reqBlocked) || isAdmissionDenied(err) || errors.Is(err, errGatewayTaskHandled) {
		return false
	}
	if errors.As(err, &problem) {
		if problem.Code != "operation_unknown" {
			return false // the workspace's own failure: a checkout or directory problem, not a passing one
		}
		if strings.TrimSpace(problem.Reason) == "" || startfailure.WorkspaceProblemStalledReason(problem.Reason) {
			return false // bare operation_unknown or a node-stalled start cannot heal by blind auto-retry
		}
	}
	if models.StartRefused(err) || models.StartStalled(err) || launcherSpecificFailure(err) {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" && re.Code != proto.CodeTerminalNotReady {
		return false // a coded answer from the node says what it found
	}
	var m *i18n.Message
	if errors.As(err, &m) && !errors.Is(err, errMachineOffline) {
		return false // the hub's own refusal, in words
	}
	if taskapp.TransientStartErr(err) || models.StartWaitEnded(err) || errors.Is(err, errMachineOffline) || errors.Is(err, apierr.ErrOffline) {
		return true
	}
	return startfailure.ReadsPassing(err.Error()) // words that read as passing, saying nothing definite
}

// startAutoRetries is what the hub kept of a to-do's automatic start retries: how many ran, and why each was needed.
type startAutoRetries struct {
	Count   int       `json:"count"`
	Reasons []string  `json:"reasons,omitempty"`
	At      time.Time `json:"at"`
}

// noteStartAutoRetry records attempt n of to-do id's automatic start retries, after err, in the stuck ledger.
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
		r.Reasons = append(r.Reasons, reason)
		if len(r.Reasons) > startAutoRetryReasonsKept {
			r.Reasons = r.Reasons[len(r.Reasons)-startAutoRetryReasonsKept:]
		}
		return true
	})
}

// startAutoRetriesOf is to-do id's automatic start retries, nil when there were none.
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

// autoRetryStillWanted: to-do id still waits for this start (nobody closed, cancelled or started it meanwhile).
func (s *Service) autoRetryStillWanted(id string) bool {
	t, ok := s.todoNow(id)
	return ok && t.DoneAt == nil && !t.Cancelled() && len(activeTodoAgents(t)) == 0
}

// liveWorkspaceSession reports whether c is a live non-assistant session that
// should be reconciled or guarded against duplicate concurrent starts in a
// dedicated task workspace (#21106).
func liveWorkspaceSession(c proto.Session) bool {
	return !c.Assistant && !c.Archived && c.StartError == "" &&
		c.Status != proto.StatusOffline && c.Status != proto.StatusInterrupted &&
		!switchStopped(c)
}

// queryStartOpStatus asks the node whether a start carrying opID already created
// a session, is still running (pending), or is unknown (#21106).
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
	resolvedPath, createdOrReused := "", false
	if t.WorkspaceResolved != nil {
		resolvedPath, createdOrReused = t.WorkspaceResolved.Path, t.WorkspaceResolved.Created || t.WorkspaceResolved.Reused
	}
	newOrScratch := t.Workspace != nil && (t.Workspace.Mode == workspaceNew || t.Workspace.Mode == workspaceScratch)
	return startfailure.DedicatedWorkspaceDir(t.Cwd, t.WorkspaceResolved != nil, resolvedPath, t.usesPreparedWorkspace(), newOrScratch, createdOrReused)
}

func (t PlanTask) workspaceErrorStage() string {
	if t.WorkspaceError != nil {
		return t.WorkspaceError.Stage
	}
	return ""
}

// findLateWorkspaceSessions returns live unlinked sessions in t's workspace that
// were not present before t's start attempt began (#21106).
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
	dirKey := s.taskDirKey(ctx, m.ID)
	launcher := s.models().StartLauncher(ctx, t.Launcher)
	wantAgent := s.models().LauncherAgent(ctx, m.ID, launcher)
	var matches []proto.Session
	for _, c := range list {
		if !liveWorkspaceSession(c) || startfailure.SessionBelongsToOtherTodo(c, t.TodoID, linked) || !sessionMatchesTaskDir(dirKey, c, matchDir) {
			continue
		}
		if startfailure.MatchLateWorkspaceSession(c, t.preStartSessionIDs, t.startAttemptAt, dedicated, launcher, wantAgent) {
			matches = append(matches, c)
		}
	}
	return matches
}

// startedMeanwhile reconciles a start whose result was unknown before any retry
// dispatches a second session.start (#21106).
func (s *Service) startedMeanwhile(ctx context.Context, t PlanTask) (mid, sid string, found, pending, listed bool) {
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return "", "", false, false, false
	}
	if opID := cmp.Or(t.StartOpID, t.HandoffID); opID != "" {
		if st, ok := s.queryStartOpStatus(ctx, m.ID, opID); ok {
			switch st.State {
			case proto.StartStatusStarted:
				if id := strings.TrimSpace(st.SessionID.String()); id != "" {
					if linked, ok := s.knownTodoSessionIDs(ctx, m.ID); ok {
						sess, _ := s.session(ctx, m.ID, id)
						sess.SessionID = id
						if !startfailure.SessionBelongsToOtherTodo(sess, t.TodoID, linked) {
							return m.ID, id, true, false, true
						}
					}
				}
			case proto.StartStatusPending:
				return "", "", false, true, true
			}
		}
	}
	list, err := s.sessions(ctx, m.ID)
	if err != nil {
		return "", "", false, false, false
	}
	linked, ok := s.knownTodoSessionIDs(ctx, m.ID)
	if !ok {
		return "", "", false, false, false
	}
	for _, c := range list {
		if c.CreationID() == t.TodoID && !startfailure.SessionOwnedByAnyTodo(linked, c) {
			return m.ID, c.SessionID, true, false, true
		}
	}
	if best, ok := startfailure.PickNewestSession(s.findLateWorkspaceSessions(ctx, m, t, list, linked)); ok {
		return m.ID, best.SessionID, true, false, true
	}
	return "", "", false, false, true
}

// autoRetryStart runs the automatic retries of task t's start that failed with err (see above) and returns the last
// result. Each attempt has a whole start's time of its own; ctx is replaced by the last attempt's, whose cancel the
// caller defers through cancels.
func (s *Service) autoRetryStart(ctx context.Context, t *PlanTask, retry bool, mid, sid string, err error, cancels *[]context.CancelFunc) (context.Context, string, string, error) {
	backoff := s.autoRetryBackoff()
	if t.startWithoutReplay() {
		return ctx, mid, sid, err
	}
	n := 0
	for ; err != nil && n < len(backoff) && autoRetryableStart(err); n++ {
		delay := s.models().StartRetryWait(ctx, t.Machine, t.Launcher, t.Model, t.TodoID, err.Error(), backoff[n], max(backoff[len(backoff)-1], 5*time.Minute), s.triageCfg(ctx), time.Now())
		s.noteStartAutoRetry(context.WithoutCancel(ctx), t.TodoID, n+1, err)
		s.logf("task %s: start failed for a passing reason (%v); automatic retry %d of %d in %s", t.TodoID, err, n+1, len(backoff), delay)
		if !modelretry.WaitRetry(ctx, s.runCtx(), delay) || !s.autoRetryStillWanted(t.TodoID) {
			s.logf("task %s: no longer waits for its start or hub stopping; automatic retries stopped", t.TodoID)
			break
		}
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), t.planStartTimeout())
		*cancels = append(*cancels, rcancel)
		// Clear a definite recorded failure so the retry mints a fresh key; keep uncertain outcomes to avoid duplicates.
		recorded := startfailure.AutoRetryClearsRecordedAttempt(t.startAttempt != nil, recordedStartFailure(err), startResultUnknown(err))
		if recorded && !s.clearRecordedStartAttempt(rctx, t) {
			s.logf("task %s: recorded start attempt could not be cleared; automatic retries stopped", t.TodoID)
			break
		}
		if !recorded && t.startAttempt == nil &&
			startfailure.LaunchCouldHaveStarted(t.StartOpID, t.HandoffID, t.startAttemptAt, t.preStartSessionIDs != nil, t.workspaceErrorStage()) &&
			(startResultUnknown(err) || taskStartUnconfirmed(err) || t.StartOpID != "") {
			m, session, found, pending, listed := s.startedMeanwhile(rctx, *t)
			if found {
				s.logf("task %s: the unknown start made session %s/%s; taken as its start", t.TodoID, m, session)
				if t.Placement == nil {
					t.Placement = newPlacement(m, "enforce")
					t.Placement.TaskID = t.TodoID
				}
				t.Placement.markChosen(m, session)
				s.savePlacement(context.WithoutCancel(ctx), t.Placement)
				ctx, mid, sid, err = rctx, m, session, nil
				n++
				break
			}
			if pending {
				s.logf("task %s: previous start op %s is still pending on %s; waiting instead of starting a duplicate", t.TodoID, t.StartOpID, t.Machine)
				continue
			}
			if !listed {
				continue // without the machine's list a retry could open a second Agent: this attempt waits instead
			}
		}
		ctx = rctx
		t.autoRetrying = true
		mid, sid, err = s.startTaskAgent(ctx, t, retry)
		t.autoRetrying = false
	}
	if n > 0 {
		if r := s.startAutoRetriesOf(context.WithoutCancel(ctx), t.TodoID); r != nil {
			last := ""
			if len(r.Reasons) > 0 {
				last = r.Reasons[len(r.Reasons)-1]
			}
			t.noteWhy(i18n.T(s.lang(ctx), "assistant-tasks.start_auto_retried", i18n.Args{"count": fmt.Sprint(n), "reason": last}))
		}
		if err == nil {
			s.logf("task %s: started after %d automatic retries", t.TodoID, n)
		} else if autoRetryableStart(err) {
			s.logf("task %s: automatic retries used up (%d): %v", t.TodoID, n, err)
		}
	}
	return ctx, mid, sid, err
}

// autoRetrySummary is how a failed start's automatic retries read in its supervisor's wake: "" when none ran.
func autoRetrySummary(r *startAutoRetries) string {
	if r == nil {
		return ""
	}
	return startfailure.AutoRetrySummary(r.Count, r.Reasons)
}

// clearRecordedStartAttempt drops a definite recorded start attempt from the plan and t so the next retry mints a
// fresh key; returns false if the plan write failed or the plan holds another attempt so the caller stops retrying.
func (s *Service) clearRecordedStartAttempt(ctx context.Context, t *PlanTask) bool {
	if t == nil || t.startAttempt == nil {
		return true
	}
	key := t.startAttempt.Key
	if t.planID != "" {
		matched := false
		changed, err := s.patchPlanTaskOptsChecked(ctx, t.planID, t.planIndex, nil, func(pt *PlanTask) error {
			if pt.TodoID == t.TodoID && pt.startAttempt != nil && pt.startAttempt.Key == key {
				pt.StartOpID, pt.startAttempt, matched = "", nil, true
			}
			return nil
		})
		if err != nil || !changed || !matched {
			s.logf("task %s: recorded start attempt %s not cleared (changed=%v matched=%v err=%v)", t.TodoID, key, changed, matched, err)
			return false
		}
	}
	t.StartOpID, t.startAttempt = "", nil
	return true
}
