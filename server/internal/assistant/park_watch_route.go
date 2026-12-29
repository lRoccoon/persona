package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A watch command's approval card (park_watch.go approveParkWatch) goes to an internal reviewer before the owner, never
// to the conversation or Agent that asked for it (docs/assistant/todos.md, "Command-backed parked waits"):
//
//   - the reviewer is the task's supervisor for an Agent's watch, or the reviewer above a supervising conversation
//     (internalReviewer) for one that conversation set up itself;
//   - the reviewer may allow a read-only query (autonomy.ParkWatchReviewable); any other command only the owner allows, so the
//     reviewer declines it or hands it to the owner with ask_escalate;
//   - a reviewer's decline ends the card and authorizes nothing; a card the reviewer leaves past its hold becomes
//     answerable in the owner's app without a push, as a supervising conversation's own permission does (askTick);
//   - the asker may withdraw its own card while nobody has approved it (ask_user_withdraw).
//
// An approval, whoever gave it, covers only the exact computer and command and is reused by later watches.

// parkWatchReviewer is who reviews ask's watch command first; "" when nobody but the asker could.
func (s *Service) parkWatchReviewer(ctx context.Context, ask parkWatchAsk) string {
	to := ""
	if ask.Agent {
		to = s.taskReceiver(ctx, ask.Todo)
	} else {
		to, _ = s.internalReviewer(ctx, proto.Interaction{MachineID: ask.Machine, SessionID: ask.Session})
	}
	if to == ask.Session {
		return ""
	}
	return to
}

// reviewerMachine is the computer conversation id runs on, as internalReviewer routes to it.
func (s *Service) reviewerMachine(ctx context.Context, id string) string {
	cfg := s.settings(ctx)
	switch {
	case id != "" && id == cfg.Main:
		return s.canonical(cfg.mainRouteMachine())
	case id != "" && id == cfg.BackgroundSupervisor:
		return s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID))
	}
	return s.canonical(s.conversationMachine(ctx, id, ""))
}

// parkWatchSummary is the card's first screen: the direction and task it is for, the computer and the exact command,
// what the watch waits for, and who decides it. scope is parkWatchScopeReviewer, parkWatchScopeOwner, or "" for a
// card no reviewer sees first.
func (s *Service) parkWatchSummary(ctx context.Context, ask parkWatchAsk, w *parkWatch, scope string) string {
	l := s.lang(ctx)
	waiting := []string{}
	for _, part := range []string{ask.Target, ask.Wake} {
		if part = clip(oneLine(part), 160); part != "" {
			waiting = append(waiting, part)
		}
	}
	if len(waiting) == 0 {
		if reason := clip(oneLine(ask.Reason), 200); reason != "" {
			waiting = append(waiting, reason)
		}
	}
	args := i18n.Args{
		"direction": s.parkWatchDirection(ctx, ask.Todo),
		"task":      cmp.Or(clip(oneLine(ask.Todo.Title), 120), ask.Todo.ID),
		"computer":  s.machineName(w.Machine),
		"command":   w.Command,
		"waiting":   cmp.Or(strings.Join(waiting, " · "), i18n.T(l, "assistant-schedule.watch_review_waiting_unknown")),
	}
	key := "assistant-schedule.watch_review_direct"
	switch scope {
	case parkWatchScopeReviewer:
		key = "assistant-schedule.watch_review_reviewer"
	case parkWatchScopeOwner:
		key = "assistant-schedule.watch_review_owner"
	}
	return i18n.T(l, key, args)
}

// parkWatchDirection is the name of the direction task t belongs to, or the main conversation's label when none.
func (s *Service) parkWatchDirection(ctx context.Context, t Todo) string {
	cfg := s.settings(ctx)
	labels := s.todoDirectionLabels(ctx, cfg)
	name := strings.TrimSpace(labels[t.DirectionID])
	if name == "" && t.Supervision != nil {
		name = strings.TrimSpace(labels[t.Supervision.Supervisor])
	}
	if name == "" {
		return i18n.T(s.lang(ctx), "assistant-schedule.watch_review_no_direction")
	}
	return clip(oneLine(name), 80)
}

