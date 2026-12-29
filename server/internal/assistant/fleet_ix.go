package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/mcpwaitreport"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistant/larkfamily"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// The interactions (docs/protocol/protocol.md "Interactions"): the cards the user answers on the phone — a hook's permission, question
// or plan (a node's interaction.create, waited for until it is answered, expires or its node goes; a resumable one
// outlives its node for its hook to claim again), a TUI dialog read off the screen (a "screen" card the manager
// answers itself with keys), a Codex question or approval the node lists, the assistant's own questions and cards,
// and what the hub's own features ask (fleet.ask). They are kept here, recorded in the interactions table, told the
// hub (fleet.interaction / fleet.interaction_resolved), pushed (fleet_push.go), and answered through the hub's
// relayed route (fleet_routes.go).

// pendingReminderDelay is how long an unanswered owner-facing approval card waits before one follow-up push (#16159).
var pendingReminderDelay = 30 * time.Minute

// resumeGrace is how long a resumable interaction outlives its node: a little longer than hooks keep reconnecting
// (nodeclient.ResumeWait).
var resumeGrace = 3 * time.Minute

// hasHooks: Persona's hooks run in the session — it sent a hook event since the manager started, or Persona started
// it (with its hooks) — so they ask for most dialogs themselves and a screen card waits for them a little.
func (s *Service) hasHooks(machine string, sess proto.Session) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	return s.fleet.hooked[[2]string{machine, sess.SessionID}] || sess.StartedByPersona
}

// elicitationReachable: an MCP form or link ix can reach the user, as the hub says (fleet.clients): an app that takes
// one is connected, or a phone that registered for them would be pushed one (#2433), and this card would be pushed (no
// muted agent, no quiet task's). Otherwise nothing could show it and it goes back to the terminal at once.
func (s *Service) elicitationReachable(ix proto.Interaction) bool {
	s.fleet.mu.Lock()
	c := s.fleet.clients
	s.fleet.mu.Unlock()
	return c.Elicitation || c.ElicitationPush && !s.quietSession(ix.MachineID, ix.SessionID) && !s.muted(ix.MachineID, ix.SessionID)
}

// ---- telling ----

// orcaOwnerItemCard is a bot item question (id prefix orcaitem_). The bot gets its answer as its owner's own
// words, a comment on the item or a message in its chat (docs/integrations/orca.md "How an answer reaches the bot"),
// so an assistant conversation never answers it. The card stays with the owner.
func orcaOwnerItemCard(ix proto.Interaction) bool {
	return cardpolicy.OrcaOwnerItemCard(ix)
}

// announce puts a new card on the apps (through the hub), pushes it, and gives it to the channels. A question in a
// turn the owner started, with no task supervising the agent, stays with the owner (ask_route.go ownerTurnQuestion).
// A supervised task's parsed terminal question, and its other eligible cards when leaders are configured, go to the
// supervising conversation first (ask_route.go); a question the assistant may answer for the user goes to it first
// (fleet_delegate.go).
func (s *Service) announce(ix proto.Interaction) {
	s.reactions().Promote(context.Background(), ix.MachineID, ix.SessionID)
	s.noteCardBurstTripped(ix, s.cardBurstTracker().Observe(s.cardBurstScope(context.Background(), ix), ix))
	s.routeCard(ix) // card_route.go
}

func (s *Service) cardBurstTracker() *cardburst.Tracker {
	s.fleet.mu.Lock()
	if s.fleet.cardBurst == nil {
		s.fleet.cardBurst = cardburst.New()
	}
	t := s.fleet.cardBurst
	s.fleet.mu.Unlock()
	return t
}
func (s *Service) cardBurstScope(ctx context.Context, ix proto.Interaction) string {
	if ix.SessionID == "" {
		return ""
	}
	machine := s.canonical(ix.MachineID)
	if t, found := s.taskOf(ctx, machine, ix.SessionID); found && t.DoneAt == nil {
		return "task:" + t.ID
	}
	return "session:" + machine + "\x00" + ix.SessionID
}
func (s *Service) noteCardBurstCoalesced(ix proto.Interaction, v cardburst.Verdict, surface string) {
	s.workEvent(ix.MachineID, ix.SessionID, "card_burst_coalesced", map[string]any{"id": ix.ID, "kind": ix.Kind, "surface": surface, "count": v.Count(), "suppressed": v.Suppressed(), "pattern": v.Label(), "sample": v.Sample()})
}
func (s *Service) noteCardBurstTripped(ix proto.Interaction, v cardburst.Verdict) {
	if !v.JustTripped() {
		return
	}
	s.logf("card burst circuit breaker tripped (%s): %d similar requests (%s)", v.Scope(), v.Count(), v.Label())
	s.workEvent(ix.MachineID, ix.SessionID, "card_burst_tripped", map[string]any{"id": ix.ID, "kind": ix.Kind, "count": v.Count(), "suppressed": v.Suppressed(), "pattern": v.Label(), "sample": v.Sample(), "cooldown_sec": int(v.CooldownRemaining().Seconds())})
}

// holdUnroutedInternalAgentCard keeps a non-six-class Agent card on the apps when no supervisor route can hold it.
// Explicit owner-facing routes bypass this guard. A stale internal announcement also never becomes owner work.
func (s *Service) holdUnroutedInternalAgentCard(ix proto.Interaction, reason string) bool {
	if !s.unroutedInternalAgentCard(ix) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if ix.ToolName != cardAskUser && !s.internalAgentReviewExpected(ctx, ix) {
		return false
	}
	src := s.inputCardSource(ix, false)
	shown, ok := s.fleet.cards.Unroute(ix)
	if !ok {
		return true
	}
	s.show(shown)
	s.releaseUnreviewed(ix.ID)
	s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{
		"id": ix.ID, "source": src, "reason": reason,
	})
	return true
}

// tell is announce once nothing is in the way: the card on the apps, the push, the channels, or the main conversation
// for a quiet task.
func (s *Service) tell(ix proto.Interaction) {
	if v, ok := s.fleet.cards.View(ix.ID); ok && (v.Claimed() || v.Told() || !v.Ix().CreatedAt.Equal(ix.CreatedAt)) {
		return
	}
	ix = s.tellApps(ix)
	if s.directoryHiddenSession(ix.MachineID, ix.SessionID) {
		return
	}
	if esc, ok := s.escalatedCardOf(context.Background(), ix); ok && esc.InApp() {
		return
	}
	if s.quietSession(ix.MachineID, ix.SessionID) {
		// A quiet task's question is no push, bot card or channel message: the main conversation is told (#1731).
		go func() {
			s.InteractionRaised(context.Background(), InteractionRaised{Interaction: ix})
			s.pushQuietPlan(ix)
		}()
		return
	}
	s.tellUser(ix, true)
}

// pushQuietPlan is the one push of a quiet task's card, a plan that only the owner can answer (cardpolicy.PlanRings), and says whether ix is
// one. It names the main conversation: the apps show no push about a quiet task's Agent, and a reply to one would take the plan back.
func (s *Service) pushQuietPlan(ix proto.Interaction) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	title, body, ok := cardpolicy.QuietPlan(s.lang(ctx), ix)
	_, hushed := s.cardBurstTracker().ShouldSuppressNotification(ix.ID)
	if _, waits := s.pendingUnroutedIx(ix.ID); ok && waits && !hushed && !s.muted(ix.MachineID, ix.SessionID) {
		machine, main := s.mainChat(ctx)
		s.push(withCard(ctx, cardAgentCardsToOwner), Notification{CardID: ix.ID, ForCard: true, CardCreatedAt: ix.CreatedAt, DeviceID: machine, SessionID: main, Subtitle: s.machineName(ix.MachineID), Title: title, Body: body})
	}
	return ok
}

// tellApps makes card ix the user's on the apps (pending.told), named with its task; the card as told.
func (s *Service) tellApps(ix proto.Interaction) proto.Interaction {
	s.taskPlanApproval()
	ix = s.withTask(ix)
	s.fleet.cards.NoteTold(ix)
	if ix.MachineID != "" && ix.SessionID != "" {
		_, _ = s.agentPrefs().ClearSnooze(context.Background(), ix.MachineID, ix.SessionID, nil, false)
	}
	s.tellCard(ix)
	s.publishSessions(ix.MachineID)
	s.fleetLive().LiveChanged(false) // whether it is told counts for Persona Link's summary, not for the list
	s.cardStateChanged(ix)
	return ix
}

// tellUser rings card ix, already on the apps: the push (push false: one of several going out as one push, ask_route.go)
// and the topic of the agent's todo unless the agent is muted, and the Feishu bot and the channels.
func (s *Service) tellUser(ix proto.Interaction, push bool) {
	if s.directoryHiddenSession(ix.MachineID, ix.SessionID) {
		return
	}
	if v, suppressed := s.cardBurstTracker().ShouldSuppressNotification(ix.ID); suppressed {
		s.noteCardBurstCoalesced(ix, v, "user_push")
		return
	}
	s.recordConfirmationNotification(ix)
	if push && !s.muted(ix.MachineID, ix.SessionID) && s.ownerQuestions.Take(ix) {
		if esc, ok := s.escalatedCardOf(context.Background(), ix); ok && esc.Explicit() {
			level, key, why := esc.Push()
			s.notifyInteractionWithEscalation(ix, s.machineName(ix.MachineID), s.fleetLive().LinkCovers(ix), true, level, key, why)
		} else {
			s.notifyInteraction(ix, s.machineName(ix.MachineID), s.fleetLive().LinkCovers(ix))
		}
		s.armPendingReminder(ix)
		go s.threadAgentAsks(ix) // and the topic of the todo this agent works on, if it has one
	}
	s.InteractionAnnounced(context.Background(), InteractionAnnounced{Interaction: ix}) // the Feishu bot, the channels
}

// reminderEligible reports whether an owner-facing card should receive one follow-up push when left unanswered (#16159).
func reminderEligible(ix proto.Interaction) bool {
	return ix.Kind == proto.IxPermission || ix.Kind == proto.IxQuestion || ix.Kind == proto.IxPlan
}

// armPendingReminder schedules at most one follow-up push after pendingReminderDelay for a pending, told
// approval card whose remaining lifetime exceeds the delay (#16159).
func (s *Service) armPendingReminder(ix proto.Interaction) {
	if pendingReminderDelay > 0 && reminderEligible(ix) {
		s.fleet.cards.Remind(ix, s.cardReminders(), time.Now())
	}
}

// cardReminders is how follow-ups are sent, or only planned while another manager may still be sending them.
func (s *Service) cardReminders() cardbook.Reminders {
	return cardbook.NewReminders(pendingReminderDelay, canArmCardReminderTimer(s), func(id string, now time.Time) (cardbook.ReminderState, bool) {
		sent, at, ok := s.writerLease.Handover().ConsumeCardReminder(id, now)
		return cardbook.NewReminderState(sent, at), ok
	}, s.firePendingReminder)
}

func canArmCardReminderTimer(s *Service) bool {
	if l := s.boundWriterLease(); l != nil && l.Probation {
		return false
	}
	return true
}

func applyRestoredCardReminder(s *Service, ix proto.Interaction) {
	if pendingReminderDelay > 0 && reminderEligible(ix) {
		s.fleet.cards.RestoreReminder(ix, s.cardReminders(), s.running.Load() != nil, time.Now())
	}
}

func armRestoredCardReminders(s *Service) {
	if canArmCardReminderTimer(s) {
		s.fleet.cards.ArmReminders(s.cardReminders(), time.Now())
	}
}

