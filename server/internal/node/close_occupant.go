package node

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/proto"
)

// A stopped Agent's Stop and Close finds its recorded herdr pane holding something else (#22965): another conversation
// started there by hand, a program the user runs in the shell it left, or a shell that is no longer marked as its own
// or works in another folder. The node never closes that on its own. Its refusal (agent_busy, reason terminal_changed,
// as before) says what the terminal holds now (occupant: agent, command or shell, with the program, the
// conversation's title and folder) and, where the node can tell exactly what that is, a close_token that fingerprints
// it. A session.close that carries the token back (terminal_token, the user's confirmation of what was described)
// closes the pane only while the same occupant is still there: an agent is quit first, as a running Agent's close
// does; anything else that changed is refused again with the new description. Without the token nothing changes.
//
// The same conversation still running in the recorded pane is not an occupant: by its process's own session file
// (sessions/<pid>.json) it is this Agent, which the user asked to stop and close, so it is closed as a running one.

// Occupant kinds, the refusal's data occupant.
const (
	occupantAgent   = "agent"
	occupantCommand = "command"
	occupantShell   = "shell"
)

type closeTerminalTokenKey struct{}

// withCloseTerminalToken carries session.close's terminal_token to the stopped Agent's close.
func withCloseTerminalToken(ctx context.Context, token string) context.Context {
	if token == "" {
		return ctx
	}
	return context.WithValue(ctx, closeTerminalTokenKey{}, token)
}

func closeTerminalToken(ctx context.Context) string {
	s, _ := ctx.Value(closeTerminalTokenKey{}).(string)
	return s
}

// keptPaneLook is one direct read of the stopped Agent's recorded pane.
type keptPaneLook struct {
	pane    host.Agent  // the pane as the engine lists it
	present bool        // false: the engine confirms the pane is gone
	agent   *host.Agent // an agent the engine lists in the pane
	pid     int         // that agent's process, the pane's surest Claude-like foreground process (0 unknown)
	session string      // the conversation that process runs, by its own session file ("" unknown)
	// foreign: the pane holds something other than this Agent's own shell: an agent, or a shell not marked as this
	// Agent's or in another folder.
	foreign bool
}

// same reports whether the pane runs this very conversation, proved by its process's session file.
func (l keptPaneLook) same(id string) bool {
	return l.agent != nil && l.session != "" && l.session == id
}

// lookKeptHerdrPane reads session id's recorded pane straight from its server. Anything the node cannot be sure of (an
// incomplete inventory, the session running elsewhere or recorded in another pane, the node's own view of another
// session in it that the engine does not show, a restore that failed, no tab or workspace, an unknown folder, a pane
// marked as another session's) is the plain terminal_changed refusal.
func (n *Node) lookKeptHerdrPane(ctx context.Context, hh *herdrHost, target herdrRoute, id, pane string, st sessionState) (keptPaneLook, error) {
	busy := orca.TerminalChangedRefusal
	// Host.Snapshot can reuse a disconnected named session's cached layout. Read the selected server directly,
	// including when proving absence.
	snap, err := target.Client().Snapshot(ctx)
	if err != nil {
		return keptPaneLook{}, err
	}
	if snap.InventoryIncomplete {
		return keptPaneLook{}, busy()
	}
	var look keptPaneLook
	for _, a := range fromHerdrAgents(target.SessionName(), snap.Agents) {
		if a.PaneID == pane {
			if look.agent != nil {
				return keptPaneLook{}, busy()
			}
			look.agent = &a
		} else if a.SessionID() == id {
			return keptPaneLook{}, busy() // restarted elsewhere
		}
	}
	if current, _ := n.state.get(id); current.Pane != "" && current.Pane != pane {
		return keptPaneLook{}, busy()
	}
	v := n.panes.View()
	_, running := v.AgentOK(id)
	bound := v.Session(pane) != "" && v.Session(pane) != id
	for _, a := range v.Agents() {
		bound = bound || a.PaneID == pane
	}
	if running || bound && look.agent == nil {
		return keptPaneLook{}, busy()
	}
	for _, p := range fromHerdrAgents(target.SessionName(), snap.Panes) {
		if p.PaneID != pane {
			continue
		}
		mark := p.Tokens[personaTabToken]
		if p.RestoreFailed || p.TabID == "" || p.WorkspaceID == "" || paneDir(p) == "" || mark != "" && mark != id {
			return keptPaneLook{}, busy()
		}
		look.pane, look.present = p, true
		look.foreign = look.agent != nil || p.Agent != "" || bound || mark != id || st.Cwd != "" && !samePaneDir(paneDir(p), st.Cwd)
		if look.agent == nil && p.Agent != "" {
			look.agent = &p // detected in the pane, not yet in the agents list
		}
		if look.agent != nil {
			look.pid, look.session = n.paneConversation(ctx, hh, pane)
		}
		return look, nil
	}
	if look.agent != nil {
		return keptPaneLook{}, busy() // an agent in a pane the inventory does not list
	}
	return keptPaneLook{}, nil // the target server confirms the pane is gone
}

