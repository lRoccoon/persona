package assistant

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext/history"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// applyGroupStates takes the source's state reports out of its batches. A report names an existing grouped event and
// carries only what the owner did in the source; all item content and rules in it are ignored. Normal batches are
// returned untouched for relateBatches.
//
// Reports repeat until the event takes new messages. A reply is therefore recorded once per Last position (RepliedOf,
// which outlives the chain's cap), and a read only while Read is false; group.append clears Read when new messages
// arrive. A read caused by Persona's own reply, or following a reply already recorded at that position, only sets Read.
// With the AI twin off, these changes are still recorded. With the twin off, an existing conversation gets no note or
// wake and is not moved to Looking.
func (s *Service) applyGroupStates(ctx context.Context, src assistantwire.InboxSource, things []connector.InboxThing) ([]connector.InboxThing, []*InboxItem) {
	rest, states := inboxreconcile.PartitionGroupStates(things, func(t connector.InboxThing) bool {
		return t.Group != nil && t.Group.Batch == "" && len(t.Group.New) == 0
	})
	if len(states) == 0 {
		return rest, nil
	}

	agentCfg := s.inboxConfig(ctx).Agent
	twinEnabled := agentCfg.Enabled
	loc := s.location(ctx)
	now := time.Now()
	b := &s.inbox
	b.Hold()
	defer b.Release()
	defer b.SettleRound()
	var changed []*InboxItem
	fresh := map[*InboxItem]bool{}
	for _, t := range states {
		it := b.Held().Items()[t.ID]
		if it == nil || !it.Open() || it.Group == nil || it.Group.Connector != src.ID ||
			!sameConversation(it.Group.Thread, t.Thread) || !it.HoldsLast(t.Last) {
			continue
		}
		replied := t.Done == connector.DoneReplied
		if !replied && !t.Read {
			continue
		}
		hasConversation := it.Agent != nil && it.Agent.SessionID != ""
		reuseSlot := it.ConversationRunning()
		own := it.OwnSend(t.Last)
		if replied && own {
			continue // A confirmed reply Persona sent keeps the event waiting for the other side.
		}

		if replied {
			if groupStateHasSelfReply(it, it.Last) {
				continue
			}
			b.noteOwnerChatActive(it, t.At, now)
			b.RoundWrite(it)
			b.noteSelfReplied(it, now)
			entry := &it.Chain[len(it.Chain)-1]
			entry.Via, entry.Link.Type, entry.Link.Position = it.Source, LinkSource, t.Last
			it.RepliedOf = it.Last
			action := inboxreconcile.DecideGroupRepliedAction(it.Suggestion != nil, record.ReplaceableReplyDraft(it, it.Suggestion),
				it.Suggestion != nil && it.Suggestion.Kind == SuggestConclusion && !it.Suggestion.Handback,
				record.LegacySuggestion(it) != nil, it.Handling != nil && it.Handling.State == HandlingAgent)
			if action.ClearSuggestion() {
				if it.Suggestion != nil && it.Suggestion.OnDemand {
					it.RememberRejectedDraft(it.Suggestion.Text)
				}
				it.Suggestion = nil
				it.ClearDraft()
			} else if action.DisarmAutoStart() && it.Suggestion != nil && it.Suggestion.Kind == SuggestAgent && it.Suggestion.AutoStartAt != nil {
				it.Suggestion.AutoStartAt, it.Suggestion.AutoStartPaused = nil, ""
			}
			it.ResetFollowChecks()
			if hasConversation {
				if action.SynthesizeFollow() {
					follow := record.DefaultFollow(now)
					if it.Follow != nil {
						follow.Who, follow.Next = it.Follow.Who, it.Follow.Next
					}
					it.Follow = follow
				}
				if action.KeepAgent() {
					it.SetHandling(HandlingAgent, "", now)
				} else if action.SetWaiting() {
					it.SetHandling(HandlingWaiting, "", now)
				}
				if twinEnabled {
					it.QueueWake(inboxNote{Name: prompts.NoteSelfReplied, Text: inboxreconcile.GroupStateReplyStamp(t.At, now, loc)}, reuseSlot, now)
					fresh[it] = it.Agent.DeferredAt != nil
				}
			} else if action.ClearSuggestion() {
				it.Done(now, connector.DoneReplied)
				b.CloseHandling(it, "self_replied", now)
			}
		} else {
			if it.Read {
				continue
			}
			b.RoundWrite(it)
			it.Read = true
			hasPendingWake := it.Agent != nil && (it.Agent.Wake || it.Agent.DeferredAt != nil || it.Agent.State == AgentQueued)
			legacyRunning := it.Handling == nil && it.Agent != nil && it.Agent.State == AgentRunning
			switch inboxreconcile.DecideGroupReadAction(own || groupStateHasSelfReply(it, it.Last), record.CurrentSuggestion(it) != nil,
				it.HandlingActive() || reuseSlot || legacyRunning, hasConversation, twinEnabled, it.Follow != nil, hasPendingWake, it.Tier) {
			case inboxreconcile.GroupReadWake():
				it.QueueWake(inboxNote{Name: prompts.NoteSelfRead}, reuseSlot, now)
				fresh[it] = it.Agent.DeferredAt != nil
			case inboxreconcile.GroupReadFile():
				b.File(it, now, connector.DoneRead)
				b.CloseHandling(it, "read", now)
			}
		}
		if !containsItem(changed, it) {
			changed = append(changed, it)
		}
	}
	b.AdmitFreshWakesLocked(agentCfg, now, fresh)
	return rest, changed
}

