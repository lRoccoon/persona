package node

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// Agents other than Claude Code that Persona starts without Claude's flags: a compatible CLI (on the PATH as traex), and a
// launcher the hub says runs Codex or a compatible CLI (hub.json machines[].launchers, a wrapper the login shell's list does not
// show as one). A Codex launcher the login shell lists starts through codex_start.go instead.

// agentLauncher is the launchers.list row shared with the hub.
type agentLauncher = agentexec.LauncherView

func ompOptionsRefusal(ctx context.Context) error {
	return refusal("omp_options", i18n.T(i18n.From(ctx), "rpc-errors.omp_options"), nil)
}

func ompStartModelHost(kind string) bool {
	return kind == proto.EngineHerdr || kind == proto.EngineOrca
}

// Both the model picker and the start verify that this launcher runs omp and forwards the requested model.
func (n *Node) checkOmpStartModel(ctx context.Context, launcher, model string) error {
	if launcher != ompAgent || !ompStartModelHost(n.startKind(ctx)) {
		return ompOptionsRefusal(ctx)
	}
	if _, managed := n.managedLauncher(launcher); managed || n.runtimeOfIn(ctx, launcher) != nil {
		return ompOptionsRefusal(ctx)
	}
	agent, err := n.launcherModelCheck(ctx, launcher, model)
	if err == nil && agent != ompAgent {
		return ompOptionsRefusal(ctx)
	}
	return err
}

// launcherAgentType is the agent a launcher starts when nothing else says: pi, the Cursor CLI and the Antigravity CLI
// by name (workagent.go), codex, traex and omp by name, else claude. The closed name rule lives in agentexec so the
// read-only resolver and these call sites share one classification.
func launcherAgentType(name string) string {
	return string(agentexec.FamilyForName(name))
}

// unsupportedAgentTypeError keeps the historical start refusal for a kind no
// start path handles. For a kind outside the closed family set it also wraps
// the typed agentexec miss so callers can errors.Is(err, agentexec.ErrUnknownLauncher)
// instead of matching the message; a known family that merely has no work-agent
// path keeps the exact original error.
func unsupportedAgentTypeError(kind string) error {
	if _, err := agentexec.ParseFamily(kind); err != nil {
		return fmt.Errorf("unsupported agent type %q: %w", kind, err)
	}
	return fmt.Errorf("unsupported agent type %q", kind)
}

// Managed wrappers need not be named after the CLI they run. An explicit type wins.
func (n *Node) startAgentType(launcher, declared string) string {
	if declared != "" {
		return declared
	}
	if l, ok := n.managedLauncher(launcher); ok && l.AgentType() == traexAgent {
		return traexAgent
	}
	if kind := n.agentKindOf(launcher, ""); kind == agyAgent || kind == traexAgent || kind == "codex" {
		return kind
	}
	return launcherAgentType(launcher)
}

func typedLaunchers(list []proto.Launcher, registries ...*agentexec.Registry) []agentLauncher {
	var registry *agentexec.Registry
	if len(registries) > 0 {
		registry = registries[0]
	}
	return agentexec.TypedLaunchers(list, registry)
}

// otherAgentCommand is the launcher's command line, with the first message as its argument (typedArg), for a pane whose
// shell is shells.
func otherAgentCommand(launcher, resume, prompt string, shells ...string) string {
	cmd := launcher
	if resume != "" {
		cmd += " resume " + localShellQuote(resume)
	}
	if prompt != "" {
		cmd += " " + localShellQuote(typedArg(prompt, shells...))
	}
	return cmd
}

// typedArg is text to quote on a command line that may be typed into the shell (typedstart.go), whose line editor acts
// on keys inside quotes too: its controls inert (^U or ^C would edit the line), a tab as a space (it completes the
// quoted word, closes the quote and leaves the rest to the shell), and outside the sh family (takesAssign) a line
// break as a space (csh ends the command at one, quote open or not). The classic Windows Git Bash mode also writes
// its argument into a Bash-readable start file, where line breaks stay literal.
func typedArg(text string, shells ...string) string {
	text = strings.ReplaceAll(inertControls(text), "\t", " ")
	if !powerShellPane(shells...) && !hostproc.WindowsGitBashPane(shells...) && !takesAssign(shells...) {
		text = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(text)
	}
	return text
}

