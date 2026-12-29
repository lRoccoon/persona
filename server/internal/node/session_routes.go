package node

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessionRoutesCheck is the Doctor check name for sessions with more than one Persona-side route (#12604).
const sessionRoutesCheck = "session-routes"

// doctorSessionRoutes is one multi-route session reported by the computer's Doctor (#12604).
type doctorSessionRoutes struct {
	SessionID string               `json:"session_id"`
	Routes    []proto.SessionRoute `json:"routes"`
}

type codexHomeThread struct {
	home   string
	thread string
}

// sessionRouteIndex is an in-memory snapshot of all Persona-side route candidates on this node (#12604):
// connected runtimes (runtimes_registry.go, runtimecodex.go), connected Codex app-server instances (codex_remote.go),
// and terminal hosts (ownership.go).
type sessionRouteIndex struct {
	bySession             map[string][]proto.SessionRoute
	runtimeThread         map[string]string
	runtimeByThread       map[string][]proto.SessionRoute
	runtimeLiveByThread   map[string]bool
	appServerByHomeThread map[codexHomeThread][]proto.SessionRoute
	appServerByThread     map[string][]proto.SessionRoute
	sessionHomeThread     map[string]codexHomeThread
	homeThreadSession     map[codexHomeThread]string
	terminalByThread      map[string][]proto.SessionRoute
}

func utcOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

func runtimeRouteID(runtimeID, sessionID string) proto.SessionRouteID {
	if runtimeID == "" {
		return proto.SessionRouteID(sessionID)
	}
	return proto.SessionRouteID(runtimeID + "/" + sessionID)
}

func terminalRouteID(paneID string) proto.SessionRouteID {
	ref := host.ParsePane(paneID)
	return proto.SessionRouteID(ref.Kind + ":" + ref.ID)
}

func terminalAgentRoute(a host.Agent) proto.SessionRoute {
	return proto.SessionRoute{
		Kind:       proto.SessionRouteTerminal,
		ID:         terminalRouteID(a.PaneID),
		Live:       a.AgentStatus != proto.StatusOffline,
		LastActive: utcOrZero(a.LastTextAt),
	}
}

func remoteThreadLastActive(t remoteThread) time.Time {
	if !t.lastDelta.IsZero() {
		return t.lastDelta.UTC()
	}
	return utcOrZero(t.created)
}

// collectSessionRoutes snapshots all Persona-side route candidates without holding more than one lock at a time.
func (n *Node) collectSessionRoutes(agents map[string]host.Agent) *sessionRouteIndex {
	idx := &sessionRouteIndex{}

	// 1. Codex public ID ↔ (home, thread) map and connected ready app-server instances (codex_remote.go).
	if n.codices != nil {
		n.codices.mu.Lock()
		if len(n.codices.threads) > 0 {
			idx.sessionHomeThread = make(map[string]codexHomeThread, len(n.codices.threads))
			idx.homeThreadSession = make(map[codexHomeThread]string, len(n.codices.threads))
			for id, src := range n.codices.threads {
				ht := codexHomeThread{home: src.home, thread: src.thread}
				idx.sessionHomeThread[id] = ht
				if prev, ok := idx.homeThreadSession[ht]; !ok || id < prev {
					idx.homeThreadSession[ht] = id
				}
			}
		}
		var remotes []*codexRemote
		for _, c := range n.codices.remotes {
			remotes = append(remotes, c)
		}
		n.codices.mu.Unlock()

		for _, c := range remotes {
			c.mu.Lock()
			if !c.ready || len(c.threads) == 0 {
				c.mu.Unlock()
				continue
			}
			id := c.spec.ID
			if id == "" {
				id = c.spec.Endpoint
			}
			home := c.spec.Home
			for threadID, t := range c.threads {
				if t.provisional {
					continue
				}
				r := proto.SessionRoute{
					Kind:       proto.SessionRouteAppServer,
					ID:         proto.SessionRouteID(id),
					Live:       t.status != proto.StatusOffline,
					Loaded:     true,
					Joined:     t.joined,
					LastActive: remoteThreadLastActive(t),
				}
				ht := codexHomeThread{home: home, thread: threadID}
				if idx.appServerByHomeThread == nil {
					idx.appServerByHomeThread = map[codexHomeThread][]proto.SessionRoute{}
					idx.appServerByThread = map[string][]proto.SessionRoute{}
				}
				idx.appServerByHomeThread[ht] = append(idx.appServerByHomeThread[ht], r)
				idx.appServerByThread[threadID] = append(idx.appServerByThread[threadID], r)
			}
			c.mu.Unlock()
		}
	}

	// 2. Connected runtimes and any Codex threads their rows name (runtimes_registry.go, runtimecodex.go). Every
	// session list collects these, so a row that only its runtime can reach is not indexed (#18617): with one
	// connection, no Codex thread on it and no app-server thread, a row's session is reached by that connection and by
	// the terminal routes below at most, and routesFor returns nil for a single route whether it is indexed or not.
	contested := n.contestedPanesSnapshot()
	if n.runtimes != nil {
		n.runtimes.mu.Lock()
		conns := make([]*runtimeConn, 0, len(n.runtimes.conns))
		for _, h := range n.runtimes.conns {
			conns = append(conns, h)
		}
		n.runtimes.mu.Unlock()

		for _, h := range conns {
			h.mu.Lock()
			rtID := h.hello.Runtime
			alone := len(conns) == 1 && len(h.codexThreads) == 0 && len(idx.appServerByThread) == 0
			for i := range h.sessions {
				s := &h.sessions[i]
				if s.SessionID == "" || alone && !terminalRoutes(agents, contested, s.SessionID) {
					continue
				}
				r := proto.SessionRoute{
					Kind:       proto.SessionRouteRuntime,
					ID:         runtimeRouteID(rtID, s.SessionID),
					Live:       s.Status != proto.StatusOffline,
					LastActive: utcOrZero(s.UpdatedAt),
				}
				idx.addSession(s.SessionID, r)
				if thread := h.codexThreads[s.SessionID]; thread != "" {
					if idx.runtimeThread == nil {
						idx.runtimeThread = map[string]string{}
						idx.runtimeByThread = map[string][]proto.SessionRoute{}
						idx.runtimeLiveByThread = map[string]bool{}
					}
					idx.runtimeThread[s.SessionID] = thread
					idx.runtimeByThread[thread] = append(idx.runtimeByThread[thread], r)
					if r.Live {
						idx.runtimeLiveByThread[thread] = true
					}
				}
			}
			h.mu.Unlock()
		}
	}

	// 3. Terminal hosts: contested cross-host panes (ownership.go) plus each live terminal agent pane.
	for id, cands := range contested {
		for _, a := range cands {
			if a.PaneID == "" || a.AgentStatus == proto.StatusOffline {
				continue
			}
			r := terminalAgentRoute(a)
			idx.addSession(id, r)
			if ht, ok := idx.sessionHomeThread[id]; ok && ht.thread != "" {
				if idx.terminalByThread == nil {
					idx.terminalByThread = map[string][]proto.SessionRoute{}
				}
				idx.terminalByThread[ht.thread] = append(idx.terminalByThread[ht.thread], r)
			}
		}
	}
	for id, a := range agents {
		if a.PaneID == "" || a.AgentStatus == proto.StatusOffline {
			continue
		}
		r := terminalAgentRoute(a)
		idx.addSession(id, r)
		if ht, ok := idx.sessionHomeThread[id]; ok && ht.thread != "" {
			if idx.terminalByThread == nil {
				idx.terminalByThread = map[string][]proto.SessionRoute{}
			}
			idx.terminalByThread[ht.thread] = append(idx.terminalByThread[ht.thread], r)
		}
	}

	return idx
}

// terminalRoutes: a live terminal pane (a contested candidate or an agent) is a route to session id, as step 3 of
// collectSessionRoutes indexes them.
func terminalRoutes(agents map[string]host.Agent, contested map[string][]host.Agent, id string) bool {
	live := func(a host.Agent) bool { return a.PaneID != "" && a.AgentStatus != proto.StatusOffline }
	if a, ok := agents[id]; ok && live(a) {
		return true
	}
	return slices.ContainsFunc(contested[id], live)
}

// addSession indexes r as a route to session id.
func (idx *sessionRouteIndex) addSession(id string, r proto.SessionRoute) {
	if idx.bySession == nil {
		idx.bySession = map[string][]proto.SessionRoute{}
	}
	idx.bySession[id] = append(idx.bySession[id], r)
}

func mergeSessionRoutes(in []proto.SessionRoute) []proto.SessionRoute {
	if len(in) <= 1 {
		return in
	}
	type routeKey struct {
		kind proto.SessionRouteKind
		id   proto.SessionRouteID
	}
	pos := make(map[routeKey]int, len(in))
	out := make([]proto.SessionRoute, 0, len(in))
	for _, r := range in {
		k := routeKey{r.Kind, r.ID}
		if i, ok := pos[k]; ok {
			prev := &out[i]
			prev.Live = prev.Live || r.Live
			prev.Loaded = prev.Loaded || r.Loaded
			prev.Joined = prev.Joined || r.Joined
			if r.LastActive.After(prev.LastActive) {
				prev.LastActive = r.LastActive
			}
			continue
		}
		pos[k] = len(out)
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b proto.SessionRoute) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// routesFor returns all deduplicated, deterministically sorted Persona-side routes for a session row,
// or nil when zero or one route exists (single-route rows carry no routes field).
func (idx *sessionRouteIndex) routesFor(sessionID, sourceThreadID string) []proto.SessionRoute {
	var parts [4][]proto.SessionRoute
	parts[0] = idx.bySession[sessionID]
	if thread := idx.runtimeThread[sessionID]; thread != "" {
		parts[1], parts[2], parts[3] = idx.runtimeByThread[thread], idx.appServerByThread[thread], idx.terminalByThread[thread]
	} else if ht, ok := idx.sessionHomeThread[sessionID]; ok {
		parts[1], parts[2] = idx.appServerByHomeThread[ht], idx.runtimeByThread[ht.thread]
	} else if sourceThreadID != "" {
		parts[1], parts[2] = idx.appServerByThread[sourceThreadID], idx.runtimeByThread[sourceThreadID]
	}
	// One candidate or none is a single-route row: nothing to allocate for it (#18617).
	count := 0
	for _, p := range parts {
		count += len(p)
	}
	if count <= 1 {
		return nil
	}
	raw := make([]proto.SessionRoute, 0, count)
	for _, p := range parts {
		raw = append(raw, p...)
	}

	merged := mergeSessionRoutes(raw)
	if len(merged) <= 1 {
		return nil
	}
	return merged
}

// attachSessionRoutes stamps candidate routes on rows reachable through more than one Persona-side route.
// Single-route rows are untouched so their wire encoding stays byte-identical.
func (n *Node) attachSessionRoutes(rows []proto.Session, agents map[string]host.Agent) {
	if len(rows) == 0 {
		return
	}
	idx := n.collectSessionRoutes(agents)
	for i := range rows {
		if routes := idx.routesFor(rows[i].SessionID, rows[i].SourceThreadID); len(routes) > 1 {
			rows[i].SetRoutes(routes)
		}
	}
}

// doctorSessionRoutesList returns all sessions on this node that currently have more than one Persona-side route,
// sorted by session ID. Runs purely in memory with no disk I/O or subprocesses.
func (n *Node) doctorSessionRoutesList() []doctorSessionRoutes {
	v := n.panes.View()
	agents := make(map[string]host.Agent, v.AgentCount())
	for id, a := range v.Agents() {
		agents[id] = a
	}

	idx := n.collectSessionRoutes(agents)
	seen := map[string]bool{}
	var out []doctorSessionRoutes
	consider := func(sid string) {
		if sid == "" || seen[sid] {
			return
		}
		seen[sid] = true
		if routes := idx.routesFor(sid, ""); len(routes) > 1 {
			out = append(out, doctorSessionRoutes{SessionID: sid, Routes: routes})
		}
	}
	for sid := range idx.bySession {
		consider(sid)
	}
	for ht := range idx.appServerByHomeThread {
		// When a live runtime session owns this Codex thread, the thread's own row is suppressed in favor of
		// that runtime session (codexSessionsIn), which was already considered via bySession above.
		if idx.runtimeLiveByThread[ht.thread] {
			continue
		}
		sid := idx.homeThreadSession[ht]
		if sid == "" && ht.home != "" && ht.thread != "" {
			sid = n.codexPublicID(ht.home, ht.thread)
			if sid != "" {
				if idx.sessionHomeThread == nil {
					idx.sessionHomeThread = map[string]codexHomeThread{}
				}
				if _, exists := idx.sessionHomeThread[sid]; !exists {
					idx.sessionHomeThread[sid] = ht
				}
			}
		}
		consider(sid)
	}
	slices.SortFunc(out, func(a, b doctorSessionRoutes) int {
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	return out
}

func (n *Node) sessionRoutesCheckIn(_ context.Context, lang i18n.Lang) (DoctorCheck, bool) {
	return formatSessionRoutesCheck(n.doctorSessionRoutesList(), lang)
}

// sessionRoutesFromNode asks the resident node over node.sock for its multi-route sessions (`personad node doctor`).
// If no node is listening or the node predates session_routes_v1, returns an error so the check is omitted cleanly.
func sessionRoutesFromNode(sock string) func(context.Context) ([]doctorSessionRoutes, error) {
	return func(ctx context.Context) ([]doctorSessionRoutes, error) {
		if sock == "" {
			return nil, os.ErrNotExist
		}
		if _, err := os.Stat(sock); err != nil {
			return nil, err
		}
		dctx, cancel := context.WithTimeout(ctx, doctor.DoctorDialTimeout)
		defer cancel()
		line, err := nodeclient.DialAt(dctx, sock, sockRequest{Kind: "session_routes"})
		if err != nil {
			return nil, err
		}
		var resp struct {
			Sessions []doctorSessionRoutes `json:"sessions"`
			Error    string                `json:"error"`
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			return nil, err
		}
		if resp.Error != "" {
			return nil, fmt.Errorf("node session_routes: %s", resp.Error)
		}
		return resp.Sessions, nil
	}
}

func sessionRoutesCheckFromNode(sock string) func(context.Context, i18n.Lang) (DoctorCheck, bool) {
	ask := sessionRoutesFromNode(sock)
	return func(ctx context.Context, lang i18n.Lang) (DoctorCheck, bool) {
		sessions, err := ask(ctx)
		if err != nil {
			return DoctorCheck{}, false
		}
		return formatSessionRoutesCheck(sessions, lang)
	}
}

func formatSessionRouteSummary(r proto.SessionRoute) string {
	var flags []string
	if r.Live {
		flags = append(flags, "live")
	} else {
		flags = append(flags, "offline")
	}
	if r.Loaded {
		flags = append(flags, "loaded")
	}
	if r.Joined {
		flags = append(flags, "joined")
	}
	return fmt.Sprintf("%s:%s (%s)", r.Kind, r.ID, strings.Join(flags, ", "))
}

func formatDoctorSessionRouteItem(entry doctorSessionRoutes) string {
	parts := make([]string, len(entry.Routes))
	for i, r := range entry.Routes {
		parts[i] = formatSessionRouteSummary(r)
	}
	return fmt.Sprintf("%s: %s", entry.SessionID, strings.Join(parts, ", "))
}

// formatSessionRoutesCheck reports sessions reachable through more than one Persona-side route (#12604).
// Omitted when every session has at most one route (Principle 2: progressive disclosure).
func formatSessionRoutesCheck(sessions []doctorSessionRoutes, lang i18n.Lang) (DoctorCheck, bool) {
	if len(sessions) == 0 {
		return DoctorCheck{}, false
	}
	items := make([]string, len(sessions))
	for i, entry := range sessions {
		items[i] = formatDoctorSessionRouteItem(entry)
	}
	return DoctorCheck{
		Name:   sessionRoutesCheck,
		Status: DoctorOK,
		Detail: i18n.T(lang, "node-doctor.session_routes_found", i18n.Args{
			"count": len(sessions),
			"first": shorten(items[0], 120),
		}),
		Items: items,
	}, true
}
