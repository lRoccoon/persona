package feishubot

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/larkmeetingwire"
)

func TestBotEventsParsesExtendedShareAndChatMaterials(t *testing.T) {
	noBackoff(t)
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		okJSON(w, map[string]any{
			"code": 0,
			"data": map[string]any{
				"events": []any{
					map[string]any{
						"event_type": "magic_share_started",
						"magic_share_started_items": []any{
							map[string]any{
								"share_id":   "sh_perf",
								"start_time": "1730000100",
								"sharer":     map[string]any{"id": map[string]any{"open_id": "ou_alice"}, "user_name": "Alice"},
								"share_doc": map[string]any{
									"title":      "Q3 Performance Report",
									"url":        "https://docs.example.com/docx/doxcnPerf123",
									"obj_type":   "docx",
									"file_token": "doxcnPerf123",
								},
							},
						},
					},
					map[string]any{
						"event_type": "magic_share_ended",
						"magic_share_ended_items": []any{
							map[string]any{
								"share_id": "sh_perf",
								"end_time": "1730000400",
							},
						},
					},
					map[string]any{
						"event_type": "chat_received",
						"chat_received_items": []any{
							map[string]any{
								"item_id":      "om_reaction",
								"message_type": 3,
								"content":      "thumbs_up",
								"sender":       map[string]any{"open_id": "ou_bob", "user_name": "Bob"},
							},
							map[string]any{
								"item_id":      "om_img",
								"message_type": "image",
								"content":      `{"image_key":"img_v3_abc"}`,
								"create_time":  "1730000150000",
								"sender":       map[string]any{"open_id": "ou_bob", "user_name": "Bob"},
							},
							map[string]any{
								"item_id":      "om_file",
								"message_type": "file",
								"content":      `{"file_key":"file_v3_xyz","file_name":"benchmark.csv"}`,
								"create_time":  "1730000180000",
								"sender":       map[string]any{"open_id": "ou_carol", "user_name": "Carol"},
							},
							map[string]any{
								"item_id":      "om_post",
								"message_type": "post",
								"content":      `{"title":"Metrics","content":[[{"tag":"text","text":"See dashboard: "},{"tag":"a","text":"Latency","href":"https://example.com/dashboard?tab=p99"}]]}`,
								"create_time":  "1730000200000",
								"sender":       map[string]any{"open_id": "ou_alice", "user_name": "Alice"},
							},
						},
					},
				},
			},
		})
	})

	page, err := c.BotEvents(t.Context(), "7000123", "", 50)
	if err != nil {
		t.Fatalf("BotEvents error: %v", err)
	}
	if len(page.Shares) != 2 {
		t.Fatalf("shares = %+v, want 2", page.Shares)
	}
	started := page.Shares[0]
	if started.Action != larkmeetingwire.ShareStarted || started.ShareID != "sh_perf" ||
		started.Title != "Q3 Performance Report" || started.ObjType != "docx" ||
		started.FileToken != "doxcnPerf123" || started.SharedBy != "Alice" || started.TimeMs != 1730000100 {
		t.Fatalf("started share = %+v", started)
	}
	if ended := page.Shares[1]; ended.Action != larkmeetingwire.ShareEnded || ended.ShareID != "sh_perf" || ended.TimeMs != 1730000400 {
		t.Fatalf("ended share = %+v", ended)
	}

	if len(page.Chats) != 3 {
		t.Fatalf("chats = %+v, want 3 (reaction skipped)", page.Chats)
	}
	if page.Chats[0].ImageKey != "img_v3_abc" || page.Chats[0].MessageID != "om_img" || page.Chats[0].MsgType != "image" {
		t.Fatalf("chat[0] image = %+v", page.Chats[0])
	}
	if page.Chats[1].FileKey != "file_v3_xyz" || page.Chats[1].FileName != "benchmark.csv" || page.Chats[1].MsgType != "file" {
		t.Fatalf("chat[1] file = %+v", page.Chats[1])
	}
	if len(page.Chats[2].Links) != 1 || page.Chats[2].Links[0] != "https://example.com/dashboard?tab=p99" || !strings.Contains(page.Chats[2].Text, "Metrics") {
		t.Fatalf("chat[2] post = %+v", page.Chats[2])
	}
}