// paneConversation is the pane's surest Claude-like foreground process and the conversation its own session file
// names ("" when it has none: not Claude Code, or not written yet).
func (n *Node) paneConversation(ctx context.Context, hh *herdrHost, pane string) (int, string) {
	pids, err := hh.PaneProcesses(ctx, host.ParsePane(pane))
	if err != nil {
		return 0, ""
	}
	for _, pid := range pids {
		if pid <= 0 || !processAlive(pid, "") {
			continue
		}
		if s := readClaudeSessionID(n.claudeSessionFile(pid)); s != "" {
			return pid, s
		}
	}
	for _, pid := range pids {
		if pid > 0 {
			return pid, ""
		}
	}
	return 0, ""
}

// terminalOccupant is what the stopped Agent's recorded pane holds now, as the refusal describes it.
type terminalOccupant struct {
	kind      string // occupantAgent, occupantCommand, occupantShell
	agent     string // the agent's kind (claude, codex…), for an agent
	program   string // the agent's product name, or the program a shell runs
	session   string // the agent's conversation, when known
	title     string // the agent's title, else the folder's name
	folder    string // the folder's name
	working   bool   // the agent is working or waiting for an answer
	pane      string // where it is: the pane, its tab and workspace, and the folder it works in
	tab       string
	workspace string
	dir       string
	process   string // the occupant's process (the agent's, the program's, else the shell's) and its start
}

// describeOccupant says what look's pane holds; ok false when the node cannot tell exactly (the plain refusal then
// stands). The assistant's own conversation is never described for closing.
func (n *Node) describeOccupant(ctx context.Context, hh *herdrHost, target herdrRoute, id string, look keptPaneLook) (terminalOccupant, bool, error) {
	p := look.pane
	dir := filepath.Clean(paneDir(p))
	o := terminalOccupant{pane: p.PaneID, tab: p.TabID, workspace: p.WorkspaceID, dir: dir, folder: filepath.Base(dir)}
	if a := look.agent; a != nil {
		o.kind, o.agent = occupantAgent, cmp.Or(a.Agent, p.Agent)
		o.program = agentProductName(o.agent)
		o.session = look.session
		if o.session == "" {
			o.session = a.SessionID()
		}
		if o.agent == "" || o.session == id || o.session != "" && (n.isAssistantSession(o.session) || n.runtimeAssistant(o.session)) {
			return terminalOccupant{}, false, nil
		}
		o.title = strings.TrimSpace(cmp.Or(a.Title, p.Title))
		if o.title == "" || isStartScriptTitle(o.title) {
			o.title = o.folder
		}
		o.working = a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked
		if look.pid > 0 {
			o.process = processMark(look.pid)
		}
		return o, true, nil
	}
	shellPID, foreground, err := target.Client().PaneShellProcesses(ctx, target.PaneID())
	if err != nil {
		return terminalOccupant{}, false, herdrPaneError(err)
	}
	rest, err := hh.PaneShellAtRest(ctx, host.ParsePane(p.PaneID))
	if err != nil {
		return terminalOccupant{}, false, err
	}
	if rest {
		if shellPID <= 0 && len(foreground) > 0 {
			shellPID = foreground[0].PID // an engine that does not name the shell: the foreground group's leader
		}
		if shellPID <= 0 {
			return terminalOccupant{}, false, nil
		}
		o.kind, o.process = occupantShell, processMark(shellPID)
		return o, true, nil
	}
	for _, fp := range foreground {
		name := strings.TrimPrefix(filepath.Base(herdrProcessName(fp)), "-")
		if name == "" || shellProgram(name) || fp.PID <= 0 {
			continue
		}
		o.kind, o.program, o.process = occupantCommand, name, processMark(fp.PID)
		return o, true, nil
	}
	return terminalOccupant{}, false, nil // a shell running something the node cannot name
}

