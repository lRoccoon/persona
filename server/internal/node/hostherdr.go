package node

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// herdrHost drives the client of the session the id names (hostherdr_sessions.go).
type herdrHost struct {
	c *herdr.Client // the node's own server: its ids are herdr's as they are
	// named are the account's other running herdr sessions, driven too; nil: c alone (newHerdrSessions).
	named     *herdrSessions
	listProcs func(context.Context) (map[int]proc, error) // nil uses listProcs; overridden in tests
}

// newHerdrHost is the herdr host on c, with the account's named sessions when c is the default server.
func newHerdrHost(c *herdr.Client, logf func(format string, args ...any)) *herdrHost {
	return &herdrHost{c: c, named: newHerdrSessions(c, logf)}
}

// herdrHosts is a registry holding only the herdr host on c.
func herdrHosts(c *herdr.Client) *host.Registry { return host.NewRegistry(&herdrHost{c: c}) }

var (
	_ host.Host         = (*herdrHost)(nil)
	_ host.Watcher      = (*herdrHost)(nil)
	_ host.Launcher     = (*herdrHost)(nil)
	_ host.Organizer    = (*herdrHost)(nil)
	_ host.SlotCloser   = (*herdrHost)(nil)
	_ host.Splitter     = (*herdrHost)(nil)
	_ host.Streamer     = (*herdrHost)(nil)
	_ host.Controller   = (*herdrHost)(nil)
	_ host.FullClienter = (*herdrHost)(nil)
	_ host.Worktreer    = (*herdrHost)(nil)
	_ host.EnvLauncher  = (*herdrHost)(nil)
	_ restingShell      = (*herdrHost)(nil)
)

// herdrPaneEnv is the variable herdr sets in every pane; herdrSessionEnv and herdrSocketEnv say which server's
// (herdr.EnvSession, #2196).
const (
	herdrPaneEnv    = nodeclient.HerdrPaneEnv
	herdrSessionEnv = nodeclient.HerdrSessionEnv
	herdrSocketEnv  = nodeclient.HerdrSocketEnv
)

// herdrAgentEnv tells herdr which agent a pane runs. herdr knows Claude and Codex by the foreground program's name
// (basename claude / claude-code, codex), so a wrapper that execs a binary of another name ("claude-2.1.318") was never
// seen as Claude: the start waited out claudeStartWait with Claude's input box on screen (#3454). herdr reads this
// variable from the foreground process's environment as it was exec'd (/proc/<pid>/environ, macOS KERN_PROCARGS2)
// before it looks at the name: herdr 0.7.1 on Linux, 0.7.5 on macOS; older ones and Windows ignore it. So the node
// puts it on the agent's own command only, `HERDR_AGENT=claude <launcher> …` where the pane's shell takes that form
// (typedHerdrAgent; codex-start sets it in the environment it execs): set on the pane's shell, or the tab's
// environment, it would be authoritative for everything run there later.
const herdrAgentEnv = "HERDR_AGENT"

// herdrAgentName is what herdr calls an agent of kind, "" for one it has no integration for (a compatible CLI: left to its
// own detection) and on Windows, where herdr does not read HERDR_AGENT. pi, the Cursor CLI and the Antigravity CLI
// are integrations herdr ships (herdr 0.9.5: pi, cursor, antigravity_cli), so a wrapper that execs them under another
// name is still recognised.
func herdrAgentName(kind string) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	switch kind {
	case "claude", "codex", piAgent, cursorAgent, agyAgent:
		return kind
	}
	return ""
}

// herdrAgentFor is the HERDR_AGENT value for an agent of kind started in launch's panes: herdrAgentName on herdr, ""
// on other hosts.
func herdrAgentFor(launch host.Launcher, kind string) string {
	if _, ok := launch.(*herdrHost); !ok {
		return ""
	}
	return herdrAgentName(kind)
}

// typedHerdrAgent is herdrAgentFor for a command typed into a pane whose shell is shells (the programs in front of
// it): "" unless they take `VAR=val cmd`, so csh, pwsh, nu, xonsh, elvish and a shell not known get the command as
// before, without it.
func typedHerdrAgent(launch host.Launcher, kind string, shells ...string) string {
	if !takesAssign(shells...) {
		return ""
	}
	return herdrAgentFor(launch, kind)
}

