package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convinturn"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/proto"
)

// A child's progress, seen in the parent's turn (the unified dispatch and supervision design, section 8 point 4). An
// A2A child's report to the conversation that dispatched it (completed, a question, stuck, progress) waits while that
// conversation's owner is on a turn (a2aOwnerTurnActive, up to ownerTurnMax) or it is busy: delivery needs it idle. The
// parent would see the report only once its turn ends, which can be half an hour. So the report is also kept here, and
// the parent's next Persona tool call in the same turn carries it, after the tool's own result, as the same text the
// delivery would have sent (its body budgeted as an expand_event, budgetA2AReceipt). The note claims the report as
// delivered (a2aClaimInTurn) before it is shown, so it is shown once: by the tool call, or by the later delivery,
// never both.

// The same book carries every card on its way up to a rung, a chain card (relayChainCard) and a to-do's card
// (signalAsk) alike: the card also waits as a relay or a supervision entry for that conversation, and whichever comes
// first shows it. A tool call that shows it takes a chain card's relay off the queue and a to-do's card out of the
// entry (heldAsks), so it is shown once, and the rung's hold starts then (cardShownInTurn). Several
// entries for one conversation go into its next tool call together, as one block (inturn.Merge, M3).

// inTurnNote is one in-turn entry: a child report, a held card, or a conversation relay (conv); each carries its
// delivery text, and the conv kind claims its durable relay queue entry by id when shown.
type inTurnNote struct {
	task, card string
	seq        int
	at         time.Time
	text       string
	relayed    bool // a chain card whose relay is queued too (relayChainCard)
	conv       *relayMsg
}

// a2aHoldInTurn keeps event i of task t, a child's report to assistant conversation to that cannot be delivered now,
// for that conversation's next tool call. A request (a message) is not a report and is never kept.
func (s *Service) a2aHoldInTurn(ctx context.Context, t *a2aTask, i int, to, from a2aRef, sess proto.Session) {
	e := t.Events[i]
	if e.Kind == "message" || !sess.Assistant || e.Delivery != a2aQueued || to.Session == "" {
		return
	}
	body, err := s.budgetA2AReceipt(ctx, t, &e, to, from)
	if err != nil {
		return
	}
	event := e
	event.Text = body
	s.a2aInTurn.Hold(to.Session, a2aDeliveryID(t.ID, e.Seq), time.Now(), inTurnNote{task: t.ID, seq: e.Seq,
		text: a2aPrompt(t, &event, from, string(s.lang(ctx)), "")})
}

// holdConversationInTurn holds a queued conversation_send relay for the receiver's next in-turn tool block (X7/G22);
// showing the note claims the durable queue entry and renders the same text as end-of-turn delivery.
func (s *Service) holdConversationInTurn(ctx context.Context, to string, msg relayMsg) {
	if to == "" || msg.Tool != "conversation_send" {
		return
	}
	once := relayMsgID(to, msg)
	m := msg
	w := s.quoteWords(ctx, msg.Quote)
	s.a2aInTurn.Hold(to, convinturn.Key(once), msg.At, inTurnNote{at: msg.At, text: relayText(msg, w), conv: &m})
}

// a2aAttachInTurn adds to res, the result of a tool call by assistant conversation session, what is kept for it that it
// has not received yet, as one block. The tool-result path consumes every kind, including conversation relays.
func (s *Service) a2aAttachInTurn(ctx context.Context, session string, res proto.ToolResult) proto.ToolResult {
	if merged := s.inTurnBlock(ctx, session, true); merged != "" {
		res.Content = append(res.Content, proto.Content{Type: "text", Text: merged})
	}
	return res
}

// inTurnBlock takes what is kept for conversation session that it has not received yet, claimed as delivered, as one
// block of text ("" for none): for its next tool call, or for the wake that delivers another report to it (M3).
// includeConv=false on the wake-merge path keeps conversation relays for the tool-result path only.
func (s *Service) inTurnBlock(ctx context.Context, session string, includeConv bool) string {
	if session == "" {
		return ""
	}
	var texts []string
	notes := s.a2aInTurn.TakeMatching(session, time.Now(), func(n inTurnNote) bool {
		return includeConv || n.conv == nil
	})
	for _, n := range notes {
		if n.conv != nil {
			m := *n.conv
			once := relayMsgID(session, m)
			// Claim by stable id; dropQueued yields to a drain already in progress so end-of-turn delivery wins.
			if s.dropQueued(session, func(q relayMsg) bool {
				return q.Tool == "conversation_send" && relayMsgID(session, q) == once
			}) > 0 {
				s.relayDelivered(ctx, session, m)
				s.publish(ctx)
				texts = append(texts, n.text)
			}
			continue
		}
		if n.card != "" {
			// A card still waiting at this rung, not shown there yet; a chain card's relay goes with it, and one going in
			// right now is not shown again. A to-do's card then leaves the supervision entry (heldAsks).
			queued := !n.relayed || s.dropQueued(session, func(m relayMsg) bool { return m.CardRouted && m.Card == n.card && m.At.Equal(n.at) }) > 0
			if queued && s.cardShownInTurn(session, n.card, n.at) {
				texts = append(texts, n.text)
			}
			continue
		}
		if st, err := s.a2aStore(); err == nil {
			if claimed, err := s.a2aClaimInTurn(ctx, st, n.task, n.seq); err != nil {
				s.logf("A2A %s: keep the report for its delivery: %v", a2aDeliveryID(n.task, n.seq), err)
			} else if claimed {
				texts = append(texts, n.text)
			}
		}
	}
	return inturn.Merge(texts)
}

// a2aClaimInTurn marks event seq of task id delivered when it still waits for its delivery (queued), and says whether
// it did: a report the delivery already sent, or is sending, is not shown again.
func (s *Service) a2aClaimInTurn(ctx context.Context, st a2aStore, id string, seq int) (bool, error) {
	for range 5 {
		t, err := decodeA2A(st.A2AGet(ctx, id))
		if err != nil || t == nil {
			return false, err
		}
		idx := a2aEventIndex(t, seq)
		if idx < 0 {
			return false, nil
		}
		e := &t.Events[idx]
		if e.Kind == "message" || e.Delivery != a2aQueued {
			return false, nil
		}
		e.Delivery, e.DeliveryReason = a2aDelivered, ""
		err = s.a2aSave(ctx, st, t)
		if errors.Is(err, errA2AConflict) {
			continue
		}
		if err != nil {
			return false, err
		}
		s.a2aRecordDeliveredHop(ctx, t, *e)
		s.a2aSignal()
		return true, nil
	}
	return false, errA2AConflict
}
