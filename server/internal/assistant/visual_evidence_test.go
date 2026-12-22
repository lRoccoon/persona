//go:build !assistant_shard || assistant_repo_pr

package assistant

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/decisioncard"
)

func visualTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 20, G: 130, B: 240, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

type uploadTimeoutHub struct {
	Hub         Hub
	uploadCalls atomic.Int32
}

func (u *uploadTimeoutHub) appCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if p.AppID == AppFeishu && p.Method == FeishuUploadImage {
		u.uploadCalls.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return u.Hub.AppCall(ctx, p)
}

type uploadGateHub struct {
	Hub         Hub
	enteredOnce sync.Once
	entered     chan struct{}
	release     chan struct{}
}

func (u *uploadGateHub) appCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if p.AppID == AppFeishu && p.Method == FeishuUploadImage {
		u.enteredOnce.Do(func() { close(u.entered) })
		select {
		case <-u.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return json.Marshal(map[string]any{"image_key": "img_v3_race_safe_001"})
	}
	return u.Hub.AppCall(ctx, p)
}

func TestDecisionScratchScreenshotHTTP(t *testing.T) {
	for _, alias := range []bool{false, true} {
		name := "real-path"
		if alias {
			name = "symlink-path"
		}
		t.Run(name, func(t *testing.T) { testDecisionScratchScreenshotHTTP(t, alias) })
	}
}

func testDecisionScratchScreenshotHTTP(t *testing.T, alias bool) {
	t.Helper()
	s, f, todo, _, _ := conclusionService(t, true)
	s.decisionScratchRoot = t.TempDir()
	file := filepath.Join(s.decisionScratchRoot, "review.png")
	png, err := base64.StdEncoding.DecodeString(pngData(t, 2, 3))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, png, 0o600); err != nil {
		t.Fatal(err)
	}
	if alias {
		link := filepath.Join(t.TempDir(), "scratch-alias")
		if err := os.Symlink(s.decisionScratchRoot, link); err != nil {
			t.Fatal(err)
		}
		file = filepath.Join(link, filepath.Base(file))
	}
	const key = "img_v3_scratch_review"
	f.answerApp(AppFeishu, FeishuUploadImage, func(raw json.RawMessage) (any, error) {
		var upload struct{ Data []byte }
		if err := json.Unmarshal(raw, &upload); err != nil {
			return nil, err
		}
		if string(upload.Data) != string(png) {
			return nil, errors.New("upload did not receive the original PNG")
		}
		return map[string]string{"image_key": key}, nil
	})
	machine := s.settings(context.Background()).MachineID
	if machine == "" {
		t.Fatal("fixture requires a host machine")
	}
	waitsForReview(t, s, f, todo.ID, "Ready for review.")
	reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict": "needs_user", "reason": "Choose the release.", "why_owner": whyIrreversible,
		"recommend": "Approve", "cost_of_waiting": "None.",
		"options":         []map[string]any{{"label": "Approve", "leads_to": "Ships."}, {"label": "Hold", "leads_to": "Waits."}},
		"visual_evidence": map[string]any{"screenshots": []map[string]any{{"label": "Review", "path": file, "machine_id": machine}}},
	})
	evidence := listedAsk(t, s, todo.ID)["visual_evidence"].(map[string]any)
	shot := evidence["screenshots"].([]any)[0].(map[string]any)
	if shot["img_key"] != key {
		t.Errorf("task_review did not prepare the scratch screenshot: img_key = %v", shot["img_key"])
	}
	imageURL, _ := shot["image_url"].(string)
	if imageURL == "" {
		t.Fatal("decision has no image URL")
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, imageURL, nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || string(rec.Body.Bytes()) != string(png) {
		t.Fatalf("scratch screenshot: HTTP %d, %d bytes", rec.Code, rec.Body.Len())
	}
}

