package feishubot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
)

func meetingTestServer(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			okJSON(w, map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			return
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return New("cli_meeting", "secret", srv.URL)
}

func TestBotJoinSuccessAndEchoesCallID(t *testing.T) {
	noBackoff(t)
	var gotBody map[string]any
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/open-apis/vc/v1/bots/join" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		okJSON(w, map[string]any{"code": 0, "data": map[string]any{"meeting_id": "7000111222333"}})
	})

	meetingID, err := c.BotJoin(t.Context(), "123456789", "call_abc")
	if err != nil {
		t.Fatalf("BotJoin error: %v", err)
	}
	if meetingID != "7000111222333" {
		t.Fatalf("meetingID = %q, want 7000111222333", meetingID)
	}
	if gotBody["join_type"] != float64(1) {
		t.Fatalf("join_type = %#v, want 1", gotBody["join_type"])
	}
	if gotBody["call_id"] != "call_abc" {
		t.Fatalf("call_id = %#v, want call_abc", gotBody["call_id"])
	}
	ident, _ := gotBody["join_identify"].(map[string]any)
	if ident["meeting_no"] != "123456789" {
		t.Fatalf("join_identify = %#v, want meeting_no 123456789", ident)
	}
}

func TestBotJoinOmitsEmptyCallIDAndAcceptsNestedMeetingID(t *testing.T) {
	noBackoff(t)
	var gotBody map[string]any
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		okJSON(w, map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"id": "7000999"}}})
	})

	meetingID, err := c.BotJoin(t.Context(), "999888777", "")
	if err != nil {
		t.Fatalf("BotJoin error: %v", err)
	}
	if meetingID != "7000999" {
		t.Fatalf("meetingID = %q, want 7000999", meetingID)
	}
	if _, has := gotBody["call_id"]; has {
		t.Fatalf("call_id should be omitted when empty, got %#v", gotBody)
	}
}

func TestBotJoinRetries121005UpToFourAttempts(t *testing.T) {
	var waits []time.Duration
	prev := callSleep
	callSleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	t.Cleanup(func() { callSleep = prev })

	var hits atomic.Int32
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n < 4 {
			w.WriteHeader(http.StatusBadRequest)
			okJSON(w, map[string]any{"code": 121005, "msg": "meeting not exist"})
			return
		}
		okJSON(w, map[string]any{"code": 0, "data": map[string]any{"meeting_id": "7000444"}})
	})

	id, err := c.BotJoin(t.Context(), "123456789", "call_retry")
	if err != nil {
		t.Fatalf("BotJoin error: %v", err)
	}
	if id != "7000444" {
		t.Fatalf("meetingID = %q, want 7000444", id)
	}
	if hits.Load() != 4 {
		t.Fatalf("hits = %d, want 4", hits.Load())
	}
	if len(waits) != 3 {
		t.Fatalf("waits = %v, want 3 waits", waits)
	}
	for i, d := range waits {
		if d != 1500*time.Millisecond {
			t.Errorf("wait[%d] = %v, want 1.5s", i, d)
		}
	}
}

