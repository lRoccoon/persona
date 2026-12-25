package desktop

import (
	"cmp"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Claude's desktop app keeps an index of its Claude Code sessions, one JSON per session:
// ~/Library/Application Support/Claude/claude-code-sessions/<…>/<…>/local_<id>.json (Claude-3p for the build on a
// third-party provider). Each names the transcript the session runs (cliSessionId), whether the session is archived
// (isArchived), and the transcripts it ran before (priorCliSessionIds: it went on in a new one). Its sidebar lists each
// unarchived session once (a side session nested under its parent), however long it has been quiet. The offline list
// follows it (#3304): it lists the transcript each unarchived session runs whatever its age, on a count of its own (with
// the entry's title and directory where the transcript has none yet), and leaves out the transcripts of archived
// sessions, and a session's earlier transcripts once the one it runs now is listed. Only these files are read, never the
// app's config file (it holds credentials). The saved-environment mirror supplies native project names and folders.
//
// One session can have several entries: the app keeps copies of its local_<id>.json under its other account and
// organization folders (measured 2026-11-23: 5 of 6 sessions had 4 or 5), each with the cliSessionId and isArchived
// it had when it was written. The index reads each session once (desktopSessions, #14394), from the copy that names
// the transcript it runs now; every other transcript its copies name (a stale cliSessionId, priorCliSessionIds, and
// lastAssistantCliSessionId when it differs) is one it ran before. The list folds those into the row of the
// transcript the session runs now, live or at rest, and names them in that row's aliases (foldDesktopEarlier); a
// message to one goes on in the session (desktopWentOn).
//
// Deleting a session in the app removes its entry and leaves its transcript. A transcript the desktop app ran (its
// entrypoint says so) that no entry names, now or as an earlier transcript, is such a session's and is left out too
// (ClaudeDesktopIndex.gone, #8314). Only that: a transcript another client ran is never judged by the index; an index
// with no readable entry (not there, another layout) leaves out nothing; an entry that cannot be read keeps every id it
// mentions; and a transcript written in the last desktopEntryGrace stays, as the app may not have written its entry yet.
// But Delete also writes deleted_<uuid> beside the entries, for the session's own id and for each transcript it ran
// (measured 2026-11-15: each holds the time of the delete in ms; 51 of 57 deletes wrote more than one): a transcript a marker
// names is gone at once. Some deletes leave only the session's own marker after removing its sole entry. A bounded,
// process-local cache of entries actually read here retains their current and earlier transcript associations for that
// case. It does not infer associations for a local-only marker first seen after a restart, and never broadens the age
// fallback to every old transcript merely because some deletion marker exists (#8673).
//
// A scheduled task's runs are sessions of their own in the index, each naming the task (scheduledTaskId); the app's
// sidebar lists them under the task in its own section, apart from the projects. The list draws a task's runs the
// same way, under its newest run, as it draws a side session (linkSideSessions, #8314).
//
// A session another one started (a side chat, a /btw question, a session spawned for a task) names that one in
// spawnedFrom.sessionId (its local_<id>); a fork made with the app's Fork names the session it came from in
// forkedFromSessionId alone (#9376; a session split off with start_session writes both, naming the same session). The
// app's sidebar nests a session under spawnedFrom.sessionId, else forkedFromSessionId, and the list draws it the same
// way (#5935): its row names the parent's current transcript in parent_agent_id while both are listed
// (linkSideSessions), and stays a session of its own. An entry with neither id, or whose parent is archived or not in
// the index, links nothing; so does one the user moved to the top level (lineageDetached, which keeps the old ids,
// #8522).

// claudeDesktopDirs are the desktop apps' data directories under home (a variable: tests use their own).
// Windows can redirect AppData, but another node's home must never read this user's desktop index.
var claudeDesktopDirs = func(home string) []string {
	local, roaming := "", ""
	if runtime.GOOS == "windows" {
		if own, err := os.UserHomeDir(); err == nil && strings.EqualFold(filepath.Clean(home), filepath.Clean(own)) {
			local, roaming = os.Getenv("LOCALAPPDATA"), os.Getenv("APPDATA")
		}
	}
	return claudeDesktopDataDirs(home, runtime.GOOS, local, roaming)
}

func claudeDesktopDataDirs(home, platform, local, roaming string) []string {
	if home == "" || !filepath.IsAbs(home) {
		return nil
	}
	if platform == "darwin" {
		base := filepath.Join(home, "Library", "Application Support")
		return []string{filepath.Join(base, "Claude"), filepath.Join(base, "Claude-3p")}
	}
	if platform != "windows" {
		return nil
	}
	bases := []string{filepath.Join(home, "AppData", "Local"), filepath.Join(home, "AppData", "Roaming")}
	for _, base := range []string{local, roaming} {
		if filepath.IsAbs(base) {
			bases = append(bases, base)
		}
	}
	// Store installations may virtualize either AppData directory under their package's LocalCache.
	for _, base := range []string{filepath.Join(home, "AppData", "Local"), local} {
		if !filepath.IsAbs(base) {
			continue
		}
		packages, _ := filepath.Glob(filepath.Join(base, "Packages", "Claude_*", "LocalCache"))
		for _, p := range packages {
			bases = append(bases, filepath.Join(p, "Local"), filepath.Join(p, "Roaming"))
		}
	}
	var dirs []string
	seen := map[string]bool{}
	for _, base := range bases {
		for _, name := range []string{"Claude", "Claude-3p", "Claude-Data"} {
			p := filepath.Clean(filepath.Join(base, name))
			key := strings.ToLower(p)
			if !seen[key] {
				seen[key] = true
				dirs = append(dirs, p)
			}
		}
	}
	return dirs
}

// desktopDataDirs are the desktop apps' data directories under home on goos: macOS's Application Support, Windows'
// local app data (measured 2026-11-15: the Store build, Claude 3.6556, keeps its index in %LOCALAPPDATA%\Claude-3p, not
// in its package's folder). Another system's layout is not known: none.
func desktopDataDirs(goos, home string) []string {
	var base string
	switch goos {
	case "darwin":
		base = filepath.Join(home, "Library", "Application Support")
	case "windows":
		base = filepath.Join(home, "AppData", "Local")
	default:
		return nil
	}
	return []string{filepath.Join(base, "Claude"), filepath.Join(base, "Claude-3p")}
}

// claudeDesktopOpens: the desktop app here opens a session at its link in the background (/usr/bin/open -g), so a
// message to a session nothing runs and a new session can go to the app (claudedesktop_open.go, claudedesktop_new.go).
// macOS opens the link in the background; Windows uses its registered URI handler. A variable: tests model either app
// on any system, including a platform whose links cannot be opened.
var claudeDesktopOpens = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

type ClaudeDesktopEntry struct {
	Transcript  string   // cliSessionId
	Archived    bool     // isArchived
	Prior       []string // priorCliSessionIds, oldest first, then a lastAssistantCliSessionId of another transcript
	Title, Cwd  string   // as the sidebar shows it, and where it runs
	OriginCwd   string   // the original project directory, before the app creates a worktree
	Local       string   // the app's own id of the session (sessionId, local_<uuid>): its link opens it (claudedesktop_open.go)
	Environment string   // the saved local environment's id, when the app records an explicit association
	Parent      string   // the local_<uuid> this one came from (spawnedFrom.sessionId, else forkedFromSessionId), or ""
	Task        string   // the scheduled task this session is a run of (scheduledTaskId), or ""
	Created     int64    // when the app made the session (createdAt, ms; 0 unknown): the newest run of a task heads it
	Activity    int64    // when the session was last active (lastActivityAt, ms; 0 unknown): the newest entry of a session describes it

	// focused and turnEdge (ms, 0 unknown): when the app last brought the session into view (lastFocusedAt), and when a
	// turn of it last began or ended (lastTurnEdgeAt). claudedesktop_unread.go reads them.
	Focused, TurnEdge int64
}

type ClaudeDesktopFile struct {
	Mtime time.Time
	Size  int64
	Entry ClaudeDesktopEntry // transcript "": unreadable
	// mentions are the ids an unreadable entry holds as far as it is read (mentionedIDs): none of them is gone.
	Mentions []string
}

type ClaudeDesktopAssociation struct {
	Transcripts []string
	MarkerSeen  bool // the last scans saw deleted_<local uuid>; its disappearance retires this association
	Used        uint64
}

var claudeDesktopFiles = struct {
	sync.Mutex
	ByPath map[string]ClaudeDesktopFile
	// associations retains what a readable local_<uuid>.json named after the entry is removed, keyed by the tombstone's
	// path beside it. It is process-local: only an entry actually observed by this process can make a local-only
	// deleted_<uuid> name its transcripts. The bound and markerSeen keep stale associations from growing forever.
	Associations     map[string]*ClaudeDesktopAssociation
	AssociationClock uint64
}{ByPath: map[string]ClaudeDesktopFile{}, Associations: map[string]*ClaudeDesktopAssociation{}}

const (
	maxDesktopAssociations           = 1024
	maxDesktopAssociationTranscripts = 128
)

// ClaudeDesktopIndex is what the desktop apps' session index says about transcripts.
type ClaudeDesktopIndex struct {
	Visible      map[string]bool                     // a session's current transcript → some entry naming it is unarchived
	Earlier      map[string][]ClaudeDesktopNow       // a transcript none runs now → the sessions that ran it before
	About        map[string]ClaudeDesktopAbout       // an unarchived session's current transcript → its title and directory
	Environments map[string]ClaudeDesktopEnvironment // profile/account-qualified saved local environments
	// parents: an unarchived session's current transcript → the current transcript of the unarchived session that
	// started it or that it was forked from (spawnedFrom, forkedFromSessionId), for linkSideSessions.
	Parents map[string]string
	// origins: an unarchived session's current transcript → the folder it was started in (originCwd), for
	// placeClaudeDesktop.
	Origins map[string]string
	Seen    map[string]ClaudeDesktopSeen // an unarchived session's current transcript → its two times (claudedesktop_unread.go)
	// lastShown (ms) is the latest time the app brought any unarchived session into view: the session it shows now
	// was brought into view then (ClaudeDesktopIndex.shown).
	LastShown int64
	// named: every transcript some entry names (current or earlier, archived or not) or an unreadable entry mentions;
	// entries counts the readable entries. gone reads both.
	Named   map[string]bool
	Entries int
	// deleted: the ids the app's deleted_<uuid> markers name (filterDeletedMarkers): a transcript among them is gone at once.
	Deleted map[string]bool
	// deletedFromEntry: transcripts a deleted local session's previously readable entry named. A local-only tombstone
	// hides exactly these, never every unnamed old transcript.
	DeletedFromEntry map[string]bool
	// before: an unarchived session's current transcript → the transcripts it ran before that none runs now, newest
	// first (at most maxDesktopAssociationTranscripts): its row's aliases (foldDesktopEarlier, #14394).
	Before map[string][]string
	// scheduled: an unarchived session's current transcript -> true when it is a Claude Desktop scheduled task run (#19545).
	Scheduled map[string]bool
}

type ClaudeDesktopAbout struct{ Title, Cwd, OriginCwd, Local, Environment string }

// ClaudeDesktopNow is a session that went on from an earlier transcript: the one it runs now, and whether it is archived.
type ClaudeDesktopNow struct {
	Transcript string
	Archived   bool
}

// desktopIndexFiles lists each index leaf once for both entries and deletion markers, in Glob order.
func desktopIndexFiles(dirs []string) (entries, markers []string) {
	for _, dir := range dirs {
		leaves, _ := filepath.Glob(filepath.Join(dir, "claude-code-sessions", "*", "*"))
		for _, leaf := range leaves {
			// Like Glob, follow directory symlinks and skip other entries before opening.
			info, err := os.Stat(leaf)
			if err != nil || !info.IsDir() {
				continue
			}
			d, err := os.Open(leaf)
			if err != nil {
				continue
			}
			names, _ := d.Readdirnames(-1) // Glob uses any names read before an error.
			_ = d.Close()
			slices.Sort(names)
			for _, name := range names {
				if matched, _ := filepath.Match("local_*.json", name); matched {
					entries = append(entries, filepath.Join(leaf, name))
				}
				if matched, _ := filepath.Match("deleted_*", name); matched {
					markers = append(markers, filepath.Join(leaf, name))
				}
			}
		}
	}
	return entries, markers
}

// readClaudeDesktopIndex reads the index under home; a file is parsed again only when it changed.
// ReadIndexDirs reads the index from explicit data directories (the node owns
// its test-overridable directory resolver).
func ReadIndexDirs(dirs []string) ClaudeDesktopIndex {
	paths, markers := desktopIndexFiles(dirs)
	deleted, markerPaths := filterDeletedMarkers(markers)
	x := ClaudeDesktopIndex{Visible: map[string]bool{}, Earlier: map[string][]ClaudeDesktopNow{}, About: map[string]ClaudeDesktopAbout{},
		Environments: map[string]ClaudeDesktopEnvironment{}, Parents: map[string]string{}, Origins: map[string]string{}, Seen: map[string]ClaudeDesktopSeen{}, Named: map[string]bool{},
		Deleted: deleted, DeletedFromEntry: map[string]bool{}, Before: map[string][]string{}, Scheduled: map[string]bool{}}
	for _, dir := range dirs {
		if environments, err := readClaudeDesktopEnvironments(dir); err == nil {
			for _, environment := range environments {
				x.Environments[claudeDesktopEnvironmentID(dir, environment.AccountID, environment.ID)] = environment
			}
		}
	}
	claudeDesktopFiles.Lock()
	defer claudeDesktopFiles.Unlock()
	if claudeDesktopFiles.Associations == nil {
		claudeDesktopFiles.Associations = map[string]*ClaudeDesktopAssociation{}
	}
	currentEntries := map[string]bool{}
	currentMarkers := make(map[string]bool, len(markerPaths))
	for _, p := range markerPaths {
		currentMarkers[p] = true
	}
	current := make(map[string]bool, len(paths))
	byLocal := map[string]ClaudeDesktopEntry{} // the sessions by the app's own id, to find a side session's parent
	var started []ClaudeDesktopEntry           // the unarchived sessions another session started or forked
	runs := map[string][]ClaudeDesktopEntry{}  // a scheduled task → its unarchived runs no session started
	var read []DesktopEntryFile                // the readable entries, copies of one session included
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		current[p] = true
		f, ok := claudeDesktopFiles.ByPath[p]
		if !ok || !f.Mtime.Equal(st.ModTime()) || f.Size != st.Size() {
			f = ClaudeDesktopFile{Mtime: st.ModTime(), Size: st.Size()}
			if st.Size() <= 4<<20 {
				f.Entry = readClaudeDesktopEntry(p)
			}
			if f.Entry.Transcript == "" {
				f.Mentions = mentionedIDs(p)
			}
			claudeDesktopFiles.ByPath[p] = f
		}
		for _, id := range f.Mentions {
			x.Named[id] = true
		}
		e := f.Entry
		if e.Transcript == "" {
			continue
		}
		x.Entries++
		x.Named[e.Transcript] = true
		for _, old := range e.Prior {
			x.Named[old] = true
		}
		read = append(read, DesktopEntryFile{Entry: e, Path: p, Mtime: f.Mtime})
		if e.Local != "" {
			key := filepath.Join(filepath.Dir(p), "deleted_"+strings.TrimPrefix(e.Local, "local_"))
			currentEntries[key] = true
			a := claudeDesktopFiles.Associations[key]
			if a == nil {
				a = &ClaudeDesktopAssociation{}
				claudeDesktopFiles.Associations[key] = a
			}
			a.Transcripts = desktopAssociationTranscripts(e)
			if !currentMarkers[key] {
				a.MarkerSeen = false
			}
			claudeDesktopFiles.AssociationClock++
			a.Used = claudeDesktopFiles.AssociationClock
		}
	}
	sessions := desktopSessions(read)
	for _, s := range sessions {
		e, p := s.Head.Entry, s.Head.Path
		x.Visible[e.Transcript] = x.Visible[e.Transcript] || !e.Archived
		if !e.Archived {
			environment := ""
			if e.Environment != "" {
				accountDir := filepath.Dir(filepath.Dir(p))
				profileDir := filepath.Dir(filepath.Dir(accountDir))
				environment = claudeDesktopEnvironmentID(profileDir, filepath.Base(accountDir), e.Environment)
			}
			x.About[e.Transcript] = ClaudeDesktopAbout{Title: e.Title, Cwd: e.Cwd, OriginCwd: e.OriginCwd, Local: e.Local, Environment: environment}
			if e.OriginCwd != "" {
				x.Origins[e.Transcript] = e.OriginCwd
			}
			x.Seen[e.Transcript] = ClaudeDesktopSeen{Focused: e.Focused, TurnEdge: e.TurnEdge}
			x.LastShown = max(x.LastShown, e.Focused)
			if e.Task != "" {
				x.Scheduled[e.Transcript] = true
			}
			if e.Parent != "" {
				started = append(started, e)
			} else if e.Task != "" {
				runs[e.Task] = append(runs[e.Task], e)
			}
		}
		if e.Local != "" {
			byLocal[e.Local] = e
		}
		for _, old := range s.Earlier {
			x.Earlier[old] = append(x.Earlier[old], ClaudeDesktopNow{e.Transcript, e.Archived})
		}
	}
	// A transcript a session runs now is that session's, whatever another one ran before (hidden reads it so too).
	for old := range x.Earlier {
		if _, now := x.Visible[old]; now {
			delete(x.Earlier, old)
		}
	}
	for _, s := range sessions {
		if e := s.Head.Entry; !e.Archived {
			for _, old := range s.Earlier {
				if _, ranBefore := x.Earlier[old]; ranBefore && len(x.Before[e.Transcript]) < maxDesktopAssociationTranscripts &&
					!slices.Contains(x.Before[e.Transcript], old) {
					x.Before[e.Transcript] = append(x.Before[e.Transcript], old)
				}
			}
		}
	}
	for _, p := range markerPaths {
		a := claudeDesktopFiles.Associations[p]
		if a == nil {
			continue
		}
		for _, id := range a.Transcripts {
			x.DeletedFromEntry[id] = true
		}
		a.MarkerSeen = true
		claudeDesktopFiles.AssociationClock++
		a.Used = claudeDesktopFiles.AssociationClock
	}
	for key, a := range claudeDesktopFiles.Associations {
		if !desktopPathInAny(key, dirs) {
			continue // another home's scan owns this association's marker-disappearance cleanup
		}
		if !currentEntries[key] && a.MarkerSeen && !currentMarkers[key] {
			delete(claudeDesktopFiles.Associations, key)
		}
	}
	for len(claudeDesktopFiles.Associations) > maxDesktopAssociations {
		var oldestKey string
		var oldest uint64
		for key, a := range claudeDesktopFiles.Associations {
			if oldestKey == "" || a.Used < oldest {
				oldestKey, oldest = key, a.Used
			}
		}
		delete(claudeDesktopFiles.Associations, oldestKey)
	}
	for _, e := range started {
		if p, ok := byLocal[e.Parent]; ok && !p.Archived && p.Transcript != e.Transcript {
			x.Parents[e.Transcript] = p.Transcript
		}
	}
	for _, rs := range runs { // a task's runs under its newest (the latest createdAt; the larger transcript id on a tie)
		head := rs[0]
		for _, e := range rs[1:] {
			if e.Created > head.Created || e.Created == head.Created && e.Transcript > head.Transcript {
				head = e
			}
		}
		for _, e := range rs {
			if e.Transcript != head.Transcript {
				x.Parents[e.Transcript] = head.Transcript
			}
		}
	}
	for p := range claudeDesktopFiles.ByPath {
		if !current[p] {
			delete(claudeDesktopFiles.ByPath, p)
		}
	}
	return x
}

