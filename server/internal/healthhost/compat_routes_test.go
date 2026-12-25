package healthhost

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

type recordingCompatTransport struct {
	calls          int
	installationID string
	suffix         string
	query          string
	header         http.Header
}

func (t *recordingCompatTransport) ServeInternalHTTP(_ http.ResponseWriter, r *http.Request, installationID, path string, header http.Header) error {
	t.calls++
	t.installationID = installationID
	t.suffix = strings.TrimPrefix(path, compatInternalPrefix)
	t.query = r.URL.RawQuery
	t.header = header.Clone()
	return nil
}

func compatRequest(role, method, target string, scopes []string, known, relayed bool) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	if relayed {
		r = r.WithContext(assistantwire.WithHTTPRelayPrincipal(r.Context(), assistantwire.HTTPRelayPrincipal{
			Scopes: scopes, ScopesKnown: known,
		}))
	}
	return r
}

func serveCompatTest(t *testing.T, state, role, method, target string, scopes []string, known, relayed bool,
	transport *recordingCompatTransport) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	r := compatRequest(role, method, target, scopes, known, relayed)
	w := httptest.NewRecorder()
	handled := Compat(w, r, func() Projection { return Projection{Authority: state} }, transport)
	return w, handled
}

func TestCompatLegacyAndFrozenGate(t *testing.T) {
	tr := &recordingCompatTransport{}
	w, handled := serveCompatTest(t, AuthorityLegacy, "full", http.MethodGet,
		"/api/v1/assistant/health/items", nil, false, true, tr)
	if handled || w.Code != http.StatusOK || tr.calls != 0 {
		t.Fatalf("LEGACY must fall through unchanged: handled=%v code=%d calls=%d", handled, w.Code, tr.calls)
	}
	w, handled = serveCompatTest(t, AuthorityFrozen, "full", http.MethodPost,
		"/api/v1/assistant/health/intake", nil, false, true, tr)
	if !handled || w.Code != http.StatusServiceUnavailable || tr.calls != 0 {
		t.Fatalf("FROZEN: handled=%v code=%d calls=%d", handled, w.Code, tr.calls)
	}
}

func TestCompatAnswerRoleBoundary(t *testing.T) {
	tr := &recordingCompatTransport{}
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/v1/assistant/health/intake", http.StatusOK},
		{http.MethodPost, "/api/v1/assistant/health/intake", http.StatusOK},
		{http.MethodPost, "/api/v1/assistant/health/tell", http.StatusOK},
		{http.MethodGet, "/api/v1/assistant/health/items", http.StatusForbidden},
		{http.MethodPut, "/api/v1/assistant/health/items", http.StatusForbidden},
		{http.MethodDelete, "/api/v1/assistant/health/intake/00000000-0000-0000-0000-000000000000", http.StatusForbidden},
		{http.MethodGet, "/api/v1/assistant/health/intake/changes", http.StatusForbidden},
		{http.MethodPost, "/api/v1/assistant/health/intake/ui", http.StatusForbidden},
		{http.MethodPost, "/api/v1/assistant/health/intake/import", http.StatusForbidden},
		{http.MethodPost, "/api/v1/assistant/health/water/reminder", http.StatusForbidden},
		{http.MethodPost, "/api/v1/assistant/health/archive/batches", http.StatusForbidden},
	} {
		w, handled := serveCompatTest(t, AuthorityClaimed, "answer", tc.method, tc.path, nil, false, true, tr)
		if !handled || w.Code != tc.want {
			t.Errorf("%s %s: handled=%v code=%d want %d", tc.method, tc.path, handled, w.Code, tc.want)
		}
	}
}

