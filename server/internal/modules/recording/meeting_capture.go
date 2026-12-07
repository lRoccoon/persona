package recording

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Server-internal meeting capture port (internal/recordinghost.Capture): allows server-hosted capture integrations
// (such as the Feishu / Lark meeting bot) to upload recording state, stream 16 kHz mono PCM16 audio into hub
// transcription, stop meetings, and manage capture metadata without device credentials.

// putKBRecording stores an upload into knowledge base e through the same writer, transcription readiness, wake,
// and hub-mode upload path as PUT /api/v1/recordings/{id}.
func (s *Recordings) putKBRecording(e *kb.Engine, id string, u recordingwire.RecordingUpload) (recordingwire.RecordingPut, error) {
	meeting := strings.EqualFold(strings.TrimSpace(string(u.Kind)), string(recordingwire.RecordingMeeting))
	if meeting {
		// Whether hub transcription is ready is read under the knowledge base's locks (the first upload naming the
		// hub), as it stands: probed here first, and waited for while no answer stands (the choice just changed),
		// so a probe in flight never makes a ready hub look unavailable.
		s.transcriptionReadyAwait()
	}
	put, err := writersOf(e).PutRecording(id, u, time.Now())
	if err != nil {
		return put, err
	}
	rid, _ := recordingwire.RecordingID(id)
	day := dayUpload(u)
	if put.Status == recordingwire.RecordingStored && (u.Complete || day || put.TitleDue) {
		// its summary and minutes now, not at the next round; a day's recap repaired or final; its live title (#8873)
		s.kbWake()
	}
	if put.Status == recordingwire.RecordingStored && put.Transcription == recordingwire.TranscriptionHub {
		s.hubUploaded(e, rid, put.Segments, u.Complete) // the timeline, the recorder's text (as stored), the fallback
	}
	return put, nil
}

// capturePort implements recordingwire.Capture (aliased as recordinghost.Capture) over a Recordings module instance.
type capturePort struct {
	s *Recordings
}

var _ recordingwire.Capture = capturePort{}

func (c capturePort) Put(ctx context.Context, id string, u recordingwire.RecordingUpload) (recordingwire.RecordingPut, error) {
	e, err := c.s.kbGet(ctx)
	if err != nil {
		return recordingwire.RecordingPut{}, err
	}
	if !c.s.meetingWritable(ctx, e) {
		return recordingwire.RecordingPut{}, kbwire.ErrReadOnly
	}
	return c.s.putKBRecording(e, id, u)
}

func (c capturePort) OpenFeed(ctx context.Context, id string, cb recordingwire.CaptureCallbacks) (recordingwire.CaptureFeed, error) {
	e, err := c.s.kbGet(ctx)
	if err != nil {
		return nil, err
	}
	aw, err := writersOf(e).AudioOpen(id)
	if code := c.s.audioRefusal(ctx, e, err); code != "" {
		if aw != nil {
			_ = aw.Close()
		}
		return nil, &recordingwire.CaptureFeedError{Code: code, Err: audioRefusalErr(code, err)}
	}
	rid, _ := recordingwire.RecordingID(id)
	if _, rec, err := writersOf(e).MeetingRead(rid); err == nil && rec.Stopped() {
		_ = aw.Close()
		return nil, &recordingwire.CaptureFeedError{Code: codeRecordingStopped, Err: recordingwire.ErrRecordingStopped}
	}
	run := c.s.hubRunFor(e, rid)
	if run == nil {
		_ = aw.Close()
		return nil, &recordingwire.CaptureFeedError{Code: codeTranscriptionFinal, Err: recordingwire.ErrTranscriptionFinal}
	}
	peer := newCapturePeer(cb)
	if code := run.attach(peer); code != "" {
		_ = aw.Close()
		return nil, &recordingwire.CaptureFeedError{Code: code, Err: audioCodeErr(code)}
	}
	f := &captureFeed{
		s:        c.s,
		e:        e,
		rid:      rid,
		aw:       aw,
		run:      run,
		peer:     peer,
		stopAcks: make(chan struct{}),
	}
	f.stopStart = trackedAfterFunc(&f.helpers, c.s.tm().audioStartWait, func() { peer.fail(codeBadFrame) })
	peer.start(&c.s.hubTr.wg, f.onPeerDone)
	return f, nil
}

