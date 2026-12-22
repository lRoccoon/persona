package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/compactliveness"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Compacting a nearly full Agent before a message goes in (#11137). The assistant's agent_send asks for it
// (sendOpts.CompactIfFull): rather than starting a replacement that knows nothing of the Agent's work, the Agent's own
// runtime compacts its context (Claude Code's and Codex's /compact; a joined Codex's thread/compact/start, which
// sendLocked picks for /compact, codex_remote_compact.go) and the message goes in after it.
//
//   - Decided at delivery: an Agent mid-turn whose context is already nearly full keeps the message here, not in the
//     runtime's own queue (where nothing could come between the turn and the message), and the node looks again once
//     the turn has ended. One that is not nearly full gets the message as before.
//   - Done when the transcript gains a compaction record after the /compact (Claude Code's compact_boundary, a Codex
//     rollout's compacted / context_compacted) and the Agent no longer works: the runtime's own signals, no fixed
//     wait. Failed when the Agent went back to rest without one, wrote an error, never began (compactStartGrace), its
//     terminal went away, or no record came within compactBeforeSendDeadline; the message is then not sent and the
//     refusal says why.
//   - This terminal and Codex path is separate from idle ACP tasks (compactIdleAgyTask).

var (
	// compactBeforeSendDeadline bounds one compaction: a long conversation's summary takes a few minutes at most.
	compactBeforeSendDeadline = 10 * time.Minute
	// compactStartGrace: how long a /compact (whose submission sendLocked has confirmed) may take to show as work or
	// write its record before it counts as not taken. A failure the runtime wrote ends the wait at once.
	compactStartGrace = 3 * time.Minute
	// compactPoll: how often the transcript and the Agent's status are read while it compacts or finishes a turn.
	compactPoll = 500 * time.Millisecond
	// codexComposerWait bounds how long a resumed Codex may take to show its input box before /compact goes in.
	codexComposerWait = 3 * time.Minute
	// codexStartupLook bounds how long a Codex just resumed is watched for its update offer.
	codexStartupLook = 8 * time.Second
	// compactTurnWait bounds how long a message held for a compaction waits for the Agent's turn to end.
	compactTurnWait = 6 * time.Hour
)

const compactGoneTicks = compactliveness.GoneTicks
const compactLiveProbeTimeout = 2 * time.Second

// compactNote is what a send asking for compaction did, for session.send's answer: held behind the turn for a
// compaction (held), or compacted before it went in (done).
type compactNote struct{ held, done bool }

type compactNoteKey struct{}

func withCompactNote(ctx context.Context) (context.Context, *compactNote) {
	c := new(compactNote)
	return context.WithValue(ctx, compactNoteKey{}, c), c
}

func noteCompact(ctx context.Context, held, done bool) {
	if c, ok := ctx.Value(compactNoteKey{}).(*compactNote); ok {
		c.held, c.done = c.held || held, c.done || done
	}
}

type compactPlan = compactliveness.Plan

const (
	compactNo       = compactliveness.PlanNo
	compactThenSend = compactliveness.PlanThenSend
	compactHold     = compactliveness.PlanHold
)

func planCompaction(asked, compactable, busy, full bool) compactPlan {
	return compactliveness.DecidePlan(asked, compactable, busy, full)
}

// compactableRuntime says whether Persona can compact session id with the runtime's own command: Codex on its
// app-server, and Claude Code or Codex in one of Persona's terminals. Otherwise why not, for the log and refusals.
func (n *Node) compactableRuntime(id string) (bool, string) {
	if n.externalCodex(id) || n.codexJoined(id) {
		if _, _, err := n.codexOwner(id); errors.Is(err, errCodexNoOwner) {
			if src, ok := n.codexSource(id); ok && codexDesktopChat(src) {
				// The Codex App's chat: its messages go in as the App's turns (codex_desktop_queue.go), which run no
				// slash command, and the App offers no compaction call: the App compacts on its own.
				return false, "the Codex App runs it, which takes no /compact from Persona"
			}
		}
		return true, ""
	}
	a, ok := n.agent(id)
	if !ok {
		return false, "it does not run in one of Persona's terminals"
	}
	if host.ParsePane(a.PaneID).Kind == host.Botmux {
		return false, "botmux runs it"
	}
	switch a.Agent {
	case "claude", "codex":
		return true, ""
	case "":
		return false, "its runtime is not known"
	}
	return false, a.Agent + " has no compaction Persona can run"
}

