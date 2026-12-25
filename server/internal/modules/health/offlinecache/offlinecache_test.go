package offlinecache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/wireids"
)

type memOfflineCacheStore struct {
	mu          sync.Mutex
	settings    assistantwire.HealthOfflineCacheSettings
	rows        map[string]assistantwire.HealthOfflineSnapshotRecord // key: cred + "\x00" + kind
	writeClosed bool
	selectErr   error
	deleteCalls []string
}

func newMemStore() *memOfflineCacheStore {
	return &memOfflineCacheStore{rows: make(map[string]assistantwire.HealthOfflineSnapshotRecord)}
}

func rowKey(cred, kind string) string { return cred + "\x00" + kind }

func (m *memOfflineCacheStore) GetHealthOfflineCacheSettings(_ context.Context) (assistantwire.HealthOfflineCacheSettings, []assistantwire.HealthOfflineCacheDeviceMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	devices := []assistantwire.HealthOfflineCacheDeviceMeta{}
	for _, r := range m.rows {
		if r.Kind != assistantwire.HealthOfflineCacheKindSummary {
			continue
		}
		devices = append(devices, assistantwire.HealthOfflineCacheDeviceMeta{
			CredentialID: r.CredentialID,
			DeviceName:   r.DeviceName,
			AsOf:         r.AsOf,
			ExpiresAt:    r.ExpiresAt,
			MetricsCount: len(r.Metrics),
			PayloadBytes: r.PayloadBytes,
		})
	}
	return m.settings, devices, nil
}

func (m *memOfflineCacheStore) SetHealthOfflineCacheSettings(_ context.Context, enabled bool, expectedRevision int64) (assistantwire.HealthOfflineCacheSettings, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writeClosed {
		return assistantwire.HealthOfflineCacheSettings{}, 0, assistantwire.ErrHealthAuthorityClosed
	}
	if expectedRevision != m.settings.Revision {
		return m.settings, 0, assistantwire.ErrHealthOfflineCacheConflict
	}
	if enabled == m.settings.Enabled {
		return m.settings, 0, nil
	}
	wasEnabled := m.settings.Enabled
	m.settings.Enabled = enabled
	m.settings.Revision++
	var purged int64
	if wasEnabled && !enabled {
		purged = int64(len(m.rows))
		clear(m.rows)
	}
	return m.settings, purged, nil
}

func (m *memOfflineCacheStore) UpsertHealthOfflineSnapshot(_ context.Context, snap assistantwire.HealthOfflineSnapshotRecord) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writeClosed {
		return false, assistantwire.ErrHealthAuthorityClosed
	}
	if !m.settings.Enabled {
		return false, assistantwire.ErrHealthOfflineCacheDisabled
	}
	kind := snap.Kind
	if kind == "" {
		kind = assistantwire.HealthOfflineCacheKindSummary
	}
	k := rowKey(string(snap.CredentialID), kind)
	if ex, ok := m.rows[k]; ok {
		if snap.AsOf.Before(ex.AsOf) {
			return true, nil
		}
		if bytes.Equal(ex.ContentSHA256, snap.ContentSHA256) {
			if snap.AsOf.After(ex.AsOf) {
				ex.AsOf = snap.AsOf
				ex.ExpiresAt = snap.ExpiresAt
				ex.UpdatedAt = snap.UpdatedAt
				m.rows[k] = ex
			}
			return true, nil
		}
	}
	snap.Kind = kind
	m.rows[k] = snap
	return false, nil
}

