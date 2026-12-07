package extmgr

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
)

func (h *Manager) addCacheMonitor(reg *extension.Registry) {
	m, on := builtinext.CacheMonitorExtension(h.modules())
	reg.HoldModule(builtinext.CacheMonitorID, !on)
	if !on {
		return
	}
	pageID, overviewID := m.UIContributions()
	items, _ := json.Marshal([]extension.UIItem{
		{ID: pageID, Title: i18n.T(i18n.En, "hub-cache_monitor.name"), Placement: "nav_page", Icon: wire.NavIconChart},
		{ID: overviewID, Title: i18n.T(i18n.En, "hub-cache_monitor.overview"), Placement: "overview_card", Opens: pageID},
	})
	manifest := &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: builtinext.CacheMonitorID,
		Name: i18n.T(i18n.En, "hub-cache_monitor.name"), Version: h.version,
		Description: i18n.T(i18n.En, "hub-cache_monitor.description"),
		Engines:     extension.Engines{ExtensionProtocol: extension.Protocol},
		Contributes: map[string]json.RawMessage{"ui": items}}
	ts := extension.Translations{}
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		ts[l] = &extension.Translation{Name: i18n.T(l, "hub-cache_monitor.name"), Description: i18n.T(l, "hub-cache_monitor.description"),
			UI: map[string]string{pageID: i18n.T(l, "hub-cache_monitor.name"), overviewID: i18n.T(l, "hub-cache_monitor.overview")}}
	}
	if err := reg.AddBuiltinTranslated(manifest, "", true, ts); err != nil {
		h.logf("plugin %s: %v", builtinext.CacheMonitorID, err)
	}
}

// cacheMonitorUI binds the renderer to one enabled built-in installation.
// Read the track registry before consulting cached aggregates, so a newly
// protected track or an unavailable registry cannot return an old view.
func (ps *extensions) cacheMonitorUI(p *extension.Extension) func(context.Context, extension.UIParams) *extension.View {
	if ps.h == nil || p.Record.Source != extension.SourceBuiltin || p.Record.ID != builtinext.CacheMonitorID {
		return nil
	}
	m, ok := builtinext.CacheMonitorExtension(ps.modules())
	if !ok {
		return nil
	}
	render := m.NewView()
	return func(ctx context.Context, params extension.UIParams) *extension.View {
		tracks, ok := ps.h.cacheMonitorTracks(ctx)
		return render(ctx, wire.UIParams{Contribution: params.Contribution, State: params.State,
			Action: params.Action, Values: params.Values, Locale: params.Locale}, tracks, ok)
	}
}

func (h *Manager) cacheMonitorTracks(ctx context.Context) ([]string, bool) {
	st, ok := h.store.(interface {
		Tracks(context.Context) ([]db.Track, error)
	})
	if !ok {
		return nil, false
	}
	tracks, err := st.Tracks(ctx)
	if err != nil {
		return nil, false
	}
	var dirs []string
	for _, t := range tracks {
		if t.DirName == "" && !t.Builtin {
			if !identity.ValidTrackSlug(t.Slug) {
				return nil, false
			}
			dirs = append(dirs, filepath.Join(identity.TracksDirName(h.opts.ManagerID), t.Slug))
		} else if t.DirName != "" {
			dirs = append(dirs, t.DirName)
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs), true
}
