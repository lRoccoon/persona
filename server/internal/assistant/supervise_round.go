package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/task/background"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"time"
)

// Each round of the background supervisor starts clean (#7315, docs/assistant/unified-entry.md "Each round starts
const superviseRoundParam = "supervise_round"

// toolSetSupervise is the round's tool set as its process asks for it (mcp.tools tool_set).
const toolSetSupervise = "supervise"

type toolSetKey struct{}

// withToolSet is ctx carrying the tool set an mcp.tools request asks for (its tool_set), for sessionMCPTools: ctx as
func withToolSet(ctx context.Context, params json.RawMessage) context.Context {
	var p struct {
		ToolSet string `json:"tool_set"`
	}
	if json.Unmarshal(params, &p) != nil || p.ToolSet == "" {
		return ctx
	}
	return context.WithValue(ctx, toolSetKey{}, p.ToolSet)
}

// toolSetOf is the tool set withToolSet put on ctx, "" for none.
func toolSetOf(ctx context.Context) string {
	set, _ := ctx.Value(toolSetKey{}).(string)
	return set
}

// roundToolNames are the tools a round lists, and why each is in: the ones its supervision work uses (follow-ups,
var roundToolNames = []string{"notify_user", channelroute.ReplyTool, "supervision_finish", "schedule_followup", "list_followups", "cancel_followup", "machines_list", "agents_list", "agent_read", "agent_send", "agent_interrupt", "agent_archive", "interaction_answer", "ask_escalate", "kb_search", "kb_get", "kb_update", "conversation_read", "task_plan", "task_review", "task_scope",
	"task_decided", "task_get", "todo_get", "task_list", "todo_list", "lark_search", "larkcli_search", expandEventTool}

// roundTools are the tools of list a round lists, in list's order.
func roundTools(list []proto.Tool, allowRetry ...bool) []proto.Tool {
	return slices.DeleteFunc(slices.Clone(list), func(t proto.Tool) bool {
		return !slices.Contains(roundToolNames, t.Name) && !(t.Name == "task_retry" && len(allowRetry) > 0 && allowRetry[0])
	})
}

// backgroundKeepsContext is assistant.background_supervisor_keeps_context in effect with settings cfg: the background
func backgroundKeepsContext(cfg Settings) bool {
	return cfg.BackgroundSupervisorKeepsContext != nil && *cfg.BackgroundSupervisorKeepsContext
}

// superviseRoundReply is the node's answer to a round's assistant.send (node/assistant_round.go): Context "fresh" (it
type superviseRoundReply struct {
	holdAt          time.Time
	holdLease       supervisionHoldLease
	SessionID       string `json:"session_id"`
	Queued          bool   `json:"queued"`
	QueuedDurable   bool   `json:"queued_durable,omitempty"`
	Context         string `json:"context"`
	Why             string `json:"why"`
	TranscriptBytes int64  `json:"transcript_bytes"`
}

func (s *Service) registerBackgroundRoundFork(ctx context.Context, machine, forkID, baseID string) {
	if forkID == "" || baseID == "" || forkID == baseID {
		return
	}
	cfg := s.settings(ctx)
	if forkID == cfg.Main || baseID == cfg.Main {
		return
	}
	if s.devs != nil && machine != "" {
		machine = s.devs.Canonical(machine)
	}
	snapshot := s.background.RegisterFork(ctx, s.store(), s.logf, forkID, baseID, machine, time.Now().UTC())
	s.saveBackgroundForks(ctx, snapshot)
}

func (s *Service) saveBackgroundForks(ctx context.Context, forks map[string]background.Fork) {
	if forks == nil {
		forks = map[string]background.Fork{}
	}
	s.tasks.turns.judging.LogErr(s.tasks.turns.judging.DetachPut(ctx, 5*time.Second, s.store(), background.ForksKey, forks), s.logf, "supervise: save background round forks: %v")
}

