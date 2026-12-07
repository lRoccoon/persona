package meetingbot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type testWSMeetingAudioConn struct {
	conn *websocket.Conn
}

func (c *testWSMeetingAudioConn) Read(ctx context.Context) (bool, []byte, error) {
	typ, data, err := c.conn.Read(ctx)
	return typ == websocket.MessageBinary, data, err
}

func (c *testWSMeetingAudioConn) WriteText(ctx context.Context, data []byte) error {
	return c.conn.Write(ctx, websocket.MessageText, data)
}

func (c *testWSMeetingAudioConn) Close() error { return c.conn.CloseNow() }

func TestAudioExtensionStreamEndpointsPCMSeekStopAndNoURLLogged(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	const secretTicket = "super-secret-ticket-never-log"
	feishu.realtimeEndpoint = "wss://realtime.example.com/ws?ticket=" + secretTicket

	var (
		mu             sync.Mutex
		gotStart       extwire.MeetingAudioFrame
		gotEndpointURL string
		gotStop        atomic.Bool
		pcmSent        atomic.Bool
	)
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()

		_, raw, err := c.Read(ctx)
		if err != nil {
			return
		}
		var start extwire.MeetingAudioFrame
		if err := json.Unmarshal(raw, &start); err != nil {
			return
		}
		mu.Lock()
		gotStart = start
		mu.Unlock()

		// Request a fresh endpoint from the manager.
		reqRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFGetEndpoint, RequestID: "ep-1"})
		if err := c.Write(ctx, websocket.MessageText, reqRaw); err != nil {
			return
		}
		_, raw, err = c.Read(ctx)
		if err != nil {
			return
		}
		var epResp extwire.MeetingAudioFrame
		if err := json.Unmarshal(raw, &epResp); err != nil {
			return
		}
		mu.Lock()
		gotEndpointURL = epResp.URL
		mu.Unlock()

		readyRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFReady, Protocol: extwire.MeetingAudioProtocol})
		_ = c.Write(ctx, websocket.MessageText, readyRaw)

		// Stream two 100ms 16 kHz mono PCM16LE chunks separated by a seek.
		chunk := make([]byte, 3200)
		chunk[0], chunk[1] = 0x10, 0x20
		_ = c.Write(ctx, websocket.MessageBinary, chunk)
		seekPos := 5.5
		seekRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFSeek, At: &seekPos})
		_ = c.Write(ctx, websocket.MessageText, seekRaw)
		_ = c.Write(ctx, websocket.MessageBinary, chunk)
		pcmSent.Store(true)

		// Wait for graceful stop and reply done.
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var msg extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &msg) == nil && msg.Type == extwire.MAFStop {
				gotStop.Store(true)
				doneRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
				_ = c.Write(ctx, websocket.MessageText, doneRaw)
				return
			}
		}
	}))
	t.Cleanup(extSrv.Close)

	capPort := newFakeCapturePort(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      feishu.client(),
		ownerOpenID: "ou_owner",
		botOpenID:   "ou_bot_self",
		enabled:     true,
		cap:         capPort,
		dialAudio: func(dctx context.Context, kind string) (meetingAudioConn, error) {
			wsURL := "ws" + strings.TrimPrefix(extSrv.URL, "http")
			c, _, err := websocket.Dial(dctx, wsURL, nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_audio_1",
		MeetingNo:     "123456789",
		CallID:        "call_audio_1",
		Topic:         "Audio Ext Sync",
		InviterOpenID: "ou_owner",
		InviterName:   "Alex",
	})

	feed := <-capPort.lastFeedOpened
	waitUntil(t, "PCM and seek forwarded to capture feed", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return pcmSent.Load() && len(feed.audio) >= 2 && len(feed.seeks) == 1
	})

	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}

	mu.Lock()
	start := gotStart
	epURL := gotEndpointURL
	mu.Unlock()
	if start.Type != extwire.MAFStart || start.Protocol != extwire.MeetingAudioProtocol ||
		string(start.Kind) != string(recordingwire.CaptureKindLark) || start.SampleRate != 16000 ||
		string(start.MeetingID) != feishu.joinMeetingID {
		t.Fatalf("unexpected start frame: %+v", start)
	}
	if epURL != feishu.realtimeEndpoint {
		t.Fatalf("endpoint URL = %q, want %q", epURL, feishu.realtimeEndpoint)
	}
	if !gotStop.Load() {
		t.Fatal("extension did not receive graceful stop frame on wrap-up")
	}

	feed.mu.Lock()
	audioCount := len(feed.audio)
	seeks := append([]float64(nil), feed.seeks...)
	ended := feed.ended
	feed.mu.Unlock()
	if audioCount < 2 {
		t.Fatalf("feed audio chunks = %d, want >= 2", audioCount)
	}
	if len(seeks) != 1 || seeks[0] != 5.5 {
		t.Fatalf("feed seeks = %v, want [5.5]", seeks)
	}
	if !ended {
		t.Fatal("capture feed was not ended on wrap-up")
	}

	host.logMu.Lock()
	allLogs := strings.Join(host.logs, "\n")
	host.logMu.Unlock()
	if strings.Contains(allLogs, secretTicket) || strings.Contains(allLogs, "realtime.example.com") {
		t.Fatalf("realtime endpoint URL leaked into logs:\n%s", allLogs)
	}
}

func TestAudioExtensionReconnectsAfterTransientDrop(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	var dials atomic.Int32
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dials.Add(1)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		chunk := make([]byte, 3200)
		chunk[0] = byte(n)
		_ = c.Write(ctx, websocket.MessageBinary, chunk)
		if n == 1 {
			// Simulate unexpected drop on first connection.
			return
		}
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var msg extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &msg) == nil && msg.Type == extwire.MAFStop {
				doneRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
				_ = c.Write(ctx, websocket.MessageText, doneRaw)
				return
			}
		}
	}))
	t.Cleanup(extSrv.Close)

	capPort := newFakeCapturePort(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      feishu.client(),
		ownerOpenID: "ou_owner",
		botOpenID:   "ou_bot_self",
		enabled:     true,
		cap:         capPort,
		dialAudio: func(dctx context.Context, kind string) (meetingAudioConn, error) {
			wsURL := "ws" + strings.TrimPrefix(extSrv.URL, "http")
			c, _, err := websocket.Dial(dctx, wsURL, nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_reconnect_1",
		MeetingNo:     "222333444",
		CallID:        "call_reconnect_1",
		InviterOpenID: "ou_owner",
	})

	feed := <-capPort.lastFeedOpened
	waitUntil(t, "second extension connection delivers audio", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return dials.Load() >= 2 && len(feed.audio) >= 2
	})

	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}
}

func TestNoMeetingAudioExtensionFallsBackToDeviceCaptions(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	capPort := newFakeCapturePort(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	host := &fakeHost{
		t:              t,
		runCtx:         ctx,
		client:         feishu.client(),
		ownerOpenID:    "ou_owner",
		botOpenID:      "ou_bot_self",
		enabled:        true,
		cap:            capPort,
		prefTr:         recordingwire.TranscriptionHub,
		noMeetingAudio: true,
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_fallback_noext",
		MeetingNo:     "555666777",
		CallID:        "call_fallback_noext",
		InviterOpenID: "ou_owner",
	})

	waitUntil(t, "initial upload completed", func() bool {
		return len(capPort.allPuts()) >= 1
	})

	first := capPort.allPuts()[0]
	if first.Transcription != recordingwire.TranscriptionDevice {
		t.Fatalf("initial transcription = %q, want device fallback without meeting_audio extension", first.Transcription)
	}

	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}
}
