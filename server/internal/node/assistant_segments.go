package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

const segmentInputReceiptCap = assistant.ReceiptCap

type segmentTitleKey struct{}

// isSyntheticSegmentMsgID reports whether id was synthesized by the logical
// conversation queue (logical_calls.go) solely to track segment delivery and
// reconciliation; it must never be forwarded to runtimes or tagged onto
// transcript lines as an owner-authored client_msg_id.
func isSyntheticSegmentMsgID(id string) bool {
	return strings.HasPrefix(id, "segment-once:") || strings.HasPrefix(id, "segment-input:")
}

// recordSegmentInput records a positively accepted logical client_msg_id on
// sessionID so assistant.segment.input can reconcile a lost RPC reply without
// tagging relay or internal transcript items as owner messages.
func (n *Node) recordSegmentInput(sessionID, clientMsgID string) {
	if sessionID == "" || clientMsgID == "" {
		return
	}
	n.assistantExec().Segments().Record(sessionID, clientMsgID)
	if n.state != nil {
		n.state.update(sessionID, func(st *sessionState) bool {
			next, changed := assistant.Append(st.SegmentInputs, clientMsgID)
			if !changed {
				return false
			}
			st.SegmentInputs = next
			return true
		})
	}
}

func (n *Node) segmentInputAccepted(sessionID, clientMsgID string) bool {
	if sessionID == "" || clientMsgID == "" {
		return false
	}
	if n.assistantExec().Segments().Accepted(sessionID, clientMsgID) {
		return true
	}
	if n.state != nil {
		if st, ok := n.state.get(sessionID); ok && slices.Contains(st.SegmentInputs, clientMsgID) {
			return true
		}
	}
	return false
}

// flushSegmentInputs folds receipts accepted before state.load completed into
// loaded sessionState records so they are persisted via state.put.
func (n *Node) flushSegmentInputs() {
	if n.state == nil {
		return
	}
	pending := n.assistantExec().Segments().Snapshot()
	for sid, ids := range pending {
		n.state.update(sid, func(st *sessionState) bool {
			merged := assistant.Merge(st.SegmentInputs, ids)
			if slices.Equal(st.SegmentInputs, merged) {
				return false
			}
			st.SegmentInputs = merged
			return true
		})
	}
}

// A positive persisted receipt can reconcile a lost manager reply. Absence is
// deliberately unknown after a node restart: it never authorizes a second start.
func (n *Node) segmentReceipt(operation string) (string, bool) {
	n.state.mu.Lock()
	defer n.state.mu.Unlock()
	for id, st := range n.state.Sessions {
		if st.SegmentOperation == operation {
			return id, true
		}
	}
	return "", false
}

// segmentShellAgent resolves the engine of a non-runtime, non-managed, non-external launcher for
// assistant.segment.check. Unlike assistantAgent, unrecognized launcher names still fail closed (empty agent ->
// unknown_engine), while discovered shell/PATH Claude and Codex wrappers stay switchable when a shell probe fails or
// returns no agent.
func (n *Node) segmentShellAgent(ctx context.Context, launcher string) string {
	if _, ok := n.codexArgv(launcher); ok {
		return "codex"
	}
	if d, _ := n.launcherProbeCached(ctx, launcher); d.Agent != "" {
		return d.Agent
	}
	if !n.knownLauncher(ctx, launcher) {
		return ""
	}
	if _, ok := n.codexArgv(launcher); ok {
		return "codex"
	}
	return n.agentKindOf(launcher, "")
}