// startOtherAgent opens a new tab in ws (a new space when ""), runs the launcher there (resuming a session when
// resume is set, with the first message as its argument) and waits until the host reports an agent of that kind in
// the tab with a session id that was not running before (or the one resumed).
func (n *Node) startOtherAgent(ctx context.Context, launch host.Launcher, cwd, launcher, kind, prompt, resume, ws, tabName string, options ...modelExecution) (*proto.Session, error) {
	created, err := n.newTab(ctx, launch, cwd, ws, tabName, resume) // retire.go
	if err != nil {
		return nil, err
	}
	pane := created.Pane.String()
	// Exclude existing sessions when the normal scan has to infer a Codex rollout.
	v := n.panes.View()
	existing := make(map[string]bool, v.AgentCount())
	for id := range v.Agents() {
		existing[id] = true
	}
	if err := n.settleShell(ctx, pane); err != nil { // the fresh shell at rest first (shellsettle.go, #2570)
		return nil, n.startTabFailed(ctx, launch, created, ws, resume, err)
	}
	// A Codex wrapper is told to herdr as Codex (hostherdr.go); a compatible CLI is herdr's to detect. The node's
	// directory in front, the assistant's environment left out (agentenv.go).
	shells := n.startPaneShells(ctx, launch, created)
	// The first message keeps its line breaks only in a start file: typed out, the line may meet csh, which runs each
	// line on its own (typedArg), and Orca does not say which shell it opened.
	argShells := shells
	if !n.typesStartFile(launch, shells...) {
		argShells = nil
	}
	command := n.launcherCommand(launcher)
	var model, effort string
	execution := executionOption(options)
	if kind == ompAgent && resume == "" && execution.Model != "" {
		model = execution.Model
		command += " --model " + localShellQuote(model)
	}
	if model != "" || effort != "" {
		if prompt != "" {
			command += " --" // The first message is positional text, even when it begins with a dash.
		}
	}
	cmd := withHerdrAgent(typedHerdrAgent(launch, kind, shells...), otherAgentCommand(command, resume, prompt, argShells...))
	// Not in the agent sandbox (agentsandbox.go).
	n.notePaneStart(launcher)
	typed, err := n.runAgentCommand(ctx, launch, created, ws, "", n.agentStartCommand(cmd, localShellQuote, shells...), shells...) // typedstart.go
	if err != nil {
		return nil, err
	}
	defer typed.done()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var grace time.Time // when a family start gives up on the extension reporting the session (pifamily.go)
	for {
		select {
		case <-ctx.Done():
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			shown, _ := n.readPane(cleanupCtx, pane, "recent-unwrapped", 30)
			if strings.TrimSpace(shown) == "" { // A dialog at the top of a tall pane leaves the recent rows blank (#2351).
				shown, _ = n.readPane(cleanupCtx, pane, "visible", 30)
			}
			reclaim := n.canReclaimTimedOutStartPane(cleanupCtx, pane, kind, resume, existing)
			cancel()
			if reclaim {
				n.closeFailedStartTab(ctx, launch, created, ws, resume)
			}
			return nil, fmt.Errorf("wait for %s session: %w\n%s", kind, ctx.Err(), lastLines(shown, 12))
		case <-ticker.C:
		}
		if err := n.refreshHosts(ctx); err != nil {
			continue
		}
		var id string
		var agent host.Agent
		for candidate, a := range n.panes.View().Agents() {
			if a.PaneID == pane && a.Agent == kind && candidate != "" &&
				((resume == "" && !existing[candidate]) || candidate == resume) {
				id, agent = candidate, a
				break
			}
		}
		if id == "" {
			continue
		}
		if light.IsPiFamily(kind) && id == otherSession(agent) {
			// The host knows the pane but not its session yet: the extension may report it in a moment.
			if grace.IsZero() {
				grace = time.Now().Add(piFamilyIDGrace)
			}
			if time.Now().Before(grace) {
				continue
			}
		}
		id = n.state.startOtherAgent(ctx, id, n.resolveAlias, startPlaceOf(ctx, launch, pane, id), launcher, cwd, model, effort, resume != "")
		if effort != "" {
			n.noteModes(id, "", effort)
		}
		n.bindPane(pane, id)
		n.namePersonaTab(ctx, pane, id) // the tab was marked before the session was known (personatab.go)
		var session *proto.Session
		panes.WriteCurrent(id, n.resolveAlias, func(id string) { // this look at the pane may be the scan that names it
			session = n.sessionFor(id, agent)
			session.Agent = kind
			n.holdResume(ctx, launch, pane, id, agentLaunch{Agent: kind, Launcher: launcher, ID: id, Model: model, Effort: effort})
		})
		return session, nil
	}
}

func (n *Node) canReclaimTimedOutStartPane(ctx context.Context, pane, kind, resume string, existing map[string]bool) bool {
	_ = n.refreshHosts(ctx)
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	if v.Session(pane) != "" {
		return false
	}
	if _, kept := n.keptStarts[pane]; kept {
		return false
	}
	for candidate, a := range v.Agents() {
		if a.PaneID == pane && candidate != "" &&
			((resume == "" && !existing[candidate]) || candidate == resume) {
			return false
		}
	}
	return true
}