// parkWatchReviewInput is card ix's binding when it is a watch command card that goes to a reviewer first.
func parkWatchReviewInput(ix proto.Interaction) (parkWatchPermission, bool) {
	var in parkWatchPermission
	if ix.ToolName != "park_watch" || ix.Kind != proto.IxPermission || ix.DecisionClass.Valid() ||
		json.Unmarshal(ix.ToolInput, &in) != nil || in.Reviewer == "" || in.Requester != ix.SessionID || in.Reviewer == in.Requester {
		return parkWatchPermission{}, false
	}
	return in, true
}

// routeParkWatchCard hands a new watch command card to its reviewer, with the hold a supervising conversation's own
// permission has: past it, the card becomes answerable in the owner's app. It runs before every other route, so no
// standing authorization, delegation or task ladder answers it for the reviewer. false: not such a card.
func (s *Service) routeParkWatchCard(ix proto.Interaction) bool {
	in, ok := parkWatchReviewInput(ix)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if s.wasEscalated(ctx, ix) {
		s.tell(ix) // the reviewer handed it to the owner before a restart
		return true
	}
	to := in.Reviewer
	home := s.reviewerMachine(ctx, to)
	now := time.Now()
	// No computer to reach the reviewer on, or no time left for it: the owner's app, without a push.
	shown, routed := s.fleet.cards.RouteReview(ix, cardbook.NewReview("", home, to).For(askHoldFor, 2*superviseTick), now)
	switch routed {
	case cardbook.RouteNoTime:
		s.show(shown)
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": cardParkWatchApproval, "to": to})
		return true
	case cardbook.RouteAttached:
	default:
		return true // a stale announcement never becomes owner work
	}
	s.show(shown)
	msg := routedCardRelay(ix, cardParkWatchApproval, now, prompts.RoutedCard{Language: string(s.lang(ctx))})
	if _, err := s.queueRelayDurable(to, msg); err != nil {
		// The reviewer cannot be told: the card is the owner's in the app, never silently lost.
		if back, ok := s.fleet.cards.UnrouteUnsent(ix.ID, now); ok {
			shown = back
		}
		s.show(shown)
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_delivery_failed", map[string]any{"id": ix.ID, "to": to, "reason": "queue_not_durable"})
		return true
	}
	s.drainAfter(home, to, 0)
	s.publish(ctx)
	s.workEvent(ix.MachineID, ix.SessionID, "ask_routed_nonowner", map[string]any{"to": to, "source": cardParkWatchApproval, "kind": ix.Kind, "id": ix.ID})
	return true
}

// answerParkWatchCard is interaction_answer on a watch command card by conversation self: only the reviewer it is
// held by (or the main conversation above it) answers, never the asker; only a read-only query is the reviewer's to
// allow.
func (s *Service) answerParkWatchCard(ctx context.Context, self string, ix proto.Interaction, in parkWatchPermission, machine, session string, allow *bool, reason string) (string, error) {
	if self == "" || self == in.Requester || self == ix.SessionID {
		return "", errors.New("the conversation that asked for this watch cannot answer its own approval")
	}
	if _, routed := s.fleet.cards.AnswersFrom(ix.ID, self, s.isMain(ctx, self)); !routed {
		return "", fmt.Errorf("interaction %s was not handed to you: only its internal reviewer answers it, or the user in the app", ix.ID)
	}
	if ix.MachineID != machine || ix.SessionID != session || !time.Now().Before(ix.ExpiresAt) {
		return "", errors.New("internal interaction source changed or expired")
	}
	if allow != nil && *allow && in.Scope != parkWatchScopeReviewer {
		return "", fmt.Errorf("interaction %s is a watch command that is not a read-only query: only the user allows it; decline it, or hand it to them with ask_escalate (interaction_id %s), with your recommendation", ix.ID, ix.ID)
	}
	return s.answerApprovalCard(ctx, self, ix, allow, reason)
}