// DesktopEntryFile is a readable entry of the index, with its file and when that was last written.
type DesktopEntryFile struct {
	Entry ClaudeDesktopEntry
	Path  string
	Mtime time.Time
}

// DesktopSession is one session of the app: the copy of its entry that names the transcript it runs now (head), and
// the other transcripts its copies name, newest first, never the head's.
type DesktopSession struct {
	Head    DesktopEntryFile
	Earlier []string
}

// desktopSessions groups the readable entries (in path order) by the session they are, the app's own id (sessionId; an
// entry without one is a session of its own), in the order the sessions first come. A session's copies under the app's
// other account and organization folders keep the cliSessionId and isArchived they had when written (#14394): a copy
// whose transcript a copy names as an earlier one is from before the session went on. The head is the newest file of
// the copies whose transcripts no copy names so (of all of them, in a loop no app writes; the larger transcript id on a
// tie). Its transcript and archived flag are the session's; the earlier transcripts are the head's (priorCliSessionIds
// and lastAssistantCliSessionId, latest first), then each other copy's transcript and earlier ones, newer copies first.
func desktopSessions(read []DesktopEntryFile) []DesktopSession {
	groups := map[string][]DesktopEntryFile{}
	var order []string
	for _, r := range read {
		key := cmp.Or(r.Entry.Local, r.Path)
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], r)
	}
	out := make([]DesktopSession, 0, len(order))
	for _, key := range order {
		copies := groups[key]
		ranBefore := map[string]bool{}
		for _, c := range copies {
			for _, old := range c.Entry.Prior {
				ranBefore[old] = true
			}
		}
		// Newest first: the copy active last (lastActivityAt) describes the session, then the later-written file (#15262).
		slices.SortStableFunc(copies, func(a, b DesktopEntryFile) int {
			return cmp.Or(cmp.Compare(b.Entry.Activity, a.Entry.Activity), b.Mtime.Compare(a.Mtime),
				strings.Compare(b.Entry.Transcript, a.Entry.Transcript))
		})
		head := 0
		for i, c := range copies {
			if !ranBefore[c.Entry.Transcript] {
				head = i
				break
			}
		}
		s := DesktopSession{Head: copies[head]}
		seen := map[string]bool{s.Head.Entry.Transcript: true}
		add := func(id string) {
			if validID(id) && !seen[id] {
				seen[id] = true
				s.Earlier = append(s.Earlier, id)
			}
		}
		addPrior := func(e ClaudeDesktopEntry) {
			for j := len(e.Prior) - 1; j >= 0; j-- {
				add(e.Prior[j])
			}
		}
		addPrior(s.Head.Entry)
		for i, c := range copies {
			if i != head {
				add(c.Entry.Transcript)
				addPrior(c.Entry)
			}
		}
		out = append(out, s)
	}
	return out
}

