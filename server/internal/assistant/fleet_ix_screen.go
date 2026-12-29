package assistant

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// ---- screen cards ----

// withdrawScreenCards takes exact occurrences before publishing cancellation. Its predicate only reads cached state.
func (s *Service) withdrawScreenCards(row proto.Session, take func(proto.Interaction) bool) int {
	cards := s.fleet.cards.WithdrawScreens(func(ix proto.Interaction) bool {
		return screencard.IsSession(row, ix.SessionID) && s.physicalSameMachine(row.MachineID, ix.MachineID) && (take == nil || take(ix))
	})
	for _, card := range cards {
		s.finishScreen(card)
	}
	return len(cards)
}

func (s *Service) taskScreenStale(ctx context.Context, machine string, row proto.Session, now time.Time) bool {
	if !screencard.IdleTaskWait(row) || idleclose.BlockedAtTaskStartup(row) || !s.todosLoaded() {
		return false // the startup path still requires the node to confirm the stop
	}
	links := s.sessionLinks()
	open, _, _, _, done := links.Row(machine, s.canonical(machine), row, nil)
	var peers []screencard.TaskPeer
	for _, a := range s.doneTaskAgents() {
		peers = append(peers, screencard.NewTaskPeer(a.todo, a.machine, a.session))
	}
	return !open && screencard.StaleTaskWait(row, done, now, taskCloseIdle) &&
		!screencard.ActiveTaskSibling(peers, row, s.physicalSameMachine, s.logicalHistory().NodeSessionNoDB) &&
		s.sessionActivityReason(ctx, machine, row.SessionID, now.Round(0)) == ""
}

// syncScreenAfterHookExpiry checks the session of a card that expired or ended in the terminal: it can stay blocked with no
// new status event. The screen read and the checks for a newer card or user handback are shared with the session-list path.
func (s *Service) syncScreenAfterHookExpiry(machine, session string) {
	if sess, ok := s.nodeSession(machine, session); ok && screencard.Readable(sess) && !screencard.Ended(sess) && !s.agentArchives.snapshot.Archived(machine, sess) {
		s.fleet.cards.Screens().Schedule(machine, sess, s.createScreenInteraction)
	}
}

// A blocked terminal needs a screen card only when no hook covers its dialog.
// Keep the same occurrence through brief Codex history-only observations.
func (s *Service) syncScreenInteractions(machine string, list []proto.Session) {
	gone, read := s.fleet.cards.SyncScreens(cardbook.NewScreenList(machine, list, func(row proto.Session) bool {
		return s.agentArchives.snapshot.Archived(machine, row)
	}, resumeGrace, screenHandedBackFor), time.Now())
	for _, card := range gone {
		s.finishScreen(card)
	}
	for _, row := range read {
		s.fleet.cards.Screens().Schedule(machine, row, s.createScreenInteraction)
	}
}

