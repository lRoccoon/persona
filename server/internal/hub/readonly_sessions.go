package hub

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

// Controlled read-only verification sessions: temporary, opt-in credentials (roleReadOnly / tokenKindReadOnly)
// gated by security.allow_readonly_sessions (PERSONA_ALLOW_READONLY_SESSIONS, default false).
//
// Read-only sessions are authorized by default-deny exact Go 1.22 ServeMux route patterns inside Hub.auth
// (before extensionAPIs), never carry AdminHeader/PersonHeader/ownerExtension, suppress read-path side
// effects, and terminate active WebSockets and relayed streams immediately on expiry, revocation, or switch-off.

const (
	// The pure TTL/scope/label/route/command rules and their limits live in hub/httpauth
	// (Phase 2a, #34788); these lowercase names stay as the root seam the handlers and the
	// fixture-bound white-box tests use.
	readOnlyDefaultTTL  = httpauth.ReadOnlyDefaultTTL
	readOnlyMaxTTL      = httpauth.ReadOnlyMaxTTL
	readOnlyMaxActive   = httpauth.ReadOnlyMaxActive
	readOnlyDefaultName = httpauth.ReadOnlyDefaultName

	readOnlyScopeHealth = httpauth.ReadOnlyScopeHealth
	readOnlyScopeUsage  = httpauth.ReadOnlyScopeUsage

	wsCloseReadOnlyExpired = websocket.StatusCode(4001)
)

// The management routes, their typed wire records and error mapping moved to hub/httpauth (H11, #34788). These
// aliases keep the root white-box tests that decode the create/revoke responses under their old package-local names.
type readOnlySessionCreated = httpauth.ReadOnlySessionCreated
type readOnlySessionRevokeResponse = httpauth.ReadOnlySessionRevokeResponse

func (h *Hub) readOnlySessionsAllowed() bool {
	h.readOnlyMu.RLock()
	defer h.readOnlyMu.RUnlock()
	return h.cfg != nil && h.cfg.Security.AllowReadOnlySessions
}

func (h *Hub) setAllowReadOnlySessions(allow bool) {
	h.readOnlyMu.Lock()
	defer h.readOnlyMu.Unlock()
	if h.cfg != nil {
		h.cfg.Security.AllowReadOnlySessions = allow
	}
}

// readOnlyPrincipalAllowed reports whether a roleReadOnly credential of the given kind may currently
// access read-only routes and WebSockets. Admin-issued read-only verification sessions require
// security.allow_readonly_sessions; ephemeral DM view links (tokenKindViewLink) are always permitted
// until their expiry.
func (h *Hub) readOnlyPrincipalAllowed(kind string) bool {
	return kind == tokenKindViewLink || h.readOnlySessionsAllowed()
}

// tryAdminReadOnlyAuth authenticates a signed-in admin session on /api/v1/auth/readonly-sessions*
// when no bearer token is provided. Out-of-scope callers or missing cookies return handled=false
// so Hub.auth falls through to its standard 401 path.
func (h *Hub) tryAdminReadOnlyAuth(w http.ResponseWriter, r *http.Request) (*http.Request, bool, bool) {
	if !h.adminInScope(r) {
		return r, false, false
	}
	s, err := h.currentAdminSession(r)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return r, true, false
	}
	if s == nil {
		return r, false, false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if code, err := adminWriteCheck(r); err != nil {
			writeErrCode(w, http.StatusForbidden, code, err)
			return r, true, false
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Persona-CSRF")), []byte(s.CSRF)) != 1 {
			writeErrCode(w, http.StatusForbidden, "csrf", errors.New("missing or stale X-Persona-CSRF"))
			return r, true, false
		}
	}
	return httpauth.WithReadOnlyAdminAuth(r), true, true
}

// readOnlySessionRoutes registers the management surface through hub/httpauth, which owns the pure admission rules
// (ValidReadOnlyScopes/ParseReadOnlyTTL/ValidReadOnlyLabel/ReadOnlySocketCommand) and the HTTP mapping.
func (h *Hub) readOnlySessionRoutes(api *http.ServeMux) {
	httpauth.RegisterReadOnlySessionRoutes(api, h.readOnlySessionDeps())
}