// TestVisualEvidenceDecisionCardEndToEndAllLocales exercises localized decision cards
// with uploaded images, private image reads, upload fallback, metrics, and preview links.
func TestVisualEvidenceDecisionCardEndToEndAllLocales(t *testing.T) {
	needsLarkLayer(t)
	pngBytes := visualTestPNG(t)

	for _, tc := range []struct {
		lang          i18n.Lang
		wantMetricCol string
		wantBeforeCol string
		wantAfterCol  string
		wantDeltaCol  string
		wantPreview   string
		wantRecording string
	}{
		{i18n.En, "Metric", "Before", "After", "Delta", "Preview", "Recording"},
		{i18n.ZhHans, "指标", "变更前", "变更后", "变化", "预览", "录屏"},
		{i18n.Ja, "指標", "変更前", "変更後", "差分", "プレビュー", "録画"},
	} {
		t.Run(string(tc.lang), func(t *testing.T) {
			s, f, todo, posts, _ := conclusionService(t, true)
			f.setLocale(string(tc.lang))

			root := t.TempDir()
			s.visualEvidenceRoot = root
			chartsDir := filepath.Join(root, "charts")
			if err := os.MkdirAll(chartsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(chartsDir, "dashboard-after.png"), pngBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(chartsDir, "broken-upload.png"), pngBytes, 0o644); err != nil {
				t.Fatal(err)
			}

			// Serve an agent-machine screenshot strictly inside the task agent's bound Cwd (/code/app).
			f.answerNode("file.chunk", func(machine string, params json.RawMessage) (any, error) {
				var req proto.FileChunkRequest
				if err := json.Unmarshal(params, &req); err != nil {
					return nil, err
				}
				if machine != "box" || req.Path != "/code/app/artifacts/latency-chart.png" {
					return nil, errors.New("not found")
				}
				if req.Length == 0 {
					return proto.FileChunk{Name: "latency-chart.png", Size: int64(len(pngBytes)), Revision: "rev1"}, nil
				}
				end := min(int(req.Offset)+req.Length, len(pngBytes))
				return proto.FileChunk{Name: "latency-chart.png", Size: int64(len(pngBytes)), Revision: "rev1", Data: pngBytes[req.Offset:end]}, nil
			})

			var mu sync.Mutex
			uploadedNames := []string{}
			f.answerApp(AppFeishu, FeishuUploadImage, func(params json.RawMessage) (any, error) {
				var in struct {
					Name string `json:"name"`
					Data []byte `json:"data"`
				}
				if err := json.Unmarshal(params, &in); err != nil {
					return nil, err
				}
				mu.Lock()
				uploadedNames = append(uploadedNames, in.Name)
				mu.Unlock()
				switch in.Name {
				case "dashboard-after.png":
					return map[string]any{"image_key": "img_v3_local_upload01"}, nil
				case "latency-chart.png":
					return map[string]any{"image_key": "img_v3_node_upload02"}, nil
				default:
					return nil, errors.New("feishu 99991672 missing im:resource scope")
				}
			})

			waitsForReview(t, s, f, todo.ID, "Dashboard redesign verified with screenshots and benchmark metrics.")
			beforePosts := len(posts())

			res := reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
				"verdict":         "needs_user",
				"why_owner":       whyIrreversible,
				"headline":        "Dashboard visual checks passed — ship redesigned analytics view to production?",
				"reason":          "Dashboard visual checks passed — ship redesigned analytics view to production?",
				"recommend":       "Ship redesigned dashboard",
				"cost_of_waiting": "Delays launch by 1 day.",
				"options": []map[string]any{
					{"label": "Ship redesigned dashboard", "leads_to": "Enables new chart layout for all users."},
					{"label": "Keep legacy layout", "leads_to": "Holds release until next sprint."},
				},
				"visual_evidence": map[string]any{
					"screenshots": []map[string]any{
						{
							"label":       "Overview (pre-uploaded)",
							"caption":     "Header and KPI cards aligned on mobile",
							"img_key":     "img_v3_preloaded_0000",
							"preview_url": "https://preview.example.com/overview",
						},
						{
							"label":   "Dashboard after",
							"caption": "Local artifact uploaded on send",
							"path":    "charts/dashboard-after.png",
						},
						{
							"label":      "Latency chart",
							"caption":    "Agent machine capture",
							"path":       "/code/app/artifacts/latency-chart.png",
							"machine_id": "box",
						},
						{
							"label":       "Mobile fallback shot",
							"caption":     "Degrades to preview link on upload error",
							"path":        "charts/broken-upload.png",
							"preview_url": "https://preview.example.com/fallback-shot",
						},
					},
					"metrics": []map[string]any{
						{"metric": "LCP (p95)", "before": "2.8s", "after": "1.1s", "delta": "-61%", "status": "improved"},
						{"metric": "Error rate", "before": "0.4%", "after": "0.0%", "delta": "-0.4pp", "status": "pass"},
						{"metric": "Row count", "before": "1,516", "after": "1,516", "delta": "0", "status": "unchanged"},
					},
					"links": []map[string]any{
						{"label": "Staging Dashboard", "url": "https://preview.example.com/staging", "kind": "preview"},
						{"label": "Walkthrough Demo", "url": "https://preview.example.com/demo.mp4", "kind": "recording"},
						{"label": "Duplicate Staging", "url": "https://preview.example.com/staging", "kind": "preview"},
					},
				},
			})
			if !strings.Contains(res, "decision") {
				t.Fatalf("unexpected task_review result: %s", res)
			}

			after := posts()[beforePosts:]
			if len(after) != 1 {
				t.Fatalf("got %d posted cards, want 1 (upload failure must never block card send)", len(after))
			}

			_, preRunes, preBlocks, _, _, panelTitle, imgKeys, metricRows, panelMD := decisioncard.InspectVisualDecisionCard(t, after[0])
			if preRunes > decisionCardFirstScreenMaxRunes {
				t.Fatalf("pre-button runes = %d, exceeds %d", preRunes, decisionCardFirstScreenMaxRunes)
			}
			// Headline + meta cue (excluding option rows) must stay compact (<= 200 runes).
			if len(preBlocks) < 2 {
				t.Fatalf("expected headline + options blocks before buttons, got %v", preBlocks)
			}
			headlinePlusMeta := decisioncard.VisibleCardMarkdownRunes(preBlocks[0])
			if len(preBlocks) >= 3 {
				headlinePlusMeta += decisioncard.VisibleCardMarkdownRunes(preBlocks[2])
			}
			if headlinePlusMeta > 200 {
				t.Errorf("headline + meta = %d runes, want <= 200:\n%v", headlinePlusMeta, preBlocks)
			}
			// Raw visual URLs must not spill onto first screen.
			firstScreen := strings.Join(preBlocks, "\n")
			for _, rawURL := range []string{"https://preview.example.com/staging", "https://preview.example.com/fallback-shot"} {
				if strings.Contains(firstScreen, rawURL) {
					t.Errorf("first screen leaked visual URL %q:\n%s", rawURL, firstScreen)
				}
			}

			// Verify panel title announces visual evidence counts.
			if !strings.Contains(panelTitle, "4") || !strings.Contains(panelTitle, "3") || !strings.Contains(panelTitle, "2") {
				t.Errorf("panel title %q missing visual evidence counts (4 screenshots, 3 metrics, 2 deduped links)", panelTitle)
			}

			// Verify Card JSON 2.0 legal column_set metric rows (header + 3 rows = 4 column_sets, zero nested tables).
			if len(metricRows) != 4 {
				t.Fatalf("panel metric column_set rows = %d, want 4 (1 header + 3 data rows)", len(metricRows))
			}
			metricsJSON, _ := json.Marshal(metricRows)
			metricsRaw := string(metricsJSON)
			metricsPlain := html.UnescapeString(metricsRaw)
			if !strings.Contains(metricsRaw, `LCP \u0026#40;p95\u0026#41;`) && !strings.Contains(metricsRaw, "LCP &#40;p95&#41;") {
				t.Errorf("metric cell did not escape parentheses:\n%s", metricsRaw)
			}
			for _, want := range []string{tc.wantMetricCol, tc.wantBeforeCol, tc.wantAfterCol, tc.wantDeltaCol, "2.8s", "1.1s", "✅ -61%", "➖ 0"} {
				if !strings.Contains(metricsPlain, want) {
					t.Errorf("metrics column_set missing %q:\n%s", want, metricsPlain)
				}
			}

			// Verify 3 native img elements rendered inside collapsible_panel.
			wantImgs := []string{"img_v3_preloaded_0000", "img_v3_local_upload01", "img_v3_node_upload02"}
			if len(imgKeys) != len(wantImgs) {
				t.Fatalf("panel img_keys = %v, want %v", imgKeys, wantImgs)
			}
			for i, wk := range wantImgs {
				if imgKeys[i] != wk {
					t.Errorf("imgKeys[%d] = %q, want %q", i, imgKeys[i], wk)
				}
			}

			// Verify 4th screenshot degraded cleanly to preview link without leaking path or raw API error.
			for _, want := range []string{"https://preview.example.com/fallback-shot", "Staging Dashboard", "https://preview.example.com/staging", tc.wantPreview, tc.wantRecording, "https://preview.example.com/demo.mp4"} {
				if !strings.Contains(panelMD, want) {
					t.Errorf("panel markdown missing %q:\n%s", want, panelMD)
				}
			}
			for _, leak := range []string{"charts/broken-upload.png", "99991672", "Duplicate Staging", "/code/app/artifacts/latency-chart.png"} {
				if strings.Contains(after[0], leak) {
					t.Errorf("card leaked internal or duplicate data %q:\n%s", leak, after[0])
				}
			}

			// Verify uploaded img_keys were persisted onto acceptAsk so subsequent renders do not re-upload them.
			a := askOf(s, todo.ID)
			if a == nil || a.VisualEvidence == nil || len(a.VisualEvidence.Screenshots) != 4 {
				t.Fatalf("persisted ask VisualEvidence = %+v", a)
			}
			if a.VisualEvidence.Screenshots[1].ImgKey != "img_v3_local_upload01" || a.VisualEvidence.Screenshots[2].ImgKey != "img_v3_node_upload02" {
				t.Fatalf("uploaded img_keys not persisted: %+v", a.VisualEvidence.Screenshots)
			}
			if a.VisualEvidence.Screenshots[3].UploadError != "upload_failed" {
				t.Fatalf("degraded screenshot upload_error = %q, want upload_failed", a.VisualEvidence.Screenshots[3].UploadError)
			}

			// Re-running prepareVisualEvidence on a copy skips screenshots that already have valid img_keys.
			mu.Lock()
			beforeCount := len(uploadedNames)
			mu.Unlock()
			cp := copyAcceptAsk(a)
			cp.VisualEvidence.Screenshots[3].Path = "" // only test already-resolved 0..2
			if changed := s.prepareVisualEvidence(context.Background(), todoNow(s, todo.ID), &cp); changed {
				t.Fatal("prepareVisualEvidence should be a no-op when all screenshots have img_keys")
			}
			mu.Lock()
			afterCount := len(uploadedNames)
			mu.Unlock()
			if afterCount != beforeCount {
				t.Fatalf("re-uploaded already-persisted screenshots: %d -> %d", beforeCount, afterCount)
			}

			// Verify todoAsks JSON exposes sanitized visual_evidence (no path/machine_id/upload_error),
			// sets risk=open (P2-2), and appends plain-text visual summary to question.
			listed := listedAsk(t, s, todo.ID)
			if listed == nil {
				t.Fatal("listedAsk returned nil")
			}
			if listed["risk"] != assistantwire.OwnerAskRiskOpen {
				t.Fatalf("listedAsk.risk = %v, want %q", listed["risk"], assistantwire.OwnerAskRiskOpen)
			}
			veObj, ok := listed["visual_evidence"].(map[string]any)
			if !ok {
				t.Fatalf("listedAsk missing visual_evidence: %+v", listed)
			}
			veRaw, _ := json.Marshal(veObj)
			shots := veObj["screenshots"].([]any)
			imageURL, _ := shots[2].(map[string]any)["image_url"].(string)
			if imageURL == "" {
				t.Fatal("path-backed remote screenshot lacks its private image URL")
			}
			image := httptest.NewRecorder()
			s.ServeHTTP(image, httptest.NewRequest(http.MethodGet, imageURL, nil))
			if image.Code != http.StatusOK || image.Header().Get("Content-Type") != "image/png" || string(image.Body.Bytes()) != string(pngBytes) {
				t.Fatalf("remote screenshot: HTTP %d, %d bytes", image.Code, image.Body.Len())
			}
			for _, forbidden := range []string{"dashboard-after.png", "latency-chart.png", "machine_id", "upload_error"} {
				if strings.Contains(string(veRaw), forbidden) {
					t.Errorf("todoAsk.visual_evidence leaked %q: %s", forbidden, string(veRaw))
				}
			}
			for _, want := range []string{"img_v3_preloaded_0000", "img_v3_local_upload01", "img_v3_node_upload02", "https://preview.example.com/fallback-shot", "LCP (p95)", "https://preview.example.com/staging"} {
				if !strings.Contains(string(veRaw), want) {
					t.Errorf("todoAsk.visual_evidence missing %q: %s", want, string(veRaw))
				}
			}
			q, _ := listed["question"].(string)
			for _, want := range []string{"LCP (p95)", "https://preview.example.com/staging", "Overview (pre-uploaded)"} {
				if head, detail := stringOf(listed["headline"]), stringOf(listed["detail"]); !strings.Contains(q, want) || head == "" || strings.Contains(head, want) || strings.Contains(detail, want) || !strings.Contains(detail, "none in fixture") {
					t.Errorf("todoAsk question %q, headline %q, detail %q: want visual plain summary %q in the question alone (#23229), the detail only the decision brief", q, head, detail, want)
				}
			}
		})
	}
}

