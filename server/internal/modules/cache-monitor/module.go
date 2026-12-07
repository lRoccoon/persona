// Package cachemonitor renders local prompt-cache diagnostics with the extension UI protocol.
//
//persona:layer application
package cachemonitor

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module provides the cache monitor's opt-in setting and feature flag.
type Module struct{}

func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("cache-monitor: invalid module manifest")
	}
	return info
}

// Register adds no assistant capabilities. The extension host serves the views.
func (Module) Register(modapi.Host) error { return nil }
