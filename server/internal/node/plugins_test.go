package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// runTestPlugin is the test binary as a plugin's program on a computer (NODE_TEST_PLUGIN, from TestMain):
// demo.echo, demo.secrets (what initialize brought), demo.env; "broken" exits at once.
func runTestPlugin(mode string) {
	if mode == "broken" {
		exitNodeTest(3)
	}
	if mode == "http" { // no protocol: HTTP on its socket (/health for the host, / for a relayed request)
		ln, err := net.Listen("unix", os.Getenv("PERSONA_PLUGIN_SOCKET"))
		if err != nil {
			exitNodeTest(4)
		}
		_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("notes on " + r.URL.Path)) }))
		exitNodeTest(0)
	}
	if mode == "imessage" { // the installed package taking over the built-in imessage program (plugins_handoff_test.go)
		publicID := os.Getenv("PERSONA_PLUGIN_ID")
		if publicID == "" {
			publicID = imessagewire.ID
		}
		_ = serve.Serve(context.Background(), os.Stdin, os.Stdout, serve.Program{
			ID:      publicID,
			Version: os.Getenv("NODE_TEST_VERSION"),
			Init: func(_ context.Context, _ extension.InitializeParams, h *serve.Hub) (map[string]any, error) {
				_ = h.Notify("imessage.ready", map[string]string{"id": publicID})
				return nil, nil
			},
			Namespaces: map[string]serve.Handler{"connector": func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				switch method {
				case "list": // the package's connector row, distinct from the built-in's empty list
					return map[string]any{"connectors": []map[string]any{{"id": imessagewire.ID, "status": "ok", "via": "launchd"}}}, nil
				case "older": // a coded failure the host must pass through unchanged
					return nil, &rpc.Error{Code: "no_permission", Message: "no permission to read the Messages data"}
				}
				return nil, serve.UnknownMethod("connector." + method)
			}},
		})
		exitNodeTest(0)
	}
	var init extension.InitializeParams
	publicID := os.Getenv("PERSONA_PLUGIN_ID")
	if publicID == "" {
		publicID = "notes"
	}
	_ = serve.Serve(context.Background(), os.Stdin, os.Stdout, serve.Program{ID: publicID, Version: os.Getenv("NODE_TEST_VERSION"),
		Init: func(_ context.Context, p extension.InitializeParams, h *serve.Hub) (map[string]any, error) {
			init = p
			_ = h.Notify("notes.ready", map[string]string{"dir": p.Extension.Dir})
			return nil, nil
		},
		Namespaces: map[string]serve.Handler{"demo": func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "echo":
				return params, nil
			case "secrets":
				return init.Secrets, nil
			case "env":
				// Only presence booleans leave the child: never the concrete privacy program path.
				return map[string]string{
					"data":              os.Getenv("PERSONA_PLUGIN_DATA"),
					"hub":               os.Getenv("PERSONA_HUB_TOKEN"),
					"mode":              os.Getenv("NODE_TEST_PLUGIN"),
					"pid":               strconv.Itoa(os.Getpid()),
					"privacyProgramSet": strconv.FormatBool(os.Getenv("PERSONA_NODE_PRIVACY_PROGRAM") != ""),
					"privacyViaSet":     strconv.FormatBool(os.Getenv("PERSONA_NODE_VIA") != ""),
				}, nil
			}
			return nil, nil
		}}})
	exitNodeTest(0)
}

// pluginEventWriter reads the connection's JSON-lines event frames and records them in the same
// "event params" form the old direct notify closure did.
type pluginEventWriter struct {
	mu     *sync.Mutex
	buf    []byte
	events *[]string
}

