package herdr

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

const hcCwd = "/tmp/hcproj"

func TestHerdrCoreStatusAndAgent(t *testing.T) {
	cases := []struct {
		app, state, fg string
		agent, status  string
	}{
		{"claude-code", "working", "claude", "claude", proto.StatusWorking},
		{"claude-code", "blocked", "claude", "claude", proto.StatusBlocked},
		{"claude-code", "done", "claude", "claude", proto.StatusDone},
		{"claude-code", "idle", "claude", "claude", proto.StatusIdle},
		{"claude-code", "error", "claude", "claude", proto.StatusUnknown},
		{"codex", "working", "codex", "codex", proto.StatusWorking},
		{"traex", "working", "traex", traexAgent, proto.StatusWorking},
		{"traecli", "done", "traecli", traexAgent, proto.StatusDone},
		{"codex", "done", "traecli", traexAgent, proto.StatusDone},
		{"grok-build", "idle", "grok", "", ""},
		{"", "", "claude", "claude", proto.StatusUnknown},
		{"", "", "/opt/bin/codex", "codex", proto.StatusUnknown},
		{"", "", "/opt/bin/traecli", traexAgent, proto.StatusUnknown},
		{"", "", "zsh", "", ""},
		{"claude-code", "done", "zsh", "", ""},
		{"claude-code", "done", "-zsh", "", ""},
		{"claude-code", "working", "", "", ""},
		{"claude-code", "working", "herdr", "", ""},
	}
	for _, c := range cases {
		var tm herdrcore.Terminal
		tm.Address, tm.Cwd = "t1", hcCwd
		if c.app != "" {
			tm.Status = &herdrcore.Status{App: c.app, State: c.state}
		}
		if c.fg != "" {
			tm.Foreground = &herdrcore.Foreground{Pid: 1, Name: "2.1.0", Argv: []string{c.fg}}
		}
		a := fromTerminal(tm)
		if a.Agent != c.agent || a.AgentStatus != c.status || a.PaneID != "herdr-core:t1" {
			t.Errorf("%s/%s/%s: agent %q status %q pane %q", c.app, c.state, c.fg, a.Agent, a.AgentStatus, a.PaneID)
		}
	}
	if got := stripSpinner("✳ fix the build"); got != "fix the build" {
		t.Errorf("stripSpinner = %q", got)
	}
}

func TestHerdrCoreOSC7501Metadata(t *testing.T) {
	hc := newFakeHC(t)
	h := hcHost(hc)
	for _, tc := range []struct {
		state, kind, foreground string
		wantState               dialogwire.OSC7501State
		wantKind                dialogwire.OSC7501Kind
		authoritative           bool
	}{
		{"blocked", "permission", "claude", dialogwire.OSC7501Blocked, dialogwire.OSC7501Permission, true},
		{"blocked", "question", "claude", dialogwire.OSC7501Blocked, dialogwire.OSC7501Question, true},
		{"blocked", "auth", "claude", dialogwire.OSC7501Blocked, dialogwire.OSC7501Auth, true},
		{"blocked", "future", "claude", dialogwire.OSC7501Blocked, dialogwire.OSC7501KindUnknown, true},
		{"future", "", "claude", dialogwire.OSC7501Unknown, dialogwire.OSC7501KindUnknown, false},
		{"working", "permission", "claude", dialogwire.OSC7501Working, dialogwire.OSC7501Permission, false},
		{"error", "", "claude", dialogwire.OSC7501Error, dialogwire.OSC7501KindUnknown, false},
		{"idle", "", "codex", dialogwire.OSC7501Idle, dialogwire.OSC7501KindUnknown, false},
	} {
		t.Run(tc.state+"/"+tc.kind+"/"+tc.foreground, func(t *testing.T) {
			terminal := hcTerminal("t1", "claude-code", tc.state, 4242, tc.foreground, hcCwd, "", "", "")
			const message = "Please review this request"
			terminal["status"] = map[string]any{"app": "claude-code", "state": tc.state, "kind": tc.kind, "msg": message}
			hc.setTerminals(terminal)
			agents, err := h.Agents(t.Context())
			if err != nil || len(agents) != 1 {
				t.Fatalf("agents: %+v, %v", agents, err)
			}
			want := dialogwire.OSC7501Status{App: "claude-code", State: tc.wantState, Kind: tc.wantKind,
				Message: message, Authoritative: tc.authoritative}
			if got := agents[0].OSC7501; got == nil || *got != want {
				t.Fatalf("OSC 7501 = %+v, want %+v", got, want)
			}
		})
	}
}