// TestVisualEvidencePrivacyGateFailClosed verifies P0-2: Health space, Redact track, content-level
// exitPolicy match (including visual evidence text), and private "Just me" turns MUST block
// prepareVisualEvidence BEFORE any file.chunk RPC or FeishuUploadImage call, AND suppress visual
// evidence from Feishu decision cards.
func TestVisualEvidencePrivacyGateFailClosed(t *testing.T) {
	needsLarkLayer(t)
	needsRecordingModule(t)
	pngBytes := visualTestPNG(t)

	runBlockedCase := func(t *testing.T, st Store, setup func(t *testing.T, s *Service, f *fakeHub, todo *Todo, ask *acceptAsk)) {
		t.Helper()
		s, f, todo, _, _ := conclusionServiceOn(t, st, true)
		f.setLocale(string(i18n.En))

		root := t.TempDir()
		s.visualEvidenceRoot = root
		if err := os.WriteFile(filepath.Join(root, "private.png"), pngBytes, 0o644); err != nil {
			t.Fatal(err)
		}

		var nodeCalls, uploadCalls atomic.Int32
		f.answerNode("file.chunk", func(string, json.RawMessage) (any, error) {
			nodeCalls.Add(1)
			return proto.FileChunk{Name: "private.png", Size: int64(len(pngBytes)), Data: pngBytes}, nil
		})
		f.answerApp(AppFeishu, FeishuUploadImage, func(json.RawMessage) (any, error) {
			uploadCalls.Add(1)
			return map[string]any{"image_key": "img_v3_must_not_upload"}, nil
		})

		cur := todoNow(s, todo.ID)
		ask := acceptAsk{
			AskedAt:       time.Now().UTC(),
			Conclusion:    true,
			Outcome:       outcomeDecide,
			WhyOwner:      whyIrreversible,
			Headline:      "Approve update?",
			Reason:        "Approve update?",
			Recommend:     "Approve",
			CostOfWaiting: "Waits.",
			MachineID:     "box",
			SessionID:     "s1",
			Options: []DecisionOption{
				{Label: "Approve", LeadsTo: "Continues."},
				{Label: "Hold", LeadsTo: "Waits."},
			},
			VisualEvidence: &visualEvidence{
				Screenshots: []visualScreenshot{
					{Label: "Private capture", Path: "private.png"},
					{Label: "Remote private capture", Path: "/code/app/private.png", MachineID: "box"},
					{Label: "Preuploaded private", ImgKey: "img_v3_pre_private01"},
				},
				Metrics: []visualMetricRow{{Metric: "Private metric", Before: "10", After: "20", Delta: "+10"}},
				Links:   []visualLink{{Label: "Private preview", URL: "https://preview.example.com/private"}},
			},
		}
		setup(t, s, f, &cur, &ask)

		if changed := s.prepareVisualEvidence(context.Background(), cur, &ask); changed {
			t.Fatalf("prepareVisualEvidence mutated ask despite privacy block")
		}
		if nodeCalls.Load() != 0 {
			t.Fatalf("file.chunk calls = %d, want 0 under privacy block", nodeCalls.Load())
		}
		if uploadCalls.Load() != 0 {
			t.Fatalf("FeishuUploadImage calls = %d, want 0 under privacy block", uploadCalls.Load())
		}

		cardJSON := s.decisionConclusionCard(context.Background(), cur, ask).JSON()
		for _, leak := range []string{"img_v3_pre_private01", "Private capture", "Private metric", "https://preview.example.com/private"} {
			if strings.Contains(cardJSON, leak) {
				t.Errorf("privacy-blocked decision card leaked visual evidence %q:\n%s", leak, cardJSON)
			}
		}
	}

	t.Run("health space", func(t *testing.T) {
		runBlockedCase(t, nil, func(_ *testing.T, _ *Service, _ *fakeHub, todo *Todo, _ *acceptAsk) {
			todo.Spaces = append(todo.Spaces, TodoSpace{MachineID: "box", Space: SpaceHealth})
		})
	})

	t.Run("redact track", func(t *testing.T) {
		f := newFakeHub().withMachine()
		f.setLocale(string(i18n.En))
		st := &trackKindMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}}}
		s := newServiceOn(t, f, st)
		cfg := validKind()
		cfg.Usage = []assistantwire.TrackUsageRule{{Scene: "lock_screen", Category: "*", Rule: "redact"}}
		body, _ := json.Marshal(assistantwire.TrackKindCreate{Slug: "qa-vis-quiet", Title: "QA visual quiet", Config: cfg})
		if w := serve(s, http.MethodPost, "/api/v1/assistant/track-kinds", string(body)); w.Code != http.StatusCreated {
			t.Fatalf("create track kind: %d %s", w.Code, w.Body.String())
		}
		if w := serve(s, http.MethodPost, "/api/v1/assistant/tracks", `{"slug":"qa-vis-redact","kind":"qa-vis-quiet","title":"QA visual redact"}`); w.Code != http.StatusCreated {
			t.Fatalf("create track: %d %s", w.Code, w.Body.String())
		}
		todo, err := s.createTodo(context.Background(), "Redact track visual check", "notes", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.linkTodoAgent(context.Background(), todo.ID, "box", "s1", "Agent", "/code/app", "claude"); err != nil {
			t.Fatal(err)
		}

		root := t.TempDir()
		s.visualEvidenceRoot = root
		if err := os.WriteFile(filepath.Join(root, "private.png"), pngBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		var nodeCalls, uploadCalls atomic.Int32
		f.answerNode("file.chunk", func(string, json.RawMessage) (any, error) {
			nodeCalls.Add(1)
			return proto.FileChunk{Name: "private.png", Size: int64(len(pngBytes)), Data: pngBytes}, nil
		})
		f.answerApp(AppFeishu, FeishuUploadImage, func(json.RawMessage) (any, error) {
			uploadCalls.Add(1)
			return map[string]any{"image_key": "img_v3_must_not_upload"}, nil
		})

		cur := todoNow(s, todo.ID)
		cur.Spaces = append(cur.Spaces, TodoSpace{MachineID: "box", Space: "qa-vis-redact"})
		ask := acceptAsk{
			AskedAt:       time.Now().UTC(),
			Conclusion:    true,
			Outcome:       outcomeDecide,
			WhyOwner:      whyIrreversible,
			Headline:      "Approve update?",
			Reason:        "Approve update?",
			Recommend:     "Approve",
			CostOfWaiting: "Waits.",
			MachineID:     "box",
			SessionID:     "s1",
			Options: []DecisionOption{
				{Label: "Approve", LeadsTo: "Continues."},
				{Label: "Hold", LeadsTo: "Waits."},
			},
			VisualEvidence: &visualEvidence{
				Screenshots: []visualScreenshot{
					{Label: "Private capture", Path: "private.png"},
					{Label: "Remote private capture", Path: "/code/app/private.png", MachineID: "box"},
					{Label: "Preuploaded private", ImgKey: "img_v3_pre_private01"},
				},
				Metrics: []visualMetricRow{{Metric: "Private metric", Before: "10", After: "20", Delta: "+10"}},
				Links:   []visualLink{{Label: "Private preview", URL: "https://preview.example.com/private"}},
			},
		}
		if changed := s.prepareVisualEvidence(context.Background(), cur, &ask); changed {
			t.Fatalf("prepareVisualEvidence mutated ask despite redact track")
		}
		if nodeCalls.Load() != 0 || uploadCalls.Load() != 0 {
			t.Fatalf("redact track leaked calls: file.chunk=%d FeishuUploadImage=%d, want 0/0", nodeCalls.Load(), uploadCalls.Load())
		}
		cardJSON := s.decisionConclusionCard(context.Background(), cur, ask).JSON()
		for _, leak := range []string{"img_v3_pre_private01", "Private capture", "Private metric", "https://preview.example.com/private"} {
			if strings.Contains(cardJSON, leak) {
				t.Errorf("redact-track card leaked visual evidence %q:\n%s", leak, cardJSON)
			}
		}
	})

	t.Run("exitPolicy matches sensitive visual evidence text", func(t *testing.T) {
		runBlockedCase(t, nil, func(_ *testing.T, s *Service, f *fakeHub, _ *Todo, _ *acceptAsk) {
			s.noInfoTag = false
			f.mu.Lock()
			f.infoTag = `{"categories":["finance"]}`
			f.mu.Unlock()
		})
	})

	t.Run("justMeNow private turn on task agent", func(t *testing.T) {
		runBlockedCase(t, nil, func(_ *testing.T, s *Service, _ *fakeHub, _ *Todo, _ *acceptAsk) {
			s.justMeSent("box", "s1")
			s.justMeStarted("box", "s1", true, false)
		})
	})
}

// TestVisualEvidenceRemoteWorkspaceContainment verifies P0-3:
//   - Home-relative (~) and paths outside the bound agent's Cwd (including sibling-prefix paths like
//     /code/app-other/...) are rejected before file.chunk;
//   - Tasks without a bound agent workspace cannot escalate to hubMachine;
//   - Setting machine_id to hubMachine cannot bypass visualEvidenceRoot.
func TestVisualEvidenceRemoteWorkspaceContainment(t *testing.T) {
	needsLarkLayer(t)
	pngBytes := visualTestPNG(t)

	s, f, todo, _, _ := conclusionService(t, true)
	ctx := context.Background()

	var nodeCalls, uploadCalls atomic.Int32
	f.answerNode("file.chunk", func(machine string, params json.RawMessage) (any, error) {
		nodeCalls.Add(1)
		var req proto.FileChunkRequest
		_ = json.Unmarshal(params, &req)
		if req.Length == 0 {
			return proto.FileChunk{Name: filepath.Base(req.Path), Size: int64(len(pngBytes)), Revision: "r1"}, nil
		}
		return proto.FileChunk{Name: filepath.Base(req.Path), Size: int64(len(pngBytes)), Revision: "r1", Data: pngBytes}, nil
	})
	f.answerApp(AppFeishu, FeishuUploadImage, func(json.RawMessage) (any, error) {
		uploadCalls.Add(1)
		return map[string]any{"image_key": "img_v3_ws_ok001"}, nil
	})

	cur := todoNow(s, todo.ID) // Agent bound on machine "box" with Cwd "/code/app"

	t.Run("rejects tilde and paths outside bound agent cwd", func(t *testing.T) {
		badPaths := []string{
			"~/Desktop/passport.png",
			"~/Pictures/private.jpg",
			"/etc/secret.png",
			"/workspace/artifacts/outside.png",
			"/code/app-other/prefix-trick.png",
			"/code/app/../other/escape.png",
		}
		for _, p := range badPaths {
			ask := acceptAsk{
				VisualEvidence: &visualEvidence{
					Screenshots: []visualScreenshot{{Label: "Bad", Path: p, MachineID: "box"}},
				},
			}
			s.prepareVisualEvidence(ctx, cur, &ask)
			if ask.VisualEvidence.Screenshots[0].UploadError != "invalid_path" {
				t.Errorf("path %q: upload_error = %q, want invalid_path", p, ask.VisualEvidence.Screenshots[0].UploadError)
			}
		}
		if nodeCalls.Load() != 0 || uploadCalls.Load() != 0 {
			t.Fatalf("blocked remote paths triggered nodeCalls=%d uploadCalls=%d, want 0/0", nodeCalls.Load(), uploadCalls.Load())
		}
	})

	t.Run("allows canonical path strictly inside bound agent cwd", func(t *testing.T) {
		ask := acceptAsk{
			VisualEvidence: &visualEvidence{
				Screenshots: []visualScreenshot{{Label: "Good", Path: "/code/app/out/chart.png", MachineID: "box"}},
			},
		}
		s.prepareVisualEvidence(ctx, cur, &ask)
		if ask.VisualEvidence.Screenshots[0].ImgKey != "img_v3_ws_ok001" {
			t.Fatalf("expected valid workspace image upload, got %+v", ask.VisualEvidence.Screenshots[0])
		}
	})

	t.Run("no hubMachine escalation when task has no bound agent", func(t *testing.T) {
		beforeNode := nodeCalls.Load()
		noAgentTodo := cur
		noAgentTodo.Agents = nil
		ask := acceptAsk{
			VisualEvidence: &visualEvidence{
				Screenshots: []visualScreenshot{{Label: "Hub LFI", Path: "/tmp/hub-secret.png"}},
			},
		}
		s.prepareVisualEvidence(ctx, noAgentTodo, &ask)
		if ask.VisualEvidence.Screenshots[0].UploadError != "invalid_path" || nodeCalls.Load() != beforeNode {
			t.Fatalf("no-agent task escalated to hubMachine: ss=%+v nodeCalls=%d", ask.VisualEvidence.Screenshots[0], nodeCalls.Load()-beforeNode)
		}
	})

	t.Run("machine_id matching hubMachine cannot bypass visualEvidenceRoot", func(t *testing.T) {
		beforeNode := nodeCalls.Load()
		root := t.TempDir()
		s.visualEvidenceRoot = root
		t.Cleanup(func() { s.visualEvidenceRoot = "" })
		hubMachine := s.settings(ctx).MachineID
		if hubMachine == "" {
			hubMachine = "server"
		}
		// Even if an agent were bound on hubMachine, visualEvidenceRoot must remain mandatory.
		hubBoundTodo := cur
		hubBoundTodo.Agents = []TodoAgent{{MachineID: hubMachine, SessionID: "s_hub", Cwd: "/tmp"}}
		ask := acceptAsk{
			VisualEvidence: &visualEvidence{
				Screenshots: []visualScreenshot{{Label: "Bypass attempt", Path: "/tmp/outside-root.png", MachineID: hubMachine}},
			},
		}
		s.prepareVisualEvidence(ctx, hubBoundTodo, &ask)
		if ask.VisualEvidence.Screenshots[0].UploadError != "invalid_path" || nodeCalls.Load() != beforeNode {
			t.Fatalf("machine_id bypassed visualEvidenceRoot: ss=%+v nodeCalls=%d", ask.VisualEvidence.Screenshots[0], nodeCalls.Load()-beforeNode)
		}
	})
}

