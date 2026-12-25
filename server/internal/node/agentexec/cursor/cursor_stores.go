package cursor

import (
	"context"
	"maps"
	"os"
	"strings"
	"sync"
	"time"
)

// PaneStore holds per-pane Cursor hook reports, launches, open-file probes, transcript path caches,
// and linked conversation IDs. Owned by agentexec/cursor so internal/node keeps thin wiring only.
type PaneStore struct {
	mu       sync.Mutex
	reports  map[string]PaneReport
	launches map[string]Launch
	guesses  map[string]Guess
	procs    map[string]ProcProbe
	paths    map[string]string
	missing  map[string]time.Time
	tails    map[string]Tail
	linked   map[string]string
}

func (c *PaneStore) NoteLaunch(pane, cwd string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.launches == nil {
		c.launches = map[string]Launch{}
	}
	c.launches[pane] = NewLaunch(cwd, at)
	delete(c.reports, pane)
	delete(c.guesses, pane)
	delete(c.procs, pane)
}

func (c *PaneStore) LaunchOf(pane string) (Launch, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, ok := c.launches[pane]
	return l, ok
}

func (c *PaneStore) HasLaunch(pane string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.launches[pane]
	return ok
}

func (c *PaneStore) LinkedIDs() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]bool, len(c.linked))
	for id := range c.linked {
		out[id] = true
	}
	return out
}

func (c *PaneStore) SetLinked(linked map[string]string) {
	c.mu.Lock()
	c.linked = linked
	c.mu.Unlock()
}

func (c *PaneStore) Report(pane string) (PaneReport, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.reports[pane]
	if !ok || r.Conversation() == "" {
		return PaneReport{}, false
	}
	if l, ok := c.launches[pane]; ok && r.At().Before(l.At()) {
		return PaneReport{}, false
	}
	return r, true
}

func (c *PaneStore) ApplyHook(pane string, h HookInput, transcriptPath string, now time.Time) (changed, ignore bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reports == nil {
		c.reports = map[string]PaneReport{}
	}
	prev, had := c.reports[pane]
	next, ignore := ApplyPaneHookEvent(prev, had, h, transcriptPath, now)
	if ignore {
		return false, true
	}
	c.reports[pane] = next
	delete(c.guesses, pane)
	delete(c.procs, pane)
	changed = prev.Conversation() != next.Conversation() || prev.TurnAt().IsZero() != next.TurnAt().IsZero() || prev.Command() != next.Command()
	return changed, false
}

func (c *PaneStore) ClaimedElsewhere(pane string) map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]bool{}
	for p, r := range c.reports {
		if p != pane && r.Conversation() != "" {
			out[r.Conversation()] = true
		}
	}
	for p, pr := range c.procs {
		if p != pane && pr.Native() != "" {
			out[pr.Native()] = true
		}
	}
	for p, g := range c.guesses {
		if p != pane && g.Native() != "" {
			out[g.Native()] = true
		}
	}
	return out
}

func (c *PaneStore) TranscriptOf(home, native string) string {
	c.mu.Lock()
	if p, ok := c.paths[native]; ok {
		c.mu.Unlock()
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
			return p
		}
		c.mu.Lock()
		delete(c.paths, native)
	}
	if at, ok := c.missing[native]; ok && time.Since(at) < cursorGuessEvery {
		c.mu.Unlock()
		return ""
	}
	c.mu.Unlock()
	found := FindTranscript(home, native)
	c.mu.Lock()
	defer c.mu.Unlock()
	if found == "" {
		if c.missing == nil {
			c.missing = map[string]time.Time{}
		}
		c.missing[native] = time.Now()
		return ""
	}
	if c.paths == nil {
		c.paths = map[string]string{}
	}
	c.paths[native] = found
	delete(c.missing, native)
	return found
}