func (c capturePort) Stop(ctx context.Context, id string) (recordingwire.CaptureStopState, error) {
	e, err := c.s.kbGet(ctx)
	if err != nil {
		return "", err
	}
	return c.s.stopMeeting(ctx, e, id)
}

func (c capturePort) UpdateCapturePageToken(ctx context.Context, id, pageToken string) error {
	e, err := c.s.kbGet(ctx)
	if err != nil {
		return err
	}
	if !c.s.meetingWritable(ctx, e) {
		return kbwire.ErrReadOnly
	}
	return writersOf(e).UpdateCapturePageToken(id, pageToken)
}

func (c capturePort) ActiveCaptures(ctx context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	e, err := c.s.kbGet(ctx)
	if err != nil {
		return nil, err
	}
	return writersOf(e).ActiveCaptures(kind), nil
}

func (c capturePort) UpsertArtifact(ctx context.Context, id string, in recordingwire.ArtifactUpsert) (recordingwire.Artifact, bool, error) {
	e, err := c.s.kbGet(ctx)
	if err != nil {
		return recordingwire.Artifact{}, false, err
	}
	if !c.s.meetingWritable(ctx, e) {
		return recordingwire.Artifact{}, false, kbwire.ErrReadOnly
	}
	art, material, err := writersOf(e).ArtifactUpsert(id, in)
	if err != nil {
		return recordingwire.Artifact{}, false, err
	}
	if material {
		c.s.kbWake()
	}
	return art, material, nil
}

func (c capturePort) Artifacts(ctx context.Context, id string) ([]recordingwire.Artifact, error) {
	e, err := c.s.kbGet(ctx)
	if err != nil {
		return nil, err
	}
	list, _, err := writersOf(e).Artifacts(id)
	return list, err
}

// audioRefusalErr picks the sentinel error wrapped by CaptureFeedError for an audioRefusal code.
func audioRefusalErr(code string, err error) error {
	if code == assistantwire.CodeKBReadOnly {
		return kbwire.ErrReadOnly
	}
	if err != nil {
		return err
	}
	return audioCodeErr(code)
}

// audioCodeErr maps an audio socket wire code to its sentinel error when no underlying error exists.
func audioCodeErr(code string) error {
	switch code {
	case codeRecordingDeleted:
		return recordingwire.ErrRecordingDeleted
	case codeRecordingNotFound:
		return kbwire.ErrNotFound
	case assistantwire.CodeKBReadOnly:
		return kbwire.ErrReadOnly
	case codeNotHub:
		return recordingwire.ErrNotHub
	case codeTranscriptExpired:
		return recordingwire.ErrTranscriptExpired
	case codeTranscriptionFinal:
		return recordingwire.ErrTranscriptionFinal
	case codeRecordingStopped:
		return recordingwire.ErrRecordingStopped
	case codeAudioFull:
		return recordingwire.ErrAudioFull
	case codeBadFrame, codeBadAudio:
		return recordingwire.ErrBadAudio
	}
	return recordingwire.ErrFeedClosed
}

// ---- in-process audioPeer and CaptureFeed ----

const (
	captureEvReady uint8 = iota + 1
	captureEvAck
	captureEvLine
	captureEvInterim
	captureEvProblem
	captureEvStop
	captureEvReminder
	captureEvError
)

type captureEvent struct {
	kind    uint8
	ready   recordingwire.CaptureReady
	at      float64
	line    recordingwire.CaptureLine
	text    string
	code    string
	reason  string
	minutes int
	fatal   bool
}

// capturePeer implements audioPeer for an in-process CaptureFeed, delivering server-to-recorder frames in FIFO
// order on a dedicated goroutine so hubRun locks are never held across caller callbacks.
type capturePeer struct {
	cb      recordingwire.CaptureCallbacks
	out     chan captureEvent
	done    chan struct{}
	mu      sync.Mutex
	closed  bool
	errCode string
}

var _ audioPeer = (*capturePeer)(nil)

func newCapturePeer(cb recordingwire.CaptureCallbacks) *capturePeer {
	return &capturePeer{
		cb:   cb,
		out:  make(chan captureEvent, audioSendQueue),
		done: make(chan struct{}),
	}
}