// readOnlySessionDeps binds the httpauth read-only routes to this Hub's config, store, lock and lifecycle.
func (h *Hub) readOnlySessionDeps() httpauth.ReadOnlyDeps {
	return httpauth.ReadOnlyDeps{
		MasterLoopback: func(r *http.Request) bool {
			p := principalOf(r.Context())
			return p.Role == roleFull && p.ID == "" && p.PairHash == "" && h.sourceOf(r) == sourceLoopback
		},
		SessionsAllowed:   h.readOnlySessionsAllowed,
		Store:             func() httpauth.TokenStore { return h.store },
		Mu:                &h.readonlyMu,
		RandomHex:         randomHex,
		HashToken:         hashToken,
		Logf:              h.logf,
		Revoked:           h.revoked,
		DisconnectClients: h.disconnectReadOnlyClients,
		SendRevocations:   func() { h.peerComponent().SendRevocations(federation.NewlyReachable(nil, h.topologyView())) },
	}
}

// disconnectReadOnlyClients evicts cached read-only tokens, closes all live read-only WebSockets
// with close code 4001, and drops their relayed calls.
func (h *Hub) disconnectReadOnlyClients() {
	t := &h.devtok
	t.mu.Lock()
	for hash, entry := range t.cache {
		if entry.p != nil && entry.p.Role == roleReadOnly && entry.p.Kind != tokenKindViewLink {
			delete(t.cache, hash)
		}
	}
	t.mu.Unlock()

	h.mu.Lock()
	seen := map[*client]struct{}{}
	var gone []*client
	var ids []string
	seenID := map[string]struct{}{}
	collect := func(c *client) {
		if c.role != roleReadOnly || c.kind == tokenKindViewLink {
			return
		}
		if _, dup := seen[c]; !dup {
			seen[c] = struct{}{}
			gone = append(gone, c)
		}
		if c.device != "" {
			if _, dup := seenID[c.device]; !dup {
				seenID[c.device] = struct{}{}
				ids = append(ids, c.device)
			}
		}
	}
	for c := range h.clients {
		collect(c)
	}
	for c := range h.wsConnections {
		collect(c)
	}
	h.mu.Unlock()

	for _, c := range gone {
		go func(c *client) {
			if c.conn != nil {
				_ = c.conn.Close(wsCloseReadOnlyExpired, "read-only session ended")
			}
			if c.cancel != nil {
				c.cancel()
			}
		}(c)
	}
	for _, id := range ids {
		h.dropRelayed(id)
	}
}

// readOnlyAllowsTarget checks whether a GET/HEAD target request is permitted for roleReadOnly.
func (h *Hub) readOnlyAllowsTarget(r *http.Request, p principal) bool {
	allowed, _ := httpauth.ReadOnlyAccess(h.apiMux, r, p.Scopes)
	return allowed
}

// authorizeReadOnly enforces default-deny GET/HEAD + exact ServeMux pattern matching for roleReadOnly.
func (h *Hub) authorizeReadOnly(w http.ResponseWriter, r *http.Request, p principal) bool {
	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/url-sign" && !signedURLOf(r.Context()) {
		return true
	}
	return httpauth.AuthorizeReadOnly(w, r, h.apiMux, p.Scopes)
}

// hiddenFromReadOnly returns true when an interaction card must not be disclosed to a read-only session
// (Private turns, SecretHandoffTool cards, or cards belonging to hidden/space conversations).
func (h *Hub) hiddenFromReadOnly(ix proto.Interaction) bool {
	if ix.Private || ix.ToolName == proto.SecretHandoffTool {
		return true
	}
	if h == nil {
		return false
	}
	return h.hiddenFromExtensions(ix)
}

// readOnlyAllowedSocketEvents is the default-deny allowlist of core WebSocket event types
// forwarded unchanged to roleReadOnly clients. Event types that require scope, space-session,
// or private-card filtering are handled explicitly in readOnlySocketFrame; every unlisted
// event type (including custom third-party extension events and non-core manager broadcasts)
// is dropped by default.
var readOnlyAllowedSocketEvents = map[string]bool{
	// Transport / protocol
	"hello":            true,
	"client_hello_ack": true,
	"pong":             true,
	"error":            true,
	"hub_restarting":   true,

	// Shell bootstrap (Group A)
	"machines":   true,
	"managers":   true,
	"endpoints":  true,
	"navigation": true,
	"fleet":      true,
	"desktops":   true,

	// Core views (Group B)
	"directions":           true,
	"todos":                true,
	"inbox":                true,
	"agents":               true,
	"agents.prefs":         true,
	"agents.triage":        true,
	"mutes":                true,
	"pins":                 true,
	"interaction_resolved": true,
}

