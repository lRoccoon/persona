package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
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

const connectorID = "jira"
const pageUI = "jira"
const maxInstanceURLLen = 1024

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
	// now is the injectable UTC clock used by focus filters and the list page.
	now func() time.Time
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func (a *app) snapshot() (*client, *writeStore, hubNotifier) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	cli := a.client
	if cli == nil {
		cli = newClient("", "")
	}
	store := a.receipts
	if store == nil {
		store = newWriteStore("")
	}
	return cli, store, a.hub
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if in == nil {
		return nil, errors.New("Jira init parameters are required")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	rawURL := strings.TrimSpace(cfg.InstanceURL)
	rawToken := strings.TrimSpace(in.Secrets["access_token"])
	if rawURL == "" && rawToken == "" {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.client, a.hub, a.receipts, a.lastOK, a.lastErr = newClient("", ""), hub, newWriteStore(""), time.Time{}, nil
		return nil, nil
	}
	base, err := instanceURL(rawURL)
	if err != nil {
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.client, a.hub, a.receipts, a.lastOK, a.lastErr = newClient(base, rawToken), hub, store, time.Time{}, nil
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxInstanceURLLen || !utf8.ValidString(trimmed) {
		return "", errors.New("Jira instance URL must be a clean absolute address")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return "", errors.New("Jira instance URL must be a clean absolute address")
		}
	}
	if strings.ContainsAny(trimmed, "#\\") {
		return "", errors.New("Jira instance URL must be a clean absolute address")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("Jira instance URL must be a clean absolute address")
	}
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return "", errors.New("Jira instance URL must be a clean absolute address")
		}
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	switch scheme {
	case "https":
		if addr, err := netip.ParseAddr(host); err == nil {
			addr = addr.Unmap()
			if addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() {
				return "", errors.New("Jira instance URL must not target link-local or unspecified addresses")
			}
		}
	case "http":
		if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			return "", errors.New("Jira requires HTTPS except on the local machine")
		}
	default:
		return "", errors.New("Jira requires HTTPS except on the local machine")
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", errors.New("Jira instance URL path must not contain traversal segments")
		}
	}
	lowerEscaped := strings.ToLower(u.EscapedPath())
	if strings.Contains(lowerEscaped, "%2e") || strings.Contains(lowerEscaped, "%2f") || strings.Contains(lowerEscaped, "%5c") {
		return "", errors.New("Jira instance URL path must not contain encoded traversal sequences")
	}
	u.Scheme = scheme
	if port := u.Port(); port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	u.RawPath = ""
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path == "" {
		u.Path = "/rest/api/3"
	} else if !strings.HasSuffix(u.Path, "/rest/api/3") {
		u.Path += "/rest/api/3"
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) record(err error) {
	a.recordFor(nil, err)
}

func (a *app) recordFor(cli *client, err error) {
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, errNotFound)) {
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
	cli := a.client
	state := "ok"
	if cli == nil || cli.base == "" || cli.token == "" {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Jira 分配给我的工作项"}
	if cli != nil && cli.token != "" && !validToken(cli.token) {
		out["state"] = "not_signed_in"
		out["error"] = errToken.Error()
		if !a.lastOK.IsZero() {
			out["last_sync"] = a.lastOK
		}
		return out
	}
	if a.lastErr != nil {
		token := ""
		if cli != nil {
			token = cli.token
		}
		out["error"] = clipText(redactedInline(a.lastErr.Error(), token), 200)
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
	if len(raw) > maxToolArgsBytes {
		return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
	}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
		if err := decodeConnectorEnvelope(trimmed, &in); err != nil {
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
		cli, _, _ := a.snapshot()
		return describeActionWithToken(in.Name, in.Args, clientToken(cli))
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
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}

var _ = fmt.Sprintf
