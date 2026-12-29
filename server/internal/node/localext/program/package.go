package program

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/proto"
)

func (h *Host) versionDir(id, version string) string {
	return filepath.Join(h.dir, id, version)
}
func (h *Host) dataDir(id string) string { return filepath.Join(h.dir, id, "data") }

// own makes id's directory, marked as this node's (ownMark): the only kind sync removes.
func (h *Host) own(id string) error {
	at := filepath.Join(h.dir, id)
	if st, err := os.Lstat(at); err == nil && (!st.IsDir() || !h.owns(id)) {
		return errors.New("extension slot is not owned by this node")
	}
	if err := os.MkdirAll(at, 0o700); err != nil {
		return err
	}
	mark := filepath.Join(at, ownMark)
	if _, err := os.Stat(mark); err == nil {
		return nil
	}
	return os.WriteFile(mark, []byte("plugin "+id+": a program the hub runs on this computer (node/plugins.go)\n"), 0o600)
}

// owns says whether id's directory is one this node made (not the hub's, nor anything else that is there).
func (h *Host) owns(id string) bool {
	return Owns(h.dir, id)
}

// has: the package of that version is here, and is the one with that digest.
func (h *Host) has(p proto.PluginNodeProgram) bool {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	if h.checkIdentity(p.ID.String(), p.StorageKey(), p.Revision) != nil {
		return false
	}
	if localext.CheckPluginProgram(p) != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(h.versionDir(p.StorageKey(), p.Version), ".persona-digest"))
	return err == nil && strings.TrimSpace(string(b)) == p.Digest
}

func (h *Host) begin(p proto.PluginNodePutBegin) (string, error) {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	if err := h.checkIdentity(p.ID.String(), p.StorageKey(), p.Revision); err != nil {
		return "", err
	}
	if err := localext.CheckPluginProgram(p.PluginNodeProgram); err != nil {
		return "", err
	}
	if p.Digest == "" || p.Size <= 0 || p.Size > extension.PackageMost {
		return "", fmt.Errorf("plugin %s: a package of %d bytes with a digest", p.ID, p.Size)
	}
	if err := os.MkdirAll(filepath.Join(h.dir, ".uploads"), 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Join(h.dir, ".uploads"), p.ID.String()+"-*.tgz")
	if err != nil {
		return "", err
	}
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropStaleLocked()
	h.uploads[id] = &upload{prog: p.PluginNodeProgram, size: p.Size, file: f, sum: sha256.New(), at: h.now()}
	return id, nil
}

// dropStaleLocked forgets uploads nobody went on with (a hub that went away halfway).
func (h *Host) dropStaleLocked() {
	for id, u := range h.uploads {
		if h.now().Sub(u.at) > uploadTTL {
			u.file.Close()
			_ = os.Remove(u.file.Name())
			delete(h.uploads, id)
		}
	}
}

func (h *Host) chunk(p proto.PluginNodePutChunk) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	u := h.uploads[p.UploadID.String()]
	switch {
	case u == nil:
		return errors.New("no such upload")
	case p.Offset != u.offset:
		return fmt.Errorf("chunk at %d, expected %d", p.Offset, u.offset)
	case u.offset+int64(len(p.Data)) > u.size:
		return errors.New("more than the package's size")
	}
	if _, err := u.file.Write(p.Data); err != nil {
		return err
	}
	u.sum.Write(p.Data)
	u.offset += int64(len(p.Data))
	u.at = h.now()
	return nil
}

func (h *Host) commit(uploadID string) error {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	// Take and forget the upload in one lock hold; the identity, size, digest and replacement checks below run
	// after releasing the run table but still under the lifecycle lock.
	h.mu.Lock()
	u := h.uploads[uploadID]
	delete(h.uploads, uploadID)
	h.mu.Unlock()
	if u == nil {
		return errors.New("no such upload")
	}
	defer os.Remove(u.file.Name())
	u.file.Close()
	if err := h.checkIdentity(u.prog.ID.String(), u.prog.StorageKey(), u.prog.Revision); err != nil {
		return err
	}
	if u.offset != u.size {
		return fmt.Errorf("plugin %s: %d of %d bytes", u.prog.ID, u.offset, u.size)
	}
	if got := hex.EncodeToString(u.sum.Sum(nil)); got != u.prog.Digest {
		return fmt.Errorf("plugin %s: the package's sha256 is %s, not %s", u.prog.ID, got, u.prog.Digest)
	}
	if err := h.own(u.prog.StorageKey()); err != nil {
		return err
	}
	dir := h.versionDir(u.prog.StorageKey(), u.prog.Version)
	tmp := dir + ".unpacking"
	_ = os.RemoveAll(tmp)
	if err := extension.UnpackNodePackage(u.file.Name(), tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return fmt.Errorf("plugin %s: %w", u.prog.ID, err)
	}
	if err := os.WriteFile(filepath.Join(tmp, ".persona-digest"), []byte(u.prog.Digest+"\n"), 0o644); err != nil {
		return err
	}
	h.mu.Lock()
	r := h.running[u.prog.ID.String()]
	busy := r != nil && r.spec.Version == u.prog.Version
	h.mu.Unlock()
	if busy { // the same version with other bytes (a package rebuilt): stop it before its files change under it
		h.stop(u.prog.ID.String())
	}
	_ = os.RemoveAll(dir)
	return os.Rename(tmp, dir)
}
