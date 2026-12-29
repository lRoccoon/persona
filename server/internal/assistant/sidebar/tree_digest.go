package sidebar

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// DirectionTreeDigestWithProgress hashes both wire layouts together with a deterministic fingerprint
// of the tree's direction and space-supervisor progress snapshots. When progress is empty, it
// returns the same digest as DirectionTreeDigest.
func DirectionTreeDigestWithProgress(current, legacy []byte, progress map[string]assistantwire.LeaderProgressSnapshot) [sha256.Size]byte {
	if len(progress) == 0 {
		return DirectionTreeDigest(current, legacy)
	}
	hash := sha256.New()
	_, _ = io.WriteString(hash, "direction-tree-progress\x00")
	writeDigestBytes(hash, current)
	writeDigestBytes(hash, legacy)
	writeDirectionProgressDigest(hash, progress)
	return [sha256.Size]byte(hash.Sum(nil))
}

// WithLocked acquires mu, checks load, and passes get() to visit while the lock is held.
func WithLocked[M any](mu *sync.Mutex, load func() bool, get func() M, visit func(M)) bool {
	mu.Lock()
	defer mu.Unlock()
	if !load() {
		return false
	}
	visit(get())
	return true
}

// BuildDirectionTree marshals the current and legacy tree layouts, collects session/machine indexes
// and progress snapshots for the tree's groups and space supervisors, and computes the broadcast digest.
func BuildDirectionTree[G, S, D, SP any](
	current, legacy any,
	groups []G,
	groupMeta func(G) (id string, secretary bool, sessions []S),
	sessionMachine func(S) string,
	withDirs func(func(map[string]*D)) bool,
	dirProgress func(*D) *assistantwire.LeaderProgressSnapshot,
	spaces []SP,
	spaceKey func(SP) string,
	withSpaces func(func(map[string]assistantwire.LeaderProgressSnapshot)) bool,
) (body, legacyBody []byte, digest [sha256.Size]byte, sessions map[string][]S, machines map[string]bool, complete, ok bool) {
	raw, err := json.Marshal(current)
	if err != nil {
		return nil, nil, [sha256.Size]byte{}, nil, nil, false, false
	}
	leg, err := json.Marshal(legacy)
	if err != nil {
		return nil, nil, [sha256.Size]byte{}, nil, nil, false, false
	}
	sessions, machines = map[string][]S{}, map[string]bool{}
	var dirIDs []string
	for _, g := range groups {
		id, secretary, groupSessions := groupMeta(g)
		if !secretary && id != "" {
			dirIDs = append(dirIDs, id)
		}
		if len(groupSessions) > 0 {
			sessions[id] = groupSessions
		}
		for _, s := range groupSessions {
			machines[sessionMachine(s)] = true
		}
	}
	var progress map[string]assistantwire.LeaderProgressSnapshot
	put := func(key string, p assistantwire.LeaderProgressSnapshot) {
		if progress == nil {
			progress = make(map[string]assistantwire.LeaderProgressSnapshot)
		}
		p.Links = slices.Clone(p.Links)
		progress[key] = p
	}
	complete = true
	if len(dirIDs) > 0 && withDirs != nil {
		if !withDirs(func(m map[string]*D) {
			for _, id := range dirIDs {
				if d := m[id]; d != nil {
					if p := dirProgress(d); p != nil {
						put("dir:"+id, *p)
					}
				}
			}
		}) {
			complete = false
		}
	}
	if len(spaces) > 0 && withSpaces != nil {
		if !withSpaces(func(m map[string]assistantwire.LeaderProgressSnapshot) {
			for _, sp := range spaces {
				key := spaceKey(sp)
				if p, exists := m[key]; exists {
					put("space:"+key, p)
				}
			}
		}) {
			complete = false
		}
	}
	digest = DirectionTreeDigestWithProgress(raw, leg, progress)
	return append(raw, '\n'), append(leg, '\n'), digest, sessions, machines, complete, true
}

func writeDirectionProgressDigest(w io.Writer, progress map[string]assistantwire.LeaderProgressSnapshot) {
	keys := slices.Sorted(maps.Keys(progress))
	writeDigestU64(w, uint64(len(keys)))
	for _, key := range keys {
		p := progress[key]
		writeDigestString(w, key)
		writeDigestString(w, p.Reached)
		writeDigestString(w, p.Doing)
		writeDigestString(w, p.NeedsYou)
		writeDigestU64(w, uint64(len(p.Links)))
		for _, link := range p.Links {
			writeDigestString(w, link)
		}
		if p.At.IsZero() {
			writeDigestU64(w, 0)
		} else {
			writeDigestU64(w, 1)
			writeDigestString(w, p.At.UTC().Format(time.RFC3339Nano))
		}
	}
}

func writeDigestU64(w io.Writer, v uint64) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], v)
	_, _ = w.Write(buf[:])
}

func writeDigestBytes(w io.Writer, b []byte) {
	writeDigestU64(w, uint64(len(b)))
	_, _ = w.Write(b)
}

func writeDigestString(w io.Writer, s string) {
	writeDigestU64(w, uint64(len(s)))
	_, _ = io.WriteString(w, s)
}
