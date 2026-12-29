package ledger

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The user's path arrangement: the setting and the per-item path the user moved. The background pass that suggests
// paths is a flow's; this owns the stored setting, the user's move and the aggregate read. The stored setting key and
// the path field names stay in record so the ledger names no flow.

// PathConfig is the user's path settings. Its fields stay unexported: the wire shape is the root's, and the ledger
// hands values out through accessors.
type PathConfig struct {
	enabled bool
	rules   string
}

// NewPathConfig builds the settings from the wire values.
func NewPathConfig(enabled bool, rules string) PathConfig {
	return PathConfig{enabled: enabled, rules: rules}
}

// Enabled reports whether the background pass arranges items.
func (c PathConfig) Enabled() bool { return c.enabled }

// Rules is the user's own path rules.
func (c PathConfig) Rules() string { return c.rules }

// pathConfigWire is the stored JSON shape; it stays here because the setting is the ledger's.
type pathConfigWire struct {
	Enabled bool   `json:"enabled"`
	Rules   string `json:"rules,omitempty"`
}

// PathStat is one path in use: items filed exactly there and how many of them are open.
type PathStat struct {
	path  string
	count int
	open  int
}

// Path is the path value.
func (s PathStat) Path() string { return s.path }

// Count is how many items are filed exactly there.
func (s PathStat) Count() int { return s.count }

// Open is how many of them are open.
func (s PathStat) Open() int { return s.open }

// ErrBadPath says the requested path is not a legal path. The root maps it to the localized error.
var ErrBadPath = errors.New("bad path")

// LoadPathConfig reads the path settings; false when the database could not be read.
func (b *Book) LoadPathConfig(ctx context.Context) bool {
	st := b.core.Store()
	if st == nil {
		return true
	}
	var wire pathConfigWire
	if _, err := st.Setting(ctx, record.PathSettingsKey, &wire); err != nil {
		b.core.Logf("inbox: paths: %v", err)
		return false
	}
	b.SetPathCfg(NewPathConfig(wire.Enabled, wire.Rules))
	return true
}

// PathConfigSnapshot returns the current path settings.
func (b *Book) PathConfigSnapshot() PathConfig {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pathCfg
}

// SetPathCfg installs the path settings in memory only.
func (b *Book) SetPathCfg(cfg PathConfig) {
	b.mu.Lock()
	b.pathCfg = cfg
	b.mu.Unlock()
}

// SetPathConfig changes what is given (nil leaves it), keeping it before memory changes. It reports whether the
// setting just turned on, so the caller can start the background pass.
func (b *Book) SetPathConfig(ctx context.Context, enabled *bool, rules *string) (PathConfig, bool, error) {
	b.pathMu.Lock()
	defer b.pathMu.Unlock()
	cfg := b.PathConfigSnapshot()
	was := cfg.enabled
	if enabled != nil {
		cfg.enabled = *enabled
	}
	if rules != nil {
		cfg.rules = strings.TrimSpace(*rules)
	}
	if st := b.core.Store(); st != nil {
		if err := st.PutSetting(ctx, record.PathSettingsKey, pathConfigWire{Enabled: cfg.enabled, Rules: cfg.rules}); err != nil {
			return cfg, false, err
		}
	}
	b.SetPathCfg(cfg)
	return cfg, cfg.enabled && !was, nil
}

// MovePath is the user's move: path files the item there ("" in no path), nil hands it back to the background pass.
// A failed write puts the item back as it was. It returns the listed copy and an error the root maps to a status.
func (b *Book) MovePath(ctx context.Context, id string, path *string) (record.InboxItem, error) {
	var f string
	if path != nil {
		f = record.NormalizePath(*path)
		if f == "" && strings.TrimSpace(*path) != "" {
			return record.InboxItem{}, ErrBadPath
		}
		path = &f // store the normalized path, not the request's spacing or doubled separators
	}
	w, err := b.Mutate(id, func(it *record.InboxItem) error {
		it.ApplyUserPath(path)
		return nil
	})
	if err != nil {
		return record.InboxItem{}, err
	}
	if failed := b.SaveWrites(ctx, []*Write{w}, "its path"); failed[id] {
		return record.InboxItem{}, ErrNotPersisted
	}
	return b.SnapshotListedOf(w.Item()), nil
}

// PathToolData is the path tool's read: the path stats, the visible read items when requested, and whether
// automatic path arrangement is on. It takes the items' lock once.
type PathToolData struct {
	enabled bool
	paths   []PathStat
	items   []inboxreconcile.ReadItem
}

// Enabled reports whether automatic arrangement is on.
func (d PathToolData) Enabled() bool { return d.enabled }

// Paths are the path stats.
func (d PathToolData) Paths() []PathStat { return d.paths }

// Items are the visible read items.
func (d PathToolData) Items() []inboxreconcile.ReadItem { return d.items }

// PathTool reads the path tool projection.
func (b *Book) PathTool(cfg *assistantwire.InboxVisibilityConfig, wantsItems bool) PathToolData {
	b.mu.Lock()
	defer b.mu.Unlock()
	data := PathToolData{enabled: b.pathCfg.enabled, paths: b.PathAggregateLocked(true, cfg, nil, true)}
	if wantsItems {
		data.items = b.visibleReadItemsLocked(cfg, false)
	}
	return data
}

// PathState is one path-routes snapshot: the path configuration and the aggregated path rows under one items hold.
func (b *Book) PathState(all bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) (PathConfig, []PathStat) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pathCfg, b.PathAggregateLocked(all, visCfg, allowed, ext)
}

// PathAggregateLocked lists the paths the items of the list's window are filed in, most used first. When filter is set,
// only items the visibility configuration allows count, so an excluded path's contribution is not disclosed. The caller
// holds mu.
func (b *Book) PathAggregateLocked(all bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, filter bool) []PathStat {
	cutoff := b.core.Now().Add(-KeepDone)
	by := map[string]*PathStat{}
	for _, it := range b.items {
		if it.UserPath() == "" || it.DoneAt != nil && it.DoneAt.Before(cutoff) || !all && it.Connector != nil ||
			filter && !b.visibilityAllowedLocked(it, visCfg, allowed) {
			continue
		}
		f := by[it.UserPath()]
		if f == nil {
			f = &PathStat{path: it.UserPath()}
			by[it.UserPath()] = f
		}
		f.count++
		if it.Open() {
			f.open++
		}
	}
	out := make([]PathStat, 0, len(by))
	for _, f := range by {
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].count != out[j].count {
			return out[i].count > out[j].count
		}
		return out[i].path < out[j].path
	})
	return out
}
