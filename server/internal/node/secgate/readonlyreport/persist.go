package readonlyreport

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

const (
	persistVersion    = 1
	defaultGrantTTL   = 24 * time.Hour
	maxGrantTTL       = 7 * 24 * time.Hour
	maxPersistBytes   = 256 << 10
	maxPersistedCount = 256
	futureSkewLimit   = 5 * time.Minute
	ReissueGrace      = 30 * time.Second
)

type persistedState struct {
	Version int              `json:"version"`
	Grants  []persistedGrant `json:"grants"`
}

type persistedGrant struct {
	Token        string   `json:"token"`
	Pane         string   `json:"pane"`
	Session      string   `json:"session"`
	BinaryPaths  []string `json:"binary_paths,omitempty"`
	BinarySHA256 string   `json:"binary_sha256,omitempty"`
	BinaryDev    uint64   `json:"binary_dev,omitempty"`
	BinaryIno    uint64   `json:"binary_ino,omitempty"`
	HasFileID    bool     `json:"has_file_id,omitempty"`
	Verified     bool     `json:"verified,omitempty"`
	IssuedAt     int64    `json:"issued_at"`
	ExpiresAt    int64    `json:"expires_at"`
}

func (r *Registry) logPersist(format string, args ...any) {
	if r.logf != nil {
		r.logf(format, args...)
	}
}