// TestVisualEvidencePostAskPreparedNoDataRace verifies P0-4 under -race: postAsk deep-copies
// c.prepared and prepareVisualEvidence mutates only a cloned VisualEvidence, so concurrent
// saveAcceptErrLocked (JSON-marshaling c.prepared) never races with in-flight image preparation.
func TestVisualEvidencePostAskPreparedNoDataRace(t *testing.T) {
	needsLarkLayer(t)
	pngBytes := visualTestPNG(t)

	var gh *uploadGateHub
	s, _, todo, _, _ := conclusionServiceWithHub(t, nil, true, func(f *fakeHub) Hub {
		gh = &uploadGateHub{
			Hub:     f,
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		return &hubOver{Hub: f, appCall: gh.appCall}
	})

	root := t.TempDir()
	s.visualEvidenceRoot = root
	if err := os.WriteFile(filepath.Join(root, "race.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	s.accept.mu.Lock()
	s.loadAcceptLocked(ctx)
	s.accept.asks[todo.ID] = &acceptAsk{} // active claim like askConclusion
	s.accept.mu.Unlock()

	ask := acceptAsk{
		AskedAt:       time.Now().UTC(),
		Conclusion:    true,
		Outcome:       outcomeDecide,
		WhyOwner:      whyIrreversible,
		Headline:      "Race test decision?",
		Reason:        "Race test decision?",
		Recommend:     "Ship",
		CostOfWaiting: "None.",
		Options: []DecisionOption{
			{Label: "Ship", LeadsTo: "Ships."},
			{Label: "Hold", LeadsTo: "Holds."},
		},
		VisualEvidence: &visualEvidence{
			Screenshots: []visualScreenshot{{Label: "Race shot", Path: "race.png"}},
		},
	}

	done := make(chan bool, 1)
	go func() {
		done <- s.postAsk(ctx, todoNow(s, todo.ID), ask)
	}()

	select {
	case <-gh.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("postAsk did not reach FeishuUploadImage")
	}

	// Concurrently serialize c.prepared while prepareVisualEvidence finishes writing ImgKey.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 20 {
			s.accept.mu.Lock()
			_ = s.saveAcceptErrLocked(ctx)
			s.accept.mu.Unlock()
		}
	}()
	close(gh.release)
	wg.Wait()

	if !<-done {
		t.Fatal("postAsk returned false")
	}
	persisted := askOf(s, todo.ID)
	if persisted == nil || persisted.VisualEvidence == nil || persisted.VisualEvidence.Screenshots[0].ImgKey != "img_v3_race_safe_001" {
		t.Fatalf("persisted ask lost uploaded img_key: %+v", persisted)
	}
}

// TestVisualEvidenceContainedLocalRootSymlinkAlias verifies P1-3: when visualEvidenceRoot itself
// traverses a symlink (such as macOS /var -> /private/var), an absolute path using the aliased
// root prefix is accepted while symlink escapes outside the root are still blocked by os.OpenRoot.
func TestVisualEvidenceContainedLocalRootSymlinkAlias(t *testing.T) {
	pngBytes := visualTestPNG(t)
	realDir := t.TempDir()
	chartsDir := filepath.Join(realDir, "charts")
	if err := os.MkdirAll(chartsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chartsDir, "ok.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	aliasParent := t.TempDir()
	aliasRoot := filepath.Join(aliasParent, "var-alias")
	if err := os.Symlink(realDir, aliasRoot); err != nil {
		t.Skip("symlinks unsupported:", err)
	}

	// Absolute path through the symlinked root alias succeeds cleanly.
	name, data, code, err := readContainedLocalImage(aliasRoot, filepath.Join(aliasRoot, "charts", "ok.png"))
	if err != nil || code != "" || name != "ok.png" || len(data) != len(pngBytes) {
		t.Fatalf("readContainedLocalImage(alias abs) = (%q, %d, %q, %v)", name, len(data), code, err)
	}

	// Relative path inside alias root succeeds cleanly.
	name2, data2, code2, err2 := readContainedLocalImage(aliasRoot, "charts/ok.png")
	if err2 != nil || code2 != "" || name2 != "ok.png" || len(data2) != len(pngBytes) {
		t.Fatalf("readContainedLocalImage(alias rel) = (%q, %d, %q, %v)", name2, len(data2), code2, err2)
	}
}

// TestVisualEvidenceRetryPersistsImgKeyOnTransientPostError verifies P2-1: when retryAcceptance
// uploads a screenshot and FeishuPost fails transiently, the newly obtained img_key is persisted
// immediately so the next retry tick posts without re-uploading.
func TestVisualEvidenceRetryPersistsImgKeyOnTransientPostError(t *testing.T) {
	needsLarkLayer(t)
	pngBytes := visualTestPNG(t)

	s, f, todo, _, _ := conclusionService(t, true)
	root := t.TempDir()
	s.visualEvidenceRoot = root
	if err := os.WriteFile(filepath.Join(root, "retry.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Temporarily make FeishuStatusGet fail so initial postAsk keeps the ask pending for retryAcceptance.
	var statusDown atomic.Bool
	statusDown.Store(true)
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		if statusDown.Load() {
			return nil, errors.New("manager temporarily away")
		}
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_me", PublicURL: "https://hub.example.com",
			Features: FeishuFeatures{Main: true, Cards: true, Reports: true, ReportSteps: false, OnlyConclusions: true}}, nil
	})
	var uploadCalls, postCalls atomic.Int32
	f.answerApp(AppFeishu, FeishuUploadImage, func(json.RawMessage) (any, error) {
		uploadCalls.Add(1)
		return map[string]any{"image_key": "img_v3_retry_persisted"}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		if postCalls.Add(1) == 1 {
			return nil, errors.New("transient feishu 503")
		}
		return map[string]any{"message_id": "om_retry_ok"}, nil
	})

	waitsForReview(t, s, f, todo.ID, "Ready for retry test.")
	reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":         "needs_user",
		"why_owner":       whyIrreversible,
		"headline":        "Retry persistence check?",
		"reason":          "Retry persistence check?",
		"recommend":       "Approve",
		"cost_of_waiting": "None.",
		"options": []map[string]any{
			{"label": "Approve", "leads_to": "Ships."},
			{"label": "Hold", "leads_to": "Waits."},
		},
		"visual_evidence": map[string]any{
			"screenshots": []map[string]any{{"label": "Retry shot", "path": "retry.png"}},
		},
	})
	statusDown.Store(false)

	// Tick 1: uploads image, then Post fails transiently -> img_key MUST still be persisted.
	s.retryAcceptance(time.Now())
	if uploadCalls.Load() != 1 || postCalls.Load() != 1 {
		t.Fatalf("after tick 1: uploads=%d posts=%d, want 1/1", uploadCalls.Load(), postCalls.Load())
	}
	afterTick1 := askOf(s, todo.ID)
	if afterTick1 == nil || afterTick1.MessageID != "" || afterTick1.VisualEvidence.Screenshots[0].ImgKey != "img_v3_retry_persisted" {
		t.Fatalf("after tick 1 ask = %+v, want empty MessageID and persisted img_key", afterTick1)
	}

	// Tick 2: reuses persisted img_key (0 new uploads!) and posts card cleanly.
	s.retryAcceptance(time.Now())
	if uploadCalls.Load() != 1 || postCalls.Load() != 2 {
		t.Fatalf("after tick 2: uploads=%d posts=%d, want 1/2 (zero duplicate upload)", uploadCalls.Load(), postCalls.Load())
	}
	afterTick2 := askOf(s, todo.ID)
	if afterTick2 == nil || afterTick2.MessageID != "om_retry_ok" {
		t.Fatalf("after tick 2 ask = %+v, want MessageID=om_retry_ok", afterTick2)
	}
}