// takesAssign: shells (names or paths, "-zsh" for a login shell) are there and each is one of assignShells.
func takesAssign(shells ...string) bool {
	for _, s := range shells {
		if !assignShells[strings.TrimPrefix(filepath.Base(s), "-")] {
			return false
		}
	}
	return len(shells) > 0
}

// assignShells are the shells whose `VAR=val cmd` runs cmd with VAR set and leaves the shell without it (fish from
// 3.1): the ones the node types HERDR_AGENT in front for.
var assignShells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "mksh": true, "fish": true}

// withHerdrAgent is the command line cmd with HERDR_AGENT=agent in front, for the shell that runs it to put in the
// agent's environment alone; cmd as it is when agent is "".
func withHerdrAgent(agent, cmd string) string {
	if agent == "" {
		return cmd
	}
	return herdrAgentEnv + "=" + agent + " " + cmd
}

func (h *herdrHost) Kind() string    { return host.Herdr }
func (h *herdrHost) PaneEnv() string { return herdrPaneEnv }

func (h *herdrHost) Version(ctx context.Context) string { return h.c.Version(ctx) }

// Agent returns the agent in a usable pane. An undetected agent is marked ErrNoAgent.
func (h *herdrHost) Agent(ctx context.Context, pane host.PaneRef) (*host.Agent, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	a, err := agentInHerdrPane(ctx, t)
	if err != nil {
		return nil, err
	}
	out := fromHerdrAgent(t.session, *a)
	return &out, nil
}

func agentInHerdrPane(ctx context.Context, t herdrRoute) (*herdr.Agent, error) {
	a, err := t.c.AgentGet(ctx, t.id)
	if err != nil {
		return nil, herdrAgentError(err)
	}
	if a.RestoreError != "" {
		return nil, errTerminalFinished
	}
	if a.Agent == "" && a.AgentSession == nil {
		return a, nil
	}
	p, err := t.c.PaneGet(ctx, t.id)
	if err != nil {
		return nil, herdrPaneError(err)
	}
	if p.RestoreError != "" {
		return nil, errTerminalFinished
	}
	return a, nil
}

func herdrPaneError(err error) error {
	if herdr.IsErrorCode(err, "pane_not_found") {
		return host.Mark(err, errTerminalFinished)
	}
	return err
}

func herdrAgentError(err error) error {
	if herdr.IsErrorCode(err, "agent_not_found") {
		return host.Mark(err, host.ErrNoAgent)
	}
	return herdrPaneError(err)
}

func herdrBeforeInput(err error) error {
	if errors.Is(err, errTerminalFinished) {
		return host.Mark(err, host.ErrNotDelivered)
	}
	return err
}

func (h *herdrHost) Read(ctx context.Context, pane host.PaneRef, o host.ReadOpts) (string, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return "", err
	}
	if o.ANSI {
		text, err := t.c.PaneReadANSI(ctx, t.id, o.Source, o.Lines)
		return text, herdrPaneError(err)
	}
	text, err := t.c.PaneRead(ctx, t.id, o.Source, o.Lines)
	return text, herdrPaneError(err)
}

func (h *herdrHost) SendText(ctx context.Context, pane host.PaneRef, text string) error {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return err
	}
	return herdrBeforeInput(herdrPaneError(t.c.PaneSendText(ctx, t.id, text)))
}

// SendKeys presses the keys in order: by name, but home, end, page up and page down, which herdr 0.9 has no name for
// (send-keys answers invalid_key), go as the bytes an xterm sends for them (orcaKeyBytes) through pane.send_text,
// which writes them as they are (ctrl+End brings a scrolled-up Claude Code back to its end, #4537).
func (h *herdrHost) SendKeys(ctx context.Context, pane host.PaneRef, keys ...string) error {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return err
	}
	var named []string
	flush := func() error {
		if len(named) == 0 {
			return nil
		}
		err := herdrPaneError(t.c.PaneSendKeys(ctx, t.id, named...))
		named = nil
		return err
	}
	for _, k := range keys {
		b, ok := herdrUnnamedKey(k)
		if !ok {
			named = append(named, k)
			continue
		}
		if err := flush(); err != nil {
			return err
		}
		if err := t.c.PaneSendText(ctx, t.id, b); err != nil {
			return herdrPaneError(err)
		}
	}
	return flush()
}