// compactBusy reports whether session id is in a turn (working, or held by a dialog inside it) and whether it still
// runs at all.
func (n *Node) compactBusy(id string) (busy, live bool) {
	if n.externalCodex(id) || n.codexJoined(id) {
		if _, t, err := n.codexOwner(id); err == nil {
			return t.status == proto.StatusWorking || t.status == proto.StatusBlocked, true
		}
	}
	a, ok := n.agent(id)
	if !ok {
		return false, false
	}
	return a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked, true
}

// contextUse is session id's context as its transcript says it now: what the latest reply saw and the model's window
// (0 when either is unknown, as after a compaction until the next reply).
func (n *Node) contextUse(id string) (tokens, window int) {
	path := n.transcriptPath(id)
	if path == "" {
		return 0, 0
	}
	st, err := os.Stat(path)
	if err != nil {
		return 0, 0
	}
	m := n.metaNow(path, st)
	if m.contextTokens <= 0 {
		return 0, 0
	}
	return m.contextTokens, n.sessionContextWindow(id, "", nil, m)
}

// sendCompacting is session.send with CompactIfFull: compacted first when nearly full (planCompaction), else n.send.
func (n *Node) sendCompacting(ctx context.Context, id, text string, images []proto.Image, opts sendOpts) error {
	if a, ok := n.agent(id); ok && a.Agent == agyAgent {
		return agyCompactFailed(ctx, "terminal sessions cannot compact before input")
	}
	compactable, why := n.compactableRuntime(id)
	busy, _ := n.compactBusy(id)
	tokens, window := n.contextUse(id)
	full := proto.ContextNearlyFull(tokens, window)
	switch planCompaction(true, compactable, busy, full) {
	case compactHold:
		n.logf("session %s: context %d of %d, mid-turn: the message waits for the turn, then a compaction", short(id), tokens, window)
		markSendQueued(ctx)
		noteCompact(ctx, true, false)
		go n.sendAfterTurn(id, text, images, opts)
		return nil
	case compactThenSend:
		unlock, err := n.inputTurn(ctx, id)
		if err != nil {
			return err
		}
		defer unlock()
		return n.compactThenSendLocked(ctx, id, text, images, opts)
	}
	if full && !compactable {
		n.logf("session %s: context %d of %d, but %s: sent without compacting", short(id), tokens, window, why)
	}
	return n.send(ctx, id, text, images, opts)
}

// compactThenSendLocked compacts then sends with the input lock held; a turn collision hands off to sendAfterTurn.
func (n *Node) compactThenSendLocked(ctx context.Context, id, text string, images []proto.Image, opts sendOpts) error {
	return n.compactThenSend(ctx, id, text, images, opts, true)
}

// compactThenSendLockedOnce returns errCompactTurnActive so the held loop waits again instead of spawning a holder.
func (n *Node) compactThenSendLockedOnce(ctx context.Context, id, text string, images []proto.Image, opts sendOpts) error {
	return n.compactThenSend(ctx, id, text, images, opts, false)
}

