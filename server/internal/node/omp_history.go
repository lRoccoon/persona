package node

// omp's full on-disk catalog for sessions.history (runtime coverage wave 2, issue #24036). The live list's scan in
// ompdisk.go is deliberately bounded (ompDiskDays / ompDiskMax) because it runs on every list pass; the history
// window must see every stopped session whatever its age or count, and a session that aged out of the recent scan
// still has to answer session.items. This index globs the same sessions tree without the age/count cap and caches
// parsed heads by mtime/size exactly like the recent scan.
//
// Nothing of the conversation leaves this machine through the index: a row carries the title, the cwd and the time,
// no words; the transcript reader in omp_transcript.go maps the file's entries only when an items call asks.

import (
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
)

// ompFullEvery bounds how often the uncapped catalog is rescanned. History pages and old-session item reads share
// the cache; a changed file is picked up on the next scan after the TTL.
const ompFullEvery = 30 * time.Second

// ompFullIndex is the uncapped scan of one agent directory's sessions tree.
type ompFullIndex struct {
	mu      sync.Mutex
	dir     string
	at      time.Time
	entries map[string]ompDiskEntry // path -> cached head parse (same entry type as the recent scan)
	byID    map[string]ompDiskSession
	order   []ompDiskSession // newest first
}

// ompFull returns this node's full-catalog index, made on first use (tests build Nodes by hand).
func (n *Node) ompFull() *ompFullIndex {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ompFullIndex == nil {
		n.ompFullIndex = &ompFullIndex{}
	}
	return n.ompFullIndex
}

// sessions returns every omp session file under dir, newest first, deduplicated by session id (the newest file wins
// when the same session is copied into two encoded-cwd directories). A scan error keeps the last catalog.
func (d *ompFullIndex) sessions(dir string) []ompDiskSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dir == dir && time.Since(d.at) < ompFullEvery {
		return d.order
	}
	if d.dir != dir {
		d.entries, d.byID, d.order = nil, nil, nil
	}
	if d.entries == nil {
		d.entries = map[string]ompDiskEntry{}
	}
	files, err := filepath.Glob(filepath.Join(dir, "*", "*.jsonl"))
	if err != nil {
		return d.order
	}
	type cand struct {
		path string
		mod  time.Time
		size int64
	}
	var cands []cand
	for _, p := range files {
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		cands = append(cands, cand{p, st.ModTime(), st.Size()})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].mod.After(cands[j].mod) })
	kept := make(map[string]ompDiskEntry, len(cands))
	byID := make(map[string]ompDiskSession, len(cands))
	var order []ompDiskSession
	for _, c := range cands {
		var s ompDiskSession
		if e, ok := d.entries[c.path]; ok && e.mtime.Equal(c.mod) && e.size == c.size {
			s = e.s
		} else {
			s = readOmpSession(c.path)
			s.Modified = c.mod
		}
		kept[c.path] = ompDiskEntry{mtime: c.mod, size: c.size, s: s}
		if s.ID == "" {
			continue
		}
		if _, exists := byID[s.ID]; exists {
			continue // cands are newest first: the first file for an id is the newest
		}
		byID[s.ID] = s
		order = append(order, s)
	}
	d.entries, d.byID, d.order = kept, byID, order
	d.dir, d.at = dir, time.Now()
	return order
}

// ompDiskAny resolves an omp session id to its file: the recent bounded scan first (its cache is warm on list
// passes), then the uncapped catalog for sessions older than the 7-day / 80-row live window.
func (n *Node) ompDiskAny(id string) (ompDiskSession, bool) {
	if id == "" {
		return ompDiskSession{}, false
	}
	if s, ok := n.ompDiskSession(id); ok {
		return s, true
	}
	dir := filepath.Join(ompAgentDir(n.home), "sessions")
	for _, s := range n.ompFull().sessions(dir) {
		if s.ID == id {
			return s, true
		}
	}
	return ompDiskSession{}, false
}

// ompHistory lists every stopped omp session updated in the window, whatever its age or count. It is the uncapped
// counterpart of ompOfflineRows. runtimeIDs names session ids a connected omp-family runtime already serves through
// its own listHistory (the omp extension runs as runtime omp-<pid>); those rows are not duplicated here. A session
// a live omp pane may still be writing is left to the live row, exactly as the live list does.
func (n *Node) ompHistory(q sessionhistory.Query, ownedOnly bool, runtimeIDs map[string]bool) []sessionhistory.Item[sessionhistory.Row] {
	dir := filepath.Join(ompAgentDir(n.home), "sessions")
	keep := n.keptSessions()
	var out []sessionhistory.Item[sessionhistory.Row]
	for _, d := range n.ompFull().sessions(dir) {
		if d.ID == "" || runtimeIDs[d.ID] || n.ompDiskWrittenByLivePane(d) {
			continue
		}
		if ownedOnly && !n.state.ownsLaunch(d.ID) {
			continue
		}
		updated := d.Modified
		if !q.In(updated) {
			continue
		}
		if !n.sessionScopeAllows(d.Cwd) || n.restBlocked(d.ID, d.Cwd, keep) {
			continue
		}
		s := proto.Session{
			SessionID: d.ID, Agent: ompAgent, Launcher: ompAgent, Status: proto.StatusOffline,
			Title: d.Title, Cwd: d.Cwd, UpdatedAt: updated, Rev: updated.UnixMilli(),
			Capabilities: &proto.SessionCapabilities{Read: true},
		}
		var r sessionhistory.Row
		r.Session = s
		r.Source = historySourceOmp
		r.ActiveAt = updated
		out = append(out, historyItem(r))
	}
	return sessionhistory.Sorted(out)
}
