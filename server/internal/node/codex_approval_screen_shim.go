package node

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/screen"
)

// codexApprovalPane identifies a live terminal occupant during one app-server
// connection. A child uses the ancestor's pane unless it has a pane of its own.
type codexApprovalPane struct {
	session, pane string
	pid           int
	remote        *codexRemote
}

type codexApprovalRequest struct{ thread, id string }

type codexApprovalEvidence struct {
	command string
	settled uint64 // settlement sequence, zero until the app-server confirms resolution
}

func liveCodexApprovalPane(a host.Agent) bool { return codexask.LiveApprovalPane(a) }

// codexApprovalCardView also looks above the capture when its bottom rows look
// like a dialog but have no recognizable title. Keep the original capture and
// revision, and use the larger read only when both reads show the same rows.
func (n *Node) codexApprovalCardView(ctx context.Context, pane, text string) screen.CodexScreen {
	view := screen.ReadCodex(text)
	if view.View != screen.CodexDialog {
		return view
	}
	whole, err := n.readPane(ctx, pane, "visible", screen.DialogPaneLines)
	if err != nil {
		return view
	}
	rows, full := contentRows(screenRows(text)), contentRows(screenRows(whole))
	if len(full) <= len(rows) || !slices.Equal(rows, full[len(full)-len(rows):]) {
		return view
	}
	if approval := screen.NativeCodexApproval(whole); approval != nil {
		return screen.CodexScreen{View: screen.CodexApproval, Approval: approval}
	}
	return view
}

// codexOwnsApprovalScreen reports whether a native overlay is already served
// by the same app-server as the live pane. The screen may still draw an overlay
// after its request was resolved, including approvals queued by child threads.
// Folder trust, hooks review and other terminal-only prompts still use the TUI.
func (n *Node) codexOwnsApprovalScreen(id string, a host.Agent, view screen.CodexScreen, checkpoint uint64) bool {
	native := view.Approval.Native()
	if !liveCodexApprovalPane(a) || !native && view.View != screen.CodexComposer {
		return false
	}
	current := n.panes.View().Agent(id)
	if !liveCodexApprovalPane(current) || current.PaneID != a.PaneID || current.ForegroundPID != a.ForegroundPID {
		return false
	}
	remote, t, err := n.codexOwner(id)
	if err != nil {
		return false
	}
	if t.joined {
		return native
	}
	pane := codexApprovalPane{session: id, pane: a.PaneID, pid: a.ForegroundPID, remote: remote}
	n.cx.mu.Lock()
	defer n.cx.mu.Unlock()
	proofs := n.cx.childApprovalCommands[pane]
	if !native {
		// A composer observed after settlement clears the queue's evidence.
		// A capture already in flight at settlement cannot prove that the
		// terminal has seen the decision.
		for request, proof := range proofs {
			if proof.settled != 0 && proof.settled <= checkpoint {
				delete(proofs, request)
			}
		}
		if len(proofs) == 0 {
			delete(n.cx.childApprovalCommands, pane)
		}
		return false
	}
	command := strings.TrimSpace(unwrapShell(view.Approval.Command))
	for _, proof := range proofs {
		if proof.command == command {
			return true
		}
	}
	return false
}

// noteChildApproval records that this exact command, when drawn in the live
// ancestor pane, has a native card. Even after settlement the TUI may replay
// it from its queue. Keep the evidence through that pane's terminal fallback,
// until the ancestor joins, the occupant changes, or the connection is gone.
func (c *codexRemote) noteChildApproval(request codexApprovalRequest, command string) {
	command = strings.TrimSpace(command)
	if command == "" {
		return
	}
	c.mu.Lock()
	var ancestors []remoteThread
	child := c.threads[request.thread]
	for parent := child.parent; parent != "" && parent != request.thread; {
		t := c.threads[parent]
		if t.id == "" || t.publicID == "" || t.parent == parent {
			break
		}
		ancestors = append(ancestors, t)
		if len(ancestors) == len(c.threads) {
			break // malformed ancestry
		}
		parent = t.parent
	}
	c.mu.Unlock()
	if len(ancestors) == 0 {
		return
	}
	n := c.n
	v := n.panes.View()
	childAgent := v.Agent(child.publicID)
	var pane codexApprovalPane
	for _, t := range ancestors {
		a := v.Agent(t.publicID)
		if liveCodexApprovalPane(a) {
			if !t.joined && (childAgent.PaneID == "" || childAgent.PaneID == a.PaneID) {
				pane = codexApprovalPane{session: t.publicID, pane: a.PaneID, pid: a.ForegroundPID, remote: c}
			}
			break
		}
	}
	if pane.session == "" {
		return
	}
	n.cx.mu.Lock()
	defer n.cx.mu.Unlock()
	if c.ctx.Err() != nil {
		return
	}
	if n.cx.childApprovalCommands == nil {
		n.cx.childApprovalCommands = map[codexApprovalPane]map[codexApprovalRequest]codexApprovalEvidence{}
	}
	if n.cx.childApprovalCommands[pane] == nil {
		n.cx.childApprovalCommands[pane] = map[codexApprovalRequest]codexApprovalEvidence{}
	}
	n.cx.childApprovalCommands[pane][request] = codexApprovalEvidence{command: command}
}

func (c *codexCards) childApprovalCheckpoint() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.childApprovalSettlements
}

func (c *codexCards) settleChildApproval(remote *codexRemote, request codexApprovalRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for pane, proofs := range c.childApprovalCommands {
		if proof, ok := proofs[request]; pane.remote == remote && ok && proof.settled == 0 {
			c.childApprovalSettlements++
			proof.settled = c.childApprovalSettlements
			proofs[request] = proof
		}
	}
}

func (c *codexCards) forgetChildApprovals(remote *codexRemote, session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for pane := range c.childApprovalCommands {
		if pane.remote == remote && (session == "" || pane.session == session) {
			delete(c.childApprovalCommands, pane)
		}
	}
}