func (n *Node) compactThenSend(ctx context.Context, id, text string, images []proto.Image, opts sendOpts, allowHold bool) error {
	if tokens, window := n.contextUse(id); proto.ContextNearlyFull(tokens, window) {
		if ok, _ := n.compactableRuntime(id); ok {
			began := time.Now()
			n.logf("session %s: context %d of %d tokens: compacting before the message goes in", short(id), tokens, window)
			if err := n.compactLocked(ctx, id); err != nil {
				switch classifyCompactFailure(err) {
				case compactFailureHoldTurn:
					if !allowHold {
						return err
					}
					// The turn (often a goal resume) started in the same instant: never force /compact into it. Hold the
					// message behind the turn and compact once it ends (#33691).
					n.logf("session %s: a turn is active before /compact; holding the message until it ends", short(id))
					markSendQueued(ctx)
					noteCompact(ctx, true, false)
					go n.sendAfterTurn(id, text, images, opts)
					return nil
				case compactFailureQuit:
					n.logf("session %s: compaction before the message failed after %s: %v", short(id), time.Since(began).Round(time.Second), err)
					// A definite exit on a step of Persona's, not the user's: the assistant may resume it again (#11441).
					n.state.stopped(id, proto.StopCompactFailed)
					return refusal(proto.CodeCompactFailed, fmt.Sprintf("its context is nearly full (%d of %d tokens) and compacting it "+
						"failed: %v. The message was not sent", tokens, window, err), map[string]any{"agent_quit": true})
				default:
					n.logf("session %s: compaction before the message failed after %s: %v", short(id), time.Since(began).Round(time.Second), err)
					return refusal(proto.CodeCompactFailed, fmt.Sprintf("its context is nearly full (%d of %d tokens) and compacting it "+
						"failed: %v. The message was not sent", tokens, window, err), map[string]any{})
				}
			}
			n.logf("session %s: compacted in %s; the message goes in now", short(id), time.Since(began).Round(time.Second))
			noteCompact(ctx, false, true)
		}
	}
	return n.sendLocked(ctx, id, text, images, opts)
}

// sendAfterTurn is a held message (compactHold): once the Agent's turn has ended, compacted if still nearly full, then
// sent. One that cannot go in leaves the session waiting for the user with why (lostFirst), as a first message that
// did not go in does: nobody waits on this call any more.
func (n *Node) sendAfterTurn(id, text string, images []proto.Image, opts sendOpts) {
	ctx, cancel := context.WithTimeout(context.Background(), compactTurnWait+compactBeforeSendDeadline)
	defer cancel()
	fail := func(err error) {
		n.logf("session %s: the message held for a compaction did not go in: %v", short(id), err)
		n.lostFirst.set(id, fmt.Sprintf(lostCompact, err), time.Now())
	}
	// A goal continuation can start between the wait and the collision check. Reserve input for one
	// attempt so goal wakes and stale-turn reconciliation can still write during the next wait.
	for {
		if err := n.waitTurnEnd(ctx, id); err != nil {
			fail(err)
			return
		}
		unlock, err := n.inputTurn(ctx, id)
		if err != nil {
			fail(err)
			return
		}
		err = n.compactThenSendLockedOnce(ctx, id, text, images, opts)
		unlock()
		if !errors.Is(err, errCompactTurnActive) {
			if err != nil {
				fail(err)
			}
			return
		}
		n.logf("session %s: another turn started before the held compaction; waiting for it to end", short(id))
	}
}

// lostCompact is why a session waits for the user when a message held for a compaction did not go in.
const lostCompact = "上下文快满了，消息要等压缩完再送，但没有送进去（%v）：看看电脑上的终端，再把消息重发一遍。" // i18n-ignore: node status text, as the other lostFirst reasons

// waitTurnEnd waits until session id is no longer in a turn (compactTurnWait at most).
func (n *Node) waitTurnEnd(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, compactTurnWait)
	defer cancel()
	tick := time.NewTicker(compactPoll)
	defer tick.Stop()
	goneTicks := 0
	for {
		busy, live := n.compactBusy(id)
		if !live { // inventory rebuild can drop the row for one refresh (#33691); this hold never records agent_quit
			if goneTicks++; goneTicks >= compactGoneTicks {
				return fmt.Errorf("the agent stopped before its turn ended")
			}
		} else {
			goneTicks = 0
			if !busy && !n.compactTurnCollisionNow(ctx, id, "") {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("its turn did not end within %s", compactTurnWait)
		case <-tick.C:
		}
	}
}

