package node

import (
	"context"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// agent is the live agent of session id, with its status as liveStatus says.
func (n *Node) agent(id string) (host.Agent, bool) {
	a, ok := n.panes.View().AgentOK(id)
	if ok {
		a.AgentStatus = n.liveStatus(id, a, time.Now())
	}
	return a, ok
}

// escStops is Claude Code's answer (claude.EscStops), from its live row, the screen and the transcript. A row that names
// no agent, or a pane that is not the tmux one of a Claude outside Persona's panes, keeps the Esc: nothing proves rest.
func (c claudeSend) escStops(ctx context.Context, pane string, a host.Agent, live bool) bool {
	n, id := c.n, c.id
	if !live {
		p, ok := n.outsideClaude(id)
		return !ok || outsidePane(p) != pane || claude.EscStopsOutside(p.Status, func() bool { return n.dialogShown(ctx, pane) })
	}
	return a.Agent == "" || claude.EscStops(a.AgentStatus, func() bool { return n.waitsOnUser(ctx, id) }, func() (bool, error) {
		p := n.transcriptPath(id)
		st, err := os.Stat(p) // no path is no transcript
		if err != nil {
			return false, err
		}
		m := n.meta(p, st)
		return m.claudeTurn && !m.turnClosed, nil
	})
}

// liveStatus is an agent's status with its own signs of work over its host's: a Claude's as claudeStatusIn says, a
// Codex's as codexStatus says, AGY's as agyStatus says; other agents use their host or send grace.
func (n *Node) liveStatus(id string, a host.Agent, now time.Time) string {
	return n.liveStatusIn(id, a, now, nil)
}

func (n *Node) liveStatusIn(id string, a host.Agent, now time.Time, pass *codexListPass) string {
	switch a.Agent {
	case "claude":
		return n.claudeStatusIn(id, a, now, pass)
	case "codex":
		return n.codexStatus(id, a)
	case agyAgent:
		return n.agyStatus(id, a, now)
	case cursorAgent:
		return n.cursorStatus(id, a, now)
	}
	return a.AgentStatus
}

// codexStatus is a Codex's status with its own signs of a running turn over its host's (#4865). herdr's word for a
// Codex can be wrong for a whole turn: a reporter holding the pane decides it instead of the screen (#4657), and herdr
// said idle through a turn of a Codex joined on its app-server while its chat page showed the turn's live words. When
// the host says done, idle or does not know, a Codex is working while
//
//   - the app-server the node is connected to runs a turn in its thread (codex_remote.go): turn/started, the reply to
//     the node's own turn/start, or the status its read every 5 seconds gives; or
//   - its terminal title shows the spinner Codex animates there while a turn runs (codex.SpinnerTitle).
//
// blocked and working stay the host's, and so does a botmux session's whole state (botmux reports it). The list
// still corrects a working whose rollout says the turn ended a while ago (codexTurnOver).
func (n *Node) codexStatus(id string, a host.Agent) string {
	if host.ParsePane(a.PaneID).Kind == host.Botmux ||
		a.AgentStatus != proto.StatusDone && a.AgentStatus != proto.StatusIdle && a.AgentStatus != proto.StatusUnknown {
		return a.AgentStatus
	}
	if _, t, err := n.codexOwner(id); err == nil && t.status == proto.StatusWorking {
		return proto.StatusWorking
	}
	if codex.SpinnerTitle(a.RawTitle) {
		return proto.StatusWorking
	}
	return a.AgentStatus
}

// codexBlockedStaleGrace: how long after herdr reports blocked a rollout's advancing turn activity must continue before
// herdr's blocked status is treated as stale.
const codexBlockedStaleGrace = 10 * time.Second

// codexFreshWorking: how recently a Codex rollout must have had turn activity to override a stale host blocked status.
const codexFreshWorking = 45 * time.Second

// noteBlockedAt records when session id entered StatusBlocked (or clears it once it leaves), returning the entry time.
func (n *Node) noteBlockedAt(id string, blocked bool, now time.Time) time.Time {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !blocked {
		delete(n.blockedAt, id)
		return time.Time{}
	}
	if n.blockedAt == nil {
		n.blockedAt = map[string]time.Time{}
	}
	since, ok := n.blockedAt[id]
	if !ok {
		since = now
		n.blockedAt[id] = now
	}
	return since
}

// codexRolloutWorkingOverBlocked reports whether a Codex session whose host reports StatusBlocked is provably running
// a turn in its rollout: an open turn in the current tail with fresh turn-scoped activity advancing well after
// blocked began, neither its app-server thread, screen approval, nor an open blocking rollout ask is waiting, and a
// fresh screen read confirms no approval or terminal dialog is visible.
func (n *Node) codexRolloutWorkingOverBlocked(ctx context.Context, id, pane, path string, m quickMeta, blockedSince, now time.Time) bool {
	if blockedSince.IsZero() || !m.turnOpen || m.turnClosed {
		return false
	}
	latest := m.turnActivityAt
	if latest.IsZero() || !latest.After(blockedSince.Add(codexBlockedStaleGrace)) || now.Sub(latest) >= codexFreshWorking {
		return false
	}
	if _, t, err := n.codexOwner(id); err == nil && t.status == proto.StatusBlocked {
		return false
	}
	if n.cx.hasApproval(id) || n.cx.hasBlockingAsk(id, path) {
		return false
	}
	if pane == "" || n.hosts == nil {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	text, err := n.dialogScreen(rctx, pane)
	if err != nil {
		return false
	}
	if d := screen.ReadCodex(text); d.Approval != nil || d.Question != nil || d.View == screen.CodexTranscript {
		if d.Approval != nil {
			n.cx.setApproval(id, true)
		}
		return false
	}
	return screen.ParseDialog(text) == nil && !screen.Choosing(text)
}

// claudeTranscriptWorkingOverBlocked heals a stale host status only while the transcript advances without a request.
func (n *Node) claudeTranscriptWorkingOverBlocked(ctx context.Context, id string, a host.Agent, path string, m quickMeta, blockedSince, now time.Time) bool {
	if !claude.AdvancedPastBlock(m.turnOpen, m.turnClosed, m.turnActivityAt, m.lastTextAt, blockedSince, now) {
		return false
	}
	if n.activeAskTable().Active(id) || n.ccPlugins.hasActivePermission(id) || n.allowDialog(id) != "" {
		return false
	}
	if a.PaneID != "" && n.hosts != nil {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		text, err := n.dialogScreen(rctx, a.PaneID)
		if err != nil || screen.ParseDialog(text) != nil || screen.Choosing(text) || n.claudeDialogOn(id, a, true) != "" {
			return false
		}
	}
	return true
}

// claudeStatusIn is a Claude's status with its own signs of work over its host's (#2069: herdr 0.9.3 said done through a
// whole turn started from the phone, so the app showed it as finished while it searched code). When the host says
// done, idle or does not know:
//
//   - a session that runs Persona's hooks is judged by their turn counters first (judgeHookTurn): a prompt no Stop has
//     answered is working, a Stop with no prompt after it is not;
//   - otherwise, or while the hooks have said nothing yet, it is working while its terminal title shows Claude Code's
//     spinner, or its transcript has a turn started and not finished (no turn_duration, no interrupt) written to
//     within hooks.ClaudeFresh. A transcript whose turn has finished keeps the host's word: a title read just before Claude
//     redrew it says nothing then;
//   - before both, a turn whose message Claude Code took back (Esc before any reply, judged from the transcript and
//     the terminal together: withdrawn.go) is over, hooks or not.
//
// Tern reports no state at all: there the Claude's own word (ternClaudeStatusIn) comes before both.
//
// Hooks whose claude process is gone (or whose pid now belongs to another program) are forgotten.
func (n *Node) claudeStatusIn(id string, a host.Agent, now time.Time, pass *codexListPass) string {
	if a.AgentStatus == proto.StatusWorking || claude.SpinnerTitle(a.RawTitle) {
		n.withdraws.rearm(id)
	}
	if a.AgentStatus != proto.StatusDone && a.AgentStatus != proto.StatusIdle && a.AgentStatus != proto.StatusUnknown {
		return a.AgentStatus
	}
	var m quickMeta
	var mod time.Time
	hasFile := false
	if p := n.transcriptPathIn(id, pass); p != "" {
		if st, err := pass.stat(p); err == nil {
			m, mod, hasFile = n.meta(p, st), st.ModTime(), true
		}
	}
	if a.AgentStatus == proto.StatusUnknown {
		if k := host.ParsePane(a.PaneID).Kind; k == host.Tern || k == host.Rex {
			if s := n.ternClaudeStatusIn(id, a.PaneID, hasFile, pass); s != "" {
				return s
			}
		}
	}
	// When the transcript last said something: its newest timed line, not its mtime (#5967); the mtime when the tail has
	// no time at all.
	if !m.contentAt.IsZero() {
		mod = m.contentAt
	}
	fresh := hasFile && now.Sub(mod) < hooks.ClaudeFresh
	spinner := claude.SpinnerTitle(a.RawTitle)
	// An open turn whose message Claude took back is over; one that may be is looked at in the terminal (withdrawn.go).
	if hasFile && m.claudeTurn && !m.turnClosed && n.atRestOpen(id, a, m) {
		return a.AgentStatus
	}
	if t, ok := n.hooks.Get(id); ok {
		if t.Gone(processAlive) {
			n.hooks.Forget(id) // a dead process' turn is over, and a reused pid is not it
		} else {
			switch t.Judge(spinner, claude.WaitingTitle(a.RawTitle), hasFile, mod, m.claudeTurn, m.turnClosed, now) {
			case hooks.Working:
				return proto.StatusWorking
			case hooks.Resting:
				return a.AgentStatus
			}
		}
	}
	switch {
	case m.turnClosed:
		return a.AgentStatus
	case spinner, m.claudeTurn && fresh:
		return proto.StatusWorking
	}
	return a.AgentStatus
}

// ternClaudeStatusIn is what a Claude in a Tern or Rex block says of itself, "" when it says nothing. Neither reports agent
// state (ternAgent, rexAgent), so a Claude there was judged by its transcript alone (#6312): a question it asked read as working
// while the transcript was fresh, then as unknown, which the overview does not list, and it never needed the user.
// Claude Code keeps its own state in its sessions/<pid>.json (the pid of the block's claude, the file that names its
// session): claude.BlockStatus. Its screen card is made as for herdr's. Nothing to go by (no pid found for the block
// yet, a file that names another session after a /clear, an older Claude Code that writes no status) is "".
func (n *Node) ternClaudeStatusIn(id, pane string, hasFile bool, pass *codexListPass) string {
	n.mu.Lock()
	pid := n.panePIDs[pane].pid
	n.mu.Unlock()
	if pid == 0 {
		return ""
	}
	var f claudeProc
	var ok bool
	if pass != nil && pass.liveClaudesSet {
		if c, hit := n.liveClaudeByIDIn(id, pass); hit && c.pid == pid {
			f, ok = c, true
		}
	}
	if !ok {
		f, ok = n.claudeSessionProc(pid)
	}
	if !ok || f.SessionID != id {
		return ""
	}
	return claude.BlockStatus(f.Status, hasFile)
}

// restingClaude: a Claude Code in a herdr, Tern or Orca pane whose host says its turn is over (or does not know), so a
// dialog on its screen is what it waits on (dialogstatus.go). herdr: where it was seen (#2553). Tern: a Claude Code
// that does not mark a dialog of its own waiting (ternClaudeStatusIn) shows it only there. Orca: it reports permission
// dialogs and the dialogs it recognises as blocked, any other as the turn being over (#17042); its plain screen text
// is enough to read a dialog. botmux sessions have no screen of theirs to read.
func restingClaude(a host.Agent, status string) bool {
	if a.Agent != "claude" || a.PaneID == "" || !screenPolledPane(a.PaneID) {
		return false
	}
	return status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusUnknown
}

// restingCodexPane identifies herdr Codex panes that can show an unreported hook review or model suggestion.
func restingCodexPane(a host.Agent, status string) bool {
	if a.Agent != "codex" {
		return false
	}
	pane := host.ParsePane(a.PaneID)
	return pane.ID != "" && (pane.Kind == host.Herdr || pane.Kind == host.HerdrCore) &&
		(status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusUnknown)
}

// isDriving: Persona is working the session's TUI itself (modes.go): a picker it opened is not the user's to answer.
func (n *Node) isDriving(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.driving[id]
}
