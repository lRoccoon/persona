package builtinext

import (
	"context"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

const CacheMonitorID = "cache-monitor"

// CacheMonitorView is the in-process implementation of the extension UI
// protocol. The request includes the host's protected track scope, when known.
type CacheMonitorView func(context.Context, wire.UIParams, []string, bool) *wire.View

type CacheMonitor struct {
	page, overview string
	newView        func() CacheMonitorView
}

func (m CacheMonitor) UIContributions() (page, overview string) { return m.page, m.overview }

func (m CacheMonitor) NewView() CacheMonitorView { return m.newView() }

var cacheMonitor = moduleswitch.NewPort[CacheMonitor]("builtinext.ProvideCacheMonitor")

func ProvideCacheMonitor(page, overview string, newView func() CacheMonitorView) {
	cacheMonitor.Provide(CacheMonitorID, CacheMonitor{page: page, overview: overview, newView: newView})
}

func CacheMonitorExtension(s moduleswitch.Set) (CacheMonitor, bool) { return cacheMonitor.Get(s) }
