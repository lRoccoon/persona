package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

type testSlotModule struct {
	info     modapi.Info
	register func(modapi.Host) error
}

func (m testSlotModule) Info() modapi.Info { return m.info }
func (m testSlotModule) Register(h modapi.Host) error {
	if m.register == nil {
		return nil
	}
	return m.register(h)
}

func moduleTestInfo(id string) modapi.Info {
	return modapi.Info{ID: id, API: modapi.API, Origin: modapi.OriginBuiltin}
}

func TestModuleFeatureFlagsIncludeProtocolMarker(t *testing.T) {
	m := testSlotModule{info: moduleTestInfo("feature-test")}
	m.info.Feature = "module.feature-test"
	newService := func(mods []modapi.Module, off ...string) *Service {
		f := newFakeHub().withMachine()
		return New(Options{Hub: f, Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: mods, ModulesOff: off})
	}
	for _, tc := range []struct {
		name    string
		mods    []modapi.Module
		off     []string
		feature bool
	}{
		{"loaded", []modapi.Module{m}, nil, true},
		{"off", []modapi.Module{m}, []string{"feature-test"}, false},
		{"core only", []modapi.Module{}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := newService(tc.mods, tc.off...).moduleFeatures()
			if !slices.Contains(got, "modules") {
				t.Errorf("module protocol marker is missing: %v", got)
			}
			if slices.Contains(got, "module.feature-test") != tc.feature {
				t.Errorf("module feature presence is wrong: %v", got)
			}
		})
	}
}

func TestModuleFeaturesInManagerHello(t *testing.T) {
	m := testSlotModule{info: moduleTestInfo("feature-test")}
	m.info.Feature = "module.feature-test"
	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: []modapi.Module{m}})
	base := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "t"})
	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "t", Features: s.moduleFeatures})
	baseParams, _ := base.client.HelloParams().(map[string]any)
	params, _ := b.client.HelloParams().(map[string]any)
	features, _ := params["features"].([]string)
	if !slices.Contains(features, "modules") || !slices.Contains(features, "module.feature-test") {
		t.Fatalf("manager hello features = %v", features)
	}
	before, _ := baseParams["capabilities"].([]string)
	after, _ := params["capabilities"].([]string)
	if !slices.Equal(after, before) {
		t.Fatalf("module features changed manager capabilities: before %v, after %v", before, after)
	}
}

func TestModuleRouteFollowsModulePresence(t *testing.T) {
	const pattern = "GET /api/v1/module-slot-test"
	m := testSlotModule{info: moduleTestInfo("route-test"), register: func(h modapi.Host) error {
		return h.AddHubRoute(pattern, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("module route"))
		})
	}}
	m.info.HubRoutes = []string{pattern}
	f := newFakeHub().withMachine()
	newService := func(off ...string) *Service {
		return New(Options{Hub: f, Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: []modapi.Module{m}, ModulesOff: off})
	}
	w := httptest.NewRecorder()
	newService().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/module-slot-test", nil))
	if w.Code != http.StatusOK || w.Body.String() != "module route" {
		t.Fatalf("loaded module route = %d %q, want 200 %q", w.Code, w.Body.String(), "module route")
	}
	w = httptest.NewRecorder()
	newService("route-test").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/module-slot-test", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("disabled module route = %d %q, want 404", w.Code, w.Body.String())
	}
}

func TestModuleToolFollowsModulePresence(t *testing.T) {
	const name = "module_echo"
	m := testSlotModule{info: moduleTestInfo("tool-test"), register: func(h modapi.Host) error {
		return h.AddMCPTool(modapi.MCPTool{Name: name, Description: "Echo the input", InputSchema: modapi.ToolSchema(`{"type":"object"}`),
			Run: func(_ context.Context, call modapi.ToolCall) (modapi.ToolResult, error) {
				return modapi.ToolText("echo:" + string(call.Args)), nil
			}})
	}}
	m.info.MCPTools = []string{name}
	f := newFakeHub().withMachine()
	newService := func(off ...string) *Service {
		return New(Options{Hub: f, Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: []modapi.Module{m}, ModulesOff: off})
	}
	ctx := context.Background()
	s := newService()
	if !slices.ContainsFunc(s.Tools(ctx), func(tool proto.Tool) bool { return tool.Name == name }) {
		t.Fatal("loaded module tool is not listed")
	}
	got, err := s.runTool(ctx, "server", "main", name, json.RawMessage(`{"x":1}`))
	if err != nil || got != `echo:{"x":1}` {
		t.Fatalf("loaded module tool = %q, %v", got, err)
	}
	off := newService("tool-test")
	if slices.ContainsFunc(off.Tools(ctx), func(tool proto.Tool) bool { return tool.Name == name }) {
		t.Fatal("disabled module tool is still listed")
	}
	if _, err := off.runTool(ctx, "server", "main", name, json.RawMessage(`{}`)); err == nil {
		t.Fatal("disabled module tool still runs")
	}
}