func (s *Service) firePendingReminder(card *cardbook.Card) {
	ix, due := s.fleet.cards.SendReminder(card)
	if !due {
		return
	}
	if !ix.NoExpiry && !ix.ExpiresAt.IsZero() && !time.Now().Before(ix.ExpiresAt) {
		return
	}
	if s.directoryHiddenSession(ix.MachineID, ix.SessionID) || s.muted(ix.MachineID, ix.SessionID) || s.quietSession(ix.MachineID, ix.SessionID) {
		return
	}
	if esc, ok := s.escalatedCardOf(context.Background(), ix); ok {
		if esc.InApp() {
			return
		}
		if esc.Explicit() {
			level, key, why := esc.Push()
			s.notifyInteractionWithEscalation(ix, s.machineName(ix.MachineID), s.fleetLive().LinkCovers(ix), true, level, key, why)
			return
		}
	}
	s.notifyInteraction(ix, s.machineName(ix.MachineID), s.fleetLive().LinkCovers(ix))
}

// show puts a card on every app without a push: one they were told about already (a way back), or one that is not the
// user's yet (the assistant decides on it; a screen card whose dialog was not read, #4450). It never makes a card the
// user's (pending.told): only tell does.
func (s *Service) show(ix proto.Interaction) {
	s.taskPlanApproval()
	shown := s.withTask(ix)
	s.tellCard(shown)
	s.publishSessions(ix.MachineID)
	s.fleetLive().LiveChanged(false) // the card, and whether the assistant decides on it, count for Persona Link's summary
	s.cardStateChanged(shown)
}

// tellCard gives the hub card ix (fleet.interaction), as tellApps and show do. A card can end while it is on its way:
// its node withdraws it at once (interaction.cancel: OpenCode's TUI in auto accept answers a permission the moment it
// is asked, and the plugin cancels the card it was raising), or it ends between a caller's check and this tell
// (escalate, ringAsks). finished() then told the hub its end before the card itself reached it, and the hub would keep
// it pending for good ("needs you", and 410 when answered). So once the hub has the card, a card no longer held under
// its id is told ended again, after it. One that ends after the check is told ended by finished(), which then comes
// after the card too. A newer card held under the id (another CreatedAt) is left alone: its own tell settles it, and
// ending the id would take it off the hub. cardTell keeps a newer card's tell from coming between the check and the
// end told here; it is not the cards' lock, since a tell is a write on the hub's connection.
func (s *Service) tellCard(ix proto.Interaction) {
	s.fleet.told.Card(toldHost{s}, ix.MachineID, fleetinventory.CardTodos([]proto.Interaction{ix}, s.sessionRuns))
	s.fleet.cardTell.Lock()
	defer s.fleet.cardTell.Unlock()
	if !screencard.CurrentOccurrence(ix, s.pendingIx) {
		return // do not publish a late announcement for a withdrawn screen
	}
	if err := s.hub.Tell(assistantwire.EventFleetInteraction, assistantwire.FleetInteraction{Interaction: ix, Titles: ix.Titles}); err != nil {
		return // the hub did not get it: nothing of it to take back (its handshake gets the pending cards again)
	}
	held := func() bool { return s.fleet.cards.Has(ix.ID) }
	if !held() {
		s.hub.Tell(assistantwire.EventFleetResolved, assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: ix.CreatedAt})
		return
	}
	if !ix.MirrorMain {
		return // display intent is created before publication, never inferred here
	}
	mirror, ok := s.mainApprovalMirror(context.Background(), ix)
	if !ok {
		return
	}
	if err := s.hub.Tell(assistantwire.EventFleetInteraction, assistantwire.FleetInteraction{Interaction: mirror}); err != nil {
		return
	}
	// A mirror is held only through its authoritative interaction. Recheck after
	// publishing it so a concurrent resolution cannot leave an orphaned copy.
	if !held() {
		s.hub.Tell(assistantwire.EventFleetResolved, assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(mirror.ID), CreatedAt: mirror.CreatedAt})
	}
}

// ---- waiting ----

// nodeInteraction is a node's interaction.create: allowed right away when "Always allow in this session" already covers it, else
// shown and waited for.
func (s *Service) nodeInteraction(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	// Only native hook claims can reach the capability check. Never store
	// them on a card or reuse them in another approval flow.
	loop, write, read, externalRead := dispatchcap.NativeClaims(ix)
	planSelfEntered := ix.Kind == proto.IxPlan && ix.PlanSelfEntered
	ix = codexq.StripCardFields(ix)
	outboundvoice.ScrubIngress(&ix)
	if reservedCard(ix) {
		return proto.Resolution{}, errReservedCard
	}
	// Defense behind the node hook: question-text-keyed answers could not be kept apart on a duplicate card.
	if ix.Kind == proto.IxQuestion && proto.HasDuplicateQuestionText(ix.Questions) {
		return proto.Resolution{}, i18n.Err("hub-hub.duplicate_question")
	}
	if r, closed := inboxClosedSessionInteraction(s, ix); closed {
		return r, nil
	}
	// Session capabilities decide first, including read-only restrictions. Ambiguous commands still ask.
	request := ix
	request.LoopPathsVerified, request.WorkspaceWriteVerified, request.ReadPathsVerified, request.ExternalReadVerified = loop, write, read, externalRead
	request.PlanSelfEntered = planSelfEntered
	if r, decided, err := s.capabilityDecide(ctx, request, &ix.ReadPathsUnconfirmed); decided || err != nil {
		return r, err
	}
	inAssistant := s.ixInAssistant(ctx, ix)
	inboxWholeBash := s.isInboxWholeBashAlways(ctx, ix)
	if inboxWholeBash {
		ix.AlwaysKeys = nil
	}
	outboundvoice.PrepareNodeInteraction(outboundVoiceGateMode(s, ctx), &ix, s.lang(ctx))
	confirms := s.ixPolicy(ctx, ix).ConfirmsOutbound() || inboxWholeBash || ix.HasVoiceLintHardBlocks() ||
		(strings.EqualFold(ix.ToolName, "Bash") && len(ix.AlwaysKeys) == 0 && ((ix.OutwardWrite && ix.WriteOperation) || s.isInboxOrigin(ctx, ix.MachineID, ix.SessionID, false) || s.autonomyEngine().ContentTaintFor(s.canonical(ix.MachineID), ix.SessionID, time.Now()).Active()))
	ix = nodeCard(ix, s.fleetStore() != nil, confirms, inAssistant)
	if ix.Kind == proto.IxPermission {
		l := s.lang(ctx)
		ix.ToolTitle = fleetview.PersonaToolTitle(l, ix.ToolName, ix.ToolInput)
		if name := fleetview.PersonaToolTitle(l, ix.ToolName, nil); name != ix.ToolTitle {
			ix.ToolNameTitle = name // the tool alone, for what Always covers: no report's kind
		}
		ix.DecisionClass, ix.ReadOnlyCommand = permissionClass(ix), readOnlyCommand(ix)
	}
	ix.Detachable = ix.Detachable && ix.Kind == proto.IxPermission && ix.SessionID != "" && inAssistant &&
		len(ix.ToolInput) > 0 && ix.ExecutionCwd != ""
	if ix.ContinueApprovalID != "" {
		if ix.Detachable && ix.ID != "" && ix.ID != string(ix.ContinueApprovalID) {
			if r, found, err := s.consumeDetachedGrant(ctx, ix); found || err != nil {
				return r, err
			}
		}
		return proto.Resolution{Dismiss: true}, nil
	}
	if ix.Kind == proto.IxPermission {
		ix.NoHandBack = s.permissionNoHandBack(ix, inAssistant)
	}
	if ix.Detachable && ix.Resumable {
		// A journaled original is a retained request or outcome. Check it
		// before detachedOriginalReplay, Always and new-card registration so
		// even a replay ahead of restoreInteractions fails closed.
		if r, ok, err := s.approvals.JournaledDetachedReplay(replayPortFor(s), ctx, ix); err != nil {
			return proto.Resolution{}, err
		} else if ok {
			return r, nil
		}
		// The original request is never its own continuation. In particular it
		// must not spend its unused grant or re-enter through a newly stored
		// Always rule. A late outcome carries ApprovalID and waitDetachedCard
		// turns it into a non-executing replay result.
		replay, err := s.approvals.DetachedOriginalReplay(replayPortFor(s), ctx, ix)
		if err != nil {
			return proto.Resolution{}, err
		}
		if replay {
			return s.waitDetachedCard(ctx, ix)
		}
	}
	if ix.Detachable {
		if r, ok, err := s.consumeDetachedGrant(ctx, ix); err != nil {
			return proto.Resolution{}, err
		} else if ok {
			return r, nil
		}
	}
	if cardpolicy.CodexObserverCard(ix) {
		return s.waitInteraction(ctx, ix) // The observer cannot apply an autonomous or remembered answer, a child's neither.
	}
	if r, ok := s.tryAutonomousAgentCard(ctx, ix, confirms); ok {
		return r, nil
	}
	if !confirms {
		if r, ok := s.alwaysAllowed(ctx, ix); ok {
			if ix.Resumable { // its hook's earlier attempt left the card pending: only that same occurrence is answered too
				if err := s.checkRememberedInteractionOccurrence(ctx, ix); err != nil {
					return proto.Resolution{}, err
				}
				_ = s.resolveRememberedOccurrence(ix, r)
			}
			return r, nil
		}
	}
	if ix.Detachable {
		return s.waitDetachedCard(ctx, ix)
	}
	return s.waitInteraction(ctx, ix)
}

// waitInteraction registers a hook interaction and blocks until it is resolved, cancelled or expires.
// A resumable one asked again with the same id (its hook reconnected after a manager or node restart) is the same
// interaction: the wait resumes on it, or returns the answer given meanwhile. One the history has as still pending
// (the manager restarted with it on the phone) is shown again without a second push.
func (s *Service) waitInteraction(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return s.waitInteractionPrepared(ctx, ix, nil)
}

func (s *Service) waitInteractionPrepared(ctx context.Context, ix proto.Interaction, prepared *cardbook.Prepared) (proto.Resolution, error) {
	return s.waitInteractionReady(ctx, ix, prepared, nil)
}

// waitInteractionReady is waitInteractionPrepared with an optional registration
// notification for server-owned proposal groups. The notification is closed
// after the pending entry and its announcement exist, before this waiter blocks.
func (s *Service) waitInteractionReady(ctx context.Context, ix proto.Interaction, prepared *cardbook.Prepared, ready chan<- struct{}) (proto.Resolution, error) {
	var registered func(*cardbook.Card)
	if ready != nil {
		registered = func(*cardbook.Card) { close(ready) }
	}
	return s.waitRegisteredInteraction(ctx, ix, prepared, registered)
}

// waitInteractionReadyResult also reports registration failures to callers that
// must release a separate tool wait without waiting for the proposal's decision.
func (s *Service) waitInteractionReadyResult(ctx context.Context, ix proto.Interaction, prepared *cardbook.Prepared, ready chan<- error) (result proto.Resolution, resultErr error) {
	readySent := false
	notifyReady := func(err error) {
		if ready != nil && !readySent {
			ready <- err
			readySent = true
		}
	}
	defer func() {
		if resultErr == nil {
			notifyReady(cardanswer.ErrNotPending)
			return
		}
		notifyReady(resultErr)
	}()
	return s.waitRegisteredInteraction(ctx, ix, prepared, func(*cardbook.Card) { notifyReady(nil) })
}