func (m *memOfflineCacheStore) SelectHealthOfflineSummary(_ context.Context, kind, primaryCred string, allowCreds []string, now time.Time) (*assistantwire.HealthOfflineSnapshotRecord, []string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.selectErr != nil {
		return nil, nil, false, m.selectErr
	}
	if !m.settings.Enabled {
		return nil, nil, false, nil
	}
	allowed := map[string]bool{}
	for _, c := range allowCreds {
		allowed[c] = true
	}
	var best *assistantwire.HealthOfflineSnapshotRecord
	var unauthorized []string
	var hasExpired bool
	for _, rec := range m.rows {
		if rec.Kind != kind {
			continue
		}
		cred := string(rec.CredentialID)
		if !allowed[cred] {
			if !slices.Contains(unauthorized, cred) {
				unauthorized = append(unauthorized, cred)
			}
			continue
		}
		if !rec.ExpiresAt.After(now) || now.Sub(rec.AsOf) > assistantwire.HealthOfflineCacheTTL {
			hasExpired = true
			continue
		}
		if primaryCred != "" && cred != primaryCred {
			continue
		}
		if best == nil || rec.AsOf.After(best.AsOf) || (rec.AsOf.Equal(best.AsOf) && string(rec.CredentialID) < string(best.CredentialID)) {
			cp := rec
			best = &cp
		}
	}
	return best, unauthorized, hasExpired, nil
}

func (m *memOfflineCacheStore) DeleteHealthOfflineSnapshots(_ context.Context, credentialID string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writeClosed {
		return 0, assistantwire.ErrHealthAuthorityClosed
	}
	m.deleteCalls = append(m.deleteCalls, credentialID)
	if credentialID == "" {
		n := int64(len(m.rows))
		clear(m.rows)
		return n, nil
	}
	var deleted int64
	for k, r := range m.rows {
		if string(r.CredentialID) == credentialID {
			delete(m.rows, k)
			deleted++
		}
	}
	return deleted, nil
}

func (m *memOfflineCacheStore) PruneExpiredHealthOfflineSnapshots(_ context.Context, now time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writeClosed {
		return 0, assistantwire.ErrHealthAuthorityClosed
	}
	cutoff := now.Add(-assistantwire.HealthOfflineCacheTTL)
	var deleted int64
	for k, r := range m.rows {
		if !r.ExpiresAt.After(now) || r.AsOf.Before(cutoff) {
			delete(m.rows, k)
			deleted++
		}
	}
	return deleted, nil
}

type fakeHost struct {
	st   Store
	mu   sync.Mutex
	logs []string
}

func (h *fakeHost) Logf(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
}

func (h *fakeHost) OfflineCacheStore() Store { return h.st }

func (h *fakeHost) joinedLogs() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.logs, "\n")
}

func newTestMux(st Store, now time.Time) (*http.ServeMux, *Service, *fakeHost) {
	h := &fakeHost{st: st}
	svc := New(h).WithClock(func() time.Time { return now })
	mux := http.NewServeMux()
	svc.Routes(func(pattern string, fn http.HandlerFunc) {
		mux.HandleFunc(pattern, fn)
	})
	return mux, svc, h
}

func relayedReq(method, path string, body []byte, role, deviceID, deviceName, clientHint string) *http.Request {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r = r.WithContext(assistantwire.WithHTTPRelayPrincipal(r.Context(), assistantwire.HTTPRelayPrincipal{}))
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	if deviceID != "" {
		r.Header.Set(assistantwire.DeviceIDHeader, deviceID)
	}
	if deviceName != "" {
		r.Header.Set(assistantwire.DeviceNameHeader, deviceName)
	}
	if clientHint != "" {
		r.Header.Set(assistantwire.ClientHeader, clientHint)
	}
	return r
}

func validSummaryBody(asOf time.Time) []byte {
	b, _ := json.Marshal(map[string]any{
		"as_of":       asOf.Format(time.RFC3339),
		"time_zone":   "Asia/Shanghai",
		"window_days": 90,
		"metrics":     []string{"steps", "sleep", "heart_rate", "weight", "resting_heart_rate"},
		"rows": map[string]any{
			asOf.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02"): map[string]any{
				"steps":              8432,
				"sleep":              7.25,
				"weight":             68.4,
				"resting_heart_rate": 54,
				"heart_rate":         map[string]any{"average": 68, "min": 51, "max": 132},
			},
			asOf.In(time.FixedZone("CST", 8*3600)).AddDate(0, 0, -1).Format("2006-01-02"): map[string]any{
				"steps": 10240,
				"sleep": 8.1,
			},
		},
	})
	return b
}

