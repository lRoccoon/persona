package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"strings"
	"time"
)

// nonOwnerCardTarget resolves who handles a non-six-class card: the task's supervisor, else Main (or the background reviewer for a Main-raised card); standalone means no open to-do.
func (s *Service) nonOwnerCardTarget(ctx context.Context, machine, sessionID string) (target string, standalone bool) {
	to, standalone, _ := s.resolveCardTarget(ctx, machine, sessionID)
	return to, standalone
}

// errCardSessionCwdUnknown marks an uncertain session-presence read so callers fail ownership Unknown.
var errCardSessionCwdUnknown = errors.New("card session cwd state unknown")

// cardTodoCwd is the single ownership parse; cwd reuses ix.Cwd for the dedicated-workspace lookup. A real
func (s *Service) cardTodoCwd(ctx context.Context, machine, sessionID, cwd string) (t Todo, found, loaded bool, queryErr error) {
	if machine == "" || sessionID == "" || s.ensureTodosLoaded(ctx) != nil {
		return Todo{}, false, false, nil
	}
	canon := s.canonical(machine)
	t, found = s.todoOfSession(ctx, canon, sessionID)
	if found {
		return t, true, true, nil
	}
	workCwd := strings.TrimSpace(cwd)
	if workCwd == "" {
		// An uncertain session read must not become "no workspace => standalone" and offload to a reviewer.
		c, presence, sessErr := s.sessionState(ctx, canon, sessionID)
		if presence == sessionPresenceUnknown {
			if sessErr == nil {
				sessErr = errCardSessionCwdUnknown
			}
			return Todo{}, false, true, sessErr
		}
		workCwd = strings.TrimSpace(c.Cwd)
	}
	if workCwd == "" {
		return Todo{}, false, true, nil
	}
	t, found, queryErr = s.dedicatedTaskWorkspaceTodoScan(ctx, machine, workCwd, nil)
	return t, found, true, queryErr
}

func ownershipOf(t Todo, found, loaded bool) cardpolicy.InboxOwnership {
	state := ""
	if t.Supervision != nil {
		state = t.Supervision.state(t)
	}
	return cardpolicy.OwnershipFromState(loaded, found, t.Supervision != nil, state)
}

func (s *Service) cardOwnershipForCard(ctx context.Context, ix proto.Interaction) cardpolicy.InboxOwnership {
	t, found, loaded, queryErr := s.cardTodoCwd(ctx, ix.MachineID, ix.SessionID, ix.Cwd)
	if !loaded || queryErr != nil {
		return cardpolicy.OwnershipUnknown
	}
	return ownershipOf(t, found, loaded)
}

// cardRouteDecision is the single card-aware parse behind reviewer selection and the standalone hold; a read error
type cardRouteDecision struct {
	target     string
	standalone bool
	ownership  cardpolicy.InboxOwnership
	todo       Todo
	found      bool
	queryErr   error
}

func (s *Service) cardRouteDecisionFor(ctx context.Context, ix proto.Interaction) cardRouteDecision {
	return s.cardRouteDecisionCwd(ctx, ix.MachineID, ix.SessionID, ix.Cwd)
}
func (s *Service) cardRouteDecisionCwd(ctx context.Context, machine, sessionID, cwd string) cardRouteDecision {
	cfg := s.settings(ctx)
	d := cardRouteDecision{target: cfg.Main}
	t, found, loaded, queryErr := s.cardTodoCwd(ctx, machine, sessionID, cwd)
	d.todo, d.found, d.queryErr = t, found, queryErr
	if !loaded || queryErr != nil {
		d.ownership = cardpolicy.OwnershipUnknown
		return d
	}
	d.ownership, d.standalone = ownershipOf(t, found, loaded), !found
	if found && t.Supervision != nil {
		switch t.Supervision.state(t) {
		case reviewAccepted, reviewCancelled:
		default:
			if s.agentSupervised(t) {
				if above, _ := s.supervisorAboveTask(ctx, t); above != "" && above != sessionID {
					d.target = above
					return d
				}
			} else if sup := s.effectiveSupervisor(ctx, cfg, t); sup != "" && sup != sessionID {
				d.target = sup
				return d
			}
		}
	}
	if cfg.Main != "" && sessionID == cfg.Main && cfg.BackgroundSupervisor != "" && cfg.BackgroundSupervisor != cfg.Main && s.backgroundReviewerAvailable(ctx, cfg, cfg.BackgroundSupervisor) {
		d.target = cfg.BackgroundSupervisor
	}
	return d
}

