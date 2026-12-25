package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/hub/transcripttext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhistory/historyread"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/transcript"
)

// GET /api/v1/sessions?include_inactive=1&since=…: sessions active in a time window, archived, finished and offline
// ones too (docs/protocol/protocol.md "Session history"). The hub only relays: each machine's node lists its sources
// (sessions.history) and the hub merges the machines' pages newest first. History rows are only read: they never
// enter the live list, never make anything unread and never wake supervision.

// historyMachineTimeout bounds one machine's answer to one page.
var historyMachineTimeout = 45 * time.Second

// Root aliases keep the response DTO names the handler and tests use; the grant book and its limits live in
// sessioncache.
type historyResponse = sessioncache.HistoryResponse
type historyMeta = sessioncache.HistoryMeta

// historyMode reports whether a list request asks for history; an include_inactive that is neither on nor off is an
// error, as the indexed list refuses a malformed parameter rather than answering something else.
func historyMode(r *http.Request) (bool, error) {
	return sessioncache.HistoryModeValues(r.URL.Query()["include_inactive"])
}

func (h *Hub) historySessions(w http.ResponseWriter, r *http.Request, named string) {
	q, err := sessioncache.ParseHistoryQuery(r.URL.Query(), time.Now())
	if err != nil {
		sessionListErr(w, err)
		return
	}
	window := q.Window
	mid := q.Machine
	em := extensionManager(r) // an extension's token: its manager's machines only
	if em != "" && mid != "" && h.machineOwner(mid) != em {
		writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
		return
	}
	noSpaces := h.spacesHidden(r)
	var machines []historyread.Machine
	for _, m := range h.machinesNow() {
		owner := h.machineOwner(m.cfg.ID)
		if !sessioncache.HistoryInScope(m.cfg.ID, owner, mid, em, named) {
			continue
		}
		machines = append(machines, h.historyMachine(m, owner, noSpaces))
	}
	ans := historyread.Machines(r.Context(), window, machines)
	lang := h.requestLang(r)
	for i := range ans.Rows {
		row := &ans.Rows[i].Session
		row.AttentionReason = sessioncache.AttentionReason(lang, row.AttentionReason)
	}
	if restrictedAgentData(r) {
		now := time.Now()
		for _, r := range ans.Rows {
			h.historyReads.Remember(r.Session.MachineID, r.Session.SessionID, now)
		}
	}
	writeJSON(w, historyResponse{Sessions: ans.Rows, History: historyMeta{
		Since: window.Since.UTC().Format(time.RFC3339Nano), Until: window.Until.UTC().Format(time.RFC3339Nano),
		Complete: ans.Complete, NextCursor: ans.NextCursor, Sources: ans.Sources,
	}})
}

// historyMachine applies the caller's visibility rules before paging. Deleted sessions are absent from all history.
// Extensions and scoped clients cannot see space conversations either (extension_private.go).
func (h *Hub) historyMachine(m *Machine, manager string, noSpaces bool) historyread.Machine {
	deleted := h.deletedAt(m.cfg.ID)
	return historyread.NewMachine(m.cfg.ID, func(ctx context.Context, params map[string]any) (historywire.Answer, error) {
		ctx, cancel := context.WithTimeout(ctx, historyMachineTimeout)
		defer cancel()
		var ans historywire.Answer
		if err := m.call(ctx, "sessions.history", params, &ans); err != nil {
			return historywire.Answer{}, err
		}
		ans.Rows = sessioncache.FilterHistoryRows(ans.Rows,
			func(s proto.Session) bool { return sessionHiddenByDeletion(s, deleted) },
			noSpaces, manager, spaceSession, transcript.ListTitle)
		return ans, nil
	})
}

// decoratedArchivedSession returns m's archived, non-assistant, non-deleted Agent session sid, stamped with its manager.
func (h *Hub) decoratedArchivedSession(m *Machine, sid string) (proto.Session, bool) {
	if m == nil || sid == "" {
		return proto.Session{}, false
	}
	s, ok := h.decoratedSession(m, sid)
	if !ok || !sessioncache.ArchivedRowVisible(s, func(row proto.Session) bool { return sessionHiddenByDeletion(row, h.deletedAt(m.cfg.ID)) }) {
		return proto.Session{}, false
	}
	return s, true
}

