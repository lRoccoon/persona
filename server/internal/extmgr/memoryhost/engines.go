package memoryhost

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/egress"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	memoryEnginesMost      = 16
	memoryEngineBytesMost  = 128 << 10
	memoryEngineTimeoutMax = 5000
)

type Config = extwire.MemoryEngineConfig
type Binding = extwire.MemoryEngineBinding
type Installation = extwire.MemoryInstallation

var memoryEngineToken = lazyre.New(`^[a-z0-9][a-z0-9._-]{0,127}$`)

func Bindings(c *Config) []Binding {
	if c.Primary == nil {
		return c.Supplemental
	}
	return append([]Binding{*c.Primary}, c.Supplemental...)
}

func Validate(c *Config) error {
	if c == nil {
		return nil
	}
	bindings := Bindings(c)
	if len(bindings) > memoryEnginesMost || c.MaxBytes < 1 || c.MaxBytes > memoryEngineBytesMost {
		return errors.New("invalid memory engine count or total byte budget")
	}
	seen := make(map[memorySourceKey]bool, len(bindings))
	for i, b := range bindings {
		key := memorySourceKey{extension: b.Extension, contribution: b.Contribution}
		if seen[key] || !extensionIDPattern.MatchString(b.Extension) || !memoryEngineToken.MatchString(b.Contribution) ||
			!memoryEngineToken.MatchString(b.Dataset) || b.InstalledAt.IsZero() || b.PermissionDigest == "" {
			return fmt.Errorf("memory engine %d requires a unique contribution and a pinned installation, grant and dataset", i+1)
		}
		if b.Write && (i != 0 || c.Primary == nil) {
			return fmt.Errorf("memory engine %d: only the primary may be the dataset writer", i+1)
		}
		if b.OwnerID != "" && !memoryEngineToken.MatchString(string(b.OwnerID)) {
			return fmt.Errorf("memory engine %d: invalid owner namespace", i+1)
		}
		for _, visibility := range b.WriteVisibility {
			if ext.NormalizeMemoryVisibility(visibility) == "" {
				return fmt.Errorf("memory engine %d: invalid write visibility", i+1)
			}
		}
		if b.MaxBytes < 1 || b.MaxBytes > c.MaxBytes || b.TimeoutMS < 1 || b.TimeoutMS > memoryEngineTimeoutMax {
			return fmt.Errorf("memory engine %d: invalid byte budget or timeout", i+1)
		}
		for _, space := range b.Spaces {
			if space != "" && !memoryEngineToken.MatchString(space) {
				return fmt.Errorf("memory engine %d: invalid space", i+1)
			}
		}
		seen[key] = true
	}
	return nil
}

func mainSpace(space string) string {
	if space == "main" {
		return ""
	}
	return space
}

func allowsSpace(b Binding, space string) bool {
	return slices.ContainsFunc(b.Spaces, func(s string) bool { return mainSpace(s) == mainSpace(space) })
}

func allowsWrite(b Binding, visibility string) bool {
	return slices.ContainsFunc(b.WriteVisibility, func(v string) bool { return ext.NormalizeMemoryVisibility(v) == visibility })
}

func allows(b Binding, p *extension.Extension, scene *memorySceneRead) bool {
	return Matches(b, p) && scene != nil && allowsSpace(b, scene.Space)
}

func Matches(b Binding, p *extension.Extension) bool {
	return p != nil && p.Record.Enabled && p.Problem == "" && p.Record.InstalledAt.Equal(b.InstalledAt) &&
		p.Record.GrantedDigest == b.PermissionDigest && (p.Record.Remote == nil || b.AllowRemote)
}

func (t *Tracker) EngineConfig() *Config {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.engines
}

// replaceEngines invalidates work and caches held under the previous grants.
// The supplied configuration is immutable once loaded.
func (t *Tracker) ReplaceEngines(c *Config) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.invalidateScenes()
	for _, st := range t.entries {
		st.cancel()
	}
	clear(t.entries)
	if c != nil && c.Primary == nil {
		c = nil
	}
	t.engines = c
	t.targetedPending = false
	memorySourcesChanged()
}

type memoryEngineTarget struct {
	source  extension.MemorySource
	binding *Binding
}

// MemorySceneConfigured lets internal callers enable scoped recall even for
// scenes that used only the legacy pool by default.
func (h *Service) MemorySceneConfigured() bool {
	return h.PrimaryMemoryConfigured()
}

func (h *Service) LocalPrimaryMemory() bool {
	if !h.PrimaryMemoryConfigured() {
		return false
	}
	cfg := h.sources.tracker.EngineConfig()
	if cfg == nil || cfg.Primary == nil {
		return false
	}
	p := h.sources.registry.Snapshot(cfg.Primary.Extension)
	return Matches(*cfg.Primary, p) && localMemoryProvider(p)
}

// A local process can still send the query to a remote backend. Only
// skip the additional model screen for loopback-only installations.
func localMemoryProvider(p *extension.Extension) bool {
	if p == nil || p.Record.Remote != nil {
		return false
	}
	for _, host := range p.Record.Granted.Network {
		if c, ok := extension.ParseConfigNetwork(host); ok {
			if c.Malformed || c.List != "" {
				return false
			}
			target, err := extension.ConfiguredTarget(c, p.Record.Config)
			if err != "" {
				return false
			}
			host = target.Host
		}
		if !egress.IsLoopbackHost(host) {
			return false
		}
	}
	return true
}