// desktopAssociationTranscripts bounds what one readable entry retains: its current transcript first, then each
// distinct valid earlier transcript. The entry itself is already capped at 4 MiB; these caps bound the retained copy.
func desktopAssociationTranscripts(e ClaudeDesktopEntry) []string {
	out := make([]string, 0, 1+min(len(e.Prior), maxDesktopAssociationTranscripts-1))
	seen := map[string]bool{e.Transcript: true}
	out = append(out, e.Transcript)
	for _, id := range e.Prior {
		if len(out) == maxDesktopAssociationTranscripts {
			break
		}
		if validID(id) && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func desktopPathInAny(path string, dirs []string) bool {
	for _, dir := range dirs {
		if dir = filepath.Clean(dir); path == dir || strings.HasPrefix(path, dir+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// filterDeletedMarkers takes the marker paths listed by desktopIndexFiles and returns the IDs the app's
// deleted_<uuid> markers name: a deleted session's own ID (local_<uuid> without its prefix) and the IDs of the
// transcripts it ran. The returned paths retain each marker's index directory so a local session ID can be
// matched only to an entry observed beside it.
func filterDeletedMarkers(markers []string) (map[string]bool, []string) {
	out := map[string]bool{}
	var paths []string
	for _, p := range markers {
		if id := strings.TrimPrefix(filepath.Base(p), "deleted_"); validID(id) {
			out[id] = true
			paths = append(paths, p)
		}
	}
	return out, paths
}

func readClaudeDesktopEntry(path string) ClaudeDesktopEntry {
	b, err := os.ReadFile(path)
	if err != nil {
		return ClaudeDesktopEntry{}
	}
	var raw struct {
		Transcript  string          `json:"cliSessionId"`
		Archived    bool            `json:"isArchived"`
		Prior       []string        `json:"priorCliSessionIds"`
		Title       string          `json:"title"`
		Cwd         string          `json:"cwd"`
		OriginCwd   string          `json:"originCwd"`
		Local       string          `json:"sessionId"`
		Environment json.RawMessage `json:"startedFromEnvironmentId"`
		// Read on their own: a spawnedFrom or forkedFromSessionId of another shape leaves the entry readable, with no
		// parent from it.
		SpawnedFrom json.RawMessage `json:"spawnedFrom"`
		ForkedFrom  json.RawMessage `json:"forkedFromSessionId"`
		Focused     float64         `json:"lastFocusedAt"`
		TurnEdge    float64         `json:"lastTurnEdgeAt"`
		Task        string          `json:"scheduledTaskId"`
		Created     float64         `json:"createdAt"`
		Activity    float64         `json:"lastActivityAt"`
		Detached    bool            `json:"lineageDetached"` // moved to the sidebar's top level: the old lineage stays, unnested
		// The transcript of the session's last answer: until a session that went on in a new transcript answers there,
		// the one it went on from (#14394). Read on its own, as spawnedFrom.
		LastAnswer json.RawMessage `json:"lastAssistantCliSessionId"`
	}
	if json.Unmarshal(b, &raw) != nil || !validID(raw.Transcript) {
		return ClaudeDesktopEntry{}
	}
	var last string
	if json.Unmarshal(raw.LastAnswer, &last) == nil && validID(last) && last != raw.Transcript && !slices.Contains(raw.Prior, last) {
		raw.Prior = append(raw.Prior, last)
	}
	// The session this one came from, as the app's sidebar finds it: spawnedFrom.sessionId, else forkedFromSessionId
	// (a fork made with the app's Fork writes only that); none once the user moved it to the top level.
	var spawned struct {
		Local string `json:"sessionId"`
	}
	var forked string
	if len(raw.SpawnedFrom) > 0 && json.Unmarshal(raw.SpawnedFrom, &spawned) != nil {
		spawned.Local = ""
	}
	if len(raw.ForkedFrom) > 0 && json.Unmarshal(raw.ForkedFrom, &forked) != nil {
		forked = ""
	}
	parent := cmp.Or(spawned.Local, forked)
	if raw.Detached {
		parent = ""
	}
	cwd, origin := raw.Cwd, raw.OriginCwd
	if !filepath.IsAbs(cwd) {
		cwd = ""
	}
	var environment string
	if json.Unmarshal(raw.Environment, &environment) != nil || len(environment) > 128 {
		environment = ""
	}
	if !filepath.IsAbs(origin) {
		origin = ""
	}
	return ClaudeDesktopEntry{Transcript: raw.Transcript, Archived: raw.Archived, Prior: raw.Prior, Title: raw.Title, Cwd: cwd, OriginCwd: origin, Environment: environment,
		Local: localID(raw.Local), Parent: localID(parent), Focused: int64(raw.Focused), TurnEdge: int64(raw.TurnEdge),
		Task: raw.Task, Created: int64(raw.Created), Activity: int64(raw.Activity)}
}

// mentionedIDs are the session ids in the first 64 KB of an entry that cannot be read (cut short while the app wrote
// it, too big, another shape): what it names is not known, so a transcript it may name is never taken for gone.
func mentionedIDs(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 64<<10))
	return desktopIDRe.FindAllString(string(b), -1)
}

var desktopIDRe = lazyre.New(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// desktopEntryGrace is how long a transcript the desktop app ran may go without an entry naming it before it is taken
// for a deleted session's: the app writes a new session's entry as it starts the session.
const desktopEntryGrace = 2 * time.Minute

// DeletedTranscript is shared by offline discovery and exact transcript reads.
// Persona-kept sessions and independent forks survive deletion in the desktop app.
func (x ClaudeDesktopIndex) DeletedTranscript(id string, written time.Time, kept, forked bool) bool {
	return !kept && !forked && x.Gone(id, written)
}

// DeletedExplicit reports whether id is explicitly marked deleted by a deleted_<id> tombstone or a retained
// deleted local-session entry association, without applying the age fallback when no transcript file exists.
// Persona-kept sessions and independent forks survive deletion in the desktop app.
func (x ClaudeDesktopIndex) DeletedExplicit(id string, kept, forked bool) bool {
	return !kept && !forked && !x.Named[id] && (x.Deleted[id] || x.DeletedFromEntry[id])
}

// gone: transcript id, which the desktop app ran, belongs to a session deleted in the app: no entry names id and nothing
// unreadable mentions it, and either a deleted_<id> marker says so, the local session's retained entry association says
// so, or the index has readable entries and the transcript was last written (written) longer than desktopEntryGrace ago.
// A local-only marker without an observed association never widens the age fallback. The caller asks only about a
// transcript whose entrypoint is the desktop app's.
func (x ClaudeDesktopIndex) Gone(id string, written time.Time) bool {
	return !x.Named[id] && (x.Deleted[id] || x.DeletedFromEntry[id] || x.Entries > 0 && time.Since(written) > desktopEntryGrace)
}

// localID is id when it is the app's own form of a session id (local_<uuid>), else "": it goes into a link.
func localID(id string) string {
	if !strings.HasPrefix(id, "local_") || !validID(strings.TrimPrefix(id, "local_")) {
		return ""
	}
	return id
}

// listed: transcript id is the one an unarchived session of the desktop app runs: the sidebar lists it, so the offline
// list does whatever its age (up to maxDesktopOffline, the newest first), on a count of its own (#3304).
func (x ClaudeDesktopIndex) Listed(id string) bool { return x.Visible[id] }

// maxDesktopOffline bounds the desktop app's top-level sessions the offline list shows (the newest, whatever their age);
// they are counted on their own, not toward the 80 of the others. It only guards against a runaway index: the list
// follows the sidebar, which keeps every unarchived session. It was 100, and a sidebar outgrows that (one Mac had 208
// top-level sessions): the ones quiet for a week or more were cut, newest transcript first, while the sidebar still
// showed them (#15522). Folded sessions have their own bound below (#15279).
const maxDesktopOffline = 1000

// maxDesktopFolded bounds the desktop app's sessions the offline list shows under another row (the index gives them a
// parent, ClaudeDesktopIndex.parents): the newest, counted apart from maxDesktopOffline. A daily scheduled task leaves
// one a day, and they took the places of the top-level sessions (#15279).
const maxDesktopFolded = 300

// archived reports whether every Claude Desktop session naming transcript id is archived.
func (x ClaudeDesktopIndex) Archived(id string) bool {
	if visible, named := x.Visible[id]; named {
		return !visible
	}
	return len(x.Earlier[id]) > 0 && wentOn(x.Earlier[id], nil)
}

// hidden: the offline list leaves transcript id out as the desktop app's sidebar does. shown are the transcripts the
// list has shown so far (newest first, so a session's current one normally comes before its earlier ones; the list
// folds the rest, foldDesktopEarlier).
func (x ClaudeDesktopIndex) Hidden(id string, shown map[string]bool) bool {
	if visible, named := x.Visible[id]; named {
		return !visible // a session's current transcript: hidden while every session running it is archived
	}
	return wentOn(x.Earlier[id], shown)
}

// wentOn: a transcript that sessions ran before (ClaudeDesktopIndex.earlier) is theirs no more: an unarchived one of
// them is listed through the transcript it runs now (in listed), or only archived ones ran it. While an unarchived
// session's current transcript is not listed, its earlier one stands in for it: at worst a session shows twice, never
// not at all.
func wentOn(sessions []ClaudeDesktopNow, listed map[string]bool) bool {
	if len(sessions) == 0 {
		return false
	}
	open := false
	for _, s := range sessions {
		if !s.Archived {
			open = true
			if listed[s.Transcript] {
				return true // its session is listed through the transcript it runs now
			}
		}
	}
	return !open // only archived sessions ran it
}

// foldDesktopEarlier lists each session of the desktop app once, as its sidebar does (#14394): the row of a transcript
// one of its sessions went on from goes, live or at rest, once an unarchived session that ran it is listed through the
// transcript it runs now; at rest also when only archived sessions ran it (wentOn, as the scan hides it), while a
// claude of the app still running it is not judged by the archive. The scan's newest-first rule (hidden) misses one
// written after the current transcript, and the live list had no rule. The row of a session's current transcript names
// the transcripts it ran before that no row lists in its aliases (on the row's own copy), so the manager shows no
// archive record under an old id. Left as they are: the rows keep (the main conversation, Persona's branches, as the
// scan keeps them), an assistant conversation, a row in a pane or of another source (a terminal's claude that took up
// an earlier transcript), one Persona is starting, and one that waits on the user, whose question or prompt stays
// reachable. The rows kept stay in order.
func foldDesktopEarlier(list []proto.Session, earlier map[string][]ClaudeDesktopNow, before map[string][]string, keep map[string]bool) []proto.Session {
	if len(earlier) == 0 {
		return list // no session went on from a transcript: nothing goes, and no row has one to name
	}
	listed := make(map[string]bool, len(list))
	for i := range list {
		listed[list[i].SessionID] = true
	}
	gone := map[string]bool{}
	for i := range list {
		s := &list[i]
		sessions := earlier[s.SessionID]
		if len(sessions) == 0 || keep[s.SessionID] || s.Assistant || s.PaneID != "" || s.Starting || s.Status == proto.StatusBlocked {
			continue
		}
		switch resting := s.Status == proto.StatusOffline || s.Status == proto.StatusInterrupted; {
		case resting && (s.SourceKind == "" || s.SourceKind == proto.SourceClaudeDesktop):
		case !resting && s.SourceKind == proto.SourceClaudeDesktop:
			// A claude of the app still running it: only into a row its unarchived session is listed through, as the
			// offline rules never judge a running session by the archive.
			sessions = slices.DeleteFunc(slices.Clone(sessions), func(c ClaudeDesktopNow) bool { return c.Archived })
		default:
			continue
		}
		if wentOn(sessions, listed) {
			gone[s.SessionID] = true
		}
	}
	j := 0
	for i := range list {
		s := &list[i]
		if gone[s.SessionID] {
			continue
		}
		if ids := before[s.SessionID]; len(ids) > 0 {
			aliases := slices.Clone(s.Aliases())
			for _, id := range ids {
				if (!listed[id] || gone[id]) && !slices.Contains(aliases, id) {
					aliases = append(aliases, id)
				}
			}
			s.SetAliases(aliases)
		}
		if j != i {
			list[j] = *s
		}
		j++
	}
	clear(list[j:])
	return list[:j]
}

// linkSideSessions draws each of the desktop app's side sessions under the session that started it (parent_agent_id,
// #5935): parents maps a side session's transcript to its parent's (ClaudeDesktopIndex.parents). The parent must be a
// row of list too; a session whose parents lead back to it (a loop the app should never write) stays a root. Each
// link is set on the row's own copy of its hierarchy (SetParentAgentID), never on one another copy shares.
func linkSideSessions(list []proto.Session, parents map[string]string) {
	if len(parents) == 0 {
		return
	}
	listed := make(map[string]bool, len(list))
	for i := range list {
		listed[list[i].SessionID] = true
	}
	for i := range list {
		s := &list[i]
		if p := parents[s.SessionID]; p != "" && listed[p] && !loopsBack(s.SessionID, parents) {
			s.SetParentAgentID(p)
		}
	}
}

// placeClaudeDesktop puts each of the desktop app's sessions in its project, as the app's sidebar groups them and as
// the Codex App's chats are placed (decorateCodexSession). Without a space a session was in no project in every
// client's list by project, a session in a worktree the app made (<repo>/.claude/worktrees/<name>) included (#8521).
// The project is the repository the session works in, a linked worktree's main checkout (repo_root, fillGitPlace);
// until that is read, and for a folder that is no repository, the folder the app started the session in (origins, the
// index's originCwd). The home folder, or one above it, is no project (as the apps' lists by app have it). The space is
// the one the Codex App's chats of the same repository are in (projectSpace), so a repository is one project on a
// computer whichever app works in it. Nothing here runs git: repo_root comes from the list's own cache of Git places.
// The app's sessions are the ones a claude of the app runs (claude_desktop) and the transcripts it ran that nothing
// runs now (the desktop surface, no source, no pane); a session some host placed keeps its place.
func placeClaudeDesktop(list []proto.Session, origins map[string]string, home string, resolvePhysicalDir func(string) string) {
	if resolvePhysicalDir == nil {
		resolvePhysicalDir = physicalDirs.lookup
	}
	homes := []string{} // the home folder as written and by its physical path: a root may name it either way
	if home != "" {
		home = filepath.Clean(home)
		homes = append(homes, home)
		if real := resolvePhysicalDir(home); real != "" && real != home {
			homes = append(homes, real)
		}
	}
	for i := range list {
		s := &list[i]
		resting := s.SourceKind == "" && s.AgentSurface == transcript.SurfaceDesktop && s.PaneID == "" && s.Agent == "claude"
		if s.SourceKind != proto.SourceClaudeDesktop && !resting || s.SpaceID != "" || s.Assistant {
			continue
		}
		root := cmp.Or(s.RepoRoot, origins[s.SessionID])
		if !filepath.IsAbs(root) {
			continue
		}
		root = filepath.Clean(root)
		if slices.ContainsFunc(homes, func(h string) bool { return pathWithin(h, root) }) {
			continue
		}
		s.SpaceKind, s.SpaceID, s.SpaceName = proto.SourceClaudeDesktop, projectSpace+root, filepath.Base(root)
	}
}

// loopsBack: following parents up from id comes back to id.
func loopsBack(id string, parents map[string]string) bool {
	seen := map[string]bool{}
	for p := parents[id]; p != ""; p = parents[p] {
		if p == id {
			return true
		}
		if seen[p] {
			return false // a loop above id, which does not contain it
		}
		seen[p] = true
	}
	return false
}