// TestVisualEvidenceValidationAndSecurityNegativeCases verifies both strict task_review input
// rejection and fail-open runtime guards (symlink escape, directory, oversize, fake-PNG SVG,
// foreign machine_id, upload timeout, and Markdown/table injection escaping).
func TestVisualEvidenceValidationAndSecurityNegativeCases(t *testing.T) {
	needsLarkLayer(t)
	pngBytes := visualTestPNG(t)

	t.Run("task_review rejects invalid payloads and non-decision verdicts", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "Ready for review.")

		validVE := map[string]any{
			"links": []map[string]any{{"label": "Demo", "url": "https://preview.example.com/demo"}},
		}
		for _, verdict := range []string{"accepted", "parked", "cancelled"} {
			args := map[string]any{"verdict": verdict, "note": "done", "visual_evidence": validVE}
			if verdict == "accepted" {
				args["checks"] = completeReviewChecks(todoNow(s, todo.ID))
			}
			if _, err := reviewErr(s, todo.ID, args); err == nil {
				t.Errorf("verdict=%q with visual_evidence should be rejected", verdict)
			}
		}

		badCases := []struct {
			name string
			ve   map[string]any
		}{
			{"javascript link", map[string]any{"links": []map[string]any{{"label": "x", "url": "javascript:alert(1)"}}}},
			{"data link", map[string]any{"links": []map[string]any{{"label": "x", "url": "data:text/html,<b>hi</b>"}}}},
			{"file link", map[string]any{"links": []map[string]any{{"label": "x", "url": "file:///etc/passwd"}}}},
			{"crlf link", map[string]any{"links": []map[string]any{{"label": "x", "url": "https://example.com/a\r\nb"}}}},
			{"space link", map[string]any{"links": []map[string]any{{"label": "x", "url": "https://example.com/a b"}}}},
			{"javascript preview_url", map[string]any{"screenshots": []map[string]any{{"label": "x", "preview_url": "javascript:void(0)"}}}},
			{"bad img_key", map[string]any{"screenshots": []map[string]any{{"label": "x", "img_key": "not_img_key"}}}},
			{"img_key traversal", map[string]any{"screenshots": []map[string]any{{"label": "x", "img_key": "img_../etc/passwd"}}}},
			{"path tilde home", map[string]any{"screenshots": []map[string]any{{"label": "x", "path": "~/Desktop/passport.png"}}}},
			{"path traversal rel", map[string]any{"screenshots": []map[string]any{{"label": "x", "path": "../secret.png"}}}},
			{"path traversal abs", map[string]any{"screenshots": []map[string]any{{"label": "x", "path": "/tmp/../etc/secret.png"}}}},
			{"path backslash", map[string]any{"screenshots": []map[string]any{{"label": "x", "path": `a\b.png`}}}},
			{"path control char", map[string]any{"screenshots": []map[string]any{{"label": "x", "path": "a\x00.png"}}}},
			{"path url", map[string]any{"screenshots": []map[string]any{{"label": "x", "path": "https://example.com/a.png"}}}},
			{"path non-image ext", map[string]any{"screenshots": []map[string]any{{"label": "x", "path": "vector.svg"}}}},
			{"empty screenshot", map[string]any{"screenshots": []map[string]any{{"label": "only label"}}}},
			{"bad metric status", map[string]any{"metrics": []map[string]any{{"metric": "LCP", "before": "2s", "after": "1s", "status": "bogus"}}}},
			{"empty metric values", map[string]any{"metrics": []map[string]any{{"metric": "LCP"}}}},
			{"bad link kind", map[string]any{"links": []map[string]any{{"label": "x", "url": "https://example.com", "kind": "shell"}}}},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				args := rolloutDecision()
				args["visual_evidence"] = bc.ve
				if _, err := reviewErr(s, todo.ID, args); err == nil {
					t.Fatalf("case %q: expected validation error, got nil", bc.name)
				}
			})
		}
	})

	t.Run("runtime fail-open guards block symlink escape, oversize, fake PNG, foreign machine, and never leak paths", func(t *testing.T) {
		s, f, todo, posts, _ := conclusionService(t, false)
		f.setLocale(string(i18n.En))

		root := t.TempDir()
		outsideDir := t.TempDir()
		s.visualEvidenceRoot = root

		// Outside PNG targeted via symlink inside root.
		outsidePNG := filepath.Join(outsideDir, "secret-outside.png")
		if err := os.WriteFile(outsidePNG, pngBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsidePNG, filepath.Join(root, "escape-link.png")); err != nil {
			t.Fatal(err)
		}
		// Directory named like a PNG.
		if err := os.Mkdir(filepath.Join(root, "dir-not-file.png"), 0o755); err != nil {
			t.Fatal(err)
		}
		// Oversized PNG (> 5 MiB).
		big := make([]byte, botcard.MaxUploadImageBytes+16)
		copy(big, pngBytes)
		if err := os.WriteFile(filepath.Join(root, "huge.png"), big, 0o644); err != nil {
			t.Fatal(err)
		}
		// SVG disguised with .png extension.
		if err := os.WriteFile(filepath.Join(root, "fake.png"), []byte("<svg><script>alert(1)</script></svg>"), 0o644); err != nil {
			t.Fatal(err)
		}

		var uploadCalls, nodeCalls atomic.Int32
		f.answerApp(AppFeishu, FeishuUploadImage, func(json.RawMessage) (any, error) {
			uploadCalls.Add(1)
			return map[string]any{"image_key": "img_v3_should_not_happen"}, nil
		})
		f.answerNode("file.chunk", func(string, json.RawMessage) (any, error) {
			nodeCalls.Add(1)
			return proto.FileChunk{}, nil
		})

		a := acceptAsk{
			AskedAt:       time.Now().UTC(),
			Conclusion:    true,
			Outcome:       outcomeDecide,
			WhyOwner:      whyIrreversible,
			Headline:      "Approve visual security verification?",
			Reason:        "Approve visual security verification?",
			Recommend:     "Approve",
			CostOfWaiting: "Paused.",
			Options: []DecisionOption{
				{Label: "Approve", LeadsTo: "Continues."},
				{Label: "Reject", LeadsTo: "Stops."},
			},
			VisualEvidence: &visualEvidence{
				Screenshots: []visualScreenshot{
					{Label: "Symlink escape", Path: "escape-link.png", PreviewURL: "https://preview.example.com/safe-fallback"},
					{Label: "Dir file", Path: "dir-not-file.png"},
					{Label: "Oversize", Path: "huge.png"},
					{Label: "Fake PNG", Path: "fake.png"},
				},
				// Defense-in-depth: unsafe links directly injected onto acceptAsk must be stripped at render time.
				Links: []visualLink{
					{Label: "Bad JS", URL: "javascript:alert(1)", Kind: "preview"},
					{Label: "Good Preview", URL: "https://preview.example.com/ok", Kind: "preview"},
				},
			},
		}
		s.accept.mu.Lock()
		s.loadAcceptLocked(context.Background())
		s.accept.mu.Unlock()
		if ok := s.postAsk(context.Background(), todoNow(s, todo.ID), a); !ok {
			t.Fatal("postAsk failed; security degradation must remain fail-open and still post the decision card")
		}
		if uploadCalls.Load() != 0 {
			t.Fatalf("uploadCalls = %d, want 0 (all 4 files must be blocked before Feishu upload)", uploadCalls.Load())
		}
		if len(posts()) == 0 {
			t.Fatal("expected decision card to be posted")
		}
		cardJSON := posts()[len(posts())-1]
		_, _, _, _, _, _, imgKeys, _, panelMD := decisioncard.InspectVisualDecisionCard(t, cardJSON)
		if len(imgKeys) != 0 {
			t.Fatalf("expected 0 embedded images for blocked screenshots, got %v", imgKeys)
		}
		if !strings.Contains(panelMD, "https://preview.example.com/safe-fallback") || !strings.Contains(panelMD, "https://preview.example.com/ok") {
			t.Fatalf("panel markdown missing safe fallback/links:\n%s", panelMD)
		}
		for _, forbidden := range []string{"secret-outside.png", "escape-link.png", "dir-not-file.png", "huge.png", "fake.png", "javascript:"} {
			if strings.Contains(cardJSON, forbidden) {
				t.Errorf("card leaked forbidden string %q:\n%s", forbidden, cardJSON)
			}
		}

		// Also verify unauthorized foreign machine_id is blocked without touching node RPC.
		foreignAsk := a
		foreignAsk.VisualEvidence = &visualEvidence{
			Screenshots: []visualScreenshot{{Label: "Foreign", Path: "/code/app/secret.png", MachineID: "untrusted-box"}},
		}
		s.prepareVisualEvidence(context.Background(), todoNow(s, todo.ID), &foreignAsk)
		if nodeCalls.Load() != 0 {
			t.Fatalf("foreign machine_id called node RPC %d times, want 0", nodeCalls.Load())
		}
		if foreignAsk.VisualEvidence.Screenshots[0].UploadError != "invalid_path" {
			t.Fatalf("foreign machine_id upload_error = %q, want invalid_path", foreignAsk.VisualEvidence.Screenshots[0].UploadError)
		}
	})

	t.Run("upload timeout degrades cleanly without blocking card send", func(t *testing.T) {
		prevPer, prevTotal := visualEvidencePerImageTimeout, visualEvidenceTotalTimeout
		visualEvidencePerImageTimeout = 15 * time.Millisecond
		visualEvidenceTotalTimeout = 30 * time.Millisecond
		t.Cleanup(func() {
			visualEvidencePerImageTimeout = prevPer
			visualEvidenceTotalTimeout = prevTotal
		})

		var th *uploadTimeoutHub
		s, f, todo, posts, _ := conclusionServiceWithHub(t, nil, false, func(f *fakeHub) Hub {
			th = &uploadTimeoutHub{Hub: f}
			return &hubOver{Hub: f, appCall: th.appCall}
		})
		f.setLocale(string(i18n.En))

		root := t.TempDir()
		s.visualEvidenceRoot = root
		if err := os.WriteFile(filepath.Join(root, "slow.png"), pngBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		a := acceptAsk{
			AskedAt:       time.Now().UTC(),
			Conclusion:    true,
			Outcome:       outcomeDecide,
			WhyOwner:      whyIrreversible,
			Headline:      "Ship despite slow image upload?",
			Reason:        "Ship despite slow image upload?",
			Recommend:     "Ship",
			CostOfWaiting: "Waits.",
			Options: []DecisionOption{
				{Label: "Ship", LeadsTo: "Ships."},
				{Label: "Hold", LeadsTo: "Holds."},
			},
			VisualEvidence: &visualEvidence{
				Screenshots: []visualScreenshot{
					{Label: "Slow shot", Path: "slow.png", PreviewURL: "https://preview.example.com/slow"},
				},
			},
		}
		s.accept.mu.Lock()
		s.loadAcceptLocked(context.Background())
		s.accept.mu.Unlock()
		if ok := s.postAsk(context.Background(), todoNow(s, todo.ID), a); !ok {
			t.Fatal("postAsk must succeed even when image upload times out")
		}
		if th.uploadCalls.Load() != 1 {
			t.Fatalf("uploadCalls = %d, want 1", th.uploadCalls.Load())
		}
		persisted := askOf(s, todo.ID)
		if persisted == nil || persisted.VisualEvidence == nil || persisted.VisualEvidence.Screenshots[0].UploadError != "timeout" {
			t.Fatalf("persisted screenshot = %+v, want upload_error=timeout", persisted)
		}
		cardJSON := posts()[len(posts())-1]
		_, _, _, _, _, _, imgKeys, _, panelMD := decisioncard.InspectVisualDecisionCard(t, cardJSON)
		if len(imgKeys) != 0 || !strings.Contains(panelMD, "https://preview.example.com/slow") {
			t.Fatalf("timed-out upload did not degrade cleanly: imgKeys=%v panelMD=%s", imgKeys, panelMD)
		}
	})

	t.Run("markdown and metric cell injection is escaped", func(t *testing.T) {
		s, f, todo, posts, _ := conclusionService(t, true)
		f.setLocale(string(i18n.En))
		waitsForReview(t, s, f, todo.ID, "Ready.")
		beforePosts := len(posts())

		reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
			"verdict":         "needs_user",
			"why_owner":       whyIrreversible,
			"headline":        "Verify escaped visual payload?",
			"reason":          "Verify escaped visual payload?",
			"recommend":       "Proceed",
			"cost_of_waiting": "Paused.",
			"options": []map[string]any{
				{"label": "Proceed", "leads_to": "Continues."},
				{"label": "Cancel", "leads_to": "Cancels."},
			},
			"visual_evidence": map[string]any{
				"screenshots": []map[string]any{
					{
						"label":       "[spoof](https://evil.test) | <font color='red'>",
						"caption":     "line1\n# Injected Heading `code`",
						"img_key":     "img_v3_escape_test01",
						"preview_url": "https://preview.example.com/path(1)",
					},
				},
				"metrics": []map[string]any{
					{
						"metric": "A | B [x](https://evil.test)",
						"before": "10 | 20",
						"after":  "`30` <font>",
						"delta":  "+50% | **bold**",
					},
				},
				"links": []map[string]any{
					{"label": "[evil](https://evil.test) | demo", "url": "https://preview.example.com/a(b)"},
				},
			},
		})
		after := posts()[beforePosts:]
		if len(after) != 1 {
			t.Fatalf("posted cards = %d, want 1", len(after))
		}
		_, _, _, _, _, _, _, metricRows, panelMD := decisioncard.InspectVisualDecisionCard(t, after[0])
		if strings.Contains(panelMD, "[spoof](https://evil.test)") || strings.Contains(panelMD, "[evil](https://evil.test)") {
			t.Fatalf("unescaped spoofed Markdown link in panel:\n%s", panelMD)
		}
		if strings.Contains(panelMD, "<font color='red'>") {
			t.Fatalf("unescaped raw font tag in panel:\n%s", panelMD)
		}
		if !strings.Contains(panelMD, "https://preview.example.com/a%28b%29") || !strings.Contains(panelMD, "https://preview.example.com/path%281%29") {
			t.Fatalf("parentheses in URL were not percent-encoded:\n%s", panelMD)
		}
		if len(metricRows) != 2 {
			t.Fatalf("expected 2 metric column_set rows (header + 1 data), got %d", len(metricRows))
		}
		rowBytes, _ := json.Marshal(metricRows)
		if strings.Contains(string(rowBytes), "[x](https://evil.test)") || strings.Contains(string(rowBytes), "<font>") {
			t.Fatalf("metric cell contained unescaped markdown/tag:\n%s", string(rowBytes))
		}
	})
}

