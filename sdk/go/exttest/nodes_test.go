package exttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const nodeManifest = `{
  "manifest_version": 1,
  "id": "examplenode",
  "name": "Example Node",
  "version": "1.0.0",
  "engines": {"extension_protocol": 1},
  "runtime": {"command": "bin/examplenode"},
  "node": {
    "command": {"linux-amd64": "bin/examplenode"},
    "args": ["node"],
    "machines": "machines"
  },
  "contributes": {},
  "configuration": {
    "type": "object",
    "properties": {
      "machines": {"type": "array", "items": {"type": "string", "format": "machine"}}
    }
  }
}`

const builtinNodeManifest = `{
  "manifest_version": 1,
  "id": "examplebuiltin",
  "name": "Example Builtin",
  "version": "1.0.0",
  "engines": {"extension_protocol": 1},
  "runtime": {"command": "bin/examplebuiltin"},
  "node": {
    "command": "builtin",
    "machines": "machines"
  },
  "contributes": {}
}`

func startNodeProgram(t testing.TB, manifest []byte) (*exttest.Host, *ext.Hub) {
	t.Helper()
	var m struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	hubCh := make(chan *ext.Hub, 1)
	host := exttest.Start(t, manifest, exttest.Serve(t, ext.Program{
		ID:       m.ID,
		Version:  m.Version,
		Manifest: manifest,
		Init: func(_ context.Context, _ *ext.Init, hub *ext.Hub) (map[string]any, error) {
			hubCh <- hub
			return nil, nil
		},
	}))
	return host, <-hubCh
}

func TestNodesCallRefusedWithoutManifestNode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		manifest []byte
	}{
		{"no node section", connectorManifest},
		{"builtin node command", []byte(builtinNodeManifest)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, hub := startNodeProgram(t, tc.manifest)
			answered := false
			host.Answer("nodes.call", func(json.RawMessage) (any, error) {
				answered = true
				return map[string]any{"ok": true}, nil
			})

			err := hub.NodesCall(context.Background(), wire.HubMachineID("m1"), "demo.ping", map[string]any{"x": 1}, nil)
			var wireErr *ext.Error
			if !errors.As(err, &wireErr) || wireErr.Code != wire.ErrorCodePermissionDenied {
				t.Fatalf("NodesCall err = %v, want %s", err, wire.ErrorCodePermissionDenied)
			}
			if answered {
				t.Fatal("Host.Answer was called despite manifest lacking a packaged node program")
			}
		})
	}
}

func TestNodesCallDefaultsToOfflineWithoutAnswer(t *testing.T) {
	_, hub := startNodeProgram(t, []byte(nodeManifest))
	err := hub.NodesCall(context.Background(), wire.HubMachineID("m1"), "demo.ping", map[string]any{"seq": 1}, nil)
	var wireErr *ext.Error
	if !errors.As(err, &wireErr) || wireErr.Code != wire.NodesErrorCodeOffline {
		t.Fatalf("default nodes.call err = %v, want %s", err, wire.NodesErrorCodeOffline)
	}
	if !ext.IsNodeOffline(err) {
		t.Fatalf("ext.IsNodeOffline(%v) = false, want true", err)
	}
}

func TestNodesCallMissingMachineOrMethodReturnsUnsupported(t *testing.T) {
	for _, tc := range []struct {
		name    string
		machine string
		method  string
	}{
		{"missing machine", "", "demo.ping"},
		{"missing method", "m1", ""},
		{"both missing", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := &failures{TB: t}
			host, hub := startNodeProgram(ft, []byte(nodeManifest))
			answered := false
			host.Answer("nodes.call", func(json.RawMessage) (any, error) {
				answered = true
				return struct{}{}, nil
			})

			err := hub.NodesCall(context.Background(), wire.HubMachineID(tc.machine), tc.method, map[string]any{}, nil)
			var wireErr *ext.Error
			if !errors.As(err, &wireErr) || wireErr.Code != wire.ErrorCodeUnsupported {
				t.Fatalf("NodesCall(%q, %q) err = %v, want %s", tc.machine, tc.method, err, wire.ErrorCodeUnsupported)
			}
			if answered {
				t.Fatal("Host.Answer was called for invalid nodes.call params")
			}
			ft.runCleanups()
			if len(ft.errs) == 0 || !strings.Contains(strings.Join(ft.errs, "\n"), "nodes.call") {
				t.Fatalf("expected exttest schema validation error for malformed nodes.call, got %v", ft.errs)
			}
		})
	}
}

func TestNodesCallAnsweredWithHostAnswer(t *testing.T) {
	host, hub := startNodeProgram(t, []byte(nodeManifest))
	host.Answer("nodes.call", func(raw json.RawMessage) (any, error) {
		var req wire.NodesCallParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.Machine != "m1" {
			return nil, &ext.Error{Code: wire.NodesErrorCodeOffline, Message: "offline " + string(req.Machine)}
		}
		switch req.Method {
		case "demo.items":
			var p struct {
				Tag string `json:"tag"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return nil, err
			}
			return []string{p.Tag + "-a", p.Tag + "-b"}, nil
		case "demo.ping":
			return map[string]any{"ok": true, "has_params": len(req.Params) > 0}, nil
		default:
			return nil, &ext.Error{Code: wire.NodesErrorCodeNotRunning, Message: "not running"}
		}
	})

	var items []string
	if err := hub.NodesCall(context.Background(), wire.HubMachineID("m1"), "demo.items", map[string]string{"tag": "v1"}, &items); err != nil {
		t.Fatalf("NodesCall(demo.items): %v", err)
	}
	if len(items) != 2 || items[0] != "v1-a" || items[1] != "v1-b" {
		t.Fatalf("items = %v", items)
	}

	var ping struct {
		OK        bool `json:"ok"`
		HasParams bool `json:"has_params"`
	}
	if err := hub.NodesCall(context.Background(), wire.HubMachineID("m1"), "demo.ping", nil, &ping); err != nil {
		t.Fatalf("NodesCall(demo.ping, nil): %v", err)
	}
	if !ping.OK || ping.HasParams {
		t.Fatalf("ping = %+v", ping)
	}

	err := hub.NodesCall(context.Background(), wire.HubMachineID("m2"), "demo.ping", nil, nil)
	if !ext.IsNodeOffline(err) {
		t.Fatalf("m2 err = %v, want offline", err)
	}

	err = hub.NodesCall(context.Background(), wire.HubMachineID("m1"), "demo.stopped", nil, nil)
	var wireErr *ext.Error
	if !errors.As(err, &wireErr) || wireErr.Code != wire.NodesErrorCodeNotRunning {
		t.Fatalf("stopped err = %v, want %s", err, wire.NodesErrorCodeNotRunning)
	}
}