// PrimaryMemoryConfigured reports whether the owner selected a primary memory
// engine. Query recall must not fall back to an unscoped legacy pool.
func (h *Service) PrimaryMemoryConfigured() bool {
	if !h.started() || h.sources == nil {
		return false
	}
	cfg := h.sources.tracker.EngineConfig()
	return cfg != nil && cfg.Primary != nil
}

func (ps *Sources) memoryEngineTargets(primaryOnly bool) (*Config, []memoryEngineTarget) {
	cfg := ps.tracker.EngineConfig()
	if primaryOnly && (cfg == nil || cfg.Primary == nil) {
		return cfg, nil
	}
	sources := ps.registry.MemorySources()
	var targets []memoryEngineTarget
	if cfg == nil {
		for _, src := range sources {
			if src.On {
				targets = append(targets, memoryEngineTarget{source: src})
			}
		}
		return nil, targets
	}
	bindings := Bindings(cfg)
	if primaryOnly {
		bindings = bindings[:1]
	}
	for _, binding := range bindings {
		for _, src := range sources {
			if src.On && src.Extension == binding.Extension && src.Contribution == binding.Contribution {
				targets = append(targets, memoryEngineTarget{source: src, binding: &binding})
				break
			}
		}
	}
	return cfg, targets
}

// bindMemoryFeedback fences the already admitted feedback method to the
// selected writer. A write grant cannot be shared with another installation.
func (ps *Sources) bindMemoryFeedback(ctx context.Context, cfg *Config, target *memoryMethodTarget, events []wire.MemoryLedgerFeedbackEvent) (context.Context, context.CancelFunc, func() bool, error) {
	b := cfg.Primary
	p, epoch := ps.registry.SnapshotExactWithSettingsEpoch(target.extension)
	if b == nil || !b.Write || target.extension != b.Extension || target.contribution != b.Contribution ||
		!Matches(*b, p) || !memoryRuntimeEpoch(target.runtime, epoch) ||
		slices.ContainsFunc(events, func(e wire.MemoryLedgerFeedbackEvent) bool { return !allowsSpace(*b, e.OriginSpace) }) {
		return nil, nil, nil, ErrMemoryProviderMissing
	}
	key := memorySourceKey{extension: target.extension, contribution: target.contribution}
	t := ps.tracker
	t.mu.Lock()
	if t.engines != cfg || !ps.memorySourceCurrent(key.extension, target.runtime, epoch, target.generation) {
		t.mu.Unlock()
		return nil, nil, nil, ErrSourceChanged
	}
	lifetime := t.sourceState(key, target.runtime, target.generation, epoch).lifetime
	t.mu.Unlock()
	current := func() bool {
		return lifetime.Err() == nil && ps.memorySourceCurrent(key.extension, target.runtime, epoch, target.generation)
	}
	if target.runtime != nil && target.runtime.MemoryProcess() != nil && t.openCaller == nil {
		target.caller = memoryProcessCaller{proc: target.runtime.MemoryProcess(), generation: target.generation}
	}
	target.caller = fencedMemoryCaller{target.caller, current}
	ctx, cancel := memoryReadContext(ctx, lifetime)
	return ctx, cancel, current, nil
}

// trimMemoryEngineRead keeps complete entries, highest priority first. It
// also enforces the read grant on every record, including legacy pool replies.
func trimMemoryEngineRead(read *MemorySourceRead, space string, budget int, prioritizeStanding bool) int {
	var entries []wire.MemoryEntry
	for _, page := range read.Pages {
		if page.Tagged {
			for _, e := range page.Entries {
				if mainSpace(e.OriginSpace) == mainSpace(space) && e.Status == "active" && strings.TrimSpace(e.Text) != "" {
					entries = append(entries, e)
				}
			}
		}
	}
	slices.SortStableFunc(entries, func(a, b wire.MemoryEntry) int {
		if prioritizeStanding && a.Standing != b.Standing {
			if a.Standing {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.Rank, a.Rank)
	})
	used := 0
	kept := entries[:0]
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		size := len(e.Text)
		if size <= budget-used && !seen[e.ID] {
			kept = append(kept, e)
			seen[e.ID] = true
			used += size
		}
	}
	read.Pages = []wire.MemoryEntriesResult{{Tagged: true, Entries: kept}}
	return used
}

func memoryReadContext(parent, revoked context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(revoked, cancel)
	if revoked.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}

var extensionIDPattern = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// MemoryConnectorIn says whether one of list that declares memory_sources contributes connector id (as installed, on
// or off).
func MemoryConnectorIn(list []*extension.Extension, id string) bool {
	for _, p := range list {
		if !extension.DeclaresMemorySources(p) {
			continue
		}
		m := p.Full
		if m == nil {
			m = p.Manifest
		}
		if slices.ContainsFunc(m.Connectors(), func(c extension.ConnectorItem) bool { return c.ID == id }) {
			return true
		}
	}
	return false
}
