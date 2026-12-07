package hub

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/secretkey"
)

const artifactLinkSealInfo = "persona/artifacts/link-seal/v1"

var errArtifactLinkKeyUnavailable = errors.New("published link decryption key unavailable")

type artifactsRuntimeState struct {
	paused atomic.Bool

	ingress artifactIngress

	viewsMu sync.Mutex
	views   map[string]*db.ArtifactViewDelta

	// memBlobs is used only when hub.cfg.dir == "" (in-memory tests without a data dir).
	memMu    sync.RWMutex
	memBlobs map[string][]byte

	// uploads tracks in-progress chunked bus blob uploads keyed by manager + sha256.
	uploadsMu sync.Mutex
	uploads   map[string]*artifactChunkUpload
}

type artifactChunkUpload struct {
	sha256     string
	totalBytes int64
	received   int64
	tmpPath    string
	buf        []byte
	updatedAt  time.Time
}

func (h *Hub) artifactStore() (*db.DB, bool) {
	if s, ok := h.store.(*db.DB); ok && s != nil {
		return s, true
	}
	return nil, false
}

func deriveArtifactLinkKey(rawKey []byte) ([]byte, error) {
	if len(rawKey) != secretkey.Size {
		return nil, errArtifactLinkKeyUnavailable
	}
	return hkdf.Key(sha256.New, rawKey, nil, artifactLinkSealInfo, secretkey.Size)
}

// sealArtifactLinkToken encrypts a raw capability token with a dedicated 32-byte key
// derived from the hub's secret.key using HKDF-SHA256 ("persona/artifacts/link-seal/v1").
// It never encrypts with the raw secret.key directly.
func (h *Hub) sealArtifactLinkToken(plain string) (string, error) {
	var rawKey []byte
	var err error
	if h.cfg != nil && h.cfg.dir != "" {
		keyPath := filepath.Join(h.cfg.dir, "secret.key")
		rawKey, err = secretkey.ReadKey(keyPath)
		if errors.Is(err, os.ErrNotExist) {
			// Ensure secret.key exists on first write.
			rawKey, err = h.secretBox().Key()
		}
	} else {
		rawKey, err = h.secretBox().Key()
	}
	if err != nil {
		return "", err
	}
	derived, err := deriveArtifactLinkKey(rawKey)
	if err != nil {
		return "", err
	}
	return secretkey.SealWith(derived, plain)
}

// openArtifactLinkToken decrypts a stored capability token using the HKDF-derived key
// read from the hub's current secret.key on disk. When secret.key is missing, it does
// NOT recreate the file and returns errArtifactLinkKeyUnavailable.
func (h *Hub) openArtifactLinkToken(sealed string) (string, error) {
	if sealed == "" {
		return "", errArtifactLinkKeyUnavailable
	}
	var rawKey []byte
	var err error
	if h.cfg != nil && h.cfg.dir != "" {
		rawKey, err = secretkey.ReadKey(filepath.Join(h.cfg.dir, "secret.key"))
		if err != nil {
			return "", fmt.Errorf("%w: %v", errArtifactLinkKeyUnavailable, err)
		}
	} else {
		rawKey, err = h.secretBox().Key()
		if err != nil {
			return "", fmt.Errorf("%w: %v", errArtifactLinkKeyUnavailable, err)
		}
	}
	derived, err := deriveArtifactLinkKey(rawKey)
	if err != nil {
		return "", errArtifactLinkKeyUnavailable
	}
	plain, err := secretkey.OpenWith(derived, sealed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errArtifactLinkKeyUnavailable, err)
	}
	return plain, nil
}

func isValidArtifactSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (h *Hub) artifactBlobPath(sha256Hex string) (string, error) {
	if !isValidArtifactSHA256(sha256Hex) {
		return "", errors.New("invalid blob sha256")
	}
	if h.cfg == nil || h.cfg.dir == "" {
		return "", nil
	}
	return filepath.Join(h.cfg.dir, "artifacts", "blobs", sha256Hex[:2], sha256Hex), nil
}

func (h *Hub) artifactBlobExistsOnDisk(sha256Hex string) bool {
	if !isValidArtifactSHA256(sha256Hex) {
		return false
	}
	if h.cfg == nil || h.cfg.dir == "" {
		h.artifacts.memMu.RLock()
		_, ok := h.artifacts.memBlobs[sha256Hex]
		h.artifacts.memMu.RUnlock()
		return ok
	}
	p, err := h.artifactBlobPath(sha256Hex)
	if err != nil || p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func (h *Hub) putArtifactBlobBytes(ctx context.Context, data []byte, maxTotalHubBytes int64, now time.Time) (string, error) {
	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])

	if s, ok := h.artifactStore(); ok {
		if err := s.UpsertArtifactBlobWithQuota(ctx, shaHex, int64(len(data)), maxTotalHubBytes, now); err != nil {
			return "", err
		}
	}

	if h.cfg == nil || h.cfg.dir == "" {
		h.artifacts.memMu.Lock()
		if h.artifacts.memBlobs == nil {
			h.artifacts.memBlobs = map[string][]byte{}
		}
		cp := make([]byte, len(data))
		copy(cp, data)
		h.artifacts.memBlobs[shaHex] = cp
		h.artifacts.memMu.Unlock()
		return shaHex, nil
	}

	dst, err := h.artifactBlobPath(shaHex)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(dst); err == nil && st.Mode().IsRegular() && st.Size() == int64(len(data)) {
		return shaHex, nil
	}
	tmpDir := filepath.Join(h.cfg.dir, "artifacts", "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(tmpDir, "blob-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	return shaHex, nil
}

