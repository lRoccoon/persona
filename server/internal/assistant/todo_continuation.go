package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type ownerTodoHandoffPlan struct {
	pred        todoPredecessorInfo
	task        PlanTask
	targetAgent string
}

func (s *Service) prepareOwnerTodoHandoff(ctx context.Context, todo Todo, req todoHandoffPostRequest) (ownerTodoHandoffPlan, int, string, error) {
	pred, hasPred := s.todoPredecessor(ctx, todo)
	if source := req.expectedSource; source.SessionID != "" {
		if !hasPred || pred.agent.SessionID != source.SessionID || pred.agent.MachineID != source.MachineID ||
			!machineHandoffOwnsAgent(todo, source.MachineID, source.SessionID) {
			return ownerTodoHandoffPlan{}, http.StatusConflict, "source_changed", i18n.Err("assistant-machine_handoff.agent_changed")
		}
		history, err := s.listTodoContextHandoffs(ctx, todo.ID)
		if err != nil {
			return ownerTodoHandoffPlan{}, http.StatusServiceUnavailable, "handoff_unavailable", err
		}
		if len(history) > 0 && (history[0].DeliveryStatus == handoffDeliveryPending || history[0].DeliveryStatus == handoffDeliveryUnknown) {
			return ownerTodoHandoffPlan{}, http.StatusConflict, "prior_unconfirmed", i18n.Err("assistant-machine_handoff.prior_unconfirmed")
		}
		req.Launcher = pred.launcher()
	}
	targetMachine := cmp.Or(req.Machine, pred.agent.MachineID)
	m, ok := s.machineByName(ctx, targetMachine)
	if !ok {
		return ownerTodoHandoffPlan{}, http.StatusBadRequest, "unknown_machine", fmt.Errorf("unknown machine %q", targetMachine)
	}
	if !m.Reachable {
		return ownerTodoHandoffPlan{}, http.StatusConflict, "machine_offline", machineOffline(m.Name)
	}
	if err := s.models().LauncherScopeErr(ctx, m.ID, req.Launcher); err != nil {
		return ownerTodoHandoffPlan{}, http.StatusConflict, "launcher_out_of_scope", err
	}

	// Unresolved approval, unknown-agent-state, and permission-escalation checks run before anything touches the predecessor.
	// When the predecessor's permission mode cannot be established, default conservatively to "default" so
	// target launcher defaults (e.g. Auto Accept) never silently escalate permissions.
	srcPerm := cmp.Or(pred.permission(), "default")
	effectivePerm := req.Permission
	if effectivePerm == "" {
		effectivePerm = srcPerm
	}
	if err := s.checkContinuationBlockers(ctx, todo, effectivePerm, effectivePerm == "plan", true); err != nil {
		return ownerTodoHandoffPlan{}, http.StatusConflict, continuationBlockerCode(err, "handoff_blocked"), err
	}

	targetCwd := pred.cwd()
	if targetCwd == "" {
		return ownerTodoHandoffPlan{}, http.StatusConflict, "missing_workspace", fmt.Errorf("to-do %s has no workspace directory to continue in", todo.ID)
	}
	if assistantWorkspace(m, targetCwd) {
		return ownerTodoHandoffPlan{}, http.StatusBadRequest, "invalid_workspace", i18n.Err("rpc-errors.agent_assistant_workspace")
	}

	if req.expectedSource.SessionID != "" {
		ws, err := s.taskWorkspaceResolve(ctx, m.ID, targetCwd)
		if err != nil || !ws.Available || !proto.NodeAbs(ws.Cwd) || assistantWorkspace(m, ws.Cwd) {
			return ownerTodoHandoffPlan{}, http.StatusConflict, "workspace_unavailable", i18n.Err("assistant-machine_handoff.workspace")
		}
		targetCwd = ws.Cwd
	}

	// Resolve via DraftFromHandoff -> launch.Resolve before stopping or unlinking the predecessor.
	var prevDefs *assistantwire.LaunchDefaultsInput
	if prev, ok := s.resolvedLaunchFor(ctx, pred.agent.MachineID, pred.agent.SessionID); ok {
		d := prev.DefaultsInput()
		prevDefs = &d
	}
	resolved, _, err := s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine: m.ID, Workdir: targetCwd, Launcher: req.Launcher,
			Model: req.Model, Effort: req.Effort,
			LegacyPermissionMode: effectivePerm, ReadonlyWork: effectivePerm == "plan", Todo: todo.ID,
		},
		DraftFn:       launchadapt.DraftFromHandoff,
		SpaceDefaults: prevDefs,
		Caller:        assistantwire.LaunchCallerInput{Ceiling: effectivePerm, Outbound: "allowed"},
	})
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "readonly_unsupported" {
			return ownerTodoHandoffPlan{}, http.StatusConflict, "readonly_unsupported", err
		}
		var lr *assistantwire.LaunchRefusalError
		if errors.As(err, &lr) && (lr.Code == assistantwire.LaunchFailEffortUnsupported || lr.Code == assistantwire.LaunchFailSpeedUnsupported || lr.Code == assistantwire.LaunchFailInvalid) {
			return ownerTodoHandoffPlan{}, http.StatusBadRequest, "unsupported_launch_modes", err
		}
		return ownerTodoHandoffPlan{}, http.StatusConflict, "launcher_unavailable", err
	}
	req.Model = resolved.EffectiveModel()
	targetAgent := cmp.Or(resolved.Runtime, s.models().LauncherAgent(ctx, m.ID, req.Launcher))
	if err := models.StartModesRefused(req.Launcher, targetAgent, req.Permission, req.Effort); err != nil {
		return ownerTodoHandoffPlan{}, http.StatusBadRequest, "unsupported_launch_modes", err
	}
	if r, bad := s.models().LauncherUnusableNow(ctx, m.ID, req.Launcher); bad {
		return ownerTodoHandoffPlan{}, http.StatusConflict, "launcher_unhealthy", i18n.Err("assistant-tasks.fixed_launcher_unhealthy", i18n.Args{
			"machine": m.ID, "launcher": req.Launcher, "reason": r.Error,
		})
	}

	opID := req.OperationID
	if opID == "" {
		opID = "op_" + randomHex(12)
	}
	prompt := req.Prompt
	if prompt == "" {
		prompt = fmt.Sprintf("Continue to-do %s (%s) from the recorded handoff context above.", todo.ID, todo.Title)
	}
	resolvedCopy := resolved
	return ownerTodoHandoffPlan{
		pred: pred, targetAgent: targetAgent,
		task: PlanTask{
			Title: todo.Title, Prompt: prompt, Machine: m.ID, MachinePolicy: machineFixed, Cwd: targetCwd,
			Launcher: req.Launcher, Runtime: resolved.Runtime, Channel: resolved.Channel,
			Model: req.Model, Effort: resolved.Effort, Permission: effectivePerm,
			Readonly: effectivePerm == "plan", Continues: todo.ID, ReuseTodo: todo.ID, TodoID: todo.ID,
			OwnerStarted: true, HandoffOperationID: opID, preservePermission: true, Resolved: &resolvedCopy,
		},
	}, 0, "", nil
}