func (w *pluginEventWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		line := w.buf[:i]
		w.buf = w.buf[i+1:]
		var msg struct {
			Event  string          `json:"event"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &msg) == nil && msg.Event != "" {
			*w.events = append(*w.events, msg.Event+" "+string(msg.Params))
		}
	}
	return len(p), nil
}

// pluginTestNode is a node with its own directory, its hub connection events kept and read one per line.
func pluginTestNode(t *testing.T) (*Node, func() string) {
	t.Helper()
	// Not t.TempDir(): a program's socket, <home>/.persona/node-plugins/<id>/run.sock, must fit sun_path, which is
	// 104 bytes on macOS, where $TMPDIR alone is about 49 and t.TempDir() adds the test's name (#2278).
	home, err := os.MkdirTemp("/tmp", "np")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	n := &Node{home: home, logger: log.New(os.Stderr, "", 0)}
	n.dir = filepath.Join(n.home, ".persona")
	var (
		eventsMu sync.Mutex
		events   []string
	)
	n.peer = rpc.New("test", &pluginEventWriter{mu: &eventsMu, events: &events})
	t.Cleanup(func() {
		_, _ = n.handle(context.Background(), "plugin.node.stop", json.RawMessage(`{"id":"notes"}`))
	})
	return n, func() string {
		eventsMu.Lock()
		defer eventsMu.Unlock()
		return strings.Join(events, "\n")
	}
}

// testPackage is a plugin package for this test's program, as the hub sends it: a script that runs the test binary.
func testPackage(t *testing.T, version string) (proto.PluginNodeProgram, []byte) {
	t.Helper()
	root := t.TempDir()
	bin, _ := os.Executable()
	_ = os.MkdirAll(filepath.Join(root, "node"), 0o755)
	fakeexe.Write(t, filepath.Join(root, "node", "helper"), "#!/bin/sh\nexec "+shellQuote(bin)+" \"$@\"\n") // helper.exe on Windows (#32726)
	_ = os.WriteFile(filepath.Join(root, "README"), []byte("notes "+version), 0o644)
	m := &extension.Manifest{ID: "notes", Node: &extension.NodeRuntime{Command: extension.Command{ByPlatform: map[string]string{
		"darwin-arm64": "node/helper", "darwin-amd64": "node/helper", "linux-amd64": "node/helper",
	}}}}
	var buf bytes.Buffer
	if err := extension.NodePackage(m, root, "linux-amd64", &buf); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return proto.PluginNodeProgram{ID: "notes", Version: version, Digest: hex.EncodeToString(sum[:])}, buf.Bytes()
}

func put(t *testing.T, n *Node, prog proto.PluginNodeProgram, pkg []byte) error {
	t.Helper()
	begun, err := pluginCall(t, n, "plugin.node.put.begin", proto.PluginNodePutBegin{PluginNodeProgram: prog, Size: int64(len(pkg))})
	if err != nil {
		return err
	}
	id := begun.(map[string]string)["upload_id"]
	for off := 0; off < len(pkg); off += 1000 {
		end := min(off+1000, len(pkg))
		if _, err := pluginCall(t, n, "plugin.node.put.chunk", proto.PluginNodePutChunk{UploadID: proto.PluginNodeUploadID(id), Offset: int64(off), Data: pkg[off:end]}); err != nil {
			return err
		}
	}
	_, err = pluginCall(t, n, "plugin.node.put.commit", map[string]string{"upload_id": id})
	return err
}

func startParams(version, mode string) proto.PluginNodeStart {
	init, _ := json.Marshal(extension.InitializeParams{Extension: extension.ExtensionInfo{ID: "notes", Version: version}, Secrets: map[string]string{"api_key": "k-1"}})
	return proto.PluginNodeStart{ID: "notes", Name: "Notes", Version: version, Command: "node/helper", RPC: true, Keep: extension.KeepLease,
		LeaseSeconds: 1800, Env: map[string]string{"NODE_TEST_PLUGIN": mode, "NODE_TEST_VERSION": version, "PERSONA_HUB_TOKEN": "no"}, Init: proto.PluginNodeInitPayload(init)}
}

func pluginCall(t *testing.T, n *Node, method string, params any) (any, error) {
	t.Helper()
	b, _ := json.Marshal(params)
	return n.handle(context.Background(), method, b)
}

func pluginStatus(t *testing.T, n *Node) proto.PluginNodeStates {
	t.Helper()
	res, err := pluginCall(t, n, "plugin.node.status", nil)
	if err != nil {
		t.Fatal(err)
	}
	return res.(proto.PluginNodeStates)
}

// A package arrives in chunks and is checked; the program starts with its secrets in initialize, answers calls,
// tells the hub its events; the same start again changes nothing; it stops when the hub's lease runs out.
func TestPluginProgramOnThisComputer(t *testing.T) {
	n, events := pluginTestNode(t)
	call := func(method string, params any) any {
		t.Helper()
		out, err := pluginCall(t, n, method, params)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return out
	}
	prog, pkg := testPackage(t, "1.0.0")

	if call("plugin.node.have", prog).(proto.PluginNodeHave).Have {
		t.Fatal("has it before it came")
	}
	bad := prog
	bad.Digest = strings.Repeat("0", 64)
	if err := put(t, n, bad, pkg); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("a package that is not the one said: %v", err)
	}
	if err := put(t, n, prog, pkg); err != nil {
		t.Fatal(err)
	}
	if !call("plugin.node.have", prog).(proto.PluginNodeHave).Have {
		t.Fatal("no package after it came")
	}
	if _, err := os.Stat(filepath.Join(n.dir, program.DirName, "notes", "1.0.0", "README")); err != nil {
		t.Fatal(err)
	}

	again := startParams("1.0.0", "rpc")
	if st := call("plugin.node.start", again).(proto.PluginNodeState); st.State != "running" {
		t.Fatalf("%+v", st)
	}
	out := call("plugin.node.call", proto.PluginNodeCall{ID: "notes", Method: "demo.secrets"})
	if !strings.Contains(string(out.(json.RawMessage)), `"api_key":"k-1"`) {
		t.Fatalf("secrets: %s", out)
	}
	out = call("plugin.node.call", proto.PluginNodeCall{ID: "notes", Method: "demo.env"})
	var env map[string]string
	_ = json.Unmarshal(out.(json.RawMessage), &env)
	if env["hub"] != "" || env["data"] != filepath.Join(n.dir, program.DirName, "notes", "data") || env["mode"] != "rpc" {
		t.Fatalf("no hub token, its data directory, its own variables: %v", env)
	}
	waitFor(t, "the program's event", func() bool {
		return strings.Contains(events(), `plugin.node.event {"id":"notes","event":"notes.ready"`)
	})

	// The same start (a shorter lease) leaves it running: the same process, observed through its own receipt.
	again.LeaseSeconds = 2
	pidBefore := env["pid"]
	if pidBefore == "" {
		t.Fatal("the program's first demo.env receipt has no pid")
	}
	call("plugin.node.start", again)
	out = call("plugin.node.call", proto.PluginNodeCall{ID: "notes", Method: "demo.env"})
	var renewedEnv map[string]string
	_ = json.Unmarshal(out.(json.RawMessage), &renewedEnv)
	if renewedEnv["pid"] != pidBefore {
		t.Fatal("restarted for a renewal")
	}

	// At the deadline the run is expired; status and calls reap it.
	waitFor(t, "the lease to expire", func() bool {
		st := pluginStatus(t, n)
		return len(st.Programs) == 1 && st.Programs[0].State == program.StateLeaseExpired
	})
	renew := proto.PluginNodeRenew{IDs: []proto.PluginNodeExtensionID{"notes"}, LeaseSeconds: 1800}
	call("plugin.node.renew", renew)
	if st := pluginStatus(t, n).Programs; len(st) != 1 || st[0].State != program.StateLeaseExpired {
		t.Fatalf("status after renew: %+v", st)
	}
	if _, err := pluginCall(t, n, "plugin.node.call", proto.PluginNodeCall{ID: "notes", Method: "demo.echo"}); err == nil {
		t.Fatal("a call to a stopped program")
	}
	// Only a fresh start recovers it. A delayed renew after withdrawal cannot.
	if st := call("plugin.node.start", again).(proto.PluginNodeState); st.State != "running" {
		t.Fatalf("%+v", st)
	}
	call("plugin.node.sync", proto.PluginNodeSync{Installed: []string{"notes"}})
	call("plugin.node.renew", renew)
	if st := pluginStatus(t, n).Programs; len(st) != 0 {
		t.Fatalf("late renew after withdrawal: %+v", st)
	}
}

// An upgrade that does not come up falls back to the version before it; sync stops and removes what should not run,
// keeping one version back, and the data of a plugin still installed.
func TestPluginProgramUpgradeRollbackAndSync(t *testing.T) {
	n, _ := pluginTestNode(t)
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		prog, pkg := testPackage(t, v)
		if err := put(t, n, prog, pkg); err != nil {
			t.Fatal(err)
		}
	}
	if res, _ := pluginCall(t, n, "plugin.node.start", startParams("1.1.0", "rpc")); res.(proto.PluginNodeState).State != "running" {
		t.Fatalf("%+v", res)
	}
	_, err := pluginCall(t, n, "plugin.node.start", startParams("2.0.0", "broken"))
	if err == nil || !strings.Contains(err.Error(), "退回了 1.1.0") {
		t.Fatalf("a version that does not come up: %v", err)
	}
	st := pluginStatus(t, n).Programs
	if len(st) != 1 || st[0].Version != "1.1.0" {
		t.Fatalf("back on 1.1.0: %+v", st)
	}
	if _, err := pluginCall(t, n, "plugin.node.call", proto.PluginNodeCall{ID: "notes", Method: "demo.echo", Params: proto.PluginNodeCallParams(`"hi"`)}); err != nil {
		t.Fatal(err)
	}

	// Should run: 2.0.0's version (as the hub says); 1.1.0 stays as the one to fall back to, 1.0.0 goes.
	_ = os.WriteFile(filepath.Join(n.dir, program.DirName, "notes", "data", "kept"), []byte("x"), 0o600)
	pluginCall(t, n, "plugin.node.sync", proto.PluginNodeSync{Programs: []proto.PluginNodeProgram{{ID: "notes", Version: "2.0.0"}}, Installed: []string{"notes"}})
	if st := pluginStatus(t, n).Programs; len(st) != 0 {
		t.Fatalf("1.1.0 runs on though the hub wants 2.0.0: %+v", st)
	}
	for v, want := range map[string]bool{"1.0.0": false, "1.1.0": true, "2.0.0": true} {
		if _, err := os.Stat(filepath.Join(n.dir, program.DirName, "notes", v)); (err == nil) != want {
			t.Errorf("version %s there: %v", v, err == nil)
		}
	}
	// Switched off here, still installed: packages go, data stays; not installed any more: all of it goes.
	pluginCall(t, n, "plugin.node.sync", proto.PluginNodeSync{Programs: []proto.PluginNodeProgram{}, Installed: []string{"notes"}})
	if _, err := os.Stat(filepath.Join(n.dir, program.DirName, "notes", "data", "kept")); err != nil {
		t.Fatal("the data of a plugin still installed:", err)
	}
	if _, err := os.Stat(filepath.Join(n.dir, program.DirName, "notes", "2.0.0")); err == nil {
		t.Fatal("a package of a plugin switched off here")
	}
	pluginCall(t, n, "plugin.node.sync", proto.PluginNodeSync{Programs: []proto.PluginNodeProgram{}, Installed: []string{}})
	if _, err := os.Stat(filepath.Join(n.dir, program.DirName, "notes")); err == nil {
		t.Fatal("a plugin not installed any more left something")
	}
}

// On the hub's machine the node shares the persona dir with the hub (#1933): its sync leaves the hub's plugins/ alone
// (installed/, data/, staging/, markets/, node-packages/, the sockets, and what a #1921 node left there), and in its
// own directory removes only what it made: not a directory without its mark, nor one named as the hub's.
func TestPluginSyncLeavesTheHubsPluginsAlone(t *testing.T) {
	n, _ := pluginTestNode(t)
	hubs := []string{
		"plugins/installed/example-chat/0.5.2/persona-plugin.json",
		"plugins/installed/example-notes/0.1.2/bin/example-notes-linux-amd64",
		"plugins/data/example-chat/cache",
		"plugins/staging/0123456789ab/pkg/persona-plugin.json",
		"plugins/markets/0123456789/persona-extensions.json",
		"plugins/node-packages/notes/1.0.0-linux-amd64.tgz",
		"plugins/example-chat.sock",
		"plugins/notes/1.0.0/.persona-digest",   // a #1921 node's package, where it put them
		program.DirName + "/stray/1.0.0/README", // made by something else: no mark
		program.DirName + "/installed/.persona-node",
	}
	for _, f := range hubs {
		p := filepath.Join(n.dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prog, pkg := testPackage(t, "1.0.0")
	if err := put(t, n, prog, pkg); err != nil {
		t.Fatal(err)
	}
	if res, _ := pluginCall(t, n, "plugin.node.start", startParams("1.0.0", "rpc")); res.(proto.PluginNodeState).State != "running" {
		t.Fatalf("%+v", res)
	}
	if _, err := os.Stat(filepath.Join(n.dir, program.DirName, "notes", ".persona-node")); err != nil {
		t.Fatal("the node's own directory is not marked:", err)
	}
	for _, installed := range [][]string{{"notes", "example-chat"}, {}} { // switched off here, then uninstalled
		pluginCall(t, n, "plugin.node.sync", proto.PluginNodeSync{Programs: []proto.PluginNodeProgram{}, Installed: installed})
	}
	for _, f := range hubs {
		if _, err := os.Stat(filepath.Join(n.dir, filepath.FromSlash(f))); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(n.dir, program.DirName, "notes")); err == nil {
		t.Fatal("the node's own plugin, uninstalled, stayed")
	}
}

// What the hub may not say: a start without the package, a bad keep, a command out of the package, a bad id.
func TestPluginProgramRefuses(t *testing.T) {
	n, _ := pluginTestNode(t)
	if res, _ := pluginCall(t, n, "plugin.node.start", startParams("1.0.0", "rpc")); res.(proto.PluginNodeState).State != program.StateMissing {
		t.Fatalf("no package: %+v", res)
	}
	prog, pkg := testPackage(t, "1.0.0")
	if err := put(t, n, prog, pkg); err != nil {
		t.Fatal(err)
	}
	s := startParams("1.0.0", "rpc")
	s.Keep = "forever"
	if _, err := pluginCall(t, n, "plugin.node.start", s); err == nil {
		t.Fatal("keep forever")
	}
	s = startParams("1.0.0", "rpc")
	s.Command = "../../../bin/sh"
	if res, _ := pluginCall(t, n, "plugin.node.start", s); res.(proto.PluginNodeState).State != "error" {
		t.Fatalf("a command outside the package: %+v", res)
	}
	if err := put(t, n, proto.PluginNodeProgram{ID: "../x", Version: "1.0.0", Digest: prog.Digest}, pkg); err == nil {
		t.Fatal("an id out of the plugins' directory")
	}
}

// The hub's relay reaches a program serving HTTP here: plugin.node.dial opens a stream to its socket; a program
// without http, or none running, is refused.
func TestPluginProgramDial(t *testing.T) {
	n, _ := pluginTestNode(t)
	var sent []string
	n.streams = streams.New(func(event string, _ any) error { sent = append(sent, event); return nil })
	prog, pkg := testPackage(t, "1.0.0")
	if err := put(t, n, prog, pkg); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginCall(t, n, "plugin.node.dial", map[string]string{"id": "s1", "plugin": "notes"}); err == nil {
		t.Fatal("dialed a program not running")
	}
	s := startParams("1.0.0", "http")
	s.RPC, s.HTTP = false, true
	if res, err := pluginCall(t, n, "plugin.node.start", s); err != nil || res.(proto.PluginNodeState).State != "running" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := pluginCall(t, n, "plugin.node.dial", map[string]string{"id": "s1", "plugin": "notes"}); err != nil {
		t.Fatal(err)
	}
	if n.streams.Len() != 1 {
		t.Fatal("no stream open")
	}
	n.streams.CloseAll()
	rpcOnly := startParams("1.0.0", "rpc")
	if _, err := pluginCall(t, n, "plugin.node.start", rpcOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginCall(t, n, "plugin.node.dial", map[string]string{"id": "s2", "plugin": "notes"}); err == nil {
		t.Fatal("dialed a program that serves no HTTP")
	}
}
