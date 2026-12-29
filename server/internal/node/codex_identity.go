package node

import (
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"strings"
)

func (n *Node) ownedAssistantSource(id string) bool {
	n.mu.Lock()
	own := n.processes.Has(id)
	path := n.paths[id]
	n.mu.Unlock()
	if own || compat.IsAssistantTranscript(path) {
		return true
	}
	if n.state != nil {
		if st, ok := n.state.get(id); ok && identity.IsAssistantDir(st.Cwd) {
			return true
		}
	}
	return false
}

// assistantCodexParent reports whether parent is a live or owned headless assistant thread. Codex origin records the
// raw parent thread id in the child's home; non-legacy homes expose the hashed source id instead, so check both.
func (n *Node) assistantCodexParent(home, parent string, pass *codexListPass) bool {
	if parent == "" {
		return false
	}
	if n.isAssistantSessionIn(parent, pass) || n.ownedAssistantSource(parent) {
		return true
	}
	if n.codices == nil || home == "" {
		return false
	}
	r := n.codices
	r.mu.Lock()
	legacy := r.config.LegacyHome
	r.mu.Unlock()
	if legacy == "" {
		return false
	}
	id := codexSourceID(home, parent, legacy)
	return id != parent && (n.isAssistantSessionIn(id, pass) || n.ownedAssistantSource(id))
}

// A legacy id shared with another product must not redirect old outbox entries to that product.
func (n *Node) codexBlocked(id string) bool {
	return n.codexBlockedIn(id, nil)
}

func (n *Node) codexBlockedIn(id string, pass *codexListPass) bool {
	if pass != nil {
		if b, ok := pass.codexBlocked[id]; ok {
			return b
		}
	}
	blocked := n.computeCodexBlocked(id)
	if pass != nil {
		if pass.codexBlocked == nil {
			pass.codexBlocked = make(map[string]bool)
		}
		pass.codexBlocked[id] = blocked
	}
	return blocked
}

func (n *Node) computeCodexBlocked(id string) bool {
	r := n.codices
	if r == nil || id == "" {
		return false
	}
	r.mu.Lock()
	blocked := slices.Contains(r.config.BlockedIDs, id)
	src, known := r.threads[id]
	sameHome := src.home == r.config.LegacyHome
	r.mu.Unlock()
	if blocked {
		return true
	}
	if !known || !sameHome || src.thread != id || !n.otherProduct(id) {
		return false
	}
	r.mu.Lock()
	if !slices.Contains(r.config.BlockedIDs, id) {
		r.config.BlockedIDs = append(r.config.BlockedIDs, id)
	}
	r.mu.Unlock()
	n.rememberCodex()
	return true
}

// otherProduct says whether id is a session of another product on this machine (its transcript, or its live pane) and
// not a thread of the assistant's own. A pane bound to one does not make it a Codex thread (codexPaneIdentity).
func (n *Node) otherProduct(id string) bool {
	n.codices.mu.Lock()
	file := n.codices.claudeIDs[id]
	n.codices.mu.Unlock()
	n.mu.Lock()
	a, live := n.panes.View().AgentOK(id)
	path := n.paths[id]
	n.mu.Unlock()
	return codexdaemon.OtherProduct(file, live && a.Agent != "codex", strings.Contains(path, "/projects/"), n.ownedAssistantSource(id))
}

func markCodexConflict(s *proto.Session) {
	s.SourceKind = "identity_conflict"
	s.Capabilities = &proto.SessionCapabilities{}
	s.Status = proto.StatusUnknown
	s.ReadOnlyReason = "会话 ID 与另一来源重复，不能判断目标，原记录没有合并或删除"
	s.LastText = ""
}

func (n *Node) codexPaneHome(pane string) string {
	if r := n.codices; r != nil {
		r.mu.Lock()
		home := r.byPane[pane]
		r.mu.Unlock()
		if home != "" {
			return home
		}
	}
	return n.codexHome()
}

// codexRolloutHomes reads the current homes on each look: a launcher's process may reveal its CODEX_HOME
// after the start begins. Check the pane's observed home first and include other homes for remote launchers.
func (n *Node) codexRolloutHomes(pane string) []string {
	local := n.codexHome()
	observed := ""
	var configured []string
	if r := n.codices; r != nil {
		r.mu.Lock()
		observed = r.byPane[pane]
		configured = slices.Clone(r.config.Homes)
		r.mu.Unlock()
	}
	return codexdaemon.RolloutHomes(local, observed, configured)
}

func (n *Node) codexPublicID(home, raw string) string {
	if n.codices == nil || strings.HasPrefix(raw, "c0de-") {
		return raw
	}
	return n.registerCodex(home, raw, "")
}