func (s *Service) waitRegisteredInteraction(ctx context.Context, ix proto.Interaction, prepared *cardbook.Prepared, registered func(*cardbook.Card)) (proto.Resolution, error) {
	if err := mcpdedup.StartCodeApproval(ctx); err != nil {
		return proto.Resolution{}, err
	}
	// The node may send its first request while FleetUp is still restoring the last manager's cards.
	// Do not let that recovery cancel a card this process is about to persist.
	if s.fleetOn() {
		s.restoreInteractions(ctx)
	}
	unlockAdmission := s.fleet.admissions.Lock(ix.ID)
	admissionHeld := true
	releaseAdmission := func() {
		if admissionHeld {
			admissionHeld = false
			unlockAdmission()
		}
	}
	defer releaseAdmission()
	ix = screencard.CleanTitle(ix)
	// Only an operation registered by this process can advertise clarification.
	ix.CanClarify = prepared != nil && !prepared.OneShot()
	if ix.Kind == proto.IxPermission && (prepared != nil || ix.OwnerProposal) {
		ix.NoHandBack = true
	}
	// A Just me turn's card, the node's or the manager's own (ask_user, a confirmation): pushed without its content,
	// never to Lark or a channel (meeting_justme.go).
	ix.Private = ix.Private || s.meetingHooks().JustMeNow(ix.MachineID, ix.SessionID)
	ix = s.resolveInteractionSessionTitle(ctx, ix)
	if ix.CreatedAt.IsZero() && prepared != nil {
		ix.CreatedAt = time.Now().UTC()
	}
	ix, seenTTL := applyOwnerCardDeadline(ix, time.Now().UTC())
	if ix.ExpiresAt.IsZero() && !persistentOwnerProposal(ix) {
		ix.ExpiresAt = time.Now().Add(s.notifyTimings().hookTimeout()).UTC()
	}
	// Restore this exact pending occurrence before considering the current
	// preference. A resumable node hook carries no manager-owned display fields.
	if intent, at, found := s.recordedApprovalMirrorIntent(ctx, ix); found {
		ix.MirrorMain, ix.CreatedAt = intent, at
	} else if !ix.MirrorMain {
		if _, ok := s.mainApprovalMirror(ctx, ix); ok {
			ix.MirrorMain = true
		}
	}
	var recovered *approvaldurable.JournalEntry
	if ix.Resumable && ix.Detachable {
		entry, found, err := s.approvals.Record(journalPort(s), ctx, ix)
		if err != nil {
			return proto.Resolution{}, err
		}
		if found {
			recovered = &entry
		}
	}
	if !ownerActionProposal(ix) {
		ix.NoExpiry = false
	}
	ix = s.bindInteractionTodo(ctx, ix)
	freshLogical, err := s.logicalHistory().LogicalPublishInteraction(ctx, ix)
	if err != nil {
		return proto.Resolution{}, err
	}
	again := false
	var restoredHandoff *proto.Interaction
	if !freshLogical {
		joined, err := s.fleet.cards.Join(ctx, ix, prepared, recovered != nil)
		if err != nil {
			return proto.Resolution{}, fmt.Errorf("%w: %s", err, ix.ID)
		}
		switch joined.Joining() {
		case cardbook.JoinEnding:
			// Its end is being written outside the lock: the hook hands over, as one back just after would.
			status := "cancelled"
			if joined.Expired() {
				status = "expired"
			}
			return proto.Resolution{Dismiss: true, Reason: dismissedReason(status)}, nil
		case cardbook.JoinRecovered, cardbook.JoinWaits:
			releaseAdmission()
			if joined.Joining() == cardbook.JoinRecovered {
				if err := s.approvals.FinishRecoveredEntry(resolvePortFor(s), *recovered); err != nil {
					return proto.Resolution{}, err
				}
			}
			if shown, changed := joined.Changed(); changed {
				s.show(shown)
			}
			if joined.Restarts() {
				clarifyFlow.StartWait(resolvePortFor(s), joined.Card())
			}
			if ix.Kind == proto.IxElicitation && !s.elicitationReachable(ix) {
				_ = s.resolve(ix.ID, proto.Resolution{Dismiss: true})
			}
			if registered != nil {
				registered(joined.Card())
			}
			// Resumable node cards reconnect through reporter-less interaction.create requests; MCP elicitation cards
			// are not resumable, so this branch never has a wait reporter to restore.
			return s.await(ctx, joined.Card())
		}
		if ix.Resumable {
			rec, err := s.recordedInteractionOccurrence(ctx, ix)
			if err != nil {
				return proto.Resolution{}, err
			}
			if rec != nil && rec.Status == "pending" {
				restoredHandoff = &rec.Interaction
			}
			status, r, ended := s.outcome(ix.ID)
			if ended {
				return r, nil
			}
			again = status == "pending"
		}
	}
	if ix.Kind == proto.IxElicitation && !s.elicitationReachable(ix) {
		return proto.Resolution{Dismiss: true}, nil
	}
	if !again && restoredHandoff == nil {
		if burst := s.cardBurstTracker().Observe(s.cardBurstScope(ctx, ix), ix); burst.Tripped() {
			if res, ok := burst.FailClosedResolution(ix); ok {
				s.noteCardBurstTripped(ix, burst)
				if prepared != nil {
					prepared.Refused(res)
				}
				releaseAdmission()
				return res, nil
			}
		} else if note := burst.CoalesceNote(); note != "" {
			ix.Reason = strings.TrimSpace(ix.Reason + " " + note)
		}
	}
	if !again && prepared != nil && !prepared.OneShot() && prepared.Operation().Durable != nil {
		if durable, ok := s.approvalDurable().PersistTracked(ctx, ix, prepared.Operation(), s.physicalAliases); ok {
			prepared.Persisted(durable)
			ix.Resumable = true
		}
	}
	request, _ := ctx.Value(nativeCodexCardKey{}).(*cardbook.NativeRequest)
	draft := cardbook.NewDraft(ix, time.Now().UTC()).Prepared(prepared).SeenFor(seenTTL).Native(request)
	if restoredHandoff != nil {
		ix = draft.HandedOver(*restoredHandoff).Interaction()
	}
	handed := draft.Owners()
	native := screencard.NativePermission(ix)
	var screenRows map[string]*proto.Session
	if native {
		list, _ := s.nodeSessions(ix.MachineID, nil, false)
		screenRows = screencard.SessionIndex(list)
	}
	placed := s.fleet.cards.Register(draft, func(old proto.Interaction) bool {
		if !native {
			return old.SessionID == ix.SessionID
		}
		return screencard.CoversApproval(ix, old, screen.NativeCodexApproval(old.Screen), screenRows)
	})
	releaseAdmission()
	p := placed.Card()
	if old := placed.Replaced(); old != nil {
		_ = resolveFlow.Publish(resolvePortFor(s), old, "cancelled")
	}
	for _, old := range placed.Dropped() { // as a Codex card withdraws a screen card
		s.finishScreen(old)
	}
	if handed {
		s.show(ix)
	} else if again {
		// A card the history has as pending and this manager does not hold was left by a manager that restarted: its
		// node may claim it before the hub's handshake restores the others (restoreInteractions), so it finds its route
		// here too (restoreRoute), or the assistant goes on deciding on it (resumeDelegations). Any other is only shown
		// again, as before.
		if !s.restoreRoute(ctx, ix) && !s.resumeDelegations(ctx, ix) {
			s.show(ix)
		}
	} else {
		s.record(ix)
		s.announce(ix)
	}
	if prepared != nil {
		clarifyFlow.StartWait(resolvePortFor(s), p)
	}
	if registered != nil {
		registered(p)
	}
	mcpdedup.ReportCodeApproval(ctx, ix)
	if prepared != nil && prepared.OneShot() && !s.fleetOn() {
		s.publish(context.WithoutCancel(ctx))
		defer s.publish(context.WithoutCancel(ctx))
	}
	approvaldurable.NotifyOnRegistered(ctx)
	resume := mcpwaitreport.PushInteraction(ctx, ix)
	defer resume()
	return s.await(ctx, p)
}

var errAwaitRetry = errors.New("interaction answer claim was released")

// await blocks on a registered interaction. When ctx ends — the node's connection is gone — a resumable
// interaction stays pending for its hook to claim again. A rejected owner
// decision releases only its temporary claim; the waiter then arbitrates again.
func (s *Service) await(ctx context.Context, p *cardbook.Card) (proto.Resolution, error) {
	for {
		r, err := s.awaitOnce(ctx, p)
		if !errors.Is(err, errAwaitRetry) {
			return r, err
		}
	}
}

func (s *Service) awaitOnce(ctx context.Context, card *cardbook.Card) (proto.Resolution, error) {
	wait, err := s.fleet.cards.Await(card)
	if err != nil {
		return proto.Resolution{}, err
	}
	if wait.Prepared() {
		return resolveFlow.Await(resolvePortFor(s), ctx, card, false)
	}
	answered := func() (proto.Resolution, error) {
		r, _ := s.fleet.cards.Answered(card)
		s.finishPending(card)
		return r, nil
	}
	timer := newDeadlineTimer(wait.Expiry())
	defer func() { timer.Stop() }()
	status := "cancelled"
awaitLoop:
	for {
		select {
		case <-wait.Resolved():
			return answered()
		case r := <-wait.Answer():
			s.finishPending(card)
			return r, nil
		case <-wait.Moved():
			timer.Stop()
			timer = newDeadlineTimer(s.fleet.cards.Expiry(card))
		case <-timer.C:
			status = "expired"
			break awaitLoop
		case <-wait.Saved():
			return proto.Resolution{}, errAwaitRetry
		case <-ctx.Done():
			break awaitLoop
		}
	}
	left := s.fleet.cards.Leave(card, status == "expired", s.cardGrace())
	switch left.Left() {
	case cardbook.LeftSaving:
		if retry, err := left.Wait(); retry {
			return proto.Resolution{}, errAwaitRetry
		} else if err != nil {
			return proto.Resolution{}, err
		}
		<-wait.Resolved()
		return answered()
	case cardbook.LeftFailed:
		return proto.Resolution{}, left.Err()
	case cardbook.LeftAnswered:
		<-wait.Resolved()
		return answered()
	case cardbook.LeftEnded:
		return proto.Resolution{Dismiss: true, Reason: dismissedReason(status)}, nil
	case cardbook.LeftReplaced:
		return proto.Resolution{Dismiss: true, Reason: proto.DismissedCleared}, nil
	case cardbook.LeftPending:
		return proto.Resolution{Dismiss: true, Reason: "owner-action proposal remains pending"}, nil
	case cardbook.LeftOrphaned:
		return proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn}, nil
	}
	ix := left.Card()
	if status == "expired" && ownerOnlyTimedCard(ix) {
		s.noteOwnerActionCardExpired(ix)
	}
	s.recordEndBy(ix.ID, status, cardanswer.EndedBy(status, nil), nil)
	// Why nobody answered it, so that whoever waits on it never takes the end for the user's decline: its time ran out,
	// or the one waiting went away first.
	r := proto.Resolution{Dismiss: true, Reason: dismissedReason(status)}
	s.observeRecoveryCard(context.WithoutCancel(ctx), ix, status, r, time.Time{})
	s.finishPending(card)
	return r, nil
}

// newDeadlineTimer fires at at; never when that is zero.
func newDeadlineTimer(at time.Time) *time.Timer {
	timer := time.NewTimer(time.Until(at))
	if at.IsZero() {
		timer.Stop()
	}
	return timer
}

// cardGrace keeps a card whose hook went away, a little longer than hooks keep reconnecting.
func (s *Service) cardGrace() cardbook.Grace { return s.cardGraceEnding("cancelled") }

// cardGraceOf is cardGrace, but for a settings card: that one has no hook, and waits for the owner to its deadline.
func (s *Service) cardGraceOf(ix proto.Interaction) cardbook.Grace {
	if outboundSettingsCard(ix) {
		return s.cardGraceEnding("expired").ToExpiry()
	}
	return s.cardGrace()
}

