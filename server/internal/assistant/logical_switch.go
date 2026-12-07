package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const conversationSegmentsKey = "assistant.segments"

type logicalSwitchRequest struct {
	OperationID   string `json:"operation_id"`
	ExpectedEpoch int64  `json:"expected_epoch"`
	MachineID     string `json:"machine_id"`
	// Runtime, Channel, Model and Effort are the spec the target segment runs (docs/assistant/execution-spec.md
	// "Execution identity"); Launcher is the alias that runs it, filled from the spec, or, from a caller that names
	// only a launcher, the one the spec is read from (specSwitchRequest).
	Runtime            string `json:"runtime,omitempty"`
	Channel            string `json:"channel,omitempty"`
	Launcher           string `json:"launcher"`
	Model              string `json:"model,omitempty"`
	Effort             string `json:"effort,omitempty"`
	PermissionMode     string `json:"permission_mode,omitempty"`
	ConfigDir          string `json:"config_dir,omitempty"`
	AllowOfflineSource bool   `json:"allow_offline_source,omitempty"`
}
type logicalInput struct {
	Method    string               `json:"method"`
	Params    map[string]any       `json:"params"`
	Transport *devicewire.NodeCall `json:"transport,omitempty"`
	Wake      *routedWake          `json:"card_wake,omitempty"`
}

// segmentHandoff adds preparation metadata to the private first-input handoff, which is dropped on delivery.
type segmentHandoff struct {
	mainHandoff
	Clear               bool   `json:"clear,omitempty"`
	PreparedSupervision string `json:"prepared_supervision,omitempty"`
}

type segmentTarget struct {
	Registered        bool   `json:"registered"`
	Engine            string `json:"engine"`
	SupervisionPolicy bool   `json:"supervision_policy"`
	Prepare           bool   `json:"prepare"`
}

// The node resolves a registered native/runtime execution path. An empty or
// unrecognized path cannot be made valid by guessing from a launcher name.
func knownSegmentTarget(target segmentTarget) bool {
	return target.Registered && target.Prepare && proto.AssistantEngineKind(target.Engine) != ""
}
func (s *Service) logicalTarget(ctx context.Context, machine, launcher string) (segmentTarget, error) {
	var target segmentTarget
	if err := s.models().LauncherScopeErr(ctx, machine, launcher); err != nil {
		return target, err
	}
	raw, err := s.logicalPhysical(switchProtocolPhysical(ctx, 0), machine, "assistant.segment.check", map[string]any{"launcher": launcher})
	if err != nil {
		return target, err
	}
	if json.Unmarshal(raw, &target) != nil || !knownSegmentTarget(target) {
		return target, logicalRefusal(ctx, "unknown_engine")
	}
	return target, nil
}

