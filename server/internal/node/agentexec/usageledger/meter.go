package usageledger

import (
	"hash/fnv"
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexlivetools"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

// Live-window constants.
const (
	Window  = 26 * time.Hour // "today" in any time zone, and the hour before
	Every   = 10 * time.Second
	maxRead = 64 << 20 // per file and scan; a backlog continues on the next scan
	MaxLine = codexlivetools.MaxLine
)

// Key identifies one summed minute/model/launcher/agent/dir bucket. It is
// comparable and keys maps.
type key struct {
	Minute   int64
	Model    string
	Launcher string
	Agent    string
	Dir      string // where its session started ("" while the manager does not keep it)
}

// File tracks one scanned transcript's offset and parser state.
type fileState struct {
	Session string // its session or thread id (Source.Session)
	Dir     string // where that session started, as a bucket names it; "" when not kept
	Off     int64
	Parser  tokenuse.Parser
	// Skip marks the latest non-More request as not counted; hasAt records that
	// At/AtSession hold a counted request so an orphan leading More chunk on a
	// fresh or reset File never creates a phantom zero-Key bucket. AtNanos is the
	// counted request's Unix nanos, used when a later More chunk omits its own
	// timestamp (tokenuse.Record.TimeNanos is 0 then).
	Skip      bool
	hasAt     bool
	At        Key
	AtSession string
	AtNanos   int64
	zst       liveStamp
}

// liveStamp is a compressed file's (size, mtime) scan marker.
type liveStamp struct {
	done  bool
	size  int64
	mtime time.Time
}

// unchanged reports whether the snapshot matches the last completed scan.
func (s *liveStamp) unchanged(size int64, mtime time.Time) bool {
	return s.done && s.size == size && s.mtime.Equal(mtime)
}

// mark records a completed scan for the given file snapshot.
func (s *liveStamp) mark(size int64, mtime time.Time) {
	s.done, s.size, s.mtime = true, size, mtime
}

// Report is the typed "usage" notification payload. Its JSON field names match
// the historical map payload exactly.
type report struct {
	Buckets   []proto.UsageReportBucket `json:"buckets"`
	Full      bool                      `json:"full"`
	Launchers bool                      `json:"launchers"`
	Dirs      []proto.UsageDir          `json:"dirs,omitempty"`
}

// Meter is the incremental token-usage aggregator and the backfill scanner's
// counting engine. All fields are exported so the node root's white-box tests
// drive the exact historical lifecycle through a root alias.
type meter struct {
	Files   map[string]*File
	Buckets map[Key]*proto.UsageReportBucket
	Dirty   map[Key]bool
	// Counted: every reply counted in the window (record Key -> minute), so a
	// fork's copy in another file is not counted again.
	Counted map[string]int64
	// LauncherOf names the launcher of a session ("" unknown); nil: none.
	LauncherOf  func(session string) string
	Sessions    bool   // live reports split by session, negotiated once per connection
	LegacyCodex string // the only registered home whose session IDs are raw thread IDs
	Sent        bool   // the first report (full) is out
	SentAt      time.Time
	// Backfill knobs: Step is bucket seconds (0 => a minute); Until stops
	// counting; Seen hashes reply ids for the long backfill window.
	Step  int64
	Until time.Time
	Seen  map[uint64]struct{}
	// Directory attribution ports.
	FileDir   func(Path) string
	RecordDir func(q Query, session string) string
	// CwdDir resolves a compressed backfill file's recorded cwd to a bucket
	// directory (the root binds session-state + DirKey).
	CwdDir func(*BackfillFile) string
	Dirs   *DirBook
	// Live is the optional five-second sliding-window rate ring (#36157). The
	// live node meter attaches it; backfill meters leave it nil so historical
	// scans never feed live telemetry.
	Live *LiveRate
	// Open is the opener seam; nil uses Host.Open.
	Open OpenFunc
}

// NewMeter returns an empty meter with the live maps.
func NewMeter() *Meter {
	return &Meter{
		Files:   map[string]*File{},
		Buckets: map[Key]*proto.UsageReportBucket{},
		Dirty:   map[Key]bool{},
		Counted: map[string]int64{},
	}
}

// NewLiveMeter is NewMeter with the five-second live-rate ring attached for the
// running node. Historical backfill meters use NewMeter and leave Live nil.
func NewLiveMeter() *Meter {
	m := NewMeter()
	m.Live = newLiveRate()
	return m
}

// LiveEvery is the live-rate frame cadence.
const LiveEvery = 5 * time.Second

// liveFrame drains the ring for one tick and returns the frame to send, or nil
// when idle/unchanged. It is safe to call from the meter's scan loop.
func (m *Meter) liveFrame(now time.Time) *proto.LiveRateFrame {
	if m.Live == nil {
		return nil
	}
	return m.Live.drain(now)
}

// ObserveRuntime feeds one deduplicated non-file-metered runtime usage report
// (buffered by the node's runtimeextras.UsageReports) into the same five-second
// ring file-metered records use. Each accepted report is one counted request;
// request-id deduplication already happened before the observation was buffered.
// A nil meter or ring (historical/backfill meters) drops the event.
func (m *Meter) ObserveRuntime(whenNanos int64, model, launcher, session string, input, cacheWrite, cacheRead, output int64) {
	if m == nil || m.Live == nil {
		return
	}
	m.Live.observe(whenNanos, model, launcher, session, input, cacheWrite, cacheRead, output, true)
}

// RuntimeLiveSource is the node's buffer of accepted, deduplicated runtime
// usage reports. The node binds it to runtimeextras.UsageReports; usageledger
// never imports internal/node. DrainLive hands over every buffered observation
// once and clears the buffer.
type RuntimeLiveSource interface {
	DrainLive(emit func(atNanos int64, model, launcher, session string, input, cacheWrite, cacheRead, output int64))
}

// LiveFrameFromRuntime drains the node's buffered runtime observations into the
// five-second ring and then drains the frame for now. Runtime agents therefore
// enter the exact same sliding window and cadence as file-metered agents in one
// tick, before the frame is emitted. A nil source is ignored; a meter without a
// ring still drains the source so its buffer cannot grow.
func (m *Meter) LiveFrameFromRuntime(now time.Time, source RuntimeLiveSource) *proto.LiveRateFrame {
	if source != nil {
		source.DrainLive(m.ObserveRuntime)
	}
	return m.liveFrame(now)
}

func (m *Meter) opener() OpenFunc {
	if m.Open != nil {
		return m.Open
	}
	return Host.Open
}

// newFile is the meter's base state of a file read for the first time, from
// off: session id and parser only. Directory/codex attribution is applied by
// newAttributedFile so the zst single-pass path keeps its cwd precedence.
func (m *Meter) newFile(f Path, off int64) *File {
	return &File{Session: f.Source.Session(f.Path), Off: off, Parser: f.Source.Parser()}
}

// newAttributedFile is newFile with the legacy Codex source-id rewrite and the
// directory attribution port, matching the historical root newFile method.
func (m *Meter) newAttributedFile(f Path, off int64) *File {
	uf := m.newFile(f, off)
	if m.LegacyCodex != "" && f.Source.Agent() == tokenuse.Codex && Host.CodexSource != nil {
		uf.Session = Host.CodexSource(f.Path, m.LegacyCodex)
	}
	if m.FileDir != nil {
		uf.Dir = m.FileDir(f)
	}
	return uf
}

// Scan reads what f gained since the last scan, up to the size its stat says.
func (m *Meter) Scan(f Path, cutoff time.Time) {
	if Host.Zst.IsZst(f.Path) {
		m.scanZst(f, cutoff)
		return
	}
	uf := m.Files[f.Path]
	if uf == nil {
		// Defer attributing a brand-new 0-byte transcript until its opening step is
		// written so parent/cwd headers (e.g. agy subagent sender, Codex session_meta)
		// are not latched as unresolved.
		if f.Stat.Size() == 0 {
			return
		}
		uf = m.newAttributedFile(f, startOffset(f.Path, f.Stat.Size(), cutoff))
		m.Files[f.Path] = uf
	}
	if f.Stat.Size() < uf.Off { // rewritten: read again, its session start dir kept
		*uf = File{Dir: uf.Dir, Session: uf.Session, Parser: f.Source.Parser()}
	}
	if f.Stat.Size() == uf.Off {
		return
	}
	fh, err := m.opener()(f.Path)
	if err != nil {
		return
	}
	defer fh.Close()
	end := min(f.Stat.Size(), uf.Off+maxRead)
	uf.Off += eachLine(io.NewSectionReader(fh, uf.Off, end-uf.Off), func(line []byte) {
		if r, ok := uf.Parser.Line(line); ok {
			m.Add(uf, r, cutoff)
		}
	})
}

// scanZst streams a compressed .jsonl.zst rollout once per (size, mtime).
func (m *Meter) scanZst(f Path, cutoff time.Time) {
	uf := m.Files[f.Path]
	if uf != nil && uf.zst.unchanged(f.Stat.Size(), f.Stat.ModTime()) {
		return
	}
	if uf == nil {
		uf = m.newAttributedFile(f, 0)
		m.Files[f.Path] = uf
	} else {
		*uf = File{Dir: uf.Dir, Session: uf.Session, Parser: f.Source.Parser()}
	}
	off, ok := Host.Zst.StreamLive(f.Path, f.Stat.Size(), m.opener(), eachLine, func(line []byte) {
		if r, ok := uf.Parser.Line(line); ok {
			m.Add(uf, r, cutoff)
		}
	})
	if ok {
		uf.Off = off
		uf.zst.mark(f.Stat.Size(), f.Stat.ModTime())
	}
}

// Add counts a record of uf's session with the historical dedupe rules.
func (m *Meter) Add(uf *File, r tokenuse.Record, cutoff time.Time) {
	if r.More {
		if uf.hasAt && !uf.Skip {
			whenNanos := r.TimeNanos
			if whenNanos <= 0 {
				whenNanos = uf.AtNanos // a timestamp-less More chunk belongs to its request's bucket
			}
			m.addTo(uf.At, uf.AtSession, r.Tokens, false, whenNanos)
		}
		return
	}
	uf.Skip = true
	if r.TimeNanos < cutoff.UnixNano() || !m.Until.IsZero() && r.TimeNanos >= m.Until.UnixNano() {
		return
	}
	step := m.Step
	if step <= 0 {
		step = 60
	}
	minute := r.TimeNanos / 1_000_000_000 / step * step
	if r.Key != "" && m.Seen != nil {
		h := fnv.New64a()
		h.Write([]byte(r.Key))
		if _, ok := m.Seen[h.Sum64()]; ok {
			return
		}
		m.Seen[h.Sum64()] = struct{}{}
	} else if r.Key != "" {
		if _, ok := m.Counted[r.Key]; ok {
			return
		}
		m.Counted[r.Key] = minute
	}
	model := r.Model
	if model == "" {
		model = "unknown"
	}
	session := uf.Session
	if r.Session != "" { // a database row says its session
		session = r.Session
	}
	launcher := ""
	if m.LauncherOf != nil && session != "" {
		launcher = m.LauncherOf(session)
	}
	uf.Skip, uf.hasAt, uf.At = false, true, Key{Minute: minute, Model: model, Launcher: launcher, Agent: r.Agent, Dir: uf.Dir}
	uf.AtSession = session
	uf.AtNanos = r.TimeNanos
	m.addTo(uf.At, session, r.Tokens, true, r.TimeNanos)
}

// addTo adds t to bucket k, counting a request when request is true. whenNanos
// is the record time used by the five-second live-rate ring.
func (m *Meter) addTo(k Key, session string, t tokenuse.Tokens, request bool, whenNanos int64) {
	b := m.Buckets[k]
	if b == nil {
		b = &proto.UsageReportBucket{UsageBucket: proto.UsageBucket{Minute: k.Minute, Model: k.Model, Launcher: k.Launcher, Agent: k.Agent, Dir: k.Dir}}
		m.Buckets[k] = b
	}
	delta := proto.UsageCounts{Input: t.Input, CacheWrite: t.CacheWrite, CacheRead: t.CacheRead, Output: t.Output}
	if request {
		delta.Requests = 1
	}
	b.Add(session, m.Sessions, delta)
	m.Dirty[k] = true
	if m.Live != nil {
		m.Live.observe(whenNanos, k.Model, k.Launcher, session, t.Input, t.CacheWrite, t.CacheRead, t.Output, request)
	}
}

// Prune drops buckets and dedupe keys older than cutoff and files no longer
// present/modified in the window.
func (m *Meter) Prune(cutoff time.Time) {
	for k := range m.Buckets {
		if k.Minute < cutoff.Unix()/60*60 {
			delete(m.Buckets, k)
			delete(m.Dirty, k)
		}
	}
	for r, minute := range m.Counted {
		if minute < cutoff.Unix()/60*60 {
			delete(m.Counted, r)
		}
	}
	for p := range m.Files {
		if st, err := os.Stat(p); err != nil || st.ModTime().Before(cutoff) {
			delete(m.Files, p)
		}
	}
}

// Report builds the changed/full report. It returns false when nothing changed
// within the per-minute quiet window.
func (m *Meter) Report(now time.Time) (*Report, bool) {
	full := !m.Sent
	if !full && len(m.Dirty) == 0 {
		if elapsed := now.Sub(m.SentAt); elapsed >= 0 && elapsed < time.Minute {
			return nil, false
		}
	}
	list := []proto.UsageReportBucket{}
	for k, b := range m.Buckets {
		if full || m.Dirty[k] {
			list = append(list, *b)
		}
	}
	m.Dirty = map[Key]bool{}
	m.Sent, m.SentAt = true, now
	out := &Report{Buckets: list, Full: full, Launchers: true}
	if m.Dirs != nil {
		if dirs := m.Dirs.take(full); len(dirs) > 0 {
			out.Dirs = dirs
		}
	}
	return out, true
}

// eachLine is the forward line scanner shared with the node root's lines.go.
func eachLine(r io.Reader, fn func([]byte)) int64 {
	return eachLineAt(r, func(line []byte, _, _ int64) bool { fn(line); return true })
}

// eachLineAt scans complete lines with offsets.
func eachLineAt(r io.Reader, fn func(line []byte, at, size int64) bool) int64 {
	return codexlivetools.ScanLines(r, fn)
}

// startOffset finds where a big file's window starts by stepping back from EOF.
func startOffset(path string, size int64, cutoff time.Time) int64 {
	off, _ := startOffsetFrom(path, size, cutoff, 4<<20)
	return off
}

// startOffsetFrom is startOffset with a caller-chosen small-file threshold.
func startOffsetFrom(path string, size int64, cutoff time.Time, small int64) (off, probed int64) {
	return Host.Zst.StartOffsetFrom(path, size, cutoff, small)
}

// firstTime is the first timestamp value in b.
func firstTime(b []byte) time.Time { return Host.Zst.FirstTime(b) }