func (s *Service) cardGraceEnding(status string) cardbook.Grace {
	return cardbook.NewGrace(resumeGrace, func(card *cardbook.Card, ix proto.Interaction) {
		s.recordEnd(ix.ID, status, nil)
		s.observeRecoveryCard(context.Background(), ix, status, proto.Resolution{Dismiss: true, Reason: dismissedReason(status)}, time.Time{})
		s.finishPending(card)
	})
}

// dismissedReason is the Reason of the Dismiss await hands back for a card that ended with status (its history's)
// without an answer: its time ran out (expired), or the one waiting went away first (cancelled: withdrawn).
func dismissedReason(status string) string { return fleetstate.DismissedReason(status) }

// checkRecordedInteractionOccurrence keeps a runtime's reused id from taking
// an earlier operation's pending state or answer. Ordinary zero creation times
// retain the legacy id-only resume behavior. Detachable original replays use
// exact call identity, and a late approval still never becomes permission to
// replay that original hook.
func (s *Service) checkRecordedInteractionOccurrence(ctx context.Context, ix proto.Interaction) error {
	_, err := s.recordedInteractionOccurrence(ctx, ix)
	return err
}

func (s *Service) recordedInteractionOccurrence(ctx context.Context, ix proto.Interaction) (*db.InteractionRecord, error) {
	recorder, ok := s.store().(interactionRecorder)
	if !ok {
		return nil, nil
	}
	return askround.RecordedInteraction(ctx, recorder, ix, historyTimeout)
}

// checkRememberedInteractionOccurrence keeps an Always rule for a new request
// from resolving an older pending card with the same ID. A matching live card
// is the occurrence to answer; otherwise durable history makes the same check.
func (s *Service) checkRememberedInteractionOccurrence(ctx context.Context, ix proto.Interaction) error {
	if v, ok := s.fleet.cards.View(ix.ID); ok {
		if (ix.Detachable || !ix.CreatedAt.IsZero()) && !askround.SameOccurrence(ix, v.Ix()) {
			return fmt.Errorf("%w: %s", errInteractionIDReused, ix.ID)
		}
		return nil
	}
	return s.checkRecordedInteractionOccurrence(ctx, ix)
}

// outcome reports how a resumable interaction no longer pending here ended: the answer given before its hook could
// read it (the manager or node restarted right then), or a dismiss when it was cancelled or expired. status is the
// history's ("pending": recorded, never ended).
func (s *Service) outcome(id string) (status string, r proto.Resolution, ended bool) {
	st := s.fleetStore()
	if st == nil {
		return "", proto.Resolution{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), historyTimeout)
	defer cancel()
	status, res, err := st.InteractionOutcome(ctx, id)
	return fleetstate.StoredOutcome(status, res, err)
}

// historyTimeout bounds each interaction history read or write. They run before the apps see a new card and before
// a hook hears its answer, so a slow or locked database must not hold either back for longer than this.
var historyTimeout = 5 * time.Second

// record / recordEnd keep the interaction history in the database (best effort, within historyTimeout).
func (s *Service) record(ix proto.Interaction) {
	st := s.fleetStore()
	if st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), historyTimeout)
	defer cancel()
	if err := st.InsertInteraction(ctx, ix); err != nil {
		s.logf("record interaction: %v", err)
	}
}

func (s *Service) recordEnd(id, status string, r *proto.Resolution) {
	if err := s.recordEndStrict(id, status, r); err != nil {
		s.logf("record interaction outcome: %v", err)
	}
}

// recordEndBy is recordEnd that keeps who or what ended the card (interactions.ended_by, db.EndedBy*): by, or when by
// is empty, what its status and its answer tell (endedByOf).
func (s *Service) recordEndBy(id, status, by string, r *proto.Resolution) {
	if by == "" {
		by = endedByOf(status, r)
	}
	if err := s.recordEndStrictBy(id, status, by, r); err != nil {
		s.logf("record interaction outcome: %v", err)
	}
}

func (s *Service) recordEndStrict(id, status string, r *proto.Resolution) error {
	return s.recordEndStrictBy(id, status, endedByOf(status, r), r)
}

func (s *Service) recordEndStrictBy(id, status, by string, r *proto.Resolution) error {
	st := s.fleetStore()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(db.WithEndedBy(context.Background(), by), historyTimeout)
	defer cancel()
	return st.FinishInteraction(ctx, id, status, r)
}

// recordEndOccurrenceStrict requires a durable terminal record for this exact
// occurrence. A different pending occurrence under the same ID is left alone
// and keeps the journal undelivered; once that occurrence is terminal, its row
// itself prevents the older original from replaying through an Always rule.
func (s *Service) recordEndOccurrenceStrict(ix proto.Interaction, status string, r *proto.Resolution) error {
	return s.recordEndOccurrenceStrictBy(ix, status, endedByOf(status, r), r)
}

func (s *Service) recordEndOccurrenceStrictBy(ix proto.Interaction, status, by string, r *proto.Resolution) error {
	st := s.fleetStore()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(db.WithEndedBy(context.Background(), by), historyTimeout)
	defer cancel()
	matched, currentTerminal, err := st.FinishInteractionOccurrence(ctx, ix, status, r)
	if err != nil {
		return err
	}
	if !matched && !currentTerminal {
		return fmt.Errorf("interaction %s now belongs to a different pending occurrence", ix.ID)
	}
	return nil
}

var errInteractionIDReused = askround.ErrInteractionIDReused

func endedByOf(status string, r *proto.Resolution) string { return cardanswer.EndedBy(status, r) }

// cardanswer.ErrNotPending: the interaction was answered, withdrawn or expired already.
// It is the durable resolve flow's sentinel aliased here so errors.Is keeps identity.

// answeredJustNow is cardanswer.ErrNotPending for a card another answer claimed or that ended unapplied (#1230).
type answeredJustNow struct {
	id, status, code, reason string
	msg                      error
	kept                     proto.Resolution
}

func (e *answeredJustNow) Error() string {
	return fleetview.EndedErrorText(e.msg, e.id, cardanswer.ErrNotPending)
}
func (e *answeredJustNow) Text(l i18n.Lang) string {
	return fleetview.EndedLocalized(l, e.msg, e.id, cardanswer.ErrNotPending)
}
func (e *answeredJustNow) Unwrap() error { return cardanswer.ErrNotPending }

func endStatus(r proto.Resolution) string { return cardanswer.EndStatus(r) }

// resolve answers an interaction. A screen card acts right away and its error comes back (the dialog changed:
// nothing pressed, a new card follows).
func (s *Service) resolve(id string, r proto.Resolution) error {
	return s.resolveRemembered(id, r, true)
}

// interactionExpectation is checked under the same claim lock as resolution.
// Automatic remembered answers carry the whole occurrence because a detachable
// call can be replaced even when its timestamp changes; legacy zero-time
// non-detachable requests retain their old ID-only behavior.
type interactionExpectation struct {
	createdAt          *time.Time
	occurrence         *proto.Interaction
	supervisorDecision bool
	beforeRelease      func()
}

// preparedExpectationMatches adapts a nil-safe occurrence expectation to the
// resolve flow's matcher: nil accepts the current occurrence.
func preparedExpectationMatches(e *interactionExpectation) func(proto.Interaction) bool {
	if e == nil {
		return func(proto.Interaction) bool { return true }
	}
	return e.matches
}

func (e *interactionExpectation) matches(ix proto.Interaction) bool {
	if e == nil {
		return true
	}
	return fleetstate.ExpectationMatches(e.createdAt, e.occurrence, ix, askround.SameOccurrence)
}

// Automatically replayed grants must not write themselves back after a concurrent revocation.
func (s *Service) resolveRemembered(id string, r proto.Resolution, remember bool) error {
	return s.resolveWithStanding(id, r, remember, nil)
}

func (s *Service) resolveRememberedOccurrence(ix proto.Interaction, r proto.Resolution) error {
	return s.resolveAnswerAt(context.Background(), ix.ID, r, false, nil, nil, &interactionExpectation{occurrence: &ix})
}

func (s *Service) resolveWithStanding(id string, r proto.Resolution, remember bool, authorization *standingResolution) error {
	return s.resolveAnswer(context.Background(), id, r, remember, authorization, nil)
}

// resolveApproved is resolve for an app's answer the hub relayed, with the device it vouched may approve a hand-off
// card (nil: none). Only this way does a hand-off card take more than a no (secret_handoff.go).
func (s *Service) resolveApproved(ctx context.Context, id string, r proto.Resolution, approver *assistantwire.HandoffApprover) error {
	return s.resolveApprovedAt(ctx, id, r, approver, nil)
}

func (s *Service) resolveApprovedAt(ctx context.Context, id string, r proto.Resolution, approver *assistantwire.HandoffApprover, expected *time.Time) error {
	if ownerSettingsCardID(id) {
		return s.resolveOutboundSettingsCard(ctx, id, r)
	}
	if mine, err := s.sessionReviewResolve(ctx, id, r, approver); mine {
		return err
	}
	v, hasCard := s.fleet.cards.View(id)
	ownerSession := ""
	var engagedRef SessionRef
	var ix proto.Interaction // read here: until the card is claimed, its hold may end and change it (askTick)
	if hasCard {
		ix = v.Ix()
		if v.HasPrepared() && !r.Cancel {
			ownerSession = ix.SessionID
		}
		if !r.Cancel && !r.Dismiss {
			engagedRef = SessionRef{MachineID: ix.MachineID, SessionID: ix.SessionID}
		}
	}
	var expectation *interactionExpectation
	if expected != nil {
		expectation = &interactionExpectation{createdAt: expected}
	}
	if hasCard && ownerActionProposal(ix) {
		err := s.resolveOwnerProposalAt(ctx, ix, r, ownerActionCardProof(ix, "app"), expectation)
		if err == nil && engagedRef.MachineID != "" && engagedRef.SessionID != "" {
			s.recordSessionUserMessage(ctx, engagedRef.MachineID, engagedRef.SessionID)
		}
		return err
	}
	if ownerSession != "" {
		// The web route resolves prepared cards directly instead of through Action;
		// preserve the same owner-activity notification as every other answer path.
		s.ownerHeard(ownerSession)
	}
	err := s.resolveAnswerAt(ctx, id, r, true, nil, approver, expectation)
	if err == nil && engagedRef.MachineID != "" && engagedRef.SessionID != "" {
		s.recordSessionUserMessage(ctx, engagedRef.MachineID, engagedRef.SessionID)
	}
	return err
}

func (s *Service) resolveAnswer(ctx context.Context, id string, r proto.Resolution, remember bool, authorization *standingResolution,
	approver *assistantwire.HandoffApprover) error {
	return s.resolveAnswerAt(ctx, id, r, remember, authorization, approver, nil)
}

func (s *Service) resolveAnswerAt(ctx context.Context, id string, r proto.Resolution, remember bool, authorization *standingResolution,
	approver *assistantwire.HandoffApprover, expected *interactionExpectation) error {
	if ownerSettingsCardID(id) {
		return cardbook.ErrOwnerOutbound
	}
	return s.logicalHistory().LogicalInteractionAnswer(ctx, id, r, func() error {
		return s.resolveActiveAnswer(ctx, id, r, remember, authorization, approver, expected)
	})
}