func (n *Node) assistantSegment(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var p map[string]any
	if json.Unmarshal(raw, &p) != nil {
		return nil, errors.New("invalid segment parameters")
	}
	if method == "assistant.segment.retire" {
		id, _ := p["session_id"].(string)
		return n.assistantSegmentRetire(ctx, id, segmentEpochParam(p["segment_epoch"]), segmentEpochParam(p["superseded_at_epoch"]))
	}
	if method == "assistant.segment.restore" {
		id, _ := p["session_id"].(string)
		return n.assistantSegmentRestore(ctx, id, segmentEpochParam(p["segment_epoch"]))
	}
	if method == "assistant.segment.input" {
		id, _ := p["session_id"].(string)
		client, _ := p["client_msg_id"].(string)
		if id == "" || client == "" {
			return map[string]bool{"accepted": false}, nil
		}
		accepted := n.segmentInputAccepted(id, client)
		if !accepted {
			n.echoes.mu.Lock()
			for _, r := range n.echoes.recs[id] {
				if r.ClientMsgID == client && r.Accepted {
					accepted = true
					break
				}
			}
			n.echoes.mu.Unlock()
		}
		return map[string]bool{"accepted": accepted}, nil
	}
	operation, _ := p["operation_id"].(string)
	launcher, _ := p["launcher"].(string)
	if method == "assistant.segment.check" {
		agent := ""
		runtime := n.assistantRuntime(launcher)
		if runtime == nil {
			switch {
			case launcher == "claude" || launcher == "codex":
				agent = launcher
			default:
				if provider, known := n.managedLauncher(launcher); known {
					agent = provider.AgentType()
				} else if !proto.IsExternalLauncher(launcher) {
					agent = n.segmentShellAgent(ctx, launcher)
					if agent == agyAgent {
						runtime = n.assistantRuntime(launcher)
					}
				} else {
					var err error
					agent, err = n.assistantAgent(ctx, launcher)
					if err != nil {
						return nil, err
					}
				}
			}
		}
		engine := proto.AssistantExecutionIdentity(agent, "", "", launcher)
		policy := agent == "claude" || agent == "codex"
		registered := policy
		if h := runtime; h != nil {
			registered = true
			h.mu.Lock()
			agent = h.hello.Agent
			if agent == "" {
				agent = h.hello.Runtime
			}
			for _, l := range h.hello.Launchers {
				if l.Name == launcher && l.Agent != "" {
					agent = l.Agent
					break
				}
			}
			engine = proto.AssistantExecutionIdentity(agent, proto.SourceRuntime, h.hello.Runtime, launcher)
			h.mu.Unlock()
			policy = h.supervisionPolicy()
		}
		if engine == "" || !registered {
			return nil, refusal("unknown_engine", i18n.T(i18n.From(ctx), "assistant-conversation_segments.unknown_engine"), nil)
		}
		result := map[string]any{"engine": engine, "registered": registered, "supervision_policy": policy, "prepare": true}
		if id, _ := p["resume_session"].(string); id != "" && agent == agyAgent && n.canResumeAgy(ctx, runtime, launcher, id) {
			result["resume_session"] = id
		}
		return result, nil
	}
	if operation == "" || len(operation) > 128 {
		return nil, errors.New("invalid segment operation")
	}
	if err := n.state.loaded(ctx); err != nil {
		return nil, err
	}
	if id, ok := n.segmentReceipt(operation); ok {
		return map[string]any{"session_id": id, "prepared": true}, nil
	}
	if method == "assistant.segment.receipt" {
		return map[string]any{"unknown": true}, nil
	}
	if !n.assistantExec().Segments().Start(operation) {
		return map[string]any{"unknown": true}, nil
	}
	// The preparation API accepts no input. The manager's role policy (supervision_instructions) is kept: the first
	// input after epoch activation carries the same policy, so the prepared process needs no restart, which for a
	// Codex thread with no turn yet would start another thread under a new id.
	title, _ := p["title"].(string)
	if title = strings.TrimSpace(title); title == "" {
		title = "Persona"
	}
	ctx = context.WithValue(ctx, segmentTitleKey{}, title)
	for _, key := range []string{"title", "text", "prompt", "images", "session_id", "new_session_id", "client_msg_id"} {
		delete(p, key)
	}
	delete(p, "operation_id")
	data, _ := json.Marshal(p)
	result, err := n.handleMethod(ctx, "assistant.send", data)
	if err != nil {
		return nil, err
	}
	out, _ := json.Marshal(result)
	var reply struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(out, &reply) != nil || strings.TrimSpace(reply.SessionID) == "" {
		return nil, errors.New("segment start returned no identity")
	}
	if !n.state.update(reply.SessionID, func(st *sessionState) bool {
		st.SegmentOperation = operation
		return true
	}) {
		return nil, missingSegmentGeneration(ctx)
	}
	return map[string]any{"session_id": reply.SessionID, "prepared": true}, nil
}