func TestCompatArchiveScopeIsExactAndOnlyFiveReads(t *testing.T) {
	reads := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/assistant/health/archive/batches/batch-1"},
		{http.MethodGet, "/api/v1/assistant/health/archive/changes"},
		{http.MethodGet, "/api/v1/assistant/health/archive/samples?type=heart_rate"},
		{http.MethodGet, "/api/v1/assistant/health/archive/status"},
		{http.MethodGet, "/api/v1/assistant/health/archive/settings"},
	}
	for _, role := range []string{"scoped", "extension"} {
		for _, tc := range reads {
			tr := &recordingCompatTransport{}
			w, _ := serveCompatTest(t, AuthorityClaimed, role, tc.method, tc.path,
				[]string{extwire.ScopeHealthArchiveRead}, true, true, tr)
			if w.Code != http.StatusOK || tr.calls != 1 {
				t.Errorf("%s %s with archive.read: code=%d calls=%d", role, tc.path, w.Code, tr.calls)
			}
			tr = &recordingCompatTransport{}
			w, _ = serveCompatTest(t, AuthorityClaimed, role, tc.method, tc.path,
				[]string{extwire.ScopeAgentsRead}, true, true, tr)
			if w.Code != http.StatusForbidden || tr.calls != 0 {
				t.Errorf("%s %s without exact scope: code=%d calls=%d", role, tc.path, w.Code, tr.calls)
			}
			tr = &recordingCompatTransport{}
			w, _ = serveCompatTest(t, AuthorityClaimed, role, tc.method, tc.path, nil, false, false, tr)
			if w.Code != http.StatusForbidden || tr.calls != 0 {
				t.Errorf("%s %s without trusted relay context: code=%d calls=%d", role, tc.path, w.Code, tr.calls)
			}
		}
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/api/v1/assistant/health/intake"},
			{http.MethodGet, "/api/v1/assistant/health/items"},
			{http.MethodPost, "/api/v1/assistant/health/tell"},
			{http.MethodPut, "/api/v1/assistant/health/archive/settings"},
			{http.MethodPost, "/api/v1/assistant/health/archive/batches"},
		} {
			w, _ := serveCompatTest(t, AuthorityClaimed, role, tc.method, tc.path,
				[]string{extwire.ScopeHealthArchiveRead}, true, true, &recordingCompatTransport{})
			if w.Code != http.StatusForbidden {
				t.Errorf("%s %s expanded archive.read to another route: %d", role, tc.path, w.Code)
			}
		}
	}
}

func TestCompatReadonlyAndMissingRelayPrincipalDenied(t *testing.T) {
	for _, role := range []string{"readonly", "link", "peer", "unknown"} {
		w, _ := serveCompatTest(t, AuthorityClaimed, role, http.MethodGet,
			"/api/v1/assistant/health/intake", nil, false, true, &recordingCompatTransport{})
		if w.Code != http.StatusForbidden {
			t.Errorf("role %q: code=%d", role, w.Code)
		}
	}
	w, _ := serveCompatTest(t, AuthorityClaimed, "", http.MethodGet,
		"/api/v1/assistant/health/intake", nil, false, true, &recordingCompatTransport{})
	if w.Code != http.StatusForbidden {
		t.Fatalf("relayed request without principal inherited internal trust: %d", w.Code)
	}
	tr := &recordingCompatTransport{}
	w, handled := serveCompatTest(t, AuthorityClaimed, "", http.MethodGet,
		"/api/v1/assistant/health/intake", nil, false, false, tr)
	if !handled || w.Code != http.StatusOK || tr.calls != 1 {
		t.Fatalf("in-process trusted request: handled=%v code=%d calls=%d", handled, w.Code, tr.calls)
	}
}

func TestCompatHistoryAndWorkoutsNeverMatch(t *testing.T) {
	for _, target := range []string{
		"/api/v1/assistant/health/history/intake",
		"/api/v1/assistant/health/history/samples/export",
		"/api/v1/assistant/health/workouts",
		"/api/v1/assistant/health/strength/overview",
	} {
		r := compatRequest("full", http.MethodGet, target, nil, false, true)
		if _, _, ok := matchCompatRoute(r); ok {
			t.Fatalf("%s must stay outside the plugin compat table", target)
		}
	}
}

func TestCompatRebuildsQueryAndPath(t *testing.T) {
	tr := &recordingCompatTransport{}
	r := compatRequest("full", http.MethodGet,
		"/api/v1/assistant/health/archive/changes?after=42&limit=10&types=heart_rate&types=sleep_analysis&ignored=yes",
		nil, false, true)
	w := httptest.NewRecorder()
	if handled := Compat(w, r, func() Projection { return Projection{Authority: AuthorityClaimed} }, tr); !handled {
		t.Fatal("not handled")
	}
	if tr.suffix != "/assistant/health/archive/changes" {
		t.Fatalf("suffix=%q", tr.suffix)
	}
	if want := "after=42&limit=10&types=heart_rate&types=sleep_analysis"; tr.query != want {
		t.Fatalf("query=%q want %q", tr.query, want)
	}

	tr = &recordingCompatTransport{}
	r = compatRequest("full", http.MethodDelete,
		"/api/v1/assistant/health/intake/00000000-0000-0000-0000-000000000000", nil, false, true)
	w = httptest.NewRecorder()
	Compat(w, r, func() Projection { return Projection{Authority: AuthorityClaimed} }, tr)
	if tr.suffix != "/assistant/health/intake/00000000-0000-0000-0000-000000000000" {
		t.Fatalf("delete suffix=%q", tr.suffix)
	}
}