func TestBotJoin121005ExhaustsFourAttemptsAndFailsFastOnOtherCodes(t *testing.T) {
	var waits int
	prev := callSleep
	callSleep = func(context.Context, time.Duration) error {
		waits++
		return nil
	}
	t.Cleanup(func() { callSleep = prev })

	t.Run("exhausted 121005", func(t *testing.T) {
		waits = 0
		var hits atomic.Int32
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			okJSON(w, map[string]any{"code": 121005, "msg": "meeting not exist"})
		})
		_, err := c.BotJoin(t.Context(), "123456789", "call_fail")
		if err == nil {
			t.Fatal("expected error after 4 failed attempts")
		}
		if botcard.ErrorCode(err) != 121005 {
			t.Fatalf("ErrorCode = %d, want 121005 (err=%v)", botcard.ErrorCode(err), err)
		}
		if hits.Load() != 4 || waits != 3 {
			t.Fatalf("hits=%d waits=%d, want 4 and 3", hits.Load(), waits)
		}
	})

	t.Run("non-121005 fails fast", func(t *testing.T) {
		waits = 0
		var hits atomic.Int32
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusForbidden)
			okJSON(w, map[string]any{"code": 99991672, "msg": "missing scope"})
		})
		_, err := c.BotJoin(t.Context(), "123456789", "call_denied")
		if err == nil {
			t.Fatal("expected error")
		}
		if botcard.ErrorCode(err) != 99991672 {
			t.Fatalf("ErrorCode = %d, want 99991672", botcard.ErrorCode(err))
		}
		if hits.Load() != 1 || waits != 0 {
			t.Fatalf("hits=%d waits=%d, want 1 and 0", hits.Load(), waits)
		}
	})

	t.Run("context canceled during retry wait", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		callSleep = func(context.Context, time.Duration) error {
			cancel()
			return context.Canceled
		}
		var hits atomic.Int32
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			okJSON(w, map[string]any{"code": 121005, "msg": "meeting not exist"})
		})
		_, err := c.BotJoin(ctx, "123456789", "call_cancel")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("hits = %d, want 1", hits.Load())
		}
	})
}

func TestBotLeaveSuccessAndBenignCodes(t *testing.T) {
	noBackoff(t)
	cases := []struct {
		name    string
		status  int
		code    int
		msg     string
		wantErr bool
	}{
		{name: "ok", status: http.StatusOK, code: 0, msg: "ok"},
		{name: "131006 meeting not found", status: http.StatusBadRequest, code: 131006, msg: "meeting not found"},
		{name: "121104 bot not in meeting", status: http.StatusBadRequest, code: 121104, msg: "bot not in meeting"},
		{name: "benign message fallback", status: http.StatusBadRequest, code: 129999, msg: "Bot is not in meeting"},
		{name: "permission error propagated", status: http.StatusForbidden, code: 99991672, msg: "missing scope", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody map[string]any
			c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/open-apis/vc/v1/bots/leave" {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.WriteHeader(tc.status)
				okJSON(w, map[string]any{"code": tc.code, "msg": tc.msg})
			})
			err := c.BotLeave(t.Context(), "7000111")
			if tc.wantErr {
				if err == nil || botcard.ErrorCode(err) != tc.code {
					t.Fatalf("err = %v, want code %d", err, tc.code)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotBody["meeting_id"] != "7000111" {
				t.Fatalf("meeting_id = %#v, want 7000111", gotBody["meeting_id"])
			}
		})
	}
}

