package node

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessions.senders (proto.MethodSessionsSenders, #22324): which session on this computer sent a line into one of its
// Agents. An Agent that types into another Agent's pane (herdr, tmux, Persona's Agent-message route) leaves nothing in
// the receiving transcript that tells its words from the owner's own typing; what gives it away is its own tool call,
// made before the line arrived and carrying the same words. Those calls are in the transcripts on this disk, also of
// sessions the node no longer lists (a lane closed days ago), so the node reads them here; only the sender's session,
// tool, target pane and delay leave this computer, never a transcript's words.
//
// The node is the owner's own computer, and it reads only when owner_messages asks (nothing runs in the background).
// What a read costs is kept down four ways:
//   - a line is parsed only when it can matter: a tool call that mentions a sending command, or writes a file one
//     may read its words from; everything else is skipped by a byte search;
//   - a file read for the first time is read from the window's start, found by its lines' timestamps, not from its
//     beginning; an earlier window later reads only the part before what was read;
//   - each file's sending calls are kept with its size, modification time and the offsets read, in memory and in
//     ~/.persona/cache (sendersCacheFile), so a later query, and one after the node restarts, reads only what was
//     appended since;
//   - the query runs on a thread of its own at background priority (lowerThreadPriority).
//
// Claude Code's projects directories and Codex's sessions directories are read; subagents' transcripts are not (they
// do not type into other Agents). A session that works in a space (Health) is never a sender.

const (
	sendersKeep      = 32 * 24 * time.Hour // a cached file not modified for this long goes
	sendersMargin    = time.Hour           // read this much before the earliest lookback: timestamps are not strictly in order
	sendersWordsMax  = 16 << 10            // bytes of one call's words kept, per form
	sendersWrites    = 16                  // files a session wrote recently, kept for $(cat file)
	sendersWriteMax  = 16 << 10            // bytes of one such file kept
	sendersWriteKeep = time.Hour           // a write older than this is not kept on disk: sends follow their file within minutes
	sendersSeekLeast = 1 << 20             // a file smaller than this is read whole
	sendersProbeMax  = 16 << 20            // bytes one timestamp probe reads at most
	sendersCacheVer  = 2                   // 2: wrapper scripts count as sends (#25394), so the calls are read again
)

// sendersCacheFile is where the sending calls are kept, under the node's directory: a rebuildable cache.
var sendersCacheFile = filepath.Join("cache", "senders.json")

// senderIndex is the node's cache of the sending calls in its transcripts, by file; path is where it is kept on disk
// ("": in memory only).
type senderIndex struct {
	mu     sync.Mutex
	path   string
	loaded bool
	files  map[string]*senderFile
}

// senderFile is one transcript as far as it was read: bytes [Start, Offset) of it, Start at or before StartAt (Start
// 0: from its beginning), when it had Size bytes and was modified at Mod.
type senderFile struct {
	Size    int64         `json:"size"`
	Mod     time.Time     `json:"mod"`
	Start   int64         `json:"start"`
	StartAt time.Time     `json:"start_at,omitzero"`
	Offset  int64         `json:"offset"`
	Session string        `json:"session"`
	Codex   bool          `json:"codex,omitempty"`
	Cwd     string        `json:"cwd,omitempty"`
	Calls   []senderCall  `json:"calls,omitempty"`
	Writes  []senderWrite `json:"writes,omitempty"`
}

// senderCall is one call that sent words somewhere: when, with which tool, aimed at which pane, and its words (and
// those of the file it read them from) without whitespace; a second form without shell escapes follows a NUL when it
// differs. session is its file's, set when a query gathers it.
type senderCall struct {
	At      time.Time `json:"at"`
	Tool    string    `json:"tool"`
	Pane    string    `json:"pane,omitempty"`
	Words   string    `json:"words"`
	session string
}

// senderWrite is what a session last wrote to a file, and when.
type senderWrite struct {
	At      time.Time `json:"at"`
	Path    string    `json:"path"`
	Content string    `json:"content"`
}

// senderRoots are the directories read: Claude Code's projects directories and Codex's sessions directories.
type senderRoots struct {
	claude, codex []string
}

func init() { nodeRPC(proto.MethodSessionsSenders, (*Node).sessionsSenders) } // a node method of no session's

// sessionsSenders answers sessions.senders: the manager's owner_messages asking about lines nothing it read proves.
func (n *Node) sessionsSenders(ctx context.Context, req proto.SendersRequest) (proto.SendersResult, error) {
	if !req.Valid() {
		return proto.SendersResult{}, errors.New("sessions.senders: want 1 to 5000 lines, each with a key, a time, a lookback and 1 to 3 runs of words")
	}
	return n.findSenders(ctx, req.Lines), nil
}

// findSenders is this computer's one sender matcher, for every caller in the node (sessions.senders, the owner-line
// report): for each line (proto.SenderQueryFor builds one), the latest tool call of another session in its lookback
// whose words carry one of its runs, one aimed at the line's pane first, from every Claude Code and Codex transcript
// on this disk; the answer names the sender's session, tool, pane and delay, never words. It reads only what changed
// since it last read (kept in memory and in sendersCacheFile), on a thread of its own at background priority; calls
// wait for one another. Lines beyond proto.SendersMaxLines or without runs are not looked for.
//
// A sender's call is in its transcript before the line it sends arrives: Claude Code and Codex write a tool call down
// when the model makes it, before the tool runs, and in the transcripts measured the call was on disk ahead of the
// line, often in the same second. So a line can be asked about at once. What can still be missed is a call in a line
// being written while the search reads (no newline yet), a transcript that cannot be read, or one left unread at the
// caller's deadline: each makes Stats.Complete false, and such a line is worth asking about again shortly.
func (n *Node) findSenders(ctx context.Context, lines []proto.SenderQuery) proto.SendersResult {
	lines = slices.DeleteFunc(slices.Clone(lines), func(l proto.SenderQuery) bool {
		return l.Key == "" || l.At.IsZero() || l.Lookback <= 0 || len(l.Windows) == 0
	})
	if len(lines) > proto.SendersMaxLines {
		lines = lines[:proto.SendersMaxLines]
	}
	if len(lines) == 0 {
		return proto.SendersResult{Senders: []proto.SenderMatch{}, Stats: proto.SendersStats{Complete: true}}
	}
	roots := senderRoots{claude: n.projectDirs()}
	for _, home := range []string{n.codexHome(), n.legacyCodexHome()} {
		if dir := filepath.Join(home, "sessions"); !slices.Contains(roots.codex, dir) {
			roots.codex = append(roots.codex, dir)
		}
	}
	n.senders.mu.Lock()
	if n.senders.path == "" && n.dir != "" {
		n.senders.path = filepath.Join(n.dir, sendersCacheFile)
	}
	n.senders.mu.Unlock()
	req := proto.SendersRequest{Lines: lines}
	done := make(chan proto.SendersResult, 1)
	go func() {
		// Never unlocked: the thread ends with this goroutine, and its lowered priority with it.
		runtime.LockOSThread()
		lowerThreadPriority()
		done <- n.senders.query(ctx, req, roots, time.Now())
	}()
	return <-done
}

// query finds a sender for each line it can, reading what changed since the earliest line's lookback first.
func (x *senderIndex) query(ctx context.Context, req proto.SendersRequest, roots senderRoots, now time.Time) proto.SendersResult {
	start := time.Now()
	since, until := req.Lines[0].At, req.Lines[0].At
	for _, l := range req.Lines {
		if from := l.At.Add(-time.Duration(l.Lookback) * time.Second); from.Before(since) {
			since = from
		}
		if l.At.After(until) {
			until = l.At
		}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.load()
	stats := proto.SendersStats{Complete: true}
	listed := map[string]bool{}
	changed := false
	var looked []string
	for _, t := range senderTranscripts(roots, since) {
		listed[t.path] = true
		if t.mod.Before(since) {
			continue // nothing in it is late enough
		}
		stats.Files++
		looked = append(looked, t.path)
		if ctx.Err() != nil {
			stats.Complete = false
			continue
		}
		read, err := x.refresh(ctx, t, since.Add(-sendersMargin))
		if read > 0 {
			stats.Read++
			stats.Bytes += read
			changed = true
		}
		// A transcript that could not be read, or whose last line is still being written, may hold the call.
		if f := x.files[t.path]; err != nil || f == nil || f.Offset < t.size {
			stats.Complete = false
		}
	}
	for path, f := range x.files {
		if !listed[path] || now.Sub(f.Mod) > sendersKeep {
			delete(x.files, path)
			changed = true
		}
	}
	var calls []senderCall
	for _, path := range looked {
		f := x.files[path]
		if f == nil {
			continue
		}
		for _, c := range f.Calls {
			if !c.At.Before(since) && !c.At.After(until) {
				c.session = f.Session
				calls = append(calls, c)
			}
		}
	}
	sort.SliceStable(calls, func(i, j int) bool { return calls[i].At.Before(calls[j].At) })
	stats.Calls = len(calls)
	out := proto.SendersResult{Senders: []proto.SenderMatch{}}
	for _, l := range req.Lines {
		if c, ok := senderFor(calls, l); ok {
			out.Senders = append(out.Senders, proto.SenderMatch{Key: l.Key, Session: c.session, Tool: c.Tool, Pane: c.Pane,
				DelayMS: l.At.Sub(c.At).Milliseconds()})
		}
	}
	if changed {
		x.save(now)
	}
	stats.ElapsedMS = time.Since(start).Milliseconds()
	out.Stats = stats
	return out
}

// senderFor is the latest call of another session in l's lookback carrying one of its runs: one aimed at l's pane
// when l names it and there is one, else the latest of them.
func senderFor(calls []senderCall, l proto.SenderQuery) (senderCall, bool) {
	from := l.At.Add(-time.Duration(l.Lookback) * time.Second)
	hi := sort.Search(len(calls), func(i int) bool { return calls[i].At.After(l.At) })
	var latest *senderCall
	for i := hi - 1; i >= 0 && !calls[i].At.Before(from); i-- {
		c := &calls[i]
		if c.session == l.Session || !senderCarries(c.Words, l.Windows) {
			continue
		}
		if l.Pane == "" || c.Pane == l.Pane {
			return *c, true
		}
		if latest == nil {
			latest = c
		}
	}
	if latest != nil {
		return *latest, true
	}
	return senderCall{}, false
}

func senderCarries(words string, windows []string) bool {
	for _, w := range windows {
		if strings.Contains(words, w) {
			return true
		}
	}
	return false
}

// load reads the kept calls once; a missing, unreadable or older cache is an empty one.
func (x *senderIndex) load() {
	if x.loaded {
		return
	}
	x.loaded = true
	x.files = map[string]*senderFile{}
	if x.path == "" {
		return
	}
	raw, err := os.ReadFile(x.path)
	if err != nil {
		return
	}
	var kept struct {
		Version int                    `json:"version"`
		Files   map[string]*senderFile `json:"files"`
	}
	if json.Unmarshal(raw, &kept) == nil && kept.Version == sendersCacheVer && kept.Files != nil {
		x.files = kept.Files
	}
}

// save keeps the calls on disk (owner-only, written whole and renamed into place), without writes older than
// sendersWriteKeep; a failure only costs the next start a read.
func (x *senderIndex) save(now time.Time) {
	if x.path == "" {
		return
	}
	for _, f := range x.files {
		f.Writes = slices.DeleteFunc(f.Writes, func(w senderWrite) bool { return now.Sub(w.At) > sendersWriteKeep })
	}
	raw, err := json.Marshal(struct {
		Version int                    `json:"version"`
		Files   map[string]*senderFile `json:"files"`
	}{sendersCacheVer, x.files})
	if err != nil || os.MkdirAll(filepath.Dir(x.path), 0o700) != nil {
		return
	}
	tmp := x.path + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) != nil || os.Rename(tmp, x.path) != nil {
		_ = os.Remove(tmp)
	}
}

// senderTranscript is one transcript file on disk.
type senderTranscript struct {
	path  string
	size  int64
	mod   time.Time
	codex bool
}

// senderTranscripts lists the transcripts under roots: every Claude Code session file (projects/<dir>/<id>.jsonl),
// and the Codex rollouts of the dated directories from a day before since on.
func senderTranscripts(roots senderRoots, since time.Time) []senderTranscript {
	var out []senderTranscript
	add := func(path string, e os.DirEntry, codex bool) {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			return
		}
		out = append(out, senderTranscript{path: path, size: info.Size(), mod: info.ModTime(), codex: codex})
	}
	for _, projects := range roots.claude {
		dirs, _ := os.ReadDir(projects)
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			dir := filepath.Join(projects, d.Name())
			files, _ := os.ReadDir(dir)
			for _, f := range files {
				if !f.IsDir() && strings.HasSuffix(f.Name(), ".jsonl") {
					add(filepath.Join(dir, f.Name()), f, false)
				}
			}
		}
	}
	first := since.Add(-24 * time.Hour).UTC().Format("2006/01/02")
	for _, sessions := range roots.codex {
		years, _ := os.ReadDir(sessions)
		for _, y := range years {
			months, _ := os.ReadDir(filepath.Join(sessions, y.Name()))
			for _, m := range months {
				days, _ := os.ReadDir(filepath.Join(sessions, y.Name(), m.Name()))
				for _, d := range days {
					if y.Name()+"/"+m.Name()+"/"+d.Name() < first {
						continue
					}
					dir := filepath.Join(sessions, y.Name(), m.Name(), d.Name())
					files, _ := os.ReadDir(dir)
					for _, f := range files {
						if !f.IsDir() && strings.HasSuffix(f.Name(), ".jsonl") && rolloutID(f.Name()) != "" {
							add(filepath.Join(dir, f.Name()), f, true)
						}
					}
				}
			}
		}
	}
	return out
}

