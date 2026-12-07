//go:build !persona_without_lark && !persona_without_recording && !persona_without_voice && !persona_core_only

package all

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

	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/modules/lark/feishubot"
	"github.com/nwverse/persona/server/internal/modules/lark/meetingbot"
	"github.com/nwverse/persona/server/internal/modules/voice"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type larkMeetingE2EPlatform struct {
	srv *httptest.Server

	mu            sync.Mutex
	meetingID     string
	meetingStatus int
	topic         string
	participants  []map[string]any
	eventPages    []map[string]any
	eventCursor   int
	eventErrCode  int
	eventErrMsg   string
	joinCalls     []map[string]any
	leaveCalls    []string
	eventTokens   []string
	eventsHits    atomic.Int32
}

func newLarkMeetingE2EPlatform(t *testing.T, meetingID, topic string) *larkMeetingE2EPlatform {
	t.Helper()
	p := &larkMeetingE2EPlatform{
		meetingID:     meetingID,
		meetingStatus: int(larkmeetingwire.MeetingStatusInProgress),
		topic:         topic,
		participants: []map[string]any{
			{"id": map[string]any{"open_id": "ou_owner"}, "user_name": "Alex"},
			{"id": map[string]any{"open_id": "ou_bot_e2e"}, "user_name": "Persona Bot"},
		},
	}
	p.srv = httptest.NewServer(http.HandlerFunc(p.handle))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *larkMeetingE2EPlatform) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
	case r.URL.Path == "/open-apis/bot/v3/info":
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"open_id": "ou_bot_e2e", "app_name": "Persona"}})
	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/vc/v1/bots/join":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		p.mu.Lock()
		p.joinCalls = append(p.joinCalls, body)
		mid := p.meetingID
		p.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting_id": mid}})
	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/vc/v1/bots/leave":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mid, _ := body["meeting_id"].(string)
		p.mu.Lock()
		p.leaveCalls = append(p.leaveCalls, mid)
		p.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
	case r.Method == http.MethodGet && r.URL.Path == "/open-apis/vc/v1/bots/events":
		p.eventsHits.Add(1)
		tok := r.URL.Query().Get("page_token")
		p.mu.Lock()
		p.eventTokens = append(p.eventTokens, tok)
		errCode, errMsg := p.eventErrCode, p.eventErrMsg
		var resp map[string]any
		if errCode == 0 && p.eventCursor < len(p.eventPages) {
			resp = p.eventPages[p.eventCursor]
			p.eventCursor++
		}
		p.mu.Unlock()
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
		mid := strings.TrimPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/")
		p.mu.Lock()
		status := p.meetingStatus
		topic := p.topic
		parts := slices.Clone(p.participants)
		p.mu.Unlock()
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
	default:
		http.NotFound(w, r)
	}
}

type larkMeetingE2EHost struct {
	t           *testing.T
	runCtx      context.Context
	client      *feishubot.Client
	ownerOpenID string
	botOpenID   string
	enabled     bool
	cap         recordingwire.Capture
	prefTr      string
	prefAtt     string
}

func (h *larkMeetingE2EHost) BotClient() (botport.MeetingClient, string, string, string, bool) {
	return h.client, h.ownerOpenID, "oc_p2p", h.botOpenID, true
}
func (h *larkMeetingE2EHost) MeetingsEnabled() bool          { return h.enabled }
func (h *larkMeetingE2EHost) Capture() recordingwire.Capture { return h.cap }
func (h *larkMeetingE2EHost) MeetingPreferences(context.Context) (string, string) {
	return h.prefTr, h.prefAtt
}
func (h *larkMeetingE2EHost) RunContext() context.Context                   { return h.runCtx }
func (h *larkMeetingE2EHost) Logf(format string, args ...any)               { h.t.Logf(format, args...) }
func (h *larkMeetingE2EHost) UserLang() i18n.Lang                           { return i18n.En }
func (h *larkMeetingE2EHost) Audit(context.Context, string, map[string]any) {}
func (h *larkMeetingE2EHost) IsMember() bool                                { return false }

func startMinutesAndFinalWorkers(env *captureE2EEnv) {
	go env.layer.FinalPasses(env.host.runCtx)
	go func() {
		for {
			select {
			case <-env.host.runCtx.Done():
				return
			case <-env.host.wakeCh:
				env.host.eng.RecordingProvider().WriteMinutes(env.host.runCtx, 10)
			}
		}
	}()
}