func TestBotEventsParsesLiveTopLevelShape(t *testing.T) {
	noBackoff(t)
	var gotQuery string
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/open-apis/vc/v1/bots/events" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		gotQuery = r.URL.RawQuery
		okJSON(w, map[string]any{
			"code": 0,
			"data": map[string]any{
				"meeting":    map[string]any{"status": "ongoing"},
				"page_token": "tok-2",
				"has_more":   true,
				"events": []any{
					map[string]any{
						"event_type": "transcript_received",
						"payload": map[string]any{
							"transcript_received_items": []any{
								map[string]any{
									"speaker":       map[string]any{"id": "ou_alice", "user_name": "Alice"},
									"text":          "Let's begin the meeting",
									"sentence_id":   "s1",
									"start_time_ms": "1000",
									"end_time_ms":   2500,
								},
								map[string]any{
									"speaker":     map[string]any{"id": "ou_bob", "user_name": "Bob"},
									"text":        "   ",
									"sentence_id": "s2",
								},
							},
						},
					},
					map[string]any{
						"event_type": "chat_received",
						"payload": map[string]any{
							"chat_received_items": []any{
								map[string]any{
									"sender": map[string]any{"id": "ou_carol", "user_name": "Carol"},
									"text":   "Agreed",
									"msg_id": "m1",
									"time":   "3000",
								},
							},
						},
					},
					map[string]any{
						"event_type": "magic_share_started",
						"payload": map[string]any{
							"magic_share_started_items": []any{
								map[string]any{
									"share_id":  "sh1",
									"operator":  map[string]any{"id": "ou_alice", "user_name": "Alice"},
									"share_doc": map[string]any{"url": "https://docs.example.com/docx/abc", "title": "Proposal"},
								},
							},
						},
					},
					map[string]any{
						"event_type": "magic_share_ended",
						"payload": map[string]any{
							"magic_share_ended_items": []any{
								map[string]any{
									"share_id":  "sh1",
									"operator":  map[string]any{"id": "ou_alice", "user_name": "Alice"},
									"share_doc": map[string]any{"url": "https://docs.example.com/docx/abc", "title": "Proposal"},
								},
							},
						},
					},
					map[string]any{
						"event_type": "participant_joined",
						"payload": map[string]any{
							"participant_joined_items": []any{
								map[string]any{"participant": map[string]any{"id": "ou_carol", "user_name": "Carol"}},
							},
						},
					},
					map[string]any{
						"event_type": "participant_left",
						"payload": map[string]any{
							"participant_left_items": []any{
								map[string]any{"participant": map[string]any{"id": "ou_bob", "user_name": "Bob"}},
							},
						},
					},
				},
			},
		})
	})

	page, err := c.BotEvents(t.Context(), "7000111", "tok-1", 50)
	if err != nil {
		t.Fatalf("BotEvents error: %v", err)
	}
	if !strings.Contains(gotQuery, "meeting_id=7000111") || !strings.Contains(gotQuery, "page_token=tok-1") || !strings.Contains(gotQuery, "page_size=50") {
		t.Fatalf("unexpected query: %s", gotQuery)
	}
	if page.PageToken != "tok-2" || !page.HasMore || page.Ended {
		t.Fatalf("unexpected page metadata: %+v", page)
	}
	if len(page.Transcripts) != 1 {
		t.Fatalf("transcripts = %+v, want 1 non-empty item", page.Transcripts)
	}
	tr := page.Transcripts[0]
	if tr.Speaker != "Alice" || tr.SpeakerOpenID != "ou_alice" || tr.Text != "Let's begin the meeting" ||
		tr.StartTimeMs != 1000 || tr.EndTimeMs != 2500 || tr.SentenceID != "s1" {
		t.Fatalf("transcript = %+v", tr)
	}
	if len(page.Chats) != 1 || page.Chats[0].Sender != "Carol" || page.Chats[0].SenderOpenID != "ou_carol" ||
		page.Chats[0].Text != "Agreed" || page.Chats[0].MessageID != "m1" || page.Chats[0].TimeMs != 3000 {
		t.Fatalf("chats = %+v", page.Chats)
	}
	if len(page.Shares) != 2 ||
		page.Shares[0].Action != larkmeetingwire.ShareStarted || page.Shares[0].ShareID != "sh1" || page.Shares[0].Title != "Proposal" || page.Shares[0].URL != "https://docs.example.com/docx/abc" || page.Shares[0].SharedByOpenID != "ou_alice" ||
		page.Shares[1].Action != larkmeetingwire.ShareEnded || page.Shares[1].ShareID != "sh1" {
		t.Fatalf("shares = %+v", page.Shares)
	}
	if len(page.Participants) != 2 ||
		page.Participants[0] != (larkmeetingwire.ParticipantEvent{Action: larkmeetingwire.ParticipantJoined, UserName: "Carol", OpenID: "ou_carol"}) ||
		page.Participants[1] != (larkmeetingwire.ParticipantEvent{Action: larkmeetingwire.ParticipantLeft, UserName: "Bob", OpenID: "ou_bob"}) {
		t.Fatalf("participants = %+v", page.Participants)
	}
}

