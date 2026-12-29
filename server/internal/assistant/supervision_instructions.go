package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/task/supervisionpolicy"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The policy a supervising conversation's process starts with, which sends carry it and which runtimes take one, moved
// to internal/assistant/task/supervisionpolicy (#7891; the move plan on #19908). This file is the root's side: the
// start's context key and the forwarders under the names the rest of the package calls, the settings row the policy
// reads and the Host adapter.

// supervisionStartup marks a manager-authorized start before its conversation id exists (supervisionpolicy.Startup):
// profile.go, start.go and supervise_background.go put the start's role under it.
type supervisionStartup = supervisionpolicy.Startup

// supervisionPolicyOf is the policy on s. It holds no state, so the root makes one on each use.
func (s *Service) supervisionPolicyOf() *supervisionpolicy.Component {
	return supervisionpolicy.New(&supervisionPolicyHost{s})
}

// runtimeSessionLacksSupervisionPolicy is supervisionpolicy.RuntimeLacks.
func runtimeSessionLacksSupervisionPolicy(c proto.Session) bool {
	return supervisionpolicy.RuntimeLacks(c)
}

func (s *Service) runtimeWithSupervisionPolicy(ctx context.Context, machine, id string) bool {
	return s.supervisionPolicyOf().RuntimeWith(ctx, machine, id)
}

func (s *Service) runtimeWithoutSupervisionPolicy(ctx context.Context, machine, id string) bool {
	return s.supervisionPolicyOf().RuntimeWithout(ctx, machine, id)
}

func (s *Service) supervisionInstructions(ctx context.Context, machine, id string) (string, error) {
	return s.supervisionPolicyOf().Instructions(ctx, machine, id)
}

func (s *Service) putSupervisionInstructions(ctx context.Context, machine, id string, p map[string]any) error {
	cfg := s.settings(ctx)
	if err := s.supervisionPolicyOf().PutInstructions(ctx, machine, id, p, nil, string(cfg.Tools.CodeMode())); err != nil {
		return err
	}
	return s.startingAssistants.Profiles().ApplySendParams(ctx, s.store(), s.canonical(machine), id, p,
		s.nodeAnnounced(machine, nodeproto.AssistantSystemPrompt), s.sameMachine, s.queryStartOpStatus)
}

func (s *Service) toneSessionBlock(ctx context.Context, machine, id string, p map[string]any, placed bool) (block, owner string, carries, ownerCleared bool) {
	return s.supervisionPolicyOf().ToneSessionBlock(ctx, machine, id, p, placed)
}

func (v Settings) SupMain() string                               { return v.Main }
func (v Settings) SupMainMachine() string                        { return v.mainRouteMachine() }
func (v Settings) SupMachine() string                            { return v.MachineID }
func (v Settings) SupBackground() string                         { return v.BackgroundSupervisor }
func (v Settings) SupBackgroundMachine() string                  { return v.BackgroundSupervisorMachineID }
func (v Settings) SupPolicyFor(role supervisionrole.Role) string { return v.supervisionPolicyFor(role) }

// supervisionPolicyHost is the policy's Host, forwarding to the Service; the compiler writes the adapters.
type supervisionPolicyHost struct{ s *Service }

func (h *supervisionPolicyHost) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return h.s.session(ctx, machine, id)
}
func (h *supervisionPolicyHost) Settings(ctx context.Context) supervisionpolicy.Settings {
	return h.s.settings(ctx)
}
func (h *supervisionPolicyHost) SupervisionRoleOf(ctx context.Context, id string) supervisionrole.Role {
	return h.s.supervisionRoleOf(ctx, id)
}

func (h *supervisionPolicyHost) SideEligible(ctx context.Context, _ string, id string) (bool, error) {
	s := h.s
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	s.todos.mu.RLock()
	for _, todo := range s.todos.todos {
		if todo.DoneAt == nil && todo.Supervision != nil && todo.Supervision.Supervisor == id {
			s.todos.mu.RUnlock()
			return true, nil
		}
	}
	s.todos.mu.RUnlock()
	return s.hasActiveConversationNotes(ctx, id), nil
}

func (h *supervisionPolicyHost) SameMachine(a, b string) bool { return h.s.sameMachine(a, b) }

func (h *supervisionPolicyHost) DirectionMachine(ctx context.Context, cfg supervisionpolicy.Settings, id string) string {
	return h.s.directionMachine(ctx, cfg.(Settings), id)
}

func (h *supervisionPolicyHost) IsBackgroundCallerOn(ctx context.Context, machine, session string) bool {
	return h.s.isBackgroundCallerOn(ctx, machine, session)
}
func (h *supervisionPolicyHost) IsBackgroundSession(ctx context.Context, id string) bool {
	return h.s.isBackgroundSession(ctx, id)
}

func (h *supervisionPolicyHost) GuestOf(ctx context.Context, machine, session string) (bool, error) {
	_, guest, err := h.s.guestOf(ctx, machine, session)
	return guest, err
}

