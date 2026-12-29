package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- plans and permissions answered in the terminal ----

// A plan or a tool's permission answered in the terminal can outlive its PermissionRequest hook: Claude Code does not
// end the hook when its own dialog is answered, so the card stayed on the phone until the hook's timeout (#3563).
// Reconcile the pending card with the completed tool call, not the agent's status or words: working is not proof
// that anyone approved anything.
func (s *Service) syncPlanInteractions(machine string) {
	for _, card := range s.fleet.cards.CheckTerminal(machine, time.Now(), 2*time.Second) {
		go s.checkPlanInteraction(machine, card)
	}
}

func (s *Service) checkPlanInteraction(machine string, p *cardbook.Card) {
	defer s.fleet.cards.Checked(p)
	ix, ok := s.fleet.cards.Current(p)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var items []proto.Item
	before := 0
	// No transcript-wide scan: most plans are in the latest two turns. A few older pages cover a user continuing
	// after answering in the terminal; pages have the node's item and parse budgets too.
	for page := 0; page < 3; page++ {
		var res struct {
			Items   []proto.Item `json:"items"`
			HasMore bool         `json:"has_more"`
		}
		if err := s.nodeCall(ctx, machine, "session.items", map[string]any{"session_id": ix.SessionID, "turns": 2,
			"before_seq": before, "lazy_images": true}, &res); err != nil || len(res.Items) == 0 {
			return
		}
		items = append(items, res.Items...)
		if turnread.PlanCallFinished(ix, items) {
			s.finishExternalPlan(p)
			return
		}
		next := res.Items[0].Seq
		if !res.HasMore || next <= 0 || (before > 0 && next >= before) {
			return
		}
		before = next
	}
}

func (s *Service) finishExternalPlan(card *cardbook.Card) {
	// The phone answered, a newer card replaced this one, or a prepared coordinator owns it.
	if !s.fleet.cards.TakeAnsweredThere(card) {
		return
	}
	ix := s.fleet.cards.Interaction(card)
	s.recordEnd(ix.ID, "dismissed", &proto.Resolution{Dismiss: true, AnsweredBy: proto.AnsweredByTerminal})
	s.fleet.cards.Dismiss(card)
	s.finished(card)
}