func TestBotEventsParsesDocumentedActivityEventTypeShape(t *testing.T) {
	noBackoff(t)
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		okJSON(w, map[string]any{
			"code": 0,
			"data": map[string]any{
				"events": []any{
					map[string]any{
						"payload": map[string]any{
							"activity_event_type": "transcript_received",
							"transcript_received_items": []any{
								map[string]any{
									"speaker":       map[string]any{"id": map[string]any{"open_id": "ou_doc_speaker"}, "user_name": "Dana"},
									"text":          "Documented payload shape",
									"start_time_ms": 4000,
									"end_time_ms":   5200,
									"sentence_id":   "s9",
								},
							},
						},
					},
					map[string]any{
						"payload": map[string]any{
							"activity_event_type": "magic_share_started",
							"magic_share_started_items": []any{
								map[string]any{
									"share_id": "sh9",
									"title":    "Notes",
									"url":      "https://docs.example.com/wiki/xyz",
									"user":     map[string]any{"id": map[string]any{"open_id": "ou_doc_user"}, "name": "Dana"},
								},
							},
						},
					},
					map[string]any{
						"payload": map[string]any{
							"activity_event_type": "participant_joined",
							"participant_joined_items": []any{
								map[string]any{"user": map[string]any{"open_id": "ou_p2", "name": "Evan"}},
							},
						},
					},
					map[string]any{
						"payload": map[string]any{
							"activity_event_type": "meeting_ended",
						},
					},
				},
			},
		})
	})

	page, err := c.BotEvents(t.Context(), "7000222", "", 0)
	if err != nil {
		t.Fatalf("BotEvents error: %v", err)
	}
	if !page.Ended {
		t.Fatalf("expected Ended=true from payload.activity_event_type meeting_ended")
	}
	if len(page.Transcripts) != 1 || page.Transcripts[0].Speaker != "Dana" || page.Transcripts[0].SpeakerOpenID != "ou_doc_speaker" {
		t.Fatalf("transcripts = %+v", page.Transcripts)
	}
	if len(page.Shares) != 1 || page.Shares[0].SharedBy != "Dana" || page.Shares[0].SharedByOpenID != "ou_doc_user" || page.Shares[0].URL != "https://docs.example.com/wiki/xyz" {
		t.Fatalf("shares = %+v", page.Shares)
	}
	if len(page.Participants) != 1 || page.Participants[0].OpenID != "ou_p2" || page.Participants[0].UserName != "Evan" {
		t.Fatalf("participants = %+v", page.Participants)
	}
}

func TestBotEventsEndedErrorsAndStatus(t *testing.T) {
	noBackoff(t)

	t.Run("code 20001 returns ErrMeetingEnded", func(t *testing.T) {
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			okJSON(w, map[string]any{"code": 20001, "msg": "meeting has ended", "data": map[string]any{}})
		})
		page, err := c.BotEvents(t.Context(), "7000111", "", 0)
		if !errors.Is(err, larkmeetingwire.ErrMeetingEnded) {
			t.Fatalf("err = %v, want ErrMeetingEnded", err)
		}
		if botcard.ErrorCode(err) != 20001 {
			t.Fatalf("ErrorCode = %d, want 20001", botcard.ErrorCode(err))
		}
		if !page.Ended {
			t.Fatalf("page.Ended = false, want true")
		}
	})

	t.Run("meeting has ended message returns ErrMeetingEnded", func(t *testing.T) {
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			okJSON(w, map[string]any{"code": 129000, "msg": "meeting has ended"})
		})
		page, err := c.BotEvents(t.Context(), "7000111", "", 0)
		if !errors.Is(err, larkmeetingwire.ErrMeetingEnded) {
			t.Fatalf("err = %v, want ErrMeetingEnded", err)
		}
		if !page.Ended {
			t.Fatalf("page.Ended = false, want true")
		}
	})

	t.Run("non-ended error is not ErrMeetingEnded", func(t *testing.T) {
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			okJSON(w, map[string]any{"code": 99991672, "msg": "missing scope"})
		})
		_, err := c.BotEvents(t.Context(), "7000111", "", 0)
		if err == nil || errors.Is(err, larkmeetingwire.ErrMeetingEnded) {
			t.Fatalf("err = %v, want non-ended API error", err)
		}
	})

	t.Run("unknown status stays live", func(t *testing.T) {
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			okJSON(w, map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "weird_unknown"}, "events": []any{}}})
		})
		page, err := c.BotEvents(t.Context(), "7000111", "", 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if page.Ended {
			t.Fatal("unknown status must not mark page ended")
		}
	})
}