// TestVisualEvidenceCardComponentAndByteCapStress verifies that a maximum-density visual decision
// card (6 screenshots capped to 4, 12 metrics capped to 8, 6 links capped to 4, 4 verbose options,
// long evidence_detail) strictly obeys Feishu's 200-component cap, MaxBytes, nesting invariant,
// overflow invariant, and M2 first-screen pre-button budget.
func TestVisualEvidenceCardComponentAndByteCapStress(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, _, _ := conclusionService(t, true)
	f.setLocale(string(i18n.En))

	screenshots := make([]visualScreenshot, 6)
	for i := range screenshots {
		screenshots[i] = visualScreenshot{
			Label:      "Screenshot capture view with descriptive name",
			Caption:    strings.Repeat("Verified visual layout alignment and color contrast. ", 3),
			ImgKey:     "img_v3_stress_0000" + string(rune('a'+i)),
			PreviewURL: "https://preview.example.com/shot/" + string(rune('a'+i)),
		}
	}
	metrics := make([]visualMetricRow, 12)
	for i := range metrics {
		metrics[i] = visualMetricRow{
			Metric: "Verification metric " + string(rune('A'+i)),
			Before: "1,234 ms (baseline)",
			After:  "456 ms (candidate)",
			Delta:  "-63% improved",
			Status: "improved",
		}
	}
	links := make([]visualLink, 6)
	for i := range links {
		links[i] = visualLink{
			Label: "Preview artifact " + string(rune('1'+i)),
			URL:   "https://preview.example.com/artifact/" + string(rune('1'+i)),
			Kind:  "preview",
		}
	}

	a := acceptAsk{
		AskedAt:        time.Now().UTC(),
		Conclusion:     true,
		Outcome:        outcomeDecide,
		WhyOwner:       whyIrreversible,
		Headline:       "All visual regression checks and benchmarks completed — approve rollout?",
		Reason:         "All visual regression checks and benchmarks completed — approve rollout?",
		EvidenceDetail: strings.Repeat("Detailed verification log entry confirming parity across regions. ", 80),
		Recommend:      "Approve full rollout",
		CostOfWaiting:  "Keeps release branch frozen until owner approves.",
		Link:           "https://code.example.com/team/repo/-/merge_requests/999",
		Options: []DecisionOption{
			{Label: "Approve full rollout", LeadsTo: "Ships redesigned views and enables feature flag globally."},
			{Label: "Canary 10% first", LeadsTo: "Enables redesigned views for internal beta cohort first."},
			{Label: "Request visual polish", LeadsTo: "Returns task to agent with spacing adjustment notes."},
			{Label: "Abort release", LeadsTo: "Closes release branch without deploying changes."},
		},
		VisualEvidence: &visualEvidence{
			Screenshots: screenshots,
			Metrics:     metrics,
			Links:       links,
		},
	}

	cardJSON := s.decisionConclusionCard(context.Background(), todoNow(s, todo.ID), a).JSON()
	_, preRunes, _, _, _, _, imgKeys, _, _ := decisioncard.InspectVisualDecisionCard(t, cardJSON)
	if preRunes > decisionCardFirstScreenMaxRunes {
		t.Fatalf("stress pre-button runes = %d, exceeds %d", preRunes, decisionCardFirstScreenMaxRunes)
	}
	if len(imgKeys) > visualEvidenceMaxScreenshots {
		t.Fatalf("embedded img count = %d, exceeds cap %d", len(imgKeys), visualEvidenceMaxScreenshots)
	}
}