func TestModuleToolConflictWithCoreDropsWholeModule(t *testing.T) {
	const unique = "module_conflict_echo"
	m := testSlotModule{info: moduleTestInfo("tool-conflict")}
	m.info.MCPTools = []string{unique, "notify_user"}
	m.register = func(h modapi.Host) error {
		run := func(context.Context, modapi.ToolCall) (modapi.ToolResult, error) {
			return modapi.ToolText("module shadow"), nil
		}
		schema := modapi.ToolSchema(`{"type":"object"}`)
		if err := h.AddMCPTool(modapi.MCPTool{Name: unique, Description: "Unique module tool", InputSchema: schema, Run: run}); err != nil {
			return err
		}
		return h.AddMCPTool(modapi.MCPTool{Name: "notify_user", Description: "Conflicting module tool", InputSchema: schema, Run: run})
	}
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: []modapi.Module{m}})
	if s.modules.Loaded("tool-conflict") || !strings.Contains(s.modules.Skipped("tool-conflict"), "core") {
		t.Fatalf("core-conflicting module loaded %v, skipped %q", s.modules.Loaded("tool-conflict"), s.modules.Skipped("tool-conflict"))
	}
	if slices.ContainsFunc(s.Tools(context.Background()), func(tool proto.Tool) bool { return tool.Name == unique }) {
		t.Fatal("a failed module's unique tool remains listed")
	}
	_, err := s.runTool(context.Background(), "server", "main", "notify_user", json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "title and body") {
		t.Fatalf("core notify_user was replaced: %v", err)
	}
}

func TestModuleRouteConflictWithCoreDropsWholeModule(t *testing.T) {
	f := newFakeHub().withMachine()
	newService := func(mods []modapi.Module) (s *Service) {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("module route conflict panicked Service construction: %v", r)
			}
		}()
		return New(Options{Hub: f, Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: mods})
	}
	core := newService([]modapi.Module{})
	if len(core.Routes()) == 0 {
		t.Fatal("core has no routes for the conflict fixture")
	}
	const uniqueRoute = "GET /api/v1/module-core-conflict-unique"
	const uniqueTool = "module_core_conflict_echo"
	m := testSlotModule{info: moduleTestInfo("route-core-conflict")}
	m.info.HubRoutes = []string{uniqueRoute, core.Routes()[0]}
	m.info.MCPTools = []string{uniqueTool}
	m.register = func(h modapi.Host) error {
		handler := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("module route")) }
		if err := h.AddHubRoute(uniqueRoute, handler); err != nil {
			return err
		}
		if err := h.AddHubRoute(core.Routes()[0], handler); err != nil {
			return err
		}
		return h.AddMCPTool(modapi.MCPTool{Name: uniqueTool, Description: "Unique module tool", InputSchema: modapi.ToolSchema(`{"type":"object"}`),
			Run: func(context.Context, modapi.ToolCall) (modapi.ToolResult, error) { return modapi.ToolResult{}, nil }})
	}
	s := newService([]modapi.Module{m})
	if s.modules.Loaded("route-core-conflict") || !strings.Contains(s.modules.Skipped("route-core-conflict"), "route") {
		t.Fatalf("core-conflicting module loaded %v, skipped %q", s.modules.Loaded("route-core-conflict"), s.modules.Skipped("route-core-conflict"))
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/module-core-conflict-unique", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("failed module's unique route = %d, want 404", w.Code)
	}
	if slices.ContainsFunc(s.Tools(context.Background()), func(tool proto.Tool) bool { return tool.Name == uniqueTool }) {
		t.Fatal("route-conflicting module left its tool contribution")
	}
}