func TestHerdrCoreWindowsPowerShellIsAShell(t *testing.T) {
	for _, name := range []string{"powershell.exe", `C:\WINDOWS\System32\WindowsPowerShell\v1.0\powershell.exe`, "pwsh.exe", "PowerShell.EXE", "zsh", "-bash"} {
		if !hcShell(name) {
			t.Errorf("hcShell(%q) = false", name)
		}
	}
	for _, name := range []string{"claude.exe", "node", "cmd.exe", ""} {
		if hcShell(name) {
			t.Errorf("hcShell(%q) = true", name)
		}
	}
	fg := herdrcore.Foreground{Pid: 1, Name: "powershell.exe", Argv: []string{`C:\WINDOWS\System32\WindowsPowerShell\v1.0\powershell.exe`, "-NoExit"}}
	if !isShell(&fg) {
		t.Errorf("isShell(%+v) = false", fg)
	}
}

func TestHerdrCoreAgentBelowTheReportedForeground(t *testing.T) {
	table := map[int]hostproc.Proc{
		10: hostproc.NewProc(0, "", "powershell.exe"),
		20: hostproc.NewProc(10, "", "bash.exe"), 21: hostproc.NewProc(20, "", "bash.exe"), 22: hostproc.NewProc(21, "", "bash.exe"),
		30: hostproc.NewProc(22, "", "claude.exe"), 31: hostproc.NewProc(30, "", "claude.exe"), 32: hostproc.NewProc(30, "", "bash.exe"),
		40: hostproc.NewProc(10, "", "node.exe"),
	}
	children := hostproc.Children(table)
	if got := hostproc.AgentBelow(table, children, 20); got != 30 {
		t.Errorf("agentBelow(20) = %d, want 30", got)
	}
	if got := hostproc.AgentBelow(table, children, 40); got != 0 {
		t.Errorf("agentBelow(40) = %d, want none", got)
	}
	cycle := map[int]hostproc.Proc{1: hostproc.NewProc(2, "", "bash.exe"), 2: hostproc.NewProc(1, "", "bash.exe")}
	if got := hostproc.AgentBelow(cycle, hostproc.Children(cycle), 1); got != 0 {
		t.Errorf("agentBelow in a cycle = %d", got)
	}
	tm := herdrcore.Terminal{Address: "t3", State: "live", Foreground: &herdrcore.Foreground{Pid: 30, Name: "claude.exe", Argv: []string{"claude.exe"}}}
	if a := fromTerminal(tm); a.Agent != "claude" {
		t.Errorf("claude.exe in front: agent %q", a.Agent)
	}
}

