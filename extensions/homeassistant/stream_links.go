package main

import (
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
)

func (a *app) streamLink(entity string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.streams[entity]
}

func parseStreamLinks(rows []string, logf func(string, ...any)) map[string]string {
	if len(rows) == 0 {
		return nil
	}
	links := make(map[string]string)
	for i, row := range rows {
		if strings.TrimSpace(row) == "" {
			continue
		}
		entity, target, _ := strings.Cut(strings.Trim(row, " "), " ")
		target = strings.TrimLeft(target, " ")
		if !strings.HasPrefix(entity, "camera.") || !entityRE.MatchString(entity) || !validStreamURL(target) {
			// Neither the row nor a URL parse error is safe to log.
			logf("camera_stream_links line %d ignored: expected camera ID and HTTPS URL without credentials (max 2048 bytes)", i+1)
			continue
		}
		links[entity] = target
	}
	return links
}

var streamHostLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func validStreamURL(raw string) bool {
	if len(raw) > 2048 || !strings.HasPrefix(raw, "https://") || wire.CheckHTTPS(raw, "link") != nil {
		return false
	}
	if strings.ContainsAny(raw, `\<>"`) || strings.ContainsFunc(raw, unicode.IsSpace) {
		return false
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil || strings.ContainsFunc(decoded, unicode.IsControl) {
		return false
	}
	u, _ := url.Parse(raw) // already parsed by CheckHTTPS
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is6() && ip.Zone() == ""
	}
	host = strings.TrimSuffix(host, ".")
	if strings.Trim(host, "0123456789.") == "" {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is4()
	}
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !streamHostLabel.MatchString(label) {
			return false
		}
	}
	return true
}