func TestModuleRouteFallbackConflictDropsModuleWithoutPanic(t *testing.T) {
	const id = "route-fallback-conflict"
	const pattern = "/api/v1/recordings/{id}/photos"
	m := testSlotModule{info: moduleTestInfo(id)}
	m.info.HubRoutes = []string{pattern}
	m.register = func(h modapi.Host) error {
		return h.AddHubRoute(pattern, func(http.ResponseWriter, *http.Request) {})
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("fallback route conflict panicked Service construction: %v", r)
		}
	}()
	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: []modapi.Module{m}})
	if s.modules.Loaded(id) || !strings.Contains(s.modules.Skipped(id), "conflicts with a core or loaded module route") {
		t.Fatalf("fallback-conflicting module loaded %v, skipped %q", s.modules.Loaded(id), s.modules.Skipped(id))
	}
}

func TestModuleRouteSemanticConflictDropsLaterModule(t *testing.T) {
	newModule := func(id, variable string) testSlotModule {
		m := testSlotModule{info: moduleTestInfo(id)}
		pattern := "GET /api/v1/module-semantic-conflict/{" + variable + "}"
		m.info.HubRoutes = []string{pattern}
		m.register = func(h modapi.Host) error {
			return h.AddHubRoute(pattern, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(id)) })
		}
		return m
	}
	a, b := newModule("route-a", "id"), newModule("route-b", "name")
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("semantic module route conflict panicked Service construction: %v", r)
		}
	}()
	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: []modapi.Module{a, b}})
	if !s.modules.Loaded("route-a") || s.modules.Loaded("route-b") || !strings.Contains(s.modules.Skipped("route-b"), "route") {
		t.Fatalf("a %v, b %v, b skipped %q", s.modules.Loaded("route-a"), s.modules.Loaded("route-b"), s.modules.Skipped("route-b"))
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/module-semantic-conflict/value", nil))
	if w.Code != http.StatusOK || w.Body.String() != "route-a" {
		t.Fatalf("first module route = %d %q", w.Code, w.Body.String())
	}
}

// A refused module's routes reserve nothing: a later module may take a pattern the refused one registered before its
// conflict, and the module accepted after that still holds it against the next (#22060: the route check keeps one
// mux across modules).
func TestModuleRouteRefusedModuleLeavesNoRoutes(t *testing.T) {
	core := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: []modapi.Module{}})
	if len(core.Routes()) == 0 {
		t.Fatal("core has no routes for the conflict fixture")
	}
	const shared = "GET /api/v1/module-refused-leftover"
	newModule := func(id string, patterns ...string) testSlotModule {
		m := testSlotModule{info: moduleTestInfo(id)}
		m.info.HubRoutes = patterns
		m.register = func(h modapi.Host) error {
			for _, pattern := range patterns {
				if err := h.AddHubRoute(pattern, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(id)) }); err != nil {
					return err
				}
			}
			return nil
		}
		return m
	}
	refused := newModule("route-refused", shared, core.Routes()[0])
	later := newModule("route-later", shared)
	third := newModule("route-third", shared)
	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return &memStore{} }, Logf: testLogf(t),
		Modules: []modapi.Module{refused, later, third}})
	if s.modules.Loaded("route-refused") || !strings.Contains(s.modules.Skipped("route-refused"), "conflicts with a core or loaded module route") {
		t.Fatalf("core-conflicting module loaded %v, skipped %q", s.modules.Loaded("route-refused"), s.modules.Skipped("route-refused"))
	}
	if !s.modules.Loaded("route-later") {
		t.Fatalf("a refused module's route blocked a later module: skipped %q", s.modules.Skipped("route-later"))
	}
	if s.modules.Loaded("route-third") || !strings.Contains(s.modules.Skipped("route-third"), shared) {
		t.Fatalf("a loaded module's route did not hold: third loaded %v, skipped %q", s.modules.Loaded("route-third"), s.modules.Skipped("route-third"))
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/module-refused-leftover", nil))
	if w.Code != http.StatusOK || w.Body.String() != "route-later" {
		t.Fatalf("shared route = %d %q, want the later module's", w.Code, w.Body.String())
	}
}

func TestModuleSwitchSettingIsListedAndReadable(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	m := testSlotModule{info: moduleTestInfo("switch-test")}
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Modules: []modapi.Module{m}}))
	r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(`{"action":"list","category":"modules"}`)})
	if r.IsError || !strings.Contains(r.Content[0].Text, "- modules [modules] (") {
		t.Fatalf("modules switch is not listed: %q", r.Content[0].Text)
	}
	if err := st.PutSetting(ctx, modulesKey, ModuleSwitch{Disabled: []string{"switch-test"}}); err != nil {
		t.Fatal(err)
	}
	r = s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(`{"action":"get","key":"modules"}`)})
	var got ModuleSwitch
	if r.IsError || json.Unmarshal([]byte(r.Content[0].Text), &got) != nil || !slices.Equal(got.Disabled, []string{"switch-test"}) {
		t.Fatalf("stored modules switch = %q (error: %v, disabled: %v)", r.Content[0].Text, r.IsError, got.Disabled)
	}
}

