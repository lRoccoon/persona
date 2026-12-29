package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "lobsters"
const pageUI = "lobsters"

type app struct {
	mu      sync.RWMutex
	client  *client
	cfg     config
	lastOK  time.Time
	lastErr error
}

func newApp() *app { return &app{client: newClient(siteBase)} }

func (a *app) init(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, fmt.Errorf("%w: Lobsters initialization parameters are missing", errInvalid)
	}
	var cfg config
	if err := in.Config(&cfg); err != nil {
		return nil, fmt.Errorf("configuration: %w", err)
	}
	if cfg.MinScore < 0 {
		cfg.MinScore = 0
	}
	cfg.Tags = cleanTags(cfg.Tags)
	cfg.ExcludeTags = cleanTags(cfg.ExcludeTags)
	a.mu.Lock()
	a.cfg = cfg
	a.mu.Unlock()
	return nil, nil
}

func (a *app) currentConfig() config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

func (a *app) record(err error) {
	a.recordAt(err, time.Now())
}

func (a *app) recordAt(err error, now time.Time) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		wall := now.UTC().Round(0)
		if wall.After(a.lastOK) {
			a.lastOK = wall
		}
		a.lastErr = nil
	} else if !errors.Is(err, context.Canceled) && !errors.Is(err, errNotFound) && !errors.Is(err, errInvalid) {
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := map[string]any{"state": "ok", "account": "Lobsters 公开内容，不用账号"}
	if a.lastErr != nil {
		out["state"] = "error"
		out["error"] = clipText(a.lastErr.Error(), 200)
	}
	if !a.lastOK.IsZero() {
		out["last_sync"] = a.lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
	}
	if err := decodeSingleObject(raw, maxConnectorParamBytes, &in, false); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	}
	return nil, ext.UnknownMethod("connector." + method)
}

func main() {
	log.SetFlags(0)
	ext.Main(program(newApp()))
}

var about = func() (out struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &out); err != nil {
		panic(err)
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