func (s *Service) createScreenInteraction(machine string, sess proto.Session) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Give native hooks and the Codex approval reader time to claim the dialog.
	if wait := screencard.ProbeDelay(sess.Agent, s.hasHooks(machine, sess), screenCardCodexWait, screenCardHookWait); wait > 0 {
		time.Sleep(wait)
	}
	cur, ok := s.nodeSession(machine, sess.SessionID)
	if !ok || !screencard.CanProbe(cur) || cur.Agent != sess.Agent || s.agentArchives.snapshot.Archived(machine, cur) {
		return
	}
	connected := s.devs.ConnectedAt(machine)
	if cur.Agent == "codex" && !screencard.SameCapture(sess, cur) {
		s.fleet.cards.Screens().Schedule(machine, cur, s.createScreenInteraction)
		return
	}
	observed := s.fleet.cards.ScreenOf(machine, sess.SessionID)
	text, d, owned, err := s.screenDialog(ctx, machine, sess.SessionID)
	if s.screenGone(machine, cur, observed, text, d, err) || err != nil {
		return
	}
	if latest, found := s.nodeSession(machine, cur.SessionID); !found || !screencard.SameCapture(cur, latest) ||
		!screencard.CanProbe(latest) || s.agentArchives.snapshot.Archived(machine, latest) {
		return
	}
	if s.taskScreenStale(ctx, machine, cur, time.Now()) {
		return
	}
	if cur.Agent == "codex" && !owned && screencard.Trim(text) == "" {
		return // An empty capture cannot change an occurrence or consume a hand-back.
	}
	if d == nil && !screencard.Readable(cur) {
		// A pane-less desktop/IDE Claude was probed for its transcript-backed held payload (#25972) and none is
		// present: its ordinary blocked states (end-of-turn question, plugin permission) have their own cards or
		// rows, and must not get an empty screen placeholder here.
		return
	}
	ix := screencard.CleanTitle(screencard.Interaction(machine, cur, text, d, time.Now().UTC()))
	ix.DecisionClass = s.screenDecisionClassFor(ctx, cur, ix)
	var approval *screen.CodexApprovalDialog
	var rows map[string]*proto.Session
	idle := d == nil && screen.LimitAutoContinue(text) // Claude Code waits out its usage limit and goes on by itself
	if cur.Agent == "codex" {
		view := screen.ReadCodex(text)
		idle = idle || view.View == screen.CodexComposer && d == nil
		if view.Approval.Native() && !owned {
			approval = view.Approval
			list, _ := s.nodeSessions(machine, nil, false)
			rows = screencard.SessionIndex(list)
		}
	}
	fresh := func() bool {
		latest, found := s.logicalHistory().NodeSessionNoDB(machine, cur.SessionID)
		return found && screencard.SameCapture(cur, latest) && screencard.CanProbe(latest) &&
			s.devs.ConnectedAt(machine).Equal(connected) && !s.agentArchives.snapshot.Archived(machine, latest)
	}
	reading := cardbook.NewReading(machine, cur, text, d, ix, observed, fresh, resumeGrace).Owned(owned).Idle(idle).Native(approval, rows)
	got := s.fleet.cards.ReadScreen(reading, time.Now(), func(_ context.Context, _ *cardbook.Card, r proto.Resolution) error {
		return s.answerScreen(machine, sess, cur, d, ix, r)
	})
	if old := got.Replaced(); old != nil {
		defer s.finishScreen(old)
	}
	if wait, retry := got.Again(); retry {
		s.retryScreenAfterQuiet(machine, sess.SessionID, wait)
	}
	p := got.Card()
	if p == nil {
		return
	}
	back, told, handed := got.Back(), got.Told(), got.Owners()
	s.record(ix)
	if !s.fleet.cards.IsCurrent(p) {
		return
	}
	if ix.TerminalOnly {
		s.tellApps(ix)
		return
	}
	if back && !told && supervisedScreen(ix) && s.restoreRoute(ctx, ix) {
		return // Reconnecting a terminal must not lose a question held by its supervisor.
	}
	if back || d == nil || handed {
		s.show(ix) // back: pushed before the node's connection ended (#4252); no dialog: the real card rings later (#4450)
		if back {
			go s.channelInteractionBack(ix)
		}
	} else {
		s.announce(ix)
	}
	if d == nil {
		s.fleet.mu.Lock()
		defer s.fleet.mu.Unlock()
		if s.runCtx().Err() == nil {
			s.fleet.upgrades.Add(1)
			go func() {
				defer s.fleet.upgrades.Done()
				s.upgradeScreenCard(machine, sess.SessionID, ix, p)
			}()
		}
	}
}