// T1-1: opt-in disabled write (409), atomic true->false purge + concurrent upload race, revision conflict (409).
func TestSettingsLifecycleConcurrencyAndDisablePurge(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	st := newMemStore()
	mux, _, host := newTestMux(st, now)

	// Default disabled -> PUT summary returns 409 offline_cache_disabled.
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary,
		validSummaryBody(now.Add(-5*time.Minute)), "full", "dev_iphone1", "Owner iPhone", "ios-app/3.0+400"))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "offline_cache_disabled") {
		t.Fatalf("disabled summary PUT = %d %s, want 409 offline_cache_disabled", w.Code, w.Body.String())
	}

	// Enable with revision 0 -> 200 revision 1.
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSettings,
		[]byte(`{"enabled":true,"revision":0}`), "full", "dev_iphone1", "Owner iPhone", "ios-app/3.0+400"))
	if w.Code != http.StatusOK {
		t.Fatalf("enable settings = %d %s", w.Code, w.Body.String())
	}

	// Stale revision 0 -> 409 revision_conflict.
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSettings,
		[]byte(`{"enabled":false,"revision":0}`), "full", "dev_iphone1", "Owner iPhone", "ios-app/3.0+400"))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "revision_conflict") {
		t.Fatalf("stale revision = %d %s, want 409 revision_conflict", w.Code, w.Body.String())
	}

	// Upload summary twice -> first changed, second sha256 dedupe unchanged=true.
	body := validSummaryBody(now.Add(-5 * time.Minute))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary,
		body, "full", "dev_iphone1", "Owner iPhone", "ios-app/3.0+400"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"unchanged":false`) {
		t.Fatalf("first upload = %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary,
		body, "full", "dev_iphone1", "Owner iPhone", "ios-app/3.0+400"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"unchanged":true`) {
		t.Fatalf("second upload dedupe = %d %s", w.Code, w.Body.String())
	}

	// GET settings returns metadata only, never raw metric values.
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodGet, assistantwire.RouteHealthOfflineCacheSettings, nil, "full", "dev_iphone1", "", ""))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "8432") || !strings.Contains(w.Body.String(), "dev_iphone1") {
		t.Fatalf("GET settings leaked values or missed metadata: %d %s", w.Code, w.Body.String())
	}

	// Concurrent uploads racing with true -> false disable+purge must never leave any row after disable completes.
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rw := httptest.NewRecorder()
			mux.ServeHTTP(rw, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary,
				validSummaryBody(now.Add(-time.Duration(idx+1)*time.Minute)), "full", fmt.Sprintf("dev_race_%d", idx), "iPhone", "ios-app/3.0"))
		}(i)
	}
	dw := httptest.NewRecorder()
	mux.ServeHTTP(dw, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSettings,
		[]byte(`{"enabled":false,"revision":1}`), "full", "dev_iphone1", "Owner iPhone", "ios-app/3.0"))
	if dw.Code != http.StatusOK {
		t.Fatalf("disable settings = %d %s", dw.Code, dw.Body.String())
	}
	wg.Wait()

	st.mu.Lock()
	leftover := len(st.rows)
	st.mu.Unlock()
	if leftover != 0 {
		t.Fatalf("rows remained after atomic disable+purge under concurrent uploads: %d", leftover)
	}

	// T1-7 privacy log check: logs must never contain raw health metric values.
	logs := host.joinedLogs()
	for _, secret := range []string{"8432", "10240", "68.4", "132", "dev_iphone1"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("sensitive value or raw credential %q leaked into logs:\n%s", secret, logs)
		}
	}
}

