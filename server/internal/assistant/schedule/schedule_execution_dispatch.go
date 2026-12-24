package schedule

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// WorkoutRouting is the destination policy for one automatic workout report. Its fields stay private so the
// package's application records keep a stable shape; callers read the policy through its methods. The zero value
// uses ordinary scheduling and has no destination to save or release.
type WorkoutRouting struct {
	ongoing bool
	release func()
	keep    func(ref assistantwire.SessionRef, replacedSource bool)
}

// nativeThreadStartedError is a briefing's failure to send its prompt after its native thread was made
// (startBriefingInNativeSession): a retry of the run would make another empty thread, so the node's preparation timeout
// is not retried there (isTransientPreDeliveryError).
type nativeThreadStartedError struct{ error }

func (e nativeThreadStartedError) Unwrap() error { return e.error }

// DailyWorkoutRouting saves a workout chat for the report's training day.
func DailyWorkoutRouting(keep func(assistantwire.SessionRef, bool)) WorkoutRouting {
	return WorkoutRouting{keep: keep}
}

// OngoingWorkoutRouting holds the ongoing chat selection until the scheduled attempt ends.
func OngoingWorkoutRouting(release func(), keep func(assistantwire.SessionRef, bool)) WorkoutRouting {
	return WorkoutRouting{ongoing: true, release: release, keep: keep}
}

// UsesOngoingChat reports whether the report must continue the persisted ongoing main chat.
func (r WorkoutRouting) UsesOngoingChat() bool { return r.ongoing }

// Release frees the ongoing chat selection. It is safe to call on a zero value and more than once is the caller's
// concern (the lock token itself is one-shot).
func (r WorkoutRouting) Release() {
	if r.release != nil {
		r.release()
	}
}

// Keep records the conversation that actually carried the report.
func (r WorkoutRouting) Keep(ref assistantwire.SessionRef, replacedSource bool) {
	if r.keep != nil {
		r.keep(ref, replacedSource)
	}
}

func (t Task) HealthWorkoutReport() bool {
	return t.WorkoutID != "" && t.Space == identity.SpaceHealth
}

func ongoingWorkoutUnavailable(err error, sid string) bool {
	var refusal *rpc.Error
	return err != nil && (err.Error() == "conversation "+sid+" is gone" ||
		errors.Is(err, assistantwire.ErrNoDevice) || errors.Is(err, db.ErrConversationDeleted) ||
		errors.As(err, &refusal) && refusal.Code == "conversation_deleted")
}

// followupCompact reports whether a follow-up into machine/sid should ask the runtime to compact before the text
// goes in: the conversation's latest reply filled most of its context window, so a message sent into it as it is can
// be refused by the model service (a bare 400) and replayed for nothing. A runtime that cannot compact ignores the
// ask, and a conversation whose context is unknown or has headroom keeps the send exactly as before.
func (c *Component) followupCompact(ctx context.Context, machine, sid string) bool {
	sess, ok := c.host.Session(ctx, machine, sid)
	return ok && proto.ContextNearlyFull(int(sess.ContextTokens), int(sess.ContextWindow))
}

// Task-specific wire parameters and execution evidence stay together; runTask owns the scheduling lifecycle.
func (c *Component) taskSourceParams(ctx context.Context, t Task, text, cwd string, lang i18n.Lang) (map[string]any, error) {
	params := map[string]any{"session_id": t.SessionID, "text": text, "message_source": TaskMessageSource(t), "permission_mode": t.PermissionMode, "resume_only": true}
	if cwd != "" {
		params["cwd"], params["task_execution"] = cwd, true
	}
	if c.followupCompact(ctx, t.MachineID, t.SessionID) {
		params["compact_if_full"] = true
	}
	err := c.host.SendModel(ctx, t.MachineID, t.SessionID, params, lang)
	params["model_source"] = modelhttp.Source{Role: "routine", Todo: t.TodoID, Routine: t.ID}.Safe()
	return params, err
}

