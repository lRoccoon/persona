package assistant

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestTasksKernelSettingsLifecycle(t *testing.T) {
	store := &memStore{}
	hub := newFakeHub().withMachine()
	service := newServiceOn(t, hub, store)
	service.id = "example-manager"
	check := func(s *Service, method, body string, wantKernel, wantTodosV2 bool) string {
		t.Helper()
		response, state := permissionSettingsRequest(t, s, method, "/api/v1/assistant", s.id, "full", body)
		var wire struct {
			TasksKernel json.RawMessage `json:"tasks_kernel"`
		}
		if response.Code != http.StatusOK {
			t.Fatalf("%s %s: got %d %s, want 200", method, body, response.Code, response.Body)
		}
		if err := json.Unmarshal(response.Body.Bytes(), &wire); err != nil {
			t.Fatal(err)
		}
		if string(wire.TasksKernel) != strconv.FormatBool(wantKernel) || state.TodosV2 != wantTodosV2 {
			t.Fatalf("%s %s: got tasks_kernel=%q and todos_v2=%t, want %t and %t", method, body, wire.TasksKernel, state.TodosV2, wantKernel, wantTodosV2)
		}
		if method == http.MethodPut {
			snapshot := hub.lastSnapshot()
			if snapshot.Seq == 0 || snapshot.TasksKernel != wantKernel {
				t.Fatalf("%s %s: snapshot %d has tasks_kernel=%t, want %t", method, body, snapshot.Seq, snapshot.TasksKernel, wantKernel)
			}
		}
		return state.SettingsRevision
	}

	defaultRevision := check(service, http.MethodGet, "", false, true)
	if got := check(service, http.MethodPut, `{"tasks_kernel":true}`, true, true); got != defaultRevision {
		t.Fatalf("enabling tasks_kernel changed the to-do settings revision to %q, want %q", got, defaultRevision)
	}
	if !slices.Contains(hub.events, string(assistantwire.SettingsChangedEventType)) {
		t.Fatal("enabling tasks_kernel did not broadcast a settings change")
	}

	reloaded := newServiceOn(t, hub, store)
	reloaded.id = service.id
	check(reloaded, http.MethodGet, "", true, true)
	check(reloaded, http.MethodPut, `{"tasks_kernel":null}`, true, true)
	todosOptOutRevision := check(reloaded, http.MethodPut, `{"todos_v2":false}`, true, false)
	if got := check(reloaded, http.MethodPut, `{"tasks_kernel":false}`, false, false); got != todosOptOutRevision {
		t.Fatalf("disabling tasks_kernel changed the to-do settings revision to %q, want %q", got, todosOptOutRevision)
	}
	check(reloaded, http.MethodPut, `{"todos_v2":true}`, false, true)

	var stored map[string]json.RawMessage
	if ok, err := store.Setting(t.Context(), settingsKey, &stored); err != nil || !ok || string(stored["tasks_kernel"]) != "false" {
		t.Fatalf("explicit false was not persisted: tasks_kernel=%s, found=%t, err=%v", stored["tasks_kernel"], ok, err)
	}
}

func TestTasksKernelManagerHelloNamesWireSupport(t *testing.T) {
	b := NewBusHub(BusOptions{})
	params := b.client.HelloParams().(map[string]any)
	if caps := params["capabilities"].([]string); !slices.Contains(caps, assistantwire.CapabilityTaskContracts) {
		t.Fatalf("manager.hello omitted %q from %v", assistantwire.CapabilityTaskContracts, caps)
	}
}

func TestTasksKernelSettingsValidation(t *testing.T) {
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})
	manager := s.managerIdentity()
	for _, tc := range []struct {
		name, target, role, body string
		status                   int
	}{
		{"string", manager, "full", `{"tasks_kernel":"true","todos_v2":false}`, http.StatusBadRequest},
		{"number", manager, "full", `{"tasks_kernel":1}`, http.StatusBadRequest},
		{"missing manager", "", "full", `{"tasks_kernel":true}`, http.StatusBadRequest},
		{"other manager", "another", "full", `{"tasks_kernel":true}`, http.StatusForbidden},
		{"read-only role", manager, "read", `{"tasks_kernel":true}`, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", tc.target, tc.role, tc.body)
			if response.Code != tc.status {
				t.Fatalf("PUT returned %d %s, want %d", response.Code, response.Body, tc.status)
			}
		})
	}
	if saved, ok := s.savedSettings(t.Context()); !ok || saved.TasksKernel.isSet() || saved.TodosV2 != nil {
		t.Fatal("a rejected patch changed the saved preferences")
	}
}

