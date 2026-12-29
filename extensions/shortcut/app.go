package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "shortcut"
const pageUI = "shortcut"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
	now      func() time.Time
}

type hubNotifier interface{ Invalidate(string) error }

func hubNotifierFrom(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func (a *app) install(next *client, hub hubNotifier, store *writeStore) {
	a.mu.Lock()
	old := a.client
	a.client = next
	a.hub = hub
	a.receipts = store
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("missing Shortcut initialization parameters")
	}
	if strings.TrimSpace(in.Secrets["api_token"]) == "" {
		a.install(newClient("", ""), hubNotifierFrom(hub), newWriteStore(""))
		return nil, nil
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	a.install(newClient("https://api.app.shortcut.com/api/v3", in.Secrets["api_token"]), hubNotifierFrom(hub), store)
	return nil, nil
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

func (a *app) record(err error) {
	a.recordFor(nil, err)
}

func (a *app) recordFor(cl *client, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, errNotFound) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if cl != nil && a.client != cl {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	token := ""
	if a.client != nil {
		token = a.client.token
	}
	state := "ok"
	if token == "" {
		state = "not_configured"
	} else if !validToken(token) {
		state = "not_signed_in"
	}
	out := map[string]any{"state": state, "account": "Shortcut 我的故事"}
	if a.lastErr != nil {
		out["error"] = clipText(redactedInline(a.lastErr.Error(), token), 200)
		switch {
		case errors.Is(a.lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	} else if state == "not_signed_in" {
		out["error"] = errToken.Error()
	}
	if !a.lastOK.IsZero() {
		out["last_sync"] = a.lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if len(raw) > maxArgsBytes+8192 {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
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
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		cl, _, _ := a.snapshot()
		token := ""
		if cl != nil {
			token = cl.token
		}
		return describeActionWithToken(in.Name, in.Args, token)
	case "actions.do":
		if err := validRequestID(in.RequestID); err != nil {
			return nil, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return a.doAction(ctx, in.RequestID, in.Name, in.Args)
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
