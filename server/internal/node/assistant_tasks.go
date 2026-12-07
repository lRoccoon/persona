package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() {
	nodeRPC(assistantwire.DeviceAssistantStopBackgroundTasks, (*Node).assistantStopBackgroundTasksRPC)
}

type stoppedBackgroundTasksKey struct{}

// withStoppedBackgroundTasks attaches the background task descriptions explicitly stopped by the owner
// so assistantSend delivers the stopped-tasks notice into the agent's next message.
func withStoppedBackgroundTasks(ctx context.Context, tasks []string) context.Context {
	if len(tasks) == 0 {
		return ctx
	}
	return context.WithValue(ctx, stoppedBackgroundTasksKey{}, slices.Clone(tasks))
}

func stoppedBackgroundTasksFrom(ctx context.Context) []string {
	tasks, _ := ctx.Value(stoppedBackgroundTasksKey{}).([]string)
	return tasks
}

const (
	codexTaskSyncTimeout      = 5 * time.Second
	maxBlockingBackgroundList = 10
	maxBlockingTaskDescRunes  = 80
	maxRefusalSummaryTasks    = 3
)

// assistantBackgroundTask records live metadata for a running background task or monitor reported by the runtime.
type assistantBackgroundTask struct {
	id          proto.BackgroundTaskID
	kind        proto.BackgroundTaskKind
	description string
	startedAt   time.Time
}

// rememberTasks preserves the inventory for the next node connection.
func (n *Node) rememberTasks(id string, tasks []string) {
	n.mu.Lock()
	process := n.procs[id]
	n.mu.Unlock()
	n.state.update(id, backgroundTaskState(process, tasks))
}

func backgroundTaskState(process *assistantProc, tasks []string) func(*sessionState) bool {
	return func(st *sessionState) bool {
		cwd, launcher := st.Cwd, st.Launcher
		if process != nil {
			st.Cwd = cmp.Or(st.Cwd, process.cwd)
			st.Launcher = cmp.Or(st.Launcher, process.launcher)
		}
		if slices.Equal(st.Tasks, tasks) && st.Cwd == cwd && st.Launcher == launcher {
			return false
		}
		st.Tasks = tasks
		return true
	}
}

func (p *assistantProc) forgetTaskInventory() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.forgetTaskInventoryLocked()
}

func (p *assistantProc) forgetTaskInventoryLocked() {
	p.tasks = nil
	p.taskDetails = nil
	p.invalidateUpdateTasksLocked()
}

// updateTaskInventory orders writes with persistMu, Node.mu, keeper.mu, then assistantProc.mu.
// The callback can mutate the exact process while it belongs to the Node or keeper.
func (c *codexConn) updateTaskInventory(change func(*Node, bool, bool) bool) {
	p := c.p
	for {
		n := p.ownerOr(c.n)
		n.state.persistMu.Lock()
		n.mu.Lock()
		current := n.procs[p.id] == p
		keeper := n.keeper
		if keeper != nil {
			keeper.mu.Lock()
		}
		p.mu.Lock()
		sameOwner := p.ownerOr(c.n) == n
		kept := !current && keeper != nil && keeper.procs[p.id] == p
		save := sameOwner && change(n, current, kept)
		tasks := p.tasks
		p.mu.Unlock()
		if keeper != nil {
			keeper.mu.Unlock()
		}
		n.mu.Unlock()
		if save {
			n.state.updatePersistLocked(p.id, backgroundTaskState(p, tasks))
		}
		n.state.persistMu.Unlock()
		if sameOwner {
			return
		}
	}
}

// requestTaskSync schedules one reader and coalesces triggers into a trailing
// read. The shared completion closes once the worker has drained those triggers.
func (c *codexConn) requestTaskSync() <-chan struct{} {
	return c.scheduleTaskSync(true)
}

func (c *codexConn) scheduleTaskSync(supersede bool) <-chan struct{} {
	p := c.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped.Load() {
		return nil
	}
	if p.tasksSyncDone == nil {
		p.tasksSyncDone = make(chan struct{})
		go c.runTaskSync()
	} else {
		p.tasksSyncAgain = true
		if supersede {
			p.tasksRevision++
		}
	}
	return p.tasksSyncDone
}

// syncTasks reports whether the inventory was observed and no sync worker was in flight when it checked.
// Callers deciding whether they can stop the process must recheck tasksObserved, tasksSyncDone and len(p.tasks) under p.mu.
func (c *codexConn) syncTasks(ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false
	}
	return c.waitTaskSync(ctx, c.requestTaskSync())
}