// T1-2: Role, master token, platform hints, 256 KiB limit (413), and 12-metric type & range validation (400).
func TestIdentityPlatformSizeAndMetricValidation(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	st := newMemStore()
	st.settings = assistantwire.HealthOfflineCacheSettings{Enabled: true, Revision: 1}
	mux, _, _ := newTestMux(st, now)
	validBody := validSummaryBody(now.Add(-10 * time.Minute))

	// Non-full roles and extension headers denied (403).
	for _, role := range []string{"readonly", "answer", "scoped", "extension", "unknown"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary,
			validBody, role, "dev_1", "iPhone", "ios-app/3.0"))
		if w.Code != http.StatusForbidden {
			t.Errorf("role %q summary PUT = %d, want 403", role, w.Code)
		}
		w = httptest.NewRecorder()
		mux.ServeHTTP(w, relayedReq(http.MethodGet, assistantwire.RouteHealthOfflineCacheSettings, nil, role, "dev_1", "", ""))
		if w.Code != http.StatusForbidden {
			t.Errorf("role %q settings GET = %d, want 403", role, w.Code)
		}
	}

	// Master token (X-Persona-Device-Id == "") denied on write (403), even if client forges X-Persona-Device!
	masterReq := relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary, validBody, "full", "", "Master", "ios-app/3.0")
	masterReq.Header.Set(extwire.HeaderDevice, "forged_dev")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, masterReq)
	if w.Code != http.StatusForbidden {
		t.Fatalf("master token with forged X-Persona-Device = %d %s, want 403", w.Code, w.Body.String())
	}

	// DELETE ?credential_id=self with master token denied (403).
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodDelete, assistantwire.RouteHealthOfflineCache+"?credential_id=self", nil, "full", "", "", ""))
	if w.Code != http.StatusForbidden {
		t.Fatalf("DELETE ?credential_id=self with master token = %d, want 403", w.Code)
	}

	// Non-iPhone platforms denied (403).
	for _, clientHint := range []string{"ipad-app/3.0", "ipados/18", "android-app/2.1", "web/1", "macos-app/1.0"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary,
			validBody, "full", "dev_other", "Device", clientHint))
		if w.Code != http.StatusForbidden {
			t.Errorf("client %q = %d, want 403", clientHint, w.Code)
		}
	}

	// Payload > 256 KiB returns 413.
	oversize := bytes.Repeat([]byte("a"), MaxSummaryPayloadBytes+10)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary,
		oversize, "full", "dev_iphone1", "iPhone", "ios-app/3.0"))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize payload = %d, want 413", w.Code)
	}

	// Invalid payloads return 400.
	badPayloads := map[string]string{
		"negative steps":          fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["steps"],"rows":{"2026-12-24":{"steps":-5}}}`, now.Format(time.RFC3339)),
		"string steps":            fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["steps"],"rows":{"2026-12-24":{"steps":"100"}}}`, now.Format(time.RFC3339)),
		"sleep > 24":              fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["sleep"],"rows":{"2026-12-24":{"sleep":25}}}`, now.Format(time.RFC3339)),
		"weight == 0":             fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["weight"],"rows":{"2026-12-24":{"weight":0}}}`, now.Format(time.RFC3339)),
		"hr missing average":      fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["heart_rate"],"rows":{"2026-12-24":{"heart_rate":{"min":50,"max":100}}}}`, now.Format(time.RFC3339)),
		"hr min > average":        fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["heart_rate"],"rows":{"2026-12-24":{"heart_rate":{"average":60,"min":70}}}}`, now.Format(time.RFC3339)),
		"hr extra field":          fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["heart_rate"],"rows":{"2026-12-24":{"heart_rate":{"average":60,"extra":1}}}}`, now.Format(time.RFC3339)),
		"unknown metric":          fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["blood_glucose"],"rows":{}}`, now.Format(time.RFC3339)),
		"future as_of":            fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["steps"],"rows":{}}`, now.Add(15*time.Minute).Format(time.RFC3339)),
		"expired as_of (>48h)":    fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["steps"],"rows":{}}`, now.Add(-49*time.Hour).Format(time.RFC3339)),
		"row date after as_of":    fmt.Sprintf(`{"as_of":%q,"time_zone":"UTC","window_days":7,"metrics":["steps"],"rows":{"2026-12-25":{"steps":10}}}`, now.Format(time.RFC3339)),
		"unknown top-level field": fmt.Sprintf(`{"as_of":%q,"window_days":7,"metrics":["steps"],"rows":{},"extra":true}`, now.Format(time.RFC3339)),
	}
	for name, raw := range badPayloads {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary,
			[]byte(raw), "full", "dev_iphone1", "iPhone", "ios-app/3.0"))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d %s, want 400", name, w.Code, w.Body.String())
		}
	}

	// DELETE ?credential_id=self removes only caller's row.
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary, validBody, "full", "dev_a", "iPhone A", "ios-app/3.0"))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary, validBody, "full", "dev_b", "iPhone B", "ios-app/3.0"))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodDelete, assistantwire.RouteHealthOfflineCache+"?credential_id=self", nil, "full", "dev_a", "iPhone A", "ios-app/3.0"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":1`) {
		t.Fatalf("DELETE self = %d %s", w.Code, w.Body.String())
	}
	st.mu.Lock()
	_, hasA := st.rows[rowKey("dev_a", "summary")]
	_, hasB := st.rows[rowKey("dev_b", "summary")]
	st.mu.Unlock()
	if hasA || !hasB {
		t.Fatalf("DELETE self left wrong rows: hasA=%v hasB=%v", hasA, hasB)
	}
}