func (h *Hub) exactFallbackRow(r *http.Request, opts sessionlist.Options, sid string) (any, bool) {
	m := h.localMachine(opts.Machine)
	if m == nil {
		return nil, false
	}
	mid, owner := m.cfg.ID, h.machineOwner(m.cfg.ID)
	if row, ok := h.listCache.RecentStarts().ResolveExact(opts, mid, owner, sid, time.Now(),
		func(row proto.Session) bool {
			return m.conversationDeleted(sid) || sessionHiddenByDeletion(row, h.deletedAt(mid))
		},
		func() bool { _, listed := m.session(sid); return listed },
		func(row proto.Session) proto.Session { return h.toldTo(r).Row(mid, row) }); ok {
		return row, true
	}
	row, ok := h.decoratedArchivedSession(m, sid)
	return sessioncache.ResolveArchivedExact(opts, mid, owner, sid, h.toldTo(r).Row(mid, row), ok)
}

func (h *Hub) rememberRecentStart(mid, manager string, row proto.Session) {
	if m := h.localMachine(mid); m != nil {
		_, listed := m.session(row.SessionID)
		h.listCache.RecentStarts().RecordIfUnlisted(m.cfg.ID, h.machineOwner(m.cfg.ID), manager, row, time.Now(), m.conversationDeleted(row.SessionID) || sessionHiddenByDeletion(row, h.deletedAt(m.cfg.ID)), listed)
	}
}

func (h *Hub) observeConversationStartReply(manager string, r *http.Request, res assistantwire.HTTPResponse) {
	if sess, ok := sessioncache.ParseConversationStartReply(r.Method, r.URL.Path, res.Status, res.Body); ok {
		h.rememberRecentStart(sess.MachineID, manager, sess)
	}
}

func (h *Hub) archivedSearchItems(r *http.Request, manager string, allowedMachines []string) []sessionlist.ArchivedItem {
	sources := make([]sessioncache.ArchiveSource, 0)
	for _, m := range h.machinesNow() {
		mid := m.cfg.ID
		sources = append(sources, sessioncache.ArchiveSource{
			MachineID: mid,
			Owner:     h.machineOwner(mid),
			Rows: func() (archived, kept []proto.Session, hidden func(proto.Session) bool) {
				list, archived := m.keptWhole()
				del := h.deletedAt(mid)
				return archived, list, func(row proto.Session) bool { return sessionHiddenByDeletion(row, del) }
			},
		})
	}
	return sessioncache.ArchivedSearchItems(sources, manager, allowedMachines, func(mid string, row proto.Session) proto.Session {
		return h.toldTo(r).Row(mid, row)
	})
}

// sessionInfo reads one exact id. A transcript outside the list never enters the delivery index.
func (h *Hub) sessionInfo(w http.ResponseWriter, r *http.Request, m *Machine) {
	mid, sid := m.cfg.ID, r.PathValue("sid")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var out json.RawMessage
	err := m.call(ctx, "session.info", map[string]any{"session_id": sid}, &out)
	if writeClientClosedRequest(w, r) {
		return
	}
	row, listed := m.session(sid)
	// The archive overlay and the offline fallback both use the hub row.
	told := h.toldTo(r)
	out, err = sessioncache.ResolveInfo(out, err, told.Row(mid, row), listed, mid, sid, h.machineOwner(mid), h.deletedAt(mid))
	if status, code, msgKey, ok := sessioncache.InfoHTTPError(err); ok {
		writeErrCode(w, status, code, i18n.Err(msgKey))
		return
	}
	if err != nil {
		if !h.nodeOutdated(w, r, err, "", nil) {
			readCallErr(w, r, err)
		}
		return
	}
	writeRawJSON(w, told.Info(out))
}

// The catalog of a paged runtime list (catalog=1, featureSessionsCatalog): the projects and the spaces its sessions
// are in, counted over the same filtered rows as counts=1. The pure aggregation, naming and origin book live in
// hub/sessioncache; this file keeps the *Hub orchestration: the index counts, machine/session reads, the node
// git.status calls and the request predicate.

// Root type aliases keep the HTTP DTO names and the white-box catalog tests naming the old shapes; the records stay
// unexported in sessioncache so no exported-field record is added there.
type sessionCatalog = sessioncache.Catalog
type catalogProject = sessioncache.CatalogProject
type catalogPlace = sessioncache.CatalogPlace
type catalogSpace = sessioncache.CatalogSpace
type spaceAttr = sessioncache.SpaceAttr

