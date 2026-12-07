//go:build !persona_without_cache_monitor && !persona_core_only

package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

var errLocalUsageScope = errors.New("local usage scope is unavailable")

// PrepareLocalUsage snapshots the privacy exclusions before a scan or a cache hit.
// The host supplies the registered spaces' relative paths.
func PrepareLocalUsage(tracks []string) ([32]byte, func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error), error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || os.Getenv(nodeSessionDirEnv) != "" {
		return [32]byte{}, nil, errLocalUsageScope
	}
	n := &Node{home: home, dir: identity.DataDir(home)}
	guard, err := newUsageGuard(n, tracks)
	if err != nil {
		return [32]byte{}, nil, err
	}
	key := sha256.Sum256([]byte(home + "\x00" + n.dir + "\x00" + strings.Join(guard.roots, "\x00") + "\x00\x00" + strings.Join(guard.blocked, "\x00")))
	return key, func(ctx context.Context, start, end time.Time) ([]tokenuse.Record, error) {
		return n.readLocalUsage(ctx, guard, start, end)
	}, nil
}

func (n *Node) readLocalUsage(ctx context.Context, guard *localUsageGuard, start, end time.Time) ([]tokenuse.Record, error) {
	// Reuse the upstream path discovery and parsers, including the archived
	// segments of any thread with activity in the requested window.
	var records []tokenuse.Record
	seen := map[string]bool{}
	for _, ad := range n.usageAdapters() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		paths := ad.paths(n, start)
		active := map[string]bool{}
		for i := range paths {
			p := paths[i]
			real, ok := guard.resolve(p)
			if !ok || seen[real] {
				paths[i] = ""
				continue
			}
			st, err := os.Stat(real)
			if err != nil || !st.Mode().IsRegular() {
				paths[i] = ""
				continue
			}
			if !st.ModTime().Before(start) {
				active[ad.session(p)] = true
			}
		}
		for _, p := range paths {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if p == "" || !active[ad.session(p)] {
				continue
			}
			real, ok := guard.resolve(p)
			if !ok || seen[real] {
				continue
			}
			got, readable := readLocalUsageFile(ctx, guard, ad, p, start, end)
			if readable {
				seen[real] = true
				records = append(records, got...)
			}
		}
	}
	opencode, err := readLocalOpencode(ctx, guard, n.opencodeDB(), start, end)
	if err != nil {
		return nil, err
	}
	return append(records, opencode...), ctx.Err()
}

type localUsageGuard struct {
	home, realHome string
	roots          []string
	blocked        []string
}

func newUsageGuard(n *Node, tracks []string) (*localUsageGuard, error) {
	guard := &localUsageGuard{home: n.home, realHome: realHome(n.home)}
	for _, path := range []string{n.dir, filepath.Join(n.home, ".persona"), filepath.Join(n.home, compat.StateDir)} {
		b, err := os.ReadFile(filepath.Join(path, blockedAgentDirsFile))
		if err == nil {
			var patterns []string
			if json.Unmarshal(b, &patterns) != nil {
				return nil, errLocalUsageScope
			}
			for _, p := range patterns {
				if !proto.ValidDirPattern(p) {
					return nil, errLocalUsageScope
				}
			}
			guard.blocked = append(guard.blocked, patterns...)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, errLocalUsageScope
		}
		for _, track := range tracks {
			if !filepath.IsLocal(track) || track == "." {
				return nil, errLocalUsageScope
			}
			guard.roots = append(guard.roots, filepath.Join(path, track))
		}
		guard.roots = append(guard.roots, filepath.Join(path, identity.SpaceHealth))
		entries, err := os.ReadDir(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errLocalUsageScope
		}
		for _, entry := range entries {
			if name := entry.Name(); identity.IsManagerDirName(name, identity.SpaceHealth) || identity.IsManagerDirName(name, "tracks") {
				root := filepath.Join(path, name)
				guard.roots = append(guard.roots, root)
				// Track directories can themselves be symlinks.
				if identity.IsManagerDirName(name, "tracks") {
					children, err := os.ReadDir(root)
					if err != nil && !errors.Is(err, os.ErrNotExist) {
						return nil, errLocalUsageScope
					}
					for _, c := range children {
						if c.Type()&os.ModeSymlink != 0 {
							guard.roots = append(guard.roots, filepath.Join(root, c.Name()))
						}
					}
				}
			}
		}
	}
	for p := range identity.TrackDirs() {
		guard.roots = append(guard.roots, p)
	}
	for _, p := range slices.Clone(guard.roots) {
		real, err := filepath.EvalSymlinks(p)
		if err == nil {
			guard.roots = append(guard.roots, real)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, errLocalUsageScope
		}
	}
	slices.Sort(guard.roots)
	guard.roots = slices.Compact(guard.roots)
	slices.Sort(guard.blocked)
	guard.blocked = slices.Compact(guard.blocked)
	return guard, nil
}

func (g *localUsageGuard) denied(path string) bool {
	if proto.DirPatternMatchedOn(path, g.home, g.realHome, g.blocked) != "" {
		return true
	}
	// Case-insensitive comparison also covers case-insensitive macOS volumes.
	folded := strings.ToLower(path)
	for _, root := range g.roots {
		if pathWithin(folded, strings.ToLower(root)) {
			return true
		}
	}
	return identity.InSpace(path)
}