func TestLarkMeetingEndToEndCaptionsToMinutes(t *testing.T) {
	env := newCaptureE2EEnv(t,
		voice.Config{Providers: []voice.Provider{{ID: "dev", Dialect: voice.DialectFake}}},
		`{"title":"Q4 Planning","decisions":[{"text":"Keep meeting bot gated off by default","line":1}],"actions":[{"who":"Bo","what":"Review recovery logs","line":2}]}`)
	startMinutesAndFinalWorkers(env)

	plat := newLarkMeetingE2EPlatform(t, "7000100200300", "Q4 Planning")
	started := time.Now().UTC()
	plat.eventPages = []map[string]any{
		{
			"code": 0,
			"data": map[string]any{
				"page_token": "tok_e2e_1",
				"events": []any{
					map[string]any{
						"event_type": "transcript_received",
						"payload": map[string]any{
							"transcript_received_items": []any{
								map[string]any{
									"speaker":       map[string]any{"user_name": "Alex", "id": "ou_owner"},
									"text":          "We will keep the meeting bot gated off by default.",
									"sentence_id":   "s1",
									"start_time_ms": fmt.Sprintf("%d", started.Add(1*time.Second).UnixMilli()),
									"end_time_ms":   fmt.Sprintf("%d", started.Add(4*time.Second).UnixMilli()),
								},
								map[string]any{
									"speaker":       map[string]any{"user_name": "Persona Bot", "id": "ou_bot_e2e"},
									"text":          "Bot self echo that must never enter minutes.",
									"sentence_id":   "s_echo",
									"start_time_ms": fmt.Sprintf("%d", started.Add(5*time.Second).UnixMilli()),
								},
								map[string]any{
									"speaker":       map[string]any{"user_name": "Bo", "id": "ou_bo"},
									"text":          "I will review the recovery logs after rollout.",
									"sentence_id":   "s2",
									"start_time_ms": "6000",
									"end_time_ms":   "9000",
								},
							},
						},
					},
				},
			},
		},
	}

	host := &larkMeetingE2EHost{
		t:           t,
		runCtx:      env.host.runCtx,
		client:      feishubot.New("cli_e2e", "secret", plat.srv.URL),
		ownerOpenID: "ou_owner",
		botOpenID:   "ou_bot_e2e",
		enabled:     true,
		cap:         env.cap,
	}
	rawSvc := botport.NewMeetingService(host)
	svc, ok := rawSvc.(*meetingbot.Service)
	if !ok {
		t.Fatalf("botport.NewMeetingService returned %T, want *meetingbot.Service", rawSvc)
	}
	svc.SetIntervals(20*time.Millisecond, 60*time.Millisecond)
	svc.Start(env.host.runCtx)

	svc.OnInvite(env.host.runCtx, larkmeetingwire.Invite{
		EventID:       "evt_e2e_1",
		MeetingNo:     "987654321",
		CallID:        "call_e2e_1",
		Topic:         "Q4 Planning",
		InviterOpenID: "ou_owner",
		InviterName:   "Alex",
	})

	recID := meetingbot.RecordingID("7000100200300")
	waitUntil(t, "initial poll processed", func() bool {
		return plat.eventsHits.Load() >= 1
	})

	// End via vc.bot.meeting_ended_v1.
	svc.OnEnded(env.host.runCtx, larkmeetingwire.Ended{MeetingID: "7000100200300", MeetingNo: "987654321"})
	if err := svc.Wait(env.host.runCtx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}

	waitUntil(t, "minutes generated from captions", func() bool {
		r, ok := env.host.eng.Store.Recording(recID)
		return ok && r.MinutesState == recordingwire.MinutesReady
	})

	prompt := env.host.model.lastPrompt()
	if !strings.Contains(prompt, "We will keep the meeting bot gated off by default.") {
		t.Fatalf("minutes prompt missing first caption:\n%s", prompt)
	}
	if !strings.Contains(prompt, "I will review the recovery logs after rollout.") {
		t.Fatalf("minutes prompt missing second caption:\n%s", prompt)
	}
	if strings.Contains(prompt, "Bot self echo") {
		t.Fatalf("minutes prompt must not contain bot self-echo:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Bo") {
		t.Fatalf("minutes prompt missing attendee Bo:\n%s", prompt)
	}

	plat.mu.Lock()
	leaves := slices.Clone(plat.leaveCalls)
	plat.mu.Unlock()
	if len(leaves) != 1 || leaves[0] != "7000100200300" {
		t.Fatalf("leaveCalls = %v, want [7000100200300]", leaves)
	}
}

func TestLarkMeetingEndToEndHubUnavailableFallbackAndOwnerStopAndRecovery(t *testing.T) {
	t.Run("hub unavailable falls back to captions and generates minutes", func(t *testing.T) {
		env := newCaptureE2EEnv(t,
			voice.Config{Providers: []voice.Provider{{ID: "dev", Dialect: voice.DialectFake}}},
			`{"title":"Fallback Standup","decisions":[{"text":"Use captions when hub transcription is offline","line":1}]}`)
		env.host.infoErr = errors.New("transcription provider offline")
		startMinutesAndFinalWorkers(env)

		plat := newLarkMeetingE2EPlatform(t, "7000333444555", "Fallback Standup")
		plat.eventPages = []map[string]any{
			{
				"code": 0,
				"data": map[string]any{
					"page_token": "tok_fb_1",
					"events": []any{
						map[string]any{
							"payload": map[string]any{
								"activity_event_type": "transcript_received",
								"transcript_received_items": []any{
									map[string]any{"speaker": map[string]any{"user_name": "Alex", "id": "ou_owner"}, "text": "Use captions when hub transcription is offline.", "sentence_id": "s_fb_1", "start_time_ms": "1000", "end_time_ms": "4000"},
								},
							},
						},
					},
				},
			},
		}

		svc := meetingbot.NewService(&larkMeetingE2EHost{
			t: t, runCtx: env.host.runCtx, client: feishubot.New("cli_fb", "secret", plat.srv.URL),
			ownerOpenID: "ou_owner", botOpenID: "ou_bot_e2e", enabled: true, cap: env.cap,
		})
		svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
		svc.Start(env.host.runCtx)

		svc.OnInvite(env.host.runCtx, larkmeetingwire.Invite{MeetingNo: "333444555", CallID: "c_fb", InviterOpenID: "ou_owner"})
		waitUntil(t, "fallback poll", func() bool { return plat.eventsHits.Load() >= 1 })
		plat.mu.Lock()
		plat.eventErrCode, plat.eventErrMsg = 20001, "meeting has ended"
		plat.mu.Unlock()

		if err := svc.Wait(env.host.runCtx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		recID := meetingbot.RecordingID("7000333444555")
		waitUntil(t, "minutes generated in device fallback mode", func() bool {
			r, ok := env.host.eng.Store.Recording(recID)
			return ok && r.MinutesState == recordingwire.MinutesReady
		})
		if !strings.Contains(env.host.model.lastPrompt(), "Use captions when hub transcription is offline.") {
			t.Fatalf("minutes prompt missing fallback caption: %s", env.host.model.lastPrompt())
		}
	})

	t.Run("owner stop via real Capture.Stop wraps up and leaves", func(t *testing.T) {
		env := newCaptureE2EEnv(t,
			voice.Config{Providers: []voice.Provider{{ID: "dev", Dialect: voice.DialectFake}}},
			`{"title":"Stop Test","decisions":[{"text":"Stop frame ends capture cleanly","line":1}]}`)
		startMinutesAndFinalWorkers(env)

		plat := newLarkMeetingE2EPlatform(t, "7000666777888", "Stop Test")
		plat.eventPages = []map[string]any{
			{
				"code": 0,
				"data": map[string]any{
					"page_token": "tok_stop_1",
					"events": []any{
						map[string]any{
							"event_type": "transcript_received",
							"payload": map[string]any{
								"transcript_received_items": []any{
									map[string]any{"speaker": map[string]any{"user_name": "Alex", "id": "ou_owner"}, "text": "Stop frame ends capture cleanly.", "sentence_id": "s_st_1", "start_time_ms": "1000", "end_time_ms": "3000"},
								},
							},
						},
					},
				},
			},
		}

		svc := meetingbot.NewService(&larkMeetingE2EHost{
			t: t, runCtx: env.host.runCtx, client: feishubot.New("cli_st", "secret", plat.srv.URL),
			ownerOpenID: "ou_owner", botOpenID: "ou_bot_e2e", enabled: true, cap: env.cap,
		})
		svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
		svc.Start(env.host.runCtx)

		svc.OnInvite(env.host.runCtx, larkmeetingwire.Invite{MeetingNo: "666777888", CallID: "c_st", InviterOpenID: "ou_owner"})
		waitUntil(t, "poll before stop", func() bool { return plat.eventsHits.Load() >= 1 })

		recID := meetingbot.RecordingID("7000666777888")
		state, err := env.cap.Stop(env.host.runCtx, recID)
		if err != nil || state != recordingwire.CaptureStopStopping {
			t.Fatalf("Capture.Stop = (%q, %v), want (stopping, nil)", state, err)
		}
		if err := svc.Wait(env.host.runCtx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		waitUntil(t, "minutes after owner stop", func() bool {
			r, ok := env.host.eng.Store.Recording(recID)
			return ok && r.MinutesState == recordingwire.MinutesReady
		})
		plat.mu.Lock()
		leaves := len(plat.leaveCalls)
		plat.mu.Unlock()
		if leaves != 1 {
			t.Fatalf("leaveCalls = %d, want 1", leaves)
		}
	})

	t.Run("restart recovery resumes active lark capture and triggers minutes", func(t *testing.T) {
		env := newCaptureE2EEnv(t,
			voice.Config{Providers: []voice.Provider{{ID: "dev", Dialect: voice.DialectFake}}},
			`{"title":"Recovered Meeting","decisions":[{"text":"Gap captions continue seamlessly","line":1}]}`)
		startMinutesAndFinalWorkers(env)

		meetingID := "7000999111222"
		recID := meetingbot.RecordingID(meetingID)
		started := time.Now().UTC().Add(-2 * time.Minute)
		seed := recordingwire.RecordingUpload{
			Revision:      2,
			StartedAt:     started,
			Duration:      20,
			Device:        recordingwire.DeviceLark,
			Title:         "Recovered Meeting",
			Kind:          recordingwire.RecordingMeeting,
			Calendar:      &recordingwire.RecordingCalendar{Title: "Recovered Meeting", Attendees: []string{"Alex"}},
			Segments:      []kbwire.RecordingSegment{{Start: 1, End: 4, Text: "Line before restart."}},
			Transcription: recordingwire.TranscriptionDevice,
			Capture: &recordingwire.MeetingCapture{
				Kind:      recordingwire.CaptureKindLark,
				MeetingID: recordingwire.CaptureMeetingID(meetingID),
				MeetingNo: "999111222",
				BotOpenID: "ou_bot_e2e",
				PageToken: "tok_before_crash",
				JoinedAt:  started,
			},
		}
		seed.SetRoom(recordingwire.AttendanceListener)
		if _, err := env.cap.Put(env.host.runCtx, recID, seed); err != nil {
			t.Fatalf("seed Put: %v", err)
		}

		plat := newLarkMeetingE2EPlatform(t, meetingID, "Recovered Meeting")
		plat.eventPages = []map[string]any{
			{
				"code": 0,
				"data": map[string]any{
					"page_token": "tok_after_crash",
					"events": []any{
						map[string]any{
							"event_type": "transcript_received",
							"payload": map[string]any{
								"transcript_received_items": []any{
									map[string]any{"speaker": map[string]any{"user_name": "Bo", "id": "ou_bo"}, "text": "Gap captions continue seamlessly.", "sentence_id": "s_rec_2", "start_time_ms": "25000", "end_time_ms": "29000"},
								},
							},
						},
					},
				},
			},
		}

		svc := meetingbot.NewService(&larkMeetingE2EHost{
			t: t, runCtx: env.host.runCtx, client: feishubot.New("cli_rec", "secret", plat.srv.URL),
			ownerOpenID: "ou_owner", botOpenID: "ou_bot_e2e", enabled: true, cap: env.cap,
		})
		svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
		svc.Start(env.host.runCtx)

		waitUntil(t, "recovery poll with saved token", func() bool { return plat.eventsHits.Load() >= 1 })
		plat.mu.Lock()
		plat.meetingStatus = int(larkmeetingwire.MeetingStatusEnded)
		plat.mu.Unlock()

		if err := svc.Wait(env.host.runCtx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		waitUntil(t, "minutes after recovery", func() bool {
			r, ok := env.host.eng.Store.Recording(recID)
			return ok && r.MinutesState == recordingwire.MinutesReady
		})
		prompt := env.host.model.lastPrompt()
		if !strings.Contains(prompt, "Line before restart.") || !strings.Contains(prompt, "Gap captions continue seamlessly.") {
			t.Fatalf("recovered minutes prompt missing expected lines:\n%s", prompt)
		}
		plat.mu.Lock()
		firstTok := ""
		if len(plat.eventTokens) > 0 {
			firstTok = plat.eventTokens[0]
		}
		plat.mu.Unlock()
		if firstTok != "tok_before_crash" {
			t.Fatalf("first recovery token = %q, want tok_before_crash", firstTok)
		}
	})
}