func healthCaller() assistantwire.HealthOfflineCaller {
	return assistantwire.HealthOfflineCaller{
		Assistant:        true,
		CallerSpace:      identity.SpaceHealth,
		CallerSpaceKnown: true,
	}
}

// T1-3: All 12 caller-isolation & safe-degradation scenarios fail closed; only SpaceHealth conversation/routine allowed.
func TestCallerIsolationEightGatesFailClosed(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	st := newMemStore()
	st.settings = assistantwire.HealthOfflineCacheSettings{Enabled: true, Revision: 1}
	_, svc, _ := newTestMux(st, now)

	_, err := st.UpsertHealthOfflineSnapshot(t.Context(), assistantwire.HealthOfflineSnapshotRecord{
		CredentialID:  wireids.DeviceID("dev_iphone1"),
		Kind:          assistantwire.HealthOfflineCacheKindSummary,
		DeviceName:    "Owner iPhone",
		AsOf:          now.Add(-time.Hour),
		ExpiresAt:     now.Add(47 * time.Hour),
		TimeZone:      "UTC",
		WindowDays:    90,
		Metrics:       []string{"steps"},
		RowsJSON:      json.RawMessage(`{"2026-12-24":{"steps":4321}}`),
		PayloadBytes:  64,
		ContentSHA256: []byte("sha1"),
	})
	if err != nil {
		t.Fatal(err)
	}

	meta := &assistantwire.PhoneFallbackMeta{
		FailureKind:                 assistantwire.PhoneFallbackOffline,
		ActiveIOSFallbackCreds:      []string{"dev_iphone1"},
		ActiveIOSCredsAuthoritative: true,
	}

	deniedCases := []struct {
		name   string
		caller assistantwire.HealthOfflineCaller
	}{
		{"main conversation", assistantwire.HealthOfflineCaller{Assistant: true, CallerSpace: "", CallerSpaceKnown: true}},
		{"ordinary coding agent", assistantwire.HealthOfflineCaller{Assistant: false, CallerSpace: identity.SpaceHealth, CallerSpaceKnown: true}},
		{"guest conversation", func() assistantwire.HealthOfflineCaller { c := healthCaller(); c.Guest = true; return c }()},
		{"guestOf returned error", func() assistantwire.HealthOfflineCaller { c := healthCaller(); c.GuestErr = true; return c }()},
		{"visitor external link", func() assistantwire.HealthOfflineCaller { c := healthCaller(); c.Visitor = "vis_1"; return c }()},
		{"meeting room", func() assistantwire.HealthOfflineCaller { c := healthCaller(); c.Room = true; return c }()},
		{"inbox model call", func() assistantwire.HealthOfflineCaller { c := healthCaller(); c.InboxModelCall = true; return c }()},
		{"web bundle review session", func() assistantwire.HealthOfflineCaller { c := healthCaller(); c.WebBundleReview = true; return c }()},
		{"dashboard page routine", func() assistantwire.HealthOfflineCaller { c := healthCaller(); c.PageRoutine = true; return c }()},
		{"aside side chat", func() assistantwire.HealthOfflineCaller { c := healthCaller(); c.Aside = true; return c }()},
		{"older node first turn missing cwd", assistantwire.HealthOfflineCaller{Assistant: true, CallerSpace: "", CallerSpaceKnown: false}},
		{"cross-machine offline logical placeholder", func() assistantwire.HealthOfflineCaller {
			c := healthCaller()
			c.OfflineLogicalFallback = true
			return c
		}()},
	}

	for _, tc := range deniedCases {
		if _, ok := svc.Fallback(t.Context(), assistantwire.HealthOfflineFallbackRequest{
			Tool: "phone_health_summary", Args: json.RawMessage(`{"metrics":["steps"],"days":7}`),
			Fallback: meta, Caller: tc.caller,
		}); ok {
			t.Errorf("%s: expected fail-closed miss, but fallback returned cached data", tc.name)
		}
	}

	// SpaceHealth conversation (and SpaceHealth scheduled routine, which also resolves CallerSpace == SpaceHealth) succeeds.
	res, ok := svc.Fallback(t.Context(), assistantwire.HealthOfflineFallbackRequest{
		Tool: "phone_health_summary", Args: json.RawMessage(`{"metrics":["steps"],"days":7}`),
		Fallback: meta, Caller: healthCaller(),
	})
	if !ok || res.IsError || len(res.Content) != 2 {
		t.Fatalf("SpaceHealth fallback failed: ok=%v res=%+v", ok, res)
	}
	if !strings.Contains(res.Content[0].Text, "offline cache") || !strings.Contains(res.Content[1].Text, `"source":"hub_cache"`) ||
		!strings.Contains(res.Content[1].Text, `"partial":true`) || !strings.Contains(res.Content[1].Text, `"cached_device":"Owner iPhone"`) {
		t.Fatalf("unexpected fallback output: %+v", res.Content)
	}
}

