package meetingbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/modules/lark/feishubot"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// ---- fake Feishu VC HTTP server ----

type fakeFeishuServer struct {
	t   *testing.T
	srv *httptest.Server

	mu                 sync.Mutex
	botOpenID          string
	joinMeetingID      string
	joinCalls          []map[string]any
	joinErrCode        int
	joinErrMsg         string
	leaveCalls         []string
	leaveCode          int
	meetingStatus      int
	meetingTopic       string
	participants       []map[string]any
	eventPages         []map[string]any // served sequentially; last page repeats or returns empty once drained
	eventCursor        int
	eventErrCode       int
	eventErrMsg        string
	eventsTokens       []string
	eventsHits         atomic.Int32
	meetingHits        atomic.Int32
	realtimeEndpoint   string
	realtimeEndpointFn func(call int) string
	endpointHits       atomic.Int32
}

func newFakeFeishuServer(t *testing.T) *fakeFeishuServer {
	t.Helper()
	f := &fakeFeishuServer{
		t:             t,
		botOpenID:     "ou_bot_self",
		joinMeetingID: "7000999888777",
		meetingStatus: int(larkmeetingwire.MeetingStatusInProgress),
		meetingTopic:  "Weekly Sync",
		participants: []map[string]any{
			{"id": map[string]any{"open_id": "ou_owner"}, "user_name": "Alex"},
			{"id": map[string]any{"open_id": "ou_bot_self"}, "user_name": "Persona Bot"},
		},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeFeishuServer) client() *feishubot.Client {
	return feishubot.New("cli_test", "secret", f.srv.URL)
}

func (f *fakeFeishuServer) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
	case r.URL.Path == "/open-apis/bot/v3/info":
		f.mu.Lock()
		oid := f.botOpenID
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"open_id": oid, "app_name": "Persona"}})
	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/vc/v1/bots/join":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.joinCalls = append(f.joinCalls, body)
		code, msg, mid := f.joinErrCode, f.joinErrMsg, f.joinMeetingID
		f.mu.Unlock()
		if code != 0 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": msg})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting_id": mid}})
	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/vc/v1/bots/leave":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mid, _ := body["meeting_id"].(string)
		f.mu.Lock()
		f.leaveCalls = append(f.leaveCalls, mid)
		code := f.leaveCode
		f.mu.Unlock()
		if code != 0 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": "benign leave"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
	case r.Method == http.MethodGet && r.URL.Path == "/open-apis/vc/v1/bots/events":
		f.eventsHits.Add(1)
		tok := r.URL.Query().Get("page_token")
		f.mu.Lock()
		f.eventsTokens = append(f.eventsTokens, tok)
		errCode, errMsg := f.eventErrCode, f.eventErrMsg
		var resp map[string]any
		if errCode == 0 && f.eventCursor < len(f.eventPages) {
			resp = f.eventPages[f.eventCursor]
			f.eventCursor++
		}
		f.mu.Unlock()
		if errCode != 0 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": errCode, "msg": errMsg})
			return
		}
		if resp == nil {
			resp = map[string]any{"code": 0, "data": map[string]any{"events": []any{}, "has_more": false}}
		}
		_ = json.NewEncoder(w).Encode(resp)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/"):
		f.meetingHits.Add(1)
		mid := strings.TrimPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/")
		f.mu.Lock()
		status := f.meetingStatus
		topic := f.meetingTopic
		parts := slices.Clone(f.participants)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"meeting": map[string]any{
					"id":           mid,
					"topic":        topic,
					"status":       status,
					"participants": parts,
				},
			},
		})
	case r.Method == http.MethodGet && r.URL.Path == "/open-apis/vc/v1/realtime/endpoint":
		call := int(f.endpointHits.Add(1))
		f.mu.Lock()
		epURL := f.realtimeEndpoint
		epFn := f.realtimeEndpointFn
		f.mu.Unlock()
		if epFn != nil {
			epURL = epFn(call)
		}
		if epURL == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 9999, "msg": "endpoint unavailable"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"websocket_url": epURL},
		})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeFeishuServer) setMeetingStatus(status int) {
	f.mu.Lock()
	f.meetingStatus = status
	f.mu.Unlock()
}

func (f *fakeFeishuServer) setEventError(code int, msg string) {
	f.mu.Lock()
	f.eventErrCode = code
	f.eventErrMsg = msg
	f.mu.Unlock()
}

func (f *fakeFeishuServer) joinCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.joinCalls)
}

func (f *fakeFeishuServer) leaveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.leaveCalls)
}

// ---- fake in-memory recordingwire.Capture + CaptureFeed ----

type fakeCaptureFeed struct {
	mu      sync.Mutex
	cb      recordingwire.CaptureCallbacks
	started bool
	ended   bool
	closed  bool
	endAt   float64
	audio   [][]byte
	seeks   []float64
	done    chan struct{}
}

func newFakeCaptureFeed(cb recordingwire.CaptureCallbacks) *fakeCaptureFeed {
	return &fakeCaptureFeed{cb: cb, done: make(chan struct{})}
}