// compactLocked types /compact into session id (sendLocked: a joined Codex's thread/compact/start) and waits for it
// to finish, as compactProgress reads it; with its input lock held.
func (n *Node) compactLocked(ctx context.Context, id string) error {
	path := n.transcriptPath(id)
	var off int64
	if st, err := os.Stat(path); err == nil {
		off = st.Size()
	}
	before, _ := n.contextUse(id)
	if err := n.codexComposerReady(ctx, id); err != nil {
		return err
	}
	pane := ""
	if a, ok := n.agent(id); ok {
		pane = a.PaneID
	}
	if pane == "" {
		pane = n.paneOf(id)
	}
	// A goal resume or another turn can start in the same instant the send is decided. Typing /compact into a live
	// turn is not taken (the rollout records no command) and used to be misread as the Agent quitting (#33691):
	// hand the message back to the hold-for-turn-end path instead.
	if n.compactTurnCollisionNow(ctx, id, pane) {
		return errCompactTurnActive
	}
	if err := n.sendLocked(ctx, id, "/compact", nil, sendOpts{}); err != nil {
		if !maybeDelivered(err) {
			return fmt.Errorf("/compact was not taken: %w", err)
		}
		// Typed, but its screen did not confirm it in time (a Codex busy compacting a large context shows no empty box):
		// what the transcript and the agent's status say decides, as for any compaction.
		n.logf("session %s: /compact typed, not confirmed on screen (%v): waiting for its record", short(id), err)
	}
	gone := compactliveness.NewTracker(compactGoneTicks)
	err := compactliveness.Wait(ctx, func() compactliveness.Progress {
		busy, registered := n.compactBusy(id)
		// A missing inventory entry is not an exit by itself: a wholesale inventory rebuild can drop a live Codex
		// pane for one refresh while its identity is unresolved. Cross-check the terminal and rollout before the
		// gone tracker confirms it.
		obs := n.compactLivenessObservation(ctx, id, pane, registered)
		live := !gone.Observe(obs)
		compacted, grew, reason := compactliveness.Since(path, off)
		if path == "" {
			path = n.transcriptPath(id) // a session whose record appeared since
			compacted, grew, reason = compactliveness.Since(path, off)
		}
		if !compacted && before > 0 {
			// A reply after the compaction saw far less than before it: the context did shrink, whatever the record.
			if now, _ := n.contextUse(id); now > 0 && compactliveness.Shrank(before, now) {
				compacted = true
			}
		}
		return compactliveness.NewProgress(compacted, grew, busy, live, reason)
	}, compactPoll, compactStartGrace, compactBeforeSendDeadline)
	if errors.Is(err, compactliveness.ErrGone) {
		// The gone result already passed the debounce and live-evidence cross-check in the probe. Attach the terminal's
		// last lines when a pane is known; without one keep the generic gone wording but still mark it a confirmed quit.
		if pane == "" {
			return &compactConfirmedQuitError{cause: compactliveness.ErrGone}
		}
		quit := n.agentExited(ctx, pane, "after /compact was typed, before any compaction was recorded")
		return &compactConfirmedQuitError{cause: quit}
	}
	return err
}

// compactConfirmedQuitError marks a gone result that passed the live-evidence cross-check and debounce, so the send
// layer may record agent_quit and stop the session. Its text stays the agentExited wording for the refusal and log.
type compactConfirmedQuitError struct{ cause error }

func (e *compactConfirmedQuitError) Error() string { return e.cause.Error() }
func (e *compactConfirmedQuitError) Unwrap() error { return e.cause }