func missingSegmentGeneration(ctx context.Context) error {
	return refusal("missing_generation", i18n.T(i18n.From(ctx), "assistant-conversation_segments.missing_generation"), nil)
}

// segmentEpochParam reads an optional epoch parameter; anything but a positive whole number is none.
func segmentEpochParam(v any) int64 {
	switch n := v.(type) {
	case float64:
		if n > 0 && n == float64(int64(n)) {
			return int64(n)
		}
	case json.Number:
		if i, err := n.Int64(); err == nil && i > 0 {
			return i
		}
	}
	return 0
}

func (n *Node) assistantSegmentRetire(ctx context.Context, id string, epoch, superseded int64) (any, error) {
	if superseded > 0 {
		// The seal after an activation: only the fence moves, so it never waits on the session's locks.
		n.state.update(id, func(st *sessionState) bool {
			st.SegmentRetired = true
			st.MinSegmentEpoch = max(st.MinSegmentEpoch, superseded)
			return true
		})
		return map[string]bool{"ok": true}, nil
	}
	if err := n.segmentEpochRefusal(ctx, id, epoch, false); err != nil {
		return nil, err
	}
	segUnlock, ok := n.assistantExec().Segments().Retire(id)
	if !ok {
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
	}
	defer segUnlock()
	unlock, ok := n.execution().Writes().TryTake(id)
	if !ok {
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
	}
	defer unlock()
	life, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
	}
	defer life()
	if n.segmentHasInteraction(id) || !n.execution().Input().Idle(id, 0) || n.runtimes.activeCompaction(id) != nil {
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "assistant-conversation_segments.busy"), nil)
	}
	n.mu.Lock()
	process := n.processes.Session(id)
	n.mu.Unlock()
	if process != nil {
		process.refreshCodexTasksForRetire(ctx)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if h, _, _ := n.runtimes.belongs(id); h != nil {
		row, _ := h.row(id)
		if row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked || row.Starting ||
			len(row.Queued) > 0 || len(row.Background) > 0 || runtimeRowSubagentRunning(row) || n.runtimes.agyTurnActive(h, id) || n.agySwarmWorks(id) {
			return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
		}
	}
	// A card or input can arrive while the runtime is answering the background inventory probe.
	if n.segmentHasInteraction(id) || !n.execution().Input().Idle(id, 0) {
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "assistant-conversation_segments.busy"), nil)
	}
	if err := n.markAssistantSegmentRetired(ctx, id, epoch, process); err != nil {
		return nil, err
	}
	n.cancelAssistantRecovery(id)
	return map[string]bool{"ok": true}, nil
}

func (n *Node) markAssistantSegmentRetired(ctx context.Context, id string, epoch int64, process *assistantProc) error {
	n.state.persistMu.Lock()
	defer n.state.persistMu.Unlock()
	st, persist, err := n.retireIdleSegmentState(ctx, id, epoch, process)
	if persist != nil {
		persist(id, st)
	}
	return err
}

