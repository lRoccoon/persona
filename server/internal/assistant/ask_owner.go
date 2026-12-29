package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

// Supervisor scope for ordinary Agents' cards (Settings.AgentCardSupervision, #22285; older on/off form
// Settings.AgentCardsToOwner, #20354; docs/assistant/unified-entry.md "Agents' cards to the owner").
//
// Four scopes control which ordinary Agents' questions, permissions, plans and terminal dialogs go to a supervising
// conversation first. Below "off", an Agent a party dispatched (a to-do's worker, a space conversation's agent) always
// climbs its custody chain (card_route.go): its dispatching conversation, the space's supervisor, then main.
//   - "off": no ordinary Agent goes to a supervisor first (all go straight to the owner; also suppresses agents.delegate;
//     matches legacy agent_cards_to_owner=true).
//   - "main_only" (default): of Agents no party started, only those on an open to-do main originated go to a supervisor.
//   - "supervised": of Agents no party started, any on an open supervised to-do goes to its supervisor first.
//   - "all": every ordinary Agent goes to a supervisor first (supervised tasks via askLadder, standalone Agents' ordinary
//     permissions/questions via handNonOwnerCard to the main conversation).
//
// Only ordinary Agents' cards are affected: an assistant conversation's own internal cards (the main, a lead, the
// background supervisor, a scheduled or hub-opened conversation: #18619, #18719), ask_user, confirm-outbound, extension
// and manager-tool approvals keep their routes in every scope, because their reviewer is part of their safety boundary.

// The scopes of Settings.AgentCardSupervision.
const (
	agentCardSupervisionOff        = cardpolicy.SupervisionOff
	agentCardSupervisionMainOnly   = cardpolicy.SupervisionMainOnly
	agentCardSupervisionSupervised = cardpolicy.SupervisionSupervised
	agentCardSupervisionAll        = cardpolicy.SupervisionAll
)

// askOwnerLookup bounds ownerKeepsAgentCard's lookups, as the routes it precedes bound theirs.
var askOwnerLookup = 3 * time.Second

// agentCardSupervisionOf resolves the effective scope from Settings.
func agentCardSupervisionOf(v Settings) string {
	return cardpolicy.SupervisionScope(v.AgentCardSupervision, v.AgentCardsToOwner)
}

// agentCardsToOwnerOf projects the scope to the legacy boolean: true only when scope is "off".
func agentCardsToOwnerOf(v Settings) bool {
	return agentCardSupervisionOf(v) == agentCardSupervisionOff
}

// agentCardSupervision reports the active ordinary-Agent card supervision scope.
func (s *Service) agentCardSupervision(ctx context.Context) string {
	return agentCardSupervisionOf(s.settings(ctx))
}

// agentCardsToOwner reports whether all ordinary Agents' cards go straight to the owner (scope == "off").
func (s *Service) agentCardsToOwner(ctx context.Context) bool {
	return agentCardsToOwnerOf(s.settings(ctx))
}

// cardInSupervisionScope reports whether ix belongs to an open supervised task covered by scope
// (agentCardSupervisionMainOnly or agentCardSupervisionSupervised). An error loading the to-do store
// is returned so callers fail closed toward the existing route.
func (s *Service) cardInSupervisionScope(ctx context.Context, cfg Settings, scope string, ix proto.Interaction) (bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	t, found := s.cardTask(ctx, ix)
	if !found || t.Supervision == nil {
		return false, nil
	}
	switch t.Supervision.state(t) {
	case reviewAccepted, reviewCancelled:
		return false, nil
	}
	if scope == agentCardSupervisionSupervised {
		return true, nil
	}
	// agentCardSupervisionMainOnly: strictly tasks originated by Persona's main conversation
	// (including a task-leader worker whose parent task was originated by main).
	if cfg.Main == "" {
		return false, nil
	}
	if t.Origin == cfg.Main {
		return true, nil
	}
	if s.agentSupervised(t) {
		if lead, _, ok := s.leaderAbove(t); ok && lead.Origin == cfg.Main {
			return true, nil
		}
	}
	return false, nil
}