func (s *Service) executeOwnerTodoHandoff(ctx context.Context, todoID string, req todoHandoffPostRequest) (*TodoContextHandoff, int, string, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, http.StatusServiceUnavailable, "todos_unavailable", errTodosUnavailable
	}
	req.OperationID, req.Machine, req.Launcher = strings.TrimSpace(req.OperationID), strings.TrimSpace(req.Machine), strings.TrimSpace(req.Launcher)
	req.Model, req.Effort = strings.TrimSpace(req.Model), strings.TrimSpace(req.Effort)
	req.Prompt, req.Permission = strings.TrimSpace(req.Prompt), strings.TrimSpace(req.Permission)
	if req.Launcher == "" && req.expectedSource.SessionID == "" {
		return nil, http.StatusBadRequest, "invalid_request", errors.New("launcher is required")
	}
	if len(req.OperationID) > 128 {
		return nil, http.StatusBadRequest, "invalid_operation_id", errors.New("operation_id must be at most 128 characters")
	}
	if !req.Preview {
		claimErr := s.claimTodoTakeover(todoID)
		if claimErr == nil {
			defer s.releaseTakenTodo(todoID)
		}
		if req.OperationID != "" {
			existing, err := s.getTodoContextHandoffByOp(ctx, todoID, req.OperationID)
			if err != nil {
				return nil, http.StatusServiceUnavailable, "handoff_unavailable", err
			}
			if existing != nil {
				return existing, http.StatusOK, "", nil
			}
		}
		if claimErr != nil {
			return nil, http.StatusConflict, "handoff_in_progress", claimErr
		}
	}
	todo, ok := s.todoNow(todoID)
	if !ok {
		return nil, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found")
	}
	plan, status, code, err := s.prepareOwnerTodoHandoff(ctx, todo, req)
	if err != nil {
		return nil, status, code, err
	}
	task := &plan.task
	if brief, ok := s.briefOfTodo(todoID); ok {
		task.Brief = &brief
	} else if !req.Preview && !req.DeferOnMissingSources {
		brief, err := s.ensureTaskBrief(ctx, todo)
		if err != nil {
			return nil, http.StatusServiceUnavailable, "handoff_unavailable", err
		}
		task.Brief = &brief
	}
	if task.Brief != nil {
		task.DoneWhen = task.Brief.Criteria
	}
	snapshot := s.continuationSnapshot(ctx, todo, plan.pred, *task, task.Launcher, plan.targetAgent)
	if req.Preview {
		return &snapshot, http.StatusOK, "", nil
	}
	if req.DeferOnMissingSources && len(snapshot.MissingSources) > 0 {
		return &snapshot, http.StatusConflict, "missing_sources", fmt.Errorf("handoff deferred: %d source(s) missing or truncated", len(snapshot.MissingSources))
	}

	saved, created, err := s.persistTodoContextHandoff(ctx, snapshot)
	if err != nil {
		return nil, http.StatusServiceUnavailable, "handoff_persist_failed", err
	}
	if !created {
		return &saved, http.StatusOK, "", nil
	}
	task.HandoffID = saved.ID
	todo, err = s.recheckContinuationSnapshot(ctx, task, saved)
	if err != nil {
		return s.finishOwnerHandoff(ctx, saved, handoffLaunchResult{
			status: http.StatusConflict, code: continuationBlockerCode(err, "handoff_blocked"), err: err,
		})
	}
	if s.agentTasks(ctx) {
		s.ensureSupervisor(ctx, todoID)
	}
	stopped, err := s.stopContinuedTaskAgents(ctx, todo)
	if err != nil {
		return s.finishOwnerHandoff(ctx, saved, handoffLaunchResult{
			status: http.StatusConflict, code: continuationBlockerCode(err, "workspace_not_quiescent"), err: err,
		})
	}
	return s.finishOwnerHandoff(ctx, saved, s.launchOwnerContinuation(ctx, task, todo, stopped, plan.targetAgent))
}