func TestReadSharedDocTypesAndGracefulDegradation(t *testing.T) {
	noBackoff(t)

	t.Run("docx readable", func(t *testing.T) {
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/docx/v1/documents/doxcn123":
				okJSON(w, map[string]any{"code": 0, "data": map[string]any{"document": map[string]any{"title": "Q3 Performance Report"}}})
			case "/open-apis/docx/v1/documents/doxcn123/raw_content":
				okJSON(w, map[string]any{"code": 0, "data": map[string]any{"content": "P99 latency dropped from 420ms to 190ms."}})
			default:
				http.NotFound(w, r)
			}
		})
		doc, err := c.ReadSharedDoc(t.Context(), "https://tenant.feishu.cn/docx/doxcn123", "", "")
		if err != nil {
			t.Fatalf("ReadSharedDoc error: %v", err)
		}
		if doc.Title != "Q3 Performance Report" || !strings.Contains(doc.Content, "420ms to 190ms") || doc.UnreadableReason != "" {
			t.Fatalf("doc = %+v", doc)
		}
	})

	t.Run("wiki resolves to docx", func(t *testing.T) {
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/wiki/v2/spaces/get_node":
				okJSON(w, map[string]any{"code": 0, "data": map[string]any{"node": map[string]any{
					"title": "Architecture Wiki", "obj_type": "docx", "obj_token": "doxcnResolved",
				}}})
			case "/open-apis/docx/v1/documents/doxcnResolved":
				okJSON(w, map[string]any{"code": 0, "data": map[string]any{"document": map[string]any{"title": "Architecture Wiki"}}})
			case "/open-apis/docx/v1/documents/doxcnResolved/raw_content":
				okJSON(w, map[string]any{"code": 0, "data": map[string]any{"content": "Service A writes to Queue B."}})
			default:
				http.NotFound(w, r)
			}
		})
		doc, err := c.ReadSharedDoc(t.Context(), "https://tenant.feishu.cn/wiki/wikcnNode1", "", "")
		if err != nil {
			t.Fatalf("ReadSharedDoc wiki error: %v", err)
		}
		if doc.ObjType != "docx" || doc.Token != "doxcnResolved" || doc.Title != "Architecture Wiki" || !strings.Contains(doc.Content, "Queue B") {
			t.Fatalf("wiki doc = %+v", doc)
		}
	})

	t.Run("sheet readable", func(t *testing.T) {
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/sheets/v3/spreadsheets/shtcn1":
				okJSON(w, map[string]any{"code": 0, "data": map[string]any{"spreadsheet": map[string]any{"title": "KPI Sheet"}}})
			case "/open-apis/sheets/v3/spreadsheets/shtcn1/sheets/query":
				okJSON(w, map[string]any{"code": 0, "data": map[string]any{"sheets": []any{map[string]any{"sheet_id": "s1", "title": "Summary", "resource_type": "sheet"}}}})
			case "/open-apis/sheets/v2/spreadsheets/shtcn1/values/s1!A1:T100":
				okJSON(w, map[string]any{"code": 0, "data": map[string]any{"valueRange": map[string]any{"values": [][]any{{"Metric", "Value"}, {"Throughput", "12k rps"}}}}})
			default:
				http.NotFound(w, r)
			}
		})
		doc, err := c.ReadSharedDoc(t.Context(), "https://tenant.larksuite.com/sheets/shtcn1", "", "")
		if err != nil {
			t.Fatalf("ReadSharedDoc sheet error: %v", err)
		}
		if doc.Title != "KPI Sheet" || !strings.Contains(doc.Content, "Throughput | 12k rps") {
			t.Fatalf("sheet doc = %+v", doc)
		}
	})

	t.Run("missing scope degrades cleanly without error", func(t *testing.T) {
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			okJSON(w, map[string]any{"code": 99991672, "msg": "Access denied. One of the following scopes is required: [docx:document:readonly]"})
		})
		doc, err := c.ReadSharedDoc(t.Context(), "https://tenant.feishu.cn/docx/doxcnNoScope", "", "")
		if err != nil {
			t.Fatalf("missing scope should not return error, got: %v", err)
		}
		if doc.Content != "" || !strings.Contains(doc.UnreadableReason, "docx:document:readonly") {
			t.Fatalf("doc = %+v, want missing scope reason", doc)
		}
	})

	t.Run("document permission denied degrades cleanly", func(t *testing.T) {
		c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			okJSON(w, map[string]any{"code": 1770032, "msg": "forbidden"})
		})
		doc, err := c.ReadSharedDoc(t.Context(), "https://tenant.feishu.cn/docx/doxcnPrivate", "", "")
		if err != nil {
			t.Fatalf("forbidden doc should not return error, got: %v", err)
		}
		if doc.Content != "" || !strings.Contains(doc.UnreadableReason, "does not have access") {
			t.Fatalf("doc = %+v, want access-denied reason", doc)
		}
	})

	t.Run("unsupported Feishu type and external URL", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.NotFound(w, r)
		}))
		t.Cleanup(srv.Close)
		c := New("cli_x", "secret", srv.URL)

		slides, err := c.ReadSharedDoc(t.Context(), "https://tenant.feishu.cn/slides/sldcn1", "", "")
		if err != nil || !strings.Contains(slides.UnreadableReason, "slides") {
			t.Fatalf("slides = %+v err=%v", slides, err)
		}
		ext, err := c.ReadSharedDoc(t.Context(), "https://example.com/public-notes", "", "")
		if err != nil || ext.ObjType != "" || ext.Content != "" || ext.UnreadableReason != "" {
			t.Fatalf("external = %+v err=%v", ext, err)
		}
		if hits.Load() != 0 {
			t.Fatalf("expected zero outbound HTTP requests for unsupported/external URLs, got %d", hits.Load())
		}
	})
}
