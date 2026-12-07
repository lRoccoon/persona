package meetingbot

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/modules/lark/feishubot"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func samplePNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 12))
	img.Set(0, 0, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSessionPersistsSharedDocsChatMediaAndDeduplicates(t *testing.T) {
	pngBytes := samplePNG(t)
	var docReads atomic.Int32

	var mu sync.Mutex
	var pages []map[string]any
	cursor := 0
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.URL.Path == "/open-apis/bot/v3/info":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"open_id": "ou_bot"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting_id": "7000555"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		case r.URL.Path == "/open-apis/vc/v1/meetings/7000555":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"id": "7000555", "topic": "Perf Review", "status": 2}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			var resp map[string]any
			if cursor < len(pages) {
				resp = pages[cursor]
				cursor++
			} else {
				resp = map[string]any{"code": 0, "data": map[string]any{"events": []any{}, "has_more": false}}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(resp)
		case r.URL.Path == "/open-apis/docx/v1/documents/doxcnPerf":
			docReads.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"document": map[string]any{"title": "Q3 Performance Report"}}})
		case r.URL.Path == "/open-apis/docx/v1/documents/doxcnPerf/raw_content":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"content": "Latency improved 35% after caching."}})
		case r.URL.Path == "/open-apis/docx/v1/documents/doxcnNoScope", r.URL.Path == "/open-apis/docx/v1/documents/doxcnNoScope/raw_content":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991672, "msg": "missing scope docx:document:readonly"})
		case r.URL.Path == "/open-apis/im/v1/messages/om_img_1/resources/img_v3_chart":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case r.URL.Path == "/open-apis/im/v1/messages/om_img_denied/resources/img_v3_denied":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991672, "msg": "missing scope im:resource"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	srvURL = srv.URL

	mu.Lock()
	pages = []map[string]any{
		{
			"code": 0,
			"data": map[string]any{
				"page_token": "pt_1",
				"events": []any{
					map[string]any{
						"event_type": "transcript_received",
						"transcript_received_items": []any{
							map[string]any{
								"speaker":       map[string]any{"id": map[string]any{"open_id": "ou_alice"}, "user_name": "Alice"},
								"text":          "Let's review the Q3 performance report.",
								"start_time_ms": 5000,
								"end_time_ms":   8000,
								"sentence_id":   "s1",
							},
						},
					},
					map[string]any{
						"event_type": "magic_share_started",
						"magic_share_started_items": []any{
							map[string]any{
								"share_id":   "sh_1",
								"start_time": 10000,
								"sharer":     map[string]any{"id": map[string]any{"open_id": "ou_alice"}, "user_name": "Alice"},
								"share_doc": map[string]any{
									"title":      "Q3 Performance Report",
									"url":        srvURL + "/docx/doxcnPerf",
									"obj_type":   "docx",
									"file_token": "doxcnPerf",
								},
							},
							map[string]any{
								"share_id":   "sh_2",
								"start_time": 15000,
								"sharer":     map[string]any{"id": map[string]any{"open_id": "ou_bob"}, "user_name": "Bob"},
								"share_doc": map[string]any{
									"title":      "Restricted Budget",
									"url":        srvURL + "/docx/doxcnNoScope",
									"obj_type":   "docx",
									"file_token": "doxcnNoScope",
								},
							},
						},
					},
					map[string]any{
						"event_type": "chat_received",
						"chat_received_items": []any{
							map[string]any{
								"item_id":      "om_img_1",
								"message_type": "image",
								"content":      `{"image_key":"img_v3_chart"}`,
								"time_ms":      20000,
								"sender":       map[string]any{"open_id": "ou_carol", "user_name": "Carol"},
							},
							map[string]any{
								"item_id":      "om_img_denied",
								"message_type": "image",
								"content":      `{"image_key":"img_v3_denied"}`,
								"time_ms":      22000,
								"sender":       map[string]any{"open_id": "ou_carol", "user_name": "Carol"},
							},
							map[string]any{
								"item_id":      "om_link_1",
								"message_type": "text",
								"content":      "Dashboard: https://example.com/perf",
								"time_ms":      25000,
								"sender":       map[string]any{"open_id": "ou_alice", "user_name": "Alice"},
							},
							map[string]any{
								"item_id":      "om_file_1",
								"message_type": "file",
								"content":      `{"file_key":"file_v3_1","file_name":"trace.csv"}`,
								"time_ms":      28000,
								"sender":       map[string]any{"open_id": "ou_bob", "user_name": "Bob"},
							},
						},
					},
				},
			},
		},
		{
			"code": 0,
			"data": map[string]any{
				"page_token": "pt_2",
				"events": []any{
					// Duplicate magic_share_started + magic_share_ended for sh_1, plus meeting_ended.
					map[string]any{
						"event_type": "magic_share_started",
						"magic_share_started_items": []any{
							map[string]any{
								"share_id": "sh_1",
								"share_doc": map[string]any{
									"title": "Q3 Performance Report",
									"url":   srvURL + "/docx/doxcnPerf",
								},
							},
						},
					},
					map[string]any{
						"event_type": "magic_share_ended",
						"magic_share_ended_items": []any{
							map[string]any{
								"share_id": "sh_1",
								"end_time": 45000,
							},
						},
					},
					map[string]any{
						"event_type": "meeting_ended",
					},
				},
			},
		},
	}
	mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	capPort := newFakeCapturePort(false)
	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      feishubot.New("cli_test", "secret", srvURL),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_p2p",
		botOpenID:   "ou_bot",
		enabled:     true,
		cap:         capPort,
	}
	svc := NewService(host)
	svc.SetIntervals(10*time.Millisecond, 50*time.Millisecond)
	baseTime := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	svc.SetClock(func() time.Time { return baseTime })

	svc.Start(ctx)
	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "ev_1",
		MeetingNo:     "123456789",
		InviterOpenID: "ou_owner",
		BotOpenID:     "ou_bot",
	})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("Wait error: %v", err)
	}

	recID := RecordingID("7000555")
	arts, err := capPort.Artifacts(ctx, recID)
	if err != nil {
		t.Fatalf("Artifacts error: %v", err)
	}
	if len(arts) != 6 {
		t.Fatalf("got %d artifacts (%+v), want 6 deduplicated artifacts", len(arts), arts)
	}
	byID := map[recordingwire.ArtifactID]recordingwire.Artifact{}
	for _, a := range arts {
		byID[a.ID] = a
	}
	// 1) Readable magic-share doc with EndedAt updated from magic_share_ended.
	aDoc := byID["share:sh_1"]
	if aDoc.Kind != recordingwire.ArtifactDoc || aDoc.Title != "Q3 Performance Report" ||
		!strings.Contains(aDoc.Content, "35%") || aDoc.EndedAt.IsZero() || aDoc.UnreadableReason != "" {
		t.Fatalf("readable doc = %+v", aDoc)
	}
	// 2) Unreadable magic-share doc degrades cleanly without failing the meeting.
	aRestricted := byID["share:sh_2"]
	if aRestricted.Kind != recordingwire.ArtifactDoc || aRestricted.Title != "Restricted Budget" ||
		aRestricted.Content != "" || !strings.Contains(aRestricted.UnreadableReason, "docx:document:readonly") {
		t.Fatalf("restricted doc = %+v", aRestricted)
	}
	// 3) Downloaded chat image saved with dimensions & PNG mime.
	aImg := byID["chat_img:om_img_1:img_v3_chart"]
	if aImg.Kind != recordingwire.ArtifactImage || !aImg.HasImage || aImg.Mime != recordingwire.PhotoPNG || aImg.Width != 16 || aImg.Height != 12 {
		t.Fatalf("downloaded image = %+v", aImg)
	}
	// 4) Denied chat image degrades cleanly with im:resource reason.
	aImgDenied := byID["chat_img:om_img_denied:img_v3_denied"]
	if aImgDenied.Kind != recordingwire.ArtifactImage || aImgDenied.HasImage || !strings.Contains(aImgDenied.UnreadableReason, "im:resource") {
		t.Fatalf("denied image = %+v", aImgDenied)
	}
	// 5) Chat external link kept with caption.
	var aLink recordingwire.Artifact
	for _, a := range arts {
		if a.Kind == recordingwire.ArtifactLink {
			aLink = a
		}
	}
	if aLink.Kind != recordingwire.ArtifactLink || aLink.URL != "https://example.com/perf" || !strings.Contains(aLink.Caption, "Dashboard") {
		t.Fatalf("link = %+v", aLink)
	}
	// 6) Chat file kept with filename & reason.
	aFile := byID["chat_file:om_file_1:file_v3_1"]
	if aFile.Kind != recordingwire.ArtifactFile || aFile.Title != "trace.csv" || aFile.UnreadableReason == "" {
		t.Fatalf("file = %+v", aFile)
	}
	if docReads.Load() != 1 {
		t.Fatalf("docReads = %d, want 1 (deduplicated across polls)", docReads.Load())
	}
}