// T1-4: Primary offline/timeout never crosses devices, not_offered/no_ios_device/disabled blocked,
// CredentialRevoked + missed-event ActiveIOSFallbackCreds whitelist & lazy cleanup, and >48h TTL expiry.
func TestFallbackRoutingRevocationAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	st := newMemStore()
	st.settings = assistantwire.HealthOfflineCacheSettings{Enabled: true, Revision: 1}
	_, svc, _ := newTestMux(st, now)

	seed := func(cred, name string, asOf time.Time, steps int) {
		_, err := st.UpsertHealthOfflineSnapshot(t.Context(), assistantwire.HealthOfflineSnapshotRecord{
			CredentialID:  wireids.DeviceID(cred),
			Kind:          assistantwire.HealthOfflineCacheKindSummary,
			DeviceName:    name,
			AsOf:          asOf,
			ExpiresAt:     asOf.Add(assistantwire.HealthOfflineCacheTTL),
			TimeZone:      "UTC",
			WindowDays:    90,
			Metrics:       []string{"steps"},
			RowsJSON:      json.RawMessage(fmt.Sprintf(`{"2026-12-24":{"steps":%d}}`, steps)),
			PayloadBytes:  64,
			ContentSHA256: []byte(fmt.Sprintf("%s-%d", cred, steps)),
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	seed("dev_secondary", "Backup iPhone", now.Add(-30*time.Minute), 9999)

	// primary_offline with only secondary cached -> must NOT cross-device fallback.
	if _, ok := svc.Fallback(t.Context(), assistantwire.HealthOfflineFallbackRequest{
		Tool: "phone_health_summary", Args: json.RawMessage(`{"metrics":["steps"]}`),
		Fallback: &assistantwire.PhoneFallbackMeta{
			FailureKind:                 assistantwire.PhoneFallbackPrimaryOffline,
			PrimaryCred:                 "dev_primary",
			ActiveIOSFallbackCreds:      []string{"dev_primary", "dev_secondary"},
			ActiveIOSCredsAuthoritative: true,
		},
		Caller: healthCaller(),
	}); ok {
		t.Fatal("primary_offline fell back to secondary iPhone cache")
	}

	// Primary timeout with only secondary cached -> must NOT cross-device fallback.
	if _, ok := svc.Fallback(t.Context(), assistantwire.HealthOfflineFallbackRequest{
		Tool: "phone_health_summary", Args: json.RawMessage(`{"metrics":["steps"]}`),
		Fallback: &assistantwire.PhoneFallbackMeta{
			FailureKind:                 assistantwire.PhoneFallbackTimeout,
			PrimaryCred:                 "dev_primary",
			ActiveIOSFallbackCreds:      []string{"dev_primary", "dev_secondary"},
			ActiveIOSCredsAuthoritative: true,
		},
		Caller: healthCaller(),
	}); ok {
		t.Fatal("primary timeout fell back to secondary iPhone cache")
	}

	// not_offered, no_ios_device, disabled -> strictly no fallback.
	for _, kind := range []string{assistantwire.PhoneFallbackNotOffered, assistantwire.PhoneFallbackNoIOSDevice, assistantwire.PhoneFallbackDisabled} {
		if _, ok := svc.Fallback(t.Context(), assistantwire.HealthOfflineFallbackRequest{
			Tool: "phone_health_summary", Args: json.RawMessage(`{"metrics":["steps"]}`),
			Fallback: &assistantwire.PhoneFallbackMeta{
				FailureKind:            kind,
				ActiveIOSFallbackCreds: []string{"dev_secondary"},
			},
			Caller: healthCaller(),
		}); ok {
			t.Errorf("failure kind %q must never use offline cache", kind)
		}
	}

	// Missed EventCredentialRevoked: dev_secondary is NOT in Hub's authoritative ActiveIOSFallbackCreds ->
	// must NOT be returned AND must be lazily deleted.
	if _, ok := svc.Fallback(t.Context(), assistantwire.HealthOfflineFallbackRequest{
		Tool: "phone_health_summary", Args: json.RawMessage(`{"metrics":["steps"]}`),
		Fallback: &assistantwire.PhoneFallbackMeta{
			FailureKind:                 assistantwire.PhoneFallbackOffline,
			ActiveIOSFallbackCreds:      []string{"dev_other"},
			ActiveIOSCredsAuthoritative: true,
		},
		Caller: healthCaller(),
	}); ok {
		t.Fatal("revoked device cache was returned despite absence from ActiveIOSFallbackCreds")
	}
	st.mu.Lock()
	_, stillPresent := st.rows[rowKey("dev_secondary", "summary")]
	st.mu.Unlock()
	if stillPresent {
		t.Fatal("stale revoked device cache was not lazily deleted")
	}

	// Real-time CredentialRevoked deletes immediately.
	seed("dev_live_revoke", "Revoked iPhone", now.Add(-10*time.Minute), 1234)
	svc.CredentialRevoked(t.Context(), "dev_live_revoke")
	st.mu.Lock()
	_, afterRevoke := st.rows[rowKey("dev_live_revoke", "summary")]
	st.mu.Unlock()
	if afterRevoke {
		t.Fatal("CredentialRevoked did not delete snapshot immediately")
	}

	// Snapshot older than 48h -> miss AND pruned via TTL-bounded prune (never DeleteHealthOfflineSnapshots by cred).
	st.mu.Lock()
	st.deleteCalls = nil
	st.mu.Unlock()
	seed("dev_expired", "Old iPhone", now.Add(-49*time.Hour), 5555)
	if _, ok := svc.Fallback(t.Context(), assistantwire.HealthOfflineFallbackRequest{
		Tool: "phone_health_summary", Args: json.RawMessage(`{"metrics":["steps"]}`),
		Fallback: &assistantwire.PhoneFallbackMeta{
			FailureKind:                 assistantwire.PhoneFallbackOffline,
			ActiveIOSFallbackCreds:      []string{"dev_expired"},
			ActiveIOSCredsAuthoritative: true,
		},
		Caller: healthCaller(),
	}); ok {
		t.Fatal("expired (>48h) snapshot was returned")
	}
	st.mu.Lock()
	_, expiredStillThere := st.rows[rowKey("dev_expired", "summary")]
	delCalls := slices.Clone(st.deleteCalls)
	st.mu.Unlock()
	if expiredStillThere {
		t.Fatal("expired (>48h) snapshot was not cleaned up")
	}
	if len(delCalls) != 0 {
		t.Fatalf("expired active credential triggered DeleteHealthOfflineSnapshots(%v); must only TTL-prune", delCalls)
	}

	// Undeclared row metric (rows contains sleep while top-level metrics only declares steps) -> 400.
	undeclaredBody := []byte(fmt.Sprintf(`{"as_of":%q,"time_zone":"UTC","window_days":90,"metrics":["steps"],"rows":{"2026-12-24":{"steps":1000,"sleep":7.5}}}`, now.Add(-5*time.Minute).Format(time.RFC3339)))
	muxVal, _, _ := newTestMux(st, now)
	wUndeclared := httptest.NewRecorder()
	muxVal.ServeHTTP(wUndeclared, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary,
		undeclaredBody, "full", "dev_iphone1", "iPhone", "ios-app/3.0"))
	if wUndeclared.Code != http.StatusBadRequest {
		t.Fatalf("undeclared row metric returned %d, want 400 (body=%s)", wUndeclared.Code, wUndeclared.Body.String())
	}

	// Out-of-order older upload with different hash must not overwrite newer snapshot.
	seed("dev_order", "Order iPhone", now.Add(-10*time.Minute), 9000)
	olderBody := []byte(fmt.Sprintf(`{"as_of":%q,"time_zone":"UTC","window_days":90,"metrics":["steps"],"rows":{"2026-12-24":{"steps":100}}}`, now.Add(-40*time.Minute).Format(time.RFC3339)))
	wOlder := httptest.NewRecorder()
	muxVal.ServeHTTP(wOlder, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSummary,
		olderBody, "full", "dev_order", "Order iPhone", "ios-app/3.0"))
	if wOlder.Code != http.StatusOK {
		t.Fatalf("older upload returned %d: %s", wOlder.Code, wOlder.Body.String())
	}
	var olderResp struct {
		Unchanged bool `json:"unchanged"`
	}
	_ = json.Unmarshal(wOlder.Body.Bytes(), &olderResp)
	if !olderResp.Unchanged {
		t.Fatalf("older upload unchanged = false, want true")
	}
	st.mu.Lock()
	orderRow := st.rows[rowKey("dev_order", "summary")]
	st.mu.Unlock()
	if !orderRow.AsOf.Equal(now.Add(-10 * time.Minute)) {
		t.Fatalf("older upload overwrote newer row: as_of=%v", orderRow.AsOf)
	}

	// Authority FROZEN write refusal -> HTTP returns 503.
	st.writeClosed = true
	mux, _, _ := newTestMux(st, now)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, relayedReq(http.MethodPut, assistantwire.RouteHealthOfflineCacheSettings,
		[]byte(`{"enabled":false,"revision":1}`), "full", "dev_iphone1", "iPhone", "ios-app/3.0"))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("FROZEN write returned %d, want 503", w.Code)
	}
}

var _ = errors.New