// refresh brings a transcript's calls up to date for lines from need on: a new file read from need's place in it,
// an earlier need reading the part before what was read, and what was appended since read from where the last read
// stopped (a file that shrank is read again). It says how many bytes it read.
func (x *senderIndex) refresh(ctx context.Context, t senderTranscript, need time.Time) (int64, error) {
	f := x.files[t.path]
	if f != nil && t.size < f.Offset {
		f = nil // rewritten
	}
	fh, err := os.Open(t.path)
	if err != nil {
		return 0, err
	}
	defer fh.Close()
	var read int64
	if f == nil {
		f = &senderFile{Codex: t.codex, Session: filepath.Base(strings.TrimSuffix(t.path, ".jsonl"))}
		if t.codex {
			f.Session = rolloutID(t.path)
		}
		if t.size >= sendersSeekLeast {
			f.Start = senderSeek(fh, need, t.size, t.codex)
			if f.Start > 0 {
				f.StartAt = need
				read += f.codexMeta(fh)
			}
		}
		f.Offset = f.Start
		x.files[t.path] = f
	} else if f.Start > 0 && need.Before(f.StartAt) {
		// An earlier window: the part before what was read, into a file of its own whose calls go first.
		from := senderSeek(fh, need, f.Start, t.codex)
		part := &senderFile{Codex: f.Codex, Session: f.Session, Cwd: f.Cwd}
		n, done, err := part.readRange(ctx, fh, from, f.Start)
		read += n
		if err != nil || !done {
			return read, err
		}
		f.Calls = append(part.Calls, f.Calls...)
		f.Start = from
		f.StartAt = need
		if from == 0 {
			f.StartAt = time.Time{}
		}
	}
	if t.size > f.Offset || !t.mod.Equal(f.Mod) {
		n, _, err := f.readRange(ctx, fh, f.Offset, t.size)
		read += n
		if err != nil {
			return read, err
		}
	}
	f.Size, f.Mod = t.size, t.mod
	return read, nil
}