func TestSessionRecoveryKeepsArtifactsWithoutRefetching(t *testing.T) {
	var docReads, eventsHits atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.URL.Path == "/open-apis/bot/v3/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"open_id": "ou_bot"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting_id": "7000777"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		case r.URL.Path == "/open-apis/vc/v1/meetings/7000777":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"id": "7000777", "topic": "Recovered Sync", "status": 2}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			eventsHits.Add(1)
			// Replays the already-persisted share event after restart, then ends.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"events": []any{
						map[string]any{
							"event_type": "magic_share_started",
							"magic_share_started_items": []any{
								map[string]any{
									"share_id": "sh_existing",
									"share_doc": map[string]any{
										"title":      "Persisted Plan",
										"url":        srvURL + "/docx/doxcnSaved",
										"obj_type":   "docx",
										"file_token": "doxcnSaved",
									},
								},
							},
						},
						map[string]any{"event_type": "meeting_ended"},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/open-apis/docx/v1/documents/"):
			docReads.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"content": "should not be re-fetched"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	srvURL = srv.URL

	recID := RecordingID("7000777")
	capPort := newFakeCapturePort(false)
	capPort.actives[recID] = recordingwire.ActiveCapture{
		ID:            recordingwire.ID(recID),
		Revision:      2,
		StartedAt:     time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC),
		Title:         "Recovered Sync",
		Device:        recordingwire.DeviceLark,
		Transcription: recordingwire.TranscriptionDevice,
		Capture: recordingwire.MeetingCapture{
			Kind:      recordingwire.CaptureKindLark,
			MeetingID: "7000777",
			MeetingNo: "987654321",
			BotOpenID: "ou_bot",
			PageToken: "pt_before_restart",
		},
	}
	// Pre-populate persisted artifact from before restart.
	_, _, _ = capPort.UpsertArtifact(context.Background(), recID, recordingwire.ArtifactUpsert{
		ID:      "share:sh_existing",
		Kind:    recordingwire.ArtifactDoc,
		Source:  recordingwire.ArtifactSourceMagicShare,
		ShareID: "sh_existing",
		Title:   "Persisted Plan",
		URL:     srvURL + "/docx/doxcnSaved",
		Content: "Original plan body persisted before restart.",
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      feishubot.New("cli_test", "secret", srvURL),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_p2p",
		botOpenID:   "ou_bot",
		enabled:     true,
		cap:         capPort,
	}
	svc := NewService(host)
	svc.SetIntervals(10*time.Millisecond, 50*time.Millisecond)
	svc.Start(ctx)
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("Wait error: %v", err)
	}

	arts, err := capPort.Artifacts(ctx, recID)
	if err != nil {
		t.Fatalf("Artifacts error: %v", err)
	}
	if len(arts) != 1 || arts[0].Content != "Original plan body persisted before restart." {
		t.Fatalf("recovered artifacts = %+v, want 1 preserved artifact", arts)
	}
	if eventsHits.Load() == 0 {
		t.Fatalf("expected recovered session to poll events, got 0 hits")
	}
	if docReads.Load() != 0 {
		t.Fatalf("docReads = %d, want 0 (already persisted before restart)", docReads.Load())
	}
}