func (h *supervisionPolicyHost) AgentCallTarget(ctx context.Context, cm, cs, m, sid string) (supervisionpolicy.AgentCallTarget, bool, error) {
	if err := h.s.ensureTodosLoaded(ctx); err != nil {
		return supervisionpolicy.AgentCallTarget{}, false, err
	}
	am, c, err := h.s.findAgentFor(ctx, cm, cs, m, sid, custody.ActionRead())
	if err != nil {
		return supervisionpolicy.AgentCallTarget{}, false, nil
	}
	t, open := h.s.openTodoOfAgent(am.ID, c.SessionID)
	if !open {
		t, open = h.s.closedTodoOfAgent(am.ID, c.SessionID) // its bool means "found"; Open below reads the ledger
	}
	if !open {
		return supervisionpolicy.AgentCallTarget{}, false, nil
	}
	up, _ := h.s.supervisorAboveTask(ctx, t)
	return supervisionpolicy.NewAgentCallTarget(am.ID, c.SessionID, supervisionpolicy.NewAgentTask(t.ID, t.DoneAt == nil, t.Supervision != nil, supervisorOf(t)), h.s.isMainOn(ctx, cm, cs), h.s.backgroundSupervises(ctx, cs, t), h.s.governsSpaceTask(ctx, cs, t), up), true, nil
}
func (h *supervisionPolicyHost) LeadIdle(c proto.Session, known bool) bool { return leadIdle(c, known) }

func (h *supervisionPolicyHost) RecordSupervisionRole(ctx context.Context, machine, id string, role supervisionrole.Role) error {
	return h.s.directions().RecordRole(ctx, machine, id, role)
}

func (h *supervisionPolicyHost) WorkingSupervisionRole(ctx context.Context, machine, id string) (supervisionrole.Role, bool) {
	return h.s.directions().WorkingRole(ctx, machine, id)
}

func (h *supervisionPolicyHost) LeaderPolicy(ctx context.Context, id, policy string, idle bool, role supervisionrole.Role, cfg supervisionpolicy.Settings) (string, error) {
	return h.s.leaderPolicy(ctx, id, policy, idle, role, cfg.(Settings))
}

func (h *supervisionPolicyHost) LeaderDirectOn(ctx context.Context, id string) bool {
	return h.s.leaderDirectOn(ctx, id)
}

// NodeAnnounced asks the physical devices, not the logical ones, which do not promote nodeAnnouncer
// (TestOptionalDeviceCapabilitiesAreAskedOfThePhysicalDevices).
func (h *supervisionPolicyHost) NodeAnnounced(machine, capability string) bool {
	nodes, ok := h.s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(machine, capability)
}

func (h *supervisionPolicyHost) ConversationOriginOf(ctx context.Context, machine, id string) (origin, ref, ext string, found bool, err error) {
	origin, ref, ext, _, found, err = h.s.conversationOriginOf(ctx, machine, id)
	return origin, ref, ext, found, err
}

func (h *supervisionPolicyHost) RunsScheduledTask(ctx context.Context, session string) bool {
	return h.s.runsScheduledTask(ctx, session)
}

func (h *supervisionPolicyHost) TwinPlace(sessionID string, twin bool) (assistantwire.TonePlace, proto.ToneCardRef, bool, bool) {
	return h.s.twinPlace(sessionID, twin)
}

func (h *supervisionPolicyHost) ToneRevision(ctx context.Context) assistantwire.ToneRevision {
	return h.s.tonecards().Revision(ctx)
}

func (h *supervisionPolicyHost) ToneBlock(ctx context.Context, v tonecards.Session) (block, owner string, carries, ownerCleared bool) {
	return h.s.tonecards().SessionBlockCleared(ctx, v)
}

// supervisionPolicy is the guided supervision policy for role: the common policy with only that role's own paragraphs.
func supervisionPolicy(role supervisionrole.Role) string {
	return (Settings{}).supervisionPolicyFor(role)
}

// supervisionPolicyFor returns the supervision policy for role under guided or autonomous orchestration.
func (v Settings) supervisionPolicyFor(role supervisionrole.Role) string {
	return prompts.RenderSupervisionInstructionsFor(v.supervisionParts(role))
}

// supervisionParts is role's policy as v selects it; the direct prompt profile's main conversation gets the pointer to
// its complete policy (prompts.RenderSupervisionPointer), every other role its complete policy.
func (v Settings) supervisionParts(role supervisionrole.Role) prompts.SupervisionParts {
	return prompts.SupervisionParts{
		Direct:           role.IsMain() && v.directPromptOn(),
		Main:             role.IsMain(),
		Leader:           role.IsLeader(),
		Background:       role.IsBackground(),
		StartRemedies:    !role.IsBackground(),
		ModelLed:         v.modelLedOn(),
		Autonomous:       v.autonomousOn(),
		TasksKernel:      true,
		LeaderAcceptance: v.LeaderAcceptancePrompt,
	}
}
