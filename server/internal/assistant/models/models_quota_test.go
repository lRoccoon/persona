package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/quota"
)

// quotaTestService builds an assistant Service on the fake hub with machine "server" advertising the given raw
// launchers.list snapshot. The list includes runtime-bridge sources (e.g. "orca") that launcherViews omits, exactly
// as the node reports them for the Orca bridge.
func quotaTestService(t *testing.T, launchers ...proto.Launcher) (*Component, *serviceHost) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.zshrc = map[string][]proto.Launcher{"server": launchers}
	f.nodes = map[string]nodeAnswer{}
	s := newTestService(t, f)
	return s, f
}

func quotaRecorderBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON %q: %v", rec.Body.String(), err)
	}
	return body
}

// TestLauncherQuotaKnownGatewaylessLaunchersReturnUnsupported covers the production 502 chain: the Orca bridge
// launchers (source "orca", no BaseURL) and the plain built-in `claude` are known machine launchers but absent from
// launcherViews. The quota route must answer 200 {unsupported:true, error:<localized>} from the manager itself,
// without calling the node's launchers.http, and launcherQuota must remember the no-gateway cause.
func TestLauncherQuotaKnownGatewaylessLaunchersReturnUnsupported(t *testing.T) {
	var httpCalls atomic.Int32
	s, f := quotaTestService(t,
		proto.Launcher{Name: "claude", Source: "zshrc"}, // the machine's plain claude entry (the views skip the name)
		proto.Launcher{Name: "orca-claude", Source: "orca"},
		proto.Launcher{Name: "orca-codex", Source: "orca", Agent: "codex"},
		proto.Launcher{Name: "orca-antigravity", Source: "orca", Agent: "antigravity"},
	)
	f.mu.Lock()
	f.nodes[assistantwire.DeviceLaunchersHTTP] = func(string, json.RawMessage) (any, error) {
		httpCalls.Add(1)
		return nil, errors.New("launchers.http must not be called for a locally-known gatewayless launcher")
	}
	f.mu.Unlock()

	ctx := context.Background()
	for _, name := range []string{"claude", "orca-claude", "orca-codex", "orca-antigravity"} {
		t.Run(name, func(t *testing.T) {
			e, err := s.LauncherQuota(ctx, name, "server", false)
			if err != nil {
				t.Fatalf("launcherQuota: %v", err)
			}
			if !errors.Is(e.Cause, ErrNoGateway) {
				t.Fatalf("cause = %v, want errNoGateway", e.Cause)
			}

			rec := request(s, http.MethodGet, "/api/v1/launchers/"+name+"/quota?machine=server", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
			}
			body := quotaRecorderBody(t, rec)
			if body["unsupported"] != true {
				t.Fatalf("body = %s, want unsupported:true", rec.Body.String())
			}
			msg, _ := body["error"].(string)
			if msg == "" {
				t.Fatalf("body = %s, want a localized error message", rec.Body.String())
			}
			if _, hasQuota := body["quota"]; hasQuota {
				t.Fatalf("unsupported answer must not carry quota: %s", rec.Body.String())
			}
		})
	}
	if n := httpCalls.Load(); n != 0 {
		t.Fatalf("node launchers.http called %d times for gatewayless known launchers", n)
	}
}