// herdrUnnamedKey is the bytes of a key herdr has no name for (home, end, pageup, pagedown, with any modifiers);
// false for the others, which go by name.
func herdrUnnamedKey(k string) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(k))
	switch name[strings.LastIndex(name, "+")+1:] {
	case "home", "end", "pageup", "pagedown":
		return orcaKeyBytes(name)
	}
	return "", false
}

// Prompt submits through agent.prompt, or through separate paste and submit on Windows.
func (h *herdrHost) Prompt(ctx context.Context, pane host.PaneRef, text string) error {
	return h.prompt(ctx, pane, text, runtime.GOOS == "windows")
}

// On Windows, do not delegate multiline input to agent.prompt: the terminal's
// input path may interpret each newline as Enter. Keep the paste and submit
// separate, including for a fresh Claude or a compatible runtime.
func (h *herdrHost) prompt(ctx context.Context, pane host.PaneRef, text string, windows bool) error {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return err
	}
	if windows {
		before, err := agentInHerdrPane(ctx, t)
		if err != nil {
			return herdrBeforeInput(err)
		}
		if before == nil || before.Agent == "" {
			return host.ErrNoAgent
		}
		if before.AgentStatus == "blocked" {
			return host.Mark(host.Mark(host.ErrAgentBlocked, host.ErrNotDelivered), host.ErrDialogOpen)
		}
		if err := t.c.PaneSendText(ctx, t.id, pasteStart+inertControls(text)+pasteEnd); err != nil {
			return herdrBeforeInput(herdrPaneError(err))
		}
		select {
		case <-ctx.Done():
			return ctx.Err() // pasted, but not submitted: delivery is unknown
		case <-time.After(orcaPasteGap(text)):
		}
		after, err := agentInHerdrPane(ctx, t)
		if err != nil {
			unverified := errors.New(i18n.T(i18n.Default, "node-terminal-input.unverified_after_paste", i18n.Args{"reason": err.Error()}))
			if errors.Is(err, errTerminalFinished) {
				return host.Mark(unverified, errTerminalFinished)
			}
			return unverified
		}
		if after == nil || after.Agent != before.Agent || after.SessionID() != before.SessionID() || after.AgentStatus == "blocked" {
			return errors.New(i18n.T(i18n.Default, "node-terminal-input.changed_after_paste"))
		}
		return herdrPaneError(t.c.PaneSendKeys(ctx, t.id, "enter"))
	}
	err = t.c.AgentPrompt(ctx, t.id, text)
	var he *herdr.Error
	if errors.As(err, &he) && he.Code == "agent_not_ready" {
		// herdr 0.9.5 uses the same pre-input refusal for an unknown label and a
		// pending managed launch. Only the reported compatible CLI may take a paste.
		if he.Message == "agent "+t.id+" is not an active named agent" {
			a, getErr := t.c.AgentGet(ctx, t.id)
			if getErr == nil && normalizeHerdrAgent(a.Agent) == traexAgent && !a.LaunchPending && a.AgentStatus != "blocked" {
				err = host.Mark(err, host.ErrNoAgent)
			}
		}
		return host.Mark(err, host.ErrNotDelivered)
	}
	if herdr.IsBlocked(err) {
		return host.Mark(host.Mark(host.Mark(err, host.ErrAgentBlocked), host.ErrNotDelivered), host.ErrDialogOpen)
	}
	return herdrBeforeInput(herdrAgentError(err))
}

func (h *herdrHost) PaneProcesses(ctx context.Context, pane host.PaneRef) ([]int, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	return t.c.PaneProcesses(ctx, t.id)
}

// herdrProcessName names a foreground process by argv0, else argv[0] (herdr 0.9.5+), else its process name.
func herdrProcessName(p herdr.Process) string {
	if p.Argv0 != "" {
		return p.Argv0
	}
	if len(p.Argv) > 0 && p.Argv[0] != "" {
		return p.Argv[0]
	}
	return p.Name
}