func (r *Registry) loadPersistedLocked() error {
	if r.storePath == "" {
		return nil
	}
	dir := filepath.Dir(r.storePath)
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := checkPrivateDirOwner(dir, dirInfo); err != nil {
		return err
	}
	fileInfo, err := os.Lstat(r.storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := checkPrivateFileOwner(r.storePath, fileInfo); err != nil {
		return err
	}
	if fileInfo.Size() > maxPersistBytes {
		return fmt.Errorf("grant file %q exceeds size limit (%d bytes)", r.storePath, fileInfo.Size())
	}
	f, err := openNoFollowReadOnly(r.storePath)
	if err != nil {
		return err
	}
	defer f.Close()
	openedInfo, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(fileInfo, openedInfo) {
		return fmt.Errorf("grant file %q changed during open", r.storePath)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxPersistBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxPersistBytes {
		return fmt.Errorf("grant file %q exceeds size limit", r.storePath)
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("decode grant file %q: %w", r.storePath, err)
	}
	if st.Version != persistVersion {
		return fmt.Errorf("unsupported grant file version %d", st.Version)
	}
	if len(st.Grants) > maxPersistedCount {
		return fmt.Errorf("grant file %q has too many entries (%d)", r.storePath, len(st.Grants))
	}
	now := r.nowTime()
	if r.grants == nil {
		r.grants = map[string]*grant{}
	}
	seenPane := map[string]string{}
	seenSession := map[string]string{}
	for _, rec := range st.Grants {
		if !isHexToken(rec.Token) || rec.Pane == "" || rec.Session == "" ||
			!nodeclient.ValidSessionID(rec.Session) || codexask.IsWaitID(rec.Session) {
			continue
		}
		if rec.IssuedAt <= 0 || rec.ExpiresAt <= rec.IssuedAt {
			continue
		}
		issuedAt := time.Unix(rec.IssuedAt, 0)
		expiresAt := time.Unix(rec.ExpiresAt, 0)
		if !now.Before(expiresAt) || expiresAt.Sub(issuedAt) > maxGrantTTL || issuedAt.After(now.Add(futureSkewLimit)) {
			continue
		}
		bin, ok := r.restoreBinaryLocked(rec)
		if !ok {
			continue
		}
		if prev, dup := seenPane[rec.Pane]; dup {
			delete(r.grants, prev)
		}
		if prev, dup := seenSession[rec.Session]; dup {
			delete(r.grants, prev)
		}
		r.grants[rec.Token] = &grant{
			pane:      rec.Pane,
			session:   rec.Session,
			binary:    bin,
			verified:  rec.Verified,
			issuedAt:  issuedAt,
			expiresAt: expiresAt,
		}
		seenPane[rec.Pane] = rec.Token
		seenSession[rec.Session] = rec.Token
	}
	return nil
}

func (r *Registry) restoreBinaryLocked(rec persistedGrant) (binaryIdentity, bool) {
	if rec.BinarySHA256 != "" && !isSHA256Hex(rec.BinarySHA256) {
		return binaryIdentity{}, false
	}
	var paths []string
	for _, p := range rec.BinaryPaths {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		p = filepath.Clean(p)
		dup := false
		for _, have := range paths {
			if have == p {
				dup = true
				break
			}
		}
		if !dup {
			paths = append(paths, p)
		}
	}
	if rec.BinarySHA256 == "" && len(paths) == 0 {
		return binaryIdentity{}, false
	}
	id := binaryIdentity{
		paths:     paths,
		sha256:    rec.BinarySHA256,
		dev:       rec.BinaryDev,
		ino:       rec.BinaryIno,
		hasFileID: rec.HasFileID,
		restored:  true,
	}
	candidates := make([]string, 0, len(paths)*2)
	for _, p := range paths {
		candidates = append(candidates, p, p+".prev")
	}
	for _, candidate := range candidates {
		file, info := holdImage(candidate)
		if info == nil {
			continue
		}
		matched := false
		if rec.BinarySHA256 != "" {
			if digest, err := hashFileSHA256(candidate); err == nil && digest == rec.BinarySHA256 {
				matched = true
			}
		} else if rec.HasFileID && id.sameFileID(info) {
			matched = true
		}
		if !matched {
			if file != nil {
				_ = file.Close()
			}
			continue
		}
		id.info = r.keepLocked(file, info)
		if dev, ino, ok := fileIDOf(id.info); ok {
			id.dev, id.ino, id.hasFileID = dev, ino, true
		}
		break
	}
	return id, true
}

// persistLocked has the next Save write the grants as they are then.
func (r *Registry) persistLocked() { r.unsaved = r.storePath != "" }

// Save writes the grants down if any changed since they were last written. It returns once every change made before the
// call is written, by itself or by a Save already under way. No caller holds the registry's lock, and none should hold
// another that a reader waits for: it writes a file.
func (r *Registry) Save() {
	if r == nil {
		return
	}
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	r.mu.Lock()
	st, unsaved := r.takeUnsavedLocked()
	r.mu.Unlock()
	if unsaved {
		r.write(st)
	}
}

// takeUnsavedLocked is what is to be written, if anything is; it counts as written from here on.
func (r *Registry) takeUnsavedLocked() (st persistedState, unsaved bool) {
	if !r.unsaved {
		return st, false
	}
	r.unsaved = false
	return r.persistedLocked(), true
}

func (r *Registry) persistedLocked() persistedState {
	now := r.nowTime()
	st := persistedState{Version: persistVersion, Grants: []persistedGrant{}}
	for token, g := range r.grants {
		if g.pane == "" || g.session == "" || g.ready != nil ||
			!nodeclient.ValidSessionID(g.session) || codexask.IsWaitID(g.session) {
			continue
		}
		if !g.expiresAt.IsZero() && !now.Before(g.expiresAt) {
			continue
		}
		issuedAt := g.issuedAt
		if issuedAt.IsZero() {
			issuedAt = now
		}
		expiresAt := g.expiresAt
		if expiresAt.IsZero() {
			expiresAt = issuedAt.Add(defaultGrantTTL)
		}
		st.Grants = append(st.Grants, persistedGrant{
			Token:        token,
			Pane:         g.pane,
			Session:      g.session,
			BinaryPaths:  append([]string(nil), g.binary.paths...),
			BinarySHA256: g.binary.sha256,
			BinaryDev:    g.binary.dev,
			BinaryIno:    g.binary.ino,
			HasFileID:    g.binary.hasFileID,
			Verified:     g.verified,
			IssuedAt:     issuedAt.Unix(),
			ExpiresAt:    expiresAt.Unix(),
		})
	}
	return st
}

// write replaces the grant file with st. The caller holds saveMu, so an older table never comes after a newer one.
func (r *Registry) write(st persistedState) {
	dir := filepath.Dir(r.storePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.logPersist("readonlyreport: create grant dir: %v", err)
		return
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		r.logPersist("readonlyreport: stat grant dir: %v", err)
		return
	}
	if err := checkPrivateDirOwner(dir, dirInfo); err != nil {
		r.logPersist("readonlyreport: refuse persisting grants: %v", err)
		return
	}
	if curInfo, err := os.Lstat(r.storePath); err == nil {
		if err := checkPrivateFileOwner(r.storePath, curInfo); err != nil {
			r.logPersist("readonlyreport: refuse overwriting unsafe grant file: %v", err)
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		r.logPersist("readonlyreport: stat grant file: %v", err)
		return
	}
	data, err := json.Marshal(st)
	if err != nil {
		r.logPersist("readonlyreport: marshal grants: %v", err)
		return
	}
	suffix, err := randomTempSuffix()
	if err != nil {
		r.logPersist("readonlyreport: temp suffix: %v", err)
		return
	}
	tmp := r.storePath + ".tmp-" + suffix
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		r.logPersist("readonlyreport: create temp grant file: %v", err)
		return
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		r.logPersist("readonlyreport: write temp grant file: %v", err)
		return
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		r.logPersist("readonlyreport: sync temp grant file: %v", err)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		r.logPersist("readonlyreport: close temp grant file: %v", err)
		return
	}
	if err := os.Rename(tmp, r.storePath); err != nil {
		_ = os.Remove(tmp)
		r.logPersist("readonlyreport: rename grant file: %v", err)
	}
}