func (c *codexConn) waitTaskSync(ctx context.Context, done <-chan struct{}) bool {
	if done == nil {
		return false
	}
	select {
	case <-done:
		c.p.mu.Lock()
		defer c.p.mu.Unlock()
		return ctx.Err() == nil && c.p.tasksObserved && c.p.tasksSyncDone == nil
	case <-ctx.Done():
		return false
	}
}

func (p *assistantProc) refreshCodexTasksForRetire(ctx context.Context) {
	p.mu.Lock()
	done := p.tasksSyncDone
	refresh := p.cx != nil && p.alive() && !p.busy && !p.compacting && !p.manual && !p.tasksEmptyLocked()
	p.mu.Unlock()
	if !refresh {
		return
	}
	if done != nil {
		p.cx.waitTaskSync(ctx, done)
	} else {
		p.cx.syncTasks(ctx)
	}
}

func (c *codexConn) runTaskSync() {
	p := c.p
	p.mu.Lock()
	for !p.stopped.Load() {
		revision := p.tasksRevision
		p.tasksSyncAgain = false
		p.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), codexTaskSyncTimeout)
		tasks, err := c.readBackgroundTasks(ctx)
		cancel()
		c.commitTaskSync(revision, tasks, err)
		p.mu.Lock()
		if !p.tasksSyncAgain {
			break
		}
	}
	close(p.tasksSyncDone)
	p.tasksSyncDone, p.tasksSyncAgain = nil, false
	p.mu.Unlock()
}

func (c *codexConn) commitTaskSync(revision uint64, tasks []string, err error) {
	p := c.p
	committed := false
	changed := false
	c.updateTaskInventory(func(_ *Node, current, kept bool) bool {
		if !(current || kept) || p.stopped.Load() || p.tasksRevision != revision || p.tasksCleaning != 0 || p.taskStopPending {
			return false
		}
		committed = true
		p.tasksObserved = err == nil
		p.tasksRevision++
		if err == nil {
			changed = !slices.Equal(p.tasks, tasks)
			p.tasks = tasks
			p.taskDetails = mergeTaskDetails(p.taskDetails, tasks, time.Now().UTC())
		}
		return current && err == nil
	})
	if committed && err != nil && !errors.Is(err, context.Canceled) {
		c.p.ownerOr(c.n).logger.Printf("assistant codex %s: list background terminals: %v", short(c.p.id), err)
	}
	if changed {
		c.p.ownerOr(c.n).notifySessionsSoon()
	}
	if p.retiring.Load() {
		c.p.ownerOr(c.n).settleSoon(p)
	}
}

// mergeTaskDetails preserves earlier start times for still-running tasks matched by description.
func mergeTaskDetails(prev []assistantBackgroundTask, tasks []string, now time.Time) []assistantBackgroundTask {
	if len(tasks) == 0 {
		return nil
	}
	used := make([]bool, len(prev))
	out := make([]assistantBackgroundTask, 0, len(tasks))
	for _, desc := range tasks {
		started := now
		for i, old := range prev {
			if !used[i] && old.description == desc {
				used[i] = true
				if !old.startedAt.IsZero() {
					started = old.startedAt
				}
				break
			}
		}
		out = append(out, assistantBackgroundTask{
			kind:        proto.BackgroundTaskKindShell,
			description: desc,
			startedAt:   started,
		})
	}
	return out
}

// recordBackgroundTasks preserves the difference between an explicit empty
// runtime event and an absent, null or malformed list. Unknown evidence keeps
// existing task descriptions, so it cannot erase visible active work.
func (p *assistantProc) recordBackgroundTasks(raw json.RawMessage) ([]string, error) {
	tasks, _, err := p.recordBackgroundTasksChanged(raw)
	return tasks, err
}