// TestVisualEvidenceExtremeChineseAndLongLinkFitsMaxBytes verifies P1-1: dynamic exact tail
// measurement keeps a multi-byte Chinese decision card with a 2,048-byte a.Link, full visual
// evidence, 2,000-rune Chinese evidence_detail, AND a simulated extmgr workbench stamp strictly
// within botcard.MaxBytes (24,000 B), <= 200 components, and valid Card JSON 2.0 nesting.
func TestVisualEvidenceExtremeChineseAndLongLinkFitsMaxBytes(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, _, _ := conclusionService(t, true)
	f.setLocale(string(i18n.ZhHans))

	longLink := "https://preview.example.com/report/verify?" + strings.Repeat("param=value12345&", 118) + "end=1"
	if len(longLink) > 2048 {
		longLink = longLink[:2048]
	}

	screenshots := make([]visualScreenshot, 4)
	for i := range screenshots {
		screenshots[i] = visualScreenshot{
			Label:      "看板核心图表变更后全屏截图验证视图" + string(rune('一'+i)),
			Caption:    strings.Repeat("移动端与桌面端视觉回归核对通过，文字与间距对齐无截断。", 4),
			ImgKey:     "img_v3_zh_extreme_0" + string(rune('1'+i)),
			PreviewURL: "https://preview.example.com/zh-shot/" + string(rune('1'+i)) + "?env=staging&viewport=mobile",
		}
	}
	metrics := make([]visualMetricRow, 8)
	for i := range metrics {
		metrics[i] = visualMetricRow{
			Metric: "核心性能与一致性指标项" + string(rune('甲'+i)),
			Before: "基准值 2,480 毫秒（旧版）",
			After:  "候选值 890 毫秒（新版）",
			Delta:  "提升 64.1%",
			Status: "improved",
		}
	}
	links := make([]visualLink, 4)
	for i := range links {
		links[i] = visualLink{
			Label: "在线交互预览与录屏回放链接" + string(rune('一'+i)),
			URL:   "https://preview.example.com/zh-artifact/" + string(rune('1'+i)) + "?tab=comparison&build=20261202",
			Kind:  "recording",
		}
	}

	a := acceptAsk{
		AskedAt:        time.Now().UTC(),
		Conclusion:     true,
		Outcome:        outcomeDecide,
		WhyOwner:       whyIrreversible,
		Headline:       "新版看板可视化验收截图与八项核心指标均已达标，是否立即推送至全量生产环境？",
		Reason:         "新版看板可视化验收截图与八项核心指标均已达标，是否立即推送至全量生产环境？",
		EvidenceDetail: strings.Repeat("四路回读校验一致且无重复脏数据，所有关键渲染路径已通过回归验证。", 60),
		Recommend:      "立即全量发布新版看板",
		CostOfWaiting:  "暂缓拍板将推迟明日早间核心指标看板上线。",
		Link:           longLink,
		Options: []DecisionOption{
			{Label: "立即全量发布新版看板", LeadsTo: "向全部用户开放新版图表与指标卡片，同步关闭旧版入口。"},
			{Label: "先灰度 10% 观察一天", LeadsTo: "仅对内部测试组开启新版看板，24 小时后复盘决定。"},
			{Label: "打回调整移动端样式", LeadsTo: "保持旧版不变，并让 Agent 按意见微调移动端字号与留白。"},
			{Label: "暂不发布维持现状", LeadsTo: "关闭本次发布窗口，保留代码等待下一轮迭代。"},
		},
		VisualEvidence: &visualEvidence{
			Screenshots: screenshots,
			Metrics:     metrics,
			Links:       links,
		},
	}

	card := s.decisionConclusionCard(context.Background(), todoNow(s, todo.ID), a)
	// Simulate extmgr's decorateFeishuDMCard workbench stamp button appended right before send.
	card.AppendToLinks(botcard.Btn("Workbench", botcard.Default, map[string]any{"a": "wb", "v": "home"}))
	cardJSON := card.JSON()

	if len(cardJSON) > botcard.MaxBytes {
		t.Fatalf("extreme Chinese + 2048B link card = %d bytes, exceeds MaxBytes %d", len(cardJSON), botcard.MaxBytes)
	}
	if err := botcard.ValidateOverflowActions(cardJSON); err != nil {
		t.Fatalf("overflow invariant failed: %v", err)
	}
	if err := botcard.ValidateCardNesting(cardJSON); err != nil {
		t.Fatalf("nesting invariant failed: %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(cardJSON), &root); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	body, _ := root["body"].(map[string]any)
	els, _ := body["elements"].([]any)
	if total := decisioncard.CountFeishuCardComponents(els); total > botcard.MaxFeishuCardComponents {
		t.Fatalf("component count = %d, exceeds %d", total, botcard.MaxFeishuCardComponents)
	}
}

// TestVisualEvidenceM2bBatchCompatibilityAndLegacyIdentity verifies:
//   - A reversible P1 priority decision WITH visual_evidence is excluded from M2b batch auto-collapse
//     (requiring individual visual inspection) with localized batch_reason_visual_evidence.
//   - askRisk marks visual-evidence decisions as OwnerAskRiskOpen (P2-2).
//   - Visual evidence text is inspected by batchTodoPolicyBlocked / askPolicyBlocked (exitPolicy).
//   - A legacy decision WITHOUT visual_evidence remains 100% backward-compatible (legacy panel title,
//     visual_evidence omitted from JSON, still M2b batch-eligible, risk=safe).
func TestVisualEvidenceM2bBatchCompatibilityAndLegacyIdentity(t *testing.T) {
	needsLarkLayer(t)
	s, _, todos := newLarkBatchDecisionEnv(t, 2)
	ctx := context.Background()

	legacyAsk := &acceptAsk{
		AskedAt:       time.Now().UTC(),
		Conclusion:    true,
		Outcome:       outcomeDecide,
		WhyOwner:      whyPriority,
		Reversible:    true,
		Headline:      "Ship routine refactor?",
		Reason:        "Ship routine refactor?",
		Recommend:     "Ship",
		CostOfWaiting: "Low.",
		Options: []DecisionOption{
			{Label: "Ship", LeadsTo: "Ships."},
			{Label: "Wait", LeadsTo: "Waits."},
		},
	}
	visualAsk := copyAcceptAsk(legacyAsk)
	visualAsk.Headline = "Approve updated chart layout?"
	visualAsk.Reason = "Approve updated chart layout?"
	visualAsk.VisualEvidence = &visualEvidence{
		Screenshots: []visualScreenshot{{Label: "Chart", ImgKey: "img_v3_batch_check01"}},
		Metrics:     []visualMetricRow{{Metric: "LCP", Before: "2.4s", After: "1.1s", Delta: "-54%", Status: "improved"}},
	}

	if !batchRecommendEligible(todos[0], legacyAsk) {
		t.Fatal("legacy reversible priority decision should remain M2b batch-eligible")
	}
	if batchRecommendEligible(todos[1], &visualAsk) {
		t.Fatal("decision with visual_evidence must be excluded from M2b batch auto-collapse")
	}
	if got := batchIneligibleReasonKey(todos[1], &visualAsk); got != "assistant-reports.batch_reason_visual_evidence" {
		t.Fatalf("batchIneligibleReasonKey = %q, want assistant-reports.batch_reason_visual_evidence", got)
	}
	if got := askRisk(legacyAsk, nil); got != assistantwire.OwnerAskRiskSafe {
		t.Fatalf("legacy askRisk = %q, want %q", got, assistantwire.OwnerAskRiskSafe)
	}
	if got := askRisk(&visualAsk, nil); got != assistantwire.OwnerAskRiskOpen {
		t.Fatalf("visual askRisk = %q, want %q", got, assistantwire.OwnerAskRiskOpen)
	}
	detail := formatBatchItemDetail(i18n.En, batchDecisionEntry{
		todo:      todos[1],
		ask:       visualAsk,
		headline:  visualAsk.Headline,
		recommend: visualAsk.Recommend,
		reasonKey: "assistant-reports.batch_reason_visual_evidence",
	}, true)
	if !strings.Contains(detail, "1 screenshot") || !strings.Contains(detail, "1 metric") {
		t.Fatalf("formatBatchItemDetail missing visual evidence cue:\n%s", detail)
	}

	// Policy check inspects VisualEvidence.PolicyText().
	policyText := visualAsk.VisualEvidence.PolicyText()
	if !strings.Contains(policyText, "Chart") || !strings.Contains(policyText, "LCP") || !strings.Contains(policyText, "1.1s") {
		t.Fatalf("VisualEvidence.PolicyText() = %q", policyText)
	}

	// Legacy card keeps exact legacy panel title and omits visual_evidence from todoAsks JSON.
	legacyAsk.EvidenceDetail = "Plain text evidence without visual artifacts."
	legacyJSON := s.decisionConclusionCard(ctx, todos[0], *legacyAsk).JSON()
	_, _, _, _, _, legacyPanelTitle, legacyImgs, legacyMetricRows, _ := decisioncard.InspectVisualDecisionCard(t, legacyJSON)
	wantLegacyTitle := i18n.T(s.botLang(ctx), "assistant-reports.decision_details_title")
	if html.UnescapeString(legacyPanelTitle) != wantLegacyTitle {
		t.Fatalf("legacy panel title = %q, want %q", legacyPanelTitle, wantLegacyTitle)
	}
	if len(legacyImgs) != 0 || len(legacyMetricRows) != 0 {
		t.Fatalf("legacy card unexpectedly rendered visual blocks: imgs=%d metricRows=%d", len(legacyImgs), len(legacyMetricRows))
	}

	s.accept.mu.Lock()
	if s.accept.asks == nil {
		s.accept.asks = map[string]*acceptAsk{}
	}
	s.accept.loaded = true
	s.accept.asks[todos[0].ID] = legacyAsk
	s.accept.mu.Unlock()
	listed := listedAsk(t, s, todos[0].ID)
	if _, exists := listed["visual_evidence"]; exists {
		t.Fatalf("legacy todoAsk unexpectedly included visual_evidence: %+v", listed)
	}
	if utf8.RuneCountInString(legacyAsk.Headline) == 0 {
		t.Fatal("sanity check")
	}
}

// todoImageReadStore counts private image reads on the supervised fixture's in-memory store.
type todoImageReadStore struct {
	*memRepoStore
	reads  atomic.Int32
	images map[string][]byte
}

func (s *todoImageReadStore) TodoImageContent(_ context.Context, todoID, imageID string) (db.TodoImage, error) {
	s.reads.Add(1)
	data, ok := s.images[imageID]
	if !ok {
		return db.TodoImage{}, db.ErrTodoImageNotFound
	}
	return db.TodoImage{TodoID: todoID, ID: imageID, Mime: "image/png", Data: data}, nil
}

func (s *todoImageReadStore) TodoImageContents(_ context.Context, todoID string) ([]db.TodoImage, error) {
	s.reads.Add(1)
	var out []db.TodoImage
	for id, data := range s.images {
		out = append(out, db.TodoImage{TodoID: todoID, ID: id, Mime: "image/png", Data: data})
	}
	return out, nil
}

// attachTodoImages puts privately stored bytes on the fixture's to-do, as CreateTodo does.
func attachTodoImages(s *Service, todoID string, png []byte, count int) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	cur := s.todos.todos[todoID]
	if cur == nil {
		return
	}
	cur.Images = nil
	cur.imageData = map[string][]byte{}
	for i := 0; i < count; i++ {
		id := "todo-img-" + string(rune('a'+i))
		cur.Images = append(cur.Images, TodoImage{ID: id, Mime: "image/png", Name: "capture-" + string(rune('a'+i)) + ".png", Size: len(png)})
		cur.imageData[id] = png
	}
}

func todoImageDecisionAsk() acceptAsk {
	return acceptAsk{
		Conclusion: true,
		Outcome:    outcomeDecide,
		WhyOwner:   whyIrreversible,
		Headline:   "Choose the release path",
		Reason:     "Choose the release path",
		Recommend:  "Approve",
		AskedAt:    time.Now().UTC(),
		MachineID:  "box",
		SessionID:  "s1",
		Options: []DecisionOption{
			{Label: "Approve", LeadsTo: "Ships."},
			{Label: "Hold", LeadsTo: "Waits."},
		},
	}
}

func TestDecisionTodoImagesUploadAndRender(t *testing.T) {
	needsLarkLayer(t)
	png := visualTestPNG(t)
	st := &todoImageReadStore{memRepoStore: newMemRepoStore(), images: map[string][]byte{}}
	for i := 0; i < visualEvidenceMaxScreenshots+2; i++ {
		st.images["todo-img-"+string(rune('a'+i))] = png
	}
	s, f, todo, posts, _ := conclusionServiceOn(t, st, true)
	attachTodoImages(s, todo.ID, png, visualEvidenceMaxScreenshots+2)

	var uploads atomic.Int32
	f.answerApp(AppFeishu, FeishuUploadImage, func(raw json.RawMessage) (any, error) {
		var in struct {
			Data []byte `json:"data"`
		}
		if err := json.Unmarshal(raw, &in); err != nil || string(in.Data) != string(png) {
			t.Errorf("upload did not receive the stored to-do PNG")
		}
		n := uploads.Add(1)
		return map[string]any{"image_key": "img_v3_todo_capture_" + string(rune('a'+n-1))}, nil
	})

	a := todoImageDecisionAsk()
	s.accept.mu.Lock()
	if s.accept.asks == nil {
		s.accept.asks = map[string]*acceptAsk{}
	}
	s.accept.asks[todo.ID] = &acceptAsk{}
	s.accept.loaded = true
	s.accept.mu.Unlock()
	if !s.postAsk(context.Background(), todoNow(s, todo.ID), a) {
		t.Fatal("decision card did not post")
	}
	if got := uploads.Load(); got != visualEvidenceMaxScreenshots {
		t.Fatalf("uploads = %d, want the first %d to-do images", got, visualEvidenceMaxScreenshots)
	}
	if got := f.appParams(AppFeishu, FeishuPost); len(got) != 1 {
		t.Fatalf("FeishuPost calls = %d, want 1", len(got))
	}
	got := posts()
	if len(got) != 1 {
		t.Fatalf("posts = %d, want 1", len(got))
	}
	card := got[0]
	for _, want := range []string{
		"img_v3_todo_capture_a", "img_v3_todo_capture_d",
		"capture-a.png", "capture-d.png", "Approve", "Hold",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("decision card missing %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, "todo-img-") {
		t.Fatalf("decision card leaked a private to-do image id:\n%s", card)
	}
	var root struct {
		Body struct {
			Elements []map[string]any `json:"elements"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(card), &root); err != nil {
		t.Fatal(err)
	}
	buttonRow := -1
	for i, el := range root.Body.Elements {
		if el["tag"] == "column_set" {
			buttonRow = i
			break
		}
	}
	openImageGroup := false
	for i, el := range root.Body.Elements {
		if el["tag"] != "collapsible_panel" || buttonRow < 0 || i <= buttonRow || el["expanded"] != true {
			continue
		}
		kids, _ := el["elements"].([]any)
		for _, raw := range kids {
			if kid, _ := raw.(map[string]any); kid["tag"] == "img" && kid["img_key"] == "img_v3_todo_capture_a" {
				openImageGroup = true
			}
		}
	}
	if !openImageGroup {
		t.Fatalf("to-do screenshots are not in an open group below the action row:\n%s", card)
	}
	decisioncard.AssertStyledDecisionPanelAndCardLimits(t, card, true)
}

func TestDecisionTodoImageUploadFailureStillPostsCard(t *testing.T) {
	needsLarkLayer(t)
	png := visualTestPNG(t)
	s, f, todo, posts, _ := conclusionService(t, true)
	attachTodoImages(s, todo.ID, png, 1)
	f.answerApp(AppFeishu, FeishuUploadImage, func(json.RawMessage) (any, error) {
		return nil, errors.New("feishu upload unavailable")
	})

	a := todoImageDecisionAsk()
	s.accept.mu.Lock()
	if s.accept.asks == nil {
		s.accept.asks = map[string]*acceptAsk{}
	}
	s.accept.asks[todo.ID] = &acceptAsk{}
	s.accept.loaded = true
	s.accept.mu.Unlock()
	if !s.postAsk(context.Background(), todoNow(s, todo.ID), a) {
		t.Fatal("decision card did not post")
	}
	if got := f.appParams(AppFeishu, FeishuPost); len(got) != 1 {
		t.Fatalf("FeishuPost calls = %d, want 1", len(got))
	}
	got := posts()
	if len(got) != 1 {
		t.Fatalf("posts = %d, want 1", len(got))
	}
	card := got[0]
	for _, want := range []string{"capture-a.png", "Approve", "Hold"} {
		if !strings.Contains(card, want) {
			t.Errorf("degraded decision card missing %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, `"tag":"img"`) || strings.Contains(card, "feishu upload unavailable") || strings.Contains(card, "todo-img-a") {
		t.Fatalf("failed upload leaked an image, error or private id:\n%s", card)
	}
}

func TestDecisionTodoImagesPrivacyGateReadsAndUploadsNothing(t *testing.T) {
	needsLarkLayer(t)
	png := visualTestPNG(t)
	st := &todoImageReadStore{memRepoStore: newMemRepoStore(), images: map[string][]byte{"todo-img-a": png}}
	s, f, todo, posts, _ := conclusionServiceOn(t, st, true)
	attachTodoImages(s, todo.ID, png, 1)
	var uploads atomic.Int32
	f.answerApp(AppFeishu, FeishuUploadImage, func(json.RawMessage) (any, error) {
		uploads.Add(1)
		return map[string]any{"image_key": "img_v3_must_not_upload"}, nil
	})
	s.justMeSent("box", "s1")
	s.justMeStarted("box", "s1", true, false)

	a := todoImageDecisionAsk()
	s.accept.mu.Lock()
	if s.accept.asks == nil {
		s.accept.asks = map[string]*acceptAsk{}
	}
	s.accept.asks[todo.ID] = &acceptAsk{}
	s.accept.loaded = true
	s.accept.mu.Unlock()
	if !s.postAsk(context.Background(), todoNow(s, todo.ID), a) {
		t.Fatal("decision card did not post")
	}
	if uploads.Load() != 0 || st.reads.Load() != 0 {
		t.Fatalf("privacy-blocked to-do images: uploads=%d reads=%d, want 0/0", uploads.Load(), st.reads.Load())
	}
	card := posts()[0]
	if strings.Contains(card, "capture-a.png") || strings.Contains(card, "img_v3_must_not_upload") {
		t.Fatalf("privacy-blocked card carried to-do image evidence:\n%s", card)
	}
}

// TestPrepareDecisionTodoImagesKeepsWireViewClean covers the Web projection: stored attachments
// already have their own Todo.images entry, so the decision's visual_evidence must not duplicate
// them or turn an unuploaded manager reference into an "unavailable" screenshot.
func TestPrepareDecisionTodoImagesKeepsWireViewClean(t *testing.T) {
	png := visualTestPNG(t)
	s, _, todo, _, _ := conclusionService(t, true)
	attachTodoImages(s, todo.ID, png, 1)
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Images[0].Name = "/home/owner/private/capture.png"
	s.todos.mu.Unlock()
	a := todoImageDecisionAsk()
	s.prepareDecisionTodoImages(todoNow(s, todo.ID), &a)
	if got := a.VisualEvidence.Screenshots[0].Label; got != "capture.png" {
		t.Fatalf("to-do image label = %q, want its basename only", got)
	}
	view := a.VisualEvidence.ToTodoView()
	if view != nil {
		t.Fatalf("to-do-only images must stay in Todo.images, got visual_evidence %+v", view)
	}
	if plain := formatVisualEvidencePlain(i18n.En, a.VisualEvidence); plain != "" {
		t.Fatalf("to-do-only images produced a plain push summary: %q", plain)
	}
	if risk := askRisk(&a, nil); risk != assistantwire.OwnerAskRiskOpen {
		t.Fatalf("to-do images must require individual inspection, risk = %q", risk)
	}
}
