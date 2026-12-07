//go:build !persona_without_cache_monitor && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/modules/cache-monitor"
	"github.com/nwverse/persona/server/internal/node"
)

func init() {
	modules = append(modules, cachemonitor.Module{})
	builtinext.ProvideCacheMonitor(cachemonitor.PageID, cachemonitor.OverviewID,
		func() builtinext.CacheMonitorView { return cachemonitor.NewView(node.PrepareLocalUsage) })
}