func (s *Service) resolveCardTarget(ctx context.Context, machine, sessionID string) (string, bool, cardpolicy.InboxOwnership) {
	d := s.cardRouteDecisionCwd(ctx, machine, sessionID, "")
	return d.target, d.standalone, d.ownership
}

// replacingLocked reports a held reservation; caller holds b.mu. Both concrete retirement refs and transient
// drain holds block selection/pruning.
func (b *relayBook) replacingLocked(id string) bool {
	return b.replacing[id] > 0 || b.drainHolds[id] > 0
}

// replacingRefs and drainHoldRefs lend the two reservation maps to relay's refcount operations. The maps and their
// lock stay the root's until the state itself moves; only the count rule is the relay operation.
func (b *relayBook) replacingRefs() relay.RefCounts {
	return relay.NewRefCounts(&b.mu, &b.replacing)
}
func (b *relayBook) drainHoldRefs() relay.RefCounts {
	return relay.NewRefCounts(&b.mu, &b.drainHolds)
}

// acquireRef takes one ref from b.replacing (concrete retirement) or b.drainHolds (transient reserve), returning a
// once-guarded release that decrements/deletes at zero. Lazy init keeps a nil-map book safe.
func (b *relayBook) acquireRef(transient bool, id string) func() {
	if transient {
		return b.drainHoldRefs().Acquire(id)
	}
	return b.replacingRefs().Acquire(id)
}

// reserveDrain is the refcount acquire used by the gone-reviewer fallback. It is a TRANSIENT hold: it blocks drain
// selection/prune but is never read as concrete retirement evidence by reconcileStaleBackgroundRungs.
func (b *relayBook) reserveDrain(to string) func() { return b.acquireRef(true, to) }

// goneFallbackOutcome classifies a terminal-path fallback attempt. committed means the replacement is durably queued;
// retryable means a transient failure (durable write) that must keep the old head for another pass; terminal means a
// definitive resolution (no independent reviewer / card gone) after which retiring the head is safe.
type goneFallbackOutcome struct {
	dst, machine string
	committed    bool
	retryable    bool
	terminal     bool
}

