package assistant

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
)

// Owner snapshots can lag an answer or be reconstructed after a restart. The
// durable outcome belongs to this question ID; replay it to the owner, never ask
// the user again. New IDs still go through the ordinary interaction lifecycle.
func (s *Service) waitOwnedQuestion(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return s.waitOwnedQuestionReady(ctx, ix, nil)
}

func (s *Service) waitOwnedQuestionReady(ctx context.Context, ix proto.Interaction, ready chan<- struct{}) (proto.Resolution, error) {
	if st := s.fleetStore(); st != nil {
		readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
		status, kept, err := st.InteractionOutcome(readCtx, ix.ID)
		cancel()
		if err != nil {
			return proto.Resolution{}, fmt.Errorf("read owned question outcome: %w", err)
		}
		if status != "" && status != "pending" {
			s.finishInteraction(ix.ID)
			if kept != nil && (status == "resolved" || status == "cancelled" && kept.Cancel) {
				return *kept, nil
			}
			return proto.Resolution{Dismiss: true}, nil
		}
	}
	// A failed durable write can leave a card pending after its owner waiter
	// disconnected. Reattach without another announcement or history insert.
	// A resumable one (asked without waiting, ask_later.go) is claimed as a hook claims its card again: the grace
	// period a restart started for it is called off there (waitInteraction).
	if card, approval, ok := s.fleet.cards.Reattach(ix.ID); ok && !ix.Resumable {
		if ready != nil {
			close(ready)
		}
		if approval {
			return resolveFlow.Await(resolvePortFor(s), ctx, card, true)
		}
		return s.await(ctx, card)
	}
	return s.waitInteractionReady(ctx, ix, nil, ready)
}