func (s *Service) resolveActiveAnswer(ctx context.Context, id string, r proto.Resolution, remember bool, authorization *standingResolution,
	approver *assistantwire.HandoffApprover, expected *interactionExpectation) error {
	r.ModeActor = nil // provenance is never taken from an answer body
	// Who answered, for the history (interactions.ended_by): the route the apps answer through says it came from a
	// device (db.WithEndedBy); someone answering for the user, or a kept "Always", says so in the answer itself.
	by := cmpOr(endedByOf("", &r), db.EndedBy(ctx))
	// A manager work card is answered in the manager, not by the stopped agent. Its local dismiss/defer choices remain
	// valid, but an answer that would send text must be refused before the card is claimed and its answer is retried.
	if ix, ok := s.pendingIx(id); ok && ix.ToolName == workCardTool && workResolutionSends(ix, r) {
		if sess, found := s.decoratedSession(ix.MachineID, ix.SessionID); found && stoppedAgent(sess) {
			return &rpc.Error{Code: "agent_stopped", Message: "the agent has stopped and cannot receive this answer"}
		} else if _, code, broken := s.brokenModelSession(ix.MachineID, ix.SessionID); broken && !(code == proto.TurnErrorModelRoute && workResolutionIsContinue(ix, r)) {
			if _, _, canHandoff, _ := s.canHandoffBrokenModel(ctx, ix); !canHandoff {
				return errModelRouteUnavailable
			}
		}
	}
	var questionSourceFacts string
	s.questions.mu.Lock()
	if q := s.questions.m[id]; q != nil {
		questionSourceFacts = q.sourceFacts
	}
	s.questions.mu.Unlock()
	who := cardbook.NewAnswerer(by, expected.matches).On(approver).Knowing(questionSourceFacts).Standing(authorization != nil).
		Supervising(expected != nil && expected.supervisorDecision).Saving(durableQuestion)
	got := s.fleet.cards.Answer(ctx, id, r, who, cardSessions{s}, nativeCardStore{s})
	p, ix := got.Card(), got.Interaction()
	switch got.Outcome() {
	case cardbook.AnswerGone:
		return fmt.Errorf("interaction %s is %w", id, cardanswer.ErrNotPending)
	case cardbook.AnswerRefused:
		return got.Err()
	case cardbook.AnswerPrepared:
		if err := cardanswer.ValidateDecision(ix, r); err != nil {
			return err
		}
		return resolveFlow.AnswerPrepared(resolvePortFor(s), ctx, p, r, remember, authorization != nil, expected.matches)
	case cardbook.AnswerSaving:
		if retry, err := got.Wait(); retry {
			return errOwnerActionConflict
		} else if err != nil {
			return err
		}
		return fmt.Errorf("interaction %s is %w", id, cardanswer.ErrNotPending)
	case cardbook.AnswerSecond:
		kept, _ := got.First()
		return &answeredJustNow{id: id, status: endStatus(kept), kept: kept}
	case cardbook.AnswerQueued:
		if got.Deliver() {
			go s.deliverCodexAnswer(context.WithoutCancel(ctx), p, got.Answer(), by)
		}
		return got.Err()
	case cardbook.AnswerSkipped:
		expected.attribute()
		for _, old := range got.Older() {
			gone := s.fleet.cards.Interaction(old)
			if err := s.recordEndOccurrenceStrictBy(gone, "cancelled", db.EndedByCleared, nil); err != nil {
				s.logf("retire older card for skipped Codex question: %v", err)
			}
			s.finished(old)
		}
		skipped := got.Answer()
		s.notifyCodexSettled(p, ix, "cancelled", by, &skipped)
		return nil
	}
	r = got.Answer()
	if ix.ToolName == proto.SecretHandoffTool {
		// Before anyone hears of the answer: the hand-off reads who approved it once its wait is over.
		s.noteHandoffClaim(id, r, approver)
	}
	status := endStatus(r)
	// Everyone told of the answer (the channels, the task feeds) gets its secret fields masked, as the history keeps them;
	// only the one waiting on the card (p.local, p.done) gets what was typed into them.
	told := redacted(ix, r)
	workCommitted := false
	local, isLocal := got.Local(ctx)
	if !isLocal && ix.ToolName == workCardTool && workResolutionSends(ix, r) {
		_, err := s.workAnswerCommit(ctx, id, r, func() error {
			err := s.writeQuestionOutcome(ix, status, by, told)
			workCommitted = err == nil
			return err
		})
		if err != nil {
			s.fleet.cards.ReleaseProposal(p, err)
			s.show(ix)
			s.interactionResolvedSoon(context.Background(), InteractionResolved{Interaction: ix, Resolution: told, Status: "failed"})
			return err
		}
	}
	if isLocal {
		err := local()
		if err != nil {
			status = "failed"
			if s.fleet.cards.IsCurrent(p) { // a Codex card the node could not answer is open again (codexPending): it is not over
				s.interactionResolvedSoon(context.Background(), InteractionResolved{Interaction: ix, Resolution: told, Status: status})
				return err
			}
		} else {
			s.channelsEnded(ix, &told)
		}
		// What was typed into a terminal may be a password: the history keeps that something was, not what.
		kept := told
		if kept.Text != "" {
			kept.Text = redactedValue
		}
		if err := s.recordEndOccurrenceStrictBy(ix, status, by, &kept); err != nil {
			s.logf("record local interaction occurrence outcome: %v", err)
		}
		s.cardBurstTracker().OnResolved(s.cardBurstScope(ctx, ix), ix, told, status)
		s.finished(p)
		s.interactionResolvedSoon(context.Background(), InteractionResolved{Interaction: ix, Resolution: told, Status: status})
		return err
	}
	if authorization != nil {
		if err := s.persistStandingInteraction(p, ix, told, authorization); err != nil {
			return err
		}
	} else if workCommitted {
		s.fleet.cards.Saved(p, nil)
	} else if durableQuestion(ix) {
		if err := s.persistQuestion(p, ix, status, told); err != nil {
			return err
		}
	} else {
		s.recordEndBy(id, status, by, &told)
	}
	s.channelsEnded(ix, &told)
	if ownerOnlyTimedCard(ix) {
		s.clearOwnerActionCardWait(ix)
	}
	s.cardBurstTracker().OnResolved(s.cardBurstScope(ctx, ix), ix, told, status)
	s.interactionResolvedSoon(context.Background(), InteractionResolved{Interaction: ix, Resolution: told, Status: status})
	if remember {
		s.keepAlways(ix, r) // kept before the hook hears: its next card may follow at once
	}
	expected.attribute()
	s.fleet.cards.Deliver(p, r)
	s.finishPending(p)
	return nil
}

// channelsEnded tells the channels a card is over: r is how it was answered, or that it was put away (nil: withdrawn,
// expired, or over after the answer that was told already).
func (s *Service) channelsEnded(ix proto.Interaction, r *proto.Resolution) {
	if f := s.fleetEnded; f != nil {
		f(ix, r)
	}
	s.InteractionEnded(context.Background(), InteractionEnded{Interaction: ix, Resolution: r})
}

const redactedValue = cardanswer.RedactedValue

func redacted(ix proto.Interaction, r proto.Resolution) proto.Resolution {
	return cardanswer.Redacted(ix, r)
}

// hasSecretField: ix asks for something the history redacts (a password).
func hasSecretField(ix proto.Interaction) bool { return cardpolicy.HasSecretField(ix) }

func (s *Service) finishLogicalInteractionRoute(id string) {
	if id == "" {
		return
	}
	if routes, ok := s.store().(logicalhistory.LogicalInteractionStore); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = routes.FinishConversationInteraction(ctx, id)
		cancel()
	}
}

// Remove only the caller's occurrence, never a same-ID replacement.
func (s *Service) finishPending(card *cardbook.Card) {
	if s.fleet.cards.Take(card) {
		s.finishTaken(card)
	}
}

func (s *Service) finishTaken(card *cardbook.Card) {
	ix := s.fleet.cards.Interaction(card)
	s.finishLogicalInteractionRoute(ix.ID)
	s.finished(card)
}

// finishInteraction is for lifecycle callers that genuinely have only an ID.
// Occurrence-holding waiters and finalizers use finishPending instead.
func (s *Service) finishInteraction(id string) {
	s.finishLogicalInteractionRoute(id)
	if card := s.fleet.cards.TakeID(id); card != nil {
		s.finished(card)
	}
}

// finished tells everyone an interaction, already out of the pending set, is over.
func (s *Service) finished(card *cardbook.Card) {
	s.taskPlanApproval()
	// Freeze this exact occurrence (answers copied); Complete is lock-free.
	ix, snap := s.fleet.cards.Ended(card)
	completion := snap.Complete()
	done, how, resyncScreen := completion.Resolved(), completion.Dismiss(), completion.ResyncScreen()
	go s.urgentcall().CardDone(ix.ID) // a call about it stops ringing (urgentcall/urgent_call_loop.go)
	if how != nil && s.askLaterSpokeOf(ix.ID) {
		// Asked without waiting, and the owner wrote in the conversation meanwhile: it makes no to-do (ask_later.go).
		how.Reason = proto.DismissedInChat
	}
	s.channelsEnded(ix, how)
	// An owner answer or an expiry ends the ask. A replacement (the hook card after the terminal dialog) leaves the
	// ring, so the successor does not ring again.
	if completion.Claimed() || completion.Expired() || completion.AnsweredBy() != "" {
		s.ownerQuestions.Clear(ix)
	}
	s.cardBurstTracker().OnFinished(ix.ID)
	if v, ok := s.cardAsks.Load(ix.ID); ok {
		if src, _ := v.(string); src == cardOwnerTurnQuestion || src == cardAgentCardsToOwner {
			s.cardAsks.Delete(ix.ID)
		}
	}
	// the app marks a question the assistant answered, and why (docs/assistant/assistant.md)
	s.tellResolved(done)
	s.publishSessions(ix.MachineID)
	s.cardStateChanged(ix)
	if resyncScreen {
		if completion.Expired() { // the owner had an expired card: so has its terminal dialog's card (#38697). After a terminal answer that dialog can be a new one
			s.fleet.cards.ExpireOwned(ix, time.Now())
		}
		s.syncScreenAfterHookExpiry(ix.MachineID, ix.SessionID)
	}
}

// The hub treats omissions from a reconnect inventory as resolutions. Order the read and the
// write together so a delayed snapshot cannot remove a new card or restore a withdrawn one.
func (s *Service) tellPendingInteractions(ctx context.Context) {
	s.fleet.cardTell.Lock()
	defer s.fleet.cardTell.Unlock()
	s.fleet.cardEnd.Lock()
	defer s.fleet.cardEnd.Unlock()
	s.hub.Tell(assistantwire.EventFleetInteractions, fleetinventory.TellCards(s.pendingDisplayInteractions(ctx)))
}

func (s *Service) tellResolved(done assistantwire.FleetResolved) {
	s.fleet.cardEnd.Lock()
	defer s.fleet.cardEnd.Unlock()
	s.hub.Tell(assistantwire.EventFleetResolved, done)
}

// pendingInteractions is the authoritative pending inventory for transport and lifecycle operations.
// Visibility projections must never remove cards from reconnect snapshots.
func (s *Service) pendingInteractions() []proto.Interaction {
	out, _ := s.pendingCards()
	return out
}

// pendingCardsSnapshot captures one atomic read-only view of active cards for
// authoritative inventory and ambient visibility projections.
func (s *Service) pendingCardsSnapshot() ([]proto.Interaction, map[string]bool, map[string]time.Time) {
	views := s.fleet.cards.Views()
	reviewCards, _ := s.sessionReviewInteractions(context.Background())
	return fleetstate.BuildPendingCardsSnapshot(views, reviewCards, sessionReviewTool, s.withTask)
}

// pendingCards is pendingInteractions and, read with them, the ids of those that are the user's (pending.told).
func (s *Service) pendingCards() ([]proto.Interaction, map[string]bool) {
	out, told, _ := s.pendingCardsSnapshot()
	return out, told
}

// visiblePendingCards is the ambient projection, never the authoritative transport inventory.
func (s *Service) visiblePendingCards(opts ...inventoryOption) ([]proto.Interaction, map[string]bool) {
	out, told, receivedAt := s.pendingCardsSnapshot()
	return fleetstate.VisiblePendingCards(out, told, s.supersededCutoffs(opts...), receivedAt, s.canonical, s.directoryHiddenSession)
}

