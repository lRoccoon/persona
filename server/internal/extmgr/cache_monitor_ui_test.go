package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

type cacheMonitorTestStore struct {
	*extensionStore
	trackErr error
}

func (s *cacheMonitorTestStore) Tracks(context.Context) ([]db.Track, error) { return nil, s.trackErr }

func TestCacheMonitorDormantWhenUnavailable(t *testing.T) {
	id := builtinext.CacheMonitorID
	store := newExtensionStore()
	row := extension.Record{ID: id, Source: extension.SourceBuiltin, Version: "1.0.0", Enabled: true}
	store.rows[id] = row
	for _, off := range []bool{false, true} {
		h := newTestManager(t)
		h.store = store
		if off {
			h.opts.Modules = moduleswitch.Off(id)
		} else {
			if _, inBuild := builtinext.CacheMonitorExtension(moduleswitch.Set{}); inBuild {
				continue
			}
			h.opts.Modules = moduleswitch.Off()
		}
		startTestExtensions(t, h)
		if h.extensions.reg.Snapshot(id) != nil || h.extensions.get(id) != nil {
			t.Fatal("unavailable built-in was loaded or started")
		}
		keys := h.extensions.reg.DormantKeys()
		if len(keys) != 1 || keys[0] != id || store.rows[id].Enabled != row.Enabled {
			t.Fatalf("saved row was not held dormant: %v", keys)
		}
	}
}

func TestCacheMonitorProtocolOnWebAndIOS(t *testing.T) {
	id := builtinext.CacheMonitorID
	m, inBuild := builtinext.CacheMonitorExtension(moduleswitch.Set{})
	if !inBuild {
		t.Skip("cache monitor not linked in this build")
	}
	pageID, overviewID := m.UIContributions()
	home := t.TempDir()
	for name, value := range map[string]string{
		"HOME": home, "USERPROFILE": home, "PERSONA_HOME": filepath.Join(home, ".persona"),
		"PERSONA_NODE_SESSION_DIR": "", "CLAUDE_CONFIG_DIR": "", "XDG_DATA_HOME": "",
		"PI_CODING_AGENT_DIR": "", "ANTIGRAVITY_CLI_CONFIG_DIR": "", "PERSONA_OPENCODE_DB": "",
	} {
		t.Setenv(name, value)
	}
	cwd := filepath.Join(home, "project")
	path := filepath.Join(home, ".pi", "agent", "sessions", "project", "time_session.jsonl")
	for _, dir := range []string{cwd, filepath.Dir(path)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := json.Marshal(map[string]string{"type": "session", "cwd": cwd})
	next := `{"type":"message","id":"step","timestamp":"` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) +
		`","message":{"role":"assistant","model":"gpt-5.4","usage":{"input":10,"cacheRead":90}}}`
	if err := os.WriteFile(path, []byte(string(first)+"\n"+next+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := newTestManager(t)
	store := &cacheMonitorTestStore{extensionStore: newExtensionStore()}
	h.opts.Modules = moduleswitch.Off()
	h.store = store
	startTestExtensions(t, h)
	hp := h.extensions.get(id)
	if hp == nil || hp.builtinUI == nil || hp.proc != nil {
		t.Fatal("cache monitor must serve declarative UI from its built-in runtime")
	}
	mux := http.NewServeMux()
	h.extensionUIRoutes(mux)
	request := func(method, path, body, lang string, p principal) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Accept-Language", lang)
		req = req.WithContext(withPrincipal(req.Context(), p))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	owner := principal{Role: roleFull}
	route := "/api/v1/extensions/" + id + "/-/ui/"
	for _, platform := range []string{"web", "ios"} {
		list := request("GET", "/api/v1/extensions/-/ui?platform="+platform, "", "ja", owner)
		var discovery struct{ UI []UIPlace }
		if err := json.Unmarshal(list.Body.Bytes(), &discovery); err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, place := range discovery.UI {
			if place.Extension != id {
				continue
			}
			seen[place.ID] = true
			if place.Title == "Cache monitor" || place.ID == overviewID && place.Opens != pageID {
				t.Fatalf("%s contribution: %+v", platform, place)
			}
		}
		if !seen[pageID] || !seen[overviewID] {
			t.Fatalf("%s discoveries: %+v", platform, seen)
		}
		for _, page := range []string{pageID, overviewID} {
			drawn := request("POST", route+page, `{"context":{"ui_version":14,"platform":"`+platform+`"}}`, "en", owner)
			if drawn.Code != http.StatusOK || !strings.Contains(drawn.Body.String(), "90.0%") {
				t.Fatalf("%s %s: %d %s", platform, page, drawn.Code, drawn.Body.String())
			}
		}
	}
	action := request("POST", route+pageID, `{"action":"window","values":{"window":"1h"},"context":{"ui_version":14}}`, "en", owner)
	detail := request("POST", route+pageID, `{"state":"1h:detail","context":{"ui_version":14}}`, "en", owner)
	if action.Code != http.StatusOK || detail.Code != http.StatusOK ||
		!strings.Contains(action.Body.String(), `"state":"1h"`) || !strings.Contains(detail.Body.String(), `"state":"1h:detail"`) {
		t.Fatalf("window action %d %s, detail %d %s", action.Code, action.Body.String(), detail.Code, detail.Body.String())
	}
	old := request("POST", route+pageID, `{"context":{"ui_version":2}}`, "en", owner)
	if old.Code != http.StatusOK || strings.Contains(old.Body.String(), `"push"`) {
		t.Fatalf("old client fallback: %d %s", old.Code, old.Body.String())
	}
	var stream wire.UIStreamRequest
	if err := json.Unmarshal([]byte(`{"extension":"cache-monitor","contribution":"cache","context":{"stream":{"protocol":1}}}`), &stream); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pageOpen(t.Context(), extwire.UIPrincipal{}, stream); err == nil {
		t.Fatal("snapshot renderer must decline a source page stream")
	}

	for _, p := range []principal{{Role: roleAnswer}, {Role: roleFull, Extension: "other-extension"}} {
		if result := request("POST", route+pageID, "{}", "en", p); result.Code < 400 {
			t.Fatal("non-owner caller received local usage")
		}
	}
	store.trackErr = errors.New("private registry error")
	closed := request("POST", route+pageID, "{}", "en", owner)
	if closed.Code != http.StatusOK || !strings.Contains(closed.Body.String(), "Local cache usage is unavailable.") ||
		strings.Contains(closed.Body.String(), "private registry error") || strings.Contains(closed.Body.String(), "90.0%") {
		t.Fatalf("scope failure reused cached data: %d %s", closed.Code, closed.Body.String())
	}
	if err := h.extensions.reg.SetEnabled(t.Context(), id, false, "test"); err != nil {
		t.Fatal(err)
	}
	if stopped := request("POST", route+pageID, "{}", "en", owner); stopped.Code != http.StatusNotFound {
		t.Fatalf("disabled extension still served: %d", stopped.Code)
	}
}