func (c *PaneStore) ProcessConversation(home, paneID string, fgPID int) string {
	if fgPID <= 0 || paneID == "" {
		return ""
	}
	c.mu.Lock()
	p, ok := c.procs[paneID]
	c.mu.Unlock()
	if ok && p.PID() == fgPID && time.Since(p.Checked()) < cursorGuessEvery {
		return p.Native()
	}
	ctx, cancel := context.WithTimeout(context.Background(), cursorOpenFilesTimeout)
	files, readable := ECursorOpenFiles(ctx, fgPID)
	cancel()
	native := ""
	if readable {
		native = cursorOpenConversation(cursorRoot(home), files)
	}
	c.mu.Lock()
	if c.procs == nil {
		c.procs = map[string]ProcProbe{}
	}
	c.procs[paneID] = NewProcProbe(fgPID, native, time.Now())
	c.mu.Unlock()
	return native
}

func (c *PaneStore) Guess(home, paneID, title, agentCwd string, startOf func() (Launch, bool)) string {
	c.mu.Lock()
	g, tried := c.guesses[paneID]
	c.mu.Unlock()
	if tried && time.Since(g.Checked()) < cursorGuessEvery {
		return g.Native()
	}
	guess := ""
	if launch, ok := startOf(); ok {
		guess = GuessConversation(home, title, launch.At(), []string{launch.Cwd(), agentCwd}, c.ClaimedElsewhere(paneID), func(native string) string {
			return c.TranscriptOf(home, native)
		})
	}
	c.mu.Lock()
	if c.guesses == nil {
		c.guesses = map[string]Guess{}
	}
	c.guesses[paneID] = NewGuess(guess, time.Now())
	c.mu.Unlock()
	return guess
}

// ClearGuess removes any cached pane conversation guess so the next Guess rescans disk.
func (c *PaneStore) ClearGuess(paneID string) {
	c.mu.Lock()
	delete(c.guesses, paneID)
	c.mu.Unlock()
}

func (c *PaneStore) TranscriptEnded(path string) (ended bool, mtime time.Time, ok bool) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false, time.Time{}, false
	}
	c.mu.Lock()
	t, had := c.tails[path]
	c.mu.Unlock()
	if had && t.Size() == st.Size() && t.Mtime().Equal(st.ModTime()) {
		return t.Ended(), t.Mtime(), true
	}
	ended, ok = ReadTranscriptEnded(path, st.Size())
	if !ok {
		return false, time.Time{}, false
	}
	c.mu.Lock()
	if c.tails == nil {
		c.tails = map[string]Tail{}
	}
	if len(c.tails) > 64 {
		clear(c.tails)
	}
	c.tails[path] = NewTail(st.Size(), st.ModTime(), ended)
	c.mu.Unlock()
	return ended, st.ModTime(), true
}

func (c *PaneStore) PaneCommand(pane string, now time.Time) string {
	r, ok := c.Report(pane)
	if !ok || r.Command() == "" || now.Sub(r.CommandAt()) > cursorCommandFresh {
		return ""
	}
	return r.Command()
}

// AskTracker remembers when each open Cursor terminal approval card was first seen.
type AskTracker struct {
	mu    sync.Mutex
	first map[string]time.Time
}

func (c *AskTracker) CreatedAt(id string, now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.first == nil {
		c.first = map[string]time.Time{}
	}
	if at, ok := c.first[id]; ok {
		return at
	}
	c.first[id] = now
	return now
}

func (c *AskTracker) Keep(open map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.first, func(id string, _ time.Time) bool { return !open[id] })
}

func (c *AskTracker) Seen(id string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.first[id]
	return at, ok
}

// HistoryStore caches scanned Cursor + Grok CLI conversations and bounded transcript snapshots.
type HistoryStore struct {
	mu           sync.Mutex
	root         string
	grokRoot     string
	at           time.Time
	titles       map[string]TitleEntry
	order        []Chat
	byID         map[string]Chat
	errs         map[string]error
	cursorDirErr error
	grokDirErr   error

	smu   sync.Mutex
	snaps map[string]*Snapshot
	lru   []string
}