func TestModuleSwitchSettingRejectsInvalidIDs(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	m := testSlotModule{info: moduleTestInfo("switch-test")}
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Modules: []modapi.Module{m}}))
	for _, tc := range []struct {
		value string
		want  string
	}{
		{`{"disabled":["missing"]}`, `unknown module "missing"`},
		{`{"disabled":["switch-test","switch-test"]}`, `duplicate module "switch-test"`},
	} {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main",
			Arguments: json.RawMessage(`{"action":"set","key":"modules","value":` + tc.value + `}`)})
		if !r.IsError || !strings.Contains(r.Content[0].Text, tc.want) {
			t.Errorf("%s: result = %q (error: %v), want %q", tc.value, r.Content[0].Text, r.IsError, tc.want)
		}
		if got := len(s.pendingQuestions()); got != 0 {
			t.Errorf("%s: invalid change created %d approval cards", tc.value, got)
		}
		var stored ModuleSwitch
		if found, err := st.Setting(ctx, modulesKey, &stored); err != nil || found {
			t.Errorf("%s: invalid change wrote the settings row (found: %v, error: %v)", tc.value, found, err)
		}
	}
}

func TestModuleSwitchSettingChangeAfterApproval(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	m := testSlotModule{info: moduleTestInfo("switch-test")}
	newService := func(off ...string) *Service {
		f := newFakeHub().withMachine()
		f.hello.Locale = "en"
		return withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Modules: []modapi.Module{m}, ModulesOff: off}))
	}
	s := newService()
	set := func(s *Service, value string) {
		t.Helper()
		done := make(chan string, 1)
		go func() {
			r := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main",
				Arguments: json.RawMessage(`{"action":"set","key":"modules","value":` + value + `}`)})
			done <- r.Content[0].Text
		}()
		card, ok := awaitCard(s)
		if !ok {
			t.Fatalf("%s: no approval card; tool returned %q", value, <-done)
		}
		if !strings.Contains(card.Summary, "next manager start") {
			t.Errorf("%s: approval card does not state when the change applies: %q", value, card.Summary)
		}
		yes := true
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID,
			Answer: json.RawMessage(mustMarshal(proto.Resolution{Allow: &yes}))}); err != nil {
			t.Fatal(err)
		}
		if out := resultOf(t, done, 5*time.Second); !strings.Contains(out, "next manager start") {
			t.Errorf("%s: applied result does not state when the change applies: %q", value, out)
		}
	}

	set(s, `{"disabled":["switch-test"]}`)
	if got := ReadModuleSwitch(ctx, st, t.Logf); !slices.Equal(got, withOptIn("switch-test")) {
		t.Fatalf("approved disabled list = %v", got)
	}
	if !s.modules.Loaded("switch-test") {
		t.Fatal("the running manager hot-unloaded the module")
	}
	off := newService(ReadModuleSwitch(ctx, st, t.Logf)...)
	if off.modules.Loaded("switch-test") {
		t.Fatal("the next manager start did not apply the disabled list")
	}

	// A module that is off is still a valid id when the next change restores it.
	set(off, `null`)
	if got := ReadModuleSwitch(ctx, st, t.Logf); !slices.Equal(got, withOptIn()) {
		t.Fatalf("null did not restore the default: %v", got)
	}
	set(s, `{"disabled":["switch-test"]}`)
	set(s, `{"disabled":[]}`)
	if got := ReadModuleSwitch(ctx, st, t.Logf); !slices.Equal(got, withOptIn()) {
		t.Fatalf("an empty list did not restore the default: %v", got)
	}
}