// readRange reads the whole lines of [from, to) and keeps their calls, moving Offset past each line when reading on
// from it; done: it reached to.
func (f *senderFile) readRange(ctx context.Context, fh *os.File, from, to int64) (int64, bool, error) {
	if _, err := fh.Seek(from, io.SeekStart); err != nil {
		return 0, false, err
	}
	tail := from == f.Offset
	r := bufio.NewReaderSize(io.LimitReader(fh, to-from), 256<<10)
	var long []byte
	at, lines := from, 0
	for {
		chunk, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, chunk...)
			continue
		}
		if err != nil { // the end: a line without its newline yet is left for the next read
			if errors.Is(err, io.EOF) {
				return at - from, true, nil
			}
			return at - from, false, err
		}
		line := chunk
		if len(long) > 0 {
			long = append(long, chunk...)
			line, long = long, long[:0]
		}
		f.line(line)
		at += int64(len(line))
		if tail {
			f.Offset = at
		}
		if lines++; lines%4096 == 0 && ctx.Err() != nil {
			return at - from, false, ctx.Err()
		}
	}
}

// codexMeta reads a Codex rollout's first line (its session_meta: the directory) when reading starts past it.
func (f *senderFile) codexMeta(fh *os.File) int64 {
	if !f.Codex {
		return 0
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return 0
	}
	line, _ := bufio.NewReaderSize(io.LimitReader(fh, sendersProbeMax), 64<<10).ReadBytes('\n')
	f.line(line)
	return int64(len(line))
}

