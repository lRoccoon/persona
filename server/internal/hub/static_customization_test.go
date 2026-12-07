package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestStaticCustomizationRelayFollowsSettingsV2(t *testing.T) {
	// The hub relays to the real extension manager, which reads the profile
	// from the owning assistant through the same wiring as production.
	var manager atomic.Pointer[extmgr.Manager]
	prefs := &settingsStore{vals: map[string][]byte{}}
	h, _, srv := relayTestHubServing(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m := manager.Load(); m != nil {
			m.ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}), prefs)
	m := extmgr.New(extmgr.Options{
		Dir: t.TempDir(), Config: &extmgr.Config{}, Assistant: assistantOf(t, h).bh.Answer,
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	select {
	case <-m.Started():
	case err := <-done:
		done <- err
		t.Fatalf("extension manager stopped at startup: %v", err)
	}
	manager.Store(m)

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{
		extension.ManifestFile: `{"manifest_version":1,"id":"report","name":"Report","version":"1.0.0","contributes":{
			"web_surfaces":[{"id":"summary","name":"Summary","dir":"dist"}],
			"themes":[
				{"id":"color","name":"Color","light":{"accent":"#111111"},"dark":{"accent":"#EEEEEE"}},
				{"id":"paper","name":"Paper","light":{"accent":"#111111"},"dark":{"accent":"#EEEEEE"},"tokens":{"density":"compact"}}
			]}}`,
		"dist/index.html": "<main>Quarterly report</main>",
		"dist/view.css":   "main { color: #222; }",
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	in, err := json.Marshal(struct {
		Dir string `json:"dir"`
	}{dir})
	if err != nil {
		t.Fatal(err)
	}
	mux, token := srv.Config.Handler, h.cfg.Token
	if status, out := call(t, mux, http.MethodPost, "/api/v1/extensions/-/dev", token, string(in)); status != http.StatusOK {
		t.Fatalf("register unpacked extension: HTTP %d %v", status, out)
	}

	const payloadPath = "/api/v1/extensions/report/-/web-surfaces/summary"
	get := func(path string, want int, out any) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("GET %s: HTTP %d %s", path, w.Code, w.Body.String())
		}
		if out != nil && json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatalf("GET %s: invalid response %s", path, w.Body.String())
		}
		return w
	}
	var themes extwire.ThemeTokensResponse
	get("/api/v1/extensions/-/theme-tokens", http.StatusOK, &themes)
	if len(themes.Themes) != 1 || themes.Themes[0].ID != "paper" || themes.Themes[0].Tokens.Density != "compact" {
		t.Fatalf("token themes: %+v", themes)
	}
	var legacy struct {
		Themes []struct {
			ID string `json:"id"`
		} `json:"themes"`
	}
	get("/api/v1/extensions/-/themes", http.StatusOK, &legacy)
	if len(legacy.Themes) != 1 || legacy.Themes[0].ID != "color" {
		t.Fatalf("legacy themes: %+v", legacy)
	}
	var surfaces extwire.WebSurfacesResponse
	get("/api/v1/extensions/-/web-surfaces", http.StatusOK, &surfaces)
	if len(surfaces.WebSurfaces) != 1 || surfaces.WebSurfaces[0].ID != "summary" || surfaces.WebSurfaces[0].Version != 1 {
		t.Fatalf("surfaces: %+v", surfaces)
	}
	var payload extwire.WebSurfacePayload
	w := get(payloadPath, http.StatusOK, &payload)
	if payload.Entry != "index.html" || !strings.Contains(payload.HTML, "Quarterly report") || payload.Resources.Styles["view.css"] == "" {
		t.Fatalf("surface payload: %+v", payload)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("surface headers: %v", w.Header())
	}

	if status, out := call(t, mux, http.MethodPut, "/api/v1/assistant?manager="+assistantwire.AssistantID, token, `{"settings_v2":false}`); status != http.StatusOK || out["settings_v2"] != false {
		t.Fatalf("disable Settings v2: HTTP %d %v", status, out)
	}
	var disabledThemes extwire.ThemeTokensResponse
	var disabledSurfaces extwire.WebSurfacesResponse
	get("/api/v1/extensions/-/theme-tokens", http.StatusOK, &disabledThemes)
	// A URL parameter cannot enable an owning assistant's preference.
	get("/api/v1/extensions/-/web-surfaces?settings_v2=on", http.StatusOK, &disabledSurfaces)
	get(payloadPath, http.StatusNotFound, nil)
	if disabledThemes.Themes == nil || len(disabledThemes.Themes) != 0 || disabledSurfaces.WebSurfaces == nil || len(disabledSurfaces.WebSurfaces) != 0 {
		t.Fatalf("disabled: themes %+v, surfaces %+v", disabledThemes, disabledSurfaces)
	}
}