// sessionEngineAgent is the agent a session row runs: an empty agent outside a runtime is Claude Code, as the node
// lists a native Claude Code session without one (proto.Session.Agent). A runtime's empty agent stays unknown.
func sessionEngineAgent(row proto.Session) string {
	if row.Agent == "" && row.SourceKind != proto.SourceRuntime {
		return "claude"
	}
	return row.Agent
}
func (s *Service) segmentsEnabled(ctx context.Context) bool {
	if s.store() == nil {
		return false
	}
	var v struct {
		Enabled *bool `json:"enabled"`
	}
	_, err := s.store().Setting(ctx, conversationSegmentsKey, &v)
	return err == nil && (v.Enabled == nil || *v.Enabled)
}
func (s *Service) logicalSwitchRoutes() {
	s.logicalDeliveryRoutes()
	s.directionClearRoutes()
	s.handle("GET /api/v1/assistant/segments", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, map[string]any{"enabled": s.segmentsEnabled(r.Context()), "feature": "assistant_segments", "routing": true})
	})
	s.handle("PUT /api/v1/assistant/segments", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var p struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&p); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		if s.store() == nil {
			apierr.Call(w, logicalRefusal(r.Context(), "unavailable"))
			return
		}
		if err := s.store().PutSetting(r.Context(), conversationSegmentsKey, p); err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, p)
	})
	s.handle("GET /api/v1/assistant/conversations/{id}/segments", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		ctx := r.Context()
		machine, id := r.URL.Query().Get("machine_id"), r.PathValue("id")
		if machine == "" || !s.models().KeepsPickOn(ctx, id, machine) {
			apierr.Call(w, logicalRefusal(ctx, "unavailable"))
			return
		}
		st, ok := s.store().(logicalSwitchStore)
		if !ok {
			apierr.Call(w, logicalRefusal(ctx, "unavailable"))
			return
		}
		c, err := s.physicalLogicalConversation(ctx, st, machine, id)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		epoch := int64(1)
		var operation any
		if c != nil {
			if c.Deleted || c.MachineID != machine || c.SessionID != id {
				apierr.Call(w, logicalRefusal(ctx, "private_segment"))
				return
			}
			epoch = c.Epoch
			if c.Switch != nil {
				operation = map[string]any{"operation_id": c.Switch.OperationID, "phase": c.Switch.Phase, "error": c.Switch.Error}
			}
		}
		role, err := s.logicalRoleRequired(ctx, machine, id)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		physicalMachine := machine
		if c != nil {
			if active, ok := c.Active(); ok {
				physicalMachine = active.MachineID
			}
		}
		enabled := s.segmentsEnabled(ctx)
		apierr.WriteJSON(w, map[string]any{"enabled": enabled, "epoch": epoch, "switch": operation,
			"supervision_required": role, "blocked_input": s.logicalBlockedInput(ctx, st, c),
			"direction_clear": enabled && s.directionClearEligible(ctx, id) && s.supportsDirectionClear(physicalMachine)})
	})
	s.handle("POST /api/v1/assistant/conversations/{id}/switch", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var p struct {
			logicalSwitchRequest
			SourceMachine string `json:"source_machine_id"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		p.AllowOfflineSource = false
		op, err := s.beginLogicalSwitch(r.Context(), p.SourceMachine, r.PathValue("id"), p.logicalSwitchRequest)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, op)
	})
	s.handle("GET /api/v1/assistant/conversations/{id}/switch/{operation}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		st, ok := s.store().(logicalSwitchStore)
		if !ok {
			apierr.Call(w, logicalRefusal(r.Context(), "unavailable"))
			return
		}
		op, err := st.ConversationSwitch(r.Context(), r.URL.Query().Get("machine_id"), r.PathValue("id"), r.PathValue("operation"))
		if err != nil {
			apierr.Call(w, err)
			return
		}
		if op == nil {
			http.NotFound(w, r)
			return
		}
		c, err := st.LogicalConversation(r.Context(), r.URL.Query().Get("machine_id"), r.PathValue("id"))
		if err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"operation_id": op.OperationID, "phase": op.Phase, "expected_epoch": op.ExpectedEpoch, "error": op.Error, "blocked_input": s.logicalBlockedInput(r.Context(), st, c)})
	})
}

func (s *Service) logicalRoleRequired(ctx context.Context, machine, id string) (bool, error) {
	policy, err := s.supervisionInstructions(ctx, machine, id)
	if err != nil {
		return false, err
	}
	cfg := s.settings(ctx)
	return policy != "" || slices.Contains(cfg.Leaders, id) || id == cfg.BackgroundSupervisor || id == cfg.Main && cfg.MainSupervisesOwnTasks != nil && *cfg.MainSupervisesOwnTasks, nil
}

func (s *Service) conversationSwitchBusy(machine, id string, row proto.Session) bool {
	if row.Starting || row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked || row.PendingInteractions > 0 ||
		backgroundRunning(row) || len(row.Queued) > 0 || (row.Compaction != nil && row.Compaction.State == proto.CompactionRunning) {
		return true
	}
	for _, ix := range s.pendingInteractions() {
		if ix.SessionID == id && ix.MachineID == machine {
			return true
		}
	}
	return false
}

func (s *Service) beginLogicalSwitch(ctx context.Context, machine, id string, p logicalSwitchRequest) (any, error) {
	st, ok := s.store().(logicalSwitchStore)
	if !ok {
		return nil, logicalRefusal(ctx, "unavailable")
	}
	if !s.segmentsEnabled(ctx) {
		return nil, logicalRefusal(ctx, "disabled")
	}
	p, err := s.specSwitchRequest(ctx, p)
	if err != nil {
		return nil, err
	}
	if machine == "" || id == "" || p.MachineID == "" || p.Launcher == "" || p.OperationID == "" || len(p.OperationID) > 128 || p.ExpectedEpoch < 1 {
		return nil, logicalRefusal(ctx, "unavailable")
	}
	request, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	// Replay is checked before current status: accepted operations remain idempotent.
	old, err := st.ConversationSwitch(ctx, machine, id, p.OperationID)
	if err != nil {
		return nil, err
	}
	if old != nil {
		// A retried request from an older client has no config_dir. The
		// manager-resolved profile lives in the durable request, so use it
		// for the idempotency comparison rather than treating the retry as a
		// different operation.
		var oldRequest logicalSwitchRequest
		if json.Unmarshal(old.Request, &oldRequest) == nil && p.ConfigDir == "" {
			p.ConfigDir = oldRequest.ConfigDir
			request, err = json.Marshal(p)
			if err != nil {
				return nil, err
			}
		}
		if string(old.Request) != string(request) {
			return nil, db.ErrConversationEpoch
		}
		return map[string]any{"operation_id": old.OperationID, "phase": old.Phase}, nil
	}
	c, err := s.physicalLogicalConversation(ctx, st, machine, id)
	if err != nil {
		return nil, err
	}
	row, known := s.session(ctx, machine, id)
	offlineSource := p.AllowOfflineSource && s.machinePhysicallyOffline(ctx, machine)
	if !known {
		if !offlineSource || !s.isFailoverEligibleOffline(ctx, machine, id) {
			return nil, logicalRefusal(ctx, "unavailable")
		}
	} else {
		if !row.Assistant || row.PaneID != "" {
			return nil, logicalRefusal(ctx, "unavailable")
		}
		if !offlineSource && s.conversationSwitchBusy(machine, id, row) {
			return nil, logicalRefusal(ctx, "busy")
		}
	}
	target, err := s.logicalTarget(ctx, p.MachineID, p.Launcher)
	if err != nil {
		return nil, err
	}
	if health, bad := s.models().LauncherUnusable(ctx, p.MachineID, p.Launcher); bad {
		return nil, s.logicalUnhealthyTargetRefusal(ctx, p.MachineID, p.Launcher, health)
	}
	p.ConfigDir, err = s.conversationSwitchConfigDir(ctx, target.Engine, p.ConfigDir)
	if err != nil {
		return nil, err
	}
	request, err = json.Marshal(p)
	if err != nil {
		return nil, err
	}
	role, err := s.logicalRoleRequired(ctx, machine, id)
	if err != nil {
		return nil, err
	}
	if role && !target.SupervisionPolicy {
		return nil, s.supervisionRuntimeRefusal(ctx, p.MachineID)
	}
	if c == nil {
		if p.ExpectedEpoch != 1 {
			return nil, logicalRefusal(ctx, "unknown_engine")
		}
		c, err = s.adoptLogicalSwitchSource(ctx, st, machine, id, row, known, offlineSource)
		if err != nil {
			return nil, err
		}
	}
	if c == nil || c.Deleted || c.MachineID != machine || c.SessionID != id {
		return nil, logicalRefusal(ctx, "private_segment")
	}
	a, ok := c.Active()
	if !ok {
		return nil, logicalRefusal(ctx, "unavailable")
	}
	if err = st.BeginConversationSwitch(ctx, machine, id, db.ConversationSwitch{OperationID: p.OperationID, ExpectedEpoch: p.ExpectedEpoch, SourceSegment: a.ID, Request: request}); err != nil {
		if errors.Is(err, db.ErrConversationSwitchBusy) {
			return nil, logicalRefusal(ctx, "busy")
		}
		return nil, err
	}
	s.logicalChanged()
	s.historyWake()
	return map[string]any{"operation_id": p.OperationID, "phase": "preparing", "epoch": c.Epoch}, nil
}

func (s *Service) adoptLogicalSwitchSource(ctx context.Context, st logicalSwitchStore, machine, id string, row proto.Session, known, offlineSource bool) (*db.LogicalConversation, error) {
	var err error
	var historyGen string
	var sourceEngine string
	if known && models.AssistantKind(sessionEngineAgent(row)) != "" {
		sourceEngine = proto.AssistantExecutionIdentity(sessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher)
	}
	if !offlineSource {
		if models.AssistantKind(sessionEngineAgent(row)) == "" {
			return nil, logicalRefusal(ctx, "unknown_engine")
		}
		var page historyPage
		if err = s.physicalHistoryCall(ctx, machine, DeviceSessionItems, map[string]any{"session_id": id, "limit": 1, "lazy_images": true}, &page); err != nil {
			return nil, err
		}
		historyGen = page.History
	} else {
		// Source machine is offline: read persisted ConversationHistory from Postgres.
		var page historyPage
		if err = s.physicalHistoryCall(ctx, machine, DeviceSessionItems, map[string]any{"session_id": id, "limit": 1, "lazy_images": true}, &page); err == nil && page.History != "" {
			historyGen = page.History
		} else if hs, ok := s.store().(conversationHistoryStore); ok {
			if h, herr := hs.ConversationHistory(ctx, machine, id); herr == nil && h != nil && h.History != "" {
				historyGen = h.History
			}
		}
		if sourceEngine == "" {
			cfg := s.settings(ctx)
			agent := s.models().LauncherAgent(ctx, machine, cfg.Launcher)
			if models.AssistantKind(agent) == "" {
				agent = "claude"
			}
			sourceEngine = proto.AssistantExecutionIdentity(agent, "", "", cfg.Launcher)
		}
	}
	if historyGen == "" {
		return nil, logicalRefusal(ctx, "missing_generation")
	}
	if sourceEngine == "" {
		return nil, logicalRefusal(ctx, "unknown_engine")
	}
	if known && !row.LogicalPlaceholder && s.isAssistantRow(row) {
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: runSpace(row)}})
	}
	if err := st.AdoptConversationAliases(ctx, machine, id, randomHex(16), sourceEngine, historyGen, s.physicalAliases(machine)); err != nil {
		return nil, err
	}
	return st.LogicalConversation(ctx, machine, id)
}

// Keep room in the eight-connection pool for foreground traffic and node callbacks.
const logicalSweepAdvanceLimit = 4

// The loop is independent of the switch-enable setting: disabling new switches
// must not strand existing routing, queued messages or deferred closures.
func (s *Service) logicalSweep(ctx context.Context) {
	ctx = db.Background(ctx) // the manager's own work: the background pool (#18578)
	st, ok := s.store().(logicalSwitchStore)
	if !ok {
		return
	}
	rows, err := st.LogicalConversations(ctx)
	if err != nil {
		return
	}
	candidates, err := st.ConversationPreparedCandidates(ctx)
	if err != nil {
		return
	}
	for _, candidate := range candidates {
		c, err := st.LogicalConversation(ctx, candidate.LogicalMachine, candidate.LogicalSession)
		if err != nil {
			continue
		}
		adopted := false
		if c != nil {
			for _, seg := range c.Segments {
				if seg.MachineID == candidate.MachineID && seg.SessionID == candidate.SessionID {
					adopted = true
					break
				}
			}
		}
		if adopted {
			_ = st.ConversationPreparedCandidateDone(ctx, candidate.MachineID, candidate.SessionID)
			continue
		}
		if c != nil && c.Switch != nil && c.Switch.OperationID == candidate.OperationID {
			continue
		}
		closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err = s.logicalPhysical(switchProtocolPhysical(closeCtx, 0), candidate.MachineID, "session.close", map[string]any{"session_id": candidate.SessionID})
		cancel()
		if err == nil {
			_ = st.ConversationPreparedCandidateDone(ctx, candidate.MachineID, candidate.SessionID)
		}
	}
	// One read says which conversations have undelivered input, not an EXISTS for each of them (#22290). When it fails
	// none is advanced this sweep, as when every one of those reads failed.
	var pending map[[2]string]bool
	if len(rows) > 0 {
		if pending, err = st.ConversationsWithPendingInput(ctx); err != nil {
			rows = nil
		}
	}
	s.logical.mu.Lock()
	after := s.logical.sweepAfter
	s.logical.mu.Unlock()
	// Resume after the last admitted conversation so repeatedly failing switches
	// in the first rows cannot keep later conversations from getting a turn.
	start := slices.IndexFunc(rows, func(c db.LogicalConversation) bool {
		return c.MachineID == after[0] && c.SessionID == after[1]
	}) + 1
	for i := range rows {
		c := rows[(start+i)%len(rows)]
		closing := false
		for _, seg := range c.Segments {
			closing = closing || seg.ClosePending
		}
		if c.Switch == nil && !pending[[2]string{c.MachineID, c.SessionID}] && !closing {
			continue
		}
		key := [2]string{c.MachineID, c.SessionID}
		s.logical.mu.Lock()
		if len(s.logical.running) >= logicalSweepAdvanceLimit {
			s.logical.mu.Unlock()
			break
		}
		if s.logical.running == nil {
			s.logical.running = map[[2]string]bool{}
		}
		busy := s.logical.running[key]
		if !busy {
			s.logical.running[key] = true
			s.logical.sweepAfter = key
		}
		s.logical.mu.Unlock()
		if busy {
			continue
		}
		go func(c db.LogicalConversation) {
			defer func() { s.logical.mu.Lock(); delete(s.logical.running, key); s.logical.mu.Unlock() }()
			run, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			if clearIntent(c.Switch) == nil && s.expireLogicalSwitch(run, st, &c, time.Now()) {
				return
			}
			if err := s.advanceLogicalConversation(run, st, &c); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, db.ErrConversationEpoch) {
				s.logf("assistant: segment operation awaits reconciliation: %v", err)
				if op := c.Switch; op != nil {
					_ = st.NoteConversationSwitchError(ctx, c.MachineID, c.SessionID, op.OperationID, logicalSwitchErrorText(err))
				}
			}
		}(c)
	}
	closures, err := st.ConversationClosures(ctx)
	if err != nil {
		return
	}
	for _, key := range closures {
		closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err = s.logicalPhysical(switchProtocolPhysical(closeCtx, 0), key[0], "session.close", map[string]any{"session_id": key[1]})
		cancel()
		if err == nil {
			_ = st.ConversationClosureDone(ctx, key[0], key[1])
		}
	}
}

// logicalSwitchPrepareLimit bounds a switch that has not activated its target yet: past it, counted from the
// switch's start (conversation_switches.created_at, so kept across retries and restarts), the switch is rejected,
// its conversation goes back to its source and takes messages again (#15317), and the main conversation is told
// (logicalSwitchExpiredNotice). A healthy preparation takes seconds and its summary is bounded by
// logicalSummaryTimeout; thirty minutes, the earlier limit, let a stuck switch keep a conversation unreachable with
// nobody told. A variable so tests can shorten it.
var logicalSwitchPrepareLimit = 5 * time.Minute

// logicalSwitchErrorLimit caps the error kept on a switch, which a batch item may show as its reason.
const logicalSwitchErrorLimit = 512

func logicalSwitchErrorText(err error) string {
	text := err.Error()
	if len(text) > logicalSwitchErrorLimit {
		text = strings.ToValidUTF8(text[:logicalSwitchErrorLimit], "")
	}
	return text
}

// logicalSwitchExpiredReason says what a switch that ran out of time was still waiting for, with its latest error.
func logicalSwitchExpiredReason(op *db.ConversationSwitch) string {
	limit := logicalSwitchPrepareLimit.Round(time.Second).String()
	var reason string
	switch op.Phase {
	case "in_doubt":
		reason = "the new conversation's preparation could not be confirmed within " + limit
	case "prepared":
		reason = "the prepared conversation could not take over within " + limit
	default:
		reason = "the new conversation was not ready within " + limit
	}
	if op.Error != "" {
		reason += "; last error: " + op.Error
	}
	return reason + "; the conversation kept its original settings"
}

// logicalSourceMayBeRetired: c's active segment may carry the node's retirement mark, which a send must lift first.
// An activation retires its source before switching, so any switched conversation may; so may one whose prepared
// switch was cancelled after that retirement (its abandoned target is a second segment at the first epoch).
func logicalSourceMayBeRetired(c *db.LogicalConversation) bool {
	return c.Epoch > 1 || len(c.Segments) > 1
}

// expireLogicalSwitch rejects c's switch when it is still before activation (preparing, prepared, or an unconfirmed
// preparation) past logicalSwitchPrepareLimit, so the switch ends with a reason instead of retrying for good and
// a batch item waiting on it ends refused. An activated switch, its first-turn delivery and an ambiguous input
// delivery are never timed out. It reports whether it handled this pass: a cancel that could not take the lock is
// retried on the next sweep rather than racing a new attempt.
func (s *Service) expireLogicalSwitch(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation, now time.Time) bool {
	op := c.Switch
	if op == nil || op.ExpectedEpoch != c.Epoch || op.CreatedAt.IsZero() || now.Sub(op.CreatedAt) < logicalSwitchPrepareLimit {
		return false
	}
	if op.Phase != "preparing" && op.Phase != "prepared" && op.Phase != "in_doubt" {
		return false
	}
	reason := logicalSwitchExpiredReason(op)
	cancelled, err := st.CancelConversationSwitch(ctx, c.MachineID, c.SessionID, op.OperationID, op.ExpectedEpoch, reason)
	if err != nil {
		s.logf("assistant: switch %s past its limit: cancel: %v", op.OperationID, err)
		return true
	}
	if !cancelled {
		return true
	}
	s.logf("assistant: switch %s of %s/%s ended: %s", op.OperationID, c.MachineID, short(c.SessionID), reason)
	s.afterLogicalSwitchCancel(ctx, st, c.MachineID, c.SessionID)
	if clearIntent(op) != nil {
		s.resumeDirectionClearDeliveries(c.MachineID, c.SessionID)
	} else {
		s.logicalSwitchExpiredNotice(ctx, c, op)
	}
	s.logicalChanged()
	s.publishSoon()
	s.historyWake() // messages queued during the switch go to the source now
	return true
}

func (s *Service) logicalSwitchNoticeContext(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch) (title, target, source string, targets []string) {
	var p logicalSwitchRequest
	if clear := clearIntent(op); clear != nil {
		p = clear.Target
	} else {
		_ = json.Unmarshal(op.Request, &p)
	}
	l := s.lang(ctx)
	if row, ok := s.session(ctx, c.MachineID, c.SessionID); ok {
		title = strings.TrimSpace(row.Title)
	}
	if title == "" {
		title = i18n.T(l, "assistant-conversation_segments.switch_expired_untitled")
	}
	for _, seg := range c.Segments {
		if seg.ID == op.SourceSegment {
			source = seg.Launcher
			break
		}
	}
	if source == "" {
		if a, ok := c.Active(); ok {
			source = a.Launcher
		}
	}
	if main := s.settings(ctx).Main; main != "" {
		targets = append(targets, main)
	}
	if !slices.Contains(targets, c.SessionID) {
		targets = append(targets, c.SessionID)
	}
	return title, cmp.Or(p.Launcher, "?"), cmp.Or(source, "?"), targets
}

// logicalSwitchExpiredNotice tells the owner that c's switch ran out of time and was rolled back: in the main
// conversation, so a conversation that could not take messages is never left unnoticed, and in c itself when that
// is another conversation. Each notice is written once per operation, however often the sweep comes back.
func (s *Service) logicalSwitchExpiredNotice(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch) {
	l := s.lang(ctx)
	title, target, source, targets := s.logicalSwitchNoticeContext(ctx, c, op)
	text := i18n.T(l, "assistant-conversation_segments.switch_expired_notice", i18n.Args{
		"title": title, "target": target, "source": source, "limit": logicalSwitchPrepareLimit.Round(time.Second).String()})
	for _, conversation := range targets {
		id := "switch-expired-" + op.OperationID + "-" + conversation
		if _, err := s.appendFeedOnce(ctx, id, conversation, feedNotice, "", noticeBody{Text: text}); err != nil {
			s.logf("assistant: switch %s past its limit: notice in %s: %v", op.OperationID, short(conversation), err)
		}
	}
}

// logicalSwitchRejectedNotice tells the owner that c's switch was deterministically rejected (for example,
// preparation refused/unavailable or first-turn delivery refused) and stayed on its source launcher: in the main
// conversation and in c itself when that is another conversation. Each notice is written once per operation.
func (s *Service) logicalSwitchRejectedNotice(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch, reason string) {
	if c == nil || op == nil || clearIntent(op) != nil {
		return
	}
	l := s.lang(ctx)
	title, target, source, targets := s.logicalSwitchNoticeContext(ctx, c, op)
	reason = strings.TrimSpace(cmp.Or(reason, op.Error))
	if len(reason) > logicalSwitchErrorLimit {
		reason = strings.ToValidUTF8(reason[:logicalSwitchErrorLimit], "")
	}
	var text string
	if reason != "" {
		text = i18n.T(l, "assistant-conversation_segments.switch_rejected_notice", i18n.Args{
			"title": title, "target": target, "source": source, "reason": reason})
	} else {
		text = i18n.T(l, "assistant-conversation_segments.switch_rejected_notice_no_reason", i18n.Args{
			"title": title, "target": target, "source": source})
	}
	for _, conversation := range targets {
		id := "switch-rejected-" + op.OperationID + "-" + conversation
		if _, err := s.appendFeedOnce(ctx, id, conversation, feedNotice, "", noticeBody{Text: text}); err != nil {
			s.logf("assistant: switch %s rejected: notice in %s: %v", op.OperationID, short(conversation), err)
		}
	}
}

func (s *Service) rejectLogicalSwitchPreparation(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation, op *db.ConversationSwitch, clear *directionClearIntent, storedReason string, cause error) error {
	if err := st.ResolveConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID, "rejected", storedReason); err != nil {
		return err
	}
	if clear != nil {
		s.resumeDirectionClearDeliveries(c.MachineID, c.SessionID)
	} else {
		detail := storedReason
		if cause != nil {
			if text := strings.TrimSpace(logicalSwitchErrorText(cause)); text != "" && text != storedReason {
				detail = storedReason + ": " + text
			}
		}
		s.logicalSwitchRejectedNotice(ctx, c, op, detail)
	}
	s.logicalChanged()
	s.publishSoon()
	s.historyWake()
	return nil
}

// afterLogicalSwitchCancel rebinds a conversation whose switch was cancelled before activation: it stops following
// an abandoned target and lifts a retirement its source may already carry.
func (s *Service) afterLogicalSwitchCancel(ctx context.Context, st logicalSwitchStore, machine, id string) {
	if next, err := st.LogicalConversation(ctx, machine, id); err == nil && next != nil {
		rebind, cancel := context.WithTimeout(ctx, 5*time.Second)
		s.restoreLogicalSource(rebind, next, 3)
		s.logicalRebind(rebind, next)
		cancel()
	}
	s.logicalChanged()
	s.historyWake()
}

// restoreAfterCancelledRetire runs where a prepared switch's own retire of its source has returned but the switch
// did not activate. If the switch was cancelled meanwhile (its source still active), it lifts the retirement again:
// the cancel's own restore can run before that retire lands on the node, or meet the node busy with it, and nothing
// else lifts the mark at the first epoch until the next send.
func (s *Service) restoreAfterCancelledRetire(ctx context.Context, st logicalSwitchStore, machine, id, operation string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	op, err := st.ConversationSwitch(ctx, machine, id, operation)
	if err != nil || op == nil || op.Phase != "rejected" {
		return
	}
	c, err := st.LogicalConversation(ctx, machine, id)
	if err != nil || c == nil {
		return
	}
	if a, ok := c.Active(); !ok || a.ID != op.SourceSegment {
		return
	}
	s.restoreLogicalSource(ctx, c, 5)
	s.logicalRebind(ctx, c)
}

// restoreLogicalSource lifts the node's retirement mark from c's active segment, trying up to attempts times: the
// node refuses it while another call on that conversation holds its lock.
func (s *Service) restoreLogicalSource(ctx context.Context, c *db.LogicalConversation, attempts int) {
	a, ok := c.Active()
	if !ok || !logicalSourceMayBeRetired(c) {
		return
	}
	var err error
	for try := range attempts {
		if try > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
		if _, err = s.logicalPhysical(switchProtocolPhysical(ctx, c.Epoch), a.MachineID, "assistant.segment.restore", map[string]any{"session_id": a.SessionID}); err == nil {
			return
		}
	}
	s.logf("assistant: %s/%s keeps its retirement until its next send: %v", c.MachineID, short(c.SessionID), err)
}

// sealLogicalSource tells the node of a segment an activation retired that the conversation moved on to epoch: from
// then on it refuses a restore or a send from an earlier epoch (its MinSegmentEpoch), such as one a manager paused
// past its lease's TTL sends late. Best effort: a node from before treats it as the retire it already applied, and
// an unreachable node keeps the retirement mark, which refuses sends anyway.
func (s *Service) sealLogicalSource(ctx context.Context, source conversationlog.Segment, epoch int64) {
	sealCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, _ = s.logicalPhysical(switchProtocolPhysical(sealCtx, epoch), source.MachineID, "assistant.segment.retire", map[string]any{"session_id": source.SessionID, "superseded_at_epoch": epoch})
}

func (s *Service) advanceLogicalConversation(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation) error {
	if clearIntent(c.Switch) != nil {
		return s.advanceDirectionClear(ctx, st, c, c.Switch.OperationID)
	}
	return s.advanceLogicalSwitch(ctx, st, c, nil)
}

func (s *Service) advanceLogicalSwitch(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation, clear *directionClearIntent) error {
	unresolved, unresolvedErr := st.ConversationUnresolvedInput(ctx, c.MachineID, c.SessionID)
	if unresolvedErr != nil {
		return unresolvedErr
	}
	// A pre-upgrade switch may already be preparing with a source delivery in
	// doubt. Coordinate that input before preparation/activation can block drain.
	if unresolved != nil {
		if active, ok := c.Active(); ok {
			return s.reconcileLogicalInput(ctx, st, c, active, *unresolved)
		}
		return nil
	}
	for _, seg := range c.Segments {
		if seg.ClosePending {
			closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, err := s.logicalPhysical(switchProtocolPhysical(closeCtx, 0), seg.MachineID, "session.close", map[string]any{"session_id": seg.SessionID})
			cancel()
			if err == nil {
				_ = st.ConversationSegmentClosed(ctx, seg.ID)
			}
		}
	}
	op := c.Switch
	if op != nil && (op.Phase == "preparing" || op.Phase == "in_doubt" && c.Epoch == op.ExpectedEpoch) {
		var p logicalSwitchRequest
		if clear != nil {
			p = clear.Target
		} else if err := json.Unmarshal(op.Request, &p); err != nil {
			return err
		}
		if p.PermissionMode == "" {
			source, _ := s.session(ctx, c.MachineID, c.SessionID)
			p.PermissionMode = source.PermissionMode
			if p.PermissionMode == "" {
				p.PermissionMode = "default"
			}
		}
		handoff, claimed, err := st.ConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID)
		if err != nil {
			return err
		}
		if clear != nil && len(handoff) == 0 {
			if err := s.prepareDirectionClear(ctx, st, c, clear); err != nil {
				return err
			}
			current, err := st.ConversationSwitch(ctx, c.MachineID, c.SessionID, op.OperationID)
			if err != nil || current == nil || current.Phase == "rejected" {
				return err
			}
		} else if len(handoff) == 0 {
			if source, ok := c.Active(); ok && s.isZeroTurnPreparedSegment(ctx, c, source) {
				prev, err := st.ConversationPendingHandoff(ctx, c.MachineID, c.SessionID, source.ID)
				if err != nil && c.ClearFloorSeq != nil {
					return err
				}
				if len(prev) > 0 {
					handoff = prev
				}
			}
			if len(handoff) == 0 {
				h, err := s.logicalSwitchHandoff(ctx, st, c)
				if err != nil {
					return err
				}
				h.OpenTodos = s.handoffOpenTodos(ctx, c.SessionID)
				handoff, err = json.Marshal(boundLogicalHandoff(h))
				if err != nil {
					return err
				}
			}
			if err = st.PutConversationHandoff(ctx, c.MachineID, c.SessionID, op.OperationID, handoff); err != nil {
				return err
			}
			if source, fallback := handoffSummaryMeta(handoff); source != "" || fallback != "" {
				s.recordConversationSwitchSummary(ctx, c.MachineID, c.SessionID, op.OperationID, source, fallback)
			}
		}
		method := "assistant.segment.receipt"
		var policy string
		var wireRole assistantwire.SupervisionRole
		if !claimed {
			var policyErr error
			policy, wireRole, policyErr = s.supervisionInstructionsWithRole(ctx, c.MachineID, c.SessionID)
			var preparedPolicy string
			if s.isLeader(ctx, c.SessionID) {
				preparedPolicy = policy
			}
			var won bool
			won, err = st.ClaimConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID, preparedPolicy)
			if err != nil {
				return err
			}
			if won {
				if policyErr != nil {
					_ = s.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, "preparation unavailable", policyErr)
					return policyErr
				}
				method = "assistant.segment.prepare"
			}
		}
		params := map[string]any{"operation_id": logicalNodeOperation(c, op.OperationID), "launcher": p.Launcher, "model": p.Model, "effort": p.Effort, "permission_mode": p.PermissionMode, "is_main": c.SessionID == s.settings(ctx).Main}
		s.withSwitchExec(ctx, params, p)
		if err := s.fingerprintSegmentTurn(ctx, params); err != nil {
			s.logf("[%s] %s: prepared segment's model: %v", c.MachineID, short(c.SessionID), err)
		}
		if method == "assistant.segment.prepare" {
			row, _ := s.session(ctx, c.MachineID, c.SessionID)
			params["title"] = row.Title
			if clear != nil {
				putMainCompactWindow(s.settings(ctx), params, true)
				if s.claudeInteractive(ctx) {
					params["claude_interactive"] = true
				}
			}
			if p.ConfigDir != "" {
				params["config_dir"] = p.ConfigDir
			}
			cwd, err := s.prepareSpace(ctx, p.MachineID, row.Space)
			if err != nil {
				_ = s.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, "preparation unavailable", err)
				return err
			}
			params["cwd"] = cwd
			// A policy change on the first send would recycle a prepared Codex thread before it has a resumable turn.
			if policy != "" {
				params["supervision_instructions"] = policy
			}
			if wireRole != assistantwire.SupervisionRoleNone {
				params["supervision_role"] = string(wireRole)
			}
		}
		// The durable claim allows one start. A saved positive receipt survives
		// manager and node restarts. The node prepares an empty, private session
		// and may call back into the hub, so release the DB connection before the RPC.
		targetSession, err := st.ConversationPreparedSession(ctx, c.MachineID, c.SessionID, op.OperationID, p.MachineID, c.Epoch)
		if err != nil {
			return err
		}
		if targetSession == "" {
			raw, err := s.logicalPhysical(switchProtocolPhysical(ctx, c.Epoch), p.MachineID, method, params)
			if err != nil {
				// A failed receipt lookup leaves the earlier prepare unconfirmed. Only
				// a definite failure of the initial prepare can reject it here.
				if method == "assistant.segment.prepare" && logicalNotTaken(err) {
					return s.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, "preparation refused", err)
				}
				_ = st.ResolveConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID, "in_doubt", "preparation receipt pending")
				return err
			}
			var reply struct {
				SessionID string `json:"session_id"`
				Prepared  bool   `json:"prepared"`
			}
			if json.Unmarshal(raw, &reply) != nil || !reply.Prepared || reply.SessionID == "" {
				return nil
			}
			targetSession = reply.SessionID
			// Keep the positive receipt even if cancellation or deletion won during the
			// RPC. Mapping checks authority again, and the sweep closes an orphan.
			save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err = st.RecordConversationPreparedCandidate(save, db.ConversationPreparedCandidate{
				MachineID: p.MachineID, SessionID: targetSession,
				LogicalMachine: c.MachineID, LogicalSession: c.SessionID, OperationID: op.OperationID,
			})
			cancel()
			if err != nil {
				return err
			}
		}
		source, ok := c.Active()
		if !ok {
			return logicalRefusal(ctx, "unavailable")
		}
		target, err := s.logicalTarget(ctx, p.MachineID, p.Launcher)
		if err != nil {
			return err
		}
		// Record a provisional bound for preparation. A clear measures the final end after retirement.
		tailSeq, err := s.logicalSwitchTail(ctx, c, source, p.AllowOfflineSource)
		if err != nil {
			return err
		}
		var prepared conversationlog.Segment
		prepared.ID = randomHex(16)
		prepared.MachineID = p.MachineID
		prepared.SessionID = targetSession
		prepared.Engine = target.Engine
		prepared.Launcher = p.Launcher
		prepared.Model = p.Model
		prepared.Effort = p.Effort
		prepared.PermissionMode = p.PermissionMode
		if err = st.PrepareConversationSegment(ctx, c.MachineID, c.SessionID, op.OperationID, prepared, db.SegmentRoute{Runtime: p.Runtime, Channel: p.Channel}, tailSeq); err != nil {
			return err
		}
		c, err = st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil || c == nil {
			return err
		}
		op = c.Switch
	}
	if op != nil && op.Phase == "prepared" {
		// Card creation/approval is fenced by this durable unfinished operation.
		for _, ix := range s.pendingInteractions() {
			if ix.MachineID == c.MachineID && ix.SessionID == c.SessionID {
				if clear != nil {
					return s.rejectDirectionClear(ctx, st, c, clearInteractionPending)
				}
				return logicalRefusal(ctx, "busy")
			}
		}
		if source, ok := c.Active(); ok {
			_, err := s.logicalPhysical(switchProtocolPhysical(ctx, c.Epoch), source.MachineID, "assistant.segment.retire", map[string]any{"session_id": source.SessionID, "operation_id": op.OperationID})
			if err != nil && (clear != nil || !errors.Is(err, apierr.ErrOffline) && !errors.Is(busError(err), apierr.ErrOffline) && !errors.Is(busError(err), rpc.ErrClosed)) {
				if clear != nil && logicalNotTaken(err) {
					code := assistantwire.CodeConversationBusy
					if s.clearHasInteraction(c.MachineID, c.SessionID, source.MachineID, source.SessionID) {
						code = clearInteractionPending
					}
					return s.rejectDirectionClear(ctx, st, c, code)
				}
				// The retire may still have landed on the node.
				s.restoreAfterCancelledRetire(ctx, st, c.MachineID, c.SessionID, op.OperationID)
				return err
			}
		}
		var activationErr error
		if clear == nil {
			activationErr = st.ActivateConversationSegment(ctx, c.MachineID, c.SessionID, op.OperationID, c.Epoch)
		} else {
			activationErr = s.activateDirectionClear(ctx, st, c)
		}
		if activationErr != nil {
			if errors.Is(activationErr, db.ErrConversationEpoch) {
				s.restoreAfterCancelledRetire(ctx, st, c.MachineID, c.SessionID, op.OperationID)
			}
			return activationErr
		}
		retiredEpoch := c.Epoch
		source, hadSource := c.Active()
		var err error
		c, err = st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil {
			return err
		}
		if hadSource && c != nil {
			s.sealLogicalSource(ctx, source, retiredEpoch+1)
		}
		s.logicalRebind(ctx, c)
		if clear != nil && c != nil {
			defer s.resumeDirectionClearDeliveries(c.MachineID, c.SessionID)
		}
		if c != nil && s.supervises(ctx, c.SessionID) {
			s.syncAgyIdleCompactionToNodes(ctx)
		}
	}
	if c == nil {
		return nil
	}
	if c.Switch == nil {
		if active, ok := c.Active(); ok && s.isVanishedZeroTurnSegment(ctx, c, active) {
			if pending, err := st.ConversationInputPending(ctx, c.MachineID, c.SessionID); err == nil && pending {
				if _, err := s.beginZeroTurnRecoverySwitch(ctx, st, c, active); err != nil {
					return err
				}
				s.historyWake()
				return nil
			}
		}
	}
	return s.drainLogicalInput(ctx, st, c)
}

// logicalSwitchTail asks for a proven physical end. A reserved empty session can lack a transcript.
func (s *Service) logicalSwitchTail(ctx context.Context, c *db.LogicalConversation, source conversationlog.Segment, allowOffline bool) (int, error) {
	var tail historyPage
	var tailSeq int
	err := s.physicalHistoryCall(ctx, source.MachineID, DeviceSessionItems, map[string]any{"session_id": source.SessionID, "limit": 1, "lazy_images": true}, &tail)
	if err == nil && tail.ToSeq != nil && !tail.MoreAfter {
		tailSeq = *tail.ToSeq
	} else if s.isZeroTurnEmptyTail(ctx, c, source, tail, err, allowOffline) {
		tailSeq = 0
	} else if allowOffline && (errors.Is(busError(err), apierr.ErrOffline) || errors.Is(busError(err), rpc.ErrClosed) || s.machinePhysicallyOffline(ctx, source.MachineID)) {
		seq, okTail := s.offlineHistoryTailSeq(ctx, source.MachineID, source.SessionID)
		if !okTail {
			if err != nil {
				return 0, err
			}
			return 0, logicalRefusal(ctx, "missing_generation")
		}
		tailSeq = seq
	} else {
		if err != nil {
			return 0, err
		}
		return 0, logicalRefusal(ctx, "missing_generation")
	}
	return tailSeq, nil
}

func (s *Service) isZeroTurnEmptyTail(ctx context.Context, c *db.LogicalConversation, source conversationlog.Segment, tail historyPage, err error, allowOfflineSource bool) bool {
	emptyPage := err == nil && (tail.ToSeq == nil || *tail.ToSeq == 0) && len(tail.Items) == 0
	missingTranscript := err != nil && isMissingTranscriptErr(err)
	offlineAllowed := allowOfflineSource && err != nil && (errors.Is(busError(err), apierr.ErrOffline) || errors.Is(busError(err), rpc.ErrClosed) || s.machinePhysicallyOffline(ctx, source.MachineID))
	return (emptyPage || missingTranscript || offlineAllowed) && s.isZeroTurnPreparedSegment(ctx, c, source)
}

// conversationSwitchConfigDir preserves an explicit per-switch profile. When none is
// requested, it returns the assistant profile only for the native Claude Code launcher.
// Runtime/external Claude adapters reject config_dir; sending one there would turn a valid
// switch into a prepare failure.
func (s *Service) conversationSwitchConfigDir(ctx context.Context, engine, requested string) (string, error) {
	if engine != "claude" {
		return "", nil
	}
	if requested != "" {
		return requested, nil
	}
	binding, err := s.models().ResolveModel(ctx, "assistant")
	if err != nil {
		return "", err
	}
	return binding.ConfigDir, nil
}

func (s *Service) beginZeroTurnRecoverySwitch(ctx context.Context, st logicalConversationStore, c *db.LogicalConversation, active conversationlog.Segment) (*db.LogicalConversation, error) {
	launcher := active.Launcher
	if launcher == "" {
		launcher = proto.AssistantEngineKind(active.Engine)
	}
	if active.MachineID == "" || launcher == "" {
		return nil, logicalRefusal(ctx, "unavailable")
	}
	target, err := s.logicalTarget(ctx, active.MachineID, launcher)
	if err != nil {
		return nil, err
	}
	role, err := s.logicalRoleRequired(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return nil, err
	}
	if role && !target.SupervisionPolicy {
		return nil, s.supervisionRuntimeRefusal(ctx, active.MachineID)
	}
	configDir, err := s.conversationSwitchConfigDir(ctx, target.Engine, "")
	if err != nil {
		return nil, err
	}
	p := logicalSwitchRequest{
		OperationID:    "zero-turn-recover-" + randomHex(12),
		ExpectedEpoch:  c.Epoch,
		MachineID:      active.MachineID,
		Launcher:       launcher,
		Model:          active.Model,
		Effort:         active.Effort,
		PermissionMode: active.PermissionMode,
		ConfigDir:      configDir,
	}
	request, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if err := st.BeginConversationSwitch(ctx, c.MachineID, c.SessionID, db.ConversationSwitch{
		OperationID:   p.OperationID,
		ExpectedEpoch: c.Epoch,
		SourceSegment: active.ID,
		Request:       request,
	}); err != nil && !errors.Is(err, db.ErrConversationSwitchBusy) && !errors.Is(err, db.ErrConversationEpoch) {
		return nil, err
	}
	s.logicalChanged()
	next, err := st.LogicalConversation(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return nil, err
	}
	if next == nil || next.Deleted {
		return nil, db.ErrConversationDeleted
	}
	return next, nil
}

func (s *Service) drainLogicalInput(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation) (retErr error) {
	a, ok := c.Active()
	if !ok {
		return nil
	}
	unresolved, err := st.ConversationUnresolvedInput(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return err
	}
	if unresolved != nil {
		return s.reconcileLogicalInput(ctx, st, c, a, *unresolved)
	}
	if c.Switch != nil && c.Switch.Phase != "active" {
		return nil
	}
	pending, err := st.ConversationInputPending(ctx, c.MachineID, c.SessionID)
	if err != nil || !pending {
		return err
	}
	vanishedActiveTarget := c.Switch != nil && c.Switch.Phase == "active" && s.isVanishedZeroTurnSegment(ctx, c, a)
	delivery, ok := st.(logicalDeliveryStore)
	if !ok {
		return logicalRefusal(ctx, "unavailable")
	}
	input, err := st.ClaimConversationInput(ctx, c.MachineID, c.SessionID, c.Epoch)
	if err != nil || input == nil {
		return err
	}
	defer s.publishSoon() // its row's undelivered bubble moves on: awaiting its receipt, then gone or expired
	// Until the input call is attempted, local validation/restore failures prove
	// no message was sent. Do not strand that input as an ambiguous crash claim.
	dispatched := false
	defer func() {
		if retErr == nil || dispatched {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		operation := ""
		if c.Switch != nil {
			operation = c.Switch.OperationID
		}
		if err := delivery.RequeueClaimedConversationInput(cleanup, c.MachineID, c.SessionID, c.Epoch, *input, operation); err != nil {
			retErr = errors.Join(retErr, err)
			return
		}
		if c.Switch != nil {
			if next, err := st.LogicalConversation(cleanup, c.MachineID, c.SessionID); err == nil {
				s.logicalRebind(cleanup, next)
			}
		}
		s.historyWake()
	}()
	var queued logicalInput
	if err = json.Unmarshal(input.Payload, &queued); err != nil {
		return err
	}
	if queued.Transport != nil {
		ctx = context.WithValue(ctx, logicalTransportKey{}, *queued.Transport)
	}
	if queued.Method == DeviceAssistantSend && queued.Wake == nil {
		queued.Wake, err = s.queuedRoutedWake(ctx, c.SessionID, queued.Params)
		if err != nil {
			return err
		}
	}
	if queued.Wake != nil {
		ctx = context.WithValue(ctx, routedWakeKey{}, *queued.Wake)
	}
	handoff, err := conversationInputHandoff(ctx, st, c, a.ID)
	if err != nil {
		return err
	}
	var h segmentHandoff
	hasHandoff := c.Switch != nil || len(handoff) > 0
	if hasHandoff {
		if err = json.Unmarshal(handoff, &h); err != nil {
			return err
		}
	}
	notesTaken := false
	pctx := ctx
	if h.PreparedSupervision == "" || !s.isLeader(ctx, c.SessionID) {
		var carry *notesCarry
		pctx, carry = withNotesCarry(ctx)
		defer func() { s.notesSendOutcome(ctx, carry, notesTaken) }()
	}
	if err = s.putSupervisionInstructions(pctx, c.MachineID, c.SessionID, queued.Params); err != nil {
		return err
	}
	if a.Ordinal > 1 {
		// Execution choices were resolved against the source when this input was
		// queued. Only its content/provenance travels; the activated target owns
		// launcher/model/permission and process-specific configuration.
		for _, key := range []string{"launcher", "model", "effort", "permission_mode", "config_dir", "model_fingerprint", "proc_fingerprint", "runtime", "external", "exec"} {
			delete(queued.Params, key)
		}
		queued.Params["launcher"], queued.Params["model"], queued.Params["effort"], queued.Params["permission_mode"] = a.Launcher, a.Model, a.Effort, a.PermissionMode
		route := c.Route(a.ID)
		s.withSwitchExec(ctx, queued.Params, logicalSwitchRequest{Runtime: route.Runtime, Channel: route.Channel, Model: a.Model, Effort: a.Effort})
		// Fingerprinted like the preparation and a direct send: a choice that no longer checks goes on as before
		// rather than holding the queue.
		if err := s.fingerprintSegmentTurn(ctx, queued.Params); err != nil {
			s.logf("[%s] %s: queued input's segment model: %v", c.MachineID, short(c.SessionID), err)
		}
		// The active segment's mode is inherited state, not the queued caller's explicit choice. A Claude segment uses
		// the current default; non-Claude and external segments keep their legacy generic mode without a resume default.
		delete(queued.Params, assistantwire.PermissionModeExplicitParam)
		defaultMode, _ := queued.Params[assistantwire.DefaultPermissionModeParam].(string)
		useDefault := defaultMode != "" && !proto.IsExternalLauncher(a.Launcher) && s.startPermissionModeSupported(ctx, a.MachineID, a.Launcher, defaultMode)
		if useDefault && a.Launcher != "" && a.Launcher != "claude" {
			agent := s.models().LauncherAgent(models.WithUnhidden(ctx, a.Launcher), a.MachineID, a.Launcher)
			useDefault = agent == "" || agent == "claude"
		}
		if useDefault && a.Ordinal != c.ClearFloorOrdinal {
			delete(queued.Params, "permission_mode")
		} else {
			delete(queued.Params, assistantwire.DefaultPermissionModeParam)
		}
	}
	preparedApplied := false
	if hasHandoff {
		preparedApplied = s.applyPreparedLeadPolicy(ctx, c.SessionID, queued.Params, h)
		if !h.Clear {
			text, _ := queued.Params["text"].(string)
			queued.Params["text"] = renderLogicalHandoff(string(s.lang(ctx)), h.mainHandoff, text)
		}
	}
	// Claim -> lease -> RPC -> settle (#18578): the input_drain lease fences activation and the input's expiry while
	// it goes, and no transaction is open during the node call.
	var sendErr error
	lease, current, err := s.acquireLogicalLease(ctx, st, c.MachineID, c.SessionID, c.Epoch, db.LeaseInputDrain, queued.Method, input.ClientMsgID, false)
	if err != nil {
		return err
	}
	err = func() error {
		defer lease.release()
		active, ok := current.Active()
		if !ok || active.ID != a.ID {
			return db.ErrConversationEpoch
		}
		valid, err := delivery.ConversationInputClaimCurrent(lease.ctx, c.MachineID, c.SessionID, c.Epoch, *input)
		if err != nil {
			return err
		}
		if !valid {
			return db.ErrConversationEpoch
		}
		if err := s.checkRoutedWake(lease.ctx, queued.Method); err != nil {
			// Withdrawal is independent of the activated target's ability to receive input.
			dispatched, sendErr = true, err
			return nil
		}
		if vanishedActiveTarget && current.Switch != nil && current.Switch.Phase == "active" && s.physicalSegmentMissing(lease.ctx, active) {
			return logicalRefusal(ctx, "unavailable")
		}
		if logicalSourceMayBeRetired(current) {
			if _, err := s.logicalPhysical(lease.physical(), a.MachineID, "assistant.segment.restore", map[string]any{"session_id": a.SessionID}); err != nil {
				return err
			}
		}
		if active.Ordinal > 1 {
			marker, ok := s.store().(logicalSegmentInputStore)
			if !ok {
				return logicalRefusal(ctx, "unavailable")
			}
			if err := marker.MarkConversationSegmentDispatched(lease.ctx, c.MachineID, c.SessionID, active.ID); err != nil {
				return err
			}
		}
		dispatched = true
		_, sendErr = s.logicalPhysical(lease.physical(), a.MachineID, queued.Method, cloneLogicalParams(queued.Params, a))
		if !preparedApplied && (sendErr == nil || (!errors.Is(sendErr, errStandalonePermissionStale) && !logicalNotTaken(sendErr))) {
			notesTaken = true
		}
		return nil
	}()
	if err != nil {
		return err
	}
	outcome := "accepted"
	if sendErr != nil {
		outcome = "in_doubt"
		if errors.Is(sendErr, errStandalonePermissionStale) || logicalNotTaken(sendErr) {
			outcome = "rejected"
		}
	}
	operation := ""
	if c.Switch != nil && !errors.Is(sendErr, errStandalonePermissionStale) {
		operation = c.Switch.OperationID
	}
	if err = delivery.ResolveClaimedConversationDelivery(ctx, c.MachineID, c.SessionID, c.Epoch, *input, operation, outcome); err != nil {
		return err
	}
	if c.Switch != nil {
		next, err := st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil {
			return err
		}
		s.logicalRebind(ctx, next)
		if operation != "" && outcome == "rejected" && clearIntent(c.Switch) == nil {
			detail := "first turn refused"
			if sendErr != nil {
				if text := strings.TrimSpace(logicalSwitchErrorText(sendErr)); text != "" {
					detail = text
				}
			}
			s.logicalSwitchRejectedNotice(ctx, cmp.Or(next, c), c.Switch, detail)
			s.logicalChanged()
		}
	}
	s.historyWake()
	return sendErr
}

// Keep the prepared lead's policy for the first input. The current manager role still controls eligibility.
func (s *Service) applyPreparedLeadPolicy(ctx context.Context, id string, params map[string]any, handoff segmentHandoff) bool {
	if policy, _ := params["supervision_instructions"].(string); policy != "" && handoff.PreparedSupervision != "" && s.isLeader(ctx, id) {
		params["supervision_instructions"] = handoff.PreparedSupervision
		return true
	}
	return false
}

// An idle acceptance keeps the handoff until its first real input is accepted (#14488).
func conversationInputHandoff(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation, segment string) (json.RawMessage, error) {
	if c.Switch != nil && c.Switch.Phase == "active" {
		handoff, _, err := st.ConversationPreparation(ctx, c.MachineID, c.SessionID, c.Switch.OperationID)
		return handoff, err
	}
	if c.Epoch > 1 {
		return st.ConversationPendingHandoff(ctx, c.MachineID, c.SessionID, segment)
	}
	return nil, nil
}

func renderLogicalHandoff(language string, h mainHandoff, text string) string {
	turns := make([]prompts.HandoffTurn, 0, len(h.Recent))
	for _, t := range h.Recent {
		turns = append(turns, prompts.HandoffTurn{Role: t.Role, Text: t.Text})
	}
	return segmentrotate.RenderBoundedHandoff(language, h.FromLauncher, h.FromModel, h.Summary, turns, h.OpenTodos, h.Partial, text)
}

func logicalHandoffExecution(row proto.Session, c *db.LogicalConversation, items []proto.Item) (string, string) {
	prev := conversationExecutionNow(c.MachineID, row, c)
	launcher, model := strings.TrimSpace(prev.Launcher), strings.TrimSpace(prev.Model)
	if model == "" {
		model = strings.TrimSpace(row.Model)
	}
	if model == "" {
		for i := len(items) - 1; i >= 0; i-- {
			if items[i].Role == "assistant" {
				if m := strings.TrimSpace(items[i].Model); m != "" {
					model = m
					break
				}
			}
		}
	}
	return launcher, model
}

func logicalHandoffTurn(item proto.Item) (prompts.HandoffTurn, bool, bool) {
	return segmentrotate.HandoffTurnFromItem(item)
}

func (s *Service) handoffOpenTodos(ctx context.Context, sid string) string {
	if sid == "" || s.ensureTodosLoaded(ctx) != nil {
		return ""
	}
	var ptrs []segmentrotate.OpenTodoPointer
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.DoneAt != nil || t.CancelledAt != nil {
			continue
		}
		sup := ""
		if t.Supervision != nil {
			sup = t.Supervision.Supervisor
		}
		if sid != sup && sid != t.Origin && sid != t.DirectionID && sid != t.ConversationID {
			continue
		}
		status := string(t.Phase)
		if status == "" && t.Supervision != nil {
			status = t.Supervision.State
		}
		blocker := ""
		switch {
		case t.WaitState != nil:
			blocker = cmp.Or(t.WaitState.Reason, t.WaitState.Target.Summary, t.WaitState.Target.Ref, string(t.WaitState.WaitingOn))
		case t.Supervision != nil && t.Supervision.Parked != nil:
			blocker = cmp.Or(t.Supervision.Parked.Reason, t.Supervision.Parked.WaitingOn)
		case t.WaitingOn != "" || t.WaitingKind != "":
			blocker = cmp.Or(t.WaitingOn, t.WaitingKind)
		}
		at := t.UpdatedAt
		if at.IsZero() {
			at = t.CreatedAt
		}
		ptrs = append(ptrs, segmentrotate.NewOpenTodoPointer(t.ID, t.Title, cmp.Or(status, t.Stage, "open"), blocker, at))
	}
	s.todos.mu.RUnlock()
	return segmentrotate.FormatOpenTodoPointers(string(s.lang(ctx)), ptrs)
}

func (s *Service) logicalSwitchHandoff(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation) (mainHandoff, error) {
	var h mainHandoff
	raw, err := s.logicalHistoryCall(ctx, st, c, DeviceAssistantHandoff, json.RawMessage(`{}`))
	if err != nil {
		// When the active source machine is offline and Postgres has no covered page yet,
		// degrade to a partial handoff carrying any persisted summary instead of blocking failover.
		if a, ok := c.Active(); ok && (errors.Is(busError(err), apierr.ErrOffline) || errors.Is(busError(err), rpc.ErrClosed) || s.machinePhysicallyOffline(ctx, a.MachineID)) {
			h.Partial = true
			h.SummarySource = proto.HandoffSummaryNone
			h.SummaryFallback = "source machine offline"
			if history, ok := s.store().(conversationHistoryStore); ok {
				if source, herr := history.ConversationHistory(ctx, a.MachineID, a.SessionID); herr == nil && source != nil && source.SummaryKnown {
					h.Summary = sanitizeLogicalHandoffText(source.Summary)
					if h.Summary != "" {
						h.SummarySource = proto.HandoffSummaryPersisted
					}
				}
			}
			return boundLogicalHandoff(h), nil
		}
		return mainHandoff{}, err
	}
	if err = json.Unmarshal(raw, &h); err != nil {
		return h, err
	}
	row, _ := s.session(ctx, c.MachineID, c.SessionID)
	h.FromLauncher, h.FromModel = logicalHandoffExecution(row, c, nil)
	previousSummary := sanitizeLogicalHandoffText(h.Summary)
	if len(previousSummary) > logicalHandoffSummaryMaxBytes {
		previousSummary = clipUTF8Bytes(previousSummary, logicalHandoffSummaryMaxBytes)
		h.Partial = true
	}
	h.Summary = ""
	if a, ok := c.Active(); ok {
		if history, ok := s.store().(conversationHistoryStore); ok {
			source, err := history.ConversationHistory(ctx, a.MachineID, a.SessionID)
			if err != nil {
				return h, err
			}
			if source != nil && source.SummaryKnown {
				if clean := sanitizeLogicalHandoffText(source.Summary); clean != "" {
					h.Summary = clean
					h.SummarySource = proto.HandoffSummaryPersisted
					return boundLogicalHandoff(h), nil
				}
			}
		}
	}
	// The source engine's own compaction result is always preferred. The logical
	// handoff already reads persisted summaries; ask its active source live once too,
	// bypassing any stale empty database summary cache.
	if a, ok := c.Active(); ok {
		var source mainHandoff
		if err = s.physicalHistoryCall(withLiveHistoryRead(ctx), a.MachineID, DeviceAssistantHandoff, map[string]any{"session_id": a.SessionID}, &source); err == nil {
			if clean := sanitizeLogicalHandoffText(source.Summary); clean != "" {
				h.Summary = clean
				h.SummarySource = proto.HandoffSummaryRuntime
				return boundLogicalHandoff(h), nil
			}
		}
	}
	if len(h.Recent) == 0 {
		h.SummarySource = proto.HandoffSummaryNone
		return boundLogicalHandoff(h), nil
	}
	page, err := s.logicalHistoryPage(ctx, st, c, historyParams{Limit: 500, LazyImages: true})
	if err != nil {
		return h, err
	}
	if h.FromLauncher == "" || h.FromModel == "" {
		h.FromLauncher, h.FromModel = logicalHandoffExecution(row, c, page.Items)
	}
	summaryTurns := []prompts.HandoffTurn{}
	size := 0
	for i := len(page.Items) - 1; i >= 0; i-- {
		turn, ok, partial := logicalHandoffTurn(page.Items[i])
		if partial {
			h.Partial = true
		}
		if !ok {
			continue
		}
		if size+len(turn.Text) > 120000 {
			h.Partial = true
			break
		}
		size += len(turn.Text)
		summaryTurns = append(summaryTurns, turn)
	}
	slices.Reverse(summaryTurns)
	h.Partial = h.Partial || page.Partial || (page.HasMore != nil && *page.HasMore)
	payload := map[string]any{"previous_summary": previousSummary, "history": summaryTurns}
	if h.FromLauncher != "" || h.FromModel != "" {
		payload["previous_execution"] = map[string]string{"launcher": h.FromLauncher, "model": h.FromModel}
	}
	input, _ := json.Marshal(payload)
	call, err := models.CheckModelCall(assistantwire.ModelCompleteParams{System: prompts.RenderSegmentSummary(answerLanguage(s.hello(ctx).Locale)), Messages: []assistantwire.ModelMessage{{Role: "user", Content: string(input)}}, MaxTokens: 2048})
	if err != nil {
		return h, err
	}
	h, fallback, err := summarizeLogicalHandoff(ctx, h, previousSummary, func(ctx context.Context) (assistantwire.ModelCompleteResult, error) {
		return s.models().RunModelCall(ctx, "kb", "conversation handoff", "conversation handoff", call)
	})
	if err != nil {
		return h, err
	}
	if fallback != "" {
		s.logf("assistant: conversation handoff for %s/%s continues without a new summary: %s", c.MachineID, short(c.SessionID), fallback)
	}
	return boundLogicalHandoff(h), nil
}

// logicalHandoffSummaryMaxBytes keeps the generated continuation summary to one bounded page even if a model
// ignores its output-token budget.
const logicalHandoffSummaryMaxBytes = segmentrotate.SummaryMaxBytes

func sanitizeLogicalHandoffText(s string) string { return segmentrotate.SanitizeText(s) }

func boundLogicalHandoff(h mainHandoff) mainHandoff {
	turns := make([]prompts.HandoffTurn, 0, len(h.Recent))
	for _, t := range h.Recent {
		turns = append(turns, prompts.HandoffTurn{Role: t.Role, Text: t.Text})
	}
	var outRecent []prompts.HandoffTurn
	h.FromLauncher, h.FromModel, h.Summary, outRecent, h.Partial = segmentrotate.BoundHandoff(h.FromLauncher, h.FromModel, h.Summary, turns, h.Partial)
	h.OpenTodos = segmentrotate.BoundOpenTodos(h.OpenTodos)
	if len(outRecent) == 0 {
		h.Recent = nil
	} else {
		h.Recent = make([]struct {
			Role string `json:"role"`
			Text string `json:"text"`
		}, len(outRecent))
		for i, t := range outRecent {
			h.Recent[i].Role, h.Recent[i].Text = t.Role, t.Text
		}
	}
	return h
}

// logicalSummaryTimeout bounds the one attempt a switch makes at a new handoff summary. The summary is a nicety: a
// switch never waits on the knowledge-processing model past it, while giving large histories enough room to finish.
// A variable so tests can shorten it.
var logicalSummaryTimeout = 60 * time.Second

// summarizeLogicalHandoff asks run once, within logicalSummaryTimeout, for the handoff's summary. The switch never
// depends on that model: when it is paused, not set up, fails, answers nothing or does not answer in time, the
// switch goes ahead at once with the recent turns already in h, the earlier summary if there was one, and Partial
// set so the new session is told some history is missing. Waiting out a pause or retrying a failure used to leave
// the switch preparing for hours while the model stayed paused, and its conversation refused every message.
// fallback names why it went ahead without a new summary ("" when it has one); only the end of ctx itself is
// returned as an error.
func summarizeLogicalHandoff(ctx context.Context, h mainHandoff, previousSummary string, run func(context.Context) (assistantwire.ModelCompleteResult, error)) (mainHandoff, string, error) {
	result, err := waitLogicalSummary(ctx, run)
	if err == nil {
		if clean := sanitizeLogicalHandoffText(result.Text); clean != "" {
			h.Summary = clean
			h.SummarySource = proto.HandoffSummaryModel
			h.SummaryFallback = ""
			h = boundLogicalHandoff(h)
			return h, "", nil
		}
	}
	if ctx.Err() != nil {
		return h, "", ctx.Err()
	}
	fallback := logicalSummaryFallback(err)
	cleanPrev := sanitizeLogicalHandoffText(previousSummary)
	h.Summary = cleanPrev
	if cleanPrev != "" {
		h.SummarySource = proto.HandoffSummaryPrevious
	} else {
		h.SummarySource = proto.HandoffSummaryNone
	}
	h.SummaryFallback = fallback
	h.Partial = true
	return boundLogicalHandoff(h), fallback, nil
}

// logicalSummaryFallback says, for the log, why a handoff went without a new summary.
func logicalSummaryFallback(err error) string {
	var re *rpc.Error
	switch {
	case err == nil:
		return "the model returned no summary"
	case errors.Is(err, context.DeadlineExceeded):
		return "the model did not answer within " + logicalSummaryTimeout.String()
	case errors.As(err, &re) && re.Code == assistantwire.CodeModelPaused:
		return "the knowledge-processing model is paused"
	case errors.As(err, &re) && re.Code == assistantwire.CodeModelUnavailable:
		return "the knowledge-processing model is unavailable"
	default:
		return "the summary call failed: " + logicalSwitchErrorText(err)
	}
}

// waitLogicalSummary makes the one bounded summary call: it never waits out a pause or retries, and it stops waiting
// at logicalSummaryTimeout even when run does not honour its context.
func waitLogicalSummary(ctx context.Context, run func(context.Context) (assistantwire.ModelCompleteResult, error)) (assistantwire.ModelCompleteResult, error) {
	call, cancel := context.WithTimeout(ctx, logicalSummaryTimeout)
	defer cancel()
	type answer struct {
		out assistantwire.ModelCompleteResult
		err error
	}
	done := make(chan answer, 1)
	go func() {
		out, err := run(call)
		done <- answer{out, err}
	}()
	select {
	case a := <-done:
		return a.out, a.err
	case <-call.Done():
		return assistantwire.ModelCompleteResult{}, call.Err()
	}
}

// Node receipts are scoped by logical identity as well as the public operation ID.
func logicalNodeOperation(c *db.LogicalConversation, operation string) string {
	data, _ := json.Marshal([3]string{c.MachineID, c.SessionID, operation})
	digest := sha256.Sum256(data)
	return "segment-" + hex.EncodeToString(digest[:])
}

func (s *Service) logicalUnhealthyTargetRefusal(ctx context.Context, machine, launcher string, health models.LauncherHealth) error {
	lang := i18n.From(ctx)
	reason := ""
	if detail := strings.TrimSpace(clip(oneLine(health.Error), 120)); detail != "" {
		reason = " (" + detail + ")"
	}
	args := i18n.Args{
		"launcher": launcher,
		"state":    health.State,
		"reason":   reason,
	}
	key := "assistant-conversation_segments.target_unhealthy"
	if alts := s.models().HealthyLauncherAlternatives(ctx, machine, launcher); len(alts) > 0 {
		args["alternatives"] = strings.Join(alts, ", ")
		key = "assistant-conversation_segments.target_unhealthy_alternatives"
	}
	return &rpc.Error{
		Code:    CodeBadRequest,
		Message: i18n.T(lang, key, args),
		Data:    json.RawMessage(`{"delivered":"none","reason":"launcher_unhealthy"}`),
	}
}

// specSwitchRequest is p with its spec and alias (projectSpec) on its target computer: a switch that names a runtime
// or a channel runs that spec, one that names only a launcher the spec it stands for. A switch to a launcher no
// declaration stands for (an external adapter, a computer's own) is p as it is.
func (s *Service) specSwitchRequest(ctx context.Context, p logicalSwitchRequest) (logicalSwitchRequest, error) {
	p.Launcher, p.Runtime, p.Channel = strings.TrimSpace(p.Launcher), strings.TrimSpace(p.Runtime), strings.TrimSpace(p.Channel)
	if (proto.IsExternalLauncher(p.Launcher) && p.Runtime == "" && p.Channel == "") || p.Launcher == "" && p.Runtime == "" && p.Channel == "" {
		return p, nil
	}
	on := ""
	if p.Runtime != "" || p.Channel != "" {
		on = p.MachineID
	}
	got, err := s.models().ExecDecl(ctx).ProjectSpec(p.Launcher, proto.ExecutionSpec{Runtime: p.Runtime, Channel: p.Channel, Model: p.Model, Effort: p.Effort}, on)
	if err != nil {
		return p, &rpc.Error{Code: CodeBadRequest, Message: err.Error(), Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	p.Launcher, p.Runtime, p.Channel, p.Model, p.Effort = got.Launcher, got.Spec.Runtime, got.Spec.Channel, got.Spec.Model, got.Spec.Effort
	return p, nil
}

// withSwitchExec puts the turn a switch's target segment runs into params (assistant.segment.prepare / receipt), as
// withExecTurn does for a send: "exec", and the upstream's model and effort beside the alias.
func (s *Service) withSwitchExec(ctx context.Context, params map[string]any, p logicalSwitchRequest) {
	out, ok := s.models().ExecDecl(ctx).ExecTurnOn(proto.ExecutionSpec{Runtime: p.Runtime, Channel: p.Channel, Model: p.Model, Effort: p.Effort}, p.MachineID)
	if !ok {
		return
	}
	params["exec"] = out.Turn
	if out.Turn.WireModel != "" {
		params["model"] = out.Turn.WireModel
	}
	switch {
	case out.Folded:
		delete(params, "effort")
	case out.Turn.WireEffort != "":
		params["effort"] = out.Turn.WireEffort
	}
}
