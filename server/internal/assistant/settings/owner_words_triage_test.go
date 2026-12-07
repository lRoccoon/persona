package settings_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/modapi"
	_ "github.com/nwverse/persona/server/internal/modules/all"
)

type ownerWordsSettingsHub struct{ assistant.Hub }

func (ownerWordsSettingsHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Locale: "en"}, nil
}

func (ownerWordsSettingsHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (ownerWordsSettingsHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (ownerWordsSettingsHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (ownerWordsSettingsHub) Broadcast(context.Context, assistant.Broadcast) {}

func (ownerWordsSettingsHub) Tell(string, any) error { return nil }

func TestOwnerWordsTriageAssistantSettingsHTTP(t *testing.T) {
	const module = "task-workspace"
	if !slices.ContainsFunc(kernel.Builtin(), func(m modapi.Module) bool { return m.Info().ID == module }) {
		t.Skip("Task Workspace is outside this build")
	}
	store := &platformtest.MemStore{}
	opts := assistant.Options{Hub: ownerWordsSettingsHub{}, Store: func() assistant.Store { return store }, Logf: t.Logf}
	s := assistant.New(opts)
	const field = "owner_words_triage_enabled"
	check := func(method, role, body string, status int, want string) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/assistant", strings.NewReader(body))
		r.Header.Set(assistant.RoleHeader, role)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var out map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != status || string(out[field]) != want {
			t.Fatalf("%s %s as %s = %d %s (%v), want %d and %s=%q", method, body, role, w.Code, w.Body, err, status, field, want)
		}
	}
	check(http.MethodGet, "full", "", http.StatusOK, "false")
	list := func() string {
		t.Helper()
		out := s.Tool(t.Context(), assistant.ToolCall{Name: "persona_settings",
			Arguments: json.RawMessage(`{"action":"list","query":"` + modapi.OwnerWordsTriageEnabledKey + `"}`)})
		if out.IsError || len(out.Content) == 0 {
			t.Fatalf("persona_settings list = %+v", out)
		}
		return out.Content[0].Text
	}
	if catalog := list(); !strings.Contains(catalog, modapi.OwnerWordsTriageEnabledKey) ||
		!strings.Contains(catalog, "Create tasks from my messages") || !strings.Contains(catalog, "null to restore the default (off)") {
		t.Fatalf("persona_settings omitted the automatic task setting or how to reset it: %s", catalog)
	}
	check(http.MethodPatch, "full", `{"owner_words_triage_enabled":true}`, http.StatusOK, "true")
	check(http.MethodPut, "full", `{"notes":"Trip planning"}`, http.StatusOK, "true")
	check(http.MethodPatch, "full", `{"owner_words_triage_enabled":"true"}`, http.StatusBadRequest, "")
	check(http.MethodPatch, "answer", `{"owner_words_triage_enabled":false}`, http.StatusForbidden, "")
	check(http.MethodGet, "full", "", http.StatusOK, "true")
	check(http.MethodPut, "full", `{"owner_words_triage_enabled":false}`, http.StatusOK, "false")
	check(http.MethodPatch, "full", `{"owner_words_triage_enabled":true}`, http.StatusOK, "true")
	opts.ModulesOff = []string{module}
	s = assistant.New(opts)
	check(http.MethodGet, "full", "", http.StatusOK, "true")
	if strings.Contains(list(), modapi.OwnerWordsTriageEnabledKey) {
		t.Fatal("persona_settings advertised the setting with Task Workspace off")
	}
	check(http.MethodPatch, "full", `{"owner_words_triage_enabled":null}`, http.StatusBadRequest, "")
	opts.ModulesOff = nil
	s = assistant.New(opts)
	check(http.MethodGet, "full", "", http.StatusOK, "true")
	check(http.MethodPatch, "full", `{"owner_words_triage_enabled":null}`, http.StatusOK, "false")
	if raw, _ := store.Raw("assistant"); strings.Contains(string(raw), field) {
		t.Errorf("reset left an explicit value in storage: %s", raw)
	}
}
