package node

import (
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// linkHostChildren draws each session running in a host's pane that another pane started under the session of the
// nearest listed ancestor pane (host.Agent.ParentPaneID): a herdr-core terminal another terminal started (its
// terminal.parent). They are side sessions (ParentAgentID): each keeps its own state, unread and sends, and the
// manager folds it under that session's row. A chain with no listed agent session above it (another machine's
// terminal, or only shells) links nothing, and a loop links nothing. Pane ids carry their host (host.PaneRef), so a
// pane never links across hosts. An Orca worker its coordinator dispatched (worktree.ps's parentPaneKey) is no side:
// linkOrcaWorkers lists it as its coordinator's child (orcaworkers.go, #25242).
func linkHostChildren(list []proto.Session, agents map[string]host.Agent) {
	if len(list) == 0 || len(agents) == 0 {
		return
	}
	parent := make(map[string]string, len(agents))
	for _, a := range agents {
		if a.PaneID != "" && a.ParentPaneID != "" && host.ParsePane(a.ParentPaneID).Kind != host.Orca {
			parent[a.PaneID] = a.ParentPaneID
		}
	}
	if len(parent) == 0 {
		return
	}
	byPane := make(map[string]int, len(list))
	for i := range list {
		if list[i].PaneID == "" {
			continue
		}
		if _, ok := byPane[list[i].PaneID]; !ok {
			byPane[list[i].PaneID] = i
		}
	}
	for i := range list {
		s := &list[i]
		if s.PaneID == "" || s.ParentAgentID() != "" || loopsBack(s.PaneID, parent) {
			continue
		}
		seen := map[string]bool{s.PaneID: true}
		for p := parent[s.PaneID]; p != "" && !seen[p]; p = parent[p] {
			seen[p] = true
			if j, ok := byPane[p]; ok && j != i {
				s.SetParentAgentID(list[j].SessionID)
				s.SetAgentIntroduced(true)
				break
			}
		}
	}
}