// errCompactTurnActive: a live turn (including a goal-resumed one) owns the terminal, so /compact was not typed and
// the send must wait for the turn to end rather than report a quit.
var errCompactTurnActive = errors.New("the Agent is running a turn; the compaction waits for it to end")

// compactFailureClass aliases the subpackage classification for the send layer.
type compactFailureClass = compactliveness.Class

const (
	compactFailureOther    = compactliveness.ClassOther
	compactFailureHoldTurn = compactliveness.ClassHoldTurn
	compactFailureQuit     = compactliveness.ClassQuit
)

// classifyCompactFailure maps a compactLocked error to its send-layer handling.
func classifyCompactFailure(err error) compactFailureClass {
	return compactliveness.Classify(errors.Is(err, errCompactTurnActive), isConfirmedQuit(err))
}

// isConfirmedQuit reports whether the gone result passed the debounced live-evidence check.
func isConfirmedQuit(err error) bool {
	var quitErr *compactConfirmedQuitError
	return errors.As(err, &quitErr)
}

// compactRolloutFresh reports whether id's rollout tail has an open turn with activity inside codexFreshWorking.
func (n *Node) compactRolloutFresh(_ context.Context, id string) bool {
	path := n.transcriptPath(id)
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	m := n.metaQuick(path, st) // head+tail only: enough for freshness, no full bg scan
	return compactliveness.FreshOpenTurn(m.turnOpen, m.turnActivityAt, time.Now(), codexFreshWorking)
}

// compactTurnCollisionNow checks host/TUI/fresh-rollout signs; a stale turn or an under-way compaction is no collision.
func (n *Node) compactTurnCollisionNow(ctx context.Context, id, pane string) bool {
	busy, _ := n.compactBusy(id)
	screenWorking := false
	pctx, cancel := context.WithTimeout(ctx, compactLiveProbeTimeout)
	defer cancel()
	if pane == "" {
		pane = n.paneOf(id)
		if pane == "" {
			a, _ := n.agent(id)
			pane = a.PaneID
		}
	}
	if pane != "" {
		if sc, err := n.codexScreen(pctx, pane); err == nil {
			screenWorking = sc.Working && !sc.Compacting
		}
	}
	return compactliveness.NewTurnFacts(busy, n.compactRolloutFresh(pctx, id), screenWorking).Collision()
}

// compactLivenessObservation gathers one gone decision's facts when the inventory no longer lists id. A definite
// terminal death confirms immediately; a readable Codex TUI or fresh rollout turn is live evidence; an unreadable
// read says nothing and leaves the tracker debouncing.
func (n *Node) compactLivenessObservation(ctx context.Context, id, pane string, registered bool) compactliveness.Observation {
	if registered {
		return compactliveness.NewObservation(true, false, false)
	}
	pctx, cancel := context.WithTimeout(ctx, compactLiveProbeTimeout)
	defer cancel()
	terminal, evidence := false, false
	if pane != "" {
		sc, err := n.codexScreen(pctx, pane)
		switch {
		case err != nil:
			terminal = herdr.IsPaneNotFound(err) || errors.Is(err, host.ErrNotRunning) || errors.Is(err, errTerminalFinished)
		default:
			evidence, terminal = compactliveness.ScreenEvidence(sc.View, sc.Working, sc.Compacting, false)
		}
	}
	if !terminal && n.compactRolloutFresh(pctx, id) {
		evidence = true
	}
	return compactliveness.NewObservation(false, terminal, evidence)
}

