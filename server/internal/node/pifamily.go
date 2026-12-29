package node

// The pi/omp family identity and the node's per-pane memory of omp panes. The pure family rules live in
// server/internal/node/agentexec/light (family.go); this file keeps the node-backed pane bookkeeping that decides whether a
// stopped session's file may still be one a live omp pane is writing (ompdisk.go).

import (
	"strings"
	"time"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
)

const (
	piAgent  = light.AgentPi
	ompAgent = light.AgentOmp
)

// familyNote is an omp pane in this pass and the session it reports, empty while it is listed by its fallback id.
type familyNote struct {
	pane    string
	session string
}

// familySeenPane is what the node remembers of an omp pane: when it was first seen (zero: it was there when the node
// started) and the last session it reported.
type familySeenPane struct {
	seen    time.Time
	session string
}

// noteFamilyPanes remembers each omp pane, whether it is listed by its fallback id (omp-w1-p2) or by its session, and
// forgets the panes gone. Claude's own first-seen map is paneSeen (panes_bind.go); this one is omp's, so a stopped
// session's file can be told from the one a live omp is writing (ompdisk.go), also when a pane's session id goes
// missing again after it was reported. A pane that reports another session than before was first seen now: what its
// directory had before is not its file.
func (n *Node) noteFamilyPanes(notes []familyNote) {
	n.mu.Lock()
	defer n.mu.Unlock()
	first := n.familySeen == nil
	if first {
		n.familySeen = map[string]familySeenPane{}
	}
	now, here := time.Now(), make(map[string]bool, len(notes))
	for _, a := range notes {
		here[a.pane] = true
		e, ok := n.familySeen[a.pane]
		switch {
		case !ok && first:
			e = familySeenPane{session: a.session}
		case !ok:
			e = familySeenPane{seen: now, session: a.session}
		case a.session != "" && e.session != "" && a.session != e.session:
			e = familySeenPane{seen: now, session: a.session}
		case a.session != "":
			e.session = a.session
		}
		n.familySeen[a.pane] = e
	}
	for p := range n.familySeen {
		if !here[p] {
			delete(n.familySeen, p)
		}
	}
}

// familyPane is a live omp pane the node knows only by its fallback id: where it runs, when the pane was first seen
// (zero: it was there before this node started) and the session it last reported, if it ever did.
type familyPane struct {
	cwd     string
	seen    time.Time
	session string
}

// ompFallbackPanes are those panes now. A pi pane is never one: pi writes its sessions under its own agent directory,
// not omp's.
func (n *Node) ompFallbackPanes() []familyPane {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []familyPane
	for id, a := range n.panes.View().Agents() {
		if a.PaneID == "" || a.Agent != ompAgent || validID(id) {
			continue // a real session: its row is the session's, not the pane's
		}
		e := n.familySeen[a.PaneID]
		out = append(out, familyPane{cwd: a.Cwd, seen: e.seen, session: e.session})
	}
	return out
}

// piFamilyIDGrace is how long a start of the family waits for the extension to report the new session's id after the
// host has reported its pane: without one the pane's fallback id (omp-w1-p2) is returned instead.
var piFamilyIDGrace = 8 * time.Second

// resolveAlias turns a fallback row id a client opened (or sent to) into the session its pane turned out to run.
func (n *Node) resolveAlias(id string) string {
	if resolved, ok := n.panes.View().Alias(id); ok {
		return resolved
	}
	return id
}

// resolveSessionAlias extends resolveAlias for gone agy pane placeholder rows (agy-<workspace>-<pane>): once the pane
// is no longer a live row, reads/sends/watch/info resolve via n.agyShown to the companion's agy-<conversation>
// row. Close/retire/stop stay on the gone pane id so they never archive the companion conversation by accident.
func (n *Node) resolveSessionAlias(method, id string) string {
	if resolved := n.resolveAlias(id); resolved != id {
		return resolved
	}
	if !strings.HasPrefix(id, agyAgent+"-") {
		return id
	}
	switch method {
	case "session.close", "session.retire", "session.retire_guarded", "session.stop":
		return id
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, live := n.panes.View().AgentOK(id); live {
		return id
	}
	if shown, ok := n.agyShown[id]; ok && shown.Conversation() != "" {
		return agyAgent + "-" + shown.Conversation()
	}
	return id
}
