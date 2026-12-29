package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func declaredModule(t *testing.T, id string) modapi.ExtensionModule {
	t.Helper()
	for _, m := range modapi.ExtensionModules() {
		if string(m.ID) == id {
			return m
		}
	}
	t.Fatal("module missing", id)
	return modapi.ExtensionModule{}
}

// Only the official installation of a listed module supplies its flag (#16254): the counterexamples of the design
// (a local upload, a private market's package, a private market holding a retired official key, a package of another
// id, a remote plugin without a package, the built-in) are not providers at all; an official package whose program
// is attached is one. An official one that is disabled, has a needed contribution off or is switched off in the
// modules setting is a provider whose flag is off.
func TestModuleProviderPredicate(t *testing.T) {
	m := declaredModule(t, "volc")
	official, retired, private := newMarketKey(t).text, newMarketKey(t).text, newMarketKey(t).text
	useOfficialMarket(t, "github:example/plugins", official)
	extension.Official.PreviousSigningKeys = []string{retired}
	specs := map[string]string{
		"off1": "github:example/plugins",
		"off2": "https://github.com/example/plugins", // the official market added by hand, under another spec
		"priv": "github:someone/plugins",
	}
	specOf := func(id string) (string, bool) { s, ok := specs[id]; return s, ok }
	good := extension.Record{ID: "volc", Source: extension.SourceInstalled, Origin: extension.MarketOrigin("off1", "volc"),
		MarketKey: official, Enabled: true, Manifest: json.RawMessage(`{"id":"volc","runtime":{"http":true},"contributes":{"speech":[{"id":"volc","name":"Test"}],"transcription":[{"id":"volc","name":"Test"}]}}`)}
	for _, tc := range []struct {
		market, id, key string
		approved        bool
	}{
		{"off1", "volc", official, true}, {"off1", "volc", retired, true}, {"off2", "volc", official, true},
		{"priv", "volc", private, false}, {"priv", "volc", retired, false}, {"priv", "volc", official, false},
		{"off1", "volc", private, false}, {"off1", "volc", "", false}, {"gone", "volc", official, false},
		{"off1", "volc2", official, false},
	} {
		row := good
		row.ID, row.MarketKey, row.Origin = tc.id, tc.key, extension.MarketOrigin(tc.market, tc.id)
		if approvedModuleProvider(m, row, specOf) != tc.approved {
			t.Errorf("unexpected identity for %s/%s", tc.market, tc.id)
		}
	}
	for _, origin := range []string{"", "dir:/tmp/volc", extension.MarketOrigin("off1", "volc2")} {
		row := good
		row.Origin = origin
		if approvedModuleProvider(m, row, specOf) {
			t.Errorf("accepted %s", origin)
		}
	}
	for _, remote := range []*extension.Remote{{}, {RPCSocket: "/run/volc.sock"}, {RPCSocket: "/run/volc.sock", Package: true}} {
		row := good
		row.Remote = remote
		if approvedModuleProvider(m, row, specOf) != remote.Package {
			t.Fatal("wrong attached identity")
		}
	}
	if slices.ContainsFunc(modapi.ExtensionModules(), func(d modapi.ExtensionModule) bool { return d.ID == "volc2" }) {
		t.Fatal("the host's list names volc2")
	}
	// The voice module (#16264) under the same rule: its own official package only, the built-in never; its flag needs
	// the call contribution alone, so switching meeting transcription off keeps it.
	vm := declaredModule(t, "voice")
	if !slices.Equal(vm.Contributions, []string{"voice/voice"}) || !vm.RequiresHTTP || approvedModuleProvider(vm, good, specOf) {
		t.Fatal(vm)
	}
	valid := officialVoiceRow("off1", false, "{}")
	if !approvedModuleProvider(vm, valid, specOf) || approvedModuleProvider(m, valid, specOf) {
		t.Fatal("wrong owner for the signed call program")
	}
	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.SampledFrom([]string{"voice", "voice", "other"}).Draw(rt, "id")
		manifestID := rapid.SampledFrom([]string{id, id, "wrong"}).Draw(rt, "manifest id")
		origin := rapid.SampledFrom([]string{"off1", "priv", "upload", "off2"}).Draw(rt, "market")
		key := []string{official, retired, private}[rapid.IntRange(0, 2).Draw(rt, "signer")]
		local := rapid.Bool().Draw(rt, "local")
		source := rapid.SampledFrom([]string{extension.SourceBuiltin, extension.SourceInstalled}).Draw(rt, "source")
		calls := rapid.Bool().Draw(rt, "calls")
		http := rapid.Bool().Draw(rt, "http")
		row := extension.Record{ID: id, Source: source, MarketKey: key, Origin: extension.MarketOrigin(origin, id), Enabled: rapid.Bool().Draw(rt, "enabled")}
		if !local {
			row.Remote = &extension.Remote{}
		}
		if origin == "upload" {
			row.Origin = ""
		}
		manifest := &extension.Manifest{ID: manifestID, Runtime: &extension.Runtime{HTTP: http}, Contributes: map[string]json.RawMessage{"transcription": json.RawMessage(`[{"id":"gpt-live","name":"Test"}]`)}}
		if calls {
			manifest.Contributes["voice"] = json.RawMessage(`[{"id":"voice","name":"Test"}]`)
		}
		row.Manifest, _ = json.Marshal(manifest)
		eligible := id == "voice" && manifestID == id && local && source == extension.SourceInstalled && key != private && (origin == "off1" || origin == "off2") && calls && http
		row.DisabledContributions = []string{rapid.SampledFrom([]string{"voice/voice", "transcription/gpt-live"}).Draw(rt, "switch")}
		sw := rapid.SampledFrom([]moduleswitch.Set{{}, moduleswitch.Off("voice")}).Draw(rt, "module switch")
		declarations := modapi.ExtensionModules()
		for range 2 {
			for _, d := range declarations {
				if approvedModuleProvider(d, row, specOf) != (eligible && d.ID == "voice") {
					rt.Fatalf("wrong module identity for %s (eligible %t)", d.ID, eligible)
				}
			}
			slices.Reverse(declarations)
		}
		if moduleProviderOn(vm, row, sw) != (row.Enabled && sw.On("voice") && row.DisabledContributions[0] != "voice/voice") {
			rt.Fatal("wrong switch")
		}
	})

	// A provider's flag follows the owner's switches independently of package identity.
	for contribution, want := range map[string]bool{"ui/status": true, "speech/volc": false, "transcription/volc": false} {
		row := good
		row.DisabledContributions = []string{contribution}
		if moduleProviderOn(m, row, moduleswitch.Set{}) != want {
			t.Errorf("wrong flag with %s off", contribution)
		}
	}
	if !moduleProviderOn(m, good, moduleswitch.Set{}) || !moduleProviderOn(m, good, moduleswitch.Off("lark")) || moduleProviderOn(m, good, moduleswitch.Off("volc")) {
		t.Error("the flag must follow the provider's own module switch")
	}
	good.Enabled = false
	if moduleProviderOn(m, good, moduleswitch.Set{}) {
		t.Error("a disabled provider announced an enabled module")
	}
}

