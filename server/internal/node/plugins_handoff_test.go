package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// handoffPackage builds testPackage under the imessage id; the start names id and command, so only the program id changes.
func handoffPackage(t *testing.T, version string) (proto.PluginNodeProgram, []byte) {
	t.Helper()
	prog, pkg := testPackage(t, version)
	prog.ID = imessagewire.ID
	return prog, pkg
}

// handoffStart is startParams for the imessage id running the fake connector mode.
func handoffStart(version, mode string) proto.PluginNodeStart {
	s := startParams(version, mode)
	s.ID = imessagewire.ID
	s.Name = "Messages"
	return s
}

// handoffCall invokes plugin.node.call for imessage and returns the answer's raw JSON.
func handoffCall(t *testing.T, n *Node, method string, params json.RawMessage) (json.RawMessage, error) {
	t.Helper()
	res, err := pluginCall(t, n, "plugin.node.call", proto.PluginNodeCall{
		ID:     imessagewire.ID,
		Method: method,
		Params: proto.PluginNodeCallParams(params),
	})
	if err != nil {
		return nil, err
	}
	raw, ok := res.(json.RawMessage)
	if !ok {
		b, _ := json.Marshal(res)
		return b, nil
	}
	return raw, nil
}

// packageConnectorList asserts the fake package's one running Messages connector and returns its row.
func packageConnectorList(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var got struct {
		Connectors []map[string]any `json:"connectors"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("package connector.list answer %s: %v", raw, err)
	}
	if len(got.Connectors) != 1 {
		t.Fatalf("package connector.list %s", raw)
	}
	c := got.Connectors[0]
	if c["id"] != imessagewire.ID || c["status"] != "ok" || c["via"] != "launchd" {
		t.Fatalf("package connector row %v", c)
	}
	return c
}

// TestPluginIMessageHandoff covers package takeover while its lease is live, built-in fallback, RPC codes and legacy routing.
func TestPluginIMessageHandoff(t *testing.T) {
	n, events := pluginTestNode(t)
	t.Cleanup(func() {
		_, _ = pluginCall(t, n, "plugin.node.stop", map[string]string{"id": imessagewire.ID})
	})

	// A trimmed node can accept a lease without advertising a local reader.
	info := n.info(context.Background())
	if !slices.Equal(info.BuiltinHandoffs, []string{imessagewire.ID}) {
		t.Fatalf("builtin_handoffs %v", info.BuiltinHandoffs)
	}
	if !slices.Equal(info.BuiltinPrograms, builtinProgramsInfo()) {
		t.Fatalf("builtin_programs %v != builtinProgramsInfo() %v", info.BuiltinPrograms, builtinProgramsInfo())
	}
	res, err := pluginCall(t, n, "node.info", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	infoJSON, _ := json.Marshal(res)
	var infoMap map[string]any
	if err := json.Unmarshal(infoJSON, &infoMap); err != nil {
		t.Fatal(err)
	}
	if got, _ := infoMap["builtin_handoffs"].([]any); !slices.Equal(got, []any{imessagewire.ID}) {
		t.Fatalf("node.info JSON builtin_handoffs %v (%s)", infoMap["builtin_handoffs"], infoJSON)
	}
	if _, ok := infoMap["builtin_programs"].([]any); !ok {
		t.Fatalf("builtin_programs absent from node.info JSON: %s", infoJSON)
	}

	// (b) the hand-off id can be started as a package; the other built-in ids stay refused.
	for _, id := range []string{"cua", "ego", "iphone"} {
		s := proto.PluginNodeStart{ID: proto.PluginNodeExtensionID(id), Version: "1.0.0", Command: "x", RPC: true, Keep: extension.KeepLease}
		if _, err := pluginCall(t, n, "plugin.node.start", s); err == nil || !strings.Contains(err.Error(), "built into personad") {
			t.Errorf("start %s: %v", id, err)
		}
	}
	prog, pkg := handoffPackage(t, "1.0.0")
	if err := put(t, n, prog, pkg); err != nil {
		t.Fatal(err)
	}
	startRes, err := pluginCall(t, n, "plugin.node.start", handoffStart("1.0.0", "imessage"))
	if err != nil {
		t.Fatal(err)
	}
	if st := startRes.(proto.PluginNodeState); st.State != "running" {
		t.Fatalf("imessage package start: %+v", st)
	}
	waitFor(t, "the hand-off package's ready event", func() bool {
		return strings.Contains(events(), `plugin.node.event {"id":"imessage","event":"imessage.ready"`)
	})

	// (c) plugin.node.call {id: imessage, connector.list} answers from the running package.
	raw, err := handoffCall(t, n, "connector.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	packageConnectorList(t, raw)

	// (e) a coded RPC error from the package reaches the caller as the same *rpc.Error code.
	_, err = handoffCall(t, n, "connector.older", json.RawMessage(`{"id":"imessage"}`))
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != "no_permission" {
		t.Fatalf("connector.older error: %T %v", err, err)
	}

	// (f) the legacy direct connector.list follows the same routing, inside the existing connector.* branch.
	legacyRes, err := pluginCall(t, n, "connector.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	legacyRaw, _ := json.Marshal(legacyRes)
	packageConnectorList(t, legacyRaw)
	_, err = pluginCall(t, n, "connector.older", map[string]any{"id": imessagewire.ID})
	if !errors.As(err, &rpcErr) || rpcErr.Code != "no_permission" {
		t.Fatalf("legacy connector.older error: %T %v", err, err)
	}

	// (d1) plugin.node.sync without the package stops it; the built-in answers again. On this Linux test build the
	// built-in reader (when linked) reports no Mac connectors, exactly like a build without the module.
	if _, err := pluginCall(t, n, "plugin.node.sync", proto.PluginNodeSync{Programs: []proto.PluginNodeProgram{}, Installed: []string{}}); err != nil {
		t.Fatal(err)
	}
	raw, err = handoffCall(t, n, "connector.list", nil)
	if err != nil {
		t.Fatalf("built-in after sync: %v", err)
	}
	if strings.Contains(string(raw), `"via":"launchd"`) {
		t.Fatalf("the package still answers after sync: %s", raw)
	}
	if string(raw) != `{"connectors":[]}` {
		t.Fatalf("built-in answer after sync: %s", raw)
	}
	legacyRes, err = pluginCall(t, n, "connector.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	legacyRaw, _ = json.Marshal(legacyRes)
	if string(legacyRaw) != `{"connectors":[]}` {
		t.Fatalf("legacy built-in answer after sync: %s", legacyRaw)
	}

	// The hub sends the package again and starts it; lease expiry then hands back to the built-in as well. The
	// empty sync above removed the package directory (the id was not in Installed), so the package is put again.
	if err := put(t, n, prog, pkg); err != nil {
		t.Fatal(err)
	}
	restart := handoffStart("1.0.0", "imessage") // keep the default long lease while the process comes up
	if startRes, err := pluginCall(t, n, "plugin.node.start", restart); err != nil {
		t.Fatal(err)
	} else if st := startRes.(proto.PluginNodeState); st.State != "running" {
		t.Fatalf("imessage package restart: %+v", st)
	}
	if raw, err := handoffCall(t, n, "connector.list", nil); err != nil {
		t.Fatal(err)
	} else {
		packageConnectorList(t, raw)
	}
	// Only shorten the lease after takeover is confirmed, so a loaded host cannot expire the run during startup.
	if _, err := pluginCall(t, n, "plugin.node.renew", proto.PluginNodeRenew{
		IDs: []proto.PluginNodeExtensionID{imessagewire.ID}, LeaseSeconds: 2,
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the package lease to expire", func() bool {
		st := pluginStatus(t, n)
		return len(st.Programs) == 1 && st.Programs[0].State == program.StateLeaseExpired
	})
	raw, err = handoffCall(t, n, "connector.list", nil)
	if err != nil {
		t.Fatalf("built-in after lease expiry: %v", err)
	}
	if string(raw) != `{"connectors":[]}` {
		t.Fatalf("built-in answer after lease expiry: %s", raw)
	}
}