func TestHerdrCoreWrapperForegroundOnUnix(t *testing.T) {
	procs := map[int]hostproc.Proc{
		100: hostproc.NewProc(0, "", "bash"),
		200: hostproc.NewProc(100, "", "bash"),
		201: hostproc.NewProc(200, "", "claude"),
		300: hostproc.NewProc(100, "", "sh"),
		301: hostproc.NewProc(300, "", "claude"),
		400: hostproc.NewProc(100, "", "node"),
		401: hostproc.NewProc(400, "", "codex"),
		500: hostproc.NewProc(100, "", "bash"),
		501: hostproc.NewProc(500, "", "claude"),
		600: hostproc.NewProc(100, "", "bash"),
		601: hostproc.NewProc(600, "", "herdr"),
		602: hostproc.NewProc(601, "", "claude"),
		700: hostproc.NewProc(100, "", "herdr"),
		701: hostproc.NewProc(700, "", "claude"),
	}

	for _, tc := range []struct {
		argv []string
		want bool
	}{
		{[]string{"bash", "/usr/local/bin/claude-wrapper"}, true},
		{[]string{"/bin/sh", "-c", "claude"}, true},
		{[]string{"bash", "-lc", "claude"}, true},
		{[]string{"bash", "-o", "pipefail", "/usr/local/bin/wrapper"}, true},
		{[]string{"bash", "--", "/usr/local/bin/wrapper"}, true},
		{[]string{"fish", "--command=codex --model gpt-5"}, true},
		{[]string{"fish", "--command", "codex --model gpt-5"}, true},
		{[]string{"fish", "--debug-output", "/tmp/fish.log", "/tmp/custom-launch.sh"}, true},
		{[]string{"-zsh"}, false},
		{[]string{"bash"}, false},
		{[]string{"/bin/bash", "-i"}, false},
		{[]string{"/bin/bash", "--init-file", "/tmp/rc.bash", "-i"}, false},
		{[]string{"/bin/bash", "--rcfile", "/tmp/rc", "-l"}, false},
		{[]string{"fish", "--debug-output", "/tmp/fish.log", "-i"}, false},
		{[]string{"fish", "--debug-output=/tmp/fish.log", "-i"}, false},
		{[]string{"bash", "-o", "vi", "-i"}, false},
		{[]string{"bash", "-s", "arg1"}, false},
		{[]string{"bash", "--"}, false},
	} {
		if got := hostproc.ShellRunsCommand(tc.argv); got != tc.want {
			t.Errorf("ShellRunsCommand(%q) = %v, want %v", tc.argv, got, tc.want)
		}
	}

	var calls int
	read := func(context.Context) (map[int]hostproc.Proc, error) {
		calls++
		return procs, nil
	}
	idle := []herdrcore.Terminal{
		{Address: "t-direct", Pid: 100, State: "live", Foreground: &herdrcore.Foreground{Pid: 201, Name: "claude", Argv: []string{"claude"}}},
		{Address: "t-idle", Pid: 500, State: "live", Status: &herdrcore.Status{App: "claude-code", State: "done"},
			Foreground: &herdrcore.Foreground{Pid: 500, Name: "bash", Argv: []string{"/bin/bash", "--init-file", "/tmp/rc.bash", "-i"}}},
		{Address: "t-herdr", Pid: 100, State: "live", Status: &herdrcore.Status{App: "claude-code", State: "working"},
			Foreground: &herdrcore.Foreground{Pid: 700, Name: "herdr", Argv: []string{"/usr/local/bin/herdr"}}},
	}
	agentForegroundsForOS(context.Background(), idle, "linux", read)
	if calls != 0 {
		t.Fatalf("readProcs called %d times for direct/idle/herdr terminals, want 0", calls)
	}
	if a := fromTerminal(idle[1]); a.Agent != "" {
		t.Errorf("idle interactive shell with background claude claimed agent %q", a.Agent)
	}

	ts := []herdrcore.Terminal{
		{Address: "t-bash-wrap", Pid: 100, State: "live", Cwd: hcCwd,
			Status:     &herdrcore.Status{App: "claude-code", State: "done"},
			Foreground: &herdrcore.Foreground{Pid: 200, Name: "bash", Argv: []string{"bash", "/usr/local/bin/claude-wrapper"}, Cwd: hcCwd}},
		{Address: "t-sh-c", Pid: 100, State: "live", Cwd: hcCwd,
			Status:     &herdrcore.Status{App: "claude-code", State: "working"},
			Foreground: &herdrcore.Foreground{Pid: 300, Name: "sh", Argv: []string{"/bin/sh", "-c", "claude --model foo"}, Cwd: hcCwd}},
		{Address: "t-node-wrap", Pid: 100, State: "live", Cwd: hcCwd,
			Status:     &herdrcore.Status{App: "codex", State: "idle"},
			Foreground: &herdrcore.Foreground{Pid: 400, Name: "node", Argv: []string{"node", "/usr/local/bin/codex-wrapper.js"}, Cwd: hcCwd}},
		{Address: "t-wrap-herdr", Pid: 100, State: "live", Cwd: hcCwd,
			Status:     &herdrcore.Status{App: "claude-code", State: "working"},
			Foreground: &herdrcore.Foreground{Pid: 600, Name: "bash", Argv: []string{"bash", "/usr/local/bin/herdr-wrapper"}, Cwd: hcCwd}},
	}
	agentForegroundsForOS(context.Background(), ts, "linux", read)
	if calls != 1 {
		t.Fatalf("readProcs called %d times across 4 terminals, want 1", calls)
	}
	if got := fromTerminal(ts[0]); got.Agent != "claude" || got.AgentStatus != proto.StatusDone || got.ForegroundPID != 201 {
		t.Errorf("bash wrapper: got %+v, want claude done pid 201", got)
	}
	if got := fromTerminal(ts[1]); got.Agent != "claude" || got.AgentStatus != proto.StatusWorking || got.ForegroundPID != 301 {
		t.Errorf("sh -c wrapper: got %+v, want claude working pid 301", got)
	}
	if got := fromTerminal(ts[2]); got.Agent != "codex" || got.AgentStatus != proto.StatusIdle || got.ForegroundPID != 401 {
		t.Errorf("node wrapper: got %+v, want codex idle pid 401", got)
	}
	if got := fromTerminal(ts[3]); got.Agent != "" {
		t.Errorf("wrapper launching nested herdr claimed agent %q, want empty", got.Agent)
	}
}