// senderSeek is the start of a line of fh at or before the first line from need on, in [0, hi): found by bisecting
// on the lines' timestamps, coarsely (to within a few hundred kilobytes); 0 when it cannot tell.
func senderSeek(fh *os.File, need time.Time, hi int64, codex bool) int64 {
	lo := int64(0)
	for hi-lo > 256<<10 {
		mid := lo + (hi-lo)/2
		start, ts, ok := senderProbe(fh, mid, hi, codex)
		switch {
		case !ok:
			hi = mid
		case ts.Before(need):
			lo = start
		default:
			hi = mid
		}
	}
	return lo
}

// senderProbe is the first line starting after off (before hi) that has a timestamp: where it starts and its time.
func senderProbe(fh *os.File, off, hi int64, codex bool) (int64, time.Time, bool) {
	if _, err := fh.Seek(off, io.SeekStart); err != nil {
		return 0, time.Time{}, false
	}
	r := bufio.NewReaderSize(io.LimitReader(fh, min(hi-off, sendersProbeMax)), 64<<10)
	skipped, err := r.ReadBytes('\n') // the rest of the line off falls in
	if err != nil {
		return 0, time.Time{}, false
	}
	start := off + int64(len(skipped))
	for range 8 {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return 0, time.Time{}, false
		}
		if ts, ok := senderLineTime(line, codex); ok {
			return start, ts, true
		}
		start += int64(len(line))
	}
	return 0, time.Time{}, false
}