func TestSettingsV2ProfileLifecycle(t *testing.T) {
	ctx := t.Context()
	store := &memStore{}
	if err := store.PutSetting(ctx, settingsKey, json.RawMessage(`{"main_tasks_quiet":false,"work_guide":false,"labs_seen":["terminal"]}`)); err != nil {
		t.Fatal(err)
	}
	hub := newFakeHub().withMachine()
	s := newServiceOn(t, hub, store)
	var legacy map[string]json.RawMessage
	check := func(s *Service, method, body, want string) {
		t.Helper()
		w, _ := permissionSettingsRequest(t, s, method, "/api/v1/assistant", s.managerIdentity(), "full", body)
		var view map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &view); w.Code != http.StatusOK || err != nil {
			t.Fatalf("%s %s: %d %s", method, body, w.Code, w.Body)
		}
		if got := string(view["settings_v2"]); got != want {
			t.Fatalf("%s %s: settings_v2 = %q, want %q", method, body, got, want)
		}
		if got := string(view["tasks_kernel"]); got != "false" {
			t.Fatalf("%s %s: tasks_kernel = %q, want false", method, body, got)
		}
		if got := s.SettingsV2Enabled(ctx); got != (want == "true") {
			t.Fatalf("%s %s: effective settings_v2 = %t", method, body, got)
		}
		delete(view, "settings_v2")
		if legacy == nil {
			legacy = view
			return
		}
		if len(view) != len(legacy) {
			t.Fatalf("%s %s: legacy field count = %d, want %d", method, body, len(view), len(legacy))
		}
		for k, raw := range legacy {
			if got := string(view[k]); got != string(raw) {
				t.Errorf("%s %s: legacy field %s = %s, want %s", method, body, k, got, raw)
			}
		}
	}
	checkStored := func(want string) {
		t.Helper()
		var saved map[string]json.RawMessage
		ok, err := store.Setting(ctx, settingsKey, &saved)
		if !ok || err != nil || string(saved["settings_v2"]) != want {
			t.Fatalf("saved settings_v2 = %s, want %q (found %t, error %v)", saved["settings_v2"], want, ok, err)
		}
	}

	check(s, http.MethodGet, "", "true")
	checkStored("")
	check(s, http.MethodPut, `{"settings_v2":false}`, "false")
	checkStored("false")

	reloaded := newServiceOn(t, hub, store)
	check(reloaded, http.MethodGet, "", "false")
	check(reloaded, http.MethodPut, `{}`, "false")
	check(reloaded, http.MethodPut, `{"settings_v2":null}`, "false")
	checkStored("false")

	cursor, changed := reloaded.mcpChanges.Snapshot()
	hub.mu.Lock()
	eventsBefore := len(hub.events)
	hub.mu.Unlock()
	check(reloaded, http.MethodPut, `{"settings_v2":true}`, "true")
	select {
	case <-changed:
	default:
		t.Fatal("enabling settings_v2 did not wake tool discovery")
	}
	if next, _ := reloaded.mcpChanges.Snapshot(); next == cursor {
		t.Fatal("enabling settings_v2 kept the old discovery cursor")
	}
	checkStored("true")
	hub.mu.Lock()
	broadcast := slices.Contains(hub.events[eventsBefore:], string(assistantwire.SettingsChangedEventType))
	hub.mu.Unlock()
	if !broadcast {
		t.Fatal("enabling settings_v2 did not broadcast a settings change")
	}
	check(newServiceOn(t, hub, store), http.MethodGet, "", "true")
}

func TestSettingsV2ProfileWriteRequiresExplicitManagerAndBoolean(t *testing.T) {
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})
	for _, tc := range []struct {
		name, target, role, body string
		status                   int
	}{
		{"string", s.managerIdentity(), "full", `{"settings_v2":"true"}`, http.StatusBadRequest},
		{"number", s.managerIdentity(), "full", `{"settings_v2":1}`, http.StatusBadRequest},
		{"missing manager", "", "full", `{"settings_v2":true}`, http.StatusBadRequest},
		{"different manager", "another", "full", `{"settings_v2":true}`, http.StatusForbidden},
		{"read-only role", s.managerIdentity(), "read", `{"settings_v2":true}`, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", tc.target, tc.role, tc.body)
			if w.Code != tc.status {
				t.Fatalf("PUT: %d %s, want %d", w.Code, w.Body, tc.status)
			}
		})
	}
	if saved, ok := s.savedSettings(t.Context()); !ok || saved.SettingsV2.isSet() {
		t.Fatal("a rejected patch changed the preference")
	}
}