func TaskResumeParams(t Task, text string, ex TaskExecution) map[string]any {
	return TaskResumeParamsFor(t, text, ex, false)
}

// TaskResumeParamsFor is TaskResumeParams with the compaction fallback: compactIfFull asks the node to compact a
// nearly full conversation with the runtime's own command before the text goes in (a followupCompact result).
func TaskResumeParamsFor(t Task, text string, ex TaskExecution, compactIfFull bool) map[string]any {
	params := map[string]any{"model_source": modelhttp.Source{Role: "routine", Todo: t.TodoID, Routine: t.ID}, "session_id": t.RunSessionID, "text": text, "message_source": TaskMessageSource(t), "permission_mode": t.PermissionMode, "resume_only": true, "cwd": ex.Cwd, "task_execution": true}
	if ex.LegacyCompatible {
		params[devicewire.LegacyTaskExecution] = true
	}
	if compactIfFull {
		params["compact_if_full"] = true
	}
	return params
}

func (c *Component) startScheduledConversation(ctx context.Context, task, snapshot Task, text string, ex TaskExecution, clean, canNameSession bool, dispatch *scheduledDispatchTracker) (proto.Session, bool, error) {
	briefing := snapshot.ScheduledBriefingAllowed()
	if briefing && !canNameSession {
		return c.startBriefingInNativeSession(ctx, task, snapshot, text, ex, dispatch)
	}
	startedAt := time.Now()
	var newID string
	if clean || briefing {
		newID = c.host.NewGuestSessionID()
		if clean {
			c.NoteCleanRound(newID, task.ID)
		}
		c.noteRunRound(ex.MachineID, newID, task.ID, task.RunGrantBasis, task.promptRunID, startedAt, snapshot)
	}
	sess, err := c.host.StartTaskConversation(ctx, task, text, ex, newID)
	matched := newID != "" && sess.SessionID == newID && sess.MachineID == ex.MachineID
	if newID != "" && (err != nil || !matched) {
		c.EndRound(ex.MachineID, newID, task.ID)
	}
	if err == nil && !matched {
		c.noteRunRound(sess.MachineID, sess.SessionID, task.ID, task.RunGrantBasis, task.promptRunID, startedAt, snapshot)
	}
	return sess, err != nil && c.host.SendUnknown(err), err
}

func (c *Component) startBriefingInNativeSession(ctx context.Context, task, snapshot Task, text string, ex TaskExecution, dispatch *scheduledDispatchTracker) (proto.Session, bool, error) {
	sess, err := c.host.StartTaskConversation(ctx, task, "", ex, "")
	if err != nil {
		return sess, false, err
	}
	if sess.SessionID == "" || sess.MachineID != ex.MachineID {
		return sess, false, errors.New("briefing startup did not identify a session on the selected machine")
	}
	task.RunSessionID = sess.SessionID
	params := TaskResumeParamsFor(task, text, ex, c.followupCompact(ctx, sess.MachineID, sess.SessionID))
	if dispatch.onceID != "" {
		params["once_id"] = dispatch.onceID
	}
	launched := assistantwire.ModelBinding{Provider: models.LauncherProvider(ex.Launcher), Model: ex.Model, Effort: ex.Effort}
	if err := c.host.Models().FinishModel(ctx, "task."+task.ID, params, launched); err != nil {
		return sess, false, err
	}
	c.noteRunRound(sess.MachineID, sess.SessionID, task.ID, task.RunGrantBasis, task.promptRunID, time.Now(), snapshot)
	if err := c.resumeOwn(ctx, sess.MachineID, sess.SessionID, params, task.PromptSelections, dispatch); err != nil {
		c.EndRound(sess.MachineID, sess.SessionID, task.ID)
		return sess, c.host.SendUnknown(err), nativeThreadStartedError{err}
	}
	sess.Status, sess.State = proto.StatusWorking, proto.StateWorking
	return sess, false, nil
}

