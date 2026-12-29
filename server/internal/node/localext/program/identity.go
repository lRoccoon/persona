package program

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

func (h *Host) loadIdentities() error {
	if h.identityLoaded {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(h.dir, ".identities.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ids := map[string]proto.PluginNodeIdentity{}
	if err == nil {
		if err = json.Unmarshal(b, &ids); err != nil {
			return err
		}
	}
	h.identities, h.identityLoaded = ids, true
	return nil
}

// applyIdentities runs only over the node's authenticated manager RPC channel.
// Commit the slot binding before starting a successor; stale revisions cannot reopen a retired ID.
func (h *Host) applyIdentities(slots []proto.PluginNodeIdentity) error {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	if err := h.loadIdentities(); err != nil {
		return err
	}
	if len(slots) == 0 {
		return nil
	}
	next := map[string]proto.PluginNodeIdentity{}
	for k, v := range h.identities {
		next[k] = v
	}
	seen := map[string]bool{}
	reset := map[string]bool{}
	for _, s := range slots {
		id, slot := s.ID.String(), s.StorageID.String()
		if s.Retired || !extension.ValidID(id) || !extension.ValidID(slot) || s.Revision <= 0 || seen[slot] {
			return errors.New("invalid extension identity slot")
		}
		seen[slot] = true
		if old, ok := next[slot]; ok && (s.Revision < old.Revision || s.Revision == old.Revision && s.ID != old.ID) {
			return errors.New("stale extension identity revision")
		}
		if _, err := os.Lstat(filepath.Join(h.dir, slot)); err == nil && !h.owns(slot) {
			return errors.New("extension slot is not owned by this node")
		}
		for key, old := range next {
			if key != slot && old.ID != s.ID {
				continue
			}
			if s.Revision < old.Revision || s.InstalledAt < old.InstalledAt {
				return errors.New("stale extension installation")
			}
			if key != slot && s.InstalledAt <= old.InstalledAt {
				return errors.New("extension identity belongs to another slot")
			}
			if old.Retired && key == slot && s.InstalledAt <= old.InstalledAt {
				return errors.New("retired extension installation")
			}
			if s.InstalledAt > old.InstalledAt && s.Revision > old.Revision {
				reset[key] = true // Explicit uninstall/reinstall, never an identity upgrade.
				if key != slot {
					old.Retired = true
					next[key] = old
				}
			}
		}
		next[slot] = s
	}
	public := map[proto.PluginNodeExtensionID]string{}
	for slot, s := range next {
		if s.Retired {
			continue
		}
		if other, ok := public[s.ID]; ok && other != slot {
			return errors.New("extension identity belongs to another slot")
		}
		public[s.ID] = slot
	}
	h.mu.Lock()
	var resetRuns []string
	for id, r := range h.running {
		if reset[r.spec.StorageKey()] {
			resetRuns = append(resetRuns, id)
		}
	}
	h.mu.Unlock()
	for _, id := range resetRuns {
		h.stop(id)
	}
	for slot := range reset {
		if h.owns(slot) {
			if err := os.RemoveAll(filepath.Join(h.dir, slot)); err != nil {
				return err
			}
		}
	}
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(h.dir, ".identities-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(name, filepath.Join(h.dir, ".identities.json")); err != nil {
		return err
	}
	h.identities = next
	h.mu.Lock()
	var retire []string
	for id, r := range h.running {
		if s, ok := next[r.spec.StorageKey()]; ok && (s.ID.String() != id || r.spec.Revision != s.Revision) {
			retire = append(retire, id)
		}
	}
	h.mu.Unlock()
	for _, id := range retire {
		h.stop(id)
	}
	return nil
}

// checkIdentity is called with lifecycle held. Empty fields retain the same-ID wire protocol.
func (h *Host) checkIdentity(id, slot string, revision int64) error {
	if err := h.loadIdentities(); err != nil {
		return err
	}
	if !extension.ValidID(slot) {
		return errors.New("invalid extension storage slot")
	}
	for key, s := range h.identities {
		if !s.Retired && s.ID.String() == id && key != slot {
			return errors.New("extension identity belongs to another slot")
		}
	}
	if s, ok := h.identities[slot]; ok {
		if s.Retired || s.ID.String() != id || s.Revision != revision {
			return errors.New("stale extension identity revision")
		}
	} else if slot != id || revision != 0 {
		return errors.New("extension identity has not been committed on this node")
	}
	return nil
}
