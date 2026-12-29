package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) physicalSameMachine(a, b string) bool {
	return conversationhistory.SamePhysicalMachine(s.logicalHistory().PhysicalDevices(), a, b)
}

func (s *Service) physicalAliases(machine string) []string {
	return conversationhistory.PhysicalAliases(s.logicalHistory().PhysicalDevices(), machine)
}

func (s *Service) physicalLogicalConversation(ctx context.Context, st logicalhistory.LogicalConversationStore, machine, session string) (*db.LogicalConversation, error) {
	return conversationhistory.PhysicalConversation(ctx, st.LogicalConversation, s.physicalAliases(machine), session)
}

// historyLogicalConversation is the logical conversation machine's physical session sid belongs to; nil without one
// or without a store that keeps them.
func (s *Service) historyLogicalConversation(ctx context.Context, machine, sid string) (*db.LogicalConversation, error) {
	if logical, ok := s.store().(logicalhistory.LogicalConversationStore); ok {
		return s.physicalLogicalConversation(ctx, logical, machine, sid)
	}
	return nil, nil
}

func (s *Service) physicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	return conversationhistory.IndexLookup(index, s.physicalAliases)(machine, session)
}

// rootMachine is the id conversation session is registered under when machine names the same computer by another id;
// machine itself for one without a root, with conflicting roots or while the index cannot be read.
func (s *Service) rootMachine(machine, session string) string {
	machine, _ = s.readRootMachine(machine, session)
	return machine
}

func (s *Service) readRootMachine(machine, session string) (string, error) {
	return s.logicalHistory().ReadRootMachine(machine, session)
}

func (s *Service) sameConversationMachine(session, a, b string) bool {
	return s.logicalHistory().SameConversationMachine(session, a, b)
}

// logicalSessionRoot maps a physical segment to its public root for memory matching; ordinary or unreadable ids stay as-is.
func (s *Service) logicalSessionRoot(ctx context.Context, session string) string {
	return s.logicalHistory().SessionRoot(s.assistantMachines(ctx, s.settings(ctx)), session)
}

func (s *Service) explicitAssistantOwner(cfg Settings, sid string) string {
	var dirMachine string
	if d := s.directions().Of(sid); d != nil && d.Outside == nil {
		dirMachine = d.MachineID
	}
	return logicalrow.ExplicitOwner(sid, cfg.Main, cfg.mainRouteMachine(), cfg.BackgroundSupervisor, cfg.BackgroundSupervisorMachineID, cfg.MachineID, dirMachine)
}

func (s *Service) listsAssistantSession(machine, sid string) bool {
	if machine == "" || sid == "" || s.devs == nil {
		return false
	}
	m, ok := s.fleetMachine(machine)
	if !ok {
		return false
	}
	sess, listed := s.nodeSession(machine, sid)
	return listed && (sess.Assistant || fleetIsAssistant(m, sess))
}

func (s *Service) dedupeAssistantConversations(cfg Settings, rows []proto.Session) []proto.Session {
	logical, _, _ := s.logicalHistory().ReadLogicalIndex(false)
	return logicalrow.DedupeConversations(rows, cfg.MachineID, func(id string) string { return s.explicitAssistantOwner(cfg, id) }, s.sameMachine, logical)
}

func (s *Service) isShadowedAssistant(cfg Settings, machine, sid string) bool {
	logical, _, _ := s.logicalHistory().ReadLogicalIndex(false)
	return logicalrow.IsShadowedAssistant(machine, sid, cfg.MachineID, func(id string) string { return s.explicitAssistantOwner(cfg, id) }, s.sameMachine, logical, s.listsAssistantSession)
}

func (s *Service) shadowedAssistantKeys(cfg Settings, machine string, rows []proto.Session) map[[2]string]bool {
	logical, _, _ := s.logicalHistory().ReadLogicalIndex(true, true)
	return logicalrow.ShadowedAssistantKeys(machine, rows, cfg.MachineID, func(id string) string { return s.explicitAssistantOwner(cfg, id) }, s.sameMachine, logical, s.listsAssistantSession)
}

func (s *Service) historySession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if s.devs != nil {
		if c, ok := s.logicalHistory().PhysicalDevices().Session(machine, sid); ok {
			if m, exists := s.fleetMachine(machine); exists {
				c.Assistant = fleetIsAssistant(m, c)
			}
			return c, true
		}
		// Never fall back to logicalhistory.LogicalDevices.Session on physical segment reads:
		// the logical row carries the active tail segment's revision, not the retired root's.
		if _, wrapped := s.devs.(*logicalhistory.LogicalDevices); wrapped && ctx.Value(logicalSourceKey{}) != nil {
			return proto.Session{}, false
		}
	}
	return s.session(ctx, machine, sid)
}

// historyEligible never enrolls a coding Agent merely because its launcher runs assistants, listed or quiet (#28304).
func (s *Service) historyEligible(ctx context.Context, machine, sid string) bool {
	if sid == "" || s.conversationAvailable(ctx, machine, sid) != nil {
		return false
	}
	cfg := s.settings(ctx)
	if s.isShadowedAssistant(cfg, machine, sid) {
		return false
	}
	if c, ok := s.historySession(ctx, machine, sid); ok {
		return c.Assistant && c.PaneID == ""
	}
	if c, ok := s.durableHistory().Quiet(machine, sid); ok { // its machine lists it no more: judged as a listed one
		m, known := s.fleetMachine(machine)
		return c.PaneID == "" && (known && fleetIsAssistant(m, c) || !known && c.Assistant)
	}
	return sid == cfg.Main && machine == cfg.mainRouteMachine()
}
