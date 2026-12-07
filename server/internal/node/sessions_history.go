package node

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Sessions active in a time window, archived, finished and offline ones too (sessions.history; docs/protocol/protocol.md
// "Session history"). The live list keeps only the recent: Claude transcripts of the last 7 days (the 80 newest),
// Codex rollouts of the last 14, and what each runtime chooses to push (the SDK's rt.recent: 7 days, 80). An
// extension reading the user's past sessions sees nothing older that way, so this lists by the window instead: the
// node reads its own Claude Code and Codex records with no age or count limit, and asks every runtime that declares
// caps.history. History rows are only read: they never enter the live list.

// runtimeHistoryTimeout bounds one runtime's answer to one sessions.history page.
var runtimeHistoryTimeout = 30 * time.Second

// Node-built-in history source names for the readers this package owns (TRAE CLI threads and stopped omp session
// files). The core sessionhistory contract carries Source as an opaque string and its exported source vocabulary is
// under a shrink-only domain-rule baseline, so these node-owned sources stay unexported constants here rather than
// new core constants; the hub relays the strings unchanged.
const (
	historySourceTraex = "traex"
	historySourceOmp   = "omp"
)

type historyParams struct {
	Since   string `json:"since"`
	Until   string `json:"until"`
	Cursor  string `json:"cursor"`
	Limit   int    `json:"limit"`
	Source  string `json:"source"`
	Runtime string `json:"runtime"`
	// Assistant selects the assistant-conversation history window behind assistant.conversations (B4): the
	// node's own Claude/Codex assistant scans (Codex archived_sessions included) and the assistant-classified
	// rows of runtimes that declare caps.history. The default (false) is the Agent sessions history the hub's
	// /api/v1/sessions?include_inactive=1 serves and keeps assistant conversations out.
	Assistant bool `json:"assistant"`
}

func init() { nodeRPC("sessions.history", (*Node).sessionsHistory) } // sessions active in a time window, inactive ones too

// sessionsHistory answers sessions.history: one page of every source's sessions in the window (or of the one source
// asked), merged newest first, and how each source answered.
func (n *Node) sessionsHistory(ctx context.Context, raw json.RawMessage) (sessionhistory.Answer, error) {
	var p historyParams
	if len(raw) > 0 && json.Unmarshal(raw, &p) != nil {
		return sessionhistory.Answer{}, errors.New("sessions.history: malformed params")
	}
	q, err := sessionhistory.Parse(p.Since, p.Until, p.Cursor, p.Limit, time.Now())
	if err != nil {
		return sessionhistory.Answer{}, err
	}
	switch p.Source {
	case "", sessionhistory.SourceClaude, sessionhistory.SourceCodex, sessionhistory.SourceRuntime,
		historySourceTraex, historySourceOmp:
	default:
		return sessionhistory.Answer{}, errors.Join(sessionhistory.ErrInvalid, errors.New("unknown source "+p.Source))
	}
	after, _ := sessionhistory.DecodeCursor(q.Cursor) // Parse checked it
	wants := func(source string) bool { return p.Source == "" || p.Source == source }
	// Warm startup can serve History before this connection's full node.configure reaches the node.
	if n.sessionListingPending.Load() && n.sessionConfigReady != nil {
		select {
		case <-n.sessionConfigReady:
		case <-ctx.Done():
			var empty sessionhistory.Answer
			return empty, ctx.Err()
		}
	}
	ownedOnly := n.personaStartedSessionsOnly.Load()
	if ownedOnly {
		if err := n.state.loaded(ctx); err != nil {
			var empty sessionhistory.Answer
			return empty, err
		}
	}
	exclude := func(s *proto.Session) bool {
		return (ownedOnly && !n.startedByPersona(s)) || n.listBlocked(s.SessionID, s.Cwd)
	}
	if p.Assistant {
		return n.assistantSessionsHistory(ctx, q, after, ownedOnly, exclude), nil
	}
	ans := sessionhistory.Answer{Rows: []sessionhistory.Row{}, Complete: true}
	var parts []sessionhistory.Part[sessionhistory.Row]
	if wants(sessionhistory.SourceClaude) {
		parts = append(parts, sessionhistory.Part[sessionhistory.Row]{Items: sessionhistory.After(n.claudeHistory(q, ownedOnly), after)})
		ans.Sources = append(ans.Sources, sessionhistory.SourceState{Source: sessionhistory.SourceClaude, Honored: true, Complete: true})
	}
	if wants(sessionhistory.SourceCodex) {
		parts = append(parts, sessionhistory.Part[sessionhistory.Row]{Items: sessionhistory.After(n.codexHistory(q, ownedOnly), after)})
		ans.Sources = append(ans.Sources, sessionhistory.SourceState{Source: sessionhistory.SourceCodex, Honored: true, Complete: true})
	}
	if wants(sessionhistory.SourceRuntime) && n.runtimes != nil {
		for _, h := range n.runtimes.ready() {
			id := h.id()
			if p.Runtime != "" && p.Runtime != id {
				continue
			}
			part, state := runtimeHistory(ctx, h, q, after, exclude, nil)
			parts = append(parts, part)
			ans.Sources = append(ans.Sources, state)
		}
	}
	// The connected omp extension runs as an omp-<pid> runtime and already serves its full catalog through
	// listHistory; the built-in omp disk scan covers stopped sessions with no extension connection. Dedup by id so
	// the same file is not listed twice when both sources answer.
	runtimeHistoryIDs := map[string]bool{}
	for _, part := range parts {
		for _, it := range part.Items {
			if it.V.Source == sessionhistory.SourceRuntime {
				runtimeHistoryIDs[it.V.Session.SessionID] = true
			}
		}
	}
	if wants(historySourceTraex) {
		traexItems := n.traexHistory(q, ownedOnly)
		var traexPart sessionhistory.Part[sessionhistory.Row]
		traexPart.Items = sessionhistory.After(traexItems, after)
		parts = append(parts, traexPart)
		var traexState sessionhistory.SourceState
		traexState.Source = historySourceTraex
		traexState.Honored = true
		traexState.Complete = true
		ans.Sources = append(ans.Sources, traexState)
	}
	if wants(historySourceOmp) {
		ompItems := n.ompHistory(q, ownedOnly, runtimeHistoryIDs)
		var ompPart sessionhistory.Part[sessionhistory.Row]
		ompPart.Items = sessionhistory.After(ompItems, after)
		parts = append(parts, ompPart)
		var ompState sessionhistory.SourceState
		ompState.Source = historySourceOmp
		ompState.Honored = true
		ompState.Complete = true
		ans.Sources = append(ans.Sources, ompState)
	}
	for _, s := range ans.Sources {
		ans.Complete = ans.Complete && s.Honored && s.Complete
	}
	page, next := sessionhistory.Merge(parts, q.Limit)
	for _, it := range page {
		if ownedOnly {
			it.V.Session.StartedByPersona = true
		}
		if it.V.Session.Agent == "" {
			// Every history row names its runtime: the built-in sources set Agent explicitly and runtime rows are
			// normalized from the hello agent; this keeps the wire invariant for any future source.
			if it.V.Runtime != "" {
				it.V.Session.Agent = it.V.Runtime
			} else {
				it.V.Session.Agent = it.V.Source
			}
		}
		it.V.Session.Title = transcript.ListTitle(it.V.Session.Title) // as the live list's rows (sessionListIn, #16343)
		ans.Rows = append(ans.Rows, it.V)
	}
	if next != nil {
		ans.NextCursor = sessionhistory.EncodeCursor(*next)
	}
	return ans, nil
}

// historyItem is a row of this node's with its key in the node's order.
func historyItem(r sessionhistory.Row) sessionhistory.Item[sessionhistory.Row] {
	return sessionhistory.Item[sessionhistory.Row]{Key: sessionhistory.KeyOf(r.At(), r.NodeKey()), V: r}
}

// runtimeHistory asks one runtime for the page: not at all when it does not declare caps.history. A session the live
// list would exclude is dropped before paging, so a page stays full. keep, when non-nil, further filters the
// normalized rows (the assistant history window keeps only assistant conversations); the raw row's assistant mark
// is restored before keep runs.
func runtimeHistory(ctx context.Context, h *runtimeConn, q sessionhistory.Query, after *sessionhistory.Key, exclude func(*proto.Session) bool, keep func(*proto.Session) bool) (sessionhistory.Part[sessionhistory.Row], sessionhistory.SourceState) {
	h.mu.Lock()
	id, supported := h.hello.Runtime, h.hello.Caps.History
	h.mu.Unlock()
	state := sessionhistory.SourceState{Source: sessionhistory.SourceRuntime, Runtime: id}
	if !supported {
		state.Reason = sessionhistory.ReasonUnsupported
		return sessionhistory.Part[sessionhistory.Row]{}, state
	}
	fetch := func(ctx context.Context, sub sessionhistory.Query) (sessionhistory.Page[sessionhistory.Row], error) {
		cctx, cancel := context.WithTimeout(ctx, runtimeHistoryTimeout)
		defer cancel()
		var res struct {
			Rows       []json.RawMessage `json:"rows"`
			NextCursor string            `json:"next_cursor"`
			Complete   bool              `json:"complete"`
		}
		if err := h.peer.Call(cctx, "sessions.history", sub.Params(), &res); err != nil {
			return sessionhistory.Page[sessionhistory.Row]{}, err
		}
		page := sessionhistory.Page[sessionhistory.Row]{NextCursor: res.NextCursor, Complete: res.Complete}
		// Keyed by the runtime's own ids and times, before normalizing: its order goes by them. A deleted session is
		// in no history; a row that does not read is dropped, as a list drops it.
		rows := map[string]sessionhistory.Row{}
		var sessions []proto.Session
		for _, raw := range res.Rows {
			r, deleted, err := sessionhistory.RuntimeRow(raw)
			if err != nil || deleted || r.Session.SessionID == "" {
				continue
			}
			r.Session.PaneID = "" // a pane is the live list's (runtimes_events.go), never a past session's
			r.Source, r.Runtime = sessionhistory.SourceRuntime, id
			if _, dup := rows[r.Session.SessionID]; dup {
				continue
			}
			rows[r.Session.SessionID] = r
			sessions = append(sessions, r.Session)
		}
		// This snapshot can predate the live list, so only its own text belongs in the page.
		preview := func(_ string, text string) string { return transcript.WithoutBotmuxSentinel(text) }
		for _, s := range normalizeRuntimeRows(h, sessions, preview) {
			r := rows[s.SessionID]
			key := sessionhistory.KeyOf(r.At(), r.NodeKey())
			if page.Reached == nil || page.Reached.Before(key) {
				page.Reached = &key // read, left out or not: the page goes on past it (Merge)
			}
			if exclude(&s) {
				continue
			}
			s.Archived = r.Session.Archived
			if keep != nil {
				s.Assistant = r.Session.Assistant
				if !keep(&s) {
					continue
				}
			}
			r.Session = s
			page.Items = append(page.Items, sessionhistory.Item[sessionhistory.Row]{Key: key, V: r})
		}
		return page, nil
	}
	part, complete, err := sessionhistory.Collect(ctx, fetch, q, after, q.Limit)
	if err != nil {
		state.Reason = sessionhistory.ReasonFailed
		return sessionhistory.Part[sessionhistory.Row]{}, state
	}
	state.Honored, state.Complete = true, complete
	return part, state
}

// claudeHistory lists the Claude Code transcripts updated in the window, whatever their age, with the live list's
// filters on whose they are (scope, blocked directories, other platforms' and programs' runs, probes that never said
// anything). The assistant's conversations are not Agents' sessions: left out.
func (n *Node) claudeHistory(q sessionhistory.Query, ownedOnly bool) []sessionhistory.Item[sessionhistory.Row] {
	type cand struct {
		path string
		st   os.FileInfo
	}
	n.mu.Lock()
	forked := maps.Clone(n.forked)
	n.mu.Unlock()
	own := n.ownPersonaOf()
	persona := n.personaProjectDirs()
	unlisted := n.runtimes.unlistedTranscripts()
	newest := map[string]cand{} // an older copy in another config directory is the same session
	for _, p := range n.globProjects("*", "*.jsonl") {
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if !validID(id) {
			continue
		}
		if ownedOnly && !n.state.ownsLaunch(id) {
			continue
		}
		st, err := os.Stat(p)
		if err != nil || st.ModTime().UnixMilli() < q.Since.UnixMilli() || (st.Size() < 2048 && !forked[id] && !ownedOnly) {
			continue // a record last written before the window was not used in it
		}
		// The assistant's conversations are not Agents' work, this node's nor another Persona's on the computer (#22961).
		if base := filepath.Base(filepath.Dir(p)); own.assistantProject(base) || assistantShapedProject(base) {
			continue
		}
		if !forked[id] && (n.agentFiltered("claude", p) || !unlisted[id] && n.oneShotRun(id, filepath.Base(filepath.Dir(p)), p, st, persona)) {
			continue
		}
		if c, ok := newest[id]; ok && !st.ModTime().After(c.st.ModTime()) {
			continue
		}
		newest[id] = cand{p, st}
	}
	keep := n.keptSessions()
	var out []sessionhistory.Item[sessionhistory.Row]
	for id, c := range newest {
		m := n.meta(c.path, c.st)
		updated := lastUsed(m, c.st)
		if !q.In(updated) || isLauncherCheckRun(c.path, m) {
			continue
		}
		if !n.sessionScopeAllows(m.cwd) || n.restBlocked(id, m.cwd, keep) {
			continue
		}
		if m.lastText == "" && m.lastTextAt.IsZero() && m.title == "" && !forked[id] && c.st.Size() <= quickTail {
			continue
		}
		s := proto.Session{
			SessionID: id, Title: m.title, Cwd: m.cwd, Status: proto.StatusOffline, Model: m.model,
			Agent: "claude", AgentSurface: m.surface,
			LastText: snippet(m.lastText), UpdatedAt: updated, Rev: c.st.Size(),
			Capabilities: &proto.SessionCapabilities{Read: true},
		}
		untitled(&s, m)
		out = append(out, historyItem(sessionhistory.Row{Session: s, Source: sessionhistory.SourceClaude, ActiveAt: updated}))
	}
	return sessionhistory.Sorted(out)
}

// codexHistory lists the Codex rollouts (every configured home, archived ones too) updated in the window, whatever
// their age: the conversations only, not their subagents' threads or programs' one-shot runs (codex exec), with the
// live list's filters on whose they are. The assistant's conversations are left out.
func (n *Node) codexHistory(q sessionhistory.Query, ownedOnly bool) []sessionhistory.Item[sessionhistory.Row] {
	if n.codices == nil {
		return nil
	}
	type cand struct {
		home, path, thread string
		st                 os.FileInfo
		archived           bool
	}
	newest := map[string]cand{}
	deadline := time.Now().Add(n.codexHomeListBudget())
	for _, home := range n.codexInventory().Homes {
		if !n.codexHomeReadable(home, deadline) {
			continue
		}
		live, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*.jsonl"))
		archived, _ := filepath.Glob(filepath.Join(home, "archived_sessions", "rollout-*.jsonl"))
		for i, p := range append(live, archived...) {
			thread := rolloutID(p)
			if thread == "" {
				continue
			}
			st, err := os.Stat(p)
			if err != nil || st.ModTime().UnixMilli() < q.Since.UnixMilli() {
				continue
			}
			if meta := metaOf(home, p); meta.sub || identity.IsAssistantDir(meta.cwd) || readCodexOrigin(p).exec {
				continue
			}
			id := n.codexPublicID(home, thread)
			if ownedOnly && !n.state.ownsLaunch(id) {
				continue
			}
			if c, ok := newest[id]; ok && !st.ModTime().After(c.st.ModTime()) {
				continue
			}
			newest[id] = cand{home, p, thread, st, i >= len(live)}
		}
	}
	keep := n.keptSessions()
	var out []sessionhistory.Item[sessionhistory.Row]
	for id, c := range newest {
		if n.isAssistantSession(id) || n.agentFiltered("codex", c.path) && !keep[id] || n.codexBlocked(id) {
			continue
		}
		m := n.meta(c.path, c.st)
		updated := lastUsed(m, c.st)
		if !q.In(updated) || !n.sessionScopeAllows(m.cwd) || n.restBlocked(id, m.cwd, keep) {
			continue
		}
		s := proto.Session{
			SessionID: id, Agent: "codex", SourceKind: "codex_history", SourceThreadID: c.thread, Status: proto.StatusOffline,
			Cwd: m.cwd, Model: m.model, LastText: snippet(m.lastText), UpdatedAt: updated, Rev: c.st.Size(),
			AgentSurface: m.surface, Title: threadTitle(c.home, c.thread), AgentName: filepath.Base(c.home),
			Archived: c.archived, Capabilities: &proto.SessionCapabilities{Read: true},
		}
		untitled(&s, m)
		out = append(out, historyItem(sessionhistory.Row{Session: s, Source: sessionhistory.SourceCodex, ActiveAt: updated}))
	}
	return sessionhistory.Sorted(out)
}