func TestMediaStaysOnLegacyReadOnlyHandler(t *testing.T) {
	r := compatRequest("full", http.MethodGet, "/api/v1/extensions/-health-intake/-/image/token", nil, false, true)
	if _, _, ok := matchCompatRoute(r); ok {
		t.Fatal("catalog media must use the narrow legacy token handler, not the plugin command table")
	}
}

func TestCompatOfflineCacheRoutesAndVerifiedHeaders(t *testing.T) {
	// LEGACY passes through untouched.
	tr := &recordingCompatTransport{}
	w, handled := serveCompatTest(t, AuthorityLegacy, "full", http.MethodPut,
		assistantwire.RouteHealthOfflineCacheSummary, nil, false, true, tr)
	if handled || w.Code != http.StatusOK || tr.calls != 0 {
		t.Fatalf("LEGACY offline-cache summary must fall through: handled=%v code=%d calls=%d", handled, w.Code, tr.calls)
	}

	// FROZEN rejects with 503.
	w, handled = serveCompatTest(t, AuthorityFrozen, "full", http.MethodPut,
		assistantwire.RouteHealthOfflineCacheSettings, nil, false, true, tr)
	if !handled || w.Code != http.StatusServiceUnavailable || tr.calls != 0 {
		t.Fatalf("FROZEN offline-cache settings must return 503: handled=%v code=%d calls=%d", handled, w.Code, tr.calls)
	}

	// Non-full roles (answer, scoped, extension, readonly) are forbidden in CLAIMED.
	for _, role := range []string{"answer", "scoped", "extension", "readonly"} {
		w, handled = serveCompatTest(t, AuthorityClaimed, role, http.MethodGet,
			assistantwire.RouteHealthOfflineCacheSettings, []string{extwire.ScopeHealthArchiveRead}, true, true, tr)
		if !handled || w.Code != http.StatusForbidden {
			t.Errorf("CLAIMED offline-cache settings role %q: handled=%v code=%d want 403", role, handled, w.Code)
		}
	}

	// CLAIMED forwards verified Hub headers on PUT summary and DELETE (with credential_id query) and ignores forged X-Persona-Device.
	tr = &recordingCompatTransport{}
	r := compatRequest("full", http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary, nil, false, true)
	r.Header.Set(assistantwire.DeviceIDHeader, "dev_verified_1")
	r.Header.Set(extwire.HeaderDevice, "forged_client_device")
	r.Header.Set(assistantwire.DeviceNameHeader, "Owner iPhone")
	r.Header.Set(assistantwire.ClientHeader, "ios-app/3.0+400")
	w = httptest.NewRecorder()
	if !Compat(w, r, func() Projection { return Projection{Authority: AuthorityClaimed} }, tr) || w.Code != http.StatusOK {
		t.Fatalf("CLAIMED PUT summary failed: code=%d", w.Code)
	}
	if tr.suffix != "/assistant/health/offline-cache/summary" ||
		tr.header.Get(assistantwire.DeviceIDHeader) != "dev_verified_1" ||
		tr.header.Get(extwire.HeaderDevice) != "dev_verified_1" ||
		tr.header.Get(extwire.HeaderDeviceName) != "Owner iPhone" ||
		tr.header.Get(extwire.HeaderClient) != "ios-app/3.0+400" {
		t.Fatalf("unexpected compat headers: suffix=%q headers=%+v", tr.suffix, tr.header)
	}

	tr = &recordingCompatTransport{}
	r = compatRequest("full", http.MethodDelete, assistantwire.RouteHealthOfflineCache+"?credential_id=self&ignored=1", nil, false, true)
	r.Header.Set(assistantwire.DeviceIDHeader, "dev_verified_1")
	w = httptest.NewRecorder()
	if !Compat(w, r, func() Projection { return Projection{Authority: AuthorityClaimed} }, tr) || w.Code != http.StatusOK {
		t.Fatalf("CLAIMED DELETE failed: code=%d", w.Code)
	}
	if tr.query != "credential_id=self" || tr.header.Get(extwire.HeaderDevice) != "dev_verified_1" {
		t.Fatalf("unexpected DELETE compat forward: query=%q headers=%+v", tr.query, tr.header)
	}
}