func (s *Service) visiblePendingInteractions() []proto.Interaction {
	out, _ := s.visiblePendingCards()
	return out
}

// refreshPendingCards replays actionable state after session visibility changes.
// It neither marks a card as told nor sends pushes or delegates it again. The cards
// are copies, told through tellCard without their lock: a write
// that stalls on the hub's connection must not hold up pendingIx or resolve, and
// tellCard tells a card that ended meanwhile ended again, so none is resurrected.
func (s *Service) refreshPendingCards() {
	for _, ix := range fleetstate.UnclaimedDisplayCards(s.fleet.cards.Views(), true) {
		s.tellCard(s.withTask(ix))
	}
}

// pendingOf are the pending interactions of the sessions in want (by computer, the session ids), by computer and
// session, as they are held, in no order: without the task each agent works for (withTask), which a to-do's view
// does not read. Claimed cards are skipped; fleetinventory.FileCards files the rest for the task views, a folded
// sub-agent's or side session's card under the rows it folds under too, read outside the cards' lock, so to-do projections
// see supervisor-held child cards.
func (s *Service) pendingOf(want map[string]map[string]bool) map[[2]string][]proto.Interaction {
	if len(want) == 0 {
		return map[[2]string][]proto.Interaction{}
	}
	return fleetinventory.FileCards(fleetstate.UnclaimedDisplayCards(s.fleet.cards.Views(), false), want, s.canonical, s.foldPlacement)
}

// heldOnlySessions snapshots unclaimed cards before projecting the sessions held only by a supervisor or assistant.
func (s *Service) heldOnlySessions() map[[2]string]bool {
	return fleetinventory.HeldOnlySessions(fleetstate.UnclaimedRawCards(s.fleet.cards.Views()), s.canonical, s.foldPlacement)
}

// cardStateChanged refreshes todo views and the direction tree when a card is routed, escalated, or resolved, even if
// the machine's serialized session list did not change (for example, flipping Delegating on a pending card or updating
// a cross-machine folded sub-agent's card).
func (s *Service) cardStateChanged(ix proto.Interaction) {
	mid := s.canonical(ix.MachineID)
	underMid, under, _, _ := s.foldedUnderWithMachine(mid, ix.SessionID)
	if under == "" && ix.FoldedUnder != "" {
		under, underMid = ix.FoldedUnder, ix.FoldedUnderMachineID
	}
	notify := func(machine string) {
		if machine == "" {
			return
		}
		s.todoRunsChanged(machine, true)
	}
	notify(mid)
	if under != "" {
		parentMid := s.canonical(cmp.Or(underMid, mid))
		if parentMid != mid {
			notify(parentMid)
		}
	}
}

// pendingIx is one pending interaction; false when it is not pending.
func (s *Service) pendingIx(id string) (proto.Interaction, bool) {
	if v, ok := s.fleet.cards.View(id); ok {
		return v.Display(), true
	}
	return proto.Interaction{}, false
}

func (s *Service) expireLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	_, _ = s.archivedListed(ctx, "", nil, 0) // reads the archive ledger: a stored card of an archived session then ends at the first look
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.retrySeen(ctx)                // a database that failed when the manager started
		s.republishFinished(time.Now()) // Just finished rows whose window ended (#9751)
		for _, m := range s.fleet.cards.TerminalMachines() {
			s.syncPlanInteractions(m) // also converge after a lost rev/status event
		}
		s.expireLocalInteractions(time.Now())
		_, _ = s.archivedListed(ctx, "", nil, 0) // reads the archive ledger when the start could not
		s.endDepartedCodexQuestions("")          // also after a restart, and after an end that could not be saved
		s.questionTimeoutTick(time.Now())        // Agents' questions nobody answered in time go on (ask_timeout.go)
	}
}

// expireLocalInteractions finishes local cards whose deadlines have passed.
// The tick supplies one cutoff for the whole pass.
func (s *Service) expireLocalInteractions(now time.Time) {
	withdrawn, expired, terminals := s.fleet.cards.ExpireLocal(now)
	for at := range s.fleet.cards.Screens().Due(terminals, now) {
		s.syncScreenAfterHookExpiry(at[0], at[1]) // the row can stay as it is while its dialog goes (screencard.Look)
	}
	for _, card := range withdrawn {
		s.finishScreen(card)
	}
	for _, card := range expired {
		if !s.fleet.cards.NativeQuestion(card) {
			s.finishPending(card)
			continue
		}
		// Serialize expiry with the first save and retry a refused end on the next tick.
		release := s.fleet.codexTurn.Take()
		ended := s.fleet.cards.EndNative(card, codexq.Expired(), nativeCardStore{s})
		release()
		if ended {
			s.finishTaken(card)
		}
	}
}

// errReservedCard: a card from a node (a hook, a runtime, a daemon, a Codex list) or an extension may not pass for the
// password card, the hand-off card, an approval-display identity or a command-input card: only the assistant's
// secret_run tool makes the first (secret_run.go), only the manager's Agent start the second, display identity is
// manager-owned, and only a node's own card list the fourth (fleet_ix_command.go).
var errReservedCard = errors.New("the tool names " + proto.SecretRunTool + ", " + proto.SecretHandoffTool + " and " +
	proto.CommandInputTool + ", and approval display IDs, are reserved for manager-owned cards")

// reservedCard: ix calls itself the password card, the hand-off card, a command-input card, or an
// authoritative operation inside the display-copy ID namespace. The universal rule lives in the durable
// approval package; the host-specific settings/tone/appointment card prefixes are composed here.
func reservedCard(ix proto.Interaction) bool {
	return approvaldurable.ReservedCard(ix) || ownerSettingsCardID(ix.ID)
}

// askHub is fleet.ask: a card one of the hub's own features asks (a mail send, Cua's apps, persona_settings),
// waited for like a hook's.
func (s *Service) askHub(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	if reservedCard(ix) {
		return proto.Resolution{}, errReservedCard
	}
	// Only the manager's own tools can attach sender options, question evidence, or voice-lint metadata.
	ix.SenderOptions, ix.DefaultSender, ix.ContextView = nil, "", nil
	outboundvoice.ScrubIngress(&ix)
	ix = ix.WithoutQuestionBodies()
	if ix.ID == "" {
		ix.ID = "ix_" + randomHex(6)
	}
	if ix.CreatedAt.IsZero() {
		ix.CreatedAt = time.Now().UTC()
	}
	if m, ok := s.fleetMachine(ix.MachineID); ok {
		ix.MachineID = m.ID
	}
	// A group turn always needs its own device answer. Do not consume
	// remembered grants or run the manager's autonomous policy for it.
	if ix.ToolName == "collab_send" && ix.Private && ix.DecisionClass == proto.DecisionInPerson && ix.SessionID == "" && ix.MachineID == "" {
		return s.waitInteraction(ctx, s.ownCard(ctx, ix))
	}
	if ix.Kind == proto.IxPermission && !ix.OwnerProposal && len(ix.ToolInput) > 0 {
		if answer, planned, err := ownercard.PlanCardAnswer(ctx, ix); planned {
			return answer, err
		}
		if book, ok := newOwnerActionBook(s.store()); ok {
			granted, err := book.Consume(ctx, ix.MachineID, ix.SessionID, ix.ToolName, ix.ToolInput)
			if err != nil {
				return proto.Resolution{}, err
			}
			if granted {
				allow := true
				return proto.Resolution{Allow: &allow, Reason: "exact owner-action grant"}, nil
			}
		}
	}
	if r, ok := s.tryAutonomousHubCard(ctx, ix); ok {
		return r, nil
	}
	return s.waitInteraction(ctx, s.ownCard(ctx, ix))
}

// ---- "Always allow in this session" (#2202, docs/assistant/assistant.md "Always allow in this session") ----

// The node names what a card grants (proto.Interaction.AlwaysKeys, only on assistant conversations). The manager
// remembers explicit Always answers and rechecks every later card against the stored keys, including after a
// process restart. Nodes must not cache session grants that would bypass a subsequent revocation (#5867).

// maxAlwaysKeys bounds what one card may name (a file change's paths, a gated command's calls).
const maxAlwaysKeys = 32

// Whether a card's "Always allow" is kept is the manager's word (proto.Interaction.AlwaysHonored, #3590), never a
// node's: the apps offer it only where it is.

// nodeCard is a node's card as the apps get it. On an assistant conversation (assistant) only the manager keeps
// Always (its agent is given no session rule): honored when the manager will remember the keys the card names
// (remembering is a conversation's store), not when it names keys it will not (too many, a card with fields, no store),
// names none (a gated command confirmed whole: nothing narrower to keep, #9075) or is a card of a space that confirms
// (confirms: confirmed each time). Any other node card keeps the apps' own rule (an Agents session's agent keeps it itself). A
// node names no tool for people, and has no say in either: only the manager does, on its own cards and on a node's
// card for one of Persona's own MCP tools (personaToolTitle).
func nodeCard(ix proto.Interaction, remembers, confirms, assistant bool) proto.Interaction {
	ix.AlwaysHonored, ix.ToolTitle, ix.ToolNameTitle = nil, "", ""
	if ix.Kind != proto.IxPermission || ix.SessionID == "" || (len(ix.AlwaysKeys) == 0 && len(ix.FamilyKeys) == 0 && !confirms && !assistant) {
		return ix
	}
	kept := remembers && !confirms && larkfamily.Rememberable(ix, alwaysCard(ix))
	ix.AlwaysHonored = &kept
	return ix
}

// ixInAssistant: ix is a card of one of this manager's assistant conversations (isAssistant), by the working directory
// the node gave it, else the conversation's as the machine lists it.
func (s *Service) ixInAssistant(ctx context.Context, ix proto.Interaction) bool {
	m, ok := s.fleetMachine(ix.MachineID)
	if !ok || ix.SessionID == "" {
		return false
	}
	sess := proto.Session{SessionID: ix.SessionID, Cwd: ix.Cwd}
	if sess.Cwd == "" {
		if c, ok := s.nodeSession(ix.MachineID, ix.SessionID); ok {
			sess = c
		} else if c, ok := s.session(ctx, ix.MachineID, ix.SessionID); ok {
			sess = c
		}
	}
	return fleetIsAssistant(m, sess)
}

func honest(ix proto.Interaction, r proto.Resolution) proto.Resolution {
	return cardanswer.Honest(ix, r)
}

// ownCard is a card the manager asks itself (its tools', the extensions', the hub's persona_settings, ask_user): a
// permission's Always is kept only where the card says what it keeps (AlwaysLabel: the apps a computer may use, LCU's own
// scopes), nowhere else, and the tool gets its name for people when the catalog has one. No card the manager asks itself
// has a computer terminal to hand back to, a question no more than a permission (#23250), so NoHandBack is always set.
func (s *Service) ownCard(ctx context.Context, ix proto.Interaction) proto.Interaction {
	priorReview := ix.RequiresReview
	ix = s.resolveInteractionSessionTitle(ctx, ix)
	ix.LoopPathsVerified, ix.WorkspaceWriteVerified, ix.ReadPathsVerified, ix.ExternalReadVerified = false, false, false, false
	ix.PlanSelfEntered = false
	ix.NoHandBack, ix.ReadOnlyCommand, ix.ReadPathsUnconfirmed, ix.RequiresReview = true, false, false, false // only a node's shell card carries the manager's read-only proof
	if priorReview && ix.IsOutwardCard() {
		ix.RequiresReview = true
	}
	ix.EnforceMessagePreviewReviewFloor()
	if ix.Kind != proto.IxPermission {
		return ix
	}
	if devicecontrol.IsTool(ix.ToolName) && !ix.DecisionClass.Valid() && !secretOrForm(ix) && !ix.OutwardWrite {
		class := devicecontrol.OwnerDecisionClass(ix)
		if !devicecontrol.IsReadOnlyTool(ix.ToolName) {
			class = proto.HigherDecisionClass(class, permissionClass(ix))
		}
		if class.Valid() {
			ix.DecisionClass, ix.OutwardWrite = class, class == proto.DecisionOutward
		}
	}
	kept := strings.TrimSpace(ix.AlwaysLabel) != ""
	ix.AlwaysHonored = &kept
	if ix.ToolTitle == "" {
		ix.ToolTitle = fleetview.ToolTitle(s.lang(ctx), ix.ToolName)
	}
	return ix
}