func (g *localUsageGuard) resolve(path string) (string, bool) {
	if !filepath.IsAbs(path) || g.denied(filepath.Clean(path)) {
		return "", false
	}
	real, err := filepath.EvalSymlinks(path)
	return real, err == nil && !g.denied(real)
}

func (g *localUsageGuard) allowCwd(cwd string) bool {
	real, ok := g.resolve(cwd)
	if !ok {
		return false
	}
	st, err := os.Stat(real)
	return err == nil && st.IsDir()
}

func (g *localUsageGuard) open(path string) (*os.File, bool) {
	real, ok := g.resolve(path)
	if !ok {
		return nil, false
	}
	st, err := os.Stat(real)
	if err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, false
	}
	got, err := f.Stat()
	if err != nil || !os.SameFile(st, got) {
		f.Close()
		return nil, false
	}
	return f, true
}

func (g *localUsageGuard) headerCwd(path string) string {
	f, ok := g.open(path)
	if !ok {
		return ""
	}
	defer f.Close()
	r, closeReader, err := codexRolloutReader(f)
	if err != nil {
		return ""
	}
	defer closeReader()
	return scopeTranscriptCwd(r)
}

// usageFileCwd checks Claude's enclosing session separately for subagents and
// workflows. AGY supplies its start directory in the session sidecar.
func (g *localUsageGuard) usageFileCwd(ad usageAdapter, path string) string {
	switch ad.agent() {
	case tokenuse.Claude:
		session := ad.session(path)
		for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			if filepath.Base(dir) == session {
				return g.headerCwd(filepath.Join(filepath.Dir(dir), session+".jsonl"))
			}
		}
	case "agy":
		dir := agyUsageConvDir(path)
		if dir == "" {
			return ""
		}
		f, ok := g.open(filepath.Join(dir, ".persona-session.json"))
		if !ok {
			return ""
		}
		defer f.Close()
		var meta struct {
			Cwd string `json:"cwd"`
		}
		if json.NewDecoder(io.LimitReader(f, scopeTranscriptHeaderLimit)).Decode(&meta) == nil {
			return meta.Cwd
		}
		return ""
	}
	return g.headerCwd(path)
}

func (g *localUsageGuard) allowUsageLine(line []byte, checked map[string]bool) bool {
	if !bytes.Contains(line, []byte(`"cwd"`)) && !bytes.Contains(line, []byte(`"forkedFrom"`)) && !bytes.Contains(line, []byte(`"forked_from_id"`)) {
		return true
	}
	var meta struct {
		Type       string          `json:"type"`
		Cwd        string          `json:"cwd"`
		ForkedFrom json.RawMessage `json:"forkedFrom"`
		Payload    json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(line, &meta) != nil || usageFork(meta.ForkedFrom) {
		return false // a copied history may have started in another space
	}
	var payload struct {
		Cwd        string          `json:"cwd"`
		ForkedFrom json.RawMessage `json:"forked_from_id"`
	}
	if (meta.Type == "session_meta" || meta.Type == "turn_context") && len(meta.Payload) > 0 {
		if json.Unmarshal(meta.Payload, &payload) != nil || usageFork(payload.ForkedFrom) {
			return false
		}
	}
	for _, cwd := range [...]string{meta.Cwd, payload.Cwd} {
		if cwd == "" {
			continue
		}
		allowed, ok := checked[cwd]
		if !ok {
			allowed = g.allowCwd(cwd)
			checked[cwd] = allowed
		}
		if !allowed {
			return false
		}
	}
	return true
}

func usageFork(raw json.RawMessage) bool {
	return len(raw) != 0 && !bytes.Equal(raw, []byte("null")) && !bytes.Equal(raw, []byte(`""`))
}

func readLocalUsageFile(ctx context.Context, g *localUsageGuard, ad usageAdapter, path string, start, end time.Time) ([]tokenuse.Record, bool) {
	cwd := g.usageFileCwd(ad, path)
	session := ad.session(path)
	if session == "" || !g.allowCwd(cwd) {
		return nil, false
	}
	f, ok := g.open(path)
	if !ok {
		return nil, false
	}
	defer f.Close()
	r, closeReader, err := codexRolloutReader(f)
	if err != nil {
		return nil, false
	}
	defer closeReader()

	checked := map[string]bool{cwd: true}
	parser := ad.parser()
	var out []tokenuse.Record
	var before, pending tokenuse.Record
	allowed := true
	keep := func(r tokenuse.Record) {
		if r.Time.IsZero() || !r.Time.Before(end) || r.Zero() {
			return
		}
		if r.Time.Before(start) {
			if !r.Time.Before(before.Time) {
				before = r
			}
			return
		}
		out = append(out, r)
	}
	eachLineAt(r, func(line []byte, _, _ int64) bool {
		allowed = ctx.Err() == nil && g.allowUsageLine(line, checked)
		if !allowed {
			return false
		}
		if rec, ok := parser.Line(line); ok {
			if rec.More {
				if pending.Key == rec.Key {
					pending.Tokens = pending.Tokens.Plus(rec.Tokens)
				}
			} else {
				keep(pending)
				rec.Session = session
				pending = rec
			}
		}
		return true
	})
	if !allowed || ctx.Err() != nil {
		return nil, false
	}
	keep(pending)
	if !before.Time.IsZero() {
		out = append(out, before)
	}
	return out, true
}