func (p *assistantProc) recordBackgroundTasksChanged(raw json.RawMessage) ([]string, bool, error) {
	var event *[]*struct {
		TaskID      proto.BackgroundTaskID `json:"task_id"`
		ID          proto.BackgroundTaskID `json:"id"`
		TaskType    string                 `json:"task_type"`
		Description string                 `json:"description"`
		StartedAt   string                 `json:"started_at"`
	}
	if err := json.Unmarshal(raw, &event); err != nil || event == nil {
		p.invalidateUpdateTasks()
		return nil, false, errors.New("explicit background task list unavailable")
	}
	now := time.Now().UTC()
	tasks := make([]string, 0, len(*event))
	incoming := make([]assistantBackgroundTask, 0, len(*event))
	for _, item := range *event {
		if item == nil {
			p.invalidateUpdateTasks()
			return nil, false, errors.New("background task entry is not an object")
		}
		tasks = append(tasks, item.Description)
		kind := proto.BackgroundTaskKindShell
		if strings.Contains(strings.ToLower(item.TaskType), "monitor") {
			kind = proto.BackgroundTaskKindMonitor
		}
		var started time.Time
		if ts := strings.TrimSpace(item.StartedAt); ts != "" {
			if parsed, parseErr := time.Parse(time.RFC3339Nano, ts); parseErr == nil {
				started = parsed.UTC()
			}
		}
		incoming = append(incoming, assistantBackgroundTask{
			id:          proto.BackgroundTaskID(cmp.Or(strings.TrimSpace(string(item.TaskID)), strings.TrimSpace(string(item.ID)))),
			kind:        kind,
			description: item.Description,
			startedAt:   started,
		})
	}
	p.mu.Lock()
	changed := !slices.Equal(p.tasks, tasks)
	used := make([]bool, len(p.taskDetails))
	for i := range incoming {
		if !incoming[i].startedAt.IsZero() {
			continue
		}
		matched := false
		if incoming[i].id != "" {
			for j, old := range p.taskDetails {
				if !used[j] && old.id == incoming[i].id {
					used[j] = true
					if !old.startedAt.IsZero() {
						incoming[i].startedAt = old.startedAt
					}
					matched = true
					break
				}
			}
		}
		if !matched {
			for j, old := range p.taskDetails {
				if !used[j] && old.description == incoming[i].description {
					used[j] = true
					if !old.startedAt.IsZero() {
						incoming[i].startedAt = old.startedAt
					}
					break
				}
			}
		}
		if incoming[i].startedAt.IsZero() {
			incoming[i].startedAt = now
		}
	}
	p.tasks, p.taskDetails, p.tasksObserved = tasks, incoming, true
	p.tasksRevision++
	p.lastActive = now
	p.mu.Unlock()
	return tasks, changed, nil
}

// backgroundTaskDetailsLocked returns live task details synchronized with p.tasks (including tests that seed p.tasks directly).
// Caller holds p.mu.
func (p *assistantProc) backgroundTaskDetailsLocked() []assistantBackgroundTask {
	if len(p.tasks) == 0 {
		return nil
	}
	if len(p.taskDetails) == len(p.tasks) {
		same := true
		for i, desc := range p.tasks {
			if p.taskDetails[i].description != desc {
				same = false
				break
			}
		}
		if same {
			return slices.Clone(p.taskDetails)
		}
	}
	out := make([]assistantBackgroundTask, len(p.tasks))
	for i, desc := range p.tasks {
		out[i] = assistantBackgroundTask{
			kind:        proto.BackgroundTaskKindShell,
			description: desc,
		}
	}
	return out
}

