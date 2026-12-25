package healthhost

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

// CompatTransport performs one authenticated host-to-extension HTTP request. The implementation is in extmgr: it
// resolves the exact enabled installation, checks its serving generation and rebuilds the trusted request without
// inheriting caller identity. installationID and path name the selected plugin's private surface; all protocol
// headers are explicit.
type CompatTransport interface {
	ServeInternalHTTP(w http.ResponseWriter, r *http.Request, installationID, path string, header http.Header) error
}

type compatRoute struct {
	method string
	// path is the exact public path, or a prefix ending in "/" for routes with one escaped path id.
	path                 string
	prefix               bool
	access               int
	query                []string
	forwardDeviceHeaders bool
	// waterImport runs the legacy Water snapshot/disable sequence before forwarding the validated import.
	waterImport bool
}

// The access values are the closed permission classes, not a domain value object.
const (
	compatFull = iota
	compatIntakeRead
	compatIntakePost
	compatTell
	compatArchiveRead
)

// CompatRoutes is the closed set of old Health HTTP entry points translated to the claimed plugin. History and
// workouts are deliberately absent: history is permanently owned by R, and workouts pass through the legacy upload
// validator and durable task path before the plugin receipt is committed.
func CompatRoutes() []compatRoute {
	return slices.Concat(intakeCompatRoutes(), archiveCompatRoutes(), strengthCompatRoutes(), offlineCacheCompatRoutes())
}

// Compat serves an enumerated CLAIMED Health route without the legacy Water migration adapter.
func Compat(w http.ResponseWriter, r *http.Request, projection func() Projection, transport CompatTransport) (handled bool) {
	return CompatWithWater(w, r, projection, transport, nil)
}

// CompatWithWater also carries the legacy Water import sequence. handled=false means the request must continue
// through the old router: LEGACY is completely unchanged, history is untouched, and unmatched paths keep their
// existing behavior.
func CompatWithWater(w http.ResponseWriter, r *http.Request, projection func() Projection, transport CompatTransport, water WaterExtensions) (handled bool) {
	route, suffix, ok := matchCompatRoute(r)
	if !ok {
		return false
	}
	var state Projection
	if projection != nil {
		state = projection()
	} else {
		state = Projection{Authority: AuthorityLegacy, Legacy: true, Feature: true, Writes: true}
	}
	switch state.Authority {
	case AuthorityLegacy:
		return false
	case AuthorityClaimed:
		// Continue below.
	default:
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return true
	}
	if !compatRoleAllowed(r, route.access) {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return true
	}
	if route.waterImport {
		if transport == nil || water == nil {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return true
		}
		_ = serveClaimedWaterImport(w, r, transport, water) // it writes the response and returns transport failure only
		return true
	}
	if transport == nil {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return true
	}
	out := r.Clone(r.Context())
	out.URL = cloneURL(r.URL)
	out.URL.RawQuery = compatQuery(r.URL.Query(), route.query)
	out.Header = make(http.Header, 6)
	if ct := r.Header.Get("Content-Type"); ct != "" {
		out.Header.Set("Content-Type", ct)
	}
	if ce := r.Header.Get("Content-Encoding"); ce != "" {
		out.Header.Set("Content-Encoding", ce)
	}
	if lang := r.Header.Get("Accept-Language"); lang != "" {
		out.Header.Set("Accept-Language", lang)
	}
	if r.Method == http.MethodGet && suffix == "/assistant/health/intake" && water != nil {
		installed, err := water.WaterExtension(r.Context(), false)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return true
		}
		if installed != nil {
			out.Header.Set(compatWaterInstalledHeader, "1")
			if installed.Enabled {
				out.Header.Set(compatWaterEnabledHeader, "1")
			}
		}
	}
	if route.forwardDeviceHeaders {
		copyVerifiedDeviceHeaders(r, out.Header)
	}
	if err := dispatchCompat(transport, w, out, suffix); err != nil {
		// extmgr writes 503 itself when the plugin failed before producing a response. Once response bytes have been
		// committed there is no safe status to rewrite; the interrupted body is not a success receipt.
		return true
	}
	return true
}

func cloneURL(in *url.URL) *url.URL {
	if in == nil {
		return &url.URL{}
	}
	out := *in
	return &out
}

func compatQuery(in url.Values, allowed []string) string {
	if len(allowed) == 0 {
		return ""
	}
	out := make(url.Values)
	for _, key := range allowed {
		for _, value := range in[key] {
			out.Add(key, value)
		}
	}
	return out.Encode()
}

func matchCompatRoute(r *http.Request) (compatRoute, string, bool) {
	for _, route := range CompatRoutes() {
		if r.Method != route.method {
			continue
		}
		if !route.prefix {
			if r.URL.Path != route.path {
				continue
			}
			return route, compatSuffix(route.path, ""), true
		}
		if !strings.HasPrefix(r.URL.Path, route.path) {
			continue
		}
		id := strings.TrimPrefix(r.URL.Path, route.path)
		if id == "" || strings.Contains(id, "/") {
			continue
		}
		return route, compatSuffix(route.path, id), true
	}
	return compatRoute{}, "", false
}

func compatSuffix(path, id string) string {
	const publicPrefix = "/api/v1"
	suffix := strings.TrimPrefix(path, publicPrefix)
	if id != "" {
		suffix += url.PathEscape(id)
	}
	return suffix
}

func compatRoleAllowed(r *http.Request, access int) bool {
	role, present, valid := assistantwire.SingleRoleHeader(r)
	if !valid {
		return false
	}
	if !present {
		relay, relayed := assistantwire.HTTPRelayPrincipalFromContext(r.Context())
		_ = relay
		// No role means an in-process trusted caller. A hub-relayed request without an authenticated principal is
		// external for this purpose and must never inherit that trust.
		return !relayed
	}
	switch role {
	case "full":
		return true
	case "answer":
		return access == compatIntakeRead || access == compatIntakePost || access == compatTell
	case "scoped", "extension":
		if access != compatArchiveRead {
			return false
		}
		principal, relayed := assistantwire.HTTPRelayPrincipalFromContext(r.Context())
		if !relayed {
			// A role header without the hub's trusted relay context is not proof of an exact grant.
			return false
		}
		if principal.ScopesKnown {
			return slices.Contains(principal.Scopes, extwire.ScopeHealthArchiveRead)
		}
		// Rolling upgrade from an older hub: it performed the same exact route-scope authorization before relay but
		// did not send the inventory. The closed route table still limits this role to the five archive reads.
		return true
	default:
		return false
	}
}
