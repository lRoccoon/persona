package node

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

func (n *Node) setCursorHistory(on bool) {
	c := &n.cursor
	if c.on.Swap(on) == on {
		return
	}
	if !on {
		c.history.Clear()
		c.wmu.Lock()
		for id, w := range c.watches {
			if w.stored { // a pane's watch is the pane's, even when its session id is cursor-cli-<uuid> (cursor_pane.go)
				w.cancel()
				delete(c.watches, id)
			}
		}
		c.wmu.Unlock()
	} else {
		n.ensureCursorHooksAsync()
	}
	n.notifySessionsSoon()
}

func (n *Node) cursorChats() []cursor.ECursorChat {
	if !n.cursor.on.Load() {
		return nil
	}
	return n.cursor.history.Chats(n.home)
}

func (n *Node) cursorSnapshot(id string) (*cursor.ECursorSnapshot, error) {
	return n.cursor.history.SnapshotLookup(n.home, id, n.cursor.on.Load())
}

func (n *Node) cursorOfflineRows(seen map[string]bool) []proto.Session {
	return cursor.OfflineRows(n.cursorChats(), seen, time.Now())
}

func (n *Node) cursorHistory(q historywire.Query, ownedOnly bool, runtimeIDs map[string]bool) []sessionhistory.Item[historywire.Row] {
	if ownedOnly {
		return nil
	}
	keep := n.keptSessions()
	linked := n.cursorPanes.LinkedIDs()
	var out []sessionhistory.Item[historywire.Row]
	for _, ch := range n.cursorChats() {
		if runtimeIDs[ch.ID] || linked[ch.ID] || !q.In(ch.Modified) || !n.sessionScopeAllows(ch.Cwd) || n.restBlocked(ch.ID, ch.Cwd, keep) {
			continue
		}
		var r historywire.Row
		r.Session = cursor.ECursorRow(ch)
		r.Source = historySourceCursor
		r.ActiveAt = ch.Modified
		out = append(out, n.historyItem(r))
	}
	return sessionhistory.Sorted(out)
}

func (n *Node) cursorStored(method, id string) bool {
	if !strings.HasPrefix(method, "session.") || method == "session.start" || !n.cursor.on.Load() {
		return false
	}
	if _, live := n.agent(id); live {
		return false
	}
	return n.cursor.history.Handles(n.home, id)
}

func (n *Node) cursorItems(id string, raw json.RawMessage) (map[string]any, error) {
	s, err := n.cursorSnapshot(id)
	if err != nil {
		return nil, err
	}
	return cursor.ECursorItemsOf(s, raw), nil
}

func (n *Node) cursorOfflineCalls(ctx context.Context, method, id string, params json.RawMessage) (any, error) {
	snap := func() (*cursor.ECursorSnapshot, error) { return n.cursorSnapshot(id) }
	info := func() (any, error) { return n.cursor.history.InfoLookup(n.home, id, n.cursor.on.Load()) }
	if res, err, handled := n.cursorReadCalls(ctx, method, id, params, snap, info, true); handled {
		return res, err
	}
	return nil, errRuntimeUnsupported(cursor.ECursorLabel, "这个操作（只读）")
}

func (n *Node) cursorReadCalls(ctx context.Context, method, id string, params json.RawMessage,
	snap func() (*cursor.ECursorSnapshot, error), info func() (any, error), stored bool) (any, error, bool) {
	read := func(q any) (json.RawMessage, error) { return cursor.ReadItems(snap, q) }
	var p cursor.ECursorItemsParams
	_ = json.Unmarshal(params, &p)
	switch method {
	case "session.items":
		if p.UserInputs {
			if p.Highlights {
				res, err := n.runtimeUserInputsWithHighlights(ctx, id, p.BeforeSeq, p.MetaOnly, p.PendingToolUseIDs, p.StarredItemIDs, read)
				return res, err, true
			}
			res, err := n.runtimeUserInputs(ctx, id, p.BeforeSeq, p.MetaOnly, read)
			return res, err, true
		}
		s, err := snap()
		if err != nil {
			return nil, err, true
		}
		return cursor.ECursorItemsOf(s, params), nil, true
	case proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
		res, err := serveSessionNavigation(ctx, runtimeNavigation{node: n, read: read}, method, params)
		return res, err, true
	case "session.item":
		s, err := snap()
		if err != nil {
			return nil, err, true
		}
		want := textfmt.FirstNonEmpty(p.ItemID, p.ID)
		for _, it := range s.Items() {
			if it.ID == want {
				return it, nil, true
			}
		}
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true
	case "session.image", "session.visualization":
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true
	case "session.info":
		res, err := info()
		return res, err, true
	case "session.watch":
		n.cursorWatchWith(rpc.ConnContext(ctx), id, snap, stored)
		return okResult(nil), nil, true
	case "session.unwatch":
		n.cursorUnwatch(id)
		return okResult(nil), nil, true
	case "session.seen":
		return okResult(nil), nil, true
	}
	return nil, nil, false
}

func (n *Node) cursorWatch(parent context.Context, id string) {
	n.cursorWatchWith(parent, id, func() (*cursor.ECursorSnapshot, error) { return n.cursorSnapshot(id) }, true)
}

func (n *Node) cursorWatchWith(parent context.Context, id string, snap func() (*cursor.ECursorSnapshot, error), stored bool) {
	c := &n.cursor
	c.wmu.Lock()
	if c.watches == nil {
		c.watches = map[string]*cursorWatchHandle{}
	}
	if w, ok := c.watches[id]; ok {
		w.cancel()
	}
	ctx, cancel := context.WithCancel(parent)
	handle := &cursorWatchHandle{cancel: cancel, stored: stored}
	c.watches[id] = handle
	c.wmu.Unlock()
	before, _ := snap()
	every := cursor.WatchInterval()
	go func() {
		defer func() {
			c.wmu.Lock()
			if c.watches[id] == handle {
				delete(c.watches, id)
			}
			c.wmu.Unlock()
			cancel()
		}()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			now, err := snap()
			if err != nil {
				if rpcCode(err) == codeNotFound && stored {
					return
				}
				continue
			}
			if now != before {
				n.pushCursorItems(id, before, now)
			}
			before = now
		}
	}()
}

func (n *Node) cursorUnwatch(id string) {
	c := &n.cursor
	c.wmu.Lock()
	if w, ok := c.watches[id]; ok {
		w.cancel()
		delete(c.watches, id)
	}
	c.wmu.Unlock()
}

func (n *Node) pushCursorItems(id string, before, now *cursor.ECursorSnapshot) {
	if n.peer == nil || before != nil && now.ToSeq() == before.ToSeq() && now.History() == before.History() {
		return
	}
	if before == nil || now.History() != before.History() {
		_ = n.peer.NotifyBulk(context.Background(), "session.items",
			withSpan(map[string]any{"session_id": id, "items": []proto.Item{}}, transcript.Span{History: now.History(), To: now.ToSeq()}, false))
		return
	}
	var fresh []proto.Item
	for _, it := range now.Items() {
		if it.Seq > before.ToSeq() {
			fresh = append(fresh, it)
		}
	}
	_ = n.peer.NotifyBulk(context.Background(), "session.items",
		withSpan(map[string]any{"session_id": id, "items": nonNil(fresh)}, transcript.Span{History: now.History(), From: before.ToSeq(), To: now.ToSeq()}, true))
}