// answerScreen presses the answer to card ix in the terminal of cur, which showed d when it was read. sess is the row
// the read began with.
func (s *Service) answerScreen(machine string, sess, cur proto.Session, d *screen.Dialog, ix proto.Interaction, r proto.Resolution) error {
	if r.Dismiss {
		return nil
	}
	if ix.TerminalOnly {
		return errCodexTerminalReview
	}
	screens := s.fleet.cards.Screens()
	params, err := screencard.AnswerOn(cur, d, r)
	if err != nil {
		screens.ForgetAnswer(ix.ID, ix.CreatedAt) // nothing pressed: the dialog is the same question still
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = s.nodeCall(ctx, machine, "session.keys", params, nil)
	var re *rpc.Error
	errors.As(err, &re)
	if re != nil && re.Code == screen.PromptChanged {
		// Both revisions and what the node read, from a node that says so (#5538).
		s.logf("[%s] screen card %s: prompt_changed, the node read %s", machine, ix.ID, re.Data)
		screens.ForgetAnswer(ix.ID, ix.CreatedAt)                  // nothing pressed
		screens.Schedule(machine, sess, s.createScreenInteraction) // the card for what is on screen now
		return err
	}
	if m, session, retry := screens.SettleAnswer(ix.ID, ix.CreatedAt, re != nil && re.Code == "codex_read_only", time.Now(), screenAnsweredQuiet); retry {
		s.retryScreenAfterQuiet(m, session, screenAnsweredQuiet)
	}
	if err == nil {
		go s.recheckScreen(machine, sess.SessionID, ix.ID)
		if d != nil && d.Held != nil && d.Held.FromSession != "" && r.Option == d.Held.Deny { // declined: the sender is told (#25941)
			go s.relayOrQueue(context.Background(), d.Held.FromSession, heldDeclined(s.hello(context.Background()).Locale, sess, d.Held.HeldSend))
		}
	}
	return err
}

// screenGone notes one read of row's terminal and takes its card down when the reads up to now say so (screencard.Settle).
// True: nothing else is made of the read.
func (s *Service) screenGone(machine string, row proto.Session, card *cardbook.Card, text string, d *screen.Dialog, err error) bool {
	v := s.fleet.cards.SettleScreen(machine, row, card, text, d, err, time.Now())
	if v.Reason() != "" {
		ix, _ := s.fleet.cards.Withdrawn(card)
		s.larkModule().AskDetached([]string{ix.ID}, screenHandedBackFor, v.Reason())
	}
	if v.Down() != nil {
		s.finishScreen(card)
	}
	return v.Stop()
}

func (s *Service) finishScreen(card *cardbook.Card) {
	ix, reason := s.fleet.cards.Withdrawn(card)
	if err := s.recordEndOccurrenceStrictBy(ix, "cancelled", db.EndedByCleared, &proto.Resolution{Dismiss: true, Reason: reason}); err != nil {
		s.logf("record screen card withdrawal: %v", err)
	}
	s.finishLogicalInteractionRoute(ix.ID)
	s.finished(card)
}

// screenUpgradeEvery: how often, and screenUpgradeFor how long, a screen card made without a dialog it could read
// looks at the screen again (upgradeScreenCard; fleetBook.upgradeEvery / upgradeFor override them).
const screenUpgradeEvery, screenUpgradeFor = 500 * time.Millisecond, 30 * time.Second

// Poll an unreadable placeholder until its dialog appears. Only the original
// occurrence may ring at the deadline. Codex upgrades share the list probe so
// a delayed capture cannot end the card across a gap or a change of turn.
func (s *Service) upgradeScreenCard(machine, session string, ix proto.Interaction, p *cardbook.Card) {
	every, span := cmp.Or(s.fleet.upgradeEvery, screenUpgradeEvery), cmp.Or(s.fleet.upgradeFor, screenUpgradeFor)
	end := time.Now().Add(span)
	runCtx := s.runCtx()
	for {
		timer := time.NewTimer(every)
		select {
		case <-runCtx.Done():
			timer.Stop()
			if !p.Watched() {
				s.ringScreenUpgradeIfDue(ix, p, end)
			}
			return
		case <-timer.C:
		}
		if !s.fleet.cards.IsCurrent(p) {
			return
		}
		cur, ok := s.nodeSession(machine, session)
		if ok && (screencard.Ended(cur) || s.agentArchives.snapshot.Archived(machine, cur)) {
			s.withdrawScreenCards(cur, func(open proto.Interaction) bool { return open.ID == ix.ID && open.CreatedAt.Equal(ix.CreatedAt) })
			return
		}
		if p.Watched() {
			if !ok || cur.Agent != "codex" || !screencard.Readable(cur) ||
				!s.fleet.cards.Screens().Refresh(runCtx, machine, cur, s.createScreenInteraction) {
				continue
			}
			if s.ringScreenUpgradeIfDue(ix, p, end) {
				return
			}
			continue
		}
		if !ok || cur.Status != proto.StatusBlocked {
			return
		}
		ctx, cancel := context.WithTimeout(runCtx, 5*time.Second)
		text, d, owned, err := s.screenDialog(ctx, machine, session)
		cancel()
		if err == nil && (d != nil || owned || screen.LimitAutoContinue(text)) { // a usage-limit wait asks nothing
			if s.fleet.cards.Take(p) {
				s.finishScreen(p)
				if !owned && d != nil {
					s.fleet.cards.Screens().Schedule(machine, cur, s.createScreenInteraction)
				}
			}
			return
		}
		if s.ringScreenUpgradeIfDue(ix, p, end) {
			return
		}
	}
}

// ringScreenUpgradeIfDue finishes an expired polling window, including when cancellation wins the final timer select.
// It reports whether the window is over; only the still-current card that never rang is announced.
func (s *Service) ringScreenUpgradeIfDue(ix proto.Interaction, card *cardbook.Card, end time.Time) bool {
	if time.Now().Before(end) {
		return false
	}
	if cur, ok := s.logicalHistory().NodeSessionNoDB(ix.MachineID, ix.SessionID); ok &&
		(screencard.Ended(cur) || s.agentArchives.snapshot.Archived(ix.MachineID, cur)) {
		s.withdrawScreenCards(cur, func(open proto.Interaction) bool { return open.ID == ix.ID && open.CreatedAt.Equal(ix.CreatedAt) })
		return true
	}
	if now, ring := s.fleet.cards.Ring(card); ring {
		s.announce(now)
	}
	return true
}

// screenRecheck: how often, and screenRecheckFor how long, the screen is looked at again after a screen card's
// answer (recheckScreen).
var screenRecheck, screenRecheckFor = 250 * time.Millisecond, 2 * time.Second

// screenAnsweredQuiet: how long after a screen card's answer the same dialog read off the screen is taken for the
// answered one (its keys not landed yet, herdr still calling the agent blocked), not a new question (#4391).
var screenAnsweredQuiet = 5 * time.Second

// screenHandedBackFor: how long a screen card handed back to the computer is remembered at most (its card's own
// lifetime); a session that stays blocked longer, or a machine that never lists again, does not keep it forever.
const screenHandedBackFor = 24 * time.Hour

func (s *Service) retryScreenAfterQuiet(machine, session string, wait time.Duration) {
	time.AfterFunc(wait, func() {
		if cur, ok := s.nodeSession(machine, session); ok && screencard.Readable(cur) && !screencard.Ended(cur) && !s.agentArchives.snapshot.Archived(machine, cur) {
			s.fleet.cards.Screens().Schedule(machine, cur, s.createScreenInteraction)
		}
	})
}

// recheckScreen: after a screen card's answer the agent may ask again at once (the next question of an
// AskUserQuestion, the next permission) while herdr keeps calling it blocked, so no status change makes that card.
// Look again until a dialog that is not the answered one shows (its card is made), the agent works again (a new
// question then comes with its own change to blocked), or another card is up (#751).
func (s *Service) recheckScreen(machine, session, answered string) {
	for end := time.Now().Add(screenRecheckFor); time.Now().Before(end); {
		time.Sleep(screenRecheck)
		cur, ok := s.nodeSession(machine, session)
		if !ok || cur.Status != proto.StatusBlocked {
			return
		}
		if s.fleet.cards.AnyOf(machine, session) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, d, owned, err := s.screenDialog(ctx, machine, session)
		cancel()
		if err != nil || owned {
			return
		}
		// No dialog (the screen between two) or the answered one (the keys not landed yet): look again.
		if d != nil && "scr_"+machine+"_"+session+"_"+d.Rev != answered {
			s.fleet.cards.Screens().Schedule(machine, cur, s.createScreenInteraction)
			return
		}
	}
}

// screenDialog asks the node for the full prompt and its answer-checked revision.
func (s *Service) screenDialog(ctx context.Context, machine, session string) (string, *screen.Dialog, bool, error) {
	return screencard.ReadDialog(func(out any) error {
		return s.nodeCall(ctx, machine, "session.screen", map[string]any{"session_id": session, "lines": screen.DialogLines, "dialog": true}, out)
	}, func() i18n.Lang { return s.lang(ctx) })
}

// screenCardCodexWait and screenCardHookWait give runtime approval hooks a head start (TestMain shortens them).
var screenCardCodexWait, screenCardHookWait = 3 * time.Second, 1500 * time.Millisecond

// heldDeclined is the notice for the conversation whose message to Agent sess the owner declined on its card (#25941).
func heldDeclined(locale string, sess proto.Session, h dialogwire.HeldSend) relayMsg {
	text := prompts.RenderRelayRefused(prompts.RelayRefused{Language: answerLanguage(locale), Tool: "agent_send", ID: sess.SessionID,
		Title: agentLabel(sess), Code: "owner_declined", Excerpt: clip(oneLine(h.Text), 120)})
	return relayMsg{From: sess.SessionID, FromTitle: agentLabel(sess), Tool: relayRefusedTool, Text: text, At: time.Now().UTC()}
}