// TestLauncherQuotaNodeEmptyMetadataMapsToUnsupportedAndCaches covers a zshrc/path launcher that IS in the quota
// views: the fixed node answers the req==nil metadata with an empty base_url instead of the hard Chinese error; the
// manager maps it to CodeNoGateway → 200 unsupported, caches the entry for a minute (no repeat node call), and
// refresh=1 re-reads.
func TestLauncherQuotaNodeEmptyMetadataMapsToUnsupportedAndCaches(t *testing.T) {
	var httpCalls atomic.Int32
	var gotParams atomic.Value // map[string]any
	s, f := quotaTestService(t, proto.Launcher{Name: "wrap-script", Source: "path"})
	f.mu.Lock()
	f.nodes[assistantwire.DeviceLaunchersHTTP] = func(_ string, params json.RawMessage) (any, error) {
		httpCalls.Add(1)
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		gotParams.Store(p)
		return map[string]any{"base_url": "", "has_key": false}, nil
	}
	f.mu.Unlock()

	path := "/api/v1/launchers/wrap-script/quota?machine=server"
	rec := request(s, http.MethodGet, path, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("first request: %d %s", rec.Code, rec.Body.String())
	}
	body := quotaRecorderBody(t, rec)
	if body["unsupported"] != true {
		t.Fatalf("first body = %s, want unsupported:true", rec.Body.String())
	}
	if n := httpCalls.Load(); n != 1 {
		t.Fatalf("node calls after first request = %d, want 1", n)
	}
	if p, _ := gotParams.Load().(map[string]any); p["name"] != "wrap-script" {
		t.Fatalf("node params = %v, want name wrap-script", p)
	}

	// Within the one-minute cache the same machine's request is answered from the entry.
	rec = request(s, http.MethodGet, path, "")
	if rec.Code != http.StatusOK || quotaRecorderBody(t, rec)["unsupported"] != true {
		t.Fatalf("cached request: %d %s", rec.Code, rec.Body.String())
	}
	if n := httpCalls.Load(); n != 1 {
		t.Fatalf("node calls after cached request = %d, want still 1", n)
	}

	// refresh=1 bypasses the cache and asks the node again.
	rec = request(s, http.MethodGet, "/api/v1/launchers/wrap-script/quota?machine=server&refresh=1", "")
	if rec.Code != http.StatusOK || quotaRecorderBody(t, rec)["unsupported"] != true {
		t.Fatalf("refresh request: %d %s", rec.Code, rec.Body.String())
	}
	if n := httpCalls.Load(); n != 2 {
		t.Fatalf("node calls after refresh = %d, want 2", n)
	}

	// A request without a machine matches the cached entry (empty machine is the wildcard the Settings card uses).
	rec = request(s, http.MethodGet, "/api/v1/launchers/wrap-script/quota", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("no-machine request: %d %s", rec.Code, rec.Body.String())
	}
}

// TestLauncherQuotaManagedEmptyGatewayUnsupported keeps the Persona-managed empty-BaseURL path on the structured
// unsupported answer (it already returned CodeNoGateway from models_hub.go).
func TestLauncherQuotaManagedEmptyGatewayUnsupported(t *testing.T) {
	s, _ := quotaTestService(t)
	putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "managed-official"}})

	rec := request(s, http.MethodGet, "/api/v1/launchers/managed-official/quota", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	body := quotaRecorderBody(t, rec)
	if body["unsupported"] != true {
		t.Fatalf("body = %s, want unsupported:true", rec.Body.String())
	}
}

// TestLauncherQuotaUnknownNameStillNoLauncher preserves the documented contract for a name no machine advertises:
// launcherQuota returns the plain errNoLauncher and the handler maps it to 502 (the hub relay passes it through).
// The gatewayless degradation must not swallow genuinely unknown names.
func TestLauncherQuotaUnknownNameStillNoLauncher(t *testing.T) {
	s, _ := quotaTestService(t, proto.Launcher{Name: "orca-claude", Source: "orca"})
	ctx := context.Background()
	if _, err := s.LauncherQuota(ctx, "ghost-launcher", "server", false); !errors.Is(err, ErrNoLauncher) {
		t.Fatalf("launcherQuota err = %v, want errNoLauncher", err)
	}
	rec := request(s, http.MethodGet, "/api/v1/launchers/ghost-launcher/quota?machine=server", "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("HTTP %d %s, want 502", rec.Code, rec.Body.String())
	}
	body := quotaRecorderBody(t, rec)
	if body["code"] != "internal" || body["error"] != "no such launcher" {
		t.Fatalf("502 body = %s, want code internal error no such launcher", rec.Body.String())
	}
}

