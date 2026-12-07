//go:build !windows

package node

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
)

// startOwnershipChild starts a long-lived child in its own process group (PGID == child pid). The exact-pid and
// same-PGID ownership checks cannot match a different tracked leader pid for it, so claiming it proves the
// parent-chain walk. It stands in for the Claude Code process in the assistant-tui bridge's private tmux pane.
func startOwnershipChild(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a sleep child for the ownership chain test: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

// Interactive Claude Code (claude_interactive / assistant-tui) tracks the assistant-tui bridge pid, while the
// Claude that writes sessions/<pid>.json runs in the bridge's private tmux pane in tmux's own process group and is
// a descendant of the bridge through the private tmux server. The ownership predicate must claim that descendant via
// the parent chain; a pid with no chain to the tracked identities (a dead/unrelated pid, or a desktop/terminal
// Claude) stays external and keeps the open-elsewhere protection.
func TestClaudeOpenElsewhereOwnsInteractiveTuiDescendant(t *testing.T) {
	child := startOwnershipChild(t) // the tmux-pane Claude: own PGID, parented by this test process
	bridge := os.Getpid()           // the tracked assistant-tui bridge, an ancestor of the child

	leaders := map[int]struct{}{bridge: {}}
	if !claudeSessionPidOwned(child, leaders) {
		t.Fatal("the private-tmux pane Claude (a descendant in its own process group) was not owned via the parent chain")
	}
	if !claudeSessionPidOwned(bridge, leaders) {
		t.Fatal("the tracked bridge pid itself was not owned by exact pid")
	}
	if claudeSessionPidOwned(deadPID, leaders) {
		t.Fatal("an unrelated/dead pid was claimed as the node's own process tree")
	}

	// Through the real sessions scan: a sessions/<child>.json record naming the conversation is the node's own TUI
	// tree when the bridge pid is excluded as a owned identity, so the warm heal's guard sees no external Claude.
	n, _, home := herdrNode(t)
	const id = "0bd545f1-681d-4d98-bf5a-eb7c1251a0f0"
	writeClaudeSession(t, home, child, id, "cli")
	if _, _, ok := n.claudeOpenElsewhereExcept(id, bridge); ok {
		t.Fatal("the TUI pane Claude's session record was reported as an external Claude despite the bridge ancestry")
	}
	// The unfiltered guard (the post-stop defense in depth) still sees the live record as open elsewhere while
	// the tree is alive: it protects the transcript if the owned process was not fully reaped.
	if _, _, ok := n.claudeOpenElsewhere(id); !ok {
		t.Fatal("the live TUI session record was not visible to the unfiltered open-elsewhere guard")
	}
}