// An extension's api.features never carry the modules marker or a module's flag (#16254): the manager leaves them out
// of what it reports (and logs once), so only the host announces modules. module.<id> cannot even be declared (the
// manifest schema refuses the dot); the marker can, and is dropped.
func TestExtensionAPIFeaturesDropReservedPrefix(t *testing.T) {
	for f, reserved := range map[string]bool{"modules": true, "module.volc": true, "module.lark": true, "modules_v2": false, "example_feed": false} {
		if reservedModuleFeature(f) != reserved {
			t.Errorf("reservedModuleFeature(%q) = %v", f, !reserved)
		}
	}
	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token
	pkg := func(features ...string) string {
		dir := t.TempDir()
		self, _ := os.Executable()
		_ = os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "bin", "feed"), []byte("#!/bin/sh\nPERSONA_TEST_PLUGIN=api exec "+self+" \"$@\"\n"), 0o755)
		list, _ := json.Marshal(features)
		manifest := fmt.Sprintf(`{"manifest_version": 1, "id": "example-feed", "name": "Example feed", "version": "1.0.0",
			"engines": {"plugin_protocol": 1}, "runtime": {"command": {%q: "bin/feed"}, "http": true},
			"activation_events": ["on_startup"],
			"contributes": {"api": [{"id": "feed", "prefix": "claimsmodules", "features": %s}]}}`, runtime.GOOS+"-"+runtime.GOARCH, list)
		_ = os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644)
		return dir
	}
	if code, pv := call(t, mux, "POST", "/api/v1/plugins/-/preview", master, `{"source": "dir:`+pkg("module.volc")+`"}`); code == 200 && pv["preview_id"] != nil {
		t.Fatalf("a manifest declaring module.volc was taken: %d %v", code, pv)
	}
	code, pv := call(t, mux, "POST", "/api/v1/plugins/-/preview", master, `{"source": "dir:`+pkg("modules", "claims_ok")+`"}`)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, pv)
	}
	if code, out := call(t, mux, "POST", "/api/v1/plugins/-/install", master,
		fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])); code != 200 {
		t.Fatalf("install: %d %v", code, out)
	}
	waitLong(t, "the plugin up", func() bool {
		hp := h.extensions.get("example-feed")
		return hp != nil && hp.proc != nil && hp.proc.Ready()
	})
	got := h.report().Features
	if !slices.Contains(got, "claims_ok") {
		t.Fatalf("the extension's own feature is missing: %v", got)
	}
	if slices.ContainsFunc(got, reservedModuleFeature) {
		t.Fatalf("the report carries a reserved module feature: %v", got)
	}
	if _, logged := h.reservedLogged.Load("example-feed modules"); !logged {
		t.Fatal("the dropped reserved feature was not logged")
	}
	if len(h.report().Modules) != 0 {
		t.Fatalf("an unlisted extension reported a module: %+v", h.report().Modules)
	}
}