type handoffLaunchResult struct {
	status  int
	code    string
	err     error
	machine string
	session string
	agent   string
}

func (s *Service) launchOwnerContinuation(ctx context.Context, task *PlanTask, todo Todo, stopped []TodoAgent, targetAgent string) handoffLaunchResult {
	defer s.releaseTaskWorkspace(task.TodoID)
	start, cancel := context.WithTimeout(ctx, task.planStartTimeout())
	mid, sid, err := s.startTaskAgent(start, task, false)
	cancel()
	if err != nil {
		if taskStartUnconfirmed(err) {
			return handoffLaunchResult{status: http.StatusAccepted, code: "delivery_unknown", err: err}
		}
		return handoffLaunchResult{status: http.StatusConflict, code: "target_start_rejected", err: err}
	}

	// The predecessor links survive a definite rejection. Change the task's round only
	// once the usual start pipeline has confirmed a replacement.
	link, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	result := handoffLaunchResult{status: http.StatusServiceUnavailable, machine: mid, session: sid, agent: cmp.Or(task.startedAgent, targetAgent)}
	if err := s.releaseStoppedAgents(link, todo.ID, stopped); err != nil {
		result.code, result.err = "release_failed", fmt.Errorf("replacement started but releasing the predecessor links failed: %w", err)
		return result
	}
	if todo.DoneAt != nil {
		if err := s.reopenTodo(link, todo.ID); err != nil {
			result.code, result.err = "reopen_failed", fmt.Errorf("replacement started but reopening the to-do failed: %w", err)
			return result
		}
	}
	s.startSupervisionRound(link, todo.ID)
	if err := s.linkPlanAgent(link, *task, mid, sid, false); err != nil {
		// Retain the same confirmed session if the first link write failed.
		if err := s.linkPlanAgent(link, *task, mid, sid, false); err != nil {
			result.code, result.err = "link_failed", fmt.Errorf("replacement started but linking it to the to-do failed: %w", err)
			return result
		}
	}
	result.status = http.StatusOK
	return result
}