// permissionNoHandBack reports whether a node permission card has no interactive computer terminal or UI to hand
// back to: headless assistant conversations (Claude -p, Codex app-server, AGY ACP), command-gate approvals
// (Detachable / OutwardWrite), and headless ACP companions (Antigravity, Grok / grok-chat, builtin OpenCode
// companion) where dismiss cancels or denies instead of handing the request back to a terminal.
func (s *Service) permissionNoHandBack(ix proto.Interaction, inAssistant bool) bool {
	if ix.Kind != proto.IxPermission {
		return false
	}
	if inAssistant || ix.Detachable || ix.OutwardWrite {
		return true
	}
	if row, ok := s.nodeSession(ix.MachineID, ix.SessionID); ok {
		if row.PaneID == "" && s.listedAssistant(ix.MachineID, ix.SessionID) {
			return true
		}
		if row.SourceKind == proto.SourceRuntime && row.SourceInstanceID != "" {
			if interactivePermissionRuntimeHost(row.SourceInstanceID) {
				return false
			}
			if headlessPermissionRuntimeInstance(row.SourceInstanceID) {
				return true
			}
			return headlessPermissionAgent(row.Agent) || headlessPermissionAgent(ix.Agent)
		}
		if headlessPermissionAgent(row.Agent) {
			return true
		}
	}
	return headlessPermissionAgent(ix.Agent)
}

// interactivePermissionRuntimeHost reports runtime hosts with a local computer TUI, desktop app, or web UI
// where handing a permission card back (dismiss) lets the user answer it there instead of cancelling the call.
func interactivePermissionRuntimeHost(instanceID string) bool {
	switch instanceID {
	case "paseo", "orca", "cindy", "dsh", "managed-agents":
		return true
	}
	return strings.HasPrefix(instanceID, "opencode-") || strings.HasPrefix(instanceID, "dsh-")
}

// headlessPermissionRuntimeInstance reports runtime instance IDs whose own permission bridge is headless ACP.
func headlessPermissionRuntimeInstance(instanceID string) bool {
	switch instanceID {
	case "agy", "grok", "grok-chat", "opencode", "cursor-acp":
		return true
	}
	return false
}

// headlessPermissionAgent reports agents whose non-hosted permission cards come from a headless ACP companion.
func headlessPermissionAgent(agent string) bool {
	return agent == "agy" || agent == "grok"
}

func alwaysCard(ix proto.Interaction) bool {
	return ix.Kind == proto.IxPermission && ix.SessionID != "" && len(ix.AlwaysKeys) > 0 &&
		len(ix.AlwaysKeys) <= maxAlwaysKeys && len(ix.Fields) == 0
}

type interactionOriginKey struct{}

func withInteractionOrigin(ctx context.Context, origin string) context.Context {
	return context.WithValue(ctx, interactionOriginKey{}, origin)
}

func interactionOrigin(ctx context.Context) string {
	origin, _ := ctx.Value(interactionOriginKey{}).(string)
	return origin
}

// isInboxOrigin checks the node's attested interaction.create origin hint first (covering the
// first-turn window before Start records the origin and transient store errors), then the
// manager's origin book. When failClosed is true, an unreadable origin book is treated as Inbox.
func (s *Service) isInboxOrigin(ctx context.Context, machine, session string, failClosed bool) bool {
	if interactionOrigin(ctx) == OriginInbox {
		return true
	}
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return failClosed
	}
	o := b.m[session]
	if o == nil {
		if parent, _, ok := strings.Cut(session, "@"); ok && parent != "" {
			o = b.m[parent]
		}
	}
	return o != nil && o.Origin == OriginInbox && (o.MachineID == "" || s.sameMachine(machine, o.MachineID))
}

// isWholeBashAlwaysKey reports whether key grants whole-tool Bash ("tool:Bash" or "runtime:<rt>:tool:Bash").
func isWholeBashAlwaysKey(key string) bool {
	if strings.EqualFold(key, "tool:Bash") {
		return true
	}
	if rest, ok := strings.CutPrefix(key, "runtime:"); ok {
		if _, tool, ok := strings.Cut(rest, ":tool:"); ok && strings.EqualFold(tool, "Bash") {
			return true
		}
	}
	return false
}

// isInboxWholeBashAlways reports whether ix asks for a whole-tool Bash session grant on an
// Inbox handling conversation. Inbox turns process untrusted external messages, so a single Always
// click on a benign read command must never auto-approve arbitrary later shell mutations (#15267).
func (s *Service) isInboxWholeBashAlways(ctx context.Context, ix proto.Interaction) bool {
	return slices.ContainsFunc(ix.AlwaysKeys, isWholeBashAlwaysKey) &&
		s.isInboxOrigin(ctx, ix.MachineID, ix.SessionID, true)
}

// alwaysAllowed answers a permission card from the session Always scope or the global command-family scope; the
// Lark send backstop and both-store resolution live in larkfamily (#28424).
func (s *Service) alwaysAllowed(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool) {
	if s.isInboxWholeBashAlways(ctx, ix) {
		return proto.Resolution{}, false
	}
	scope, err := larkfamily.Resolve(ctx, s.fleetStore(), larkfamily.FamilyStoreOf(s.store()), ix, alwaysCard(ix))
	if err != nil {
		s.logf("[%s] always allowed: %v", ix.MachineID, err)
		return proto.Resolution{}, false
	}
	if scope == "" {
		return proto.Resolution{}, false
	}
	s.logf("[%s] %s allowed: %s", ix.MachineID, ix.ToolName, scope)
	yes := true
	return proto.Resolution{Allow: &yes, Always: true, Remembered: true}, true
}

// keepAlways keeps what a card answered with "Always allow" grants, then answers the conversation's other cards
// waiting meanwhile that it covers now (parallel tool calls ask at once). It runs before the hook hears the answer,
// so each database call is bounded by historyTimeout: a grant that cannot be kept is only logged.
func (s *Service) keepAlways(ix proto.Interaction, r proto.Resolution) {
	if r.Allow == nil || !*r.Allow || !r.Always || !larkfamily.Rememberable(ix, alwaysCard(ix)) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), historyTimeout)
	if s.isInboxWholeBashAlways(ctx, ix) || s.ixPolicy(ctx, ix).ConfirmsOutbound() {
		cancel()
		return
	}
	if err := larkfamily.PersistKeep(ctx, s.fleetStore(), larkfamily.FamilyStoreOf(s.store()), ix, alwaysCard(ix)); err != nil {
		s.logf("[%s] keep always: %v", ix.MachineID, err)
	}
	cancel()
	var waiting []proto.Interaction
	for _, v := range s.fleet.cards.Views() {
		w := v.Ix()
		if w.ID != ix.ID && w.SessionID == ix.SessionID && w.MachineID == ix.MachineID &&
			!v.Local() && !v.Codex() && !v.Claimed() && larkfamily.Rememberable(w, alwaysCard(w)) && (w.AlwaysHonored == nil || *w.AlwaysHonored) {
			waiting = append(waiting, w)
		}
	}
	for _, w := range waiting {
		ctx, cancel := context.WithTimeout(context.Background(), historyTimeout)
		if s.ixPolicy(ctx, w).ConfirmsOutbound() {
			cancel()
			continue
		}
		res, ok := s.alwaysAllowed(ctx, w)
		cancel()
		if ok {
			_ = s.resolveRememberedOccurrence(w, res)
		}
	}
}

// ---- a node gone, the manager restarted ----

// NodeDetached: a machine's node connection ended (devices.Options.Detached): the cards waiting on it that cannot be
// claimed again end (resumable ones wait for their hook through the next connection), its list shows it.
func (s *Service) NodeDetached(machine string) {
	s.invalidateDevicesList()
	s.models().InvalidateLauncherListCache(machine)
	s.noteNodeOffline(machine, time.Now())
	if !s.fleetOn() {
		return
	}
	s.cancelMachineInteractions(machine)
	if s.devs != nil && !s.devs.Has(machine) {
		s.pruneRemovedFoldMachines()
	}
	s.sessionsChanged(machine)
	s.directionTreeSessions(DeviceSessions{MachineID: machine}) // a direction's session there now has its computer offline
}

func (s *Service) cancelMachineInteractions(machineID string) {
	cards, unknown := s.fleet.cards.Detach(machineID, time.Now()) // resumable ones wait for their hook to come back (await)
	for _, card := range unknown {
		s.showCodexAnswer(card)
	}
	s.endCards(cards, false, "The computer that owned this approval disconnected; nothing changed.")
}

// endCards ends cards whose session cannot go on, an approval with text for its conversation. A card that ended or was
// replaced since it was selected is left, with the history and the route of the newer one under its ID. record keeps
// the end in the history.
func (s *Service) endCards(cards []*cardbook.Card, record bool, text string) {
	ids := make([]string, len(cards))
	for i, card := range cards {
		ids[i] = s.fleet.cards.Interaction(card).ID
	}
	s.larkModule().AskDetached(ids, resumeGrace, "")
	for _, card := range cards {
		if resolveFlow.EndApproval(resolvePortFor(s), card, cardbook.NewEnding("cancelled", "", text)) || !s.fleet.cards.IsCurrent(card) {
			continue
		}
		if record {
			if err := s.recordEndOccurrenceStrict(s.fleet.cards.Interaction(card), "cancelled", nil); err != nil {
				s.logf("record interaction outcome: %v", err)
			}
		}
		s.finishPending(card)
	}
}

// cancelSessionInteractions withdraws leftover approval gates and pending cards
// for one superseded session on a returning node (node_recovery.go, #14781).
func (s *Service) cancelSessionInteractions(machineID, sessionID string) {
	s.endCards(s.fleet.cards.CardsOf(machineID, sessionID), false, "The superseded Agent was released during node recovery; nothing changed.")
}

// restoreInteractions takes back, as the manager starts, the resumable cards the last one left pending: their hooks
// reconnect through the next node and claim them again (waitInteraction), without a second push; the others it left
// are over (cancelled in the history), and the hub is told so: a hub that took over from the one they were shown by
// does not know them, and an app that resumed its event stream across the switch would keep them up, next to the
// question asked again (#4568). A card that was on its way up to the user finds its route again (restoreRoute); one
// the assistant was deciding on goes on (resumeDelegations). Both before the hub gets the full list (FleetUp).
func (s *Service) restoreInteractions(ctx context.Context) {
	st, ok := s.store().(staleInteractionStore)
	if ok {
		s.fleet.restored.Do(func() { s.restoreStoredInteractions(context.WithoutCancel(ctx), st) })
	}
}

type staleInteractionStore interface {
	ExpireStaleInteractions(context.Context) ([]proto.Interaction, []proto.Interaction, error)
}

