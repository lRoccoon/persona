package program

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv("NODE_TEST_PLUGIN"); mode != "" { // the test binary as a plugin's program (this file's tests)
		runTestPlugin(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type testBuiltins struct{}

func (testBuiltins) Call(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}
func (testBuiltins) Privacy() (string, string) { return "", "" }

// testHost is a host with its own short node directory and recorded events.
func testHost(t *testing.T) (*Host, func() string) {
	t.Helper()
	// Not t.TempDir(): a program's socket, <home>/.persona/node-plugins/<id>/run.sock, must fit sun_path.
	home, err := os.MkdirTemp("/tmp", "np")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	dir := filepath.Join(home, ".persona")
	h := Acquire(dir, t.Logf, nil, testBuiltins{})
	var (
		eventsMu sync.Mutex
		events   []string
	)
	h.mu.Lock()
	h.notify = func(event string, params any) {
		b, _ := json.Marshal(params)
		eventsMu.Lock()
		events = append(events, event+" "+string(b))
		eventsMu.Unlock()
	}
	h.mu.Unlock()
	return h, func() string {
		eventsMu.Lock()
		defer eventsMu.Unlock()
		return strings.Join(events, "\n")
	}
}

func pluginCall(t *testing.T, h *Host, method string, params any) (any, error) {
	t.Helper()
	b, _ := json.Marshal(params)
	return h.Handle(context.Background(), method, b, nil)
}

// testPackage is a plugin package for this test's program, as the hub sends it: a script that runs the test binary.
func testPackage(t *testing.T, version string) (proto.PluginNodeProgram, []byte) {
	t.Helper()
	root := t.TempDir()
	bin, _ := os.Executable()
	_ = os.MkdirAll(filepath.Join(root, "node"), 0o755)
	fakeexe.Write(t, filepath.Join(root, "node", "helper"), "#!/bin/sh\nexec "+osproc.ShellQuote(bin)+" \"$@\"\n") // helper.exe on Windows (#32726)
	_ = os.WriteFile(filepath.Join(root, "README"), []byte("notes "+version), 0o644)
	m := &extension.Manifest{ID: "notes", Node: &extension.NodeRuntime{Command: extension.Command{ByPlatform: map[string]string{"darwin-arm64": "node/helper", "linux-amd64": "node/helper"}}}}
	var buf bytes.Buffer
	if err := extension.NodePackage(m, root, "linux-amd64", &buf); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return proto.PluginNodeProgram{ID: "notes", Version: version, Digest: hex.EncodeToString(sum[:])}, buf.Bytes()
}

func put(t *testing.T, h *Host, prog proto.PluginNodeProgram, pkg []byte) error {
	t.Helper()
	begun, err := pluginCall(t, h, "plugin.node.put.begin", proto.PluginNodePutBegin{PluginNodeProgram: prog, Size: int64(len(pkg))})
	if err != nil {
		return err
	}
	id := begun.(map[string]string)["upload_id"]
	for off := 0; off < len(pkg); off += 1000 {
		end := min(off+1000, len(pkg))
		if _, err := pluginCall(t, h, "plugin.node.put.chunk", proto.PluginNodePutChunk{UploadID: proto.PluginNodeUploadID(id), Offset: int64(off), Data: pkg[off:end]}); err != nil {
			return err
		}
	}
	_, err = pluginCall(t, h, "plugin.node.put.commit", map[string]string{"upload_id": id})
	return err
}

func startParams(version, mode string) proto.PluginNodeStart {
	init, _ := json.Marshal(extension.InitializeParams{Extension: extension.ExtensionInfo{ID: "notes", Version: version}, Secrets: map[string]string{"api_key": "k-1"}})
	return proto.PluginNodeStart{ID: "notes", Name: "Notes", Version: version, Command: "node/helper", RPC: true, Keep: extension.KeepLease,
		LeaseSeconds: 1800, Env: map[string]string{"NODE_TEST_PLUGIN": mode, "NODE_TEST_VERSION": version, "PERSONA_HUB_TOKEN": "no"}, Init: proto.PluginNodeInitPayload(init)}
}

func waitWithin(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond) // sleep-ok: deadline-bounded poll for a spawned plugin program's ready state, which exposes no signal channel
	}
}

// runTestPlugin is the test binary as a plugin's program (NODE_TEST_PLUGIN, from TestMain): demo.env for the
// identity/lease tests and "imessage" serving the hand-off race test.
func runTestPlugin(mode string) {
	if mode == "imessage" {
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
				if method == "list" {
					return map[string]any{"connectors": []map[string]any{{"id": imessagewire.ID, "status": "ok", "via": "launchd"}}}, nil
				}
				return nil, serve.UnknownMethod("connector." + method)
			}},
		})
		os.Exit(0)
	}
	publicID := os.Getenv("PERSONA_PLUGIN_ID")
	if publicID == "" {
		publicID = "notes"
	}
	_ = serve.Serve(context.Background(), os.Stdin, os.Stdout, serve.Program{ID: publicID, Version: os.Getenv("NODE_TEST_VERSION"),
		Init: func(_ context.Context, p extension.InitializeParams, h *serve.Hub) (map[string]any, error) {
			_ = h.Notify("notes.ready", map[string]string{"dir": p.Extension.Dir})
			return nil, nil
		},
		Namespaces: map[string]serve.Handler{"demo": func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "env" {
				return map[string]string{"data": os.Getenv("PERSONA_PLUGIN_DATA"), "hub": os.Getenv("PERSONA_HUB_TOKEN"), "mode": os.Getenv("NODE_TEST_PLUGIN")}, nil
			}
			return nil, nil
		}}})
	os.Exit(0)
}