func TestModuleBackgroundJobFollowsModulePresence(t *testing.T) {
	started := make(chan struct{}, 2)
	m := testSlotModule{info: moduleTestInfo("job-test"), register: func(h modapi.Host) error {
		return h.AddBackgroundJob("module-job", func(ctx context.Context) error {
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		})
	}}
	m.info.BackgroundJobs = []string{"module-job"}
	f := newFakeHub().withMachine()
	newService := func(off ...string) *Service {
		return New(Options{Hub: f, Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: []modapi.Module{m}, ModulesOff: off})
	}
	ctx, cancel := context.WithCancel(context.Background())
	go newService().Run(ctx)
	select {
	case <-started:
	case <-time.After(200 * time.Millisecond):
		cancel()
		t.Fatal("loaded module job did not start")
	}
	cancel()
	offCtx, offCancel := context.WithCancel(context.Background())
	go newService("job-test").Run(offCtx)
	select {
	case <-started:
		offCancel()
		t.Fatal("disabled module job started")
	case <-time.After(75 * time.Millisecond):
	}
	offCancel()
}

// The client-only modules (modapi.ClientModules) have no manifest on the server, so the manager announces their flags
// itself: on by default beside the marker, off when the modules setting names them, and never from the list when this
// build has a module of that id (its load state decides).
func TestClientOnlyModuleFlagsFollowTheSwitch(t *testing.T) {
	ids := modapi.ClientModules()
	if len(ids) == 0 {
		t.Skip("no client-only module is listed")
	}
	newService := func(mods []modapi.Module, off ...string) *Service {
		f := newFakeHub().withMachine()
		return New(Options{Hub: f, Store: func() Store { return &memStore{} }, Logf: testLogf(t), Modules: mods, ModulesOff: off})
	}
	got := newService([]modapi.Module{}).moduleFeatures()
	for _, id := range ids {
		// Persona Core alone leaves out the few whose flag it never announced (modapi.FullEditionClientModules).
		want := update.ThisEdition != nodeproto.EditionCore || !slices.Contains(modapi.FullEditionClientModules(), id)
		if slices.Contains(got, "module."+id) != want {
			t.Errorf("a manager without built-in modules announces client-only module %s: %v, want %v (%s edition): %v",
				id, !want, want, update.ThisEdition, got)
		}
	}
	off := ids[0]
	got = newService([]modapi.Module{}, off).moduleFeatures()
	if slices.Contains(got, "module."+off) || !slices.Contains(got, "modules") {
		t.Errorf("switched off, %s is still announced or the marker is gone: %v", off, got)
	}
	// A built-in module of the same id, switched off or without a feature, is not announced from the list.
	same := testSlotModule{info: moduleTestInfo(off)}
	if got = newService([]modapi.Module{same}).moduleFeatures(); slices.Contains(got, "module."+off) {
		t.Errorf("a built-in module %s without a feature was announced from the client-only list: %v", off, got)
	}
}

// persona_settings accepts a client-only id in the modules switch: the change reaches the approval card and, approved,
// the stored row; the next start then leaves the flag out.
func TestModuleSwitchSettingAcceptsClientOnlyIDs(t *testing.T) {
	ids := modapi.ClientModules()
	if len(ids) == 0 {
		t.Skip("no client-only module is listed")
	}
	ctx := context.Background()
	st := &memStore{}
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Modules: []modapi.Module{}}))
	done := make(chan string, 1)
	go func() {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main",
			Arguments: json.RawMessage(`{"action":"set","key":"modules","value":{"disabled":["` + ids[0] + `"]}}`)})
		done <- r.Content[0].Text
	}()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatalf("switching client-only module %s off made no approval card; tool returned %q", ids[0], <-done)
	}
	yes := true
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID,
		Answer: json.RawMessage(mustMarshal(proto.Resolution{Allow: &yes}))}); err != nil {
		t.Fatal(err)
	}
	resultOf(t, done, 5*time.Second)
	off := ReadModuleSwitch(ctx, st, t.Logf)
	if !slices.Equal(off, withOptIn(ids[0])) {
		t.Fatalf("approved disabled list = %v", off)
	}
	next := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return st }, Logf: testLogf(t), Modules: []modapi.Module{}, ModulesOff: off})
	if got := next.moduleFeatures(); slices.Contains(got, "module."+ids[0]) {
		t.Errorf("after the next start %s is still announced: %v", ids[0], got)
	}
}