// groupStateHasSelfReply reports whether last already has the reply's idempotency marker.
func groupStateHasSelfReply(it *InboxItem, last string) bool {
	return inboxreconcile.GroupStateHasSelfReply(it.SettledOf, it.RepliedOf, last, it.Chain, positionAfter,
		func(e InboxChainEntry) bool {
			return e.Kind == ChainSelfReplied && e.Link != nil && e.Link.Position == last
		})
}

const coordWakeFrom = "coord-send-wake-"

func (s *Service) logicalConversationKey(machine, session string) string {
	if session == "" {
		return ""
	}
	if _, index, err := s.logicalHistory().LogicalIndex(); err == nil && index != nil {
		if c, lErr := s.physicalLogicalIndex(index, machine, session); lErr == nil && c != nil {
			return c.MachineID + "/" + c.SessionID
		}
	}
	return cmp.Or(s.canonical(machine), machine) + "/" + session
}

func (s *Service) sendSilentOriginWake(ctx context.Context, machine, session, cardID, notice string, private bool) {
	msg := relayMsg{From: coordWakeFrom + cardID, FromTitle: "Outbound update", Tool: noticeTool, Text: cardpolicy.OriginSendWakeText(cardID, notice), At: time.Now().UTC(), Private: private}
	if c, ok := s.session(ctx, machine, session); !ok || (c.Status != proto.StatusWorking && !c.Starting) {
		if err := s.tryDirectRelay(ctx, machine, session, &msg); err == nil || refusedForGood(err) {
			return
		}
	}
	s.queueRelay(session, msg)
}

func (s *Service) handleSettledSendFact(ev approvaldurable.SendFactEvent) {
	if !ev.Delivered() {
		return
	}
	ctx, cancel := context.WithTimeout(s.runCtx(), 5*time.Second)
	defer cancel()
	peers := s.approvalDurable().ExpandPeersForSendFact(ctx, ev)
	if len(peers) == 0 {
		return
	}
	now, loc := time.Now().UTC(), s.location(ctx)
	s.inbox.SettleSentMessage(ctx, record.NewSentMessage(ev, peers, inboxreconcile.FormatInboxSendFactNote(ev.At(), ev.Identity(), ev.OriginKind(), loc)), now)
	cards := s.fleet.pendingSendCards()
	if len(cards) == 0 {
		return
	}
	refreshed := make(map[string]proto.Interaction, len(cards))
	evMachine, evSession := ev.LogicalConversation()
	actions := s.approvalDurable().ApplySendFactToPendingCards(ev, peers, s.logicalConversationKey(evMachine, evSession), cards, s.lang(ctx), loc, now, s.logicalConversationKey, history.FormatLiveSendCardNotice,
		func(id string, createdAt time.Time, applyNotice func()) bool {
			s.fleet.mu.Lock()
			defer s.fleet.mu.Unlock()
			p := s.fleet.interactions[id]
			if p == nil || p.claimed || p.prepared == nil || p.prepared.Terminal || !p.ix.CreatedAt.Equal(createdAt) {
				return false
			}
			applyNotice()
			refreshed[id] = p.displayInteraction()
			return true
		})
	for _, act := range actions {
		if ix, ok := refreshed[act.InteractionID()]; ok {
			s.show(ix)
		}
		if act.ShouldWake() {
			s.sendSilentOriginWake(ctx, act.MachineID(), act.SessionID(), act.InteractionID(), act.Notice(), act.Private())
		}
	}
}