// fallbackGoneCardReviewerCurrentOutcome is the richer form the drain uses to decide whether the old head leaves.
func (s *Service) fallbackGoneCardReviewerCurrentOutcome(ctx context.Context, machine, goneID string, msg relayMsg) goneFallbackOutcome {
	if msg.Card == "" || goneID == "" {
		return goneFallbackOutcome{}
	}
	cfg := s.settings(ctx)
	main := cfg.Main
	if main == "" {
		return goneFallbackOutcome{}
	}
	ix, exists := s.pendingIx(msg.Card)
	if !exists { // the card already answered/resolved: nothing to recover
		return goneFallbackOutcome{terminal: true}
	}
	// Sample the ownership generation BEFORE resolving ownership: cardRouteDecisionFor can run autoLinkTodos,
	// which bumps the generation. Sampling afterwards would make the pre-commit compare tautological and commit
	// a stale decision against the new ownership.
	gen := s.fleet.cards.Ownership()
	decision := s.cardRouteDecisionFor(ctx, ix)
	if goneCurrentDecisionHook != nil {
		goneCurrentDecisionHook()
	}
	dst, dstMachine := main, s.canonical(cfg.mainRouteMachine())
	var todoID string
	if decision.ownership == cardpolicy.OwnershipSupervised && decision.target != "" && decision.target != ix.SessionID && decision.target != goneID {
		dst = decision.target
		todoID = openReviewID(decision.todo, decision.found)
		dstMachine = s.canonical(s.conversationMachine(ctx, dst, ""))
		if dstMachine == "" {
			dstMachine = s.canonical(cfg.MachineID)
		}
	}
	if dst == goneID { // the only supervisor still naming the retired rung: conservative Main
		dst, dstMachine = main, s.canonical(cfg.mainRouteMachine())
	}
	// Never fall back to the card's own session: prefer the independent BackgroundSupervisor; with none, the locked
	// occurrence check closes the card unanswered and retires the head rather than self-approve. The close is deferred
	// until the failed wake is proven to bind the live occurrence (a same-ID newer card must not be dismissed).
	if dst == ix.SessionID {
		if bg, bgMachine, ok := s.independentBackgroundDest(ctx, cfg, ix, goneID); ok {
			dst, dstMachine = bg, bgMachine
		}
	}
	if dst == "" || dst == goneID {
		return goneFallbackOutcome{}
	}
	release := s.relays.reserveDrain(dst) // block prune/selection until the atomic switch commits
	defer release()
	retry := msg
	retry.clearAttemptState()
	reviewer := cardbook.NewReviewer(dst, dstMachine, todoID)
	var (
		found     cardbook.Takeover
		taken     cardbook.Taken
		duplicate bool
	)
	saved, err := relay.CommitRoute(ctx, &s.relays.mu, relayQueues{s},
		func(queues map[string][]relayMsg) (string, relayMsg, bool) {
			found, reviewer, taken = s.fleet.cards.TakeOver(msg.wake(goneID), ix, machine, reviewer, s.canonical(cfg.mainRouteMachine()), gen,
				time.Now().UTC(), func(a, b string) bool { return s.canonical(a) == s.canonical(b) })
			if found != cardbook.TakeoverQueue {
				return "", retry, false
			}
			target, _ := reviewer.At()
			id := relayMsgID(target, retry)
			if slices.ContainsFunc(queues[target], func(m relayMsg) bool { return relayMsgID(target, m) == id }) {
				duplicate = true // the migration already placed the copy
				return "", retry, false
			}
			return target, retry, true
		},
		func() { s.fleet.cards.PutBack(taken) })
	target, targetMachine := reviewer.At()
	switch {
	case errors.Is(err, relay.ErrUnreadable):
		return goneFallbackOutcome{retryable: true}
	case err != nil: // the queue and the route were put back; keep the old head and retry
		return goneFallbackOutcome{dst: target, machine: targetMachine, retryable: true}
	case found == cardbook.TakeoverRetry:
		return goneFallbackOutcome{retryable: true}
	case found == cardbook.TakeoverNobody:
		// The relay lock is released: resolution takes the cards' and store locks and must not nest under it.
		if !cardpolicy.InternalQuestion(ix) || !s.holdUnroutedInternalAgentCard(ix, "reviewer_self") {
			_ = s.resolveRememberedOccurrence(ix, proto.Resolution{Dismiss: true, Reason: "internal_reviewer_unavailable"})
		}
		return goneFallbackOutcome{terminal: true}
	case duplicate:
		return goneFallbackOutcome{dst: target, machine: targetMachine, committed: true}
	case !saved:
		return goneFallbackOutcome{}
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_reviewer_gone_fallback_current", map[string]any{"id": ix.ID, "from": goneID, "to": target})
	return goneFallbackOutcome{dst: target, machine: targetMachine, committed: true}
}

// goneSyncRoutesHook is a test barrier before the routes of a gone reviewer are moved.
var goneSyncRoutesHook func()

// goneDestResolvedHook is a test barrier after off-lock destination resolution and before the migration commit lock.
var goneDestResolvedHook func()

// goneCurrentDecisionHook is a test barrier right after the terminal fallback's ownership parse, so a test can move
// the ownership generation during resolution and prove the pre-sampled generation invalidates the commit.
var goneCurrentDecisionHook func()

// goneAnnounceAfterRoute is a test barrier after the route rung is assigned and fleet unlocked, before durable enqueue.
var goneAnnounceAfterRoute func()

// goneDestEffective normalizes a resolved destination: an empty or retired-old result falls back to Main so a migration
// never leaves a relay without a rung. blocked marks a card whose only resolved reviewer is its own session; it must
// not be re-routed to itself and the caller fails closed instead.
func goneDestEffective(old, main, mainMachine string, d goneDest) goneDest {
	if d.blocked {
		return d
	}
	dst, machine := d.to, d.machine
	if dst == "" || dst == old {
		dst, machine = main, mainMachine
	}
	if machine == "" {
		machine = mainMachine
	}
	return goneDest{to: dst, machine: machine, todo: d.todo, createdAt: d.createdAt, blocked: d.blocked}
}

// goneDest is a migrated relay's re-resolved destination rung and canonical machine. todo is the current owning task
// for that rung; blocked means no independent reviewer exists and the card must not self-approve. createdAt pins the
// exact card occurrence the decision applies to so a same-ID newer occurrence is never closed.
type goneDest struct {
	to, machine, todo string
	createdAt         time.Time
	blocked           bool
}

// independentBackgroundDest resolves the configured BackgroundSupervisor as the independent reviewer for a Main-raised
// card, returning its canonical machine. It is the fail-closed alternative to routing a card back to its own session.
// exclude names a reviewer that just failed with session_not_found: it must not be reselected even inside the grace
// window.
func (s *Service) independentBackgroundDest(ctx context.Context, cfg Settings, ix proto.Interaction, exclude ...string) (string, string, bool) {
	bg := cfg.BackgroundSupervisor
	if bg == "" || bg == cfg.Main || bg == ix.SessionID || !s.backgroundReviewerAvailable(ctx, cfg, bg) {
		return "", "", false
	}
	for _, ex := range exclude {
		if bg == ex {
			return "", "", false
		}
	}
	machine := s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID))
	if machine == "" {
		machine = s.canonical(cfg.MachineID)
	}
	return bg, machine, true
}

