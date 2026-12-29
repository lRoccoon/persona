package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "youtrack"
const pageUI = "youtrack"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	gen      uint64
	lastOK   time.Time
	lastErr  error
	now      func() time.Time
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func toHubNotifier(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore, uint64) {
	if a == nil {
		return nil, nil, nil, 0
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts, a.gen
}

func (a *app) install(next *client, hub hubNotifier, store *writeStore) {
	a.mu.Lock()
	old := a.client
	a.gen++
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
		a.install(newClient("", ""), nil, nil)
		return err
	}
	a.mu.RLock()
	existing := a.receipts
	a.mu.RUnlock()

	var opened *writeStore
	if existing == nil || existing.path != targetPath {
		opened, err = openWriteStore(dir)
		if err != nil {
			a.install(newClient("", ""), nil, nil)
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
				a.install(newClient("", ""), nil, nil)
				return err
			}
			a.mu.Lock()
			old = a.client
		}
		if a.receipts == nil || a.receipts.path != targetPath {
			a.receipts = opened
		}
	}
	a.gen++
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
	if a == nil {
		return nil, errors.New("missing application state")
	}
	if in == nil {
		a.install(newClient("", ""), nil, nil)
		return nil, errors.New("missing initialization parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if rawCfg := bytes.TrimSpace(in.InitializeParams.Config); len(rawCfg) > 0 && !bytes.Equal(rawCfg, []byte("null")) {
		if err := checkStrictJSONObject(rawCfg, maxArgsBytes, true, false); err != nil {
			a.install(newClient("", ""), nil, nil)
			return nil, errors.New("invalid YouTrack configuration JSON")
		}
	}
	if err := in.Config(&cfg); err != nil {
		a.install(newClient("", ""), nil, nil)
		return nil, err
	}
	token, err := parseToken(in.Secrets["access_token"])
	if err != nil {
		a.install(newClient("", ""), nil, nil)
		return nil, err
	}
	rawURL := strings.TrimSpace(cfg.InstanceURL)
	if rawURL != "" {
		if _, err := instanceURL(rawURL); err != nil {
			a.install(newClient("", ""), nil, nil)
			return nil, err
		}
	}
	if rawURL == "" && token == "" {
		if err := a.installWithStore(in.Info().DataDir, newClient("", ""), toHubNotifier(hub)); err != nil {
			return nil, err
		}
		return nil, nil
	}
	base, err := instanceURL(rawURL)
	if err != nil {
		a.install(newClient("", ""), nil, nil)
		return nil, err
	}
	if err := a.installWithStore(in.Info().DataDir, newClient(base, token), toHubNotifier(hub)); err != nil {
		return nil, err
	}
	return nil, nil
}

func cleanURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || !utf8.ValidString(trimmed) {
		return nil, errors.New("invalid URL")
	}
	if strings.ContainsAny(trimmed, "?#\\") {
		return nil, errors.New("invalid URL")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return nil, errors.New("invalid URL")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil || u.Opaque != "" || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("YouTrack instance URL must be a clean absolute address")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil, errors.New("invalid URL")
	}
	if port := u.Port(); port != "" {
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return nil, errors.New("invalid port")
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
			return nil, errors.New("disallowed network address")
		}
	}
	isLoopback := host == "127.0.0.1" || host == "localhost" || host == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback) {
		return nil, errors.New("YouTrack requires HTTPS except on the local machine")
	}
	escapedLower := strings.ToLower(u.EscapedPath())
	if strings.Contains(escapedLower, "%2f") || strings.Contains(escapedLower, "%5c") || strings.Contains(escapedLower, "%2e") {
		return nil, errors.New("invalid URL path")
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return nil, errors.New("invalid URL path")
		}
	}
	return u, nil
}

func instanceURL(raw string) (string, error) {
	u, err := cleanURL(raw)
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) record(gen uint64, err error) {
	if a == nil || errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if gen != a.gen {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	state := "ok"
	var token string
	var lastOK time.Time
	var lastErr error
	if a == nil {
		state = "not_configured"
	} else {
		a.mu.RLock()
		switch {
		case a.client == nil:
			state = "not_configured"
		case a.client.tokenInvalid:
			state = "not_signed_in"
		case !a.client.configured():
			state = "not_configured"
		default:
			token = a.client.token
		}
		lastOK, lastErr = a.lastOK, a.lastErr
		a.mu.RUnlock()
	}
	out := map[string]any{"state": state, "account": "YouTrack 分配给我的未解决工作项"}
	if lastErr != nil {
		out["error"] = clipText(redactSecrets(lastErr.Error(), token), 200)
		switch {
		case errors.Is(lastErr, errToken) || errors.Is(lastErr, errInvalidToken):
			out["state"] = "not_signed_in"
		case errors.Is(lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	} else if state == "not_signed_in" {
		out["error"] = errInvalidToken.Error()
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
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if len(raw) > maxConnectorParamBytes {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := checkStrictJSONObject(trimmed, maxConnectorParamBytes, true, false); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		if err := json.Unmarshal(trimmed, &in); err != nil {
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
		token := ""
		if c, _, _, _ := a.snapshot(); c != nil {
			token = c.token
		}
		return describeActionWithToken(in.Name, in.Args, token)
	case "actions.do":
		if err := validRequestID(in.RequestID); err != nil {
			return nil, err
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
	if out.ID == "" || out.Version == "" {
		panic("invalid embedded extension manifest: missing id or version")
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