// GET /api/v1/launchers/quotas (#29464): every launcher with a gateway read as its own quota route reads it, the ones
// sharing a gateway and a key name as one entry naming them all, sorted by gateway and key; a launcher no extension
// knows is left out, one whose gateway said no is an entry with why, after the gateways.
func TestLauncherQuotasListsEveryGatewayOnce(t *testing.T) {
	s, f := quotaTestService(t,
		proto.Launcher{Name: "gw-team", Source: "zshrc", BaseURL: "https://gw.example.com"},
		proto.Launcher{Name: "gw-team-codex", Source: "zshrc", BaseURL: "https://gw.example.com"},
		proto.Launcher{Name: "gw-solo", Source: "zshrc", BaseURL: "https://gw.example.com"},
		proto.Launcher{Name: "other", Source: "zshrc", BaseURL: "https://other.example.com"},
		proto.Launcher{Name: "refused", Source: "zshrc", BaseURL: "https://refused.example.com"},
		proto.Launcher{Name: "official", Source: "zshrc"},
	)
	f.mu.Lock()
	f.nodes[assistantwire.DeviceLaunchersHTTP] = func(string, json.RawMessage) (any, error) {
		return map[string]any{"base_url": "https://gw.example.com", "machine": "server", "has_key": true}, nil
	}
	used := 0.4
	team := quota.Report{Gateway: "pool", GatewayName: "Pool", KeyName: "team", Budget: []quota.Window{{Label: "day", UsedRatio: &used}}}
	f.quotas = map[string]any{
		"gw-team":       team,
		"gw-team-codex": team,
		"gw-solo":       quota.Report{Gateway: "pool", GatewayName: "Pool", KeyName: "solo"},
		"refused":       errors.New("the gateway refused the key"),
		// "other": no extension knows it (unsupported); "official": no gateway, not read at all
	}
	f.mu.Unlock()

	rec := request(s, http.MethodGet, "/api/v1/launchers/quotas", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Gateways []struct {
			Launchers []struct {
				Name string `json:"name"`
			} `json:"launchers"`
			Quota *quota.Report `json:"quota"`
			Error string        `json:"error"`
		} `json:"gateways"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	type row struct{ key, launchers, err string }
	var got []row
	for _, g := range body.Gateways {
		var names []string
		for _, l := range g.Launchers {
			names = append(names, l.Name)
		}
		r := row{launchers: strings.Join(names, ",")}
		if g.Quota != nil {
			r.key = g.Quota.GatewayName + "/" + g.Quota.KeyName
		}
		r.err = g.Error
		got = append(got, r)
	}
	want := []row{
		{key: "Pool/solo", launchers: "gw-solo"},
		{key: "Pool/team", launchers: "gw-team,gw-team-codex"},
		{launchers: "refused", err: "the gateway refused the key"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("gateways = %+v, want %+v", got, want)
	}

	// none to read: an empty list, not null
	s2, _ := quotaTestService(t, proto.Launcher{Name: "official", Source: "zshrc"})
	rec = request(s2, http.MethodGet, "/api/v1/launchers/quotas", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"gateways":[]}` {
		t.Fatalf("no gateway: %d %s", rec.Code, rec.Body.String())
	}
}

// TestLauncherQuotaReadOutlivesItsRequest pins #35400: a gateway slower than the person waiting is still read once,
// and the answer is remembered for the next request instead of being dropped (or remembered as the cancellation).
func TestLauncherQuotaReadOutlivesItsRequest(t *testing.T) {
	s, f := quotaTestService(t, proto.Launcher{Name: "gw-slow", Source: "zshrc", BaseURL: "https://gw.example.com"})
	var httpCalls atomic.Int32
	asked, release := make(chan struct{}, 1), make(chan struct{})
	f.mu.Lock()
	f.nodes[assistantwire.DeviceLaunchersHTTP] = func(string, json.RawMessage) (any, error) {
		httpCalls.Add(1)
		asked <- struct{}{}
		<-release // the gateway takes longer than the request waits
		return map[string]any{"base_url": "https://gw.example.com", "machine": "server", "has_key": true}, nil
	}
	f.quotas = map[string]any{"gw-slow": quota.Report{Gateway: "pool", GatewayName: "Pool", KeyName: "slow"}}
	f.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := s.LauncherQuota(ctx, "gw-slow", "server", false)
		done <- err
	}()
	<-asked
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the request that gave up got %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the request that gave up still waited for the gateway")
	}
	close(release)

	e, err := s.LauncherQuota(context.Background(), "gw-slow", "server", false)
	if err != nil || e.Cause != nil || e.report.KeyName != "slow" {
		t.Fatalf("next request = %+v, %v; want the report the first read found", e, err)
	}
	if n := httpCalls.Load(); n != 1 {
		t.Fatalf("gateway reads = %d, want 1 (the second request joins or reuses the first read)", n)
	}
}