// goneCardDestinations re-resolves card ids against CURRENT ownership off-lock before migration: a card that gained a supervised task follows its new supervisor; standalone/unknown keep fallback.
func (s *Service) goneCardDestinations(ctx context.Context, fallback, exclude string, cards []string) map[string]goneDest {
	out := map[string]goneDest{}
	if fallback == "" {
		return out
	}
	mainMachine := s.canonical(s.settings(ctx).mainRouteMachine())
	cfg := s.settings(ctx)
	for _, cardID := range cards {
		if _, ok := out[cardID]; ok {
			continue
		}
		dst, machine := fallback, mainMachine
		var todo string
		var createdAt time.Time
		if ix, ok := s.pendingIx(cardID); ok {
			createdAt = ix.CreatedAt
			d := s.cardRouteDecisionFor(ctx, ix)
			todo = openReviewID(d.todo, d.found)
			if d.ownership == cardpolicy.OwnershipSupervised && d.target != "" && d.target != ix.SessionID && d.target != fallback {
				dst = d.target
				machine = s.canonical(s.conversationMachine(ctx, dst, ""))
				if machine == "" {
					machine = s.canonical(cfg.MachineID)
				}
			}
			// Never migrate a card back to its own session: a Main-raised card resolved to Main must go to
			// the independent BackgroundSupervisor; with none, mark blocked so the caller closes it unanswered.
			if dst == ix.SessionID {
				if bg, bgMachine, ok := s.independentBackgroundDest(ctx, cfg, ix, exclude); ok {
					dst, machine, todo = bg, bgMachine, ""
				} else {
					out[cardID] = goneDest{blocked: true, todo: todo, createdAt: createdAt}
					continue
				}
			}
		}
		out[cardID] = goneDest{to: dst, machine: machine, todo: todo, createdAt: createdAt}
	}
	return out
}