func (f *fakeCaptureFeed) Start(*recordingwire.Timeline) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = true
	return nil
}
func (f *fakeCaptureFeed) Audio(pcm []byte) error {
	f.mu.Lock()
	f.audio = append(f.audio, slices.Clone(pcm))
	f.mu.Unlock()
	return nil
}
func (f *fakeCaptureFeed) Seek(pos float64) error {
	f.mu.Lock()
	f.seeks = append(f.seeks, pos)
	f.mu.Unlock()
	return nil
}
func (f *fakeCaptureFeed) Role(float64, string) error           { return nil }
func (f *fakeCaptureFeed) Speaking(bool, float64, string) error { return nil }
func (f *fakeCaptureFeed) End(at float64) error {
	f.mu.Lock()
	already := f.closed
	f.ended, f.closed, f.endAt = true, true, at
	f.mu.Unlock()
	if !already {
		close(f.done)
	}
	return nil
}
func (f *fakeCaptureFeed) Close() error {
	f.mu.Lock()
	already := f.closed
	f.closed = true
	f.mu.Unlock()
	if !already {
		close(f.done)
	}
	return nil
}
func (f *fakeCaptureFeed) Done() <-chan struct{} { return f.done }

func (f *fakeCaptureFeed) triggerStop() {
	if f.cb.OnStop != nil {
		f.cb.OnStop()
	}
}

type fakeCapturePort struct {
	mu             sync.Mutex
	hubReady       bool
	puts           []recordingwire.RecordingUpload
	putIDs         []string
	revs           map[string]int64
	stopped        map[string]bool
	completed      map[string]bool
	pageTokens     []string
	actives        map[string]recordingwire.ActiveCapture
	feeds          map[string]*fakeCaptureFeed
	lastFeedOpened chan *fakeCaptureFeed
	artifacts      map[string][]recordingwire.Artifact
	artifactUpsert []recordingwire.ArtifactUpsert
}

func newFakeCapturePort(hubReady bool) *fakeCapturePort {
	return &fakeCapturePort{
		hubReady:       hubReady,
		revs:           map[string]int64{},
		stopped:        map[string]bool{},
		completed:      map[string]bool{},
		actives:        map[string]recordingwire.ActiveCapture{},
		feeds:          map[string]*fakeCaptureFeed{},
		lastFeedOpened: make(chan *fakeCaptureFeed, 8),
		artifacts:      map[string][]recordingwire.Artifact{},
	}
}

func (c *fakeCapturePort) Put(_ context.Context, id string, u recordingwire.RecordingUpload) (recordingwire.RecordingPut, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur := c.revs[id]; cur > u.Revision {
		return recordingwire.RecordingPut{
			Status:        recordingwire.RecordingStale,
			Revision:      cur,
			Transcription: c.effectiveModeLocked(u.Transcription),
			Stopped:       c.stopped[id],
		}, nil
	}
	mode := c.effectiveModeLocked(u.Transcription)
	if ac, ok := c.actives[id]; ok && ac.Transcription != "" {
		mode = ac.Transcription
	}
	c.revs[id] = u.Revision
	c.puts = append(c.puts, u)
	c.putIDs = append(c.putIDs, id)
	if u.Complete {
		c.completed[id] = true
		delete(c.actives, id)
	} else if !c.stopped[id] && u.Capture != nil {
		att := u.Attendance
		if u.Room != nil && u.Room.Attendance != "" {
			att = u.Room.Attendance
		}
		var cal *recordingwire.RecordingCalendar
		if u.Calendar != nil {
			cp := *u.Calendar
			cp.Attendees = slices.Clone(u.Calendar.Attendees)
			cal = &cp
		}
		c.actives[id] = recordingwire.ActiveCapture{
			ID:            recordingwire.ID(id),
			Revision:      u.Revision,
			StartedAt:     u.StartedAt,
			Duration:      u.Duration,
			Title:         u.Title,
			Language:      u.Language,
			Device:        u.Device,
			Calendar:      cal,
			Attendance:    att,
			Transcription: mode,
			Capture:       *u.Capture,
			Segments:      slices.Clone(u.Segments),
		}
	}
	return recordingwire.RecordingPut{
		Status:        recordingwire.RecordingStored,
		Revision:      u.Revision,
		Transcription: mode,
		Stopped:       c.stopped[id],
	}, nil
}

func (c *fakeCapturePort) effectiveModeLocked(asked string) string {
	if asked == recordingwire.TranscriptionHub && c.hubReady {
		return recordingwire.TranscriptionHub
	}
	return recordingwire.TranscriptionDevice
}

func (c *fakeCapturePort) OpenFeed(_ context.Context, id string, cb recordingwire.CaptureCallbacks) (recordingwire.CaptureFeed, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped[id] {
		return nil, recordingwire.ErrRecordingStopped
	}
	if !c.hubReady {
		return nil, recordingwire.ErrNotHub
	}
	f := newFakeCaptureFeed(cb)
	c.feeds[id] = f
	select {
	case c.lastFeedOpened <- f:
	default:
	}
	return f, nil
}

