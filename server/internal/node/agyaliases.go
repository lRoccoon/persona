package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

// An agy conversation is listed under one of two ids, and which one changes over its life (#14395). Pane remembrance,
// eviction, and alias attachment live in server/internal/node/agentexec/agy/panebind/aliases.go; this file adapts
// Node's locked agyShown map and the pane book.

// agyShown aliases panebind.ShownPane so Node.agyShown stays unchanged in node.go.
type agyShown = panebind.ShownPane

// nameAgyAliases names on list's rows the other ids their agy conversations go by. panes is the conversation
// each agy pane's row showed in this pass, by row id, whether or not the row is in list.
func (n *Node) nameAgyAliases(list []proto.Session, panes map[string]string) {
	earlier := n.rememberAgyPanes(panes, time.Now())
	panebind.ApplyConversationAliases(list, panes, earlier, agyAgent, panebind.DefaultAliasesLimit)
}

// rememberAgyPanes keeps, as of now, the conversation each pane row in panes shows, and answers the rows remembered that
// are not among them, by the conversation they showed last, the most recently listed first (by id when listed together).
func (n *Node) rememberAgyPanes(panes map[string]string, now time.Time) map[string][]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var earlier map[string][]string
	n.agyShown, earlier = panebind.RememberPanes(n.agyShown, panes, now, panebind.DefaultShownLimit, func(id, conversation string) bool {
		for pane := range n.panes.View().AgyClearedIn(conversation) {
			if otherSession(host.Agent{Agent: agyAgent, PaneID: pane}) == id {
				return true
			}
		}
		return false
	})
	return earlier
}