// syncGoneBackgroundCardRoutes repoints routes naming gone old to to (usually Main) with migration; only standalone Inbox cards move; except is the exact deferred occurrence.
func (s *Service) syncGoneBackgroundCardRoutes(old, to string, except cardbook.Stay) int {
	if old == "" || to == "" || old == to {
		return 0
	}
	if goneSyncRoutesHook != nil {
		goneSyncRoutesHook()
	}
	ctx := context.Background()
	cfg := s.settings(ctx)
	main := cardbook.NewReviewer(to, s.canonical(cfg.mainRouteMachine()), "")
	moved := 0
	for _, ix := range s.fleet.cards.WaitingAt(old, cfg.Main, except) { // except is its drain's, or the migration's
		if s.cardOwnershipForCard(ctx, ix) != cardpolicy.OwnershipStandalone {
			continue
		}
		if inbox, known := s.inboxOrigin(ctx, ix.MachineID, ix.SessionID); !known || !inbox {
			continue
		}
		if s.fleet.cards.MoveWaiting(ix, old, main) {
			moved++
		}
	}
	if moved > 0 {
		s.logf("supervise: repointed %d pending card route(s) from gone background %s to %s", moved, short(old), short(to))
	}
	return moved
}

func scheduleTodoOpen(t Todo) bool {
	v := t.Supervision
	return taskOpen(t) && (v == nil || v.State != reviewAccepted && v.State != reviewCancelled)
}

// scheduleFailureTarget resolves who handles a failed scheduled run instead of pushing it to the owner.
func (s *Service) scheduleFailureTarget(ctx context.Context, t schedule.Task) (string, bool) {
	cfg := s.settings(ctx)
	if t.TodoID != "" {
		if td, ok := s.todoNow(t.TodoID); ok && scheduleTodoOpen(td) && supervisorOf(td) != "" {
			return supervisorOf(td), true // match the radar row's linked-to-do owner exactly
		}
	}
	if t.SessionID != "" {
		if machine := cmp.Or(t.MachineID, cfg.MachineID); machine != "" {
			if td, ok := s.todoOfSession(ctx, s.canonical(machine), t.SessionID); ok && td.Supervision != nil && scheduleTodoOpen(td) {
				if sup := s.effectiveSupervisor(ctx, cfg, td); sup != "" {
					return sup, true
				}
			}
		}
		if t.SessionID == cfg.Main || s.supervisionRoleOf(ctx, t.SessionID).IsLeader() {
			return t.SessionID, true
		}
	}
	return cfg.Main, cfg.Main != ""
}