func TestHerdrCoreSkipsANestedHerdr(t *testing.T) {
	for _, fg := range []herdrcore.Foreground{{Pid: 1, Name: "herdr"}, {Pid: 1, Name: "x", Argv: []string{"herdr"}}} {
		tm := herdrcore.Terminal{Address: "t2", Status: &herdrcore.Status{App: "claude-code", State: "idle"}, Foreground: &fg}
		if a := fromTerminal(tm); a.Agent != "" {
			t.Errorf("%+v: agent %q", fg, a.Agent)
		}
	}
}

func TestHerdrCorePaneForegroundArgvUsesRawReport(t *testing.T) {
	hc := newFakeHC(t)
	h := hcHost(hc)
	// CoreHost deliberately does not implement host.ForegroundNamer: generic shell-name checks (close, typing,
	// launcher switch, Run Agent Here) must stay closed for herdr-core, which cannot prove a pane is at rest.
	if _, ok := any(h).(host.ForegroundNamer); ok {
		t.Fatal("CoreHost must not satisfy host.ForegroundNamer")
	}
	pane := host.PaneRef{Kind: host.HerdrCore, ID: "t1"}
	// A plain interactive shell at its prompt reports its raw argv so startup exit detection can detect an exit.
	term := hcTerminal("t1", "", "", 4242, "", hcCwd, "", "", "")
	term["foreground"] = map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish"}, "cwd": hcCwd}
	hc.setTerminals(term)
	argvs, err := h.PaneForegroundArgv(t.Context(), pane)
	if err != nil || len(argvs) != 1 || len(argvs[0]) != 1 || argvs[0][0] != "/usr/bin/fish" {
		t.Fatalf("PaneForegroundArgv = %v, %v; want [[/usr/bin/fish]]", argvs, err)
	}
	// Persona's own start wrapper (before the agent launches) reports its raw argv unchanged.
	term["foreground"] = map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish", "-c", "persona-codex-start /tmp/x"}, "cwd": hcCwd}
	hc.setTerminals(term)
	argvs, err = h.PaneForegroundArgv(t.Context(), pane)
	if err != nil || len(argvs) != 1 || len(argvs[0]) != 3 || argvs[0][2] != "persona-codex-start /tmp/x" {
		t.Fatalf("PaneForegroundArgv wrapper = %v, %v", argvs, err)
	}
	// A report without argv (name only) cannot tell a running script/wrapper from an idle shell: nothing is reported.
	term["foreground"] = map[string]any{"pid": 4242, "name": "fish", "cwd": hcCwd}
	hc.setTerminals(term)
	if argvs, err := h.PaneForegroundArgv(t.Context(), pane); err != nil || len(argvs) != 0 {
		t.Fatalf("PaneForegroundArgv without argv = %v, %v; want none", argvs, err)
	}
	// A terminal with no foreground program names nothing.
	term = hcTerminal("t1", "", "", 0, "", hcCwd, "", "", "")
	hc.setTerminals(term)
	if argvs, err := h.PaneForegroundArgv(t.Context(), pane); err != nil || len(argvs) != 0 {
		t.Fatalf("PaneForegroundArgv empty = %v, %v", argvs, err)
	}
	// A non-exec shell wrapper with a live coding agent child reports both the raw wrapper argv and the resolved
	// child agent so startup exit detection never misclassifies a live wrapped agent as an idle shell.
	wrappedHost := NewCoreHost(h.c, WithProcLister(func(context.Context) (map[int]hostproc.Proc, error) {
		return map[int]hostproc.Proc{
			200: hostproc.NewProc(100, "", "bash"),
			201: hostproc.NewProc(200, "", "codex"),
		}, nil
	}))
	term = hcTerminal("t1", "", "", 200, "", hcCwd, "", "", "")
	term["foreground"] = map[string]any{"pid": 200, "name": "bash", "argv": []string{"/bin/bash", "/usr/local/bin/codex-wrapper.sh"}, "cwd": hcCwd}
	hc.setTerminals(term)
	argvs, err = wrappedHost.PaneForegroundArgv(t.Context(), pane)
	if err != nil || len(argvs) != 2 || argvs[0][0] != "/bin/bash" || argvs[1][0] != "codex" {
		t.Fatalf("PaneForegroundArgv non-exec wrapper with live agent = %v, %v; want wrapper + codex", argvs, err)
	}
}