func truncateTaskDescription(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

// busyRefusal builds a CodeConversationBusy refusal carrying a structured reason distinguishing
// background-task-only blocking from a running turn or compaction.
func (p *assistantProc) busyRefusal(ctx context.Context, msgKey, bgKey string) error {
	lang := i18n.From(ctx)
	p.mu.Lock()
	var turnRunning, pendingAsks bool
	if p.cx != nil {
		p.cx.mu.Lock()
		turnRunning, pendingAsks = p.cx.turnID != "", len(p.cx.asks) > 0
		p.cx.mu.Unlock()
	}
	busy := p.busy || turnRunning || pendingAsks || slices.ContainsFunc(p.written, p.holdsLocked)
	compacting := p.compacting || p.manual || p.releaseCompaction
	details := p.backgroundTaskDetailsLocked()
	p.mu.Unlock()

	if len(details) > 0 && !busy && !compacting {
		limit := min(len(details), maxBlockingBackgroundList)
		blocking := make([]proto.BlockingBackgroundTask, 0, limit)
		summaryParts := make([]string, 0, min(len(details), maxRefusalSummaryTasks))
		for i, d := range details {
			desc := truncateTaskDescription(d.description, maxBlockingTaskDescRunes)
			if i < limit {
				blocking = append(blocking, proto.BlockingBackgroundTask{
					Description: desc,
					StartedAt:   d.startedAt,
				})
			}
			if i < maxRefusalSummaryTasks {
				if desc == "" {
					desc = i18n.T(lang, "assistant-undelivered.background_task_unnamed")
				}
				summaryParts = append(summaryParts, desc)
			}
		}
		if len(details) > maxRefusalSummaryTasks {
			summaryParts = append(summaryParts, i18n.T(lang, "assistant-undelivered.background_tasks_more", i18n.Args{"count": len(details) - maxRefusalSummaryTasks}))
		}
		msg := i18n.T(lang, bgKey, i18n.Args{
			"count": len(details),
			"tasks": strings.Join(summaryParts, ", "),
		})
		return refusal(assistantwire.CodeConversationBusy, msg, map[string]any{
			"reason":                 assistantwire.BusyReasonBackgroundTasks,
			"background_tasks":       blocking,
			"background_tasks_count": len(details),
		})
	}
	reason := assistantwire.BusyReasonTurn
	if compacting && !busy {
		reason = assistantwire.BusyReasonCompacting
	}
	return refusal(assistantwire.CodeConversationBusy, i18n.T(lang, msgKey), map[string]any{
		"reason": reason,
	})
}

func (n *Node) assistantStopBackgroundTasksRPC(ctx context.Context, p assistantwire.StopBackgroundTasksParams) (assistantwire.StopBackgroundTasksResult, error) {
	if p.Lang != "" {
		ctx = i18n.With(ctx, i18n.Lang(p.Lang))
	}
	stopped, err := n.assistantStopBackgroundTasks(ctx, string(p.Session))
	if err != nil {
		return assistantwire.StopBackgroundTasksResult{}, err
	}
	return assistantwire.StopBackgroundTasksResult{StoppedTasks: stopped}, nil
}

// assistantStopBackgroundTasks stops running background tasks/monitors of conversation id when the owner explicitly
// chooses "stop background tasks and send". It refuses if a foreground turn, compaction, pending ask, or held input
// is active so foreground work is never interrupted silently.
func (n *Node) assistantStopBackgroundTasks(ctx context.Context, id string) ([]string, error) {
	if id == "" {
		return nil, errors.New("session_id is required")
	}
	defer n.typing.lock(id)()
	defer n.assistantLife.lock(id)()
	n.mu.Lock()
	p := n.procs[id]
	n.mu.Unlock()
	if p == nil || !p.alive() {
		n.rememberTasks(id, nil)
		n.notifySessionsSoon()
		return nil, nil
	}
	p.mu.Lock()
	var turnRunning, pendingAsks bool
	if p.cx != nil {
		p.cx.mu.Lock()
		turnRunning, pendingAsks = p.cx.turnID != "", len(p.cx.asks) > 0
		p.cx.mu.Unlock()
	}
	busy := p.busy || turnRunning || pendingAsks || slices.ContainsFunc(p.written, p.holdsLocked)
	compacting := p.compacting || p.manual || p.releaseCompaction
	stopped := slices.Clone(p.tasks)
	isCodex := p.cx != nil
	p.mu.Unlock()
	if busy || compacting {
		reason := assistantwire.BusyReasonTurn
		if compacting && !busy {
			reason = assistantwire.BusyReasonCompacting
		}
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_stop_background_busy"), map[string]any{
			"reason": reason,
		})
	}
	if isCodex {
		_ = p.cx.cleanBackgroundTerminals(context.WithoutCancel(ctx))
	}
	n.cancelAssistantRecovery(id)
	n.stopAssistantProcessAndForgetTasks(id)
	stopAndWait([]*assistantProc{p})
	waitRunnerRetiredForRestart(p)
	n.notifySessionsSoon()
	lang := i18n.From(ctx)
	out := make([]string, 0, len(stopped))
	for _, desc := range stopped {
		d := truncateTaskDescription(desc, maxBlockingTaskDescRunes)
		if d == "" {
			d = i18n.T(lang, "assistant-undelivered.background_task_unnamed")
		}
		out = append(out, d)
	}
	return out, nil
}

// mergeLiveBackgroundTasks adds running tasks reported by the live assistant process (e.g. background_tasks_changed
// or Codex background terminals) to s.Background when not already listed from the transcript, so the session row
// never omits active background work.
func mergeLiveBackgroundTasks(s *proto.Session, live []assistantBackgroundTask) {
	if s == nil || len(live) == 0 {
		return
	}
	seenID := make(map[proto.BackgroundTaskID]bool, len(s.Background))
	seenDesc := make(map[string]int, len(s.Background))
	for _, b := range s.Background {
		if b.ID != "" {
			seenID[b.ID] = true
		}
		if d := strings.TrimSpace(b.Description); d != "" {
			seenDesc[d]++
		}
	}
	for _, lt := range live {
		if lt.id != "" && seenID[lt.id] {
			continue
		}
		d := strings.TrimSpace(lt.description)
		if lt.id == "" && d != "" && seenDesc[d] > 0 {
			seenDesc[d]--
			continue
		}
		if lt.id != "" {
			seenID[lt.id] = true
		}
		s.Background = append(s.Background, proto.BackgroundTask{
			ID:          lt.id,
			Kind:        cmp.Or(lt.kind, proto.BackgroundTaskKindShell),
			Description: truncateTaskDescription(lt.description, maxBlockingTaskDescRunes),
			StartedAt:   lt.startedAt,
		})
	}
}

