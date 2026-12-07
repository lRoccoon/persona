// Package a2adirectory owns the pure projection rules for the a2a_sessions tool: the
// default Space scope, deterministic ordering, entry limits and output-size budgets. The
// root assistant package does the IO (node session lists, privacy and capability filters)
// and maps its session rows to assistantwire.A2ASessionPeer; this package decides which
// peers the response keeps and how large the session array may grow, so the volume contract
// is unit-testable without a Service harness.
//
//persona:layer library
package a2adirectory

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Scope values for the optional a2a_sessions scope parameter.
const (
	// ScopeSpace keeps only sessions whose Space equals the caller's Space.
	ScopeSpace = "space"
	// ScopeMain keeps only ordinary conversations with no Space.
	ScopeMain = "main"
	// ScopeAll restores the legacy global peer directory (privacy filters still apply upstream).
	ScopeAll = "all"
)

const (
	// DefaultSessionLimit is the default maximum number of sessions in one response.
	DefaultSessionLimit = 50
	// MaxSessionLimit is the hard cap a caller may request with session_limit.
	MaxSessionLimit = 200
	// MaxPeerJSONBytes bounds the encoded sessions array of a default response, well under
	// the tens-of-thousands-of-characters blow-up the un-scoped directory produced.
	MaxPeerJSONBytes = 12000
)

// ErrInvalidScope is returned for an unknown scope value.
var ErrInvalidScope = errors.New("invalid scope: use space, main, or all")

// ResolveScope maps the optional request ("" means the default) and the caller's Space to
// the effective scope. A caller inside a named Space defaults to that Space (the X9
// closure); a caller with no Space (the main conversation or a runtime peer) defaults to
// all, preserving the global control-plane directory. The requested value is matched
// case-insensitively after trimming.
func ResolveScope(callerSpace, requested string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "":
		if strings.TrimSpace(callerSpace) != "" {
			return ScopeSpace, nil
		}
		return ScopeAll, nil
	case ScopeSpace:
		return ScopeSpace, nil
	case ScopeMain:
		return ScopeMain, nil
	case ScopeAll:
		return ScopeAll, nil
	default:
		return "", ErrInvalidScope
	}
}

// Filter applies the scope, a deterministic order and the entry limit. It returns the kept
// peers (deterministic prefix after sorting), the total count after scope filtering and
// before limiting, and whether the limit truncated the list. limit <= 0 uses
// DefaultSessionLimit; values above MaxSessionLimit are clamped.
func Filter(peers []assistantwire.A2ASessionPeer, callerSpace, scope string, limit int) (kept []assistantwire.A2ASessionPeer, total int, truncated bool) {
	filtered := make([]assistantwire.A2ASessionPeer, 0, len(peers))
	for _, p := range peers {
		switch scope {
		case ScopeSpace:
			if p.Space != callerSpace {
				continue
			}
		case ScopeMain:
			if p.Space != "" {
				continue
			}
		case ScopeAll:
		default:
			// ResolveScope validates before Filter; an unknown scope matches nothing.
			continue
		}
		filtered = append(filtered, p)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i].MachineID != filtered[j].MachineID {
			return filtered[i].MachineID < filtered[j].MachineID
		}
		if filtered[i].SessionID != filtered[j].SessionID {
			return filtered[i].SessionID < filtered[j].SessionID
		}
		return filtered[i].Title < filtered[j].Title
	})
	total = len(filtered)
	if limit <= 0 {
		limit = DefaultSessionLimit
	}
	if limit > MaxSessionLimit {
		limit = MaxSessionLimit
	}
	truncated = len(filtered) > limit
	if truncated {
		filtered = filtered[:limit]
	}
	return filtered, total, truncated
}

// CapToBytes trims the deterministic peer prefix until the JSON encoding of the peer array
// fits maxBytes (a non-positive max uses MaxPeerJSONBytes). It returns the kept peers and
// the encoded byte length of the final array.
func CapToBytes(peers []assistantwire.A2ASessionPeer, maxBytes int) ([]assistantwire.A2ASessionPeer, int) {
	if maxBytes <= 0 {
		maxBytes = MaxPeerJSONBytes
	}
	encoded, err := json.Marshal(peers)
	if err != nil || len(encoded) <= maxBytes {
		return peers, len(encoded)
	}
	lo, hi := 0, len(peers)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		b, err := json.Marshal(peers[:mid])
		if err == nil && len(b) <= maxBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	kept := peers[:lo]
	b, _ := json.Marshal(kept)
	return kept, len(b)
}

// JSONBytes returns the compact JSON encoding length of v, for response budget checks.
func JSONBytes(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b)
}

// SessionsEnvelopeInput gathers the IO-derived facts the root Service supplies for the
// a2a_sessions response: the computer catalog and the advertised dispatch cap come from
// the hub/Service, while the peer list is already scope-filtered and byte-capped here.
type SessionsEnvelopeInput struct {
	CatalogOnly   bool
	Presets       bool
	Scope         string
	Peers         []assistantwire.A2ASessionPeer
	Total         int
	Returned      int
	Truncated     bool
	Computers     any
	DispatchLimit int
}

// SessionsResponse builds the a2a_sessions tool result with the exact legacy shapes:
// catalog_only returns the catalog envelope with an empty session array; a presets call
// returns the full envelope; a bare call (no presets flag) returns just the bounded peer
// array, preserving the pre-X9 wire shape.
func SessionsResponse(in SessionsEnvelopeInput) any {
	if in.CatalogOnly {
		return map[string]any{
			"sessions": []assistantwire.A2ASessionPeer{}, "computers": in.Computers,
			"dispatch_limit": in.DispatchLimit, "catalog_only": true,
			"scope": in.Scope, "scope_effective": in.Scope,
			"session_total": in.Total, "session_returned": 0, "session_truncated": in.Truncated,
		}
	}
	if !in.Presets {
		return in.Peers
	}
	return map[string]any{
		"sessions": in.Peers, "computers": in.Computers,
		"dispatch_limit": in.DispatchLimit, "scope": in.Scope, "scope_effective": in.Scope,
		"session_total": in.Total, "session_returned": in.Returned, "session_truncated": in.Truncated,
	}
}