func (p *capturePeer) start(wg *sync.WaitGroup, onDone func()) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(p.done)
		for ev := range p.out {
			p.dispatch(ev)
		}
		if onDone != nil {
			onDone()
		}
	}()
}

func (p *capturePeer) dispatch(ev captureEvent) {
	switch ev.kind {
	case captureEvReady:
		if p.cb.OnReady != nil {
			p.cb.OnReady(ev.ready)
		}
	case captureEvAck:
		if p.cb.OnAck != nil {
			p.cb.OnAck(ev.at)
		}
	case captureEvLine:
		if p.cb.OnLine != nil {
			p.cb.OnLine(ev.line)
		}
	case captureEvInterim:
		if p.cb.OnInterim != nil {
			p.cb.OnInterim(ev.at, ev.text)
		}
	case captureEvProblem:
		if p.cb.OnProblem != nil {
			p.cb.OnProblem(ev.code)
		}
	case captureEvStop:
		if p.cb.OnStop != nil {
			p.cb.OnStop()
		}
	case captureEvReminder:
		if p.cb.OnReminder != nil {
			p.cb.OnReminder(ev.reason, ev.minutes)
		}
	case captureEvError:
		if p.cb.OnError != nil {
			p.cb.OnError(ev.code, ev.fatal)
		}
	}
}

func (p *capturePeer) send(v any) {
	ev, ok := decodeCaptureEvent(v)
	if !ok {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	select {
	case p.out <- ev:
	default:
		if p.errCode == "" {
			p.errCode = codeHubFailed
		}
		p.closed = true
		close(p.out)
	}
}

func (p *capturePeer) fail(code string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	if p.errCode == "" {
		p.errCode = code
	}
	select {
	case p.out <- captureEvent{kind: captureEvError, code: code, fatal: true}:
	default:
	}
	p.closed = true
	close(p.out)
}

func (p *capturePeer) closeWith(websocket.StatusCode) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	close(p.out)
}

func (p *capturePeer) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *capturePeer) errorCode() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.errCode
}

func (p *capturePeer) closedErr() error {
	if code := p.errorCode(); code != "" {
		return &recordingwire.CaptureFeedError{Code: code, Err: recordingwire.ErrFeedClosed}
	}
	return recordingwire.ErrFeedClosed
}

// decodeCaptureEvent converts a hubRun/audioSocket frame map into a typed captureEvent without holding references
// to mutable caller slices.
func decodeCaptureEvent(v any) (captureEvent, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		raw, err := json.Marshal(v)
		if err != nil || json.Unmarshal(raw, &m) != nil {
			return captureEvent{}, false
		}
	}
	typ, _ := m["type"].(string)
	switch typ {
	case "ready":
		from, _ := asFloat64(m["from"])
		next, _ := asInt(m["next"])
		gaps := cloneGaps(m["gaps"])
		return captureEvent{
			kind:  captureEvReady,
			ready: recordingwire.CaptureReady{From: from, Gaps: gaps, Next: next},
		}, true
	case "ack":
		at, _ := asFloat64(m["at"])
		return captureEvent{kind: captureEvAck, at: at}, true
	case "line":
		n, _ := asInt(m["n"])
		start, _ := asFloat64(m["start"])
		end, _ := asFloat64(m["end"])
		text, _ := m["text"].(string)
		return captureEvent{
			kind: captureEvLine,
			line: recordingwire.CaptureLine{N: n, Start: start, End: end, Text: text},
		}, true
	case "interim":
		start, _ := asFloat64(m["start"])
		text, _ := m["text"].(string)
		return captureEvent{kind: captureEvInterim, at: start, text: text}, true
	case "problem":
		code, _ := m["code"].(string)
		return captureEvent{kind: captureEvProblem, code: code}, true
	case "stop":
		return captureEvent{kind: captureEvStop}, true
	case "reminder":
		reason, _ := m["reason"].(string)
		minutes, _ := asInt(m["minutes"])
		return captureEvent{kind: captureEvReminder, reason: reason, minutes: minutes}, true
	case "error":
		code, _ := m["code"].(string)
		fatal, _ := m["fatal"].(bool)
		return captureEvent{kind: captureEvError, code: code, fatal: fatal}, true
	}
	return captureEvent{}, false
}

func asFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

func asInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	}
	return 0, false
}

func cloneGaps(v any) [][2]float64 {
	if g, ok := v.([][2]float64); ok {
		if g == nil {
			return [][2]float64{}
		}
		return slices.Clone(g)
	}
	return [][2]float64{}
}

// captureFeed implements recordingwire.CaptureFeed over an attached capturePeer, AudioWriter, and hubRun.
type captureFeed struct {
	s    *Recordings
	e    *kb.Engine
	rid  string
	aw   *writers.AudioWriter
	run  *hubRun
	peer *capturePeer

	mu        sync.Mutex
	started   bool
	closed    bool
	pos       int64
	stopStart func() bool
	ackDone   chan struct{}

	wrote       atomic.Bool
	ended       atomic.Bool
	stopAcks    chan struct{}
	stopAckOnce sync.Once
	detachOne   sync.Once
	closeAWOnce sync.Once
	helpers     sync.WaitGroup
}

var _ recordingwire.CaptureFeed = (*captureFeed)(nil)

func (f *captureFeed) Start(timeline *recordingwire.Timeline) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.started {
		return recordingwire.ErrFeedStarted
	}
	if f.closed || f.peer.isClosed() {
		f.closed = true
		return f.peer.closedErr()
	}
	if f.stopStart != nil && !f.stopStart() {
		f.closed = true
		return f.peer.closedErr()
	}
	var tl *recordingwire.Timeline
	if timeline != nil {
		var cp recordingwire.Timeline
		cp.Merge(*timeline)
		tl = &cp
	}
	from := f.aw.HeldTo()
	held, _ := writersOf(f.e).AudioHeld(f.rid)
	gaps := recordingwire.GapsIn(held, 0, from)
	if gaps == nil {
		gaps = [][2]float64{}
	}
	f.pos = int64(math.Round(from * recordingwire.AudioRate))
	f.started = true
	f.run.begin(f.peer, tl, from, gaps)

	ackDone := make(chan struct{})
	f.ackDone = ackDone
	f.helpers.Add(1)
	go func() {
		defer f.helpers.Done()
		defer close(ackDone)
		t := time.NewTicker(f.s.tm().audioAckEvery)
		defer t.Stop()
		for {
			select {
			case <-f.stopAcks:
				return
			case <-f.peer.done:
				return
			case <-t.C:
			}
			if !f.wrote.Swap(false) {
				continue
			}
			at, err := f.aw.Sync()
			if err != nil {
				f.peer.fail(audioWriteCode(err))
				return
			}
			f.peer.send(map[string]any{"type": "ack", "at": at})
		}
	}()
	return nil
}

func (f *captureFeed) Audio(pcm []byte) error {
	f.mu.Lock()
	if f.closed || f.peer.isClosed() {
		f.closed = true
		f.mu.Unlock()
		return f.peer.closedErr()
	}
	if !f.started {
		f.closed = true
		f.mu.Unlock()
		f.failAndDetach(codeBadFrame)
		return &recordingwire.CaptureFeedError{Code: codeBadFrame, Err: recordingwire.ErrFeedNotStarted}
	}
	if len(pcm)%2 != 0 || len(pcm) > maxAudioFrame {
		f.closed = true
		f.mu.Unlock()
		f.failAndDetach(codeBadFrame)
		return &recordingwire.CaptureFeedError{Code: codeBadFrame, Err: recordingwire.ErrBadAudio}
	}
	if len(pcm) == 0 {
		f.mu.Unlock()
		return nil
	}
	at := float64(f.pos) / recordingwire.AudioRate
	err := f.aw.Write(at, pcm)
	if err != nil && !errors.Is(err, recordingwire.ErrAudioFull) {
		code := audioWriteCode(err)
		f.closed = true
		f.mu.Unlock()
		f.failAndDetach(code)
		return &recordingwire.CaptureFeedError{Code: code, Err: err}
	}
	f.run.audio(at, pcm)
	if err != nil {
		f.closed = true
		f.mu.Unlock()
		f.failAndDetach(codeAudioFull)
		return &recordingwire.CaptureFeedError{Code: codeAudioFull, Err: recordingwire.ErrAudioFull}
	}
	f.pos += int64(len(pcm) / 2)
	f.wrote.Store(true)
	f.mu.Unlock()
	return nil
}

