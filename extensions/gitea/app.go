package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "gitea"
const pageUI = "gitea"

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

type toolsListResponse struct {
	Tools []tool `json:"tools"`
}

type toolCallResponse struct {
	Text string `json:"text"`
}

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	cli, hub, store := a.client, a.hub, a.receipts
	a.mu.RUnlock()
	if store != nil {
		return cli, hub, store
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.receipts == nil {
		a.receipts = newWriteStore("")
	}
	return a.client, a.hub, a.receipts
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if in == nil {
		return nil, errors.New("missing init parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.InstanceURL) == "" && strings.TrimSpace(in.Secrets["access_token"]) == "" {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.client, a.hub, a.receipts = newClient("", ""), hub, store
		a.lastOK, a.lastErr = time.Time{}, nil
		return nil, nil
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.client, a.hub, a.receipts = newClient(base, in.Secrets["access_token"]), hub, store
	a.lastOK, a.lastErr = time.Time{}, nil
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", errors.New("Gitea instance URL must be a clean absolute address")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "?#\\") {
		return "", errors.New("Gitea instance URL must be a clean absolute address")
	}
	for _, r := range trimmed {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) || isLineBreakControl(r) {
			return "", errors.New("Gitea instance URL must be a clean absolute address")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || !validPort(u) {
		return "", errors.New("Gitea instance URL must be a clean absolute address")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if scheme != "https" && !(scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1")) {
		return "", errors.New("Gitea requires HTTPS except on the local machine")
	}
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		if seg == "" {
			continue
		}
		unescaped, err := url.PathUnescape(seg)
		if err != nil || unescaped == "." || unescaped == ".." || strings.ContainsAny(unescaped, "/\\") {
			return "", errors.New("Gitea instance URL must be a clean absolute address")
		}
	}
	u.Scheme = scheme
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) record(err error) {
	a.recordFor(nil, err)
}

func (a *app) recordFor(cli *client, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, errNotFound) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if cli != nil && a.client != cli {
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
	state := "ok"
	var token string
	if a.client == nil || a.client.base == "" || a.client.token == "" {
		state = "not_configured"
	} else {
		token = a.client.token
		if !validToken(token) {
			state = "not_signed_in"
		}
	}
	out := map[string]any{"state": state, "account": "Gitea 开放的 PR 评审"}
	if a.lastErr != nil {
		out["error"] = clipText(redactSecrets(a.lastErr.Error(), token), 200)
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
	if len(raw) > maxConnectorParamBytes {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := checkStrictJSONObject(trimmed, maxConnectorParamBytes, true, true); err != nil {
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
		return toolsListResponse{Tools: readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return toolCallResponse{Text: text}, nil
	case "actions.list":
		return toolsListResponse{Tools: actionTools}, nil
	case "actions.describe":
		cli, _, _ := a.snapshot()
		token := ""
		if cli != nil {
			token = cli.token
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
	if out.ID == "" || out.Version == "" {
		panic("invalid embedded extension manifest: missing id or version")
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector, ext.RepositoryNamespace: a.repository()}}
}