// ownerKeepsAgentCard reports whether card ix skips supervisor routes because it was raised by an ordinary Agent
// outside the configured AgentCardSupervision scope.
func (s *Service) ownerKeepsAgentCard(ctx context.Context, ix proto.Interaction) bool {
	// Every caller announces a card: the lookups below never hold it past their own bound (SUPER_RULES 5).
	ctx, cancel := context.WithTimeout(ctx, askOwnerLookup)
	defer cancel()
	cfg := s.settings(ctx)
	scope := agentCardSupervisionOf(cfg)
	if scope == agentCardSupervisionAll || ix.SessionID == "" || ix.ToolName == "ask_user" {
		return false
	}
	switch ix.Kind {
	case proto.IxQuestion, proto.IxPermission, proto.IxPlan, proto.IxScreen:
	default:
		return false
	}
	switch s.inputCardSource(ix, false) {
	case cardConfirmOutbound, cardExtensionApproval, cardToolPermission, cardDeviceControl:
		return false
	}
	if s.supervisorConversation(ctx, ix.SessionID) {
		return false
	}
	// A dispatched agent's card climbs its custody chain (its to-do's ladder first, card_route.go) in every scope but
	// "off", the owner's own switch: the scope governs only agents no party started.
	dispatch := s.cardDispatch(ctx, ix)
	if scope != agentCardSupervisionOff && dispatch != "" {
		return false
	}
	// A scheduled or hub-opened assistant conversation is known from what the manager persisted, so it keeps its
	// reviewer while its node cannot be asked (#18619).
	if s.unattendedAssistantConversation(ctx, ix.MachineID, ix.SessionID) {
		return false
	}
	if scope == agentCardSupervisionOff && dispatch != "" && dispatch != ix.SessionID {
		return true // A verified native child is an ordinary Agent even before its first session listing.
	}
	// The scope is checked before the node is asked; a to-do store error fails closed toward the existing route.
	if scope == agentCardSupervisionMainOnly || scope == agentCardSupervisionSupervised {
		inScope, err := s.cardInSupervisionScope(ctx, cfg, scope, ix)
		if err != nil || inScope {
			return false
		}
	}
	// Only a node's answer that the session is an ordinary Agent hands the card to the owner. A failed or missing
	// answer keeps the existing route: an assistant conversation's card must never lose its reviewer by default.
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.call(ctx, ix.MachineID, DeviceSessionGet, map[string]any{"session_id": ix.SessionID}, &res); err != nil || !res.OK {
		return false
	}
	return !res.Session.Assistant
}

// isNonOwnerAgentCardSource reports whether src is an ordinary Agent card source that would otherwise
// route to a supervisor and count as category 0 if pushed to the owner.
func isNonOwnerAgentCardSource(src string) bool {
	return src == cardAgentPermission || src == cardAgentQuestion || src == cardAgentPlan
}

// stampOwnerAgentCard records the producer-side cardAgentCardsToOwner source for a non-six-class card
// kept for the owner by Settings.AgentCardSupervision / Settings.AgentCardsToOwner, leaving genuine
// six-class and owner-turn sources intact.
func (s *Service) stampOwnerAgentCard(ix proto.Interaction) {
	if ix.ID == "" || ix.Private {
		return
	}
	if isNonOwnerAgentCardSource(s.inputCardSource(ix, false)) {
		s.cardAsks.Store(ix.ID, cardAgentCardsToOwner)
	}
}

// releaseOwnerAgentCards hands the owner any ordinary Agent cards a supervisor still holds that now fall outside
// Settings.AgentCardSupervision (via ringAsks): narrowing the scope must not leave a card waiting on a conversation
// for minutes.
func (s *Service) releaseOwnerAgentCards(ctx context.Context) {
	if s.agentCardSupervision(ctx) == agentCardSupervisionAll {
		return
	}
	held, todos := s.fleet.cards.HeldFrom()
	byTodo := map[string][]string{}
	for _, ix := range held {
		if s.ownerKeepsAgentCard(ctx, ix) {
			s.stampOwnerAgentCard(ix)
			byTodo[todos[ix.ID]] = append(byTodo[todos[ix.ID]], ix.ID)
		}
	}
	for todo, ids := range byTodo {
		s.logf("asks %v: agent cards go to the owner, released from their supervisor", ids)
		s.ringAsks(todo, ids, nil, escalation{})
	}
}