// handNonOwnerCard gives an internal decision an accountable reviewer and durable delivery; the pending interaction
func (s *Service) handNonOwnerCard(ix proto.Interaction) bool {
	// Preserve the private ("Just me") permission's App-only boundary: not supervisor-readable nor another surface's alert.
	if ix.Private && !secretOrForm(ix) && ix.Kind == proto.IxPermission && s.inputCardSource(ix, false) == cardAgentPermission {
		return s.showPrivateCard(ix)
	}
	// A private internal ask_user cannot go to a supervisor or fall through as an untagged category-0 owner push.
	if ix.Private && ix.ToolName == "ask_user" && questionOwnerSource(ix) == "" && !ix.DecisionClass.Valid() {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": cardAskUser, "reason": "private_turn"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_private_unavailable"}, false)
		return true
	}
	if s.ownerKeepsAgentCard(context.Background(), ix) {
		return false // the owner answers their Agents' cards themselves (ask_owner.go); private cards kept their boundary above
	}
	if ownerAuthLinkQuestion(ix) || hubCardSource(ix) == cardDeviceControl {
		return false // external login links go to the owner; device_control is routed exclusively by routeDeviceControlCard
	}
	if !s.internalCard(ix) {
		return false
	}
	src := s.inputCardSource(ix, false)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cfg := s.settings(ctx)
	unattended, turnErr := s.unattendedAssistantPermission(ctx, ix)
	if turnErr != nil && !s.supervisorConversation(ctx, ix.SessionID) {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": src, "reason": "turn_unavailable"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_turn_unavailable"}, false)
		return true
	}
	// Keep the explicit bot write-approval route; supervising read-only approvals use the same accountable internal route.
	if src == cardAgentPermission && !s.supervisorConversation(ctx, ix.SessionID) && !unattended && ix.Kind == proto.IxPermission && s.nonMainAssistantPermission(ctx, ix) && s.larkModule().AskWanted(ctx, ix) {
		s.showInteractiveOwnerPermission(ix)
		return true
	}
	// Interactive side-chat approvals stay immediately owner-answerable (#17771) without a reviewer or phone push, also a
	// conversation this manager started that no computer lists yet, whatever its folder (#20844)
	if src == cardAgentPermission && ix.Kind == proto.IxPermission && !s.supervisorConversation(ctx, ix.SessionID) && !unattended {
		if c, err := s.assistantConversation(ctx, ix.SessionID); err == nil && c.Assistant || err != nil && s.startedAssistantOn(ctx, ix.MachineID, ix.SessionID) {
			s.showInteractiveOwnerPermission(ix)
			return true
		}
	}
	// The owner started the supervising turn: its approval is theirs at once in-app without a push (#18719, #20947).
	if s.supervisorConversation(ctx, ix.SessionID) && s.ownerStartedSupervisorPermission(ctx, ix) {
		s.showInteractiveOwnerPermission(ix)
		return true
	}
	if s.wasEscalated(ctx, ix) {
		return false
	}
	var to, home string
	var now time.Time
	var shown proto.Interaction
	for attempt := 0; attempt < handDispatchGenAttempts; attempt++ {
		gen := s.fleet.cards.Ownership()
		route := s.cardRouteDecisionFor(ctx, ix)
		resolvedTo, resolvedHome := s.internalReviewerFor(ctx, ix, route)
		if resolvedTo == "" || resolvedHome == "" || resolvedTo == ix.SessionID {
			if managerOwnedQuestion(ix) {
				return false
			}
			return s.closeUnavailableInternalReviewer(ix, src, resolvedTo, resolvedHome)
		}
		standalone := route.standalone
		todo := ""
		if !s.supervisorConversation(ctx, ix.SessionID) {
			todo = openReviewID(route.todo, route.found)
		}
		now = time.Now()
		review := cardbook.NewReview(todo, resolvedHome, resolvedTo).ResolvedAt(gen)
		// A question takes the hold too: a review that ends with the card is never let go before it.
		ownPermission := s.supervisorConversation(ctx, ix.SessionID) && src == cardAgentPermission && ix.Kind == proto.IxPermission
		if ownPermission || ix.Kind == proto.IxQuestion || src == cardConfirmOutbound || standalone && src == cardAgentPermission && !s.supervisorConversation(ctx, ix.SessionID) && !unattended {
			review = review.For(askHoldFor, 2*superviseTick)
		}
		if unattended {
			review = review.Unattended()
		}
		card, routed := s.fleet.cards.RouteReview(ix, review, now)
		switch routed {
		case cardbook.RouteMoved:
			continue // ownership moved during resolution: recompute the reviewer and task binding
		case cardbook.RouteNoTime:
			s.show(card)
			return true
		case cardbook.RouteAttached:
			shown, to, home = card, resolvedTo, resolvedHome
		default:
			return true // a stale internal announcement must never fall through to an owner push
		}
		break
	}
	if to == "" { // every attempt raced an ownership move; reconcile later
		return true
	}
	s.show(shown)
	if v, suppressed := s.cardBurstTracker().ShouldSuppressNotification(ix.ID); suppressed {
		s.noteCardBurstCoalesced(ix, v, "nonowner_route")
		return true
	}
	data := prompts.RoutedCard{Language: string(s.lang(ctx))}
	if src == cardConfirmOutbound {
		data.Target = s.outboundCardTarget(ctx, ix, cfg.Main)
	}
	msg := routedCardRelay(ix, src, now, data)
	if goneAnnounceAfterRoute != nil {
		goneAnnounceAfterRoute()
	}
	// One r.mu acquisition checks the live rung, appends to it and persists once: no enqueue->relocate gap for the sweep.
	if cur, curMachine, ok := s.enqueueCardRelayLive(to, home, msg); ok {
		s.drainAfter(curMachine, cur, 0)
		s.publish(ctx)
	} else {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_delivery_failed", map[string]any{"id": ix.ID, "to": to, "reason": "queue_not_durable"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_queue_unavailable"}, false)
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_routed_nonowner", map[string]any{"to": to, "source": src, "kind": ix.Kind, "id": ix.ID})
	return true
}