type logicalConversationReader interface {
	LogicalConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error)
}

func (s *Component) resolveSourceSessionExecution(ctx context.Context, machine, sid string, c proto.Session, ok bool) (launcher, agent string) {
	if sid == "" {
		return "", ""
	}
	if !ok {
		if d, found := s.host.DecoratedSession(machine, sid); found {
			c, ok = d, true
		} else if n, found := s.host.NodeSession(machine, sid); found {
			c, ok = n, true
		}
	}
	agent = strings.TrimSpace(c.Agent)
	if l := strings.TrimSpace(c.Launcher); l != "" {
		return l, agent
	}
	var activeEngine string
	if st, hasLogical := s.host.Store().(logicalConversationReader); hasLogical && machine != "" {
		if conv, err := st.LogicalConversation(ctx, machine, sid); err == nil && conv != nil {
			if active, hasActive := conv.Active(); hasActive {
				activeEngine = proto.AssistantEngineKind(strings.TrimSpace(active.Engine))
				if agent == "" {
					agent = activeEngine
				}
				if l := strings.TrimSpace(active.Launcher); l != "" {
					return l, agent
				}
			}
		}
	}
	if c.ModelPick != nil {
		if l := strings.TrimSpace(c.ModelPick.Launcher); l != "" {
			return l, agent
		}
	}
	if d, found := s.host.DecoratedSession(machine, sid); found {
		if agent == "" {
			agent = strings.TrimSpace(d.Agent)
		}
		if l := strings.TrimSpace(d.Launcher); l != "" {
			return l, agent
		}
		if d.ModelPick != nil {
			if l := strings.TrimSpace(d.ModelPick.Launcher); l != "" {
				return l, agent
			}
		}
	}
	if activeEngine != "" {
		return activeEngine, agent
	}
	if ok && !c.LogicalPlaceholder {
		if agent != "" {
			return agent, agent
		}
		if engine := proto.SessionEngineAgent(c); engine != "" {
			return engine, engine
		}
	}
	return "", agent
}

func (s *Component) resolveSourceSessionLauncher(ctx context.Context, machine, sid string) string {
	if sid == "" {
		return ""
	}
	c, ok := s.host.Session(ctx, machine, sid)
	launcher, _ := s.resolveSourceSessionExecution(ctx, machine, sid, c, ok)
	return launcher
}

func (s *Component) sourceTaskExecution(ctx context.Context, t Task, params map[string]any) *TaskExecution {
	c, ok := s.host.Session(ctx, t.MachineID, t.SessionID)
	used, _ := params["launcher"].(string)
	used = strings.TrimSpace(used)
	agent := strings.TrimSpace(c.Agent)
	if used == "" && t.SessionID != "" {
		var resolvedAgent string
		used, resolvedAgent = s.resolveSourceSessionExecution(ctx, t.MachineID, t.SessionID, c, ok)
		agent = cmp.Or(agent, resolvedAgent)
	}
	model, _ := params["model"].(string)
	effort, _ := params["effort"].(string)
	cwd, _ := params["cwd"].(string)
	runtime, _ := params["runtime"].(string)
	return &TaskExecution{MachineID: cmp.Or(string(c.ExecutionMachineID()), t.MachineID), Launcher: used, Model: model, Effort: effort,
		Agent: agent, Cwd: cmp.Or(cwd, c.Cwd), Runtime: runtime, PermissionMode: cmp.Or(t.PermissionMode, c.PermissionMode)}
}

// A pre-dispatch refusal may select the task's own conversation. A lost RPC response is not such proof.
func TaskSourceDefinitelyUnsent(err error, id string) bool {
	return errors.Is(err, apierr.ErrOffline) || errors.Is(err, assistantwire.ErrNoDevice) || nodeOutdated(err) || (err != nil && taskConversationUnavailable(err, id))
}

