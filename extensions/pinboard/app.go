package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "pinboard"
const pageUI = "pinboard"

const (
	apiBaseURL    = "https://api.pinboard.in/v1"
	maxTokenBytes = 256
)

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
	// statusHook is a test-only synchronization point; production leaves it nil.
	statusHook func()
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func toHubNotifier(hub *ext.Hub) hubNotifier {
	// A typed-nil *ext.Hub stored in the interface would be non-nil and panic on
	// the first Invalidate call, so normalize before crossing the interface.
	if hub == nil {
		return nil
	}
	return hub
}

func validToken(token string) error {
	if token == "" || len(token) > maxTokenBytes || !utf8.ValidString(token) || hasUnsafeRune(token) {
		return errors.New("the Pinboard API token must be the username:token value without whitespace or control characters")
	}
	return nil
}

// snapshot returns the mutable runtime dependencies under the read lock so a
// concurrent init replacement cannot race with a call.
func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

// install atomically swaps runtime state and closes the previous client's idle
// connections so replaced or removed credentials cannot linger. A nil store
// keeps the existing receipt history.
func (a *app) install(next *client, hub hubNotifier, store *writeStore) {
	a.mu.Lock()
	old := a.client
	a.client = next
	a.hub = hub
	if store != nil {
		a.receipts = store
	}
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
}

func (a *app) installWithStore(dir string, next *client, hub hubNotifier) error {
	targetPath, err := resolveWriteStorePath(dir)
	if err != nil {
		a.install(newClient(apiBaseURL, ""), nil, nil)
		return err
	}
	a.mu.RLock()
	existing := a.receipts
	a.mu.RUnlock()

	var opened *writeStore
	if existing == nil || existing.path != targetPath {
		opened, err = openWriteStore(dir)
		if err != nil {
			a.install(newClient(apiBaseURL, ""), nil, nil)
			return err
		}
	}

	a.mu.Lock()
	old := a.client
	if a.receipts == nil || a.receipts.path != targetPath {
		if opened == nil {
			a.mu.Unlock()
			opened, err = openWriteStore(dir)
			if err != nil {
				a.install(newClient(apiBaseURL, ""), nil, nil)
				return err
			}
			a.mu.Lock()
			old = a.client
		}
		if a.receipts == nil || a.receipts.path != targetPath {
			a.receipts = opened
		}
	}
	a.client = next
	a.hub = hub
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
	return nil
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("missing initialization parameters")
	}
	token := strings.TrimSpace(in.Secrets["api_token"])
	if token == "" {
		// Empty configuration means disabled: drop the client so a removed token
		// cannot keep serving reads or writes, and detach the hub.
		a.install(newClient(apiBaseURL, ""), nil, nil)
		return nil, nil
	}
	if err := validToken(token); err != nil {
		a.install(newClient(apiBaseURL, ""), nil, nil)
		return nil, err
	}
	if err := a.installWithStore(in.Info().DataDir, newClient(apiBaseURL, token), toHubNotifier(hub)); err != nil {
		return nil, err
	}
	return nil, nil
}

// record stores a result only for the client generation that produced it, so
// a late write-back from a client init has since replaced is ignored. Cancellation
// is not a backend error and must not pollute lastErr.
func (a *app) record(c *client, err error) {
	if a == nil || c == nil || errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != c {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	// Read the client generation and the last result in one critical section so
	// a concurrent init cannot pair an old token with a new error or clear it.
	a.mu.RLock()
	c := a.client
	lastOK, lastErr := a.lastOK, a.lastErr
	if a.statusHook != nil {
		a.statusHook()
	}
	a.mu.RUnlock()

	token := ""
	configured := false
	if c != nil {
		token = c.token
		configured = c.token != ""
	}

	state := "ok"
	if !configured {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Pinboard 个人书签"}
	if lastErr != nil {
		out["error"] = clipText(redactNetworkError(lastErr.Error(), token), 200)
		switch {
		case errors.Is(lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	}
	if !lastOK.IsZero() {
		out["last_sync"] = lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(raw) > maxConnectorParamBytes {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if err := decodeConnectorObject(raw, &in); err != nil {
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
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(callCtx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		c, _, _ := a.snapshot()
		token := ""
		if c != nil {
			token = c.token
		}
		return describeActionWithToken(in.Name, in.Args, token)
	case "actions.do":
		if err := validRequestID(in.RequestID); err != nil {
			return nil, err
		}
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return a.doAction(callCtx, in.RequestID, in.Name, in.Args)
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
