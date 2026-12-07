package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestCacheMonitorModuleDefaultsOff(t *testing.T) {
	id := builtinext.CacheMonitorID
	for _, tc := range []struct {
		name string
		sw   ModuleSwitch
		on   bool
	}{
		{name: "missing setting"},
		{name: "enabled", sw: ModuleSwitch{Enabled: []string{id}}, on: true},
		{name: "disabled wins", sw: ModuleSwitch{Enabled: []string{id}, Disabled: []string{id}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := moduleswitch.Off(tc.sw.Off(nil)...).On(id); got != tc.on {
				t.Fatalf("module on is %v, want %v", got, tc.on)
			}
		})
	}
}