func (c *HistoryStore) Clear() {
	c.mu.Lock()
	c.root, c.grokRoot, c.at, c.titles, c.order, c.byID, c.errs = "", "", time.Time{}, nil, nil, nil, nil
	c.cursorDirErr, c.grokDirErr = nil, nil
	c.mu.Unlock()
	c.smu.Lock()
	c.snaps, c.lru = nil, nil
	c.smu.Unlock()
}

// ResetScanTime invalidates the scan throttle timestamp so the next Chats call rescans disk.
func (c *HistoryStore) ResetScanTime() {
	c.mu.Lock()
	c.at = time.Time{}
	c.mu.Unlock()
}

func (c *HistoryStore) Chats(home string) []Chat {
	root := cursorRoot(home)
	gRoot := grokRoot(home)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.root == root && c.grokRoot == gRoot && time.Since(c.at) < cursorScanEvery {
		return c.order
	}
	if c.root != root || c.grokRoot != gRoot {
		c.titles = nil
	}
	c.order, c.titles, c.errs, c.cursorDirErr, c.grokDirErr = scanCursorWithErrors(root, gRoot, c.titles)
	c.byID = make(map[string]Chat, len(c.order))
	for _, ch := range c.order {
		c.byID[ch.ID] = ch
	}
	c.root, c.grokRoot, c.at = root, gRoot, time.Now()
	return c.order
}

func (c *HistoryStore) Chat(home, id string) (Chat, bool) {
	ch, ok, _ := c.Lookup(home, id)
	return ch, ok
}

// Lookup resolves an exact Cursor or Grok history session, preserving scan-time errors
// (oversized, non-regular, or unreadable paths) so exact reads never report them as not_found.
func (c *HistoryStore) Lookup(home, id string) (Chat, bool, error) {
	normID, ok := normalizeCursorHistoryID(id)
	if !ok || normID != id {
		return Chat{}, false, nil
	}
	c.Chats(home)
	c.mu.Lock()
	defer c.mu.Unlock()
	if ch, ok := c.byID[normID]; ok {
		return ch, true, nil
	}
	if err, ok := c.errs[normID]; ok {
		return Chat{}, false, err
	}
	if strings.HasPrefix(normID, cursorIDPrefix) && c.cursorDirErr != nil {
		return Chat{}, false, c.cursorDirErr
	}
	if strings.HasPrefix(normID, grokIDPrefix) && c.grokDirErr != nil {
		return Chat{}, false, c.grokDirErr
	}
	return Chat{}, false, nil
}

func (c *HistoryStore) Handles(home, id string) bool {
	_, ok, err := c.Lookup(home, id)
	return ok || err != nil
}

func (c *HistoryStore) SnapshotLookup(home, id string, enabled bool) (*Snapshot, error) {
	if !enabled {
		return c.Snapshot(Chat{}, false)
	}
	ch, ok, err := c.Lookup(home, id)
	if err != nil {
		return nil, err
	}
	return c.Snapshot(ch, ok)
}

func (c *HistoryStore) InfoLookup(home, id string, enabled bool) (*storedInfo, error) {
	if !enabled {
		return c.Info(Chat{}, false)
	}
	ch, ok, err := c.Lookup(home, id)
	if err != nil {
		return nil, err
	}
	return c.Info(ch, ok)
}

func (c *HistoryStore) SnapshotAt(key, native, path string) (*Snapshot, error) {
	c.smu.Lock()
	prev := c.snaps[key]
	c.smu.Unlock()
	s, err := readCursorSnapshot(native, path, prev)
	if err != nil {
		return nil, err
	}
	c.smu.Lock()
	defer c.smu.Unlock()
	if c.snaps == nil {
		c.snaps = map[string]*Snapshot{}
	}
	if _, had := c.snaps[key]; had {
		for i, k := range c.lru {
			if k == key {
				c.lru = append(c.lru[:i], c.lru[i+1:]...)
				break
			}
		}
	}
	c.snaps[key] = s
	c.lru = append(c.lru, key)
	for len(c.lru) > cursorSnapshotsMax {
		delete(c.snaps, c.lru[0])
		c.lru = c.lru[1:]
	}
	return s, nil
}
