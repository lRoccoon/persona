package updateprogram

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/netproxy"
	"github.com/nwverse/persona/server/internal/update"
)

// OfficialReleaseUpdateURL is the public release feed used by a source-built web development hub with no configured
// source of its own.
const OfficialReleaseUpdateURL = "https://github.com/nwverse/persona/releases/latest/download"

// Where the update source came from (updateView.UpdateFrom).
const (
	UpdateFromConfig = "hub.json"
	UpdateFromBuild  = "build"
)

// source is the effective release source and where it came from. Its fields are exported on the unexported shape so
// the root's alias keeps direct field access without adding an application-package record.
type source struct {
	URL  string // where latest.json is, without a trailing slash; "" nowhere
	From string // UpdateFromConfig or UpdateFromBuild; "" with no url
	// Proxy is update.proxy; nil: the environment's (HTTPS_PROXY…), as before there was a setting.
	Proxy *url.URL
	// URLErr: update.url does not read, and there is no source (not the build's either: it is the one replaced).
	// ProxyErr: update.proxy does not read, and every check and download fails with it rather than going around it.
	URLErr, ProxyErr error
}

// Source is the effective update source.
type Source = source

// sourceInput is the Hub configuration and build facts ResolveSource reads.
type sourceInput struct {
	Build                          update.Build
	Version                        string
	ConfiguredURL, ConfiguredProxy string
	PrivateOnly                    bool
	HasConfig                      bool
}

// SourceInput is the hub.json update section and build identity needed to resolve a source.
type SourceInput = sourceInput

// ResolveSource applies office-network mode, hub.json's update.url and update.proxy over the build's release URL.
func ResolveSource(in SourceInput) Source {
	s := Source{URL: strings.TrimRight(strings.TrimSpace(in.Build.UpdateURL), "/")}
	if in.PrivateOnly {
		s.URL = "" // office network mode: only an update.url the organization gives (private_network.go)
	}
	if s.URL != "" {
		s.From = UpdateFromBuild
	}
	if in.HasConfig {
		if raw := strings.TrimSpace(in.ConfiguredURL); raw != "" {
			u, err := ParseUpdateURL(raw)
			s.URL, s.From, s.URLErr = u, UpdateFromConfig, err
			if err != nil {
				s.From = ""
			}
		}
		if p, err := netproxy.Parse(in.ConfiguredProxy); err != nil {
			s.ProxyErr = fmt.Errorf("hub.json update.proxy: %w", err) // netproxy leaves out user:pass
		} else {
			s.Proxy = p
		}
	}
	if !in.PrivateOnly && s.URL == "" && s.URLErr == nil && in.Build.Channel == update.Release && strings.HasPrefix(in.Version, "web-dev-") {
		s.URL, s.From = OfficialReleaseUpdateURL, UpdateFromBuild
	}
	return s
}

// ParseUpdateURL reads hub.json's update.url: the directory latest.json is in, over https (http only to this machine:
// nothing is signed, docs/operations/hub-update.md "Security"), or a file:// one (a private publisher's copy), with no
// user and password, query or fragment. Its errors say why for people and never show the address, which may hold a
// password.
func ParseUpdateURL(raw string) (string, error) {
	raw = strings.TrimRight(raw, "/")
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return "", errors.New("it is not a URL")
	case u.User != nil:
		return "", errors.New("it carries a user or password")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return "", errors.New("it has a query or fragment")
	case path.Base(u.Path) == "latest.json":
		return "", errors.New("it names latest.json; give the directory latest.json is in")
	}
	switch u.Scheme {
	case "https":
		if u.Hostname() == "" {
			return "", errors.New("it has no host")
		}
	case "http":
		if !loopbackHost(u.Hostname()) {
			return "", errors.New("plain http:// is only for this machine (releases are not signed): use https://")
		}
	case "file":
		if u.Host != "" || !strings.HasPrefix(u.Path, "/") {
			return "", errors.New("a file:// address needs an absolute directory (file:///…)")
		}
	default:
		return "", errors.New("only https:// and file:// addresses work")
	}
	return raw, nil
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ProxyFor is the update client's Proxy: update.proxy for every request; one that does not read fails the request;
// none, the environment's as before.
func ProxyFor(s Source, r *http.Request) (*url.URL, error) {
	switch {
	case s.ProxyErr != nil:
		return nil, s.ProxyErr
	case s.Proxy != nil:
		return s.Proxy, nil
	}
	return http.ProxyFromEnvironment(r)
}

// ProxyShown is a proxy as the log and the app show it: its scheme and host, never its user and password.
func ProxyShown(p *url.URL) string {
	if p == nil {
		return ""
	}
	return (&url.URL{Scheme: p.Scheme, Host: p.Host}).String()
}

// LogSource says at the start what hub.json's update section changes, and what in it does not read.
func LogSource(s Source, logf func(string, ...any)) {
	switch {
	case s.URLErr != nil:
		logf("update: hub.json update.url cannot be used (%v): not looking for releases", s.URLErr)
	case s.From == UpdateFromConfig:
		logf("update: releases from %s (hub.json update.url)", s.URL)
	}
	switch {
	case s.ProxyErr != nil:
		logf("update: %v: every check and download fails until it is fixed", s.ProxyErr)
	case s.Proxy != nil:
		logf("update: checks and downloads through %s (hub.json update.proxy)", ProxyShown(s.Proxy))
	}
}
