package updateprogram

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// FinalizeDevelopmentManifest rebuilds a development helper's artifact manifest with the same file shapes and
// verifies a fresh read of every archive for a build. The caller maps any returned error to the operation's last
// development step, as it did inline.
func FinalizeDevelopmentManifest(operation, artifacts string, ancestors []string, preflight json.RawMessage, original *update.Manifest) (*update.Manifest, error) {
	var encodedAncestors string
	var err error
	if operation == "build" {
		encodedAncestors, err = update.EncodeAncestors(ancestors)
		if err != nil {
			return nil, err
		}
	}
	// Development artifacts and their hosted packages use File.Name locally, not the publisher's core- aliases.
	// Build that shape first, then restore the hub's edition below for CheckBinary.
	local := *original
	local.Edition = ""
	m, err := update.BuildManifest(artifacts, local)
	if err != nil {
		return nil, err
	}
	if operation == "build" {
		// Compare the producer's native and archive hashes with a fresh read of every archive.
		raw, err := os.ReadFile(filepath.Join(artifacts, "manifest.json"))
		if err != nil {
			return nil, err
		}
		produced, err := update.ParseReleaseManifest(raw)
		if err != nil || produced.Version != m.Version || produced.Build != m.Build || produced.Commit != m.Commit ||
			!reflect.DeepEqual(produced.Files, m.Files) || !reflect.DeepEqual(produced.Programs, m.Programs) ||
			!reflect.DeepEqual(produced.Nodes, m.Nodes) {
			return nil, errors.New("produced development manifest does not match its archives")
		}
		m.Protocol, m.MinClientProtocol, m.MinAppBuild = produced.Protocol, produced.MinClientProtocol, produced.MinAppBuild
		m.HubPreflight = produced.HubPreflight
	} else {
		m.Protocol = proto.Protocol
		m.HubPreflight = preflight
	}
	m.Ancestors = encodedAncestors
	m.Edition = original.Edition
	return m, nil
}