// TestLauncherQuotaAnswersStaleWhileReading pins #35400: an answer past its minute is given at once while a read
// refreshes it; one older than quotaStale, or refresh=1, waits for a read.
func TestLauncherQuotaAnswersStaleWhileReading(t *testing.T) {
	s, f := quotaTestService(t, proto.Launcher{Name: "gw-stale", Source: "zshrc", BaseURL: "https://gw.example.com"})
	var httpCalls atomic.Int32
	release := make(chan struct{})
	f.mu.Lock()
	f.nodes[assistantwire.DeviceLaunchersHTTP] = func(string, json.RawMessage) (any, error) {
		httpCalls.Add(1)
		<-release
		return map[string]any{"base_url": "https://gw.example.com", "machine": "server", "has_key": true}, nil
	}
	f.quotas = map[string]any{"gw-stale": quota.Report{Gateway: "pool", GatewayName: "Pool", KeyName: "new"}}
	f.mu.Unlock()

	old := quotaEntry{report: quota.Report{Gateway: "pool", GatewayName: "Pool", KeyName: "old"}, machine: "server",
		at: time.Now().Add(-2 * quotaFresh)}
	s.models.quotas.PutAt("gw-stale", old, old.at)
	type answer struct {
		e   quotaEntry
		err error
	}
	first := make(chan answer, 1)
	go func() {
		e, err := s.LauncherQuota(context.Background(), "gw-stale", "server", false)
		first <- answer{e, err}
	}()
	select {
	case a := <-first:
		if a.err != nil || a.e.report.KeyName != "old" {
			t.Fatalf("stale answer = %+v, %v; want the remembered one at once", a.e, a.err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("a stale answer waited for the gateway instead of being given at once")
	}
	close(release)
	tick, deadline := time.NewTicker(10*time.Millisecond), time.After(5*time.Second)
	defer tick.Stop()
	for {
		if got, age, ok := s.models.quotas.Recall("gw-stale"); ok && age < quotaFresh && got.report.KeyName == "new" {
			break
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("the background read did not replace the stale answer")
		}
	}
	if n := httpCalls.Load(); n != 1 {
		t.Fatalf("gateway reads = %d, want 1", n)
	}

	s.models.quotas.PutAt("gw-stale", old, time.Now().Add(-quotaStale))
	if e, err := s.LauncherQuota(context.Background(), "gw-stale", "server", false); err != nil || e.report.KeyName != "new" {
		t.Fatalf("too old an answer = %+v, %v; want a fresh read", e, err)
	}
	if e, err := s.LauncherQuota(context.Background(), "gw-stale", "server", true); err != nil || e.report.KeyName != "new" || httpCalls.Load() != 3 {
		t.Fatalf("refresh = %+v, %v after %d reads; want a third read", e, err, httpCalls.Load())
	}
}

type quotaSpyHost struct {
	Host
	onQuota func(ctx context.Context, params map[string]any) (any, error)
}

func (h *quotaSpyHost) AppCall(ctx context.Context, app, method string, params any, out any) error {
	if app == assistantwire.AppPlugins && method == assistantwire.PluginsQuota && h.onQuota != nil {
		p, _ := params.(map[string]any)
		ans, err := h.onQuota(ctx, p)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(map[string]any{"report": ans})
		if err != nil || out == nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	return h.Host.AppCall(ctx, app, method, params, out)
}

func installQuotaSpy(s *Component, fn func(ctx context.Context, params map[string]any) (any, error)) {
	s.host = &quotaSpyHost{Host: s.host, onQuota: fn}
}

func quotaRequest(f *serviceHost, method, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return w
}

func mustSealQuotaKey(t *testing.T, s *Component, plain string) string {
	t.Helper()
	sealed, err := s.SealKey(plain)
	if err != nil {
		t.Fatalf("SealKey: %v", err)
	}
	return sealed
}

func putQuotaChannels(t *testing.T, s *Component, channels ...StoredChannel) {
	t.Helper()
	if err := s.PutSetting(context.Background(), ExecChannelsKey, channels); err != nil {
		t.Fatalf("put %s: %v", ExecChannelsKey, err)
	}
}

func suppressManagedCatalogProbes(t *testing.T) {
	t.Helper()
	interceptProbe(t, func(r *http.Request) (*http.Response, error) {
		return probeResponse(r, http.StatusNotFound, ""), nil
	})
}

func fakeModelChannel(keySealed string) StoredChannel {
	return StoredChannel{
		Name:        "fake-model",
		DisplayName: "FakeModel",
		BaseURL:     "https://model-relay.example.com/",
		KeySealed:   keySealed,
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages, BaseURL: "https://model-relay.example.com/", API: true},
			{Protocol: proto.ProtocolOpenAIResponses, BaseURL: "https://model-relay.example.com/v1"},
		},
	}
}

// TestLauncherQuotasFoldsChannelAliasesSameRootWithoutKeyName verifies that an execution channel expanded into
// multiple aliases pointing at the same normalized gateway root (e.g. "/" and "/v1") triggers only one quota extension
// query even when the extension leaves KeyName empty, returning one card listing the channel once.
func TestLauncherQuotasFoldsChannelAliasesSameRootWithoutKeyName(t *testing.T) {
	suppressManagedCatalogProbes(t)
	s, f := quotaTestService(t)
	const secret = "sk-fake-model-shared-secret"
	putQuotaChannels(t, s, fakeModelChannel(mustSealQuotaKey(t, s, secret)))

	if stored := s.StoredLaunchers(context.Background()); len(stored) < 4 {
		t.Fatalf("expected channel to expand into at least 4 aliases, got %d", len(stored))
	}

	var calls atomic.Int32
	installQuotaSpy(s, func(_ context.Context, _ map[string]any) (any, error) {
		calls.Add(1)
		return quota.Report{Gateway: "relay", GatewayName: "Model Relay"}, nil // empty KeyName
	})

	rec := quotaRequest(f, http.MethodGet, "/api/v1/launchers/quotas")
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("plugins.quota calls = %d, want 1", n)
	}

	rawBody := rec.Body.String()
	keySum := sha256.Sum256([]byte(secret))
	if strings.Contains(rawBody, secret) || strings.Contains(rawBody, hex.EncodeToString(keySum[:])) {
		t.Fatalf("response must not leak key or key hash: %s", rawBody)
	}

	var body struct {
		Gateways []gatewayQuota `json:"gateways"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Gateways) != 1 {
		t.Fatalf("gateways = %d, want 1: %s", len(body.Gateways), rawBody)
	}
	wantLaunchers := []gatewayQuotaLauncher{{Name: "fake-model", DisplayName: "FakeModel"}}
	if !slices.Equal(body.Gateways[0].Launchers, wantLaunchers) {
		t.Fatalf("launchers = %+v, want %+v", body.Gateways[0].Launchers, wantLaunchers)
	}
}

// TestLauncherQuotasGroupsManagedByRootAndKeySeparatesDifferentKeys verifies that a standalone managed launcher and an
// execution channel sharing the same normalized gateway root and API key collapse into one upstream query and one card,
// while another launcher on the same gateway root with a different key (or a conflicting per-machine key / unreadable
// key) remains separate.
func TestLauncherQuotasGroupsManagedByRootAndKeySeparatesDifferentKeys(t *testing.T) {
	suppressManagedCatalogProbes(t)
	s, f := quotaTestService(t)
	const sharedKey = "sk-shared-gateway-key"
	const otherKey = "sk-other-gateway-key"
	const machineOverrideKey = "sk-machine-override-key"

	putLaunchers(t, s,
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{Name: "solo-same", BaseURL: "HTTPS://Model-Relay.Example.com/v1"},
			DisplayName:     "Solo Same",
			KeySealed:       mustSealQuotaKey(t, s, sharedKey),
		},
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{Name: "solo-diff", BaseURL: "https://model-relay.example.com/v1"},
			DisplayName:     "Solo Diff",
			KeySealed:       mustSealQuotaKey(t, s, otherKey),
		},
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{Name: "solo-override", BaseURL: "https://model-relay.example.com/v1"},
			DisplayName:     "Solo Override",
			KeySealed:       mustSealQuotaKey(t, s, sharedKey),
		},
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{Name: "solo-corrupt", BaseURL: "https://model-relay.example.com/v1"},
			DisplayName:     "Solo Corrupt",
			KeySealed:       "not-valid-sealed-ciphertext",
		},
	)
	putQuotaChannels(t, s, fakeModelChannel(mustSealQuotaKey(t, s, sharedKey)))
	if err := s.PutSetting(context.Background(), LaunchersMachineKeysKey, []MachineKey{
		{Launcher: "solo-override", Machine: "m1", KeySealed: mustSealQuotaKey(t, s, machineOverrideKey)},
	}); err != nil {
		t.Fatalf("put machine keys: %v", err)
	}

	var calls atomic.Int32
	var mu sync.Mutex
	queried := []string{}
	installQuotaSpy(s, func(_ context.Context, p map[string]any) (any, error) {
		calls.Add(1)
		name, _ := p["name"].(string)
		mu.Lock()
		queried = append(queried, name)
		mu.Unlock()
		if name == "solo-corrupt" {
			return nil, errors.New("corrupt key decrypt failed")
		}
		return quota.Report{Gateway: "relay", GatewayName: "Model Relay"}, nil // empty KeyName
	})

	rec := quotaRequest(f, http.MethodGet, "/api/v1/launchers/quotas")
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	// Expected 4 queries: (solo-same + fake-model merged), solo-diff, solo-override (machine key conflict), solo-corrupt.
	if n := calls.Load(); n != 4 {
		t.Fatalf("plugins.quota calls = %d (%v), want 4", n, queried)
	}

	var body struct {
		Gateways []gatewayQuota `json:"gateways"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Gateways) != 4 {
		t.Fatalf("gateways = %d, want 4: %s", len(body.Gateways), rec.Body.String())
	}
	mergedFound := false
	diffFound := false
	overrideFound := false
	corruptFound := false
	for _, g := range body.Gateways {
		var names []string
		for _, l := range g.Launchers {
			names = append(names, l.Name)
		}
		switch strings.Join(names, ",") {
		case "solo-same,fake-model":
			mergedFound = g.Quota != nil
		case "solo-diff":
			diffFound = g.Quota != nil
		case "solo-override":
			overrideFound = g.Quota != nil
		case "solo-corrupt":
			corruptFound = g.Quota == nil && g.Error != ""
		}
	}
	if !mergedFound || !diffFound || !overrideFound || !corruptFound {
		t.Fatalf("unexpected cards: merged=%v diff=%v override=%v corrupt=%v; gateways=%+v",
			mergedFound, diffFound, overrideFound, corruptFound, body.Gateways)
	}
}

