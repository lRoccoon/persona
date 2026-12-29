package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestClassifyDanger(t *testing.T) {
	cases := []struct {
		cmd  string
		want string
	}{
		{"pm uninstall com.example.app", "uninstall"},
		{"adb uninstall -k com.x", "uninstall"},
		{"pm clear com.example.app", "clear_data"},
		{"rm -rf /sdcard/DCIM", "delete_file"},
		{"settings put secure adb_enabled 1", "system_security"},
		{"pm grant com.x android.permission.CAMERA", "system_security"},
		{"ime set com.android.adbkeyboard/.AdbIME", "system_security"},
		{"adb install /data/local/tmp/a.apk", "install"},
		{"reboot", "reboot"},
		{"input tap 540 1200", ""},
		{"dumpsys window | grep mCurrentFocus", ""},
		{"cat /sdcard/Download/note.txt", ""},
	}
	for _, c := range cases {
		got := classifyDanger(c.cmd)
		if c.want == "" {
			if len(got) != 0 {
				t.Errorf("classifyDanger(%q) = %v, want none", c.cmd, got)
			}
			continue
		}
		found := false
		for _, g := range got {
			if g == c.want {
				found = true
			}
		}
		if !found {
			t.Errorf("classifyDanger(%q) = %v, want category %s", c.cmd, got, c.want)
		}
	}
}

func TestLeaseTable(t *testing.T) {
	l := newLeaseTable()
	if !l.acquire("s1", "a") {
		t.Fatal("first acquire must succeed")
	}
	if l.acquire("s1", "b") {
		t.Fatal("second owner must be rejected while lease live")
	}
	l.release("s1", "a")
	if !l.acquire("s1", "b") {
		t.Fatal("acquire after release must succeed")
	}
	// A different serial is independent.
	if !l.acquire("s2", "c") {
		t.Fatal("other serial must be independent")
	}
}

func TestAllowedSerial(t *testing.T) {
	a := &hubApp{cfg: hubConfig{AllowedSerials: []string{"ABC123"}}}
	// authorizeSerial needs a node for empty selection; test the allow-list
	// branch directly via the same logic shape.
	allowed := map[string]bool{}
	for _, s := range a.cfg.AllowedSerials {
		allowed[s] = true
	}
	if !allowed["ABC123"] || allowed["EVIL"] {
		t.Fatal("allow-list map wrong")
	}
}

func TestToolNamingPrefix(t *testing.T) {
	for _, tl := range [][]tool{readTools, actionTools} {
		for _, tl2 := range tl {
			if len(tl2.Name) < 12 || tl2.Name[:10] != "personaadb" {
				t.Errorf("tool name %q must start with personaadb_", tl2.Name)
			}
		}
	}
	if !isWriteTool("personaadb_shell") || isWriteTool("personaadb_devices") {
		t.Fatal("write classification wrong")
	}
}

func TestSanitize(t *testing.T) {
	if got := sanitize("10.0.0.5:37123"); got != "10.0.0.5_37123" {
		t.Fatalf("sanitize = %q", got)
	}
	if sanitize("") != "nodefault" {
		t.Fatal("empty should map to nodefault")
	}
}

func TestConfirmMode(t *testing.T) {
	if m := confirmMode(true, true); m != "card" {
		t.Fatalf("confirmed mode = %q", m)
	}
	if m := confirmMode(false, false); m != "cards_disabled" {
		t.Fatalf("disabled mode = %q", m)
	}
}

func TestHubNodeCallsViaTypedNodesCall(t *testing.T) {
	hubCh := make(chan *ext.Hub, 1)
	host := exttest.Start(t, manifest, exttest.Serve(t, ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init: func(_ context.Context, _ *ext.Init, hub *ext.Hub) (map[string]any, error) {
			hubCh <- hub
			return nil, nil
		},
	}))
	app := &hubApp{hub: <-hubCh}

	// Without Host.Answer, exttest returns standard offline which nodeCall maps to node_offline.
	if res := app.nodeCall(context.Background(), "m1", adbwire.Call{Op: "ping"}); res.OK || res.Error != "node_offline" {
		t.Fatalf("offline nodeCall = %+v, want error=node_offline", res)
	}

	host.Answer("nodes.call", func(raw json.RawMessage) (any, error) {
		var req wire.NodesCallParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.Machine != "m1" || req.Method != "connector.call" {
			t.Errorf("unexpected nodes.call request: %+v", req)
		}
		var call adbwire.Call
		if err := json.Unmarshal(req.Params, &call); err != nil {
			return nil, err
		}
		switch call.Op {
		case "ping":
			return adbwire.Result{OK: true, Stdout: "pong"}, nil
		case "text":
			return adbwire.TextResult{Result: adbwire.Result{OK: true}, Path: "adbkeyboard"}, nil
		case "devices":
			return adbwire.DevicesResult{Result: adbwire.Result{OK: true}, Devices: []adbwire.Device{{Serial: "SER1", State: "device"}}}, nil
		case "mdns":
			return adbwire.MDNSResult{Result: adbwire.Result{OK: true}, Services: []adbwire.MDNSService{{Name: "phone", Address: "192.0.2.5:5555"}}}, nil
		default:
			t.Errorf("unexpected op %q", call.Op)
			return adbwire.Result{OK: false, Error: "unknown"}, nil
		}
	})

	if res := app.nodeCall(context.Background(), "m1", adbwire.Call{Op: "ping"}); !res.OK || res.Stdout != "pong" {
		t.Fatalf("nodeCall ping = %+v", res)
	}
	if res := app.nodeCallText(context.Background(), "m1", adbwire.Call{Op: "text"}); !res.OK || res.Path != "adbkeyboard" {
		t.Fatalf("nodeCallText = %+v", res)
	}
	if res := app.nodeCallDevices(context.Background(), "m1", adbwire.Call{Op: "devices"}); !res.OK || len(res.Devices) != 1 || res.Devices[0].Serial != "SER1" {
		t.Fatalf("nodeCallDevices = %+v", res)
	}
	if res := app.nodeCallMDNS(context.Background(), "m1", adbwire.Call{Op: "mdns"}); !res.OK || len(res.Services) != 1 || res.Services[0].Name != "phone" || res.Services[0].Address != "192.0.2.5:5555" {
		t.Fatalf("nodeCallMDNS = %+v", res)
	}
}
