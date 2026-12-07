package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// device.relay.* requires an exact device.relay:<channel> grant (HubScopeGranted); legacy hub_api: true,
// other scopes, and other channels are always refused before reaching the hub.
func TestExtensionDeviceRelayChannelIsolationAndNamedGrant(t *testing.T) {
	chAlpha := "alpha_ch"
	chBeta := "beta-ch"
	scopeAlpha := extension.ScopeDeviceRelayPrefix + chAlpha
	scopeBeta := extension.ScopeDeviceRelayPrefix + chBeta

	if extension.InEveryScope(scopeAlpha) || extension.InEveryScope(scopeBeta) {
		t.Fatal("device.relay:<channel> must be excluded from extension.InEveryScope")
	}

	h := newTestManager(t)
	alphaExt := kbExtensionSpec(t, h, "relay-alpha", extension.Permissions{Hub: []string{scopeAlpha}})
	kbOnly := kbExtensionSpec(t, h, "kb-only-ext", extension.Permissions{Hub: []string{extension.ScopeKBRead}})
	legacyFull := kbExtensionSpec(t, h, "legacy-full-ext", extension.Permissions{HubAPI: true})

	var mu sync.Mutex
	var gotMethods []string
	var gotExtensions []string
	th := hubOf(h)
	th.mu.Lock()
	th.app = func(method string, raw json.RawMessage) (any, error) {
		var env struct {
			Extension string `json:"extension"`
		}
		_ = json.Unmarshal(raw, &env)
		mu.Lock()
		gotMethods = append(gotMethods, method)
		gotExtensions = append(gotExtensions, env.Extension)
		mu.Unlock()
		switch method {
		case extwire.HubDeviceRelayDevices:
			return json.RawMessage(`{"devices":[]}`), nil
		case extwire.HubDeviceRelayCall:
			return json.RawMessage(`{"call_id":"dr_1","device_id":"dev_1","channel":"alpha_ch","ok":true,"result":{"ok":true}}`), nil
		case extwire.HubDeviceRelayCancel:
			return json.RawMessage(`{"cancelled":true}`), nil
		}
		return map[string]any{}, nil
	}
	th.mu.Unlock()

	alphaCalls := []struct {
		method string
		params json.RawMessage
		hub    string
	}{
		{"device.relay.devices", json.RawMessage(`{"channel":"alpha_ch"}`), extwire.HubDeviceRelayDevices},
		{"device.relay.call", json.RawMessage(`{"device_id":"dev_1","channel":"alpha_ch","payload":{"ping":1}}`), extwire.HubDeviceRelayCall},
		{"device.relay.cancel", json.RawMessage(`{"device_id":"dev_1","channel":"alpha_ch","call_id":"dr_1"}`), extwire.HubDeviceRelayCancel},
	}

	// 1. Denied for kb.read and legacy hub_api: true.
	for name, fn := range map[string]func(context.Context, string, json.RawMessage) (any, error){
		"kb.read":  kbOnly.Handle,
		"full-hub": legacyFull.Handle,
	} {
		for _, tc := range alphaCalls {
			_, err := fn(context.Background(), tc.method, tc.params)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != extension.CodePermissionDenied || !strings.Contains(string(re.Data), `"`+scopeAlpha+`"`) {
				t.Fatalf("%s %s: got %v, want permission_denied(%s)", name, tc.method, err, scopeAlpha)
			}
		}
	}

	// 2. Cross-channel isolation: alphaExt granted device.relay:alpha_ch cannot list, call, or cancel beta-ch.
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{"device.relay.devices", json.RawMessage(`{"channel":"beta-ch"}`)},
		{"device.relay.call", json.RawMessage(`{"device_id":"dev_1","channel":"beta-ch","payload":{}}`)},
		{"device.relay.cancel", json.RawMessage(`{"device_id":"dev_1","channel":"beta-ch","call_id":"dr_1"}`)},
	} {
		_, err := alphaExt.Handle(context.Background(), tc.method, tc.params)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != extension.CodePermissionDenied || !strings.Contains(string(re.Data), `"`+scopeBeta+`"`) {
			t.Fatalf("cross-channel %s: got %v, want permission_denied(%s)", tc.method, err, scopeBeta)
		}
	}

	// 3. Invalid or missing channel rejected with invalid_params before hitting Hub.
	for _, bad := range []json.RawMessage{
		nil,
		json.RawMessage(`{}`),
		json.RawMessage(`null`),
		json.RawMessage(`{"channel":""}`),
		json.RawMessage(`{"channel":"BadUpper"}`),
		json.RawMessage(`{"channel":"bad.dot"}`),
		json.RawMessage(`{"channel":"-leading"}`),
		json.RawMessage(`{"channel":" alpha_ch"}`),
		json.RawMessage(`{"channel":"` + strings.Repeat("a", 33) + `"}`),
		json.RawMessage(`not-json`),
	} {
		_, err := alphaExt.Handle(context.Background(), "device.relay.devices", bad)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "invalid_params" {
			t.Fatalf("bad channel %s: got %v, want invalid_params", string(bad), err)
		}
	}

	if len(gotMethods) != 0 {
		t.Fatalf("denied/invalid calls reached hub: %v", gotMethods)
	}

	// 4. Allowed when exact channel scope is granted; caller extension id is forwarded.
	for _, tc := range alphaCalls {
		if _, err := alphaExt.Handle(context.Background(), tc.method, tc.params); err != nil {
			t.Fatalf("granted %s: %v", tc.method, err)
		}
	}
	if len(gotMethods) != 3 || gotMethods[0] != extwire.HubDeviceRelayDevices || gotMethods[1] != extwire.HubDeviceRelayCall || gotMethods[2] != extwire.HubDeviceRelayCancel {
		t.Fatalf("hub methods = %v, want devices/call/cancel", gotMethods)
	}
	for i, extID := range gotExtensions {
		if extID != "relay-alpha" {
			t.Fatalf("forwarded extension[%d] = %q, want relay-alpha", i, extID)
		}
	}

	// 5. Concurrent calls under -race succeed cleanly without data races.
	var wg sync.WaitGroup
	for range 8 {
		for _, tc := range alphaCalls {
			wg.Add(1)
			go func(method string, params json.RawMessage) {
				defer wg.Done()
				if _, err := alphaExt.Handle(context.Background(), method, params); err != nil {
					t.Errorf("concurrent %s: %v", method, err)
				}
			}(tc.method, tc.params)
		}
	}
	wg.Wait()
}

