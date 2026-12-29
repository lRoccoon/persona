package all

// Recording from the official market (#38391): on a build without the built-in program (persona_without_recording,
// persona_core_only) only that package can supply it. These tests run a manager with the assistant's bridges, a signed
// catalog and the recording program as a process, and restart it as an owner does.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	recordingext "github.com/nwverse/persona/server/extensions/recording"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

const (
	marketMeeting = "88888888-8888-4888-8888-888888888888"
	marketProgram = "PERSONA_TEST_RECORDING_PROGRAM"
)

// The package's program is this test binary: the build under test has no recording subcommand to run.
func init() {
	if version := os.Getenv(marketProgram); version != "" {
		program := recordingext.Program()
		program.Version = version
		ext.Main(program)
		os.Exit(0)
	}
}

// marketRecordingStore is the settings and extension rows that outlive a manager's restart.
type marketRecordingStore struct {
	platformtest.MemStore
	mu      sync.Mutex
	rows    map[string]extension.Record
	markets map[string]extension.MarketRecord
}

// SettingWithRevision and CompareSettingRevision are the revisioned settings the recording writer is saved in.
func (s *marketRecordingStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	revisions, err := s.SettingsWithRevisions(ctx, map[string]any{key: out})
	return revisions[key], revisions[key] != 0, err
}

func (s *marketRecordingStore) CompareSettingRevision(ctx context.Context, key string, expected int64, value any) (int64, bool, error) {
	revisions, swapped, err := s.CompareSettingsRevisions(ctx, map[string]int64{key: expected}, map[string]any{key: value})
	return revisions[key], swapped, err
}

func (s *marketRecordingStore) Extensions(context.Context) ([]extension.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Values(s.rows)), nil
}

func (s *marketRecordingStore) PutExtension(_ context.Context, r extension.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[r.StorageKey()] = r
	return nil
}

func (s *marketRecordingStore) DeleteExtension(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
	return nil
}

func (s *marketRecordingStore) ExtensionSecrets(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (s *marketRecordingStore) PutExtensionSecret(context.Context, string, string, string) error {
	return nil
}
func (s *marketRecordingStore) DeleteExtensionSecret(context.Context, string, string) error {
	return nil
}
func (s *marketRecordingStore) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	return nil
}

func (s *marketRecordingStore) ExtensionMarkets(context.Context) ([]extension.MarketRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Values(s.markets)), nil
}

func (s *marketRecordingStore) PutExtensionMarket(_ context.Context, r extension.MarketRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markets[r.ID] = r
	return nil
}

func (s *marketRecordingStore) DeleteExtensionMarket(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.markets, id)
	return nil
}

// marketComputer is the assistant's one computer, with nothing running on it.
type marketComputer struct{ assistant.Hub }

func (marketComputer) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "Alex Example", Locale: "en", KB: &assistantwire.KBSettings{},
		Assistant: assistantwire.Placement{MachineID: "m1", Machines: []string{"m1"}}}, nil
}
func (marketComputer) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (marketComputer) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (marketComputer) Tell(string, any) error                         { return nil }
func (marketComputer) Broadcast(context.Context, assistant.Broadcast) {}
func (marketComputer) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

// marketRecording is one computer's data across restarts of its manager.
type marketRecording struct {
	t     *testing.T
	dir   string
	store *marketRecordingStore
	ca    string
	srv   *httptest.Server
	svc   *assistant.Service
	stop  func()

	restarts chan struct{} // the restarts a writer switch asked for
}