// The origin cache tuning constants stay reachable under their old root names for the white-box tests.
const (
	originFresh      = sessioncache.OriginFresh
	originRetry      = sessioncache.OriginRetry
	originAskTimeout = sessioncache.OriginAskTimeout
	originAsks       = sessioncache.OriginAsks
)

const originUnanswered = sessioncache.OriginUnanswered

// repositoryOrigin asks p's computer for the directory's repository identity. Only a network remote is an origin:
// a remote that is a local path names a directory of that one computer.
func (h *Hub) repositoryOrigin(p sessionlist.Place) (string, int) {
	m := h.machineByID(p.Machine)
	if m == nil || p.Key == "" {
		return "", originUnanswered
	}
	ctx, cancel := context.WithTimeout(context.Background(), originAskTimeout)
	defer cancel()
	var identity proto.RepositoryIdentity
	if err := m.call(ctx, "git.status", map[string]any{"cwd": p.Key, "identity_only": true}, &identity); err != nil {
		return sessioncache.ClassifyRepositoryCall(err, identity, true, "")
	}
	return sessioncache.ClassifyRepositoryCall(nil, identity, identity.Version == 1, identity.Origin)
}

// sessionCatalogOf builds the catalog of the rows opts selects; with own (an extension token's manager-limited
// view), only of the machines in it. repositories: the directories' computers are asked what repository each holds.
// Without it every project goes by its folder's name: that answer is the Git routes', which take full credentials,
// so an extension's token neither gets it nor has a computer asked for it.
func (h *Hub) sessionCatalogOf(ctx context.Context, index *sessionlist.Index, opts sessionlist.Options, own []string, limited, repositories bool) (sessionCatalog, error) {
	opts.Cursor = "" // the current membership, as counts=1 reads it without a cursor
	counts, err := index.PlaceCounts(opts)
	if err != nil {
		return sessionCatalog{}, err
	}
	seen := func(mid string) bool { return !limited || slices.Contains(own, mid) }
	machines, places := sessioncache.CatalogScope(counts, seen)
	var origins map[sessionlist.Place]string
	var pending bool
	if repositories {
		origins, pending = h.origins.OriginsOf(ctx, places, func(_ context.Context, p sessionlist.Place) (string, int) {
			return h.repositoryOrigin(p)
		})
	}
	attrs := h.spaceAttrs(machines, counts.Group)
	out := sessioncache.BuildCatalog(counts, seen, origins, attrs)
	out.Pending = pending
	return out, nil
}

// spaceAttrs is the root machine-session scan that feeds the pure folder tally in sessioncache. It walks the
// machines in the hub's current fleet and each machine's listed then archived rows.
func (h *Hub) spaceAttrs(machines map[string]bool, counted map[sessionlist.Place]sessionlist.PlaceCount) map[sessionlist.Place]spaceAttr {
	var rows []sessioncache.SpaceRow
	for _, m := range h.machinesNow() {
		if !machines[m.cfg.ID] {
			continue
		}
		list, archived := m.keptWhole()
		for kept, sessions := range [2][]proto.Session{list, archived} {
			for i := range sessions { // by index: a range value copies every (large) session it passes
				if s := &sessions[i]; s.SpaceID != "" || s.WorkspaceID != "" { // a row in no space says nothing of one
					rows = append(rows, sessioncache.SpaceRow{ // its space is on the machine it is kept on
						MachineID: m.cfg.ID, SpaceID: s.SpaceID, WorkspaceID: s.WorkspaceID, SpaceName: s.SpaceName,
						SpaceRole: s.SpaceRole, WorkspaceCwd: s.WorkspaceCwd, Cwd: s.Cwd, Archived: kept == 1,
					})
				}
			}
		}
	}
	return sessioncache.CollectSpaceAttrs(rows, counted)
}

// catalogAsked: the request asks for the catalog (catalog=1 / true), which sessionlist.Parse has validated.
func catalogAsked(r *http.Request) bool {
	return sessioncache.CatalogAsked(r.URL.Query().Get("catalog"))
}