// processMark is pid with its start, so a reused pid is a different process.
func processMark(pid int) string { return strconv.Itoa(pid) + "@" + procStartMark(pid) }

// agentProductName is an agent kind as people know it; product names are not translated. The four built-in drivers take
// their branded display name from the DriverDescriptor table; external runtimes without one keep their own label.
func agentProductName(kind string) string {
	if d, ok := agentdesc.DescriptorForFamily(kind); ok {
		return d.Presentation.DisplayName
	}
	if kind == "opencode" {
		return "OpenCode"
	}
	return kind
}

// token fingerprints o for closing session id's terminal: everything the description said, and the process behind it.
func (o terminalOccupant) token(id string) string {
	h := sha256.New()
	for _, s := range []string{"v1", id, o.pane, o.tab, o.workspace, o.dir, o.kind, o.agent, o.program, o.session,
		strconv.FormatBool(o.working), o.process} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// occupiedRefusal is terminal_changed with what the terminal holds now and the token that closes it on confirmation.
// The node's own words stay English, for a hub that does not word it (apierr words it by occupant).
func occupiedRefusal(o terminalOccupant, token string) error {
	key := "rpc-errors.agent_busy_terminal_" + o.kind
	if o.kind == occupantAgent && o.working {
		key += "_working"
	}
	data := map[string]any{"reason": "terminal_changed", "occupant": o.kind, "folder": o.folder, "close_token": token}
	if o.program != "" {
		data["program"] = o.program
	}
	if o.kind == occupantAgent {
		data["title"], data["working"] = o.title, o.working
		if o.session != "" {
			data["occupant_session_id"] = o.session
		}
	}
	return refusal("agent_busy", i18n.T(i18n.En, key, i18n.Args{"program": o.program, "title": o.title, "folder": o.folder}), data)
}

// confirmOccupiedHerdrPane refuses with what first found in the pane, or, when session.close carries that
// description's token, lets closeAfterExit close the pane once a fresh read still finds the same: quit says an agent
// is quit first, gone that the pane went meanwhile. It never closes anything itself.
func (n *Node) confirmOccupiedHerdrPane(ctx context.Context, hh *herdrHost, target herdrRoute, id, pane string, st sessionState,
	first keptPaneLook) (quit, gone bool, err error) {
	o, ok, err := n.describeOccupant(ctx, hh, target, id, first)
	if err != nil {
		return false, false, err
	}
	if !ok {
		return false, false, orca.TerminalChangedRefusal()
	}
	token := o.token(id)
	if closeTerminalToken(ctx) != token {
		return false, false, occupiedRefusal(o, token)
	}
	// Confirmed: what is there now must still be what the user was shown.
	again, err := n.lookKeptHerdrPane(ctx, hh, target, id, pane, st)
	if err != nil {
		return false, false, err
	}
	if !again.present {
		return false, true, nil
	}
	if again.same(id) {
		return false, false, orca.TerminalChangedRefusal() // this conversation came back: the ordinary close, on the next try
	}
	now, ok, err := n.describeOccupant(ctx, hh, target, id, again)
	if err != nil {
		return false, false, err
	}
	if !ok {
		return false, false, orca.TerminalChangedRefusal()
	}
	if !again.foreign && now.kind == occupantShell {
		return false, false, nil // the program ended: the Agent's own idle shell, which its close closes anyway
	}
	if t := now.token(id); t != token {
		return false, false, occupiedRefusal(now, t)
	}
	return o.kind == occupantAgent, false, nil
}

// herdrPaneGone settles a pane that went before Persona closed it: still gone in discovery, its finished marks go.
func (n *Node) herdrPaneGone(ctx context.Context, id, pane string) (bool, error) {
	if err := n.confirmHerdrPaneGone(ctx, id, pane); err != nil {
		return false, err
	}
	n.forgetFinishedPane(pane)
	return true, nil
}
