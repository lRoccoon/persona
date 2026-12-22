package hub

import (
	"net/http"
	"net/url"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
)

// The hub's update source (docs/operations/hub-update.md "Update source", #4522): where it reads latest.json and
// downloads releases from, and through which proxy. The build says where (-X main.updateURL); hub.json's update.url
// says otherwise without a new build, and update.proxy sends these requests alone through a proxy: the rest of what
// the hub talks to never goes through it.

const officialReleaseUpdateURL = updateprogram.OfficialReleaseUpdateURL

// Where the update source came from (updateView.UpdateFrom).
const (
	updateFromConfig = updateprogram.UpdateFromConfig
	updateFromBuild  = updateprogram.UpdateFromBuild
)

// updateSource is the effective release source and where it came from. Resolution lives in updateprogram; the root
// keeps its lowercase fields for the channel selection and private-network tests.
type updateSource struct {
	url  string // where latest.json is, without a trailing slash; "" nowhere
	from string // updateFromConfig or updateFromBuild; "" with no url
	// proxy is update.proxy; nil: the environment's (HTTPS_PROXY…), as before there was a setting.
	proxy *url.URL
	// urlErr: update.url does not read, and there is no source (not the build's either: it is the one replaced).
	// proxyErr: update.proxy does not read, and every check and download fails with it rather than going around it.
	urlErr, proxyErr error
}

func (s updateSource) program() updateprogram.Source {
	return updateprogram.Source{URL: s.url, From: s.from, Proxy: s.proxy, URLErr: s.urlErr, ProxyErr: s.proxyErr}
}

// updateSource is read again at every use: the tests give the hub its build after it was made.
func (h *Hub) updateSource() updateSource {
	in := updateprogram.SourceInput{
		Build: h.build, Version: h.version,
		PrivateOnly: h.cfg != nil && h.cfg.Security.PrivateNetworkOnly,
		HasConfig:   h.cfg != nil,
	}
	if h.cfg != nil {
		in.ConfiguredURL, in.ConfiguredProxy = h.cfg.Update.URL, h.cfg.Update.Proxy
	}
	s := updateprogram.ResolveSource(in)
	return updateSource{url: s.URL, from: s.From, proxy: s.Proxy, urlErr: s.URLErr, proxyErr: s.ProxyErr}
}

// updateURL is where this hub looks for releases, or empty when there is no source.
func (h *Hub) updateURL() string { return h.updateSource().url }

// selfUpdates is Build.SelfUpdates with the update source hub.json may give.
func (h *Hub) selfUpdates() bool {
	b := h.build
	b.UpdateURL = h.updateURL()
	return b.SelfUpdates()
}

// proxyFor is the update client's Proxy: update.proxy for every request; one that does not read fails the request;
// none, the environment's as before.
func (u *updater) proxyFor(r *http.Request) (*url.URL, error) {
	return updateprogram.ProxyFor(u.h.updateSource().program(), r)
}

// logSource says at the start what hub.json's update section changes, and what in it does not read.
func (u *updater) logSource() {
	updateprogram.LogSource(u.h.updateSource().program(), u.h.logf)
}
