package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (n *Node) noteCursorLaunch(pane, cwd string, at time.Time) {
	n.cursorPanes.NoteLaunch(pane, cwd, at)
}

// cursorHookKind handles a cursor.hook request: what the pane's Cursor or a pane-less ACP worker said.
// Pane events require a non-empty pane; preCompact may arrive without a pane and routes by conversation_id.
func (n *Node) cursorHookKind(req sockRequest) map[string]any {
	h, ok := cursor.ParseHookInput(req.Input)
	if !ok {
		return map[string]any{"ok": false}
	}
	now := time.Now()
	if h.IsPreCompact() {
		n.cursor.preCompact.Record(n.cursorPreCompactPath(), h.Conversation(), h.PreCompactReport(), now, n.activeCursorACPBridge())
		return map[string]any{"ok": true}
	}
	if req.Pane == "" {
		return map[string]any{"ok": false}
	}
	tp := h.TranscriptPath()
	if tp != "" && (!filepath.IsAbs(tp) || !pathUnder(cursor.ECursorRoot(n.home), tp) || !strings.HasSuffix(strings.ToLower(tp), h.Conversation()+".jsonl")) {
		tp = ""
	}
	pane := n.ownPane(req.Pane)
	changed, ignore := n.cursorPanes.ApplyHook(pane, h, tp, now)
	if !ignore && changed {
		if sig, ok := n.watcherSignal(host.ParsePane(pane).Kind); ok {
			sig.Poke(false)
		}
		n.notifySessionsSoon()
	}
	return map[string]any{"ok": true}
}

func (n *Node) cursorTranscriptOf(native string) string {
	return n.cursorPanes.TranscriptOf(n.home, native)
}

func (n *Node) cursorProcessConversation(a host.Agent) string {
	return n.cursorPanes.ProcessConversation(n.home, a.PaneID, a.ForegroundPID)
}

func (n *Node) cursorPaneSessionID(a host.Agent, bound string) string {
	if r, ok := n.cursorPanes.Report(a.PaneID); ok {
		return cursor.ECursorIDPrefix + r.Conversation()
	}
	taken := n.cursorPanes.ClaimedElsewhere(a.PaneID)
	if native := n.cursorProcessConversation(a); native != "" && !taken[native] {
		return cursor.ECursorIDPrefix + native
	}
	if native, ok := cursor.ECursorNativeID(bound); ok && !n.cursorPanes.HasLaunch(a.PaneID) && !taken[native] {
		return cursor.ECursorIDPrefix + native
	}
	if native := n.cursorGuess(otherSession(a), a); native != "" {
		return cursor.ECursorIDPrefix + native
	}
	return ""
}

func (n *Node) cursorPaneLink(id string, a host.Agent) (native, path string, ok bool) {
	if r, ok := n.cursorPanes.Report(a.PaneID); ok {
		path := r.Path()
		if path == "" {
			path = n.cursorTranscriptOf(r.Conversation())
		}
		return r.Conversation(), path, true
	}
	if native, ok := cursor.ECursorNativeID(id); ok {
		return native, n.cursorTranscriptOf(native), true
	}
	if native := n.cursorProcessConversation(a); native != "" && !n.cursorPanes.ClaimedElsewhere(a.PaneID)[native] {
		return native, n.cursorTranscriptOf(native), true
	}
	if native = n.cursorGuess(id, a); native == "" {
		return "", "", false
	}
	return native, n.cursorTranscriptOf(native), true
}

func (n *Node) cursorStartOf(id string, a host.Agent) (cursor.ECursorLaunch, bool) {
	if l, ok := n.cursorPanes.LaunchOf(a.PaneID); ok {
		return l, true
	}
	if n.state == nil {
		return cursor.ECursorLaunch{}, false
	}
	for _, key := range []string{id, otherSession(a)} {
		if key == "" {
			continue
		}
		st, ok := n.state.get(key)
		if ok && !st.StartedAt.IsZero() && (st.Pane == "" || st.Pane == a.PaneID) {
			return cursor.NewLaunch(st.Cwd, st.StartedAt.Add(-cursor.ECursorLaunchSlack)), true
		}
	}
	return cursor.ECursorLaunch{}, false
}

func (n *Node) cursorGuess(id string, a host.Agent) string {
	return n.cursorPanes.Guess(n.home, a.PaneID, a.Title, a.Cwd, func() (cursor.ECursorLaunch, bool) {
		return n.cursorStartOf(id, a)
	})
}

func (n *Node) cursorPaneSnapshot(id string, a host.Agent) (*cursor.ECursorSnapshot, error) {
	native, path, ok := n.cursorPaneLink(id, a)
	if !ok || path == "" {
		return nil, &rpc.Error{Code: codeNotFound, Message: "Cursor CLI conversation not linked yet"}
	}
	return n.cursor.history.SnapshotAt(id, cursor.ECursorIDPrefix+native, path)
}

func (n *Node) cursorPaneCall(ctx context.Context, method, id string, a host.Agent, params json.RawMessage) (any, error, bool) {
	snap := func() (*cursor.ECursorSnapshot, error) {
		cur, ok := n.agent(id)
		if !ok {
			cur = a
		}
		return n.cursorPaneSnapshot(id, cur)
	}
	info := func() (any, error) {
		native, path, _ := n.cursorPaneLink(id, a)
		res := map[string]any{"session_id": id, "agent": cursorAgent, "cwd": a.Cwd, "transcript_path": path,
			"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0, "usage_unknown": true}
		if native != "" {
			res["native_session_id"] = native
		}
		return res, nil
	}
	if _, err := snap(); err != nil && method == "session.items" {
		var p cursor.ECursorItemsParams
		_ = json.Unmarshal(params, &p)
		notice := i18n.T(i18n.From(ctx), "node-cursor.pane_unlinked")
		items := cursor.UnlinkedPaneItems(cursorAgent, notice, time.Now(), p.UserInputs)
		return map[string]any{"items": items, "has_more": false, "history": cursor.UnlinkedPaneHistory(cursorAgent, id), "to_seq": 1}, nil, true
	}
	return n.cursorReadCalls(ctx, method, id, params, snap, info, false)
}

func (n *Node) decorateCursorPane(s *proto.Session, id string, a host.Agent, seen map[string]bool, linked map[string]string) {
	native, path, ok := n.cursorPaneLink(id, a)
	if !ok {
		return
	}
	seen[cursor.ECursorIDPrefix+native] = true
	linked[cursor.ECursorIDPrefix+native] = id
	if path == "" {
		return
	}
	if snap, err := n.cursor.history.SnapshotAt(id, cursor.ECursorIDPrefix+native, path); err == nil {
		cursor.DecoratePaneSession(s, snap, snippet)
	}
}

func (n *Node) cursorStatus(id string, a host.Agent, now time.Time) string {
	r, hooked := n.cursorPanes.Report(a.PaneID)
	return cursor.ResolvePaneStatus(n.workAgentStatus(a, now), r, hooked, now, n.cursorTranscriptOf, n.cursorPanes.TranscriptEnded, func() string {
		if _, path, ok := n.cursorPaneLink(id, a); ok {
			return path
		}
		return ""
	})
}

func (n *Node) cursorPaneCommand(pane string, now time.Time) string {
	return n.cursorPanes.PaneCommand(pane, now)
}