func TestMeetingGet(t *testing.T) {
	noBackoff(t)
	var gotPath, gotQuery string
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		okJSON(w, map[string]any{
			"code": 0,
			"data": map[string]any{
				"meeting": map[string]any{
					"id":         "7000555",
					"meeting_no": "111222333",
					"topic":      "Weekly Sync",
					"status":     3,
					"start_time": "1700000000",
					"end_time":   "1700001800",
					"participants": []any{
						map[string]any{
							"id":         "ou_owner",
							"user_name":  "Alice",
							"user_type":  1,
							"join_time":  "1700000010",
							"leave_time": "1700001790",
						},
						map[string]any{
							"id":        map[string]any{"open_id": "ou_guest"},
							"user_name": "Bob",
							"user_type": 1,
							"join_time": 1700000020,
						},
					},
				},
			},
		})
	})

	info, err := c.MeetingGet(t.Context(), "7000555")
	if err != nil {
		t.Fatalf("MeetingGet error: %v", err)
	}
	if gotPath != "/open-apis/vc/v1/meetings/7000555" {
		t.Fatalf("path = %q", gotPath)
	}
	if !strings.Contains(gotQuery, "with_participants=true") || !strings.Contains(gotQuery, "user_id_type=open_id") {
		t.Fatalf("query = %q", gotQuery)
	}
	if info.MeetingID != "7000555" || info.MeetingNo != "111222333" || info.Topic != "Weekly Sync" {
		t.Fatalf("info = %+v", info)
	}
	if info.Status != larkmeetingwire.MeetingStatusEnded || !info.Status.IsEnded() {
		t.Fatalf("status = %v, want ended (3)", info.Status)
	}
	if info.StartTime != 1700000000 || info.EndTime != 1700001800 {
		t.Fatalf("times = %d..%d", info.StartTime, info.EndTime)
	}
	if len(info.Participants) != 2 || info.Participants[0].OpenID != "ou_owner" || info.Participants[1].OpenID != "ou_guest" {
		t.Fatalf("participants = %+v", info.Participants)
	}
}

func TestRealtimeEndpointRedactsCredentials(t *testing.T) {
	noBackoff(t)
	secretURL := "wss://rtc.example.com/ws?token=super-secret-live-token&sig=xyz"
	var gotQuery string
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/open-apis/vc/v1/realtime/endpoint" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		gotQuery = r.URL.RawQuery
		okJSON(w, map[string]any{
			"code": 0,
			"data": map[string]any{"websocket_url": secretURL},
		})
	})

	ep, err := c.RealtimeEndpoint(t.Context(), "7000777")
	if err != nil {
		t.Fatalf("RealtimeEndpoint error: %v", err)
	}
	if gotQuery != "meeting_id=7000777" {
		t.Fatalf("query = %q, want meeting_id=7000777", gotQuery)
	}
	if ep.WebSocketURL() != secretURL {
		t.Fatalf("WebSocketURL mismatch")
	}
	marshaled, err := json.Marshal(ep)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	for label, rendered := range map[string]string{
		"String":  ep.String(),
		"GoStr":   ep.GoString(),
		"Printf":  fmt.Sprintf("%v %+v %#v", ep, ep, ep),
		"Marshal": string(marshaled),
	} {
		if strings.Contains(rendered, "super-secret-live-token") || strings.Contains(rendered, "rtc.example.com") {
			t.Errorf("%s leaked credentials: %q", label, rendered)
		}
	}
}

func TestRealtimeEndpointMissingURLDoesNotLeakBody(t *testing.T) {
	noBackoff(t)
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		okJSON(w, map[string]any{"code": 0, "data": map[string]any{"extra": "sensitive-body-value"}})
	})
	_, err := c.RealtimeEndpoint(t.Context(), "7000777")
	if err == nil {
		t.Fatal("expected error when websocket_url is absent")
	}
	if strings.Contains(err.Error(), "sensitive-body-value") {
		t.Fatalf("error leaked body: %v", err)
	}
}