// PaneForeground names each foreground program by what it was started as (argv0 / argv[0]), else its process name.
func (h *herdrHost) PaneForeground(ctx context.Context, pane host.PaneRef) ([]string, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	procs, err := t.c.PaneForeground(ctx, t.id)
	if err != nil {
		return nil, herdrPaneError(err)
	}
	names := make([]string, 0, len(procs))
	for _, p := range procs {
		names = append(names, herdrProcessName(p))
	}
	return names, nil
}

// PaneForegroundArgv reports each foreground process's full argument vector when herdr provides it (0.9.5+), else a
// one-word vector built from argv0/name. Exit detection uses it to recognise Persona's own start wrapper (#21297).
func (h *herdrHost) PaneForegroundArgv(ctx context.Context, pane host.PaneRef) ([][]string, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	procs, err := t.c.PaneForeground(ctx, t.id)
	if err != nil {
		return nil, err
	}
	argvs := make([][]string, 0, len(procs))
	for _, p := range procs {
		if len(p.Argv) > 0 {
			argvs = append(argvs, p.Argv)
			continue
		}
		name := p.Argv0
		if name == "" {
			name = p.Name
		}
		argvs = append(argvs, []string{name})
	}
	return argvs, nil
}

// PaneShellAtRest reports whether pane holds only an interactive shell at rest: every foreground process is a shell
// not running a script or -c command, and when herdr reports a live shell PID on this machine it has no background or
// stopped child processes.
func (h *herdrHost) PaneShellAtRest(ctx context.Context, pane host.PaneRef) (bool, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return false, err
	}
	shellPID, foreground, err := t.c.PaneShellProcesses(ctx, t.id)
	if err != nil {
		return false, herdrPaneError(err)
	}
	if len(foreground) == 0 {
		return false, nil
	}
	for _, p := range foreground {
		if !shellProgram(herdrProcessName(p)) {
			return false, nil
		}
		if len(p.Argv) > 1 && shellRunsCommand(&herdrcore.Foreground{Argv: p.Argv}) {
			return false, nil
		}
	}
	if shellPID > 1 {
		readProcs := h.listProcs
		if readProcs == nil {
			readProcs = listProcs
		}
		procs, err := readProcs(ctx)
		if err != nil {
			return false, err
		}
		if _, shellAlive := procs[shellPID]; shellAlive {
			for pid, pr := range procs {
				if pid != shellPID && pr.ppid == shellPID && !shellPromptHelper(pr.cmd) {
					return false, nil
				}
			}
		}
	}
	return true, nil
}

// shellPromptHelper reports whether a shell's child is a long-lived helper its prompt theme starts (powerlevel10k's
// gitstatusd, named gitstatusd-<os>-<arch>; Linux truncates the name to 15 bytes), not a job the user runs.
func shellPromptHelper(cmd string) bool { return strings.HasPrefix(filepath.Base(cmd), "gitstatusd") }

func (h *herdrHost) ReportMetadata(ctx context.Context, pane host.PaneRef, source string, tokens map[string]*string) error {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return err
	}
	return t.c.PaneReportMetadata(ctx, t.id, source, tokens)
}

// PaneReportResume is herdr.Client.PaneReportResume on the pane's session (herdrresume.go).
func (h *herdrHost) PaneReportResume(ctx context.Context, pane host.PaneRef, source, agent, sessionID string, argv []string) error {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return err
	}
	return t.c.PaneReportResume(ctx, t.id, source, agent, sessionID, argv)
}

// serverID is herdr.Client.ServerID of the server the pane is in; "" when it cannot tell.
func (h *herdrHost) serverID(ctx context.Context, pane host.PaneRef) string {
	t, err := h.target(ctx, pane.ID)
	if err != nil || t.c == nil {
		return ""
	}
	return t.c.ServerID()
}

// serverVersion is herdr.Client.ServerVersion of the server the pane is in; "" when it cannot tell.
func (h *herdrHost) serverVersion(ctx context.Context, pane host.PaneRef) string {
	t, err := h.target(ctx, pane.ID)
	if err != nil || t.c == nil {
		return ""
	}
	return t.c.ServerVersion(ctx)
}

// has runs `herdr <args> --help` once per herdr binary path: whether this herdr knows the command.
func (h *herdrHost) has(cache *herdrSupportCache, args ...string) bool {
	return cache.getOrProbe(h.c.Bin, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, h.c.Bin, append(args, "--help")...).Run() == nil
	})
}