// cachedBackgroundSettings returns the saved BackgroundSupervisor, BackgroundSupervisorMachineID, MachineID, and Main
func (s *Service) cachedBackgroundSettings(ctx context.Context) (base, bgMachine, cfgMachine, mainID string) {
	v, loaded := s.cachedSettingsRead()
	if !loaded && s.store() != nil {
		v, _ = s.settingsLastGood(ctx)
	}
	return v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.MachineID, v.Main
}

// backgroundForkBase reports whether id (optionally scoped to machine) is a manager-attested forked round branch of
func (s *Service) backgroundForkBase(ctx context.Context, machine, id string) (string, bool) {
	if id == "" {
		return "", false
	}
	base, _, _, mainID := s.cachedBackgroundSettings(ctx)
	if base == "" || id == mainID || id == base {
		return "", false
	}
	entry, found := s.background.ForkBase(ctx, s.store(), s.logf, id, base)
	if found && (machine == "" || entry.MachineID() == "" || s.sameMachine(machine, entry.MachineID())) {
		return base, true
	}
	return "", false
}

// isBackgroundSession reports whether id is the current background supervisor or a manager-attested forked round branch of it.
func (s *Service) isBackgroundSession(ctx context.Context, id string) bool {
	if s.isBackground(ctx, id) {
		return true
	}
	_, ok := s.backgroundForkBase(ctx, "", id)
	return ok
}

// isBackgroundCallerOn reports whether session on machine is the current background supervisor or a manager-attested
func (s *Service) isBackgroundCallerOn(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" {
		return false
	}
	cfg := s.settings(ctx)
	base := cfg.BackgroundSupervisor
	if base == "" || session == cfg.Main {
		return false
	}
	if sess, known := s.nodeSession(machine, session); known && sess.PaneID != "" {
		return false
	}
	if session != base {
		if _, ok := s.backgroundForkBase(ctx, machine, session); !ok {
			return false
		}
	}
	bgMachine := cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID)
	if s.sameMachine(machine, bgMachine) {
		return true
	}
	s.origins.mu.Lock()
	defer s.origins.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	o := s.origins.m[base]
	return o != nil && o.By == originByStart && s.sameMachine(machine, o.MachineID)
}

// supervisionHoldKey maps a forked background supervisor round session id back to its base background supervisor id
func (s *Service) supervisionHoldKey(ctx context.Context, self string) string {
	if base, ok := s.backgroundForkBase(ctx, "", self); ok {
		return base
	}
	return self
}

// backgroundMatch holds a precomputed snapshot for matching the current background supervisor and its manager-attested
type backgroundMatch struct {
	base  string
	main  string
	forks map[string]struct{}
}

func (s *Service) backgroundMatcher(ctx context.Context, machine string) backgroundMatch {
	if machine == "" {
		return backgroundMatch{}
	}
	base, bgMachine, cfgMachine, mainID := s.cachedBackgroundSettings(ctx)
	if base != "" && bgMachine == "" && cfgMachine == "" { // the assistant's computer can come from the manager's defaults alone
		cfg := s.settings(ctx)
		bgMachine, cfgMachine, mainID = cfg.BackgroundSupervisorMachineID, cfg.MachineID, cmp.Or(mainID, cfg.Main)
	}
	return s.backgroundMatchOf(ctx, machine, base, cmp.Or(bgMachine, cfgMachine), mainID)
}

