package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestAssistantModulesOverBus(t *testing.T) {
	h, srv, _ := newBusHub(t)
	ctx := t.Context()
	builtin := managerDB(t, h)
	if err := builtin.PutSetting(ctx, "modules", nil); err != nil {
		t.Fatal(err)
	}
	dialAssistantWithModulesOff(t, h, srv.URL, false, builtin, assistant.ReadModuleSwitch(ctx, builtin, t.Logf))

	const manager = "labs-manager"
	dsn, drop, err := dbtest.Own(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.PutSetting(ctx, "modules", assistant.ModuleSwitch{Disabled: []string{"glasses"}}); err != nil {
		t.Fatal(err)
	}
	bus := assistant.NewBusHub(assistant.BusOptions{ID: manager, Hub: srv.URL, Token: busToken(t, h, manager, "Labs manager")})
	svc := assistant.New(assistant.Options{ID: manager, Hub: bus, Store: func() assistant.Store { return store },
		ModulesOff: assistant.ReadModuleSwitch(ctx, store, t.Logf)})
	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = bus.Serve(run, svc)
	}()
	t.Cleanup(func() { stop(); <-done })
	eventually(t, 10*time.Second, "the selected manager is online", func() bool { return h.busConnOf(manager) != nil })

	request := func(method, selector, body string, want int) assistantwire.ModuleSwitchView {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+assistantwire.ModulesPath, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		r.Header.Set(assistantwire.ManagerHeader, selector)
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s %q = %d %s (%v), want %d", method, selector, resp.StatusCode, data, err, want)
		}
		var v assistantwire.ModuleSwitchView
		if want == http.StatusOK {
			if err := json.Unmarshal(data, &v); err != nil {
				t.Fatal(err)
			}
		}
		return v
	}
	const enable = `{"module":"task-workspace","state":"enabled"}`
	request(http.MethodPut, "", enable, http.StatusBadRequest)
	if got := request(http.MethodGet, "", "", http.StatusOK); len(got.Disabled) != 0 || len(got.Enabled) != 0 {
		t.Fatalf("default manager switch = %+v", got)
	}
	compiled := slices.ContainsFunc(kernel.Builtin(), func(m modapi.Module) bool { return m.Info().ID == "task-workspace" })
	if got := request(http.MethodPut, manager, enable, http.StatusOK); got.RestartRequired != compiled ||
		slices.Contains(got.Loaded, "task-workspace") ||
		!slices.Equal(got.Disabled, []string{"glasses"}) || !slices.Equal(got.Enabled, []string{"task-workspace"}) {
		t.Fatalf("selected manager switch = %+v", got)
	}
	if got := request(http.MethodGet, manager, "", http.StatusOK); !slices.Equal(got.Enabled, []string{"task-workspace"}) {
		t.Fatalf("selected manager read = %+v", got)
	}
	if err := store.PutSetting(ctx, "assistant", map[string]bool{"tasks_kernel": false}); err != nil {
		t.Fatal(err)
	}
	if got := request(http.MethodGet, manager, "", http.StatusOK); got.RestartRequired || !slices.Equal(got.Enabled, []string{"task-workspace"}) {
		t.Fatalf("selected manager with the Task Kernel off = %+v", got)
	}
	if got := request(http.MethodGet, assistantwire.AssistantID, "", http.StatusOK); len(got.Enabled) != 0 {
		t.Fatalf("write reached the built-in manager: %+v", got)
	}
	var saved assistant.ModuleSwitch
	if found, err := store.Setting(ctx, "modules", &saved); err != nil || !found ||
		!slices.Equal(saved.Disabled, []string{"glasses"}) || !slices.Equal(saved.Enabled, []string{"task-workspace"}) {
		t.Fatalf("database switch = %+v, found %v, err %v", saved, found, err)
	}
}