// sessionNavigation handles targeted views on the same authorized path as ordinary transcript pages.
func (h *Hub) sessionNavigation(w http.ResponseWriter, r *http.Request, m *Machine, q url.Values, queryErr error) bool {
	nav := sessioncache.ParseNavigationQuery(q, r.URL.RawQuery, queryErr)
	if nav.Phase == sessioncache.NavigationInvalid {
		writeErr(w, http.StatusBadRequest, i18n.Err("chat-navigation.invalid"))
		return true
	}
	if nav.Phase == sessioncache.NavigationNone {
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	w.Header().Set("Cache-Control", "no-store")
	telemetry.ItemsRead(r.Context(), "navigation", "")
	sid := r.PathValue("sid")
	if nav.Phase == sessioncache.NavigationPreview {
		p, ok := sessioncache.BuildInputPreview(q, sid, nav.History)
		if !ok {
			writeErr(w, http.StatusBadRequest, i18n.Err("chat-navigation.invalid"))
			return true
		}
		h.sessionInputPreviews(ctx, w, r, m, p)
		return true
	}
	p, target, ok := sessioncache.BuildItemsWindow(q, sid, nav.History)
	if !ok {
		writeErr(w, http.StatusBadRequest, i18n.Err("chat-navigation.invalid"))
		return true
	}
	h.sessionItemsWindow(ctx, w, r, m, p, target)
	return true
}

func (h *Hub) sessionInputPreviews(ctx context.Context, w http.ResponseWriter, r *http.Request, m *Machine, p proto.InputPreviewRequest) {
	defer h.enterForegroundRead(m)()
	var out proto.InputPreviews
	if err := m.call(ctx, proto.MethodSessionInputPreviews, p, &out); err != nil {
		h.sessionNavigationError(w, r, err)
		return
	}
	if !out.Matches(p) {
		writeErr(w, http.StatusBadGateway, i18n.Err("chat-navigation.unavailable"))
		return
	}
	if p.History != "" && out.History != p.History {
		writeErrCode(w, http.StatusConflict, proto.CodeNavigationChanged, i18n.Err("chat-navigation.history_changed"))
		return
	}
	writeJSON(w, out)
}

func (h *Hub) sessionItemsWindow(ctx context.Context, w http.ResponseWriter, r *http.Request, m *Machine, p proto.ItemsWindowRequest, target int) {
	defer h.enterForegroundRead(m)()
	var out proto.ItemsWindow
	if err := m.call(ctx, proto.MethodSessionItemsWindow, p, &out); err != nil {
		h.sessionNavigationError(w, r, err)
		return
	}
	if !out.Matches(p) {
		writeErr(w, http.StatusBadGateway, i18n.Err("chat-navigation.unavailable"))
		return
	}
	if p.History != "" && out.History != p.History {
		writeErrCode(w, http.StatusConflict, proto.CodeNavigationChanged, i18n.Err("chat-navigation.history_changed"))
		return
	}
	if target <= out.FromSeq || target > out.ToSeq {
		writeErr(w, http.StatusNotFound, i18n.Err("chat-navigation.target_missing"))
		return
	}
	h.noteInlineViewPage(m.cfg.ID, string(p.SessionID), out.Items, out.History, out.MoreAfter || p.BeforeSeq > 0)
	lang := h.requestLang(r)
	out.Items = clientItemsCompat(lang, h.requestWants(r, featureCardRing), h.requestWants(r, featureMarkdownCloseout), h.requestWants(r, proto.FeatureToolViews), transcripttext.Items(lang, h.toldTo(r).Items(h.withInjected(out.Items))))
	h.ttft.Annotate(m.cfg.ID, string(p.SessionID), out.Items, false)
	out.Items = proto.WithoutImageData(out.Items)
	writeItemsJSON(w, out)
}

func (h *Hub) sessionNavigationError(w http.ResponseWriter, r *http.Request, err error) {
	if h.nodeOutdated(w, r, err, "chat-navigation.node_outdated", nil) {
		return
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case "bad_request":
			writeErr(w, http.StatusBadRequest, i18n.Err("chat-navigation.invalid"))
			return
		case proto.CodeNavigationChanged:
			writeErrCode(w, http.StatusConflict, re.Code, i18n.Err("chat-navigation.history_changed"))
			return
		}
	}
	callErr(w, r, err)
}