func (s *Service) restoreStoredInteractions(ctx context.Context, st staleInteractionStore) {
	store := s.store()
	// Fail-close any durable prepared approvals interrupted mid-execution before
	// ExpireStaleInteractions can mislabel an expired-while-executing card as cancelled.
	s.approvalDurable().ReconcileInterruptedWithAbort(ctx, s.approvalJournalAborted)
	resumable, cancelled, err := func() (out []proto.Interaction, cancelled []proto.Interaction, err error) {
		defer guard(&err) // a test's store may not keep the table
		return st.ExpireStaleInteractions(ctx)
	}()
	if err != nil {
		s.logf("expire stale interactions: %v", err)
		s.retryRestoreInteractionRead(store)
		return
	}
	// The database has now retained exactly the explicitly persistent proposal
	// cards. Cancel only their nonpersistent durable counterparts left by the
	// crashed caller; persistent proposals and recorded grants stay untouched.
	if book, supported := newOwnerActionBook(s.store()); supported {
		if err := book.CancelNonpersistentPending(ctx); err != nil {
			s.logf("reconcile owner-action proposals after restart: %v", err)
		}
	}
	for _, ix := range cancelled {
		s.approvalDurable().FinishExpired(ctx, ix)
		if !s.logicalHistory().LogicalInteractionStillPending(ix.ID, nil) {
			s.finishLogicalInteractionRoute(ix.ID)
		}
		s.tellResolved(assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: ix.CreatedAt})
	}
	if recStore, ok := s.store().(interactionRecorder); ok && len(cancelled) > 0 {
		for _, cancelledIX := range cancelled {
			readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
			rec, err := func() (rec *db.InteractionRecord, err error) {
				defer guard(&err)
				return recStore.InteractionRecord(readCtx, cancelledIX.ID)
			}()
			cancel()
			if err != nil {
				s.logf("read invalidated interaction %s: %v", cancelledIX.ID, err)
				continue
			}
			if rec != nil {
				s.approvals.RecordRestartInvalidation(journalPort(s), ctx, rec.Interaction)
			}
		}
	}
	s.restoreInteractionSnapshots(ctx, store, resumable, false)
}

func (s *Service) restoreInteractionPolicy(ctx context.Context, ix *proto.Interaction) {
	if s.isInboxWholeBashAlways(ctx, *ix) {
		ix.AlwaysKeys = nil
		notKept := false
		ix.AlwaysHonored = &notKept
	}
	if ix.Kind == proto.IxPermission {
		inAssistant := false
		if ix.Cwd != "" {
			inAssistant = s.ixInAssistant(ctx, *ix)
		} else {
			lookupCtx, cancel := context.WithTimeout(ctx, historyTimeout)
			inAssistant = s.ixInAssistant(lookupCtx, *ix)
			cancel()
		}
		if ix.OwnerProposal || ix.Detachable || s.permissionNoHandBack(*ix, inAssistant) {
			ix.NoHandBack = true
		}
	}
}

// resumableInteractionReader is the non-mutating half of startup expiration.
// A retry must never cancel cards created by the current process.
type resumableInteractionReader interface {
	ResumableInteractions(ctx context.Context) ([]proto.Interaction, error)
}

func (s *Service) retryRestoreInteractionRead(store Store) {
	reader, ok := store.(resumableInteractionReader)
	if !ok {
		s.logf("retry restored interactions without a read-only resumable query is unavailable")
		return
	}
	time.AfterFunc(time.Minute, func() {
		if s.runCtx().Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(s.runCtx(), historyTimeout)
		snapshot, err := reader.ResumableInteractions(ctx)
		cancel()
		if err != nil {
			s.logf("read resumable interactions for restore retry: %v", err)
			s.retryRestoreInteractionRead(store)
			return
		}
		s.restoreInteractionSnapshots(s.runCtx(), store, snapshot, true)
	})
}

// restoreInteractionSnapshots installs only rows that are still the same pending
// occurrence. A transient per-row read schedules another snapshot pass, never a
// second ExpireStaleInteractions call: expiring again could cancel cards created
// after startup. The cards' lock keeps each revalidation serialized with journal
// recovery, including on retries.
func (s *Service) restoreInteractionSnapshots(ctx context.Context, store Store, snapshot []proto.Interaction, publish bool) {
	recorder, canValidate := store.(interactionRecorder)
	if !canValidate {
		for _, ix := range snapshot {
			if !s.fleet.cards.Has(ix.ID) {
				s.logf("restore interaction %s without occurrence validation is unavailable", ix.ID)
			}
		}
		return
	}
	var back, retry []proto.Interaction
	handed := map[string]bool{}
	for _, ix := range snapshot {
		s.restoreInteractionPolicy(ctx, &ix)
		var entry approvaldurable.JournalEntry
		if ix.Detachable {
			readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
			var err error
			entry, _, err = s.approvals.Record(journalPort(s), readCtx, ix)
			cancel()
			if err != nil {
				retry = append(retry, ix)
				s.logf("read restored approval journal %s: %v", ix.ID, err)
				continue
			}
		}
		durableSnap, durableErr := s.approvalDurable().ReadForRestore(ctx, store, ix)
		if durableErr != nil {
			retry = append(retry, ix)
			s.logf("read restored durable approval %s: %v", ix.ID, durableErr)
			continue
		}
		releaseAdmission := s.fleet.admissions.Lock(ix.ID)
		from := &storedCard{ctx: ctx, s: s, store: store, recorder: recorder, ix: ix, entry: entry, durable: durableSnap}
		got, err := s.fleet.cards.Restore(ix, from, s.cardGraceOf(ix))
		releaseAdmission()
		switch {
		case errors.Is(err, cardbook.ErrRestoreSkipped):
			s.logf("check skipped restored Codex call: %v", err)
			retry = append(retry, ix)
			continue
		case err != nil:
			s.logf("revalidate restored interaction %s: %v", ix.ID, err)
			retry = append(retry, ix)
			continue
		case got.Closes():
			if err := s.approvalDurable().FinalizeUnrestoredWithAbort(ctx, from.stored, durableSnap, from.closeAs, s.approvalJournalAborted); err != nil {
				retry = append(retry, ix)
				s.logf("finalize unrestored approval %s: %v", ix.ID, err)
			}
			continue
		case got.Card() == nil:
			continue
		case got.Native():
			if publish {
				s.showCodexAnswer(got.Card())
			}
			continue
		}
		card, restored := got.Card(), got.Interaction()
		handed[ix.ID] = s.fleet.cards.Owners(card)
		back = append(back, restored)
		if durableSnap.Found() && !durableSnap.HasJournal() {
			if !from.promote.IsZero() {
				_ = s.updateInteractionDeadline(ctx, restored.ID, restored.CreatedAt, from.promote)
				_ = s.updatePreparedApprovalExpiry(ctx, card, from.promote)
			}
			_ = s.approvals.Start(journalPort(s), ctx, restored, restored.ExpiresAt)
		}
	}
	var unrouted []proto.Interaction
	for _, ix := range back {
		if handed[ix.ID] {
			if publish {
				s.show(ix)
			} else {
				applyRestoredCardReminder(s, ix)
			}
			continue
		}
		if s.restoreRoute(ctx, ix) {
			continue
		}
		if publish {
			// A delayed retry can run after the hub's initial full snapshot. Match
			// an ordinary reconnect: an unrouted restored card must become visible.
			if !s.resumeDelegations(ctx, ix) {
				s.show(ix)
			}
		} else {
			unrouted = append(unrouted, ix)
		}
	}
	if !publish {
		s.resumeDelegations(ctx, unrouted...)
		for _, ix := range unrouted {
			applyRestoredCardReminder(s, ix)
		}
	}
	if len(retry) > 0 {
		time.AfterFunc(time.Minute, func() {
			if s.runCtx().Err() != nil {
				return
			}
			s.restoreInteractionSnapshots(s.runCtx(), store, retry, true)
		})
	}
}

// restoreRoute puts card ix, restored after a restart, back on its way to the supervisor of the task it belongs to:
// the route lived on the pending card only, and the apps got the card back without it. The ladder is derived now, as
// routeAsk does for a new card, so a card whose task is done or already waits for the user stays the user's. The
// supervisor hears of it as any card held with it (signalAsk). Whether the user was told of the card before the
// restart is not kept: a question that may have rung then only goes back on the apps when its time is up, while an
// approval rings (ringAsks). True when it was routed.
func (s *Service) restoreRoute(ctx context.Context, ix proto.Interaction) bool {
	if !ix.Private && s.hardOwnerOnlyDirect(ctx, ix) {
		return false
	}
	if s.restoreOnChain(ctx, ix) {
		return true // a dispatched agent's card climbs its custody chain again (card_route.go)
	}
	if s.activeInternalCard(ix) {
		return s.handNonOwnerCard(ix)
	}
	if !ladderRoutable(ix) {
		return false
	}
	s.supervise.routingMu.Lock()
	defer s.supervise.routingMu.Unlock()
	if s.wasEscalated(ctx, ix) {
		return false
	}
	ladder, todo, home, ok := s.askLadder(ctx, ix)
	if !ok {
		return s.handNonOwnerCard(ix)
	}
	machines := s.askLadderMachines(ctx, ladder, home)
	shown, ok := s.fleet.cards.RouteRestored(ix, todo, cardbook.NewLadder(home, machines, ladder), time.Now())
	if !ok {
		return false
	}
	if ix.Kind == proto.IxScreen {
		// Detaching ended the earlier instance of this dialog. The first
		// explicit escalation after reconnect must still be able to post it.
		s.chans.mu.Lock()
		s.chans.mem.ReopenScreenEnd(ix)
		s.chans.mu.Unlock()
	}
	s.show(shown)
	s.signalAsk(todo, ladder[0], ix, 0)
	return true
}

// storedCard reads one stored card again as it is put back after a restart (cardbook.Restoring).
type storedCard struct {
	ctx      context.Context
	s        *Service
	store    Store
	recorder interactionRecorder
	ix       proto.Interaction
	entry    approvaldurable.JournalEntry
	durable  approvaldurable.RestoreSnapshot

	stored  proto.Interaction // the row, when it is to be closed as closeAs
	closeAs string
	promote time.Time // the deadline its approval was kept with, for the rows that do not have it
}

func (c *storedCard) Pending() (*db.InteractionRecord, bool, error) {
	ctx, cancel := context.WithTimeout(c.ctx, historyTimeout)
	defer cancel()
	rec, err := c.recorder.InteractionRecord(ctx, c.ix.ID)
	if err != nil || rec == nil {
		return nil, false, err
	}
	return rec, rec.Status == "pending" && askround.SameDurableOccurrence(c.ix, rec.Interaction), nil
}

func (c *storedCard) Skipped() (bool, error) {
	return codexq.SkippedCall(c.ctx, c.store, c.ix, historyTimeout)
}

func (c *storedCard) Native(*db.InteractionRecord) *cardbook.Draft {
	return cardbook.NewNodeDraft(c.ix, c.s.answerNodeCard)
}

func (c *storedCard) Hook(rec *db.InteractionRecord) (*cardbook.Draft, bool) {
	ix := c.ix
	detached, keep := c.s.restoredDetached(ix, rec.Interaction, c.entry)
	if !keep {
		return nil, false
	}
	if detached != nil {
		ix.ExpiresAt = rec.Interaction.ExpiresAt
	}
	kept, promote, closeAs := c.s.approvalDurable().RestoreLocked(rec.Interaction, c.durable, func(op approvalops.Operation, deadline time.Time) {
		ix.CanClarify, ix.ExpiresAt, ix.Private = true, deadline, ix.Private || op.Durable.Private()
		detached = cardbook.NewRetained(c.s.runCtx(), op, op.Durable, deadline)
	})
	if !kept {
		c.stored, c.closeAs = rec.Interaction, closeAs
		return nil, true
	}
	c.promote = promote
	d := cardbook.NewDraft(ix, time.Time{}).HandedOver(rec.Interaction)
	if detached != nil {
		d = d.Prepared(detached).Kept(c.s.approvalWindows(), true)
	}
	return d, false
}