// A module whose manifest declares "default": "off" is off until the modules setting's enabled list names it, even
// when it is not listed in modapi.OptInModules, and can be switched on and back off through persona_settings.
func TestManifestDefaultOffModuleFollowsSwitch(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	const optInModID = "opt-in-slot-test"
	const routePattern = "GET /api/v1/opt-in-slot-test"
	optInMod := testSlotModule{info: moduleTestInfo(optInModID), register: func(h modapi.Host) error {
		return h.AddHubRoute(routePattern, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("opt-in route"))
		})
	}}
	optInMod.info.Default = modapi.DefaultOff
	optInMod.info.Feature = "module." + optInModID
	optInMod.info.HubRoutes = []string{routePattern}
	defaultOnMod := testSlotModule{info: moduleTestInfo("default-on-slot-test")}
	mods := []modapi.Module{optInMod, defaultOnMod}

	newService := func(off ...string) *Service {
		f := newFakeHub().withMachine()
		f.hello.Locale = "en"
		return withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Modules: mods, ModulesOff: off}))
	}

	// Unset switch: default-off module is switched off; default-on module loads.
	off := readModuleSwitchFor(ctx, st, mods, t.Logf)
	if !slices.Contains(off, optInModID) {
		t.Fatalf("empty switch did not switch off manifest default-off module: %v", off)
	}
	s := newService(off...)
	if s.modules.Loaded(optInModID) || s.modules.Skipped(optInModID) != "switched off" {
		t.Fatalf("default-off module state: loaded=%v skipped=%q", s.modules.Loaded(optInModID), s.modules.Skipped(optInModID))
	}
	if !s.modules.Loaded("default-on-slot-test") {
		t.Fatal("default-on module did not load")
	}
	if slices.Contains(s.moduleFeatures(), "module."+optInModID) {
		t.Fatalf("off opt-in module announced its flag: %v", s.moduleFeatures())
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/opt-in-slot-test", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("off opt-in module route = %d, want 404", w.Code)
	}

	// Validation: default-on module cannot enter enabled; opt-in module cannot be both disabled and enabled.
	for raw, want := range map[string]string{
		`{"disabled":[],"enabled":["default-on-slot-test"]}`:                "is not opt-in",
		`{"disabled":["opt-in-slot-test"],"enabled":["opt-in-slot-test"]}`:  "both disabled and enabled",
		`{"disabled":[],"enabled":["opt-in-slot-test","opt-in-slot-test"]}`: "enabled twice",
	} {
		if _, err := s.setModuleSwitch(ctx, json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", raw, err, want)
		}
	}

	approve := func(svc *Service, value string) {
		t.Helper()
		done := make(chan string, 1)
		go func() {
			r := svc.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main",
				Arguments: json.RawMessage(`{"action":"set","key":"modules","value":` + value + `}`)})
			done <- r.Content[0].Text
		}()
		card, ok := awaitCard(svc)
		if !ok {
			t.Fatalf("%s: no approval card; tool returned %q", value, <-done)
		}
		yes := true
		if _, err := svc.Action(ctx, Action{Op: "answer", InteractionID: card.ID,
			Answer: json.RawMessage(mustMarshal(proto.Resolution{Allow: &yes}))}); err != nil {
			t.Fatal(err)
		}
		resultOf(t, done, 5*time.Second)
	}

	// Explicitly enable the manifest default-off module; it takes effect at the next start.
	approve(s, `{"disabled":[],"enabled":["`+optInModID+`"]}`)
	if s.modules.Loaded(optInModID) {
		t.Fatal("running manager hot-loaded the opt-in module")
	}
	off = readModuleSwitchFor(ctx, st, mods, t.Logf)
	if slices.Contains(off, optInModID) {
		t.Fatalf("enabled opt-in module is still in off list: %v", off)
	}
	on := newService(off...)
	if !on.modules.Loaded(optInModID) {
		t.Fatalf("enabled opt-in module did not load at next start: %q", on.modules.Skipped(optInModID))
	}
	if !slices.Contains(on.moduleFeatures(), "module."+optInModID) {
		t.Fatalf("enabled opt-in module feature missing: %v", on.moduleFeatures())
	}
	w = httptest.NewRecorder()
	on.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/opt-in-slot-test", nil))
	if w.Code != http.StatusOK || w.Body.String() != "opt-in route" {
		t.Fatalf("enabled opt-in module route = %d %q, want 200 %q", w.Code, w.Body.String(), "opt-in route")
	}

	// Restoring default turns it back off at the next start.
	approve(on, `null`)
	off = readModuleSwitchFor(ctx, st, mods, t.Logf)
	if !slices.Contains(off, optInModID) {
		t.Fatalf("after null reset, opt-in module was not off: %v", off)
	}
	backOff := newService(off...)
	if backOff.modules.Loaded(optInModID) {
		t.Fatal("opt-in module stayed loaded after null reset")
	}
}
