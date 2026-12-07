package hub

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSelfSettingsRedactsSecretsWithoutChangingDelivery(t *testing.T) {
	// The history's redaction is the manager's (assistant TestRedacted); the push offers no quick approval.
	payload := interactionPayload(proto.Interaction{Kind: proto.IxPermission, Fields: []proto.Field{{Key: "password", Secret: true}}}, "server")
	if payload["aps"].(map[string]any)["category"] != "INTERACTION_INPUT" {
		t.Fatal("notification offers quick approval")
	}
}

func TestSelfSettingsToolOnlyForAssistant(t *testing.T) {
	h := newTestHub(t)
	connectAssistant(t, h, &settingsStore{vals: map[string][]byte{"assistant": []byte(`{"settings_v2":false}`)}})
	for _, tool := range h.mcpTools(false) {
		if tool.Name == "persona_settings" {
			t.Fatal("ordinary agent gets self settings")
		}
	}
	found := false
	for _, tool := range h.mcpTools(true) {
		found = found || tool.Name == "persona_settings"
	}
	if !found || !h.isAssistantTool(context.Background(), "persona_settings") {
		t.Fatal("assistant lacks self settings")
	}
	// The legacy list includes the assistant's own settings and the hub's (settings.list).
	res := h.asst().Tool(context.Background(), assistantwire.ToolCall{Name: "persona_settings", Arguments: json.RawMessage(`{}`)})
	out := res.Content[0].Text
	// The inbox's rules and the mail accounts are the manager's settings (extmgr), not connected here.
	if res.IsError || !strings.Contains(out, "- assistant.notes (关于我)") || strings.Contains(out, "- mail.accounts") || strings.Contains(out, "- inbox.rules ") {
		t.Fatalf("list: %q", out)
	}
}

func TestSettingsV2HubCatalog(t *testing.T) {
	h := newTestHub(t)
	h.push.store = newGradingStore()
	fakeExtOf(h).on(extwire.HubSettingsList, func(json.RawMessage) (any, error) {
		return struct {
			Settings []extwire.Setting `json:"settings"`
		}{[]extwire.Setting{{Key: "extension.example", About: "push alerts"}}}, nil
	})
	manager := connectAssistant(t, h)
	list := func(method string, filter assistantwire.SettingsFilter) assistantwire.SettingsCatalog {
		t.Helper()
		params, err := json.Marshal(filter)
		if err != nil {
			t.Fatal(err)
		}
		raw, ok, err := h.assistantAppCall(t.Context(), assistantwire.AssistantID, assistantwire.AppCall{
			AppID: assistantwire.AppSettings, Method: method, Params: params,
		})
		var out assistantwire.SettingsCatalog
		if err != nil || !ok {
			t.Fatalf("%s returned handled=%t, err=%v", method, ok, err)
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	legacy := list(assistantwire.SettingsList, assistantwire.SettingsFilter{})
	if len(legacy.Settings) != 2 || legacy.Settings[0].Category != "" || legacy.Settings[1].Key != "extension.example" {
		t.Fatalf("legacy combined catalog = %+v", legacy)
	}
	// The filtered route is the hub's own settings as they are, whatever the filter: the manager matches and trims
	// them (#23437), as the calls below show.
	for _, filter := range []assistantwire.SettingsFilter{{}, {Category: " NOTIFICATIONS ", Query: "LOW_DISTRACTION"}, {Query: "no such setting"}} {
		if own := list(assistantwire.SettingsListFiltered, filter); len(own.Settings) != 1 || own.Settings[0].Key != pushGradingSelfSettingKey {
			t.Fatalf("filtered route with %+v: %+v", filter, own)
		}
	}
	t.Log("legacy listed the hub and relayed extension; filtered route returned the hub's own settings only")
	for _, tc := range []struct{ category, query, key string }{
		{"notifications", "low_distraction", pushGradingSelfSettingKey},
		{"assistant", "assistant.notes", "assistant.notes"},
	} {
		args, err := json.Marshal(struct {
			Action string `json:"action"`
			assistantwire.SettingsFilter
		}{Action: "list", SettingsFilter: assistantwire.SettingsFilter{Category: tc.category, Query: tc.query}})
		if err != nil {
			t.Fatal(err)
		}
		res := manager.svc.Tool(t.Context(), assistantwire.ToolCall{Name: "persona_settings", Arguments: args})
		text := res.Content[0].Text
		if res.IsError || !strings.Contains(text, "- "+tc.key+" ["+tc.category+"]") || strings.Count(text, "\n- ") != 1 {
			t.Fatalf("manager call with %s: %s", args, text)
		}
	}
}