// readOnlySocketFrame filters outbound WS frames for roleReadOnly clients using a strict
// default-deny allowlist before writing to the socket. Returning nil drops the frame completely.
func (c *client) readOnlySocketFrame(data []byte) []byte {
	var frame map[string]json.RawMessage
	if json.Unmarshal(data, &frame) != nil {
		return nil
	}
	var typ string
	if json.Unmarshal(frame["type"], &typ) != nil || typ == "" {
		return nil
	}
	if readOnlyAllowedSocketEvents[typ] {
		return data
	}
	switch typ {
	case "sessions_list":
		_, hasChanged := frame["changed"]
		_, hasSince := frame["since"]
		if !hasChanged && !hasSince {
			return data
		}
		delete(frame, "changed")
		delete(frame, "since")
		out, err := json.Marshal(frame)
		if err != nil {
			return nil
		}
		return out
	case "health_intake", "health_items", "health_strength":
		if !slices.Contains(c.scopes, readOnlyScopeHealth) {
			return nil
		}
		return data
	case "interaction":
		var ix proto.Interaction
		if json.Unmarshal(frame["interaction"], &ix) != nil {
			return nil
		}
		if c.hub.hiddenFromReadOnly(ix) || ix.Kind == proto.IxElicitation {
			return nil
		}
		return data
	case "sessions":
		var rows []proto.Session
		if json.Unmarshal(frame["sessions"], &rows) != nil {
			return nil
		}
		filtered := filterVisibleSessions(rows)
		if len(filtered) == len(rows) {
			return data
		}
		raw, err := json.Marshal(filtered)
		if err != nil {
			return nil
		}
		frame["sessions"] = raw
		out, err := json.Marshal(frame)
		if err != nil {
			return nil
		}
		return out
	case "sessions_delta":
		if rawUpsert, ok := frame["upsert"]; ok {
			var rows []proto.Session
			if json.Unmarshal(rawUpsert, &rows) != nil {
				return nil
			}
			filtered := filterVisibleSessions(rows)
			if len(filtered) != len(rows) {
				raw, err := json.Marshal(filtered)
				if err != nil {
					return nil
				}
				frame["upsert"] = raw
				out, err := json.Marshal(frame)
				if err != nil {
					return nil
				}
				return out
			}
		}
		return data
	case "revs":
		if c.hub != nil {
			var mid string
			var revs map[string]json.RawMessage
			if json.Unmarshal(frame["machine_id"], &mid) != nil || json.Unmarshal(frame["revs"], &revs) != nil || mid == "" {
				return nil
			}
			if len(revs) > 0 {
				changed := false
				for sid := range revs {
					if !c.hub.scopedPublicSession(mid, sid) {
						delete(revs, sid)
						changed = true
					}
				}
				if changed {
					if len(revs) == 0 {
						return nil
					}
					raw, err := json.Marshal(revs)
					if err != nil {
						return nil
					}
					frame["revs"] = raw
					out, err := json.Marshal(frame)
					if err != nil {
						return nil
					}
					return out
				}
			}
		}
		return data
	case "assistant_message_reactions", "items", "delta", "live", "screen", "hook_event":
		if c.hub != nil {
			var mid, sid string
			_ = json.Unmarshal(frame["machine_id"], &mid)
			_ = json.Unmarshal(frame["session_id"], &sid)
			if mid == "" || sid == "" || !c.hub.scopedPublicSession(mid, sid) {
				return nil
			}
		}
		return data
	default:
		return nil
	}
}

func filterVisibleSessions(rows []proto.Session) []proto.Session {
	for i := range rows {
		if !spaceSession(&rows[i]) {
			continue
		}
		out := make([]proto.Session, i, len(rows)-1)
		copy(out, rows[:i])
		for j := i + 1; j < len(rows); j++ {
			if !spaceSession(&rows[j]) {
				out = append(out, rows[j])
			}
		}
		return out
	}
	return rows
}