func (s *Service) finishOwnerHandoff(ctx context.Context, saved TodoContextHandoff, result handoffLaunchResult) (*TodoContextHandoff, int, string, error) {
	status, detail := handoffDeliveryAccepted, ""
	if result.err != nil {
		status, detail = handoffDeliveryRejected, result.err.Error()
		if result.status == http.StatusAccepted || result.session != "" {
			status = handoffDeliveryUnknown
		}
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	updated, err := s.recordTodoHandoffDelivery(write, saved.ID, result.machine, result.session, result.agent, status, detail)
	if err != nil {
		return &saved, http.StatusServiceUnavailable, "handoff_delivery_record_failed",
			errors.Join(result.err, fmt.Errorf("record handoff delivery: %w", err))
	}
	if result.status == http.StatusAccepted {
		result.err = nil // the saved handoff carries the unconfirmed outcome
	}
	return &updated, result.status, result.code, result.err
}

func continuationBlockerCode(err error, fallback string) string {
	var blocker handoffBlockerError
	if errors.As(err, &blocker) {
		return blocker.code
	}
	return fallback
}

func (s *Service) continuationSnapshot(ctx context.Context, todo Todo, pred todoPredecessorInfo, task PlanTask, launcher, agent string) TodoContextHandoff {
	var supersedes string
	if prev := s.latestTodoContextHandoff(ctx, todo.ID); prev != nil {
		supersedes = prev.ID
	}
	return s.buildTodoContextHandoff(ctx, todoHandoffBuildInput{
		todo: todo, source: pred, brief: task.Brief, operationID: task.HandoffOperationID, supersedesID: supersedes,
		targetMachine: task.Machine, targetLauncher: launcher, targetAgent: agent, targetCwd: taskRunDir(task),
	})
}

// prepareContinuationHandoff runs under the plan's takeover claim, before any predecessor is stopped.
func (s *Service) prepareContinuationHandoff(ctx context.Context, task *PlanTask, todo Todo) (*TodoContextHandoff, error) {
	pred, found := s.todoPredecessor(ctx, todo)
	if !found {
		return nil, nil
	}
	launcher := strings.TrimSpace(task.Launcher)
	if launcher == "" && task.Tier != "" {
		if pick, err := s.models().PickTierCandidate(ctx, task.Tier, models.TierFacts{Machine: task.Machine, Model: task.Model}); err == nil && !pick.Bypass {
			launcher = pick.Tier.Launcher
		}
	}
	launcher = s.models().StartLauncher(ctx, launcher)
	agent := s.models().LauncherAgent(ctx, task.Machine, launcher)
	if task.HandoffOperationID == "" {
		if !pred.switchTo(task.Machine, launcher, agent).any() {
			return nil, nil
		}
		task.HandoffOperationID = "op_" + randomHex(12)
	}
	// An older waiting plan may omit a permission. Bind it to the predecessor before
	// the launcher's defaults can fill it, and keep an explicitly read-only plan read-only.
	task.Permission = cmp.Or(task.Permission, pred.permission(), "default")
	task.Readonly = task.Readonly || task.Permission == "plan"
	task.preservePermission = true
	snapshot := s.continuationSnapshot(ctx, todo, pred, *task, launcher, agent)
	saved, _, err := s.persistTodoContextHandoff(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	task.HandoffID = saved.ID
	return &saved, nil
}

func (s *Service) stopPlannedPredecessor(ctx context.Context, conversation string, task *PlanTask) ([]TodoAgent, error) {
	todo, err := s.taskTodoForConversation(conversation, task.ReuseTodo)
	if err != nil {
		return nil, err
	}
	if s.planRequestGate(*task) != "" || s.requestStartPending(ctx, todo) {
		return nil, i18n.Err("assistant-tasks.request_new_plan")
	}
	if task.Brief != nil {
		if err := s.checkContinuationScope(task); err != nil {
			return nil, err
		}
	}
	snapshot, err := s.prepareContinuationHandoff(ctx, task, todo)
	if err != nil {
		return nil, err
	}
	if snapshot == nil {
		return s.stopContinuedTaskAgents(ctx, todo)
	}
	todo, err = s.recheckContinuationSnapshot(ctx, task, *snapshot)
	if err != nil {
		return nil, err
	}
	return s.stopContinuedTaskAgents(ctx, todo)
}

func (s *Service) rejectPlannedHandoff(ctx context.Context, task *PlanTask, cause error) {
	if task.HandoffID == "" {
		return
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	if _, err := s.recordTodoHandoffDelivery(write, task.HandoffID, task.Machine, "", "", handoffDeliveryRejected, cause.Error()); err != nil {
		s.logf("to-do %s: record rejected handoff: %v", task.ReuseTodo, err)
	}
}

func (s *Service) recheckContinuationSnapshot(ctx context.Context, task *PlanTask, snapshot TodoContextHandoff) (Todo, error) {
	todo, ok := s.todoNow(snapshot.TodoID)
	if !ok {
		return Todo{}, errors.New("to-do disappeared during handoff")
	}
	pred, ok := s.todoPredecessor(ctx, todo)
	if !ok || pred.agent.MachineID != snapshot.SourceMachine || pred.agent.SessionID != snapshot.SourceSession {
		return Todo{}, handoffBlockerError{code: "source_changed", msg: i18n.Err("assistant-machine_handoff.agent_changed").Error()}
	}
	if err := s.checkContinuationScope(task); err != nil {
		return Todo{}, err
	}
	if err := checkHandoffBrief(task, snapshot); err != nil {
		return Todo{}, err
	}
	// The predecessor can change modes while the transcript and workspace are read.
	if live, ok := s.session(ctx, snapshot.SourceMachine, snapshot.SourceSession); ok && live.PermissionMode != "" {
		pred.session, pred.hasSess = live, true
	}
	return todo, checkContinuationPermission(todo.ID, pred, task.Permission, task.Readonly)
}

func checkHandoffBrief(task *PlanTask, snapshot TodoContextHandoff) error {
	if snapshot.BriefRevision != "" && snapshot.BriefRevision != handoffBriefRevision(task.Brief) {
		return continuationScopeChanged(task.Continues)
	}
	return nil
}