// closeUnavailableInternalReviewer fails closed when no reviewer exists or the only candidate is the card's own
func (s *Service) closeUnavailableInternalReviewer(ix proto.Interaction, src, to, home string) bool {
	reason := ""
	switch {
	case to != "" && to == ix.SessionID:
		reason = "reviewer_self"
	case to == "" || home == "":
		reason = "reviewer_unavailable"
	default:
		return false
	}
	if src == cardAgentQuestion || src == cardAskUser {
		return s.holdUnroutedInternalAgentCard(ix, reason) // false without an Assistant install: an Agent's question is then the owner's
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": src, "reason": reason})
	_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_reviewer_unavailable"}, false)
	return true
}

// internalAgentReviewExpected reports an Assistant install or open supervised task; pre-Assistant/manual machines keep owner fallback.
func (s *Service) internalAgentReviewExpected(ctx context.Context, ix proto.Interaction) bool {
	cfg := s.settings(ctx)
	if cfg.Main != "" || cfg.BackgroundSupervisor != "" || len(s.supervisors(ctx).ActiveIDs(ctx)) > 0 {
		return true
	}
	return s.openTaskSupervises(ctx, ix)
}

// managerOwnedQuestion identifies manager work/review/tool-loop question cards that keep the owner lifecycle without a reviewer.
func managerOwnedQuestion(ix proto.Interaction) bool {
	return cardpolicy.ManagerOwnedQuestion(string(ix.Kind), ix.ToolName)
}

// unroutedInternalAgentCard reports a non-six-class Agent card that must not fall back to an owner push when its route is unavailable.
func (s *Service) unroutedInternalAgentCard(ix proto.Interaction) bool {
	if managerOwnedQuestion(ix) || ownerAuthLinkQuestion(ix) {
		return false // an external sign-in link is the owner's to open, so it goes to the owner (ask_route.go)
	}
	source := s.inputCardSource(ix, false)
	switch source {
	case cardAgentPermission, cardAgentQuestion, cardDeviceControl, cardAskUser:
		return s.internalCard(ix)
	case cardAgentPlan:
		return !secretOrForm(ix) && !ix.Private && !ix.OutwardWrite && !ix.DecisionClass.Valid() && !ix.OwnerProposal && ix.ApprovalBatchID == "" && userApproval(ix) == ""
	default:
		return false
	}
}

// showInteractiveOwnerPermission shows an owner-present interactive Assistant permission with Allow/Deny immediately
func (s *Service) showInteractiveOwnerPermission(ix proto.Interaction) {
	shown, ok := s.fleet.cards.Unroute(ix)
	if !ok {
		return
	}
	shown = s.tellApps(shown)
	if s.directoryHiddenSession(shown.MachineID, shown.SessionID) {
		return
	}
	if s.quietSession(shown.MachineID, shown.SessionID) {
		go s.InteractionRaised(context.Background(), InteractionRaised{Interaction: shown})
		return
	}
	s.tellUser(shown, false)
}

// outboundCardTarget reads the bound address and open to-do metadata for an internal review.
func (s *Service) outboundCardTarget(ctx context.Context, ix proto.Interaction, main string) prompts.OutboundCardTarget {
	var address struct {
		Machine   string `json:"machine"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(ix.ToolInput, &address); err != nil || address.Machine == "" || address.SessionID == "" {
		return prompts.OutboundCardTarget{}
	}
	target := prompts.OutboundCardTarget{Machine: address.Machine, SessionID: address.SessionID}
	todo, open := s.openTodoOfAgent(s.canonical(address.Machine), address.SessionID)
	if !open {
		return target
	}
	if space, known := s.selfSpace(ctx, todo.Origin); !known || s.trackPolicy(ctx, space).ConfirmsOutbound() {
		return target
	}
	supervisor := supervisorOf(todo)
	target.TodoID = todo.ID
	target.CallerOwnsOrSupervises = ix.SessionID != "" && (todo.Origin == ix.SessionID || supervisor == ix.SessionID)
	target.MainOwnsOrSupervises = main != "" && (todo.Origin == main || supervisor == main)
	return target
}
func routedCardRelay(ix proto.Interaction, src string, now time.Time, data prompts.RoutedCard) relayMsg {
	msg := relayMsg{From: src, FromTitle: cmp.Or(ix.SessionTitle, ix.ToolName, src), Tool: src, At: now.UTC(), Internal: true, Card: ix.ID, CardCreatedAt: ix.CreatedAt.UTC(), CardRouted: data.Supervisory}
	data.Source, data.Kind, data.Tool = src, ix.Kind, ix.ToolName
	data.InteractionID, data.Machine, data.SessionID = ix.ID, ix.MachineID, ix.SessionID
	data.ConfirmOutbound = src == cardConfirmOutbound
	if !data.ConfirmOutbound {
		data.Ask = clip(oneLine(noticeAsk(ix)), 300)
	}
	data.Answer = !data.Supervisory && msg.standalonePermission()
	data.Approval = ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan
	msg.Text = prompts.RenderRoutedCard(data)
	return msg
}

var errStandalonePermissionStale = errors.New("the main conversation no longer holds this permission")

func (msg relayMsg) standalonePermission() bool {
	return msg.Card != "" && cardpolicy.StandalonePermissionTool(msg.Tool)
}

// enqueueCardRelayLive enqueues a freshly routed card relay and reconciles it to the route's CURRENT rung in one relay
// lock acquisition: the live rung is read, the message appended and the queue saved together; a failed save restores
// the queue. The route is only read here, so a failed save has no route to restore.
func (s *Service) enqueueCardRelayLive(to, homeMachine string, msg relayMsg) (rung, machine string, ok bool) {
	home := s.canonical(homeMachine)
	target, targetMachine := to, home
	saved, err := relay.CommitRoute(context.Background(), &s.relays.mu, relayQueues{s},
		func(queues map[string][]relayMsg) (string, relayMsg, bool) {
			now := time.Now().UTC()
			liveRung, liveMachine, _ := s.fleet.cards.LiveRung(msg.wake(to), now)
			target, targetMachine = cmp.Or(liveRung, to), cmp.Or(liveMachine, home)
			msg.QueuedAt, msg.Depth = now, len(queues[target])+1
			return target, msg, true
		}, nil)
	if err != nil {
		if errors.Is(err, relay.ErrUnreadable) {
			return "", "", false // the state could not be read: nothing was resolved
		}
		return target, targetMachine, false // the save failed and the queue was restored
	}
	if !saved {
		return target, targetMachine, false
	}
	go s.releaseHeldAsks(target)
	return target, targetMachine, true
}

// wake is msg as what carries its card to conversation to.
func (msg relayMsg) wake(to string) cardbook.Wake {
	return cardbook.NewWake(msg.Card, to, msg.CardCreatedAt, msg.At, msg.CardRouted)
}

// stay is the card's stay at the conversation msg was queued for.
func (msg relayMsg) stay() cardbook.Stay {
	return cardbook.NewStay(msg.Card, msg.CardCreatedAt, msg.At, msg.CardRouted)
}
