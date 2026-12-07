package settings_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestMCPDiscoverySettingsInvalidation(t *testing.T) {
	hub := newBatchTestHub("en", false)
	store := &platformtest.MemStore{}
	s := assistant.New(assistant.Options{Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	list := func(t *testing.T) assistantwire.MCPToolsReply {
		t.Helper()
		out, handled, err := s.NodeRequest(t.Context(), "server", assistantwire.NodeMCPTools, json.RawMessage(`{"session_id":"ordinary"}`))
		if err != nil || !handled {
			t.Fatalf("discovery: handled=%v, %v", handled, err)
		}
		body, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var reply assistantwire.MCPToolsReply
		if err := json.Unmarshal(body, &reply); err != nil || reply.Revision == "" || reply.Error != "" || len(reply.Tools) == 0 {
			t.Fatalf("discovery reply: %+v, %v", reply, err)
		}
		return reply
	}
	for _, tc := range []struct {
		name    string
		patch   string
		changes bool
	}{
		{"unrelated preferences", `{"cache_keepalive_minutes":19,"visual_answers_density":"compact","todos_v2_quiet_hours":"22:00-07:00"}`, false},
		{"explicit defaults", `{"work_guide":true,"dashboards":false,"settings_v2":true,"tasks_kernel":true,"todos_v2":true}`, false},
		{"work guide", `{"work_guide":false}`, true},
		{"dashboards", `{"dashboards":true}`, true},
		{"same dashboards value", `{"dashboards":true}`, false},
		{"disable settings v2", `{"settings_v2":false}`, true},
		{"reenable settings v2", `{"settings_v2":true}`, true},
		{"disable tasks kernel", `{"tasks_kernel":false}`, true},
		{"reset tasks kernel", `{"tasks_kernel":null}`, true},
		{"todos v2", `{"todos_v2":false}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := list(t)
			r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant?manager=assistant", strings.NewReader(tc.patch)).WithContext(t.Context())
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("save settings: %d %s", w.Code, w.Body)
			}
			if after := list(t); (after.Revision != before.Revision) != tc.changes {
				t.Fatalf("discovery revision changed = %t, want %t", after.Revision != before.Revision, tc.changes)
			}
		})
	}
	// ST4 (#23568) defaults MCP tool folding on: an unset tool_folding reads as on via
	// toolfold.ToolFoldingEnabled; explicit false is the byte-identical rollback path.
	if !s.ToolFoldingOn(t.Context()) {
		t.Fatal("folding must default to on")
	}
	// Stateful sequence on the same service: with the unset default now on, saving explicit false first changes
	// the advertised catalog and advances the revision; the remaining transitions are off->on, same value, on->off.
	for _, tc := range []struct{ on, changes bool }{{false, true}, {true, true}, {true, false}, {false, true}} {
		before := list(t)
		if err := s.SaveToolFolding(t.Context(), tc.on); err != nil {
			t.Fatal(err)
		}
		if after := list(t); (after.Revision != before.Revision) != tc.changes {
			t.Fatalf("saving folding=%t changed the discovery revision = %t, want %t", tc.on, after.Revision != before.Revision, tc.changes)
		}
	}
	before := list(t)
	s.ProfileChanged(t.Context())
	if after := list(t); after.Revision != before.Revision {
		t.Fatal("a profile refresh with the same locale advanced the discovery cursor")
	}
	hub.locale = "ja"
	s.ProfileChanged(t.Context())
	if after := list(t); after.Revision == before.Revision || after.ToolLanguage != "ja" {
		t.Fatalf("locale refresh: revision changed = %t, language = %q", after.Revision != before.Revision, after.ToolLanguage)
	}
}