func TestExtensionDeviceRelayOfflineHub(t *testing.T) {
	scopeAlpha := extension.ScopeDeviceRelayPrefix + "alpha_ch"
	ps := newExtensions(t.TempDir(), nil, func(string, ...any) {})
	m := &extension.Manifest{
		ManifestVersion: extension.ManifestVersion,
		ID:              "relay-offline",
		Name:            "Relay Offline",
		Version:         "1.0.0",
		Engines:         extension.Engines{ExtensionProtocol: extension.Protocol},
		Permissions:     extension.Permissions{Hub: []string{scopeAlpha}},
	}
	if err := ps.reg.AddBuiltin(m, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	_, err := ps.extensionDeviceRelayCall(context.Background(), "relay-offline", "device.relay.devices", json.RawMessage(`{"channel":"alpha_ch"}`))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeAssistantOffline {
		t.Fatalf("offline hub err = %v, want %s", err, assistantwire.CodeAssistantOffline)
	}
}

func TestUIParamsViewerDeviceIDPassthrough(t *testing.T) {
	h := newTestManager(t)
	ps := newExtensions(h.dataDirOrTemp(), nil, h.logf)
	ps.h = h
	h.extensions = ps

	uiRaw, err := json.Marshal([]extension.UIItem{{ID: "home", Title: "Home", Placement: "extension_page"}})
	if err != nil {
		t.Fatal(err)
	}
	m := &extension.Manifest{
		ManifestVersion: extension.ManifestVersion,
		ID:              "example-relay-ui",
		Name:            "Example Relay UI",
		Version:         "1.0.0",
		Engines:         extension.Engines{ExtensionProtocol: extension.Protocol},
		Contributes:     map[string]json.RawMessage{"ui": uiRaw},
	}
	if err := ps.reg.AddBuiltin(m, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	ps.mu.Lock()
	ps.byID["example-relay-ui"] = &hubExtension{id: "example-relay-ui", proc: &host.Proc{}}
	ps.mu.Unlock()

	callWith := func(ctx context.Context) extension.UIParams {
		t.Helper()
		var got extension.UIParams
		_, err := h.withUI(ctx, "example-relay-ui", "home", uiRequest{}, func(_ *extension.Extension, _ *hubExtension, _ extension.UIItem, _ extension.UISlot, params extension.UIParams) (extension.ActionResult, error) {
			got = params
			return extension.ActionResult{}, nil
		})
		if err != nil {
			t.Fatalf("withUI failed: %v", err)
		}
		return got
	}

	// Signed-in device request (as relayed from hub with X-Persona-Device: dev_<12hex>).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/example-relay-ui/-/ui/home", nil)
	req.Header.Set(extwire.HeaderDevice, "dev_0123456789ab")
	req.Header.Set(extwire.HeaderRole, roleFull)
	deviceCtx := withPrincipal(context.Background(), principalFrom(req))
	gotDevice := callWith(deviceCtx)
	if gotDevice.ViewerDeviceID != wire.ViewerDeviceID("dev_0123456789ab") {
		t.Fatalf("ViewerDeviceID = %q, want dev_0123456789ab", gotDevice.ViewerDeviceID)
	}
	rawDevice, err := json.Marshal(gotDevice)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawDevice), `"viewer_device_id":"dev_0123456789ab"`) {
		t.Fatalf("expected viewer_device_id in JSON: %s", rawDevice)
	}

	// Non-device / unidentified callers omit viewer_device_id for backward compatibility.
	for name, p := range map[string]principal{
		"master_token":    {Role: roleFull, Owner: true},
		"pairing_token":   {ID: "dev_0123456789ab", Role: roleFull, Paired: true},
		"extension_token": {ID: "dev_0123456789ab", Role: roleFull, Extension: "other"},
		"answer_only":     {ID: "dev_0123456789ab", Role: roleAnswer},
		"non_device_id":   {ID: "owner", Role: roleFull},
		"pair_prefix_id":  {ID: "pair_abcdef", Role: roleFull},
	} {
		got := callWith(withPrincipal(context.Background(), p))
		if got.ViewerDeviceID != "" {
			t.Errorf("%s: ViewerDeviceID = %q, want empty", name, got.ViewerDeviceID)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "viewer_device_id") {
			t.Errorf("%s: expected viewer_device_id to be omitted in JSON: %s", name, raw)
		}
	}

	// Native UI stream principal resolution mirrors HTTP rules.
	if got := viewerDeviceIDFromUIPrincipal(extwire.UIPrincipal{Principal: "dev_fedcba987654", Role: roleFull}); got != wire.ViewerDeviceID("dev_fedcba987654") {
		t.Fatalf("stream ViewerDeviceID = %q, want dev_fedcba987654", got)
	}
	for name, who := range map[string]extwire.UIPrincipal{
		"stream_paired":      {Principal: "dev_fedcba987654", Role: roleFull, Paired: true},
		"stream_answer_only": {Principal: "dev_fedcba987654", Role: roleAnswer},
		"stream_owner":       {Principal: "owner", Role: roleFull},
		"stream_pair_prefix": {Principal: "pair_123456", Role: roleFull},
	} {
		if got := viewerDeviceIDFromUIPrincipal(who); got != "" {
			t.Errorf("%s: ViewerDeviceID = %q, want empty", name, got)
		}
	}
}