func (c *Component) taskConversationChanged(t Task, ex TaskExecution, override assistantwire.ModelBinding, run *ScheduleRun) bool {
	reason := taskExecutionChangeReason(t, ex, override)
	if reason == "" {
		return false
	}
	run.ConversationReason = reason
	c.host.Logf("task %s: %s; starting a new conversation", t.ID, run.ConversationReason)
	return true
}

func taskExecutionChangeReason(t Task, ex TaskExecution, override assistantwire.ModelBinding) string {
	switch {
	case t.RunExecution != nil && !compatibleTaskExecution(*t.RunExecution, ex):
		return "execution_changed"
	case t.RunExecution == nil && (t.Cwd != "" || t.ExecutionMachineID != "" || override != (assistantwire.ModelBinding{})):
		return "legacy_context"
	}
	return ""
}

// sourceSendUnknown reports whether a source-conversation send error leaves delivery uncertain.
// ErrNotSent and delivered:"none" prove nothing was delivered; anything else must not be retried.
func sourceSendUnknown(err error) bool {
	return !errors.Is(err, rpc.ErrNotSent) && callerror.Delivered(err) != "none"
}

func taskRunCompatibilityEvidence(ctx context.Context, run *ScheduleRun) {
	if devicewire.LegacyTaskExecutionUsed(ctx) {
		run.CompatibilityFallback = devicewire.LegacyTaskExecutionFallback
	}
}

func (c *Component) failTaskRun(ctx context.Context, t Task, run ScheduleRun, err error, unknown bool) (proto.Session, error) {
	taskRunCompatibilityEvidence(ctx, &run)
	run.Status, run.Error, run.DeliveryUnknown = RunFailed, err.Error(), unknown
	if unknown {
		run.Phase = assistantwire.ScheduleUnconfirmed
		if run.OriginSessionID == "" && run.NoticeOriginSet && run.NoticeOrigin.MachineID != "" && run.NoticeOrigin.SessionID != "" {
			run.OriginMachineID, run.OriginSessionID = run.NoticeOrigin.MachineID, run.NoticeOrigin.SessionID
		}
	}
	id, streak := c.recordRunResult(run)
	run.ID = id
	if t.PageID != "" {
		c.pages.StatusChanged(t.PageID)
		return proto.Session{}, err
	}
	if !unknown && run.Execution != nil {
		ex := run.Execution
		c.host.Logf("task %s refused before dispatch: retried=%t launcher=%q model=%q effort=%q: %v", t.ID, run.Retried, ex.Launcher, ex.Model, ex.Effort, err)
	}
	if unknown {
		c.OneOffFailed(ctx, t, run)
	} else {
		// A confirmed failure before dispatch is an actual run outcome: one alert per error, with the order and
		// recovery bookkeeping that ordinary watched runs get. One-offs, manual runs and briefings keep their paths.
		if failureNoticeTracked(t, run) {
			c.SettleFailureNoticeFailure(ctx, t, run, run.Error, streak)
		}
		c.oneOffNotStarted(ctx, t, run, err)
		if reran, escalated := c.fallBackOrEscalate(ctx, t, run, run.MachineID, run.Error, true); !reran && !escalated {
			c.relayConclusion(ctx, t, run, run.MachineID, proto.Session{}, run.Error)
		}
	}
	return proto.Session{}, err
}

// Only structured parameter refusals stop the automatic retry. Provider configuration can change between
// admission and request preparation, so provider/RPC/discovery errors retain their existing recovery path.
func taskConfigurationRefusal(err error) bool {
	var message *i18n.Message
	if !errors.As(err, &message) {
		return false
	}
	switch message.Key {
	case "assistant-models.err_effort_unsupported", "assistant-models.err_model_invalid", "assistant-schedule.task_execution_wait_timeout":
		return true
	}
	return false
}