func (f *captureFeed) Seek(at float64) error {
	f.mu.Lock()
	if f.closed || f.peer.isClosed() {
		f.closed = true
		f.mu.Unlock()
		return f.peer.closedErr()
	}
	if !f.started {
		f.closed = true
		f.mu.Unlock()
		f.failAndDetach(codeBadFrame)
		return &recordingwire.CaptureFeedError{Code: codeBadFrame, Err: recordingwire.ErrFeedNotStarted}
	}
	if !finiteTime(at) {
		f.closed = true
		f.mu.Unlock()
		f.failAndDetach(codeBadFrame)
		return &recordingwire.CaptureFeedError{Code: codeBadFrame, Err: recordingwire.ErrBadAudio}
	}
	f.pos = int64(math.Round(at * recordingwire.AudioRate))
	f.mu.Unlock()
	return nil
}

func (f *captureFeed) Role(at float64, attendance string) error {
	f.mu.Lock()
	if f.closed || f.peer.isClosed() {
		f.closed = true
		f.mu.Unlock()
		return f.peer.closedErr()
	}
	if !f.started {
		f.closed = true
		f.mu.Unlock()
		f.failAndDetach(codeBadFrame)
		return &recordingwire.CaptureFeedError{Code: codeBadFrame, Err: recordingwire.ErrFeedNotStarted}
	}
	run := f.run
	f.mu.Unlock()
	if finiteTime(at) {
		run.roleFrame(at, attendance)
	}
	return nil
}

func (f *captureFeed) Speaking(on bool, at float64, text string) error {
	f.mu.Lock()
	if f.closed || f.peer.isClosed() {
		f.closed = true
		f.mu.Unlock()
		return f.peer.closedErr()
	}
	if !f.started {
		f.closed = true
		f.mu.Unlock()
		f.failAndDetach(codeBadFrame)
		return &recordingwire.CaptureFeedError{Code: codeBadFrame, Err: recordingwire.ErrFeedNotStarted}
	}
	run, peer := f.run, f.peer
	f.mu.Unlock()
	if finiteTime(at) {
		run.speaking(peer, on, at, text)
	}
	return nil
}

func (f *captureFeed) End(at float64) error {
	f.mu.Lock()
	if f.closed || f.peer.isClosed() {
		f.closed = true
		f.mu.Unlock()
		return f.peer.closedErr()
	}
	if !f.started {
		f.closed = true
		f.mu.Unlock()
		f.failAndDetach(codeBadFrame)
		return &recordingwire.CaptureFeedError{Code: codeBadFrame, Err: recordingwire.ErrFeedNotStarted}
	}
	if !finiteTime(at) {
		at = float64(f.pos) / recordingwire.AudioRate
	}
	f.ended.Store(true)
	f.closed = true
	ackDone := f.ackDone
	f.mu.Unlock()

	f.stopTimers()
	if ackDone != nil {
		<-ackDone
	}
	f.s.audioEnd(f.e, f.run, f.peer, f.aw, f.rid, at)
	f.detach(true)
	<-f.peer.done
	if code := f.peer.errorCode(); code != "" {
		return &recordingwire.CaptureFeedError{Code: code, Err: recordingwire.ErrFeedClosed}
	}
	return nil
}

func (f *captureFeed) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.stopTimers()
	f.detach(f.ended.Load())
	f.peer.closeWith(websocket.StatusNormalClosure)
	return nil
}

func (f *captureFeed) Done() <-chan struct{} {
	return f.peer.done
}

func (f *captureFeed) failAndDetach(code string) {
	f.stopTimers()
	f.peer.fail(code)
	f.detach(false)
}

func (f *captureFeed) stopTimers() {
	if f.stopStart != nil {
		f.stopStart()
	}
	f.stopAckOnce.Do(func() { close(f.stopAcks) })
}

func (f *captureFeed) detach(ended bool) {
	f.detachOne.Do(func() { f.run.detach(f.peer, ended) })
}

func (f *captureFeed) onPeerDone() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.stopTimers()
	f.helpers.Wait()
	f.detach(f.ended.Load())
	f.closeAWOnce.Do(func() { _ = f.aw.Close() })
}