func (c *fakeCapturePort) Stop(_ context.Context, id string) (recordingwire.CaptureStopState, error) {
	c.mu.Lock()
	f := c.feeds[id]
	if f != nil && f.started && !f.ended && !f.closed {
		c.mu.Unlock()
		go f.triggerStop()
		return recordingwire.CaptureStopStopping, nil
	}
	c.stopped[id] = true
	delete(c.actives, id)
	c.mu.Unlock()
	return recordingwire.CaptureStopEnded, nil
}

func (c *fakeCapturePort) UpdateCapturePageToken(_ context.Context, id, pageToken string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pageTokens = append(c.pageTokens, pageToken)
	if ac, ok := c.actives[id]; ok {
		ac.Capture.PageToken = pageToken
		c.actives[id] = ac
	}
	return nil
}

func (c *fakeCapturePort) ActiveCaptures(_ context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]recordingwire.ActiveCapture, 0, len(c.actives))
	for _, ac := range c.actives {
		if kind == "" || ac.Capture.Kind == kind {
			out = append(out, ac)
		}
	}
	return out, nil
}

func (c *fakeCapturePort) UpsertArtifact(_ context.Context, id string, in recordingwire.ArtifactUpsert) (recordingwire.Artifact, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.artifactUpsert = append(c.artifactUpsert, in)
	list := c.artifacts[id]
	for i := range list {
		if list[i].ID == in.ID || (in.ShareID != "" && list[i].ShareID == in.ShareID) || (in.URL != "" && list[i].URL != "" && canonicalURL(list[i].URL) == canonicalURL(in.URL)) {
			if list[i].Title == "" && in.Title != "" {
				list[i].Title = in.Title
			}
			if list[i].URL == "" && in.URL != "" {
				list[i].URL = in.URL
			}
			if list[i].Sharer == "" && in.Sharer != "" {
				list[i].Sharer = in.Sharer
			}
			if in.Content != "" {
				list[i].Content = in.Content
				list[i].UnreadableReason = ""
			} else if list[i].Content == "" && !list[i].HasImage && in.UnreadableReason != "" && list[i].UnreadableReason == "" {
				list[i].UnreadableReason = in.UnreadableReason
			}
			if !in.EndedAt.IsZero() {
				list[i].EndedAt = in.EndedAt
			}
			if len(in.ImageData) > 0 && !list[i].HasImage {
				list[i].HasImage = true
				list[i].Mime = in.Mime
				list[i].Width = in.Width
				list[i].Height = in.Height
				list[i].UnreadableReason = ""
			}
			c.artifacts[id] = list
			return list[i], true, nil
		}
	}
	art := recordingwire.Artifact{
		N:                len(list) + 1,
		ID:               in.ID,
		Kind:             in.Kind,
		Source:           in.Source,
		At:               in.At,
		SharedAt:         in.SharedAt,
		EndedAt:          in.EndedAt,
		Sharer:           in.Sharer,
		ShareID:          in.ShareID,
		Title:            in.Title,
		URL:              in.URL,
		Content:          in.Content,
		Caption:          in.Caption,
		Note:             in.Note,
		UnreadableReason: in.UnreadableReason,
		HasImage:         len(in.ImageData) > 0,
		Mime:             in.Mime,
		Width:            in.Width,
		Height:           in.Height,
		AddedAt:          time.Now().UTC(),
	}
	c.artifacts[id] = append(list, art)
	return art, true, nil
}

func (c *fakeCapturePort) Artifacts(_ context.Context, id string) ([]recordingwire.Artifact, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.artifacts[id]), nil
}

func (c *fakeCapturePort) putCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.puts)
}

func (c *fakeCapturePort) allPuts() []recordingwire.RecordingUpload {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.puts)
}

func (c *fakeCapturePort) lastPut() (recordingwire.RecordingUpload, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.puts) == 0 {
		return recordingwire.RecordingUpload{}, false
	}
	return c.puts[len(c.puts)-1], true
}

// ---- fake Host ----

type fakeHost struct {
	t              *testing.T
	runCtx         context.Context
	client         meetingClient
	ownerOpenID    string
	ownerChatID    string
	botOpenID      string
	enabled        bool
	member         bool
	cap            recordingwire.Capture
	prefTr         string
	prefAtt        string
	noMeetingAudio bool
	dialAudio      func(ctx context.Context, kind string) (meetingAudioConn, error)
	logMu          sync.Mutex
	logs           []string
}

func (h *fakeHost) BotClient() (meetingClient, string, string, string, bool) {
	if h.client == nil {
		return nil, "", "", "", false
	}
	return h.client, h.ownerOpenID, h.ownerChatID, h.botOpenID, true
}
func (h *fakeHost) MeetingsEnabled() bool          { return h.enabled }
func (h *fakeHost) Capture() recordingwire.Capture { return h.cap }
func (h *fakeHost) HasMeetingAudio(kind string) bool {
	return !h.noMeetingAudio && kind == string(recordingwire.CaptureKindLark)
}
func (h *fakeHost) DialMeetingAudio(ctx context.Context, kind string) (meetingAudioConn, error) {
	if h.dialAudio != nil {
		return h.dialAudio(ctx, kind)
	}
	if !h.HasMeetingAudio(kind) {
		return nil, errors.New("no meeting audio provider")
	}
	return newIdleMeetingAudioConn(), nil
}
func (h *fakeHost) MeetingPreferences(context.Context) (string, string) { return h.prefTr, h.prefAtt }
func (h *fakeHost) RunContext() context.Context                         { return h.runCtx }
func (h *fakeHost) Logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	h.logMu.Lock()
	h.logs = append(h.logs, msg)
	h.logMu.Unlock()
	h.t.Log(msg)
}
func (h *fakeHost) UserLang() i18n.Lang                           { return i18n.En }
func (h *fakeHost) Audit(context.Context, string, map[string]any) {}
func (h *fakeHost) IsMember() bool                                { return h.member }

