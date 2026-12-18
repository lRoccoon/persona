package herdr

import (
	"context"
	"runtime"
	"slices"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
)

// agentForegrounds puts the agent in front where herdr-core names a program above it. On Windows herdr-core reports
// the first program its shell started (for example Git Bash running claude.exe, #11214). On Linux and macOS it
// reports the foreground process-group leader, so a non-exec shell wrapper (for example a bash script that sets up a
// temporary config and traps EXIT instead of exec'ing claude) or another launcher wrapper (node, env, python) hides
// the real agent beneath it (#18630). A terminal whose foreground is a wrapper gets the nearest supported agent below
// that program instead, with its own pid (the one Claude Code names ~/.claude/sessions/<pid>.json by). Plain
// interactive shells on Unix and nested classic herdr clients are left untouched so backgrounded or nested sessions
// are never claimed. The process table is read at most once per call, and only when some terminal needs it.
func agentForegrounds(ctx context.Context, ts []herdrcore.Terminal, readProcs hostproc.Lister) {
	agentForegroundsForOS(ctx, ts, runtime.GOOS, readProcs)
}

func agentForegroundsForOS(ctx context.Context, ts []herdrcore.Terminal, goos string, readProcs hostproc.Lister) {
	if readProcs == nil {
		readProcs = defaultProcLister
	}
	var children map[int][]int
	var procs map[int]hostproc.Proc
	for i := range ts {
		fg := ts[i].Foreground
		if !shouldResolveAgentBelow(fg, goos) {
			continue
		}
		if procs == nil {
			var err error
			if procs, err = readProcs(ctx); err != nil {
				return
			}
			children = hostproc.Children(procs)
		}
		if pid := hostproc.AgentBelow(procs, children, fg.Pid); pid > 0 {
			name := procs[pid].Cmd()
			ts[i].Foreground = &herdrcore.Foreground{Pid: pid, Name: name, Argv: []string{name}, Cwd: fg.Cwd}
		}
	}
}

// shouldResolveAgentBelow reports whether fg may be a wrapper hiding a coding agent process below it.
func shouldResolveAgentBelow(fg *herdrcore.Foreground, goos string) bool {
	if fg == nil || fg.Pid <= 0 || nestedHerdr(fg) {
		return false
	}
	if host.AgentProgram(fg.Name) != "" || len(fg.Argv) > 0 && host.AgentProgram(fg.Argv[0]) != "" {
		return false
	}
	// On Unix, an interactive shell at its prompt may own backgrounded or stopped (& / Ctrl+Z) agents in other
	// process groups: only descend from a shell when it was invoked to run a script or -c command.
	if goos != "windows" && isShell(fg) && !hostproc.ShellRunsCommand(fg.Argv) {
		return false
	}
	return true
}

// PaneForegroundArgv reports the foreground process's argument vector from herdr-core's raw report, plus any
// supported coding agent resolved beneath a non-exec wrapper (agentForegrounds). A report without argv (only a name)
// is not reliable enough to tell Persona's own start wrapper from a shell back at its prompt, so it yields nothing:
// exit detection then stays conservative rather than declaring a slow start dead. Keeping the raw argv lets exit
// detection recognise Persona's own start wrapper and a plain shell at its prompt, while appending a resolved child
// agent prevents a non-exec shell wrapper with a live agent child from looking like an idle shell.
func (h *CoreHost) PaneForegroundArgv(ctx context.Context, pane host.PaneRef) ([][]string, error) {
	t, err := h.RawTerminal(ctx, pane.ID)
	if err != nil {
		return nil, hcErr(err)
	}
	if t.Foreground == nil || len(t.Foreground.Argv) == 0 {
		return nil, nil
	}
	raw := slices.Clone(t.Foreground.Argv)
	argvs := [][]string{raw}
	ts := []herdrcore.Terminal{*t}
	agentForegrounds(ctx, ts, h.listProcs)
	if fg := ts[0].Foreground; fg != nil && fg.Pid != t.Foreground.Pid && len(fg.Argv) > 0 {
		argvs = append(argvs, slices.Clone(fg.Argv))
	}
	return argvs, nil
}