func (n *Node) retireIdleSegmentState(ctx context.Context, id string, epoch int64, process *assistantProc) (sessionState, func(string, sessionState), error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	idle := n.processes.Session(id) == process
	if idle && process != nil {
		process.mu.Lock()
		defer process.mu.Unlock()
		idle = !process.workingLocked()
		if idle && process.cx != nil && process.alive() {
			process.cx.mu.Lock()
			defer process.cx.mu.Unlock()
			idle = process.tasksEmptyLocked() && process.cx.turnID == ""
		}
	}
	if !idle {
		return sessionState{}, nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
	}
	var fenceErr error
	st, persist, _ := n.state.updateRecordLocked(id, nil, func(st *sessionState) bool {
		if err := segmentEpochRefusalState(ctx, *st, epoch, false); err != nil {
			fenceErr = err // re-checked atomically under state locks: a seal may have landed meanwhile
			return false
		}
		st.SegmentRetired = true
		st.RetiredAtEpoch = max(st.RetiredAtEpoch, epoch)
		return true
	})
	return st, persist, fenceErr
}

func (n *Node) assistantSegmentRestore(ctx context.Context, id string, epoch int64) (any, error) {
	if err := n.segmentEpochRefusal(ctx, id, epoch, true); err != nil {
		return nil, err
	}
	segUnlock, ok := n.assistantExec().Segments().Restore(id)
	if !ok {
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
	}
	defer segUnlock()
	st, exists := n.state.get(id)
	if !exists {
		return map[string]bool{"ok": true}, nil
	}
	if err := segmentEpochRefusalState(ctx, st, epoch, true); err != nil {
		return nil, err
	}
	if !st.SegmentRetired {
		return map[string]bool{"ok": true}, nil
	}
	// The segment is currently retired: guard lifting SegmentRetired with typing
	// and assistantLife so restoration cannot interleave with a close, compaction,
	// or interrupt running on the retired session.
	unlock, ok := n.execution().Writes().TryTake(id)
	if !ok {
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
	}
	defer unlock()
	life, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
	}
	defer life()
	var fenceErr error
	n.state.update(id, func(st *sessionState) bool {
		if err := segmentEpochRefusalState(ctx, *st, epoch, true); err != nil {
			fenceErr = err // re-checked atomically under state locks: a seal may have landed meanwhile
			return false
		}
		if !st.SegmentRetired {
			return false
		}
		st.SegmentRetired = false
		return true
	})
	if fenceErr != nil {
		return nil, fenceErr
	}
	return map[string]bool{"ok": true}, nil
}

// segmentEpochRefusal is the node's monotonic segment fence (#18578). A call naming an epoch below the segment's
// MinSegmentEpoch comes from a manager that lost its lease to an activation (a GC pause, a late network packet):
// it is refused with conversation_retired, nothing delivered. A restore also may not name an epoch below the one its
// retirement named. A call without an epoch (an older manager) is never refused here.
func segmentEpochRefusalState(ctx context.Context, st sessionState, epoch int64, restore bool) error {
	if epoch <= 0 {
		return nil
	}
	if assistant.Stale(epoch, st.MinSegmentEpoch, st.RetiredAtEpoch, restore) {
		return refusal("conversation_retired", i18n.T(i18n.From(ctx), "rpc-errors.conversation_retired"), nil)
	}
	return nil
}

func (n *Node) segmentEpochRefusal(ctx context.Context, id string, epoch int64, restore bool) error {
	if epoch <= 0 || id == "" {
		return nil
	}
	st, ok := n.state.get(id)
	if !ok {
		return nil
	}
	return segmentEpochRefusalState(ctx, st, epoch, restore)
}

// segmentSendRefusal applies the fence to a send that names its segment epoch.
func (n *Node) segmentSendRefusal(ctx context.Context, params json.RawMessage) error {
	var p struct {
		SessionID    string `json:"session_id"`
		SegmentEpoch any    `json:"segment_epoch"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return nil
	}
	return n.segmentEpochRefusal(ctx, p.SessionID, segmentEpochParam(p.SegmentEpoch), false)
}