type idleMeetingAudioConn struct {
	closed chan struct{}
	once   sync.Once
}

func newIdleMeetingAudioConn() *idleMeetingAudioConn {
	return &idleMeetingAudioConn{closed: make(chan struct{})}
}

func (c *idleMeetingAudioConn) Read(ctx context.Context) (bool, []byte, error) {
	select {
	case <-c.closed:
		return false, nil, errors.New("closed")
	case <-ctx.Done():
		return false, nil, ctx.Err()
	}
}

func (c *idleMeetingAudioConn) WriteText(_ context.Context, data []byte) error {
	var f extwire.MeetingAudioFrame
	if json.Unmarshal(data, &f) == nil && f.Type == extwire.MAFStop {
		_ = c.Close()
	}
	return nil
}

func (c *idleMeetingAudioConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func waitUntil(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		<-tick.C
	}
}

// ---- tests ----

func TestSessionJoinPollDedupeFilterUploadAndEndByEvent(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	joinedAt := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	// Two paginated responses mixing live top-level shape and documented activity_event_type shape,
	// duplicate sentence_id, bot self-echo, chat, magic share, and participant join.
	feishu.eventPages = []map[string]any{
		{
			"code": 0,
			"data": map[string]any{
				"page_token": "tok_page_1",
				"has_more":   true,
				"events": []any{
					map[string]any{
						"event_type": "transcript_received",
						"payload": map[string]any{
							"transcript_received_items": []any{
								map[string]any{
									"speaker":       map[string]any{"user_name": "Alex", "id": "ou_owner"},
									"text":          "Welcome everyone to the review.",
									"sentence_id":   "s1",
									"start_time_ms": fmt.Sprintf("%d", joinedAt.Add(2*time.Second).UnixMilli()),
									"end_time_ms":   fmt.Sprintf("%d", joinedAt.Add(5*time.Second).UnixMilli()),
								},
								// Duplicate sentence_id must be dropped.
								map[string]any{
									"speaker":       map[string]any{"user_name": "Alex", "id": "ou_owner"},
									"text":          "Welcome everyone to the review.",
									"sentence_id":   "s1",
									"start_time_ms": fmt.Sprintf("%d", joinedAt.Add(2*time.Second).UnixMilli()),
								},
								// Bot's own spoken line must be dropped.
								map[string]any{
									"speaker":       map[string]any{"user_name": "Persona Bot", "id": "ou_bot_self"},
									"text":          "I am the bot echoing myself.",
									"sentence_id":   "s_bot",
									"start_time_ms": fmt.Sprintf("%d", joinedAt.Add(6*time.Second).UnixMilli()),
								},
							},
						},
					},
					map[string]any{
						"event_type": "chat_received",
						"payload": map[string]any{
							"chat_received_items": []any{
								map[string]any{"sender": map[string]any{"user_name": "Bo", "id": "ou_bo"}, "text": "Link in chat", "msg_id": "m1"},
							},
						},
					},
				},
			},
		},
		{
			"code": 0,
			"data": map[string]any{
				"page_token": "tok_page_2",
				"has_more":   false,
				"events": []any{
					// Documented payload.activity_event_type shape with relative ms timestamp.
					map[string]any{
						"payload": map[string]any{
							"activity_event_type": "transcript_received",
							"transcript_received_items": []any{
								map[string]any{
									"speaker":       map[string]any{"user_name": "Cara", "id": "ou_cara"},
									"text":          "We ship piece three behind the switch.",
									"sentence_id":   "s2",
									"start_time_ms": "9000",
									"end_time_ms":   "12000",
								},
							},
						},
					},
					map[string]any{
						"payload": map[string]any{
							"activity_event_type": "magic_share_started",
							"magic_share_started_items": []any{
								map[string]any{
									"share_id":  "sh1",
									"operator":  map[string]any{"user_name": "Cara", "id": "ou_cara"},
									"share_doc": map[string]any{"url": "https://example.com/docx/spec", "title": "Spec"},
								},
							},
						},
					},
					map[string]any{
						"event_type": "participant_joined",
						"payload": map[string]any{
							"participant_joined_items": []any{
								map[string]any{"participant": map[string]any{"user_name": "Dana", "id": "ou_dana"}},
							},
						},
					},
				},
			},
		},
	}

	capPort := newFakeCapturePort(true)
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	host := &fakeHost{
		t:           t,
		runCtx:      runCtx,
		client:      feishu.client(),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_p2p",
		botOpenID:   "", // force BotInfo resolution
		enabled:     true,
		cap:         capPort,
	}
	svc := NewService(host)
	svc.SetIntervals(25*time.Millisecond, 60*time.Millisecond)
	svc.SetClock(func() time.Time { return joinedAt.Add(15 * time.Second) })
	svc.Start(runCtx)

	inv := larkmeetingwire.Invite{
		EventID:       "evt_1",
		MeetingNo:     "123456789",
		CallID:        "call_echo_42",
		Topic:         "Design Sync",
		InviterOpenID: "ou_owner",
		InviterName:   "Alex",
	}
	svc.OnInvite(runCtx, inv)

	// Duplicate concurrent invite for the same meeting_no must not double-join.
	svc.OnInvite(runCtx, inv)

	// Wait until periodic upload captures both captions.
	waitUntil(t, "periodic caption upload", func() bool {
		u, ok := capPort.lastPut()
		return ok && len(u.Segments) == 2
	})

	// Inspect initial upload contract.
	capPort.mu.Lock()
	firstUpload := capPort.puts[0]
	firstID := capPort.putIDs[0]
	tokens := slices.Clone(capPort.pageTokens)
	capPort.mu.Unlock()

	wantRecID := RecordingID("7000999888777")
	if firstID != wantRecID {
		t.Fatalf("recording ID = %q, want %q", firstID, wantRecID)
	}
	if firstUpload.Kind != recordingwire.RecordingMeeting || firstUpload.Device != recordingwire.DeviceLark {
		t.Fatalf("first upload kind/device = %q/%q, want meeting/lark", firstUpload.Kind, firstUpload.Device)
	}
	if firstUpload.Transcription != recordingwire.TranscriptionHub {
		t.Fatalf("first upload transcription = %q, want hub", firstUpload.Transcription)
	}
	if firstUpload.Room == nil || firstUpload.Room.Attendance != recordingwire.AttendanceListener {
		t.Fatalf("first upload room = %+v, want listener", firstUpload.Room)
	}
	if len(firstUpload.Segments) != 0 {
		t.Fatalf("first upload segments len = %d, want 0", len(firstUpload.Segments))
	}
	if firstUpload.Calendar == nil || firstUpload.Calendar.Title != "Design Sync" {
		t.Fatalf("first upload calendar = %+v, want title Design Sync", firstUpload.Calendar)
	}
	if firstUpload.Capture == nil || firstUpload.Capture.Kind != recordingwire.CaptureKindLark ||
		firstUpload.Capture.MeetingID != "7000999888777" || firstUpload.Capture.MeetingNo != "123456789" ||
		firstUpload.Capture.BotOpenID != "ou_bot_self" {
		t.Fatalf("first upload capture = %+v", firstUpload.Capture)
	}
	if !slices.Contains(tokens, "tok_page_2") {
		t.Fatalf("persisted page tokens = %v, want tok_page_2", tokens)
	}

	// Verify join echoed call_id and happened only once.
	if feishu.joinCount() != 1 {
		t.Fatalf("BotJoin calls = %d, want 1", feishu.joinCount())
	}
	if feishu.joinCalls[0]["call_id"] != "call_echo_42" {
		t.Fatalf("BotJoin call_id = %#v, want call_echo_42", feishu.joinCalls[0]["call_id"])
	}

	// Verify chat & share were recorded in session state (not leaked into caption segments).
	sess := svc.findSession("7000999888777", "")
	if sess == nil {
		t.Fatal("expected active session")
	}
	sess.mu.Lock()
	chatCount, shareCount := len(sess.chats), len(sess.shares)
	sess.mu.Unlock()
	if chatCount != 1 || shareCount != 1 {
		t.Fatalf("recorded chats=%d shares=%d, want 1 and 1", chatCount, shareCount)
	}

	// Deliver vc.bot.meeting_ended_v1 to end the session.
	svc.OnEnded(runCtx, larkmeetingwire.Ended{MeetingID: "7000999888777", MeetingNo: "123456789"})
	if err := svc.Wait(runCtx); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	finalUpload, ok := capPort.lastPut()
	if !ok || !finalUpload.Complete {
		t.Fatalf("final upload complete = %v, want true", finalUpload.Complete)
	}
	if len(finalUpload.Segments) != 2 {
		t.Fatalf("final segments = %+v, want 2 (self-echo + dup dropped)", finalUpload.Segments)
	}
	if finalUpload.Segments[0].Text != "Welcome everyone to the review." ||
		finalUpload.Segments[1].Text != "We ship piece three behind the switch." {
		t.Fatalf("unexpected final segments: %+v", finalUpload.Segments)
	}
	// Attendees updated with Alex, Bo, Cara, Dana — and NOT Persona Bot.
	for _, want := range []string{"Alex", "Bo", "Cara", "Dana"} {
		if !slices.Contains(finalUpload.Calendar.Attendees, want) {
			t.Fatalf("attendees = %v, missing %q", finalUpload.Calendar.Attendees, want)
		}
	}
	if slices.Contains(finalUpload.Calendar.Attendees, "Persona Bot") {
		t.Fatalf("bot name leaked into attendees: %v", finalUpload.Calendar.Attendees)
	}
	if feishu.leaveCount() != 1 {
		t.Fatalf("BotLeave calls = %d, want 1", feishu.leaveCount())
	}
	feed := capPort.feeds[wantRecID]
	if feed == nil || !feed.ended {
		t.Fatalf("expected CaptureFeed.End to be called on wrap-up")
	}
}

