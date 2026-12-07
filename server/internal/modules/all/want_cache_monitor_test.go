//go:build !persona_without_cache_monitor && !persona_core_only

package all

func init() { wantModules = append(wantModules, "cache-monitor") }