// TestLauncherQuotasKeepsChannelDistinctRootsSeparate verifies that endpoints of the same execution channel pointing
// to different normalized gateway roots are queried separately and kept as separate cards.
func TestLauncherQuotasKeepsChannelDistinctRootsSeparate(t *testing.T) {
	suppressManagedCatalogProbes(t)
	s, f := quotaTestService(t)
	putQuotaChannels(t, s, StoredChannel{
		Name:        "split-ch",
		DisplayName: "Split Channel",
		BaseURL:     "https://gw-a.example.com/",
		KeySealed:   mustSealQuotaKey(t, s, "sk-split-key"),
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages, BaseURL: "https://gw-a.example.com/", API: true},
			{Protocol: proto.ProtocolOpenAIResponses, BaseURL: "https://gw-b.example.com/v1"},
		},
	})

	var calls atomic.Int32
	var mu sync.Mutex
	rootsSeen := []string{}
	installQuotaSpy(s, func(_ context.Context, p map[string]any) (any, error) {
		calls.Add(1)
		base, _ := p["base_url"].(string)
		root, _ := normalizedQuotaRoot(base)
		mu.Lock()
		rootsSeen = append(rootsSeen, root)
		mu.Unlock()
		return quota.Report{Gateway: root, GatewayName: root}, nil
	})

	rec := quotaRequest(f, http.MethodGet, "/api/v1/launchers/quotas")
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("plugins.quota calls = %d (%v), want 2", n, rootsSeen)
	}
	slices.Sort(rootsSeen)
	wantRoots := []string{"https://gw-a.example.com", "https://gw-b.example.com"}
	if !slices.Equal(rootsSeen, wantRoots) {
		t.Fatalf("roots = %v, want %v", rootsSeen, wantRoots)
	}

	var body struct {
		Gateways []gatewayQuota `json:"gateways"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Gateways) != 2 {
		t.Fatalf("gateways = %d, want 2: %s", len(body.Gateways), rec.Body.String())
	}
}

// TestLauncherQuotaChannelAliasesShareFlightCacheAndRefresh verifies that concurrent and sequential LauncherQuota calls
// across aliases of the same execution channel (with "/" and "/v1" endpoints, including remote machine filters) share a
// single upstream read and one-minute cache, refresh=1 forces a fresh read visible to sibling aliases, and an alias
// with an independent per-machine key override stays isolated.
func TestLauncherQuotaChannelAliasesShareFlightCacheAndRefresh(t *testing.T) {
	suppressManagedCatalogProbes(t)
	s, f := quotaTestService(t)
	putQuotaChannels(t, s, fakeModelChannel(mustSealQuotaKey(t, s, "sk-channel-main")))

	var calls atomic.Int32
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var releaseOnce sync.Once
	installQuotaSpy(s, func(_ context.Context, p map[string]any) (any, error) {
		n := calls.Add(1)
		if n == 1 {
			started <- struct{}{}
			<-release
		}
		name, _ := p["name"].(string)
		return quota.Report{Gateway: "relay", GatewayName: "Model Relay", KeyName: name, Note: "v" + string(rune('0'+n))}, nil
	})

	aliases := []string{"fake-model-api-messages", "fake-model-claude", "fake-model-codex", "fake-model-omp"}
	type result struct {
		e   quotaEntry
		err error
	}
	results := make([]result, len(aliases))
	var wg sync.WaitGroup
	for i, alias := range aliases {
		wg.Add(1)
		go func(idx int, name string) {
			defer wg.Done()
			e, err := s.LauncherQuota(context.Background(), name, "mac-1", false)
			results[idx] = result{e: e, err: err}
		}(i, alias)
	}

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		releaseOnce.Do(func() { close(release) })
		t.Fatal("timed out waiting for first upstream quota call")
	}
	// Give sibling goroutines a brief moment to enter singleflight before releasing the first read.
	time.Sleep(20 * time.Millisecond)
	releaseOnce.Do(func() { close(release) })
	wg.Wait()

	for i, r := range results {
		if r.err != nil || r.e.Cause != nil || r.e.report.Note != "v1" {
			t.Fatalf("concurrent alias %s = %+v, %v; want note v1", aliases[i], r.e, r.err)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("upstream calls after 4 concurrent aliases = %d, want 1", n)
	}

	// Sequential reads across sibling aliases and another machine hit the shared 1-minute cache.
	for _, tc := range []struct{ alias, machine string }{
		{"fake-model-codex", "mac-1"},
		{"fake-model-claude", "mac-2"},
		{"fake-model-omp", ""},
	} {
		e, err := s.LauncherQuota(context.Background(), tc.alias, tc.machine, false)
		if err != nil || e.Cause != nil || e.report.Note != "v1" {
			t.Fatalf("cached %s@%s = %+v, %v; want note v1", tc.alias, tc.machine, e, err)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("upstream calls after cached sibling reads = %d, want 1", n)
	}

	// refresh=1 on one alias refreshes the shared channel entry for sibling aliases too.
	rec := quotaRequest(f, http.MethodGet, "/api/v1/launchers/fake-model-codex/quota?machine=mac-1&refresh=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("upstream calls after refresh=1 = %d, want 2", n)
	}
	e, err := s.LauncherQuota(context.Background(), "fake-model-claude", "mac-2", false)
	if err != nil || e.Cause != nil || e.report.Note != "v2" {
		t.Fatalf("post-refresh sibling read = %+v, %v; want note v2", e, err)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("upstream calls after post-refresh sibling read = %d, want 2", n)
	}

	// An alias with an independent per-machine key override on mac-override does not reuse the shared channel cache.
	if err := s.PutSetting(context.Background(), LaunchersMachineKeysKey, []MachineKey{
		{Launcher: "fake-model-codex", Machine: "mac-override", KeySealed: mustSealQuotaKey(t, s, "sk-override-only")},
	}); err != nil {
		t.Fatalf("put machine key: %v", err)
	}
	e, err = s.LauncherQuota(context.Background(), "fake-model-codex", "mac-override", false)
	if err != nil || e.Cause != nil || e.report.Note != "v3" {
		t.Fatalf("override machine read = %+v, %v; want separate read v3", e, err)
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("upstream calls after machine-override read = %d, want 3", n)
	}
	// Other machines without override still see the untouched shared channel cache ("v2").
	e, err = s.LauncherQuota(context.Background(), "fake-model-codex", "mac-1", false)
	if err != nil || e.Cause != nil || e.report.Note != "v2" {
		t.Fatalf("non-override machine read = %+v, %v; want cached v2", e, err)
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("upstream calls after non-override machine read = %d, want 3", n)
	}
}