var senderTimeKey = []byte(`"timestamp":"`)

// senderLineTime is a transcript line's own timestamp: Codex writes it first, Claude Code last.
func senderLineTime(line []byte, codex bool) (time.Time, bool) {
	i := bytes.LastIndex(line, senderTimeKey)
	if codex {
		i = bytes.Index(line, senderTimeKey)
	}
	if i < 0 {
		return time.Time{}, false
	}
	rest := line[i+len(senderTimeKey):]
	end := bytes.IndexByte(rest, '"')
	if end < 0 {
		return time.Time{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, string(rest[:end]))
	return ts, err == nil
}

var (
	// senderSendMarks: words a line must hold to send anything (senderVerbRe, agent_send, a2a_send); senderWriteMarks:
	// to write a file a send may read (Claude Code's Write, a shell heredoc, a Codex patch's added file).
	senderSendMarks  = [][]byte{[]byte("herdr"), []byte("tmux"), []byte("agent-messages"), []byte("agent_send"), []byte("a2a_send"), []byte(".sh")}
	senderWriteMarks = [][]byte{[]byte(`"name":"Write"`), []byte("<<"), []byte("Add File:")}
	senderCodexKinds = [][]byte{[]byte(`"function_call"`), []byte(`"custom_tool_call"`), []byte(`"local_shell_call"`)}
)

func senderHasAny(b []byte, marks [][]byte) bool {
	for _, m := range marks {
		if bytes.Contains(b, m) {
			return true
		}
	}
	return false
}

// line takes one transcript line: the calls in it, and the session's directory. Only a tool call that can send or
// write a file is parsed.
func (f *senderFile) line(b []byte) {
	if f.Codex {
		if bytes.Contains(b, []byte(`"session_meta"`)) || senderHasAny(b, senderCodexKinds) && (senderHasAny(b, senderSendMarks) || senderHasAny(b, senderWriteMarks)) {
			f.codexLine(b)
		}
		return
	}
	if !bytes.Contains(b, []byte(`"tool_use"`)) || !senderHasAny(b, senderSendMarks) && !senderHasAny(b, senderWriteMarks) {
		return
	}
	var l struct {
		Timestamp time.Time `json:"timestamp"`
		Cwd       string    `json:"cwd"`
		Message   struct {
			Content []struct {
				Type  string          `json:"type"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(b, &l) != nil {
		return
	}
	if l.Cwd != "" {
		f.Cwd = l.Cwd
	}
	for _, c := range l.Message.Content {
		if c.Type == "tool_use" {
			f.call(l.Timestamp, c.Name, c.Input)
		}
	}
}

// codexLine takes a Codex rollout line: its session's directory (session_meta) or a call.
func (f *senderFile) codexLine(b []byte) {
	var l struct {
		Timestamp time.Time `json:"timestamp"`
		Type      string    `json:"type"`
		Payload   struct {
			Type      string          `json:"type"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Input     string          `json:"input"`
			Cwd       string          `json:"cwd"`
			Action    json.RawMessage `json:"action"`
		} `json:"payload"`
	}
	if json.Unmarshal(b, &l) != nil {
		return
	}
	p := l.Payload
	switch {
	case l.Type == "session_meta":
		if p.Cwd != "" {
			f.Cwd = p.Cwd
		}
	case p.Type == "function_call":
		f.call(l.Timestamp, p.Name, json.RawMessage(p.Arguments))
	case p.Type == "custom_tool_call":
		in, _ := json.Marshal(map[string]string{"input": p.Input})
		f.call(l.Timestamp, p.Name, in)
	case p.Type == "local_shell_call":
		f.call(l.Timestamp, "local_shell", p.Action)
	}
}

var (
	// senderVerbRe: a command that types words into another Agent: herdr's prompt, run, send-text and send-keys,
	// tmux's send-keys, or Persona's Agent-message route.
	senderVerbRe   = lazyre.New(`\bherdr\b[\s\S]{0,200}?\b(?:agent\s+(?:prompt|send-keys)|pane\s+(?:run|send-text|send-keys))\b|\btmux\b[\s\S]{0,200}?\bsend-keys\b|/agent-messages\b`)
	senderHerdrRe  = lazyre.New(`\bherdr\b(?:\s+--?[\w-]+(?:[ =]\S+)?)*\s+(?:agent\s+(?:prompt|send-keys)|pane\s+(?:run|send-text|send-keys))\s+(?:--?[\w-]+\s+)*['"]?([\w:.@%-]+)`)
	senderTmuxRe   = lazyre.New(`\btmux\b[\s\S]{0,80}?\bsend-keys\b[^\n]*?\s-t\s*['"]?([\w:.@%$-]+)`)
	senderReadRe   = lazyre.New(`\$\(\s*(?:cat\s+|<\s*)['"]?([^\s'"()$]+)['"]?\s*\)|(?:^|[\s|;&])<\s*['"]?([^\s'"()$<>]+)['"]?|\bcat\s+['"]?([^\s'"()$|]+)['"]?\s*\|`)
	senderHeredoc  = lazyre.New(`\bcat\s*>\s*['"]?([^\s'"<>]+)['"]?\s*<<-?\s*['"]?(\w+)['"]?[^\n]*\n`)
	senderPatchAdd = lazyre.New(`(?m)^\*\*\* Add File: (.+)$`)
)

// call takes one tool call: the files it wrote (for a later $(cat file)), and the words it sent when it sends any.
func (f *senderFile) call(at time.Time, tool string, input json.RawMessage) {
	if at.IsZero() || len(input) == 0 {
		return
	}
	var v any
	if json.Unmarshal(input, &v) != nil {
		return
	}
	var parts []string
	senderStrings(v, &parts)
	text := strings.Join(parts, "\n")
	f.noteWrites(at, tool, v, text)
	agentSend := strings.HasSuffix(tool, "agent_send") || strings.HasSuffix(tool, "a2a_send")
	direct := (strings.Contains(text, "herdr") || strings.Contains(text, "tmux") || strings.Contains(text, "agent-messages")) &&
		senderVerbRe.Regexp().MatchString(text)
	if !agentSend && !direct && !f.runsSender(text) {
		return
	}
	if f.Cwd != "" && identity.InSpace(f.Cwd) {
		return // a space's session (Health) is never named as a sender
	}
	pane := ""
	if m := senderHerdrRe.Regexp().FindStringSubmatch(text); m != nil {
		pane = m[1]
	} else if m := senderTmuxRe.Regexp().FindStringSubmatch(text); m != nil {
		pane = m[1]
	}
	if strings.Contains(pane, "$") {
		pane = "" // a variable: not known here
	}
	words := text
	for _, m := range senderReadRe.Regexp().FindAllStringSubmatch(text, -1) {
		for _, p := range m[1:] {
			if p == "" {
				continue
			}
			if content, ok := f.written(p); ok {
				words += "\n" + content
			}
		}
	}
	plain := senderSquash(words, sendersWordsMax)
	if unescaped := senderUnescape(words); unescaped != words {
		if alt := senderSquash(unescaped, sendersWordsMax); alt != plain {
			plain += "\x00" + alt
		}
	}
	f.Calls = append(f.Calls, senderCall{At: at, Tool: tool, Pane: pane, Words: plain})
}

// senderScriptRe finds the shell scripts a command runs: a path ending in .sh, run by a shell or by itself.
var senderScriptRe = lazyre.New(`(?:^|[\s;&|(])(?:(?:ba|z)?sh\s+)?((?:[~./]|\$HOME/)?[\w./~$-]*\.sh)\b`)

// senderScriptMax is the largest script read to see whether it sends.
const senderScriptMax = 64 << 10

// senderScripts says, by path, whether a script on this disk names a send command, as of its size and modification
// time (a script edited since is read again).
var senderScripts = struct {
	sync.Mutex
	m map[string]senderScript
}{m: map[string]senderScript{}}

type senderScript struct {
	size  int64
	mod   time.Time
	sends bool
}

// runsSender: the command runs a script file on this disk whose content names a command that sends to another Agent
// (senderVerbRe): a lane's own wrapper around herdr or tmux (#25394). Its content is a fact on disk, read once per
// version; a script that is gone, too large or unreadable is no sender.
func (f *senderFile) runsSender(text string) bool {
	for _, m := range senderScriptRe.Regexp().FindAllStringSubmatch(text, -1) {
		if path := f.scriptPath(m[1]); path != "" && scriptSends(path) {
			return true
		}
	}
	return false
}

// scriptPath is where a script a command names is: ~ and $HOME expanded, a relative one under the session's directory;
// "" for one with another variable in it.
func (f *senderFile) scriptPath(p string) string {
	home, _ := os.UserHomeDir()
	for _, pre := range []string{"~/", "$HOME/"} {
		if rest, ok := strings.CutPrefix(p, pre); ok && home != "" {
			p = filepath.Join(home, rest)
		}
	}
	if strings.Contains(p, "$") {
		return ""
	}
	if !filepath.IsAbs(p) {
		if f.Cwd == "" {
			return ""
		}
		p = filepath.Join(f.Cwd, p)
	}
	return filepath.Clean(p)
}

func scriptSends(path string) bool {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > senderScriptMax {
		return false
	}
	senderScripts.Lock()
	defer senderScripts.Unlock()
	if s, ok := senderScripts.m[path]; ok && s.size == st.Size() && s.mod.Equal(st.ModTime()) {
		return s.sends
	}
	b, err := os.ReadFile(path)
	sends := err == nil && senderVerbRe.Regexp().Match(b)
	senderScripts.m[path] = senderScript{size: st.Size(), mod: st.ModTime(), sends: sends}
	return sends
}

// noteWrites keeps the files a call wrote: Claude Code's Write, a shell heredoc (cat > file <<EOF), a Codex patch's
// added file.
func (f *senderFile) noteWrites(at time.Time, tool string, v any, text string) {
	if m, ok := v.(map[string]any); ok && tool == "Write" {
		path, _ := m["file_path"].(string)
		content, _ := m["content"].(string)
		if path != "" {
			f.wrote(at, path, content)
		}
		return
	}
	if strings.Contains(text, "<<") {
		re := senderHeredoc.Regexp()
		for _, idx := range re.FindAllStringSubmatchIndex(text, -1) {
			path, delim := text[idx[2]:idx[3]], text[idx[4]:idx[5]]
			body := text[idx[1]:]
			end := strings.Index("\n"+body, "\n"+delim+"\n")
			if end < 0 {
				if !strings.HasSuffix(body, "\n"+delim) && !strings.HasSuffix(body, delim) {
					continue
				}
				end = len(body) - len(delim)
			}
			f.wrote(at, path, body[:max(0, end-1)])
		}
	}
	if strings.Contains(text, "Add File:") {
		for _, idx := range senderPatchAdd.Regexp().FindAllStringSubmatchIndex(text, -1) {
			path := strings.TrimSpace(text[idx[2]:idx[3]])
			var b strings.Builder
			for _, ln := range strings.Split(text[idx[1]:], "\n")[1:] {
				if !strings.HasPrefix(ln, "+") {
					break
				}
				b.WriteString(ln[1:])
				b.WriteByte('\n')
			}
			f.wrote(at, path, b.String())
		}
	}
}

// wrote remembers what the session last wrote to path, the latest sendersWrites files.
func (f *senderFile) wrote(at time.Time, path, content string) {
	path = f.abs(path)
	if len(content) > sendersWriteMax {
		content = strings.ToValidUTF8(content[:sendersWriteMax], "")
	}
	f.Writes = slices.DeleteFunc(f.Writes, func(w senderWrite) bool { return w.Path == path })
	f.Writes = append(f.Writes, senderWrite{At: at, Path: path, Content: content})
	if len(f.Writes) > sendersWrites {
		f.Writes = f.Writes[len(f.Writes)-sendersWrites:]
	}
}

// written is what the session last wrote to path.
func (f *senderFile) written(path string) (string, bool) {
	path = f.abs(path)
	for i := len(f.Writes) - 1; i >= 0; i-- {
		if f.Writes[i].Path == path {
			return f.Writes[i].Content, true
		}
	}
	return "", false
}

// abs is path as the session meant it: relative to its directory.
func (f *senderFile) abs(path string) string {
	if strings.HasPrefix(path, "~/") {
		return path // never expanded: the same spelling is matched
	}
	if !filepath.IsAbs(path) && f.Cwd != "" {
		return filepath.Join(f.Cwd, path)
	}
	return filepath.Clean(path)
}

// senderStrings appends every string in v, keys in order.
func senderStrings(v any, out *[]string) {
	switch x := v.(type) {
	case string:
		*out = append(*out, x)
	case []any:
		for _, e := range x {
			senderStrings(e, out)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			senderStrings(x[k], out)
		}
	}
}

// senderSquash is s without whitespace, at most n bytes (on a rune boundary).
func senderSquash(s string, n int) string {
	out := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	if len(out) > n {
		out = strings.ToValidUTF8(out[:n], "")
	}
	return out
}

// senderUnescape is a shell command's words as the shell hands them on: a backslash before a quote, a dollar, a
// backtick or a backslash taken out, and a single-quoted string's '\” as a quote.
func senderUnescape(s string) string {
	if !strings.ContainsAny(s, `\`) {
		return s
	}
	s = strings.ReplaceAll(s, `'\''`, `'`)
	return strings.NewReplacer(`\"`, `"`, `\$`, `$`, "\\`", "`", `\\`, `\`).Replace(s)
}