// newMarketRecording has the official market's catalog with the recording package, signed with the test's key.
// change edits the package's manifest first.
func newMarketRecording(t *testing.T, change func(manifest map[string]any)) *marketRecording {
	t.Helper()
	dir, err := os.MkdirTemp("", "recm-") // the extensions' sockets need a short path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m := &marketRecording{t: t, restarts: make(chan struct{}, 1), dir: dir, ca: filepath.Join(dir, "ca.pem"), stop: func() {},
		store: &marketRecordingStore{rows: map[string]extension.Record{}, markets: map[string]extension.MarketRecord{}}}
	if err := m.store.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{MachineID: "m1", Main: "main"}); err != nil {
		t.Fatal(err)
	}
	// The first start settles which modules an older deployment had on, before the saved sandbox choice looks like one.
	_ = assistant.ReadStartupModules(t.Context(), m.store, "", nil)
	// The program is this test binary, which lies outside what a sandbox shows it.
	if err := m.store.PutSetting(t.Context(), "extension_sandbox", map[string]any{"seeded": true, "on": map[string]bool{"recording": false}}); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile("../../../../extensions/recording/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["runtime"].(map[string]any)["command"] = "bin/recording"
	delete(manifest, "icon")
	if change != nil {
		change(manifest)
	}
	raw, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pkg := tarball(t, map[string]string{extension.ManifestFile: string(raw),
		"bin/recording": fmt.Sprintf("#!/bin/sh\n%s=%s exec '%s' \"$@\"\n", marketProgram, manifest["version"], self)})
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(pkg) }))
	t.Cleanup(files.Close)
	if err := os.WriteFile(m.ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: files.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	official := extension.Official
	t.Cleanup(func() { extension.Official = official })
	extension.Official = extension.OfficialMarket{Spec: "github:example/plugins", SigningKey: "ed25519:" + base64.StdEncoding.EncodeToString(pub)}
	sum := sha256.Sum256(pkg)
	index, err := json.Marshal(map[string]any{"market_version": 1, "name": "Official", "extensions": []any{map[string]any{
		"manifest": json.RawMessage(raw), "packages": []any{map[string]any{
			"url": files.URL + "/recording.tar.gz", "sha256": hex.EncodeToString(sum[:]), "size": len(pkg)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	signed, err := json.Marshal(map[string]any{"payload": string(index), "signatures": []map[string]string{{
		"alg": "ed25519", "key_id": extension.KeyID(pub), "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, index))}}})
	if err != nil {
		t.Fatal(err)
	}
	read := time.Now()
	m.store.markets["official"] = extension.MarketRecord{ID: "official", Spec: extension.Official.Spec, Index: signed, FetchedAt: &read,
		SigningKey: extension.Official.SigningKey}
	t.Cleanup(func() { m.stop() }) // runs before the official market is put back
	return m
}

func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(files[name]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// restart starts the manager on the saved data, as this build does after the one before it stopped.
func (m *marketRecording) restart() {
	t := m.t
	t.Helper()
	m.stop()
	var over atomic.Bool // a timer of the assistant may still log then
	logf := func(format string, args ...any) {
		if !over.Load() {
			t.Logf(format, args...)
		}
	}
	off := assistant.ReadStartupModules(t.Context(), m.store, "", logf)
	svc := assistant.New(assistant.Options{Hub: marketComputer{}, ModulesOff: off,
		Store: func() assistant.Store { return m.store }, KB: &knowledge.Options{Dir: filepath.Join(m.dir, "kb")}, Logf: logf})
	config := &extmgr.Config{Listen: ":18660", Token: "test"}
	config.ExtensionMarket.CAFile = m.ca
	switches := settings.NewModuleChanges(nil)
	opts := extmgr.Options{
		Dir: filepath.Join(m.dir, "m"), Config: config, Modules: moduleswitch.Off(off...), Store: m.store,
		ManagerID: assistantwire.AssistantID, RestartManager: func() { m.restarts <- struct{}{} },
		Lang: func() i18n.Lang { return i18n.En }, Logf: logf,
		EnableModule:     func(ctx context.Context, id string) error { return switches.Enable(ctx, m.store, id) },
		RecordingBridge:  svc.RecordingBridge,
		RecordingCapture: func() any { return svc.RecordingCapture() },
	}
	var manager *extmgr.Manager
	managerhost.AttachRecording(&opts, svc.RecordingRuntime(), func() *extmgr.Manager { return manager })
	manager = extmgr.New(opts)
	svc.SetExtensions(manager)
	m.svc = svc
	// The knowledge base opens on its own, here before the extensions are loaded.
	svc.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/kb/recordings", nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- manager.Run(ctx) }()
	select {
	case <-manager.Started():
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatal("the manager did not start")
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/assistant") || strings.HasPrefix(r.URL.Path, "/api/v1/kb") ||
			assistantwire.CoreReservedRecordingRoute(r.Method, r.URL.Path) { // the assistant's own, as the hub relays them
			svc.ServeHTTP(w, r)
			return
		}
		r.Header.Set(extwire.HeaderRole, "full")
		r.Header.Set(extwire.HeaderOwner, "1")
		manager.ServeHTTP(w, r)
	}))
	m.stop = func() {
		m.stop = func() {}
		m.srv.Close()
		over.Store(true)
		cancel()
		<-done
		_ = assistant.NewBusHub(assistant.BusOptions{}).Serve(ctx, svc)
	}
}

func (m *marketRecording) call(method, path, body string) (int, map[string]any) {
	m.t.Helper()
	req, err := http.NewRequestWithContext(m.t.Context(), method, m.srv.URL+path, strings.NewReader(body))
	if err != nil {
		m.t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		m.t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func (m *marketRecording) preview() (int, map[string]any) {
	m.t.Helper()
	return m.call("POST", "/api/v1/extensions/-/catalog/preview", `{"market":"official","extension":"recording"}`)
}

// install confirms the official package, as the owner does in the market.
func (m *marketRecording) install() {
	m.t.Helper()
	code, preview := m.preview()
	if code != http.StatusOK {
		m.t.Fatalf("the preview of the official recording package: %d %v", code, preview)
	}
	code, out := m.call("POST", "/api/v1/extensions/-/install",
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, preview["preview_id"], preview["permissions_digest"]))
	if code != http.StatusOK {
		m.t.Fatalf("the install of the official recording package: %d %v", code, out)
	}
}

// upgrade confirms the official package in the built-in's place.
func (m *marketRecording) upgrade() {
	m.t.Helper()
	code, preview := m.preview()
	if code != http.StatusOK || preview["upgrade"] != true {
		m.t.Fatalf("the preview over the built-in: %d %v", code, preview)
	}
	code, out := m.call("POST", "/api/v1/extensions/recording/-/upgrade",
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, preview["preview_id"], preview["permissions_digest"]))
	if code != http.StatusOK {
		m.t.Fatalf("the upgrade to the official package: %d %v", code, out)
	}
}

// writer checks that one extension holds recording, so one may write, and where it comes from.
func (m *marketRecording) writer(when, source string) {
	m.t.Helper()
	code, out := m.call("GET", "/api/v1/extensions", "")
	var sources []any
	list, _ := out["extensions"].([]any)
	for _, item := range list {
		if e, _ := item.(map[string]any); e["id"] == "recording" {
			sources = append(sources, e["source"])
		}
	}
	if code != http.StatusOK || !slices.Equal(sources, []any{source}) {
		m.t.Fatalf("%s: recording comes from %v (%d), want only %s", when, sources, code, source)
	}
}

func (m *marketRecording) upload() (int, map[string]any) {
	m.t.Helper()
	return m.call("PUT", "/api/v1/recordings/"+marketMeeting, fmt.Sprintf(`{"revision":1,"started_at":%q,"duration":1,"language":"en-US",
		"device":"phone","title":"From the market","bookmarks":[],"segments":[],"complete":false,"kind":"meeting","room":{"attendance":"off"},
		"private":false,"timeline":{"roles":[],"speaking":[]}}`, time.Now().UTC().Format(time.RFC3339)))
}

// answers waits until the package's program takes an upload and the knowledge base has it.
func (m *marketRecording) answers(when string) {
	m.t.Helper()
	var code int
	var out map[string]any
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.After(30 * time.Second); ; {
		if code, out = m.upload(); code == http.StatusOK {
			m.stored(when, "")
			m.resident(when, http.StatusOK)
			return
		}
		select {
		case <-tick.C:
		case <-deadline:
			m.t.Fatalf("%s: an upload was answered %d %v, want the extension to take it", when, code, out)
		}
	}
}

// stored checks that the knowledge base opens the uploaded recording, which is not complete, and what it says waits.
func (m *marketRecording) stored(when, paused string) {
	m.t.Helper()
	code, out := m.call("GET", "/api/v1/kb/recordings/"+marketMeeting, "")
	detail, _ := out["detail"].(map[string]any)
	if got, _ := detail["paused"].(string); code != http.StatusOK || detail == nil || got != paused {
		m.t.Fatalf("%s: the stored recording: %d %v, want it paused %q", when, code, out, paused)
	}
}

// resident checks the phone's sync routes, which the assistant serves itself.
func (m *marketRecording) resident(when string, want int) {
	m.t.Helper()
	for _, route := range []string{"GET /api/v1/recordings", "GET /api/v1/recordings/", "PUT /api/v1/recordings/day-audio-upload",
		"DELETE /api/v1/recordings/99999999-9999-4999-8999-999999999999"} {
		method, path, _ := strings.Cut(route, " ")
		if code, out := m.call(method, path, `{"enabled":false}`); code != want {
			m.t.Fatalf("%s: %s: %d %v, want %d", when, route, code, out, want)
		}
	}
}

func (m *marketRecording) absent(when string) {
	m.t.Helper()
	m.resident(when, http.StatusNotFound)
	for _, route := range []string{"PUT /api/v1/recordings/" + marketMeeting, "GET /api/v1/recordings/day-audio-upload", "POST /api/v1/recordings"} {
		method, path, _ := strings.Cut(route, " ")
		w := httptest.NewRecorder()
		m.svc.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(`{}`)))
		if w.Code != http.StatusNotFound { // not 405: nothing of recording is there
			m.t.Fatalf("%s: the assistant answered %s with %d, want 404", when, route, w.Code)
		}
	}
	for _, route := range []string{"PUT /api/v1/recordings/" + marketMeeting, "GET /api/v1/recordings/" + marketMeeting + "/live"} {
		method, path, _ := strings.Cut(route, " ")
		if code, out := m.call(method, path, `{}`); code != http.StatusNotFound {
			m.t.Fatalf("%s: %s: %d %v, want 404", when, route, code, out)
		}
	}
	if m.svc.RecordingRuntime().Enabled() { // what offers the room tools
		m.t.Fatalf("%s: the assistant still has recording", when)
	}
}

func (m *marketRecording) row() extension.Record {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	return m.store.rows["recording"]
}

func (m *marketRecording) saved() db.ModuleSwitch {
	m.t.Helper()
	var sw db.ModuleSwitch
	if _, err := m.store.Setting(m.t.Context(), db.ModulesSettingKey, &sw); err != nil {
		m.t.Fatal(err)
	}
	return sw
}

func (m *marketRecording) save(sw db.ModuleSwitch) {
	m.t.Helper()
	if err := m.store.PutSetting(m.t.Context(), db.ModulesSettingKey, sw); err != nil {
		m.t.Fatal(err)
	}
}

func withoutBuiltInRecording(t *testing.T) {
	t.Helper()
	if meetingbook.RecordingCompiled() {
		t.Skip("this build has the built-in recording program (run with -tags persona_core_only)")
	}
}

// A new owner installs the official package: the confirmation turns recording on, and it works after the restart the
// settings ask for.
func TestRecordingFromTheMarketWorksAfterARestart(t *testing.T) {
	withoutBuiltInRecording(t)
	m := newMarketRecording(t, nil)
	m.restart()
	m.absent("before the install")
	m.install()
	if sw := m.saved(); !slices.Contains(sw.Enabled, "recording") {
		t.Fatalf("the confirmed install left the module switch at %+v", sw)
	}
	if code, view := m.call("GET", "/api/v1/assistant/modules", ""); code != http.StatusOK || view["restart_required"] != true {
		t.Fatalf("the settings after the install: %d %v, want restart_required", code, view)
	}
	m.absent("installed, before the restart")

	m.restart()
	m.answers("after the restart")

	if code, out := m.call("DELETE", "/api/v1/extensions/recording/-/", ""); code != http.StatusOK {
		t.Fatalf("uninstall: %d %v", code, out)
	}
	m.absent("uninstalled")
	m.stored("uninstalled", kb.PausedModuleOff)
	// The module is on in this process, so recording is back without a restart. The uninstall forgot the sandbox choice,
	// and a sandboxed run cannot see this test's program: the routes are recording's again, waiting for it.
	m.install()
	if code, out := m.upload(); code != http.StatusServiceUnavailable {
		t.Fatalf("installed again: an upload was answered %d %v, want 503 until the program is ready", code, out)
	}
}

// An owner whose built-in recording had moved to the official package changes to a build without the built-in.
func TestRecordingHandedOffEarlierRunsWithoutTheBuiltIn(t *testing.T) {
	withoutBuiltInRecording(t)
	m := newMarketRecording(t, nil)
	m.save(db.ModuleSwitch{Enabled: []string{"recording"}})
	m.restart()
	m.install()
	m.stop()
	row := m.store.rows["recording"]
	row.BuiltinPredecessor, row.PreviousOrigin, row.PreviousVersion = true, "builtin:recording", "0.1.0"
	m.store.rows["recording"] = row
	m.restart()
	m.answers("the handed-off package")
}

// An owner who still had the built-in when the build changed: the package takes the built-in's row over, and recording
// was on when this manager started, so it works at once.
func TestRecordingTakesOverTheBuiltInsRow(t *testing.T) {
	withoutBuiltInRecording(t)
	m := newMarketRecording(t, nil)
	m.save(db.ModuleSwitch{Enabled: []string{"recording"}})
	manifest, err := extension.Parse(recordingext.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	m.store.rows["recording"] = extension.Record{ID: "recording", Source: extension.SourceBuiltin, Version: manifest.Version,
		Manifest: recordingext.Manifest, Granted: manifest.Permissions, Config: json.RawMessage(`{}`), Enabled: true, InstalledAt: at, UpdatedAt: at}
	m.restart()
	m.absent("the built-in's row alone")
	m.install()
	if row := m.row(); !row.VerifiedBuiltinPredecessor() {
		t.Fatalf("the package did not take the built-in's row over: %+v", row)
	}
	m.answers("the adopted row")
}

// On a build without the built-in, the package's own switches are what turns recording off: with the extension or its API
// off, recording is as absent as without the package, also after a restart, and back on it works without one.
func TestRecordingFollowsThePackagesSwitches(t *testing.T) {
	withoutBuiltInRecording(t)
	for name, path := range map[string]string{
		"extension":    "/api/v1/extensions/recording/-/enabled",
		"contribution": "/api/v1/extensions/recording/-/contributions/api/recording",
	} {
		t.Run(name, func(t *testing.T) {
			m := newMarketRecording(t, nil)
			m.save(db.ModuleSwitch{Enabled: []string{"recording"}})
			m.restart()
			m.install()
			m.answers("installed")
			turn := func(on bool) {
				t.Helper()
				if code, out := m.call("PUT", path, fmt.Sprintf(`{"enabled":%v}`, on)); code != http.StatusOK {
					t.Fatalf("switching the %s to %v: %d %v", name, on, code, out)
				}
			}
			turn(false)
			m.absent("switched off")
			m.stored("switched off", kb.PausedModuleOff)
			turn(true)
			m.answers("switched on again")

			turn(false)
			m.restart()
			m.absent("restarted while off")
			m.stored("restarted while off", kb.PausedModuleOff)
			turn(true)
			m.answers("switched on after the restart")
		})
	}
}

// A package installed on a build without the built-in took nothing over. On a build with it (docs/operations/
// core-install.md, "Changing the edition") it keeps its slot and works. Without it the built-in is back with
// the next start.
func TestRecordingInstalledWithoutTheBuiltInWorksOnTheFullBuild(t *testing.T) {
	if !meetingbook.RecordingCompiled() {
		t.Skip("this build has no built-in recording program")
	}
	m := newMarketRecording(t, nil)
	m.save(db.ModuleSwitch{Enabled: []string{"recording"}})
	m.restart()
	m.answers("the built-in")
	m.upgrade()
	m.stop()
	row := m.store.rows["recording"]
	row.BuiltinPredecessor, row.LegacyDataOwner, row.PreviousOrigin, row.PreviousVersion = false, false, "", "" // as a fresh install's
	m.store.rows["recording"] = row
	m.restart()
	m.writer("after the edition change", "installed")
	m.answers("the package installed without the built-in")
	if row := m.row(); row.BuiltinPredecessor || row.LegacyDataOwner || row.PreviousOrigin != "" {
		t.Fatalf("the package became the built-in's successor: %+v", row)
	}
	if code, out := m.call("DELETE", "/api/v1/extensions/recording/-/", ""); code != http.StatusOK {
		t.Fatalf("uninstall: %d %v", code, out)
	}
	m.restart() // the registry keeps no built-in waiting behind a package that did not take it over
	m.writer("uninstalled", "builtin")
	m.answers("the built-in after the uninstall")
}

// The module can be on with nothing that supplies it: the routes are unknown, not unavailable.
func TestRecordingWithoutAPackageStaysAbsent(t *testing.T) {
	withoutBuiltInRecording(t)
	m := newMarketRecording(t, nil)
	m.save(db.ModuleSwitch{Enabled: []string{"recording"}})
	m.restart()
	m.absent("switched on without a package")
}

func TestRecordingSwitchedOffByTheOwnerIsNotInstalled(t *testing.T) {
	m := newMarketRecording(t, nil)
	m.save(db.ModuleSwitch{Disabled: []string{"recording"}})
	m.restart()
	code, out := m.preview()
	if code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(out), i18n.T(i18n.En, "extension-identity.recording_off")) {
		t.Fatalf("the preview with recording switched off: %d %v", code, out)
	}
	if sw := m.saved(); !slices.Equal(sw.Disabled, []string{"recording"}) || len(sw.Enabled) != 0 {
		t.Fatalf("the refused preview changed the switch: %+v", sw)
	}
	m.absent("switched off")
}

// A package the hub would not run as recording is refused as before, and turns nothing on.
func TestIncompleteRecordingPackageIsNotInstalled(t *testing.T) {
	m := newMarketRecording(t, func(manifest map[string]any) {
		api := manifest["contributes"].(map[string]any)["api"].([]any)[0].(map[string]any)
		api["routes"] = api["routes"].([]any)[1:]
	})
	m.restart()
	code, out := m.preview()
	if code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(out), i18n.T(i18n.En, "extension-identity.invalid")) {
		t.Fatalf("the preview of an incomplete package: %d %v", code, out)
	}
	if sw := m.saved(); len(sw.Enabled) != 0 {
		t.Fatalf("the refused preview changed the switch: %+v", sw)
	}
	m.absent("an incomplete package")
}

// A package already in the slot of a module that is on supplies nothing when it is incomplete or not the official one.
func TestRecordingPackageThatDoesNotQualifySuppliesNothing(t *testing.T) {
	withoutBuiltInRecording(t)
	for name, change := range map[string]func(*testing.T, *extension.Record){
		"incomplete": func(t *testing.T, r *extension.Record) {
			manifest, err := extension.Parse(r.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			manifest.Runtime.HTTP = false
			if r.Manifest, err = json.Marshal(manifest); err != nil {
				t.Fatal(err)
			}
		},
		"not signed by the official market": func(_ *testing.T, r *extension.Record) { r.MarketKey = "" },
	} {
		t.Run(name, func(t *testing.T) {
			m := newMarketRecording(t, nil)
			m.save(db.ModuleSwitch{Enabled: []string{"recording"}})
			m.restart()
			m.install()
			m.stop()
			row := m.store.rows["recording"]
			change(t, &row)
			m.store.rows["recording"] = row
			m.restart()
			m.absent(name)
		})
	}
}

// With the built-in program, recording off by default is turned on in Settings, not by an install from the market.
func TestBuiltInRecordingOffByDefaultSaysToTurnItOn(t *testing.T) {
	if !meetingbook.RecordingCompiled() {
		t.Skip("this build has no built-in recording program")
	}
	m := newMarketRecording(t, nil)
	m.restart()
	code, out := m.preview()
	if code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(out), i18n.T(i18n.En, "extension-identity.recording_off")) {
		t.Fatalf("the preview with recording off by default: %d %v", code, out)
	}
	if sw := m.saved(); len(sw.Enabled) != 0 {
		t.Fatalf("the refused preview changed the switch: %+v", sw)
	}
	m.absent("off by default")
}

// An owner goes back to the earlier writer: the extension is stopped and stays off, and the recordings it wrote are
// still listed, opened and found, by the assistant's own routes.
func TestRecordingsStayReadableAfterGoingBackToTheEarlierWriter(t *testing.T) {
	if !meetingbook.RecordingCompiled() {
		t.Skip("this build has no built-in recording program")
	}
	m := newMarketRecording(t, nil)
	m.save(db.ModuleSwitch{Enabled: []string{"recording"}})
	m.restart()
	m.answers("the default writer")
	if code, out := m.call("PUT", "/api/v1/recordings/"+marketMeeting, fmt.Sprintf(`{"revision":2,"started_at":%q,"duration":2,"language":"en-US",
		"device":"phone","title":"Quarterly walrus budget","bookmarks":[],"segments":[{"start":0,"end":2,"text":"the walrus budget is approved"}],
		"complete":true,"kind":"meeting","room":{"attendance":"off"},"private":false,"timeline":{"roles":[],"speaking":[]}}`,
		time.Now().UTC().Format(time.RFC3339))); code != http.StatusOK {
		t.Fatalf("the finished recording: %d %v", code, out)
	}
	const toLegacy = `{"extension_ids":["recording"],"recording_writer":"legacy"}`
	if code, out := m.call("POST", "/api/v1/extensions/-/drain?manager=m2", toLegacy); code != http.StatusBadRequest {
		t.Fatalf("a switch for another manager: %d %v", code, out)
	}
	var out map[string]any
	for deadline := time.Now().Add(30 * time.Second); out["recording_trial"] == nil; { // refused while its minutes are written
		if time.Now().After(deadline) {
			t.Fatalf("the switch: %v", out)
		}
		_, out = m.call("POST", "/api/v1/extensions/-/drain?manager="+assistantwire.AssistantID, toLegacy)
	}
	if code, out := m.upload(); code != http.StatusServiceUnavailable {
		t.Fatalf("an upload before the restart: %d %v, want 503", code, out)
	}
	<-m.restarts
	readable := func(when string) {
		t.Helper()
		m.resident(when, http.StatusOK)
		if code, out := m.call("GET", "/api/v1/kb/recordings/"+marketMeeting, ""); code != http.StatusOK || !strings.Contains(fmt.Sprint(out), "walrus") {
			t.Fatalf("%s: opening it: %d %v", when, code, out)
		}
		for _, path := range []string{"/api/v1/kb/recordings", "/api/v1/kb-search?q=walrus"} {
			if code, out := m.call("GET", path, ""); code != http.StatusOK || !strings.Contains(fmt.Sprint(out), marketMeeting) {
				t.Fatalf("%s: GET %s: %d %v", when, path, code, out)
			}
		}
	}
	readable("before the restart")
	m.restart()
	readable("after the restart")
	if code, out := m.call("PUT", "/api/v1/extensions/recording/-/enabled", `{"enabled":true}`); code == http.StatusOK {
		t.Fatalf("the extension was switched on beside the earlier writer: %v", out)
	}
	if m.svc.RecordingRuntime().Ready() {
		t.Fatal("the recording extension opened recording")
	}
}
