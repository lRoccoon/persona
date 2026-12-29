package program

import (
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/proto"
)

// sync stops what should not run here and removes its packages: of a plugin still to run, the version to run and
// the one before it (what an upgrade falls back to); of one not installed any more, its data too. It removes only what
// this node made (owns): a directory without its mark is left alone, whatever its name (#1933).
func (h *Host) identityRevision() int64 {
	var revision int64
	for _, slot := range h.identities {
		revision = max(revision, slot.Revision)
	}
	return revision
}

func (h *Host) validateSync(p proto.PluginNodeSync) error {
	if err := h.loadIdentities(); err != nil {
		return err
	}
	if len(h.identities) > 0 && (!p.Identity || p.Revision < h.identityRevision()) {
		return errors.New("stale or legacy extension identity sync")
	}
	for slot := range h.identities {
		if slices.Contains(p.Installed, slot) && !slices.ContainsFunc(p.InstalledSlots, func(s proto.PluginNodeIdentity) bool { return s.StorageID.String() == slot }) {
			return errors.New("committed extension slot missing from identity-aware sync")
		}
	}
	for _, s := range p.InstalledSlots {
		if err := h.checkIdentity(s.ID.String(), s.StorageID.String(), s.Revision); err != nil {
			return err
		}
	}
	for _, prog := range p.Programs {
		if err := localext.CheckPluginProgram(prog); err != nil {
			return err
		}
		if err := h.checkIdentity(prog.ID.String(), prog.StorageKey(), prog.Revision); err != nil {
			return err
		}
	}
	return nil
}

func (h *Host) syncRequest(p proto.PluginNodeSync) (proto.PluginNodeStates, error) {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	if err := h.validateSync(p); err != nil {
		return h.status(), err
	}
	want := map[string]string{}
	for _, prog := range p.Programs {
		if localext.CheckPluginProgram(prog) == nil {
			want[prog.StorageKey()] = prog.Version
		}
	}
	h.mu.Lock()
	var stale []string
	for id, r := range h.running {
		if want[r.spec.StorageKey()] != r.spec.Version {
			stale = append(stale, id)
		}
	}
	h.mu.Unlock()
	for _, id := range stale {
		h.stop(id)
	}
	entries, _ := os.ReadDir(h.dir)
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || !extension.ValidID(id) || !h.owns(id) {
			continue
		}
		version, wanted := want[id]
		if !wanted {
			if slices.ContainsFunc(p.InstalledSlots, func(s proto.PluginNodeIdentity) bool { return s.StorageID.String() == id }) {
				// Disabled migrated installations retain rollback packages as well as data.
				continue
			}
			if slices.Contains(p.Installed, id) {
				h.prune(id, "") // Legacy same-ID behavior retains data, not packages.
			} else {
				_ = os.RemoveAll(filepath.Join(h.dir, id))
			}
			continue
		}
		h.prune(id, version)
	}
	return h.status(), nil
}

// prune removes id's packages but version and the newest one before it (all of them when version is "").
func (h *Host) prune(id, version string) {
	type older struct {
		v    extension.Version
		name string
	}
	keep, _ := extension.ParseVersion(version)
	var before []older
	entries, _ := os.ReadDir(filepath.Join(h.dir, id))
	for _, e := range entries {
		v, err := extension.ParseVersion(e.Name())
		if !e.IsDir() || err != nil || e.Name() == version {
			continue
		}
		if version != "" && v.Compare(keep) < 0 {
			before = append(before, older{v, e.Name()})
			continue
		}
		_ = os.RemoveAll(filepath.Join(h.dir, id, e.Name()))
	}
	slices.SortFunc(before, func(a, b older) int { return a.v.Compare(b.v) })
	for i, o := range before {
		if i < len(before)-1 { // the newest of the older ones stays
			_ = os.RemoveAll(filepath.Join(h.dir, id, o.name))
		}
	}
}