// backgroundMatchOf is backgroundMatcher for the background base, route machine and main conversation the caller read.
func (s *Service) backgroundMatchOf(ctx context.Context, machine, base, routeMachine, mainID string) backgroundMatch {
	if machine == "" || base == "" {
		return backgroundMatch{}
	}
	authorized := s.sameMachine(machine, routeMachine)
	if !authorized {
		s.origins.mu.Lock()
		if s.originsLocked(ctx) {
			if o := s.origins.m[base]; o != nil && o.By == originByStart && s.sameMachine(machine, o.MachineID) {
				authorized = true
			}
		}
		s.origins.mu.Unlock()
	}
	if !authorized {
		return backgroundMatch{}
	}
	m := backgroundMatch{base: base, main: mainID}
	for id, entry := range s.background.ForksForBase(ctx, s.store(), s.logf, base) {
		if entry.MachineID() == "" || s.sameMachine(machine, entry.MachineID()) {
			if m.forks == nil {
				m.forks = map[string]struct{}{}
			}
			m.forks[id] = struct{}{}
		}
	}
	return m
}
func (m backgroundMatch) isFork(sess *proto.Session) bool {
	if m.base == "" || len(m.forks) == 0 || sess.PaneID != "" || sess.SessionID == "" || sess.SessionID == m.base || sess.SessionID == m.main {
		return false
	}
	_, ok := m.forks[sess.SessionID]
	return ok
}
func (m backgroundMatch) matches(sess *proto.Session) bool {
	if m.base == "" || sess.PaneID != "" || sess.SessionID == "" || sess.SessionID == m.main {
		return false
	}
	return sess.SessionID == m.base || m.isFork(sess)
}

// hiddenBackgroundRoundForks returns the session ids in list that are forked background supervisor round branches
func (s *Service) hiddenBackgroundRoundForks(ctx context.Context, machine string, list []proto.Session) map[[2]string]bool {
	m := s.backgroundMatcher(ctx, machine)
	if m.base == "" {
		return nil
	}
	var out map[[2]string]bool
	for i := range list {
		if m.isFork(&list[i]) {
			if out == nil {
				out = map[[2]string]bool{}
			}
			out[[2]string{machine, list[i].SessionID}] = true
		}
	}
	return out
}

// superviseRoundAnswered notes how round res of legacy background supervisor to went (deliverRelay).
func (s *Service) superviseRoundAnswered(to string, res superviseRoundReply) {
	s.background.RecordAnswer(to, background.NewRoundAnswer(res.Context, res.Why, res.TranscriptBytes), s.logf)
}

// backgroundOutgrown reports why legacy background supervisor id can no longer start another clean round. It reserves
// the retirement hold through the relay owner and, once confirmed, records concrete retirement evidence.
func (s *Service) backgroundOutgrown(ctx context.Context, cfg Settings, id string) string {
	if backgroundKeepsContext(cfg) {
		return ""
	}
	why := s.background.Outgrown(id)
	if why == "" {
		return ""
	}
	if !s.reserveBackgroundRetirement(ctx, id) {
		return ""
	}
	if c, ok := s.session(ctx, cfg.MachineID, id); !ok || c.Status == proto.StatusWorking || c.Starting {
		s.releaseBackground(ctx, cfg.MachineID, id)
		return ""
	}
	// Confirmed outgrown retirement: record concrete evidence so the evidence-only backstop may migrate this id.
	s.background.MarkRetired(id)
	return why
}

// releaseBackground lets a legacy background supervisor whose move to main was deferred take messages again.
func (s *Service) releaseBackground(ctx context.Context, machine, id string) {
	s.clearBackgroundRetirement(id)
	if c, ok := s.session(ctx, machine, id); ok {
		s.drainRelays(machine, []proto.Session{c})
	}
}

// lastReviewEntry is a task's last review as a Fresh supervision message repeats it (#7315): its verdict, when (local)
func (s *Service) lastReviewEntry(ctx context.Context, v *Supervision) *prompts.SuperviseLastReview {
	if v == nil || len(v.Reviews) == 0 {
		return nil
	}
	r := v.Reviews[len(v.Reviews)-1]
	note := r.Reason
	if note == "" {
		note = r.Note
	}
	return &prompts.SuperviseLastReview{Verdict: r.Verdict, At: r.At.In(s.location(ctx)).Format("01-02 15:04"), Note: clip(oneLine(note), lastReviewClip)}
}

// lastReviewClip is how many characters of a last review's reason or note a Fresh entry keeps.
const lastReviewClip = 200