func TestSessionEndDetectionMeetingGetStatus3AndEvents20001(t *testing.T) {
	t.Run("MeetingGet status 3 on empty poll", func(t *testing.T) {
		feishu := newFakeFeishuServer(t)
		feishu.leaveCode = 131006 // benign already-ended leave code
		capPort := newFakeCapturePort(true)
		runCtx, cancel := context.WithCancel(t.Context())
		defer cancel()

		svc := NewService(&fakeHost{
			t: t, runCtx: runCtx, client: feishu.client(),
			ownerOpenID: "ou_owner", botOpenID: "ou_bot_self", enabled: true, cap: capPort,
		})
		svc.SetIntervals(20*time.Millisecond, time.Hour)
		svc.Start(runCtx)

		svc.OnInvite(runCtx, larkmeetingwire.Invite{MeetingNo: "111222333", CallID: "c1", InviterOpenID: "ou_owner"})
		waitUntil(t, "initial poll", func() bool { return feishu.eventsHits.Load() >= 1 })
		feishu.setMeetingStatus(int(larkmeetingwire.MeetingStatusEnded))

		if err := svc.Wait(runCtx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		finalUpload, _ := capPort.lastPut()
		if !finalUpload.Complete {
			t.Fatal("expected complete:true upload after MeetingGet status 3")
		}
		if feishu.leaveCount() != 1 {
			t.Fatalf("leaveCount = %d, want 1", feishu.leaveCount())
		}
	})

	t.Run("BotEvents code 20001 meeting has ended", func(t *testing.T) {
		feishu := newFakeFeishuServer(t)
		feishu.leaveCode = 121104 // benign bot-not-in-meeting leave code
		capPort := newFakeCapturePort(true)
		runCtx, cancel := context.WithCancel(t.Context())
		defer cancel()

		svc := NewService(&fakeHost{
			t: t, runCtx: runCtx, client: feishu.client(),
			ownerOpenID: "ou_owner", botOpenID: "ou_bot_self", enabled: true, cap: capPort,
		})
		svc.SetIntervals(20*time.Millisecond, time.Hour)
		svc.Start(runCtx)

		svc.OnInvite(runCtx, larkmeetingwire.Invite{MeetingNo: "444555666", CallID: "c2", InviterOpenID: "ou_owner"})
		waitUntil(t, "initial poll", func() bool { return feishu.eventsHits.Load() >= 1 })
		feishu.setEventError(20001, "meeting has ended")

		if err := svc.Wait(runCtx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		finalUpload, _ := capPort.lastPut()
		if !finalUpload.Complete {
			t.Fatal("expected complete:true upload after code 20001")
		}
		if feishu.leaveCount() != 1 {
			t.Fatalf("leaveCount = %d, want 1", feishu.leaveCount())
		}
	})
}

func TestSessionOwnerStopAndHubUnavailableFallback(t *testing.T) {
	t.Run("owner stop via hub stop frame", func(t *testing.T) {
		feishu := newFakeFeishuServer(t)
		capPort := newFakeCapturePort(true)
		runCtx, cancel := context.WithCancel(t.Context())
		defer cancel()

		svc := NewService(&fakeHost{
			t: t, runCtx: runCtx, client: feishu.client(),
			ownerOpenID: "ou_owner", botOpenID: "ou_bot_self", enabled: true, cap: capPort,
		})
		svc.SetIntervals(20*time.Millisecond, time.Hour)
		svc.Start(runCtx)

		svc.OnInvite(runCtx, larkmeetingwire.Invite{MeetingNo: "777888999", CallID: "c3", InviterOpenID: "ou_owner"})
		var feed *fakeCaptureFeed
		select {
		case feed = <-capPort.lastFeedOpened:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for CaptureFeed")
		}

		state, err := capPort.Stop(runCtx, RecordingID(feishu.joinMeetingID))
		if err != nil || state != recordingwire.CaptureStopStopping {
			t.Fatalf("Stop = (%q, %v), want (stopping, nil)", state, err)
		}
		if err := svc.Wait(runCtx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if !feed.ended {
			t.Fatal("expected feed.End on owner stop")
		}
		finalUpload, _ := capPort.lastPut()
		if !finalUpload.Complete {
			t.Fatal("expected complete:true upload on owner stop")
		}
		if feishu.leaveCount() != 1 {
			t.Fatalf("leaveCount = %d, want 1", feishu.leaveCount())
		}
	})

	t.Run("hub unavailable falls back to device captions and respects owner stop", func(t *testing.T) {
		feishu := newFakeFeishuServer(t)
		feishu.eventPages = []map[string]any{
			{
				"code": 0,
				"data": map[string]any{
					"page_token": "tok_dev_1",
					"events": []any{
						map[string]any{
							"event_type": "transcript_received",
							"payload": map[string]any{
								"transcript_received_items": []any{
									map[string]any{"speaker": map[string]any{"user_name": "Alex", "id": "ou_owner"}, "text": "Fallback caption.", "sentence_id": "s_dev_1", "start_time_ms": "1000"},
								},
							},
						},
					},
				},
			},
		}
		capPort := newFakeCapturePort(false) // hub transcription NOT ready
		runCtx, cancel := context.WithCancel(t.Context())
		defer cancel()

		svc := NewService(&fakeHost{
			t: t, runCtx: runCtx, client: feishu.client(),
			ownerOpenID: "ou_owner", botOpenID: "ou_bot_self", enabled: true, cap: capPort,
		})
		svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
		svc.Start(runCtx)

		svc.OnInvite(runCtx, larkmeetingwire.Invite{MeetingNo: "101202303", CallID: "c4", InviterOpenID: "ou_owner"})
		waitUntil(t, "fallback caption upload", func() bool {
			u, ok := capPort.lastPut()
			return ok && len(u.Segments) == 1
		})
		if len(capPort.feeds) != 0 {
			t.Fatalf("expected no CaptureFeed in device fallback mode, got %d", len(capPort.feeds))
		}
		if _, err := capPort.Stop(runCtx, RecordingID(feishu.joinMeetingID)); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := svc.Wait(runCtx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		finalUpload, _ := capPort.lastPut()
		if !finalUpload.Complete || len(finalUpload.Segments) != 1 || finalUpload.Segments[0].Text != "Fallback caption." {
			t.Fatalf("unexpected fallback final upload: %+v", finalUpload)
		}
		if feishu.leaveCount() != 1 {
			t.Fatalf("leaveCount = %d, want 1", feishu.leaveCount())
		}
	})
}

func TestSessionRestartRecoveryLiveAndEnded(t *testing.T) {
	t.Run("resumes live meeting from saved page_token", func(t *testing.T) {
		feishu := newFakeFeishuServer(t)
		feishu.joinMeetingID = "7000555666777"
		feishu.eventPages = []map[string]any{
			{
				"code": 0,
				"data": map[string]any{
					"page_token": "tok_after_gap",
					"events": []any{
						map[string]any{
							"event_type": "transcript_received",
							"payload": map[string]any{
								"transcript_received_items": []any{
									map[string]any{"speaker": map[string]any{"user_name": "Bo", "id": "ou_bo"}, "text": "Missed during restart.", "sentence_id": "s_gap", "start_time_ms": "15000"},
								},
							},
						},
					},
				},
			},
		}

		capPort := newFakeCapturePort(true)
		recID := RecordingID("7000555666777")
		started := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
		capPort.revs[recID] = 3
		capPort.actives[recID] = recordingwire.ActiveCapture{
			ID:            recordingwire.ID(recID),
			Revision:      3,
			StartedAt:     started,
			Duration:      10,
			Title:         "Recovery Sync",
			Device:        recordingwire.DeviceLark,
			Calendar:      &recordingwire.RecordingCalendar{Title: "Recovery Sync", Attendees: []string{"Alex"}},
			Attendance:    recordingwire.AttendanceListener,
			Transcription: recordingwire.TranscriptionHub,
			Capture: recordingwire.MeetingCapture{
				Kind:      recordingwire.CaptureKindLark,
				MeetingID: "7000555666777",
				MeetingNo: "555666777",
				BotOpenID: "ou_bot_self",
				PageToken: "tok_before_restart",
				JoinedAt:  started,
			},
			Segments: []kbwire.RecordingSegment{{Start: 1, End: 4, Text: "Before restart."}},
		}

		runCtx, cancel := context.WithCancel(t.Context())
		defer cancel()

		svc := NewService(&fakeHost{
			t: t, runCtx: runCtx, client: feishu.client(),
			ownerOpenID: "ou_owner", botOpenID: "ou_bot_self", enabled: true, cap: capPort,
		})
		svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
		svc.Start(runCtx)

		waitUntil(t, "resumed poll with saved page_token", func() bool {
			u, ok := capPort.lastPut()
			return ok && len(u.Segments) == 2
		})

		// First BotEvents call must use the persisted page_token from before restart.
		feishu.mu.Lock()
		firstToken := ""
		if len(feishu.eventsTokens) > 0 {
			firstToken = feishu.eventsTokens[0]
		}
		feishu.mu.Unlock()
		if firstToken != "tok_before_restart" {
			t.Fatalf("first recovery BotEvents page_token = %q, want tok_before_restart", firstToken)
		}

		feishu.setEventError(20001, "meeting has ended")
		if err := svc.Wait(runCtx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		finalUpload, _ := capPort.lastPut()
		if !finalUpload.Complete || finalUpload.Revision <= 3 {
			t.Fatalf("unexpected recovery final upload: rev=%d complete=%v", finalUpload.Revision, finalUpload.Complete)
		}
		if len(finalUpload.Segments) != 2 || finalUpload.Segments[0].Text != "Before restart." || finalUpload.Segments[1].Text != "Missed during restart." {
			t.Fatalf("unexpected recovered segments: %+v", finalUpload.Segments)
		}
	})

	t.Run("finalizes already-ended meeting on restart without rejoining", func(t *testing.T) {
		feishu := newFakeFeishuServer(t)
		feishu.meetingStatus = int(larkmeetingwire.MeetingStatusEnded)

		capPort := newFakeCapturePort(true)
		recID := RecordingID("7000111000222")
		started := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
		capPort.revs[recID] = 2
		capPort.actives[recID] = recordingwire.ActiveCapture{
			ID:            recordingwire.ID(recID),
			Revision:      2,
			StartedAt:     started,
			Duration:      30,
			Title:         "Ended Offline",
			Device:        recordingwire.DeviceLark,
			Attendance:    recordingwire.AttendanceListener,
			Transcription: recordingwire.TranscriptionDevice,
			Capture: recordingwire.MeetingCapture{
				Kind:      recordingwire.CaptureKindLark,
				MeetingID: "7000111000222",
				MeetingNo: "111000222",
				BotOpenID: "ou_bot_self",
				PageToken: "tok_old",
				JoinedAt:  started,
			},
			Segments: []kbwire.RecordingSegment{{Start: 2, End: 6, Text: "Last line before crash."}},
		}

		runCtx, cancel := context.WithCancel(t.Context())
		defer cancel()

		svc := NewService(&fakeHost{
			t: t, runCtx: runCtx, client: feishu.client(),
			ownerOpenID: "ou_owner", botOpenID: "ou_bot_self", enabled: true, cap: capPort,
		})
		svc.Start(runCtx)

		if feishu.joinCount() != 0 {
			t.Fatalf("expected 0 BotJoin calls for ended meeting, got %d", feishu.joinCount())
		}
		finalUpload, ok := capPort.lastPut()
		if !ok || !finalUpload.Complete || finalUpload.Revision != 3 {
			t.Fatalf("expected finalized complete upload at rev 3, got ok=%v rev=%d complete=%v", ok, finalUpload.Revision, finalUpload.Complete)
		}
		if len(finalUpload.Segments) != 1 || finalUpload.Segments[0].Text != "Last line before crash." {
			t.Fatalf("unexpected finalized segments: %+v", finalUpload.Segments)
		}
		if feishu.leaveCount() != 1 {
			t.Fatalf("expected best-effort BotLeave, got %d", feishu.leaveCount())
		}
	})
}

func TestSessionSwitchOffAndNonOwnerIgnoredAndShutdownDetaches(t *testing.T) {
	t.Run("switch off ignores invites and recovery", func(t *testing.T) {
		feishu := newFakeFeishuServer(t)
		capPort := newFakeCapturePort(true)
		recID := RecordingID("7000123")
		capPort.actives[recID] = recordingwire.ActiveCapture{
			ID:      recordingwire.ID(recID),
			Capture: recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: "7000123", MeetingNo: "123"},
		}
		svc := NewService(&fakeHost{
			t: t, runCtx: t.Context(), client: feishu.client(),
			ownerOpenID: "ou_owner", enabled: false, cap: capPort,
		})
		svc.Start(t.Context())
		svc.OnInvite(t.Context(), larkmeetingwire.Invite{MeetingNo: "123456", InviterOpenID: "ou_owner"})
		if feishu.joinCount() != 0 || capPort.putCount() != 0 {
			t.Fatalf("expected no activity when switch is off, joins=%d puts=%d", feishu.joinCount(), capPort.putCount())
		}
	})

	t.Run("non-owner invite ignored", func(t *testing.T) {
		feishu := newFakeFeishuServer(t)
		capPort := newFakeCapturePort(true)
		svc := NewService(&fakeHost{
			t: t, runCtx: t.Context(), client: feishu.client(),
			ownerOpenID: "ou_owner", enabled: true, cap: capPort,
		})
		svc.Start(t.Context())
		svc.OnInvite(t.Context(), larkmeetingwire.Invite{MeetingNo: "123456", InviterOpenID: "ou_stranger"})
		if feishu.joinCount() != 0 || capPort.putCount() != 0 {
			t.Fatalf("expected non-owner invite ignored, joins=%d puts=%d", feishu.joinCount(), capPort.putCount())
		}
	})

	t.Run("shutdown detaches without marking complete or leaving", func(t *testing.T) {
		feishu := newFakeFeishuServer(t)
		capPort := newFakeCapturePort(true)
		runCtx, cancel := context.WithCancel(t.Context())
		svc := NewService(&fakeHost{
			t: t, runCtx: runCtx, client: feishu.client(),
			ownerOpenID: "ou_owner", botOpenID: "ou_bot_self", enabled: true, cap: capPort,
		})
		svc.SetIntervals(20*time.Millisecond, time.Hour)
		svc.Start(runCtx)

		svc.OnInvite(runCtx, larkmeetingwire.Invite{MeetingNo: "909090", CallID: "c_sd", InviterOpenID: "ou_owner"})
		waitUntil(t, "initial upload", func() bool { return capPort.putCount() >= 1 })

		cancel()
		if err := svc.Wait(t.Context()); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Wait: %v", err)
		}
		last, _ := capPort.lastPut()
		if last.Complete {
			t.Fatal("shutdown should detach without marking complete:true")
		}
		if feishu.leaveCount() != 0 {
			t.Fatalf("shutdown should not leave meeting, got %d leave calls", feishu.leaveCount())
		}
	})
}
