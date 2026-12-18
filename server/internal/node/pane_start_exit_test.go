package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// exitFakeHost is an in-memory host whose foreground argv a test controls. It reports plain shell names through
// ForegroundNamer (what the old detector saw) and full argv through foregroundArgvNamer (#21297).
type exitFakeHost struct {
	*readinessFrames
	names []string
	argvs [][]string
}

func (h *exitFakeHost) PaneForeground(context.Context, host.PaneRef) ([]string, error) {
	return h.names, nil
}
func (h *exitFakeHost) PaneForegroundArgv(context.Context, host.PaneRef) ([][]string, error) {
	return h.argvs, nil
}

func newExitNode(t *testing.T, names []string, argvs [][]string) (*Node, *paneStartExit) {
	t.Helper()
	n, _ := testNode(t)
	frames := &readinessFrames{stateless: stateless{screenHost{bareHost: bareHost{kind: host.Orca}}}, frames: []string{"prompt\n"}}
	n.hosts = host.NewRegistry(&exitFakeHost{readinessFrames: frames, names: names, argvs: argvs})
	return n, &paneStartExit{file: filepath.Join(t.TempDir(), "agent-start-gone.sh")}
}

// Under load the foreground "shell" is Persona's own `zsh -ic … persona-codex-start …` wrapper (#21297).
func TestPaneStartExitOwnWrapperIsNotAnExit(t *testing.T) {
	n, p := newExitNode(t, []string{"zsh"}, [][]string{{"/usr/bin/zsh", "-ic", "builtin cd -- \"$1\"", "persona-codex-start", "/tmp/x", "--", "codex"}})
	p.since = time.Now().Add(-time.Hour)
	if err := p.check(context.Background(), n, "orca:t1:l1", "Codex", ". ~/.persona/agent-start-1.sh"); err != nil {
		t.Fatalf("Persona's own start wrapper must not be judged an exited Codex: %v", err)
	}
}

// A foreground shell whose argv sources agent-start-*.sh is the same wrapper even before persona-codex-start execs.
func TestPaneStartExitAgentStartScriptArgvIsOwnWrapper(t *testing.T) {
	if !startWrapperArgv([]string{"zsh", "-c", ". /home/u/.persona/agent-start-4019585618.sh"}) {
		t.Fatal("agent-start sourcing line must be recognised as the own wrapper")
	}
	if startWrapperArgv([]string{"-zsh"}) {
		t.Fatal("an interactive login shell must not look like the own wrapper")
	}
}

// Pane content that changes renews the stall window: a slow start that keeps drawing is progress, not an exit.
func TestPaneStartExitScreenProgressRenews(t *testing.T) {
	n, p := newExitNode(t, []string{"zsh"}, [][]string{{"-zsh"}})
	ctx := context.Background()
	pane := "orca:t1:l1"

	if err := p.check(ctx, n, pane, "Codex", "loading MCP…"); err != nil {
		t.Fatal(err)
	}
	p.since = time.Now().Add(-time.Hour)
	if err := p.check(ctx, n, pane, "Codex", "loading hooks…"); err != nil {
		t.Fatalf("a changed pane must renew the stall window, got %v", err)
	}
	if p.since.IsZero() || time.Since(p.since) > time.Second {
		t.Fatalf("progress did not restart the stall clock: since=%v", p.since)
	}
	p.since = time.Now().Add(-codexExitStallWait - time.Second)
	if err := p.check(ctx, n, pane, "Codex", "loading hooks…"); err == nil || !strings.Contains(err.Error(), "Codex exited during startup") {
		t.Fatalf("a static plain shell past the window must still fail fast, got %v", err)
	}
}

// The Codex stall window tolerates a high-load exec gap (longer than Claude's fixed short window).
func TestPaneStartExitEngineWindows(t *testing.T) {
	n, p := newExitNode(t, []string{"zsh"}, [][]string{{"-zsh"}})
	p.since = time.Now().Add(-claudeGoneWait - time.Second)
	if err := p.check(context.Background(), n, "orca:t1:l1", "Codex", "static"); err != nil {
		t.Fatalf("Codex should use its longer load-tolerant window: %v", err)
	}
	p2 := &paneStartExit{file: p.file, since: time.Now().Add(-claudeGoneWait - time.Second)}
	if err := p2.check(context.Background(), n, "orca:t1:l1", "Claude Code", "static"); err == nil || !strings.Contains(err.Error(), "Claude Code exited during startup") {
		t.Fatalf("Claude must keep its short gone window, got %v", err)
	}
}

// A marker that still exists means the start has not consumed its command yet: never an exit.
func TestPaneStartExitExistingMarkerWaits(t *testing.T) {
	n, p := newExitNode(t, []string{"zsh"}, [][]string{{"-zsh"}})
	if err := os.WriteFile(p.file, []byte(". codex\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.since = time.Now().Add(-time.Hour)
	if err := p.check(context.Background(), n, "orca:t1:l1", "Codex", "static"); err != nil {
		t.Fatalf("an unconsumed marker must not be judged exited: %v", err)
	}
}

// On herdr-core, foreground argv comes from the core's raw report: plain shell = exit, own wrapper = starting, no argv = conservative.
func TestPaneStartExitHerdrCoreForegroundArgv(t *testing.T) {
	n, _, hc, _ := hcNode(t)
	marker := filepath.Join(t.TempDir(), "agent-start-gone.sh")
	for _, tc := range []struct {
		name     string
		fg       map[string]any
		wantExit bool
	}{
		{"plain shell", map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish"}, "cwd": "/tmp/project"}, true},
		{"own wrapper", map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish", "-c", ". /home/u/.persona/agent-start-1.sh"}, "cwd": "/tmp/project"}, false},
		{"no argv", map[string]any{"pid": 4242, "name": "fish", "cwd": "/tmp/project"}, false},
	} {
		term := hcTerminal("t1", "", "", 4242, "", "/tmp/project", "", "", "")
		term["foreground"] = tc.fg
		hc.setTerminals(term)
		err := (&paneStartExit{file: marker, since: time.Now().Add(-time.Hour)}).check(context.Background(), n, "herdr-core:t1", "Codex", "static prompt")
		if tc.wantExit && (err == nil || !strings.Contains(err.Error(), "Codex exited during startup")) {
			t.Fatalf("%s: want startup exit, got %v", tc.name, err)
		} else if !tc.wantExit && err != nil {
			t.Fatalf("%s: want nil, got %v", tc.name, err)
		}
	}
}
