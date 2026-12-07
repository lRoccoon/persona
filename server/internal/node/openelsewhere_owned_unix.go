//go:build !windows

package node

import (
	"syscall"

	"github.com/nwverse/persona/server/internal/procinfo"
)

// claudeSessionPidOwned reports whether a sessions/<pid>.json record belongs to one of the node's own launched
// process identities (the leaders map holds the tracked process pids, e.g. the conversation's launched command).
// A record pid that is itself a tracked leader matches exactly; otherwise it matches when it shares a leader's
// process group (a shell wrapper launched with Setpgid spawns the real Claude Code as a child in the same group,
// and that child writes the sessions file). Interactive Claude Code (claude_interactive / assistant-tui) is a
// deeper tree: the tracked pid is the assistant-tui bridge, which runs a private foreground tmux server as its
// child; tmux starts the pane's shell (which execs Claude Code) in a process group of its own, so the Claude that
// writes sessions/<pid>.json is neither the bridge pid nor in the bridge's group. The parent chain is therefore
// walked (bounded and cycle-guarded) to claim such a descendant. A pid in another group or ancestry (a Claude
// opened in the desktop app or an undriven terminal) is not owned.
func claudeSessionPidOwned(pid int, leaders map[int]struct{}) bool {
	if _, ok := leaders[pid]; ok {
		return true
	}
	for leader := range leaders {
		if leader <= 0 {
			continue
		}
		if pgid, err := syscall.Getpgid(pid); err == nil && pgid == leader {
			return true
		}
	}
	return claudePidDescendsFrom(pid, leaders)
}

// claudePidDescendsFrom reports whether pid's parent chain reaches one of leaders. The walk is bounded to a
// realistic process-tree depth and guards against cycles; platforms where procinfo.Parent cannot inspect the chain
// (it returns procinfo.ErrUnknown) report false, leaving the exact-pid and process-group checks in force.
func claudePidDescendsFrom(pid int, leaders map[int]struct{}) bool {
	cur := pid
	seen := map[int]bool{}
	for hop := 0; hop < 64 && cur > 1; hop++ {
		if seen[cur] {
			return false
		}
		seen[cur] = true
		parent, err := procinfo.Parent(cur)
		if err != nil || parent <= 0 || parent == cur {
			return false
		}
		if _, ok := leaders[parent]; ok {
			return true
		}
		cur = parent
	}
	return false
}