func (p *assistantProc) invalidateUpdateTasks() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.invalidateUpdateTasksLocked()
}

func (p *assistantProc) invalidateUpdateTasksLocked() {
	p.tasksObserved = false
	p.tasksRevision++
}

func (p *assistantProc) tasksEmptyLocked() bool {
	return p.tasksObserved && len(p.tasks) == 0 && p.tasksSyncDone == nil
}

func (p *assistantProc) observedUpdateTasks() ([]string, uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.tasksObserved {
		return nil, p.tasksRevision, errors.New("runtime background inventory has not been explicitly observed")
	}
	return slices.Clone(p.tasks), p.tasksRevision, nil
}

// claudeTasksSnapshotWait bounds the wait for the task list that follows a repeated initialize's success.
const claudeTasksSnapshotWait = 2 * time.Second

// syncClaudeTasks asks a running Claude process for its background tasks when it has reported none (#3495). Claude
// Code sends background_tasks_changed only when the set changes, never at start, and answers a repeated initialize
// control request with the current set right behind its success, an empty one included (its schema; 2.1.311). The
// node sends no initialize of its own, so the first one here is not a repeat: it asks twice. A CLI that predates the
// snapshot sends nothing, which leaves the set unknown.
func (p *assistantProc) syncClaudeTasks(ctx context.Context) {
	if p.stdin == nil || !p.alive() {
		return // no process to ask
	}
	for range 2 {
		p.mu.Lock()
		observed, revision := p.tasksObserved, p.tasksRevision
		p.mu.Unlock()
		if observed {
			return
		}
		if err := p.control(ctx, map[string]any{"subtype": "initialize"}); err != nil {
			return
		}
		deadline := time.Now().Add(claudeTasksSnapshotWait)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			p.mu.Lock()
			changed := p.tasksRevision != revision
			p.mu.Unlock()
			if changed {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// refreshClaudeTaskInventory forces a fresh background-task inventory from a running Claude process even when an
// earlier (possibly stale) non-empty list was observed. It is the #20009 escape for an idle resident whose task list
// lingers after its tasks finished (the clearing background_tasks_changed event was missed in a long-lived
// conversation): the initialize control makes Claude report the current set, an empty list included. A control
// failure or a CLI that cannot answer leaves the recorded list untouched, so callers conservatively keep protecting
// it. Returns the number of tasks recorded after the refresh.
func (p *assistantProc) refreshClaudeTaskInventory(ctx context.Context) int {
	if p.stdin == nil || !p.alive() {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.tasks)
	}
	for range 2 {
		p.mu.Lock()
		revision := p.tasksRevision
		p.mu.Unlock()
		// The control answer itself is enough for a CLI that pushes the inventory as a system event right after;
		// wait briefly for that event to be read and recorded.
		if err := p.control(ctx, map[string]any{"subtype": "initialize"}); err != nil {
			break
		}
		deadline := time.Now().Add(claudeTasksSnapshotWait)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			p.mu.Lock()
			changed := p.tasksRevision != revision
			p.mu.Unlock()
			if changed {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.tasks)
}

// categoriesIdleRecycleAllowed reports whether a categories-stale resident process has no turn/compaction/queued
// input running and its explicitly reported background-task inventory is now empty after a fresh sync, so replacing
// it with a process that carries the new PERSONA_CATEGORIES loses no active work (#20009). It must be called outside
// p.mu (the inventory refresh performs control RPCs and takes p.mu itself). A task list that was never explicitly
// observed (or is empty) is left to the ordinary active decision: the #13246 guard seeds task fields directly in
// tests and must not trigger a probe or recycle.
func (n *Node) categoriesIdleRecycleAllowed(ctx context.Context, p *assistantProc) bool {
	p.mu.Lock()
	idle := !p.busy && !p.compacting && !p.manual && !slices.ContainsFunc(p.written, p.holdsLocked)
	agent := p.agent
	observed := p.tasksObserved
	hasTasks := len(p.tasks) > 0
	p.mu.Unlock()
	if !idle || agent != "claude" || !hasTasks || !observed {
		return false
	}
	return p.refreshClaudeTaskInventory(ctx) == 0
}