func officialVolcPackage(t *testing.T, h *Manager, phone string) string {
	t.Helper()
	program := needsVolcModule(t)
	dir := t.TempDir()
	binary := filepath.Join(dir, "volc")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "../../cmd/volc")
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("standalone build: %v: %s", err, output)
	}
	manifest, err := exec.CommandContext(t.Context(), binary, "manifest").Output()
	if err != nil || !bytes.Equal(manifest, program.Manifest) {
		t.Fatalf("standalone manifest differs: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), manifest, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, extension.L10nDir), 0755); err != nil {
		t.Fatal(err)
	}
	for lang, locale := range program.Locales {
		if err := os.WriteFile(filepath.Join(dir, extension.L10nDir, lang+".json"), locale, 0644); err != nil {
			t.Fatal(err)
		}
	}
	return stageOfficialVolc(t, h, phone, dir)
}

// handoffVolc upgrades the built-in volc to the official market's package (preview, then confirm).
func handoffVolc(t *testing.T, h *Manager, phone, mid, id string) {
	t.Helper()
	mux := h.routes()
	code, preview := call(t, mux, "POST", "/api/v1/extensions/-/catalog/preview", phone, fmt.Sprintf(`{"market":%q,"extension":%q}`, mid, id))
	if code != 200 || preview["upgrade"] != true {
		t.Fatalf("handoff preview %d %+v", code, preview)
	}
	spec := fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, preview["preview_id"], preview["permissions_digest"])
	if code, installed := call(t, mux, "POST", "/api/v1/extensions/"+id+"/-/upgrade", phone, spec); code != 200 {
		t.Fatalf("handoff %d %+v", code, installed)
	}
}

