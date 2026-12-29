package node

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/proto"
)

// Cards and receipts can be read between two full session inventories. Use the
// same directory and ownership rules on the row at the point of publication.
func (n *Node) nativeQuestionVisible(row proto.Session, own func() ownPersona) bool {
	if n.state != nil && (row.Cwd == "" || row.PaneID == "") {
		if st, ok := n.state.personaStart(row.SessionID); ok {
			n.restoreSessionCwd(&row, st)
		}
	}
	return row.SessionID != "" && n.sessionSourceVisible(&row, own) && !n.listBlocked(row.SessionID, row.Cwd)
}

func (n *Node) nativeQuestionRow(ctx context.Context, id string) (proto.Session, bool) {
	a, ok := n.panes.View().AgentOK(id)
	if ok && a.Agent == "codex" && a.PaneID != "" {
		cwd := n.reportedAgentCwd(ctx, id, a)
		return proto.Session{SessionID: id, Cwd: cwd, PaneID: a.PaneID}, true
	}
	return n.lastCodexRow(id)
}

func (n *Node) desktopQuestionUnavailable(id string) bool {
	if n.codices == nil {
		return false
	}
	n.codices.mu.Lock()
	defer n.codices.mu.Unlock()
	return n.codices.unknownDesktopAsks[id]
}

func (n *Node) nativeQuestionReadUnknown(ctx context.Context, id string) bool {
	if row, ok := n.nativeQuestionRow(ctx, id); ok && !n.nativeQuestionVisible(row, n.ownPersonaOf) {
		return false
	}
	if n.desktopQuestionUnavailable(id) {
		return true
	}
	n.cx.mu.Lock()
	t := n.cx.tails[id]
	n.cx.mu.Unlock()
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.read()
}

func (n *Node) nativeQuestionFacts(ctx context.Context) []proto.CodexQuestionFact {
	n.cx.mu.Lock()
	tails := make(map[string]*codexTail, len(n.cx.tails))
	for id, t := range n.cx.tails {
		tails[id] = t
	}
	n.cx.mu.Unlock()
	var facts []proto.CodexQuestionFact
	own := n.lazyOwnPersona()
	for id, t := range tails {
		row, known := n.nativeQuestionRow(ctx, id)
		if !known || !n.nativeQuestionVisible(row, own) || n.codexBlocked(id) {
			continue
		}
		t.mu.Lock()
		for _, f := range t.asks.Facts() {
			if f.CreatedAt.IsZero() || time.Since(f.CreatedAt) > codexAskMaxAge {
				continue
			}
			f.SessionID = proto.CodexSessionID(id)
			facts = append(facts, f)
		}
		t.mu.Unlock()
	}
	slices.SortFunc(facts, codexask.CompareQuestionFact)
	return facts
}