func (h *Hub) readArtifactBlob(sha256Hex string) ([]byte, error) {
	if !isValidArtifactSHA256(sha256Hex) {
		return nil, os.ErrNotExist
	}
	if h.cfg == nil || h.cfg.dir == "" {
		h.artifacts.memMu.RLock()
		b, ok := h.artifacts.memBlobs[sha256Hex]
		h.artifacts.memMu.RUnlock()
		if !ok {
			return nil, os.ErrNotExist
		}
		return b, nil
	}
	p, err := h.artifactBlobPath(sha256Hex)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

func (h *Hub) removeArtifactBlob(sha256Hex string) {
	if !isValidArtifactSHA256(sha256Hex) {
		return
	}
	if h.cfg == nil || h.cfg.dir == "" {
		h.artifacts.memMu.Lock()
		delete(h.artifacts.memBlobs, sha256Hex)
		h.artifacts.memMu.Unlock()
		return
	}
	if p, err := h.artifactBlobPath(sha256Hex); err == nil && p != "" {
		_ = os.Remove(p)
	}
}

func (h *Hub) clearArtifactViews(artifactID string) {
	if artifactID == "" {
		return
	}
	h.artifacts.viewsMu.Lock()
	delete(h.artifacts.views, artifactID)
	h.artifacts.viewsMu.Unlock()
}

func (h *Hub) recordArtifactView(artifactID string, now time.Time) {
	if artifactID == "" {
		return
	}
	h.artifacts.viewsMu.Lock()
	if h.artifacts.views == nil {
		h.artifacts.views = map[string]*db.ArtifactViewDelta{}
	}
	d := h.artifacts.views[artifactID]
	if d == nil {
		d = &db.ArtifactViewDelta{ArtifactID: artifactID}
		h.artifacts.views[artifactID] = d
	}
	d.Count++
	if now.After(d.LastAt) {
		d.LastAt = now
	}
	h.artifacts.viewsMu.Unlock()
}

func (h *Hub) flushArtifactViews(ctx context.Context) {
	h.artifacts.viewsMu.Lock()
	if len(h.artifacts.views) == 0 {
		h.artifacts.viewsMu.Unlock()
		return
	}
	batch := make([]db.ArtifactViewDelta, 0, len(h.artifacts.views))
	for _, v := range h.artifacts.views {
		batch = append(batch, *v)
	}
	h.artifacts.views = map[string]*db.ArtifactViewDelta{}
	h.artifacts.viewsMu.Unlock()

	s, ok := h.artifactStore()
	if !ok {
		return
	}
	if err := s.FlushArtifactViewCounts(ctx, batch); err != nil {
		// Put back on failure so counts aren't lost silently.
		h.artifacts.viewsMu.Lock()
		if h.artifacts.views == nil {
			h.artifacts.views = map[string]*db.ArtifactViewDelta{}
		}
		for _, item := range batch {
			d := h.artifacts.views[item.ArtifactID]
			if d == nil {
				cp := item
				h.artifacts.views[item.ArtifactID] = &cp
			} else {
				d.Count += item.Count
				if item.LastAt.After(d.LastAt) {
					d.LastAt = item.LastAt
				}
			}
		}
		h.artifacts.viewsMu.Unlock()
	}
}

const artifactGlobalPauseSetting = "artifacts.global_pause"

type artifactPauseSetting struct {
	Paused    bool      `json:"paused"`
	Reason    string    `json:"reason,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	By        string    `json:"by,omitempty"`
}

func (h *Hub) loadArtifactPause(ctx context.Context) {
	if h.store == nil {
		return
	}
	var st artifactPauseSetting
	if ok, err := h.store.Setting(ctx, artifactGlobalPauseSetting, &st); err == nil && ok {
		h.artifacts.paused.Store(st.Paused)
	}
}

func (h *Hub) artifactsMaintenanceLoop(ctx context.Context) {
	viewTicker := time.NewTicker(20 * time.Second)
	gcTicker := time.NewTicker(10 * time.Minute)
	defer viewTicker.Stop()
	defer gcTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			h.flushArtifactViews(fctx)
			cancel()
			return
		case <-viewTicker.C:
			fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			h.flushArtifactViews(fctx)
			cancel()
		case now := <-gcTicker.C:
			s, ok := h.artifactStore()
			if !ok {
				continue
			}
			gctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			deleted, err := s.SweepArtifactGarbage(gctx, now.UTC(), now.UTC().Add(-time.Hour))
			cancel()
			if err == nil {
				for _, sha := range deleted {
					h.removeArtifactBlob(sha)
				}
			}
			h.pruneStaleArtifactUploads(now)
		}
	}
}

func (h *Hub) pruneStaleArtifactUploads(now time.Time) {
	h.artifacts.uploadsMu.Lock()
	defer h.artifacts.uploadsMu.Unlock()
	for k, u := range h.artifacts.uploads {
		if now.Sub(u.updatedAt) > 15*time.Minute {
			if u.tmpPath != "" {
				_ = os.Remove(u.tmpPath)
			}
			delete(h.artifacts.uploads, k)
		}
	}
}