// codexComposerReady waits, for a Codex in one of Persona's terminals that does not go through its app-server, until
// its TUI shows an empty input box: a Codex just resumed (codex resume <id>) reads its whole rollout first, and a
// /compact typed before the box is there is lost. Codex's own update offer (default: Update now, which installs and
// quits) is skipped with Esc as a start skips it (codexSkipUpdateKeys, #11316); any other dialog with numbered options
// is never taken for the box, and refuses with its first line, as does a draft.
func (n *Node) codexComposerReady(ctx context.Context, id string) error {
	if n.externalCodex(id) || n.codexJoined(id) {
		return nil
	}
	a, ok := n.agent(id)
	if !ok || a.Agent != "codex" {
		return nil
	}
	wait, cancel := context.WithTimeout(ctx, codexComposerWait)
	defer cancel()
	tick := time.NewTicker(compactPoll)
	defer tick.Stop()
	gone := compactliveness.NewTracker(compactGoneTicks)
	for {
		if _, live := n.agent(id); !live {
			// Same transient inventory-miss rule as the compaction wait (#33691): cross-check the terminal and
			// rollout before declaring the resumed Codex gone.
			obs := n.compactLivenessObservation(wait, id, a.PaneID, false)
			if gone.Observe(obs) {
				return &compactConfirmedQuitError{cause: n.agentExited(ctx, a.PaneID, "after it was resumed, before it showed its input box")}
			}
			select {
			case <-wait.Done():
				return fmt.Errorf("its Codex did not show its input box within %s", codexComposerWait)
			case <-tick.C:
			}
			continue
		}
		gone = compactliveness.NewTracker(compactGoneTicks)
		if text, err := n.readPane(wait, a.PaneID, "visible", screen.DialogLines); err == nil {
			switch skip, dialog := compactliveness.StartupScreen(text); {
			case skip != nil:
				if err := n.sendKeys(wait, a.PaneID, skip...); err != nil {
					return fmt.Errorf("could not skip Codex's update offer: %w", err)
				}
				n.logf("session %s: skipped Codex's update offer before /compact", short(id))
				sleepCtx(wait, codexDialogPause)
				continue
			case dialog != "":
				return fmt.Errorf("/compact was not typed: a dialog is open in its terminal (%s)", dialog)
			}
		}
		if sc, err := n.codexScreen(wait, a.PaneID); err == nil && sc.View == screen.CodexComposer {
			if sc.Draft != "" {
				return fmt.Errorf("/compact was not typed: %w", refusal(screen.InputDraft, codexDraftMessage(sc.Draft), nil))
			}
			return nil
		} else if err == nil && (sc.View == screen.CodexApproval || sc.View == screen.CodexQuestion || sc.View == screen.CodexDialog) {
			return fmt.Errorf("/compact was not typed: a dialog is open in its terminal")
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("its Codex did not show its input box within %s", codexComposerWait)
		case <-tick.C:
		}
	}
}

// settleCodexStartup is what a Codex just started or resumed in pane may show before its input box: its update offer
// is skipped (Esc) when it shows within codexStartupLook; anything else is left for the next send's checks.
func (n *Node) settleCodexStartup(ctx context.Context, pane string) {
	look, cancel := context.WithTimeout(ctx, codexStartupLook)
	defer cancel()
	for {
		if text, err := n.readPane(look, pane, "visible", screen.DialogLines); err == nil {
			if keys := compactliveness.SkipUpdateKeys(text); keys != nil {
				if err := n.sendKeys(look, pane, keys...); err == nil {
					n.logf("pane %s: skipped Codex's update offer after its start", pane)
				}
				return
			}
			if screen.ReadCodex(text).View == screen.CodexComposer {
				return
			}
		}
		if !sleepCtx(look, codexStep) {
			return
		}
	}
}

// agentExited is the error for an agent that left its pane at step, with the pane's last lines (an update that
// ran, a crash) so the refusal says where and why it quit.
func (n *Node) agentExited(ctx context.Context, pane, step string) error {
	shown, _ := n.readPane(context.WithoutCancel(ctx), pane, "recent-unwrapped", 30)
	if last := strings.TrimSpace(lastLines(shown, 6)); last != "" {
		return fmt.Errorf("the agent quit %s; its terminal shows:\n%s", step, last)
	}
	return fmt.Errorf("the agent quit %s", step)
}
