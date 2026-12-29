package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "gitlab"
const pageUI = "gitlab"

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

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if in == nil {
		return nil, errors.New("missing initialize parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if len(in.InitializeParams.Config) > 0 {
		if _, err := validateJSONObject(in.InitializeParams.Config, maxArgsBytes, true, true, true); err != nil {
			return nil, errors.New("invalid GitLab configuration")
		}
	}
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	if cfg.InstanceURL == "" {
		cfg.InstanceURL = "https://gitlab.com"
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(in.Secrets["access_token"])
	if token == "" {
		store, err := openWriteStore(in.Info().DataDir)
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		old := a.client
		a.client = newClient(base, "")
		a.hub = hub
		a.receipts = store
		a.lastOK = time.Time{}
		a.lastErr = nil
		a.mu.Unlock()
		old.close()
		return nil, nil
	}
	if err := validAccessToken(token); err != nil {
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	nextClient := newClient(base, token)
	a.mu.Lock()
	old := a.client
	a.client, a.hub, a.receipts = nextClient, hub, store
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.mu.Unlock()
	old.close()
	return nil, nil
}

func isLocalInstanceHost(host string) bool {
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}

func hasUnsafeURLPath(decodedPath, escapedPath string) bool {
	if strings.Contains(escapedPath, "%") || strings.Contains(decodedPath, "//") || strings.Contains(decodedPath, "\\") {
		return true
	}
	for _, seg := range strings.Split(decodedPath, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func instanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || !utf8.ValidString(trimmed) {
		return "", errors.New("GitLab instance URL must be a clean absolute address")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return "", errors.New("GitLab instance URL must be a clean absolute address")
		}
	}
	if strings.ContainsAny(trimmed, "?#\\") {
		return "", errors.New("GitLab instance URL must be a clean absolute address")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("GitLab instance URL must be a clean absolute address")
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", errors.New("GitLab instance URL must be a clean absolute address")
	}
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return "", errors.New("GitLab instance URL must be a clean absolute address")
		}
	}
	host := u.Hostname()
	if addr, perr := netip.ParseAddr(host); perr == nil {
		if addr.Zone() != "" || isBlockedNetworkAddr(addr) {
			return "", errors.New("GitLab instance URL points to a blocked network address")
		}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && isLocalInstanceHost(host)) {
		return "", errors.New("GitLab requires HTTPS except on the local machine")
	}
	u.Scheme = scheme
	if hasUnsafeURLPath(u.Path, u.EscapedPath()) {
		return "", errors.New("GitLab instance URL must be a clean absolute address")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	if !strings.HasSuffix(u.Path, "/api/v4") {
		u.Path += "/api/v4"
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) recordFor(c *client, err error) {
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, errNotFound)) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if c != nil && a.client != c {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) deps() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	c, hub, receipts := a.client, a.hub, a.receipts
	a.mu.RUnlock()
	if c != nil && receipts != nil {
		return c, hub, receipts
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client == nil {
		a.client = newClient("", "")
	}
	if a.receipts == nil {
		a.receipts = newWriteStore("")
	}
	return a.client, a.hub, a.receipts
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := "ok"
	if a.client == nil || a.client.token == "" {
		state = "not_configured"
	} else if a.client.err != nil {
		state = "error"
	}
	out := map[string]any{"state": state, "account": "GitLab 合并请求评审"}
	if a.client != nil && a.client.err != nil {
		out["error"] = clipText(a.client.redact(a.client.err.Error()), 200)
	}
	if a.lastErr != nil {
		token := ""
		if a.client != nil {
			token = a.client.token
		}
		msg := redactSensitiveText(a.lastErr.Error(), token)
		out["error"] = clipText(msg, 200)
		switch {
		case errors.Is(a.lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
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
	if len(raw) > 0 {
		keys, err := validateJSONObject(raw, maxArgsBytes, true, true, true)
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		for _, k := range keys {
			switch foldKey(k) {
			case foldKey("contribution"):
				if k != "contribution" {
					return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
				}
			case foldKey("name"):
				if k != "name" {
					return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
				}
			case foldKey("args"):
				if k != "args" {
					return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
				}
			case foldKey("request_id"):
				if k != "request_id" {
					return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
				}
			}
		}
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
		token := ""
		if c, _, _ := a.deps(); c != nil {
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
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector, ext.RepositoryNamespace: a.repository()}}
}