func TestBotInfoReturnsOwnOpenID(t *testing.T) {
	noBackoff(t)
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{
			name: "top-level bot object",
			body: map[string]any{"code": 0, "bot": map[string]any{"app_name": "Persona", "open_id": "ou_bot_top"}},
		},
		{
			name: "data-wrapped bot object",
			body: map[string]any{"code": 0, "data": map[string]any{"bot": map[string]any{"app_name": "Persona", "open_id": "ou_bot_data"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/open-apis/bot/v3/info" {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				okJSON(w, tc.body)
			})
			info, err := c.BotInfo(t.Context())
			if err != nil {
				t.Fatalf("BotInfo error: %v", err)
			}
			if info.OpenID == "" || !strings.HasPrefix(info.OpenID, "ou_bot_") {
				t.Fatalf("BotInfo = %+v", info)
			}
		})
	}
}

func TestConfigureMeetingAppliesMeetingScopesEventsAndPreservesUnderReview(t *testing.T) {
	noBackoff(t)

	t.Run("success sends all meeting scopes and events", func(t *testing.T) {
		var sent map[string]any
		c, configHits, publishHits := configureSrv(t,
			func(in map[string]any) (int, string) { sent = in; return 0, "" },
			ok0)

		rep := c.ConfigureMeeting(t.Context())
		if !rep.Configured || !rep.Published || rep.Issue != IssueNone || rep.VersionID != "oav_1" {
			t.Fatalf("report = %+v", rep)
		}
		if configHits.Load() != 1 || publishHits.Load() != 1 {
			t.Fatalf("config=%d publish=%d, want 1 and 1", configHits.Load(), publishHits.Load())
		}

		var gotScopes []string
		for _, item := range sent["scope"].(map[string]any)["add_scopes"].([]any) {
			m := item.(map[string]any)
			if m["token_type"] != "tenant" {
				t.Errorf("scope %v: token_type = %v, want tenant", m["scope_name"], m["token_type"])
			}
			gotScopes = append(gotScopes, m["scope_name"].(string))
		}
		for _, want := range larkmeetingwire.MeetingScopes {
			if !slices.Contains(gotScopes, want) {
				t.Errorf("add_scopes = %v, missing %q", gotScopes, want)
			}
		}

		var gotEvents []string
		for _, item := range sent["event"].(map[string]any)["add_events"].([]any) {
			gotEvents = append(gotEvents, item.(string))
		}
		for _, want := range larkmeetingwire.MeetingEvents {
			if !slices.Contains(gotEvents, want) {
				t.Errorf("add_events = %v, missing %q", gotEvents, want)
			}
		}
	})

	t.Run("210302 under review stays IssueUnderReview", func(t *testing.T) {
		c, configHits, publishHits := configureSrv(t, ok0,
			func(map[string]any) (int, string) { return 210302, "version under review" })
		rep := c.ConfigureMeeting(t.Context())
		if !rep.Configured || !rep.Published || rep.Issue != IssueUnderReview {
			t.Fatalf("report = %+v, want configured+published+IssueUnderReview", rep)
		}
		if configHits.Load() != 1 || publishHits.Load() != 1 {
			t.Fatalf("config=%d publish=%d, want 1 and 1", configHits.Load(), publishHits.Load())
		}
	})

	t.Run("missing application:application:patch stops before publish", func(t *testing.T) {
		c, configHits, publishHits := configureSrv(t,
			func(map[string]any) (int, string) { return 99991672, "missing application:application:patch" },
			ok0)
		rep := c.ConfigureMeeting(t.Context())
		if rep.Configured || rep.Published || rep.Issue != IssuePatchScope {
			t.Fatalf("report = %+v, want IssuePatchScope", rep)
		}
		if configHits.Load() != 1 || publishHits.Load() != 0 {
			t.Fatalf("config=%d publish=%d, want 1 and 0", configHits.Load(), publishHits.Load())
		}
	})

	t.Run("private deployment skips", func(t *testing.T) {
		rep := New("cli_x", "secret", "https://feishu.example.internal").ConfigureMeeting(t.Context())
		if !rep.Skipped || rep.Issue != IssueNone {
			t.Fatalf("report = %+v, want skipped", rep)
		}
	})
}