// The report's modules follow the registry through a provider's whole life (#16254): none while the built-in serves
// the id, then the official package from the handoff on, its flag following enable, disable, a needed contribution's
// switch and the modules setting; it stays across a restart (the registry rebuilt from the store), and goes when a
// rollback returns the built-in or an uninstall removes the package.
func TestReportModulesFollowRegistry(t *testing.T) {
	ctx := context.Background()
	needsVolcModule(t)
	m := declaredModule(t, "volc")
	h, phone, _ := marketHub(t)
	reg := h.extensions.reg
	modules := func(step string, want ...extwire.ModuleProvider) {
		t.Helper()
		got := h.report().Modules
		if len(got) != len(want) || len(want) == 1 && got[0] != want[0] {
			t.Fatalf("%s: report modules = %+v, want %+v", step, got, want)
		}
	}
	built := reg.SnapshotExact(volcSpeechID)
	if built == nil || built.Record.Source != extension.SourceBuiltin {
		t.Fatalf("built-in volc: %+v", built)
	}
	modules("built-in")
	if err := reg.SetEnabled(ctx, volcSpeechID, false, "owner"); err != nil {
		t.Fatal(err)
	}
	reg = restartExtensions(h)
	h.extensions.sandboxes.noDefault = false
	mid := officialVolcPackage(t, h, phone)
	modules("built-in, official package offered")

	handoffVolc(t, h, phone, mid, volcSpeechID)
	cur := reg.SnapshotExact(volcSpeechID)
	if cur == nil || cur.Record.Source != extension.SourceInstalled || !cur.Record.BuiltinPredecessor {
		t.Fatalf("after handoff: %+v", cur)
	}
	modules("installed, disabled", extwire.ModuleProvider{ID: "volc", On: cur.Record.Enabled})
	if err := reg.SetEnabled(ctx, volcSpeechID, true, "test"); err != nil {
		t.Fatal(err)
	}
	modules("installed, enabled", extwire.ModuleProvider{ID: "volc", On: true})
	for _, c := range m.Contributions {
		point, cid, _ := strings.Cut(c, "/")
		if err := reg.SetContribution(ctx, volcSpeechID, point, cid, false, "test"); err != nil {
			t.Fatal(err)
		}
		modules(c+" off", extwire.ModuleProvider{ID: "volc", On: false})
		if err := reg.SetContribution(ctx, volcSpeechID, point, cid, true, "test"); err != nil {
			t.Fatal(err)
		}
		modules(c+" on again", extwire.ModuleProvider{ID: "volc", On: true})
	}
	saved := h.modules()
	h.SyncModules(moduleswitch.Off("volc"))
	modules("modules setting off", extwire.ModuleProvider{ID: "volc", On: false})
	h.SyncModules(saved)

	// A restart: the registry and the markets are read from the store again.
	reg = restartExtensions(h)
	h.extensions.sandboxes.noDefault = false
	reloadMarkets(h)
	modules("after a restart", extwire.ModuleProvider{ID: "volc", On: true})
	if err := reg.SetEnabled(ctx, volcSpeechID, false, "test"); err != nil {
		t.Fatal(err)
	}
	modules("disabled after a restart", extwire.ModuleProvider{ID: "volc", On: false})
	if err := reg.SetEnabled(ctx, volcSpeechID, true, "test"); err != nil {
		t.Fatal(err)
	}

	// Rollback returns the built-in: no installed provider any more.
	if code, rolled := call(t, h.routes(), "POST", "/api/v1/extensions/"+volcSpeechID+"/-/rollback", phone, `{}`); code != 200 {
		t.Fatalf("rollback %d %+v", code, rolled)
	}
	if cur := reg.SnapshotExact(volcSpeechID); cur == nil || cur.Record.Source != extension.SourceBuiltin {
		t.Fatalf("after rollback: %+v", cur)
	}
	modules("rolled back to the built-in")

	// Handed off again, then uninstalled: the built-in comes back, and so does no module in the report.
	handoffVolc(t, h, phone, mid, volcSpeechID)
	if got := h.report().Modules; len(got) != 1 || got[0].ID != "volc" {
		t.Fatalf("handed off again: %+v", got)
	}
	if err := reg.Uninstall(ctx, volcSpeechID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if cur := reg.SnapshotExact(volcSpeechID); cur == nil || cur.Record.Source != extension.SourceBuiltin {
		t.Fatalf("after uninstall: %+v", cur)
	}
	modules("uninstalled")
}

// Nothing but the complete, officially signed market package gets into a slot with a contract; a manager without
// contracts asks nothing.
func TestPackageContractsGuardTheirSlot(t *testing.T) {
	h, old, whole, rec := realAutoHandoffHub(t, "recording", true)
	partial := whole.Without([]string{"api/recording"})
	contracts := h.opts.PackageContracts
	upgrade := func(m *extension.Manifest) bool {
		return h.builtinMarketUpgrade(rec, &extension.MarketEntry{Parsed: m})
	}
	if !upgrade(whole) || upgrade(partial) {
		t.Errorf("upgrade: whole %v, partial %v, want only the whole package", upgrade(whole), upgrade(partial))
	}
	granted := old.Record.Granted
	h.extensions.reg.GetExact("recording").Record.Granted = extension.Permissions{}
	if upgrade(whole) {
		t.Error("an upgrade that asks for more than was granted needs no confirmation")
	}
	h.extensions.reg.GetExact("recording").Record.Granted = granted

	other := *whole
	other.ID = "other" // it claims the slot by its routes
	for _, m := range []*extension.Manifest{whole, partial, &other} {
		for _, market := range []string{"", "m"} {
			h.opts.PackageContracts = contracts
			if got, want := h.breaksPackageContract(m, market != ""), market == "" || m != whole; got != want {
				t.Errorf("%s from market %q breaks the contract %v, want %v", m.ID, market, got, want)
			}
			if _, err := h.guardExtensionPlan(t.Context(), []*extension.Preview{{Manifest: m}}); err != extension.ErrIdentity {
				t.Errorf("%s from outside a market: %v, want ErrIdentity", m.ID, err)
			}
			h.opts.PackageContracts = nil
			if h.breaksPackageContract(m, market != "") {
				t.Errorf("%s breaks a contract nobody made", m.ID)
			}
		}
	}

	// In a market the plan also needs the official signature.
	h.opts.PackageContracts = contracts
	if err := h.store.(*marketTestStore).PutExtensionMarket(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	ms := h.marketsState()
	entry := &extension.MarketEntry{Parsed: whole}
	ms.mu.Lock()
	ms.loaded, ms.byID = true, map[string]*marketState{rec.ID: {rec: rec, index: &extension.MarketIndex{Extensions: []extension.MarketEntry{*entry}}}}
	ms.mu.Unlock()
	unlock, err := h.guardExtensionPlan(t.Context(), []*extension.Preview{{Manifest: whole, Market: rec.ID}})
	if unlock != nil {
		unlock()
	}
	if err != extension.ErrIdentity {
		t.Errorf("a market package without the official signature: %v, want ErrIdentity", err)
	}
}
