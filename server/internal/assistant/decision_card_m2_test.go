//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestDecisionCardM2WorstCaseFirstScreenAndCollapsible tests a synthetic worst-case decision card
// across en, zh-Hans, and ja: 3 verbose options, long verification metrics, raw evidence URL,
// and a 7-topic historical brief.Request.Text.
func TestDecisionCardM2WorstCaseFirstScreenAndCollapsible(t *testing.T) {
	needsLarkLayer(t)
	const (
		mrURL          = "https://code.example.com/team/service-alpha/-/merge_requests/102"
		historicalDump = "Review pending items: 1. Callback gateway MR for team-a 2. Region-B phased rollout plan 3. Cluster-C stability audit 4. Security baseline checks 5. Weekly benchmark table 6. Migration track B 7. Workstation sync cleanup details"
		metricsDetail  = "Stage-1 full backfill (MR !56 merged -> build 1.0.0.29 deployed to cluster-b only, cluster-a untouched) succeeded (20/20 unique trace_id). Four-way readback confirmed 1,516/1,516 rows (zero duplicates, zero tmp_* leftovers, service-alpha 956 / service-beta 560). Reference: https://code.example.com/team/service-alpha/-/merge_requests/56"
	)

	cases := []struct {
		lang            i18n.Lang
		taskTitle       string
		headline        string
		options         []map[string]string
		recommend       string
		cost            string
		wantTitlePrefix string
		wantBadPrefix   string
		wantTag         string
		wantBadTag      string
		wantTakeBtn     string
	}{
		{
			lang:      i18n.ZhHans,
			taskTitle: "Region-B 独立线分阶段落地（阶段一补跑与阶段二定时日跑收口）",
			headline:  "阶段一补跑已达标，是否同步开启 Region-B 每日定时日跑并提交 365 天只读权限申请？",
			recommend: "全开并送审 !102",
			cost:      "暂不拍板不影响已落库数据，仅推迟明日 13:17 自动日跑与 MR !102 终审。",
			options: []map[string]string{
				{"label": "全开并送审 !102", "leads_to": "开启 cluster-b 每日 13:17 定时日跑、提交只读权限申请并发送 MR !102 终审请求（详细回读数据与审计追踪全部保存在下方折叠区）。"},
				{"label": "仅开日跑", "leads_to": "开启 cluster-b 每日 13:17 定时日跑并发送 MR !102 终审，跳过只读权限申请。"},
				{"label": "均暂缓", "leads_to": "仅发送 MR !102 终审，cluster-b 保持暂停且暂不提交权限申请。"},
			},
			wantTitlePrefix: "拍板：",
			wantBadPrefix:   "结论：",
			wantTag:         "待拍板",
			wantBadTag:      "结论",
			wantTakeBtn:     "按推荐来",
		},
		{
			lang:      i18n.En,
			taskTitle: "Region-B phased rollout (stage-1 backfill and stage-2 daily schedule)",
			headline:  "Stage-1 backfill passed. Enable Region-B daily schedule and submit the 365-day read-only access request?",
			recommend: "Enable all + review !102",
			cost:      "Waiting keeps existing rows intact and only delays tomorrow's 13:17 daily run and MR !102 review.",
			options: []map[string]string{
				{"label": "Enable all + review !102", "leads_to": "Resume cluster-b daily 13:17 schedule, submit read-only access request, and send MR !102 for final review across service-alpha."},
				{"label": "Daily schedule only", "leads_to": "Resume cluster-b daily schedule and send MR !102 for review, skipping the read-only access request."},
				{"label": "Hold both", "leads_to": "Send MR !102 for review only while keeping cluster-b paused and skipping the access request."},
			},
			wantTitlePrefix: "Decide: ",
			wantBadPrefix:   "Conclusion: ",
			wantTag:         "To decide",
			wantBadTag:      "Conclusion",
			wantTakeBtn:     "Take the recommendation",
		},
		{
			lang:      i18n.Ja,
			taskTitle: "Region-B 段階的ロールアウト（フェーズ1補完と日次スケジュール）",
			headline:  "フェーズ1検証が完了しました。Region-B の日次実行と 365 日読み取り専用権限申請をまとめて進めますか？",
			recommend: "すべて有効化",
			cost:      "保留しても既存データに影響はなく、明日の 13:17 実行と MR !102 レビューのみ遅延します。",
			options: []map[string]string{
				{"label": "すべて有効化", "leads_to": "cluster-b の日次実行を再開し、読み取り専用権限を申請して MR !102 をレビュー送信します。"},
				{"label": "日次実行のみ", "leads_to": "cluster-b の日次実行を再開し MR !102 を送信、権限申請は見送ります。"},
				{"label": "両方保留", "leads_to": "MR !102 のレビュー送信のみ行い、日次実行と権限申請は保留します。"},
			},
			wantTitlePrefix: "判断：",
			wantBadPrefix:   "結論：",
			wantTag:         "判断待ち",
			wantBadTag:      "結論",
			wantTakeBtn:     "おすすめで進める",
		},
	}

	for _, tc := range cases {
		t.Run(string(tc.lang), func(t *testing.T) {
			s, f, todo, posts, _ := conclusionService(t, false)
			f.mu.Lock()
			f.hello.Locale = string(tc.lang)
			f.mu.Unlock()
			ctx := context.Background()
			s.todos.mu.Lock()
			s.todos.todos[todo.ID].Title = tc.taskTitle
			s.todos.mu.Unlock()

			// Inject the 7-topic historical brief.Request.Text and active Stands to verify neither
			// dumps inline onto the first screen.
			askedAt := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
			s.tbriefs.mu.Lock()
			if tb := s.tbriefs.briefs[s.tbriefs.links[todo.ID].Brief]; tb != nil {
				tb.rec.StartedBy = briefByOwner
				tb.rec.Request = &BriefRequest{Text: historicalDump, At: askedAt}
			}
			s.tbriefs.mu.Unlock()
			s.putWork(ctx, dbWorkBlocked("box", "s1", "MR !102 ready, cluster-b suspended pending owner confirmation"))

			waitsForReview(t, s, f, todo.ID, "Ready for owner decision.")
			before := len(posts())
			reviewTask(t, s, todo.ID, map[string]any{
				"verdict":         "needs_user",
				"why_owner":       whyVisible,
				"headline":        tc.headline,
				"evidence_detail": metricsDetail,
				"recommend":       tc.recommend,
				"options":         tc.options,
				"cost_of_waiting": tc.cost,
				"link":            mrURL,
			})

			after := posts()[before:]
			if len(after) != 1 {
				t.Fatalf("posted %d cards, want 1", len(after))
			}
			var card renderedCard
			if err := json.Unmarshal([]byte(after[0]), &card); err != nil {
				t.Fatalf("unmarshal CardKit JSON: %v\n%s", err, after[0])
			}
			if card.Schema != "2.0" || card.Header == nil {
				t.Fatalf("unexpected card header/schema: %+v", card)
			}
			// 1. Distinct Decision Header & Tag (not Conclusion).
			if card.Header.Template != "orange" {
				t.Errorf("header template = %q, want orange", card.Header.Template)
			}
			if !strings.Contains(card.Header.Title.Content, tc.wantTitlePrefix) || strings.Contains(card.Header.Title.Content, tc.wantBadPrefix) {
				t.Errorf("header title = %q, want prefix %q without %q", card.Header.Title.Content, tc.wantTitlePrefix, tc.wantBadPrefix)
			}
			if len(card.Header.TextTagList) != 1 || card.Header.TextTagList[0].Text.Content != tc.wantTag || card.Header.TextTagList[0].Text.Content == tc.wantBadTag {
				t.Errorf("header tags = %+v, want single exact unclipped tag %q", card.Header.TextTagList, tc.wantTag)
			}
			if strings.Contains(card.Header.TextTagList[0].Text.Content, "…") {
				t.Errorf("header tag truncated: %q", card.Header.TextTagList[0].Text.Content)
			}

			// 2. Inspect element layout: decoupled headline/options/meta budgets before buttons, buttons
			// reachable, bordered collapsible_panel with chevron icon collapsed by default holding metrics
			// + raw URL + historical request.
			assertStyledDecisionPanelAndCardLimits(t, after[0], true)
			btnIdx, panelIdx := -1, -1
			visibleRunes := 0
			var visibleTexts []string
			var panelContent string
			var actionButtonLabels []string
			linkButtons := map[string]string{}
			hasOverflow := false

			for i, el := range card.Body.Elements {
				tag, _ := el["tag"].(string)
				switch tag {
				case "markdown":
					content, _ := el["content"].(string)
					if btnIdx < 0 {
						visibleRunes += visibleCardMarkdownRunes(content)
						visibleTexts = append(visibleTexts, content)
					}
				case "column_set":
					if btnIdx < 0 {
						btnIdx = i
					}
					cols, _ := el["columns"].([]any)
					for _, rawCol := range cols {
						col, _ := rawCol.(map[string]any)
						els, _ := col["elements"].([]any)
						for _, rawBtn := range els {
							b, _ := rawBtn.(map[string]any)
							switch b["tag"] {
							case "button":
								txt, _ := b["text"].(map[string]any)
								label := txt["content"].(string)
								behType, defURL := firstBehavior(b)
								if behType == "open_url" {
									linkButtons[label] = defURL
								} else {
									actionButtonLabels = append(actionButtonLabels, label)
								}
							case "overflow":
								hasOverflow = true
							}
						}
					}
				case "collapsible_panel":
					panelIdx = i
					if expanded, ok := el["expanded"].(bool); !ok || expanded {
						t.Errorf("collapsible_panel must default to expanded=false, got %v", el["expanded"])
					}
					panelEls, _ := el["elements"].([]any)
					for _, pe := range panelEls {
						pm, _ := pe.(map[string]any)
						if c, ok := pm["content"].(string); ok {
							panelContent += c + "\n"
						}
					}
				}
			}

			if btnIdx < 0 {
				t.Fatalf("decision card missing action buttons row:\n%s", after[0])
			}
			if panelIdx < 0 {
				t.Fatalf("decision card missing collapsible_panel:\n%s", after[0])
			}
			if visibleRunes > decisionCardFirstScreenMaxRunes {
				t.Errorf("visible first-screen runes before buttons = %d, want <= %d\nvisible blocks:\n%s",
					visibleRunes, decisionCardFirstScreenMaxRunes, strings.Join(visibleTexts, "\n---\n"))
			}
			if len(visibleTexts) < 2 {
				t.Fatalf("expected separate headline and options markdown blocks before buttons, got %v", visibleTexts)
			}
			headlinePlain := html.UnescapeString(visibleTexts[0])
			optionsPlain := html.UnescapeString(visibleTexts[1])
			if !strings.Contains(headlinePlain, tc.headline) {
				t.Errorf("headline was needlessly chopped: got %q, want %q", headlinePlain, tc.headline)
			}
			if n := utf8.RuneCountInString(optionsPlain); n > decisionCardOptionsMaxRunes {
				t.Errorf("options block = %d runes, want <= %d:\n%s", n, decisionCardOptionsMaxRunes, optionsPlain)
			}
			for _, o := range tc.options {
				if !strings.Contains(optionsPlain, o["label"]) {
					t.Errorf("first-screen options missing full label %q:\n%s", o["label"], optionsPlain)
				}
			}

			// Verify zero mid-word cuts across title, visible body, and buttons.
			allSource := tc.taskTitle + " " + tc.headline + " " + tc.cost + " " + metricsDetail
			for _, o := range tc.options {
				allSource += " " + o["label"] + " " + o["leads_to"]
			}
			assertNoMidWordCut(t, "header title", card.Header.Title.Content, tc.taskTitle)
			for _, vt := range visibleTexts {
				assertNoMidWordCut(t, "visible body", vt, allSource)
			}
			for _, bl := range actionButtonLabels {
				assertNoMidWordCut(t, "button label", bl, allSource)
			}

			// Verify historical multi-topic dump, raw URL, and metrics are NEVER inline on first screen,
			// and ALL live safely inside collapsible_panel without mid-word cuts!
			firstScreenJoined := strings.Join(visibleTexts, "\n")
			for _, forbidden := range []string{"Callback gateway MR", "Migration track B", "1,516/1,516", "1.0.0.29", mrURL} {
				if strings.Contains(firstScreenJoined, forbidden) {
					t.Errorf("first screen leaked %q:\n%s", forbidden, firstScreenJoined)
				}
			}
			for _, inPanel := range []string{"1,516/1,516", "1.0.0.29", "Callback gateway MR", "Migration track B", mrURL} {
				if !strings.Contains(panelContent, inPanel) {
					t.Errorf("collapsible_panel missing %q:\n%s", inPanel, panelContent)
				}
			}
			if strings.Contains(panelContent, "Works…") {
				t.Errorf("collapsible_panel request quote suffered mid-word truncation:\n%s", panelContent)
			}

			// Verify primary recommended button, secondary option buttons, and callback-only overflow menu are all present.
			if len(actionButtonLabels) != 3 || actionButtonLabels[0] != tc.wantTakeBtn || !hasOverflow {
				t.Errorf("action buttons=%v overflow=%v, want 3 callback buttons starting with %q plus overflow menu", actionButtonLabels, hasOverflow, tc.wantTakeBtn)
			}
			// Verify real clickable open_url buttons for both the Persona to-do and the external evidence link.
			wantTodoLabel := i18n.T(tc.lang, "assistant-feishu_cards.link_todo")
			wantExtLabel := i18n.T(tc.lang, "assistant-reports.accept_open")
			wantTodoURL := "https://hub.example.com/todos/" + todo.ID
			if linkButtons[wantTodoLabel] != wantTodoURL {
				t.Errorf("todo open_url button = %q -> %q, want %q; got %v", wantTodoLabel, linkButtons[wantTodoLabel], wantTodoURL, linkButtons)
			}
			if linkButtons[wantExtLabel] != mrURL {
				t.Errorf("evidence open_url button = %q -> %q, want %q; got %v", wantExtLabel, linkButtons[wantExtLabel], mrURL, linkButtons)
			}
		})
	}
}

// TestDecisionSchemaHeadlineAndEvidenceDetailSplit verifies both the new headline+evidence_detail
// input contract, legacy reason-only backward compatibility, Web API preservation, and on-the-fly
// rendering of pre-M2 persisted asks.
func TestDecisionSchemaHeadlineAndEvidenceDetailSplit(t *testing.T) {
	needsLarkLayer(t)

	t.Run("new headline and evidence_detail without legacy reason", func(t *testing.T) {
		s, f, todo, posts, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Checks passed; waiting for owner confirmation.")
		const (
			head   = "Enable Region-B automated daily schedule?"
			detail = "Stage-1 verification: build 1.0.0.29 processed 1,516 rows with 0 duplicates on cluster-b."
		)
		before := len(posts())
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":         "needs_user",
			"why_owner":       whyPriority,
			"headline":        head,
			"evidence_detail": detail,
			"recommend":       "Enable schedule",
			"options": []map[string]string{
				{"label": "Enable schedule", "leads_to": "Starts daily 13:17 run on cluster-b."},
				{"label": "Keep paused", "leads_to": "Leaves cluster-b suspended until manual trigger."},
			},
			"cost_of_waiting": "Delays tomorrow's scheduled run by 24h.",
		})
		a := askOf(s, todo.ID)
		if a == nil || a.Headline != head || a.EvidenceDetail != detail || a.Reason != head {
			t.Fatalf("ask = %+v, want headline=%q detail=%q reason=%q", a, head, detail, head)
		}
		// Web / API listedAsk.question preserves both headline and evidence_detail (no Web degradation).
		ask := listedAsk(t, s, todo.ID)
		if ask == nil || ask["question"] != head+"\n\n"+detail || ask["headline"] != head || ask["detail"] != detail {
			t.Fatalf("listed ask = %v, want question headline + evidence_detail, and both apart (#23229)", ask)
		}
		// Feishu card keeps evidence_detail inside collapsible_panel only.
		after := posts()[before:]
		if len(after) != 1 || !strings.Contains(after[0], `"tag":"collapsible_panel"`) || !strings.Contains(after[0], detail) {
			t.Fatalf("expected collapsible_panel with detail:\n%v", after)
		}
	})

	t.Run("legacy long reason splits cleanly without mid-word cut and preserves full question", func(t *testing.T) {
		s, f, todo, posts, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Long legacy rationale.")
		legacyReason := "Stage-1 backfill verified 1,516 rows on build 1.0.0.29 at 13:17 with zero duplicates across service-alpha. Should we enable the daily cluster-b sync schedule and submit the 365-day read-only access request via https://code.example.com/team/service-alpha/-/merge_requests/102 now?"
		before := len(posts())
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":         "needs_user",
			"why_owner":       whyVisible,
			"reason":          legacyReason,
			"recommend":       "Approve both",
			"cost_of_waiting": "Delays tomorrow's sync.",
			"options": []map[string]string{
				{"label": "Approve both", "leads_to": "Enables schedule and submits read-only access."},
				{"label": "Schedule only", "leads_to": "Enables schedule and skips access request."},
			},
		})
		a := askOf(s, todo.ID)
		if a == nil {
			t.Fatal("missing ask")
		}
		if n := utf8.RuneCountInString(a.Headline); n == 0 || n > decisionHeadlineMaxRunes {
			t.Fatalf("headline len=%d, want 1..%d (%q)", n, decisionHeadlineMaxRunes, a.Headline)
		}
		// Sentence boundary split keeps first complete sentence cleanly with no ellipsis.
		wantHead := "Stage-1 backfill verified 1,516 rows on build 1.0.0.29 at 13:17 with zero duplicates across service-alpha."
		if a.Headline != wantHead {
			t.Fatalf("headline = %q, want clean sentence split %q", a.Headline, wantHead)
		}
		if !strings.Contains(a.EvidenceDetail, "https://code.example.com/team/service-alpha/-/merge_requests/102") {
			t.Fatalf("overflow missing from EvidenceDetail: %q", a.EvidenceDetail)
		}
		// Full legacy reason preserved on API for Web/Android/Apple.
		if ask := listedAsk(t, s, todo.ID); ask == nil || ask["question"] != legacyReason || ask["headline"] != wantHead || ask["detail"] != strings.TrimPrefix(legacyReason, wantHead+" ") {
			t.Fatalf("listed ask = %v, want question the full legacy reason, headline its first sentence, detail the rest", ask)
		}
		after := posts()[before:]
		if len(after) != 1 || !strings.Contains(after[0], `"tag":"collapsible_panel"`) {
			t.Fatalf("legacy long reason did not produce collapsible_panel:\n%v", after)
		}
	})

	t.Run("pre-M2 persisted ask without Headline splits on the fly", func(t *testing.T) {
		s, _, todo, _, _ := conclusionService(t, false)
		legacyAsk := acceptAsk{
			Conclusion: true,
			Outcome:    outcomeDecide,
			Reason:     "Release pipeline finished verification on cluster-b build 1.0.0.29 with 1,516 rows confirmed. Approve promoting service-alpha-controller to scheduled daily execution and submitting read-only access?",
			Recommend:  "Approve",
			WhyOwner:   whyVisible,
			Options: []DecisionOption{
				{Label: "Approve", LeadsTo: "Enables daily schedule."},
				{Label: "Hold", LeadsTo: "Keeps schedule paused."},
			},
			CostOfWaiting: "Delays next cycle.",
			AskedAt:       time.Now().UTC(),
		}
		js := s.conclusionCard(context.Background(), todo, legacyAsk).JSON()
		var card renderedCard
		if err := json.Unmarshal([]byte(js), &card); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(js, `"tag":"collapsible_panel"`) || !strings.Contains(js, `"expanded":false`) {
			t.Fatalf("persisted pre-M2 ask missing collapsed panel:\n%s", js)
		}
		if !strings.Contains(js, "service-alpha-controller") {
			t.Fatalf("persisted pre-M2 ask lost detail text:\n%s", js)
		}
	})
}

// TestNonDecisionConclusionCardsUnchanged ensures done and cannot conclusion cards keep their
// Conclusion title prefix, Conclusion tag, and flat layout without collapsible regressions.
func TestNonDecisionConclusionCardsUnchanged(t *testing.T) {
	needsLarkLayer(t)
	for _, tc := range []struct {
		lang      i18n.Lang
		outcome   string
		wantTitle string
		wantTag   string
		wantColor string
	}{
		{i18n.ZhHans, outcomeDone, "结论：", "结论", "green"},
		{i18n.ZhHans, outcomeCannot, "结论：", "结论", "red"},
		{i18n.En, outcomeDone, "Conclusion: ", "Conclusion", "green"},
		{i18n.En, outcomeCannot, "Conclusion: ", "Conclusion", "red"},
		{i18n.Ja, outcomeDone, "結論：", "結論", "green"},
		{i18n.Ja, outcomeCannot, "結論：", "結論", "red"},
	} {
		t.Run(string(tc.lang)+"/"+tc.outcome, func(t *testing.T) {
			s, f, todo, _, _ := conclusionService(t, false)
			f.mu.Lock()
			f.hello.Locale = string(tc.lang)
			f.mu.Unlock()
			ask := acceptAsk{
				Conclusion: true,
				Outcome:    tc.outcome,
				Reason:     "Verified end-to-end.",
				Link:       "https://code.example.com/team/service-alpha/-/merge_requests/102",
				AskedAt:    time.Now().UTC(),
			}
			js := s.conclusionCard(context.Background(), todo, ask).JSON()
			var card renderedCard
			if err := json.Unmarshal([]byte(js), &card); err != nil {
				t.Fatal(err)
			}
			if card.Header == nil || card.Header.Template != tc.wantColor {
				t.Fatalf("header = %+v, want color %q", card.Header, tc.wantColor)
			}
			if !strings.Contains(card.Header.Title.Content, tc.wantTitle) {
				t.Errorf("title = %q, want %q", card.Header.Title.Content, tc.wantTitle)
			}
			if len(card.Header.TextTagList) != 1 || card.Header.TextTagList[0].Text.Content != tc.wantTag {
				t.Errorf("tags = %+v, want %q", card.Header.TextTagList, tc.wantTag)
			}
			if strings.Contains(js, "collapsible_panel") {
				t.Errorf("non-decision conclusion card should not add collapsible_panel:\n%s", js)
			}
		})
	}
}

// TestDecisionCardEndedStateHidesButtonsKeepsCollapsible ensures answered decisions turn grey,
// remove callback action buttons and overflow menus, keep their collapsed detail panel, retain
// direct open_url navigation links (including the Persona to-do page), and show the resolution note.
func TestDecisionCardEndedStateHidesButtonsKeepsCollapsible(t *testing.T) {
	needsLarkLayer(t)
	s, _, todo, _, _ := conclusionService(t, false)
	now := time.Now().UTC()
	ask := acceptAsk{
		Conclusion:     true,
		Outcome:        outcomeDecide,
		Headline:       "Enable Region-B daily schedule?",
		Reason:         "Enable Region-B daily schedule?",
		EvidenceDetail: "Stage-1 backfill passed: 1,516 rows verified.",
		Recommend:      "Enable",
		WhyOwner:       whyPriority,
		Options: []DecisionOption{
			{Label: "Enable", LeadsTo: "Starts daily run."},
			{Label: "Hold", LeadsTo: "Keeps paused."},
		},
		CostOfWaiting: "Delays next run.",
		Link:          "https://code.example.com/team/service-alpha/-/merge_requests/102",
		AskedAt:       now.Add(-time.Minute),
		AcceptedAt:    now,
		Chosen:        "Enable",
		OptionTaken:   true,
	}
	js := s.conclusionCard(context.Background(), todo, ask).JSON()
	if err := botcard.ValidateOverflowActions(js); err != nil {
		t.Fatalf("ended decision card violated overflow invariant: %v\n%s", err, js)
	}
	var card renderedCard
	if err := json.Unmarshal([]byte(js), &card); err != nil {
		t.Fatal(err)
	}
	if card.Header == nil || card.Header.Template != "grey" || card.Header.TextTagList[0].Color != "neutral" {
		t.Fatalf("ended decision header = %+v, want grey header + neutral tag", card.Header)
	}
	if strings.Contains(js, `"type":"callback"`) || strings.Contains(js, `"tag":"overflow"`) {
		t.Errorf("ended decision card should not render callback action buttons or overflow:\n%s", js)
	}
	wantTodoURL := "https://hub.example.com/todos/" + todo.ID
	if !strings.Contains(js, `"type":"open_url"`) || !strings.Contains(js, `"default_url":"`+wantTodoURL+`"`) {
		t.Errorf("ended decision card missing direct Persona to-do open_url button %q:\n%s", wantTodoURL, js)
	}
	if !strings.Contains(js, `"tag":"collapsible_panel"`) || !strings.Contains(js, `"expanded":false`) {
		t.Errorf("ended decision card should retain collapsed detail panel:\n%s", js)
	}
	assertStyledDecisionPanelAndCardLimits(t, js, true)
}

// TestDecisionTightOptionAndCostBudgets verifies 80-rune caps on leads_to and cost_of_waiting:
// concise <=80-rune values pass through verbatim, while longer inputs split safely on word/sentence
// boundaries without mid-word truncation and keep their full text in dedicated overflow fields
// (OptionLeadsFull/CostOfWaitingFull) so even a near-2000-rune evidence_detail never truncates
// localized option/cost details in the collapsible panel or Web/API views.
func TestDecisionTightOptionAndCostBudgets(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, posts, _ := conclusionService(t, false)
	f.mu.Lock()
	f.hello.Locale = string(i18n.En)
	f.mu.Unlock()
	waitsForReview(t, s, f, todo.ID, "Ready for option budget check.")
	const (
		shortLeads = "Enables daily schedule on cluster-b."
		longLeads  = "Enables daily automated schedule on cluster-b at 13:17, notifies reviewers on service-alpha, and queues follow-up verification."
		longCost   = "Holding this decision delays tomorrow's 13:17 cluster-b scheduled rollout and pushes downstream verification back by 24 hours."
	)
	nearCapEvidence := strings.Repeat("Verification line for build 1.0.0.29 on cluster-b passed. ", 33) // ~1914 runes
	before := len(posts())
	reviewTask(t, s, todo.ID, map[string]any{
		"verdict":         "needs_user",
		"why_owner":       whyPriority,
		"headline":        "Approve Region-B daily schedule?",
		"evidence_detail": nearCapEvidence,
		"recommend":       "Enable all",
		"cost_of_waiting": longCost,
		"options": []map[string]string{
			{"label": "Minimal", "leads_to": shortLeads},
			{"label": "Enable all", "leads_to": longLeads},
		},
	})
	a := askOf(s, todo.ID)
	if a == nil || len(a.Options) != 2 {
		t.Fatalf("unexpected ask: %+v", a)
	}
	// Recommended option is reordered to index 0 along with its OptionLeadsFull entry.
	if a.Options[0].Label != "Enable all" || a.Options[1].Label != "Minimal" {
		t.Fatalf("options not reordered with recommend first: %+v", a.Options)
	}
	if a.Options[1].LeadsTo != shortLeads {
		t.Errorf("short leads_to altered: got %q, want %q", a.Options[1].LeadsTo, shortLeads)
	}
	if n := utf8.RuneCountInString(a.Options[0].LeadsTo); n == 0 || n > decisionOptionLeadsToMaxRunes {
		t.Errorf("long leads_to len=%d, want 1..%d (%q)", n, decisionOptionLeadsToMaxRunes, a.Options[0].LeadsTo)
	}
	if n := utf8.RuneCountInString(a.CostOfWaiting); n == 0 || n > decisionCostOfWaitingMaxRunes {
		t.Errorf("long cost_of_waiting len=%d, want 1..%d (%q)", n, decisionCostOfWaitingMaxRunes, a.CostOfWaiting)
	}
	assertNoMidWordCut(t, "long leads_to", a.Options[0].LeadsTo, longLeads)
	assertNoMidWordCut(t, "long cost_of_waiting", a.CostOfWaiting, longCost)
	if fullOptionLeadsTo(a, 0) != longLeads {
		t.Errorf("fullOptionLeadsTo(0) = %q, want %q", fullOptionLeadsTo(a, 0), longLeads)
	}
	if fullCostOfWaiting(a) != longCost {
		t.Errorf("fullCostOfWaiting = %q, want %q", fullCostOfWaiting(a), longCost)
	}
	if strings.Contains(a.EvidenceDetail, "Enable all: ") || strings.Contains(a.EvidenceDetail, longCost) {
		t.Errorf("EvidenceDetail should not be polluted with raw option/cost overflow:\n%s", a.EvidenceDetail)
	}
	after := posts()[before:]
	if len(after) != 1 {
		t.Fatalf("expected 1 card, got %d", len(after))
	}
	panelContent := extractCollapsibleContent(t, after[0])
	for _, want := range []string{"**Options**", "1. Enable all: " + longLeads, "2. Minimal: " + shortLeads, "Cost of waiting: " + longCost} {
		if !strings.Contains(panelContent, want) {
			t.Errorf("collapsible_panel missing localized option/cost detail %q:\n%s", want, panelContent)
		}
	}
	// Web/API clients also receive full untruncated leads_to and cost_of_waiting.
	ask := listedAsk(t, s, todo.ID)
	if ask == nil || ask["cost_of_waiting"] != longCost {
		t.Fatalf("listed ask.cost_of_waiting = %v, want %q", ask["cost_of_waiting"], longCost)
	}
	if opts, _ := ask["options"].([]any); len(opts) != 2 || opts[0].(map[string]any)["leads_to"] != longLeads {
		t.Fatalf("listed ask.options = %v, want option[0].leads_to = %q", ask["options"], longLeads)
	}
}

func extractCollapsibleContent(t *testing.T, cardJSON string) string {
	t.Helper()
	var card renderedCard
	if err := json.Unmarshal([]byte(cardJSON), &card); err != nil {
		t.Fatalf("unmarshal card: %v", err)
	}
	var out strings.Builder
	for _, el := range card.Body.Elements {
		if el["tag"] != "collapsible_panel" {
			continue
		}
		panelEls, _ := el["elements"].([]any)
		for _, pe := range panelEls {
			pm, _ := pe.(map[string]any)
			if c, ok := pm["content"].(string); ok {
				out.WriteString(c)
				out.WriteByte('\n')
			}
		}
	}
	return out.String()
}

// TestDecisionM2InvestigationFindingsLongNextClosure verifies MAJOR-1: a 121-200 rune investigation
// finding Next action can open a child needs_user decision and close needs_user_todo_id cleanly using
// BOTH legacy reason and new headline fields.
func TestDecisionM2InvestigationFindingsLongNextClosure(t *testing.T) {
	longNext := "Approve enabling the Region-B automated nightly pipeline on cluster-b for service-alpha and confirm whether read-only audit access should also be provisioned now"
	if n := utf8.RuneCountInString(longNext); n <= 120 || n > 200 {
		t.Fatalf("test fixture length = %d, want 121..200", n)
	}
	for _, mode := range []string{"legacy_reason", "new_headline"} {
		t.Run(mode, func(t *testing.T) {
			s, todo := findingTask(t, nil)
			finding := investigationFinding{
				ID:      "region-b-schedule",
				Summary: "Stage-1 backfill passed; nightly schedule and audit permissions await owner sign-off.",
				Next:    longNext,
				Source:  "service-alpha/rollout.md:42",
			}
			r := reportFindings(t, s, todo, []investigationFinding{finding})
			child := createRequestAndPiece(t, s, "conv1", "Decide Region-B schedule", "", todo.ID, nil)
			reviewArgs := map[string]any{
				"verdict":         "needs_user",
				"why_owner":       "irreversible",
				"recommend":       "Enable nightly",
				"options":         []DecisionOption{{Label: "Enable nightly", LeadsTo: "Activates daily run"}, {Label: "Keep paused", LeadsTo: "Holds rollout"}},
				"cost_of_waiting": "Delays next cycle",
			}
			if mode == "legacy_reason" {
				reviewArgs["reason"] = finding.Next
			} else {
				reviewArgs["headline"] = finding.Next
				reviewArgs["evidence_detail"] = "Backfill verified 1,516 rows with zero duplicates."
			}
			if _, err := reviewErr(s, child.ID, reviewArgs); err != nil {
				t.Fatalf("needs_user on unsupervised child piece failed: %v", err)
			}
			ask := askOf(s, child.ID)
			if ask == nil {
				t.Fatal("missing child ask")
			}
			if ask.Reason != longNext {
				t.Errorf("ask.Reason = %q, want exact unclipped f.Next %q", ask.Reason, longNext)
			}
			if n := utf8.RuneCountInString(ask.Headline); n == 0 || n > decisionHeadlineMaxRunes {
				t.Errorf("ask.Headline len = %d, want 1..%d (%q)", n, decisionHeadlineMaxRunes, ask.Headline)
			}
			disposition := findingDisposition{ID: finding.ID, NeedsUser: child.ID}
			if _, err := confirmTestFindings(s, todo.ID, r.Version, disposition); err != nil {
				t.Fatalf("confirmTestFindings failed while decision open: %v", err)
			}
			if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": reviewAccepted, "user_check": true}); err != nil {
				t.Fatalf("accepting parent investigation with open 150-rune finding decision failed: %v", err)
			}
		})
	}
}

// TestDecisionM2FullQuestionPreservesEvidenceAndNoDuplicate verifies MAJOR-2: decisionFullQuestion and
// Web/API listed asks never drop explicit evidence_detail when reason > 120 runes and never duplicate
// truncated headline prefixes.
func TestDecisionM2FullQuestionPreservesEvidenceAndNoDuplicate(t *testing.T) {
	t.Run("long reason plus explicit evidence_detail preserves both without duplication", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Ready for review.")
		longReason := "Stage-1 validation finished across all Region-B shards for service-alpha and we need your decision on whether to enable the automated nightly job starting tomorrow morning."
		explicitDetail := "Verification metrics: build 1.0.0.29 read 1,516/1,516 rows with zero tmp_* leftovers."
		longLeads := "Enables the automated 13:17 schedule on cluster-b, opens audit alerts for service-alpha, and archives stage-1 logs."
		longCost := "Waiting past 13:17 skips tomorrow's Region-B release slot and pushes downstream smoke tests by 24 hours."
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":         "needs_user",
			"why_owner":       whyPriority,
			"reason":          longReason,
			"evidence_detail": explicitDetail,
			"recommend":       "Enable nightly",
			"cost_of_waiting": longCost,
			"options": []map[string]string{
				{"label": "Enable nightly", "leads_to": longLeads},
				{"label": "Pause", "leads_to": "Keeps cluster-b manual."},
			},
		})
		a := askOf(s, todo.ID)
		got := decisionFullQuestion(a)
		if !strings.Contains(got, longReason) || !strings.Contains(got, explicitDetail) {
			t.Fatalf("decisionFullQuestion dropped reason or evidence_detail:\n%s", got)
		}
		if strings.Count(got, longReason) != 1 {
			t.Errorf("longReason duplicated in decisionFullQuestion:\n%s", got)
		}
		ask := listedAsk(t, s, todo.ID)
		if ask == nil || ask["question"] != got {
			t.Fatalf("listed ask.question = %v, want %q", ask["question"], got)
		}
		if ask["cost_of_waiting"] != longCost {
			t.Errorf("listed ask.cost_of_waiting = %v, want %q", ask["cost_of_waiting"], longCost)
		}
		if opts, _ := ask["options"].([]any); len(opts) != 2 || opts[0].(map[string]any)["leads_to"] != longLeads {
			t.Errorf("listed ask.options[0].leads_to = %v, want %q", ask["options"], longLeads)
		}
	})

	t.Run("long single-sentence headline mid-sentence split has zero duplication", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Ready for review.")
		longHead := "Should we proceed with activating the Region-B automated nightly pipeline on cluster-b for service-alpha while keeping the read-only permission ticket queued until Monday"
		extraDetail := "Audit checklist: zero schema drift across 1,516 rows."
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":         "needs_user",
			"why_owner":       whyPriority,
			"headline":        longHead,
			"evidence_detail": extraDetail,
			"recommend":       "Activate",
			"cost_of_waiting": "Delays next run.",
			"options": []map[string]string{
				{"label": "Activate", "leads_to": "Starts nightly run."},
				{"label": "Hold", "leads_to": "Stays paused."},
			},
		})
		a := askOf(s, todo.ID)
		got := decisionFullQuestion(a)
		want := longHead + "\n\n" + extraDetail
		if got != want {
			t.Fatalf("decisionFullQuestion =\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("truncated headline with equal reason replaces prefix from full first paragraph", func(t *testing.T) {
		fullSentence := "Should we proceed with activating the Region-B automated nightly pipeline on cluster-b for service-alpha?"
		head, overflow := splitDecisionText(fullSentence, 60)
		a := &acceptAsk{
			Headline:       head,
			Reason:         head,
			EvidenceDetail: overflow + "\n\nExtra metrics: 100% green.",
		}
		got := decisionFullQuestion(a)
		want := fullSentence + "\n\nExtra metrics: 100% green."
		if got != want {
			t.Fatalf("decisionFullQuestion =\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("distinct headline, distinct reason, and evidence_detail all preserved without duplication", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Ready for review.")
		const (
			headline = "Should we enable Region-B daily run?"
			reason   = "Backfill verified 1,516/1,516 rows with zero duplicates on cluster-b."
			detail   = "Audit checklist: build 1.0.0.29 left zero tmp_* tables."
		)
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":         "needs_user",
			"why_owner":       whyPriority,
			"headline":        headline,
			"reason":          reason,
			"evidence_detail": detail,
			"recommend":       "Enable",
			"cost_of_waiting": "Delays next run.",
			"options": []map[string]string{
				{"label": "Enable", "leads_to": "Starts daily run."},
				{"label": "Hold", "leads_to": "Stays paused."},
			},
		})
		a := askOf(s, todo.ID)
		want := headline + "\n\n" + reason + "\n\n" + detail
		if got := decisionFullQuestion(a); got != want {
			t.Fatalf("decisionFullQuestion =\n%q\nwant:\n%q", got, want)
		}
		ask := listedAsk(t, s, todo.ID)
		if ask == nil || ask["question"] != want || ask["headline"] != headline || ask["detail"] != reason+"\n\n"+detail {
			t.Fatalf("listed ask =\n%v\nwant question:\n%q\nand the headline and the rest apart (#23229)", ask, want)
		}
	})
}

// TestDecisionM2PriorDecisionReplyLongSingleSentence verifies MAJOR-3: a >120-rune single-sentence
// question already answered by the owner in Agent chat is still detected by priorDecisionReply
// without false misses from synthetic truncation ellipsis.
func TestDecisionM2PriorDecisionReplyLongSingleSentence(t *testing.T) {
	longQuestion := "Should we enable the automated Region-B daily schedule on cluster-b for service-alpha right after the maintenance window closes at 13:17 tomorrow afternoon"
	if utf8.RuneCountInString(longQuestion) <= 120 {
		t.Fatalf("expected >120 runes, got %d", utf8.RuneCountInString(longQuestion))
	}
	for _, field := range []string{"headline", "reason"} {
		t.Run(field, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			waitsForReview(t, s, f, todo.ID, "Waiting on owner reply.")
			askedAt := time.Now().Add(time.Second).UTC()
			repliedAt := askedAt.Add(time.Second)
			f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
				return map[string]any{
					"items": []proto.Item{
						{ID: "i1", Role: "assistant", Kind: proto.KindText, Text: longQuestion, TS: askedAt},
						{ID: "i2", Role: "user", Kind: proto.KindText, Text: "Yes, enable it right after maintenance.", TS: repliedAt},
					},
				}, nil
			})
			args := map[string]any{
				"verdict":         "needs_user",
				"why_owner":       whyPriority,
				field:             longQuestion,
				"recommend":       "Enable",
				"cost_of_waiting": "Delays schedule.",
				"options": []map[string]string{
					{"label": "Enable", "leads_to": "Starts daily run."},
					{"label": "Hold", "leads_to": "Stays manual."},
				},
			}
			res, err := reviewErr(s, todo.ID, args)
			if err != nil {
				t.Fatalf("reviewErr failed: %v", err)
			}
			// The owner's reply is kept with the decision and no card goes out (the answer's text is in
			// testdata/prompts/tool_results/task_review.golden).
			if a := askOf(s, todo.ID); a == nil || a.AgentReply == nil || !a.NoCard {
				t.Fatalf("priorDecisionReply missed >120-rune %s question; ask %+v, answer %q", field, a, res)
			}
		})
	}
}

// TestDecisionM2CollapsibleMarkdownIntegrity verifies MAJOR-5: truncated multiline code fences at the
// 2000-rune boundary and raw unclosed fences/bold markers in evidence_detail never break or swallow
// Options, Source & context, or clickable Evidence links inside the Feishu Collapsible panel.
func TestDecisionM2CollapsibleMarkdownIntegrity(t *testing.T) {
	needsLarkLayer(t)

	t.Run("2100-rune evidence_detail with json fence at boundary stays multiline and closed", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		f.mu.Lock()
		f.hello.Locale = string(i18n.En)
		f.mu.Unlock()
		preamble := strings.Repeat("Check summary line for service-alpha build 1.0.0.29 on cluster-b.\n", 28) // ~1876 runes
		jsonBlock := "```json\n{\n  \"cluster\": \"cluster-b\",\n  \"rows_verified\": 1516,\n  \"duplicates\": 0,\n  \"residual_tables\": [],\n  \"next_slot\": \"13:17\",\n  \"notes\": \"" + strings.Repeat("ok ", 80) + "\"\n}\n```"
		rawDetail := preamble + "\n" + jsonBlock
		if utf8.RuneCountInString(rawDetail) <= decisionEvidenceMaxRunes {
			t.Fatalf("fixture len = %d, want > %d", utf8.RuneCountInString(rawDetail), decisionEvidenceMaxRunes)
		}
		clipped := appendDecisionDetail(rawDetail)
		if n := utf8.RuneCountInString(clipped); n > decisionEvidenceMaxRunes {
			t.Errorf("clipped len = %d, want <= %d", n, decisionEvidenceMaxRunes)
		}
		if !strings.Contains(clipped, "```json\n{") {
			t.Errorf("multiline json fence was flattened:\n%s", clipped[max(0, len(clipped)-300):])
		}
		if !strings.HasSuffix(clipped, "\n```") {
			t.Errorf("truncated code fence was not closed:\n%s", clipped[max(0, len(clipped)-200):])
		}

		ask := acceptAsk{
			Conclusion:     true,
			Outcome:        outcomeDecide,
			Headline:       "Enable Region-B nightly pipeline?",
			Reason:         "Enable Region-B nightly pipeline?",
			EvidenceDetail: clipped,
			Recommend:      "Enable",
			WhyOwner:       whyPriority,
			Options: []DecisionOption{
				{Label: "Enable", LeadsTo: "Starts daily run on cluster-b…"},
				{Label: "Hold", LeadsTo: "Keeps manual mode."},
				{Label: "Dry run", LeadsTo: "Runs shadow checks only."},
			},
			OptionLeadsFull: []string{"Starts daily automated run on cluster-b at 13:17 and notifies service-alpha reviewers.", "", ""},
			CostOfWaiting:   "Delays tomorrow's rollout slot.",
			Link:            "https://code.example.com/team/service-alpha/-/merge_requests/102",
			From:            &askFrom{Title: "Region-B rollout", Message: "Verify backfill and confirm nightly schedule.", At: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)},
			AskedAt:         time.Now().UTC(),
		}
		js := s.conclusionCard(context.Background(), todo, ask).JSON()
		panel := extractCollapsibleContent(t, js)
		optIdx := strings.Index(panel, "**Options**")
		ctxIdx := strings.Index(panel, "**Source & context**")
		linkIdx := strings.Index(panel, "](https://code.example.com/team/service-alpha/-/merge_requests/102)")
		if optIdx < 0 || ctxIdx < 0 || linkIdx < 0 {
			t.Fatalf("collapsible panel missing trailing sections (opt=%d ctx=%d link=%d):\n%s", optIdx, ctxIdx, linkIdx, panel)
		}
		if countMarkdownFences(panel[:optIdx])%2 != 0 {
			t.Errorf("unclosed code fence before **Options** in collapsible panel:\n%s", panel)
		}
	})

	t.Run("raw unclosed fence and bold markers in short evidence_detail are closed before Options", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		f.mu.Lock()
		f.hello.Locale = string(i18n.En)
		f.mu.Unlock()
		ask := acceptAsk{
			Conclusion:     true,
			Outcome:        outcomeDecide,
			Headline:       "Approve config rollout?",
			Reason:         "Approve config rollout?",
			EvidenceDetail: "Summary with **unclosed bold\n\n```yaml\nmode: canary\nreplicas: 3",
			Recommend:      "Approve",
			WhyOwner:       whyPriority,
			Options: []DecisionOption{
				{Label: "Approve", LeadsTo: "Applies config to cluster-b…"},
				{Label: "Hold", LeadsTo: "Leaves config untouched."},
				{Label: "Staging only", LeadsTo: "Applies config to staging only."},
			},
			OptionLeadsFull: []string{"Applies canary config to cluster-b and rolls out across all three service-alpha replicas.", "", ""},
			CostOfWaiting:   "Blocks release window.",
			Link:            "https://code.example.com/team/service-alpha/-/merge_requests/108",
			From:            &askFrom{Title: "Config rollout", Message: "Apply canary config.", At: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)},
			AskedAt:         time.Now().UTC(),
		}
		js := s.conclusionCard(context.Background(), todo, ask).JSON()
		panel := extractCollapsibleContent(t, js)
		optIdx := strings.Index(panel, "**Options**")
		if optIdx < 0 {
			t.Fatalf("missing **Options** section:\n%s", panel)
		}
		beforeOpts := panel[:optIdx]
		if !strings.Contains(beforeOpts, "**unclosed bold**") {
			t.Errorf("unclosed bold was not closed before fence/Options:\n%s", beforeOpts)
		}
		if countMarkdownFences(beforeOpts)%2 != 0 {
			t.Errorf("unclosed code fence leaked into Options/Context/Link:\n%s", panel)
		}
		if !strings.Contains(panel[optIdx:], "**Source & context**") || !strings.Contains(panel[optIdx:], "](https://code.example.com/team/service-alpha/-/merge_requests/108)") {
			t.Errorf("trailing context/link missing after Options:\n%s", panel[optIdx:])
		}
	})

	t.Run("clipMultilineWordSafe strictly enforces maxRunes when raw clip stops short before closing fence", func(t *testing.T) {
		// Construct a fenced block where clipMultilineRaw stops a couple runes short of maxRunes
		// (because the next line/token does not fit) and closeOpenMarkdown adds "\n```" (+4 runes).
		input := "Intro summary.\n```json\n{\"cluster\": \"cluster-b\"}\n{\"rows\": 1516}\n{\"status\": \"verified_green\"}\n```"
		for maxRunes := 35; maxRunes <= 75; maxRunes++ {
			got := clipMultilineWordSafe(input, maxRunes)
			if n := utf8.RuneCountInString(got); n > maxRunes {
				t.Fatalf("maxRunes=%d: clipMultilineWordSafe returned %d runes (> %d):\n%q", maxRunes, n, maxRunes, got)
			}
			if countMarkdownFences(got)%2 != 0 {
				t.Fatalf("maxRunes=%d: unclosed fence after clipMultilineWordSafe:\n%q", maxRunes, got)
			}
		}
	})
}

func countMarkdownFences(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			n++
		}
	}
	return n
}

// TestDecisionM2ThreeOptionAutoTakeDeadlineVisibleOutsideCollapsible verifies MINOR-4: on a 3-option
// decision card, the auto-execution countdown always renders visibly outside the collapsed Panel
// (in Meta when it fits decisionCardMetaMaxRunes, or as a Note right below the buttons when a longer
// deadline overflows Meta) while pre-button visible text stays <= decisionCardFirstScreenMaxRunes.
func TestDecisionM2ThreeOptionAutoTakeDeadlineVisibleOutsideCollapsible(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, _, _ := conclusionService(t, false)
	f.mu.Lock()
	f.hello.Locale = string(i18n.En)
	f.mu.Unlock()
	deadline := time.Now().Add(4 * time.Hour).UTC()
	ask := acceptAsk{
		Conclusion: true,
		Outcome:    outcomeDecide,
		Headline:   "Approve enabling Region-B automated nightly schedule on cluster-b for service-alpha now?",
		Reason:     "Approve enabling Region-B automated nightly schedule on cluster-b for service-alpha now?",
		Recommend:  "Enable nightly",
		WhyOwner:   whyPriority,
		Deadline:   deadline,
		Reversible: true,
		Options: []DecisionOption{
			{Label: "Enable nightly", LeadsTo: "Activates 13:17 daily run on cluster-b."},
			{Label: "Staging first", LeadsTo: "Runs 24h shadow check before production."},
			{Label: "Keep paused", LeadsTo: "Leaves schedule disabled until review."},
		},
		CostOfWaiting: "Delays tomorrow's 13:17 slot.",
		AskedAt:       time.Now().UTC(),
	}
	js := s.conclusionCard(context.Background(), todo, ask).JSON()
	var card renderedCard
	if err := json.Unmarshal([]byte(js), &card); err != nil {
		t.Fatal(err)
	}
	wantDeadline := ask.deadlineText(i18n.En, s.location(context.Background()), time.Now(), todo.Agents)
	if wantDeadline == "" {
		t.Fatal("expected non-empty auto-take deadline text")
	}

	btnIdx := -1
	visibleRunes := 0
	deadlineVisibleOutsidePanel := false
	for i, el := range card.Body.Elements {
		tag, _ := el["tag"].(string)
		switch tag {
		case "markdown":
			if btnIdx < 0 {
				content, _ := el["content"].(string)
				visibleRunes += visibleCardMarkdownRunes(content)
				if strings.Contains(content, wantDeadline) {
					deadlineVisibleOutsidePanel = true
				}
			}
		case "div":
			txt, _ := el["text"].(map[string]any)
			content, _ := txt["content"].(string)
			if btnIdx < 0 {
				visibleRunes += utf8.RuneCountInString(content)
			}
			if strings.Contains(content, wantDeadline) {
				deadlineVisibleOutsidePanel = true
			}
		case "column_set":
			if btnIdx < 0 {
				btnIdx = i
			}
		}
	}
	if btnIdx < 0 {
		t.Fatalf("missing action buttons row:\n%s", js)
	}
	if visibleRunes > decisionCardFirstScreenMaxRunes {
		t.Errorf("visible runes before buttons = %d, want <= %d", visibleRunes, decisionCardFirstScreenMaxRunes)
	}
	if !deadlineVisibleOutsidePanel {
		t.Errorf("auto-take deadline %q was hidden instead of shown outside collapsible_panel:\n%s", wantDeadline, js)
	}
	if panel := extractCollapsibleContent(t, js); strings.Contains(panel, wantDeadline) {
		t.Errorf("auto-take deadline should stay outside collapsible_panel, not hidden inside:\n%s", panel)
	}

	t.Run("long deadline overflowing Meta falls back to post-button Note outside Panel", func(t *testing.T) {
		longAsk := acceptAsk{
			Conclusion: true,
			Outcome:    outcomeDecide,
			Headline:   "Resume the stopped worker for Region-B backfill verification?",
			Reason:     "Resume the stopped worker for Region-B backfill verification?",
			Recommend:  "Resume the agent in its terminal",
			WhyOwner:   whyPriority,
			Deadline:   deadline,
			Reversible: true,
			Options: []DecisionOption{
				{Label: "Resume the agent in its terminal", LeadsTo: "Continues backfill checks in the active terminal."},
				{Label: "Hold", LeadsTo: "Leaves the worker paused until next window."},
			},
			CostOfWaiting: "Delays tomorrow's 13:17 slot.",
			AskedAt:       time.Now().UTC(),
		}
		wantLongDeadline := longAsk.deadlineText(i18n.En, s.location(context.Background()), time.Now(), todo.Agents)
		if n := utf8.RuneCountInString(wantLongDeadline); n <= decisionCardMetaMaxRunes {
			t.Fatalf("expected deadline len > %d to exercise Meta overflow fallback, got %d (%q)", decisionCardMetaMaxRunes, n, wantLongDeadline)
		}
		longJS := s.conclusionCard(context.Background(), todo, longAsk).JSON()
		assertStyledDecisionPanelAndCardLimits(t, longJS, false)
		var longCard renderedCard
		if err := json.Unmarshal([]byte(longJS), &longCard); err != nil {
			t.Fatal(err)
		}
		longBtnIdx := -1
		inPreButtonMeta := false
		inPostButtonNote := false
		for i, el := range longCard.Body.Elements {
			tag, _ := el["tag"].(string)
			switch tag {
			case "column_set":
				if longBtnIdx < 0 {
					longBtnIdx = i
				}
			case "markdown":
				if longBtnIdx < 0 {
					if content, _ := el["content"].(string); strings.Contains(content, wantLongDeadline) {
						inPreButtonMeta = true
					}
				}
			case "div":
				if longBtnIdx >= 0 {
					txt, _ := el["text"].(map[string]any)
					if content, _ := txt["content"].(string); strings.Contains(content, wantLongDeadline) {
						inPostButtonNote = true
					}
				}
			}
		}
		if longBtnIdx < 0 {
			t.Fatalf("missing action buttons row:\n%s", longJS)
		}
		if inPreButtonMeta {
			t.Errorf("oversized deadline should overflow Meta rather than render before buttons:\n%s", longJS)
		}
		if !inPostButtonNote {
			t.Errorf("oversized deadline %q missing from post-button Note div:\n%s", wantLongDeadline, longJS)
		}
		if panel := extractCollapsibleContent(t, longJS); strings.Contains(panel, wantLongDeadline) {
			t.Errorf("oversized deadline must not be hidden inside collapsible_panel:\n%s", panel)
		}
	})
}

// TestDecisionM2ConsumerConsistency verifies MINOR-5 across all 5 consumer sites:
// restated (legacy >120-rune prev.Reason), signalDecision (full question/options/cost),
// outside_decisions fingerprint past 80 runes, 0-option clipped Recommend preservation, and
// askConclusion keeping Headline+EvidenceDetail separate from Note.
func TestDecisionM2ConsumerConsistency(t *testing.T) {
	t.Run("restated catches legacy persisted >120-rune Reason", func(t *testing.T) {
		longQ := "Should we enable the automated Region-B daily schedule on cluster-b for service-alpha and keep the read-only permission ticket open until Monday?"
		todo := Todo{
			ID: "todo_restated",
			Supervision: &Supervision{
				Reviews: []TaskReview{{
					Verdict:       reviewNeedsUser,
					WhyOwner:      whyPriority,
					Reason:        longQ, // pre-M2 persisted record without Headline
					OwnerResponse: respondDecideYourself,
				}},
			},
		}
		d, err := readDecisionSpec(decisionSpec{
			WhyOwner:      whyPriority,
			Headline:      longQ,
			Recommend:     "Enable",
			CostOfWaiting: "Delays next run.",
			Options:       []DecisionOption{{Label: "Enable", LeadsTo: "Starts run."}, {Label: "Hold", LeadsTo: "Stays paused."}},
		}, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := restated(todo, reviewNeedsUser, d); err == nil {
			t.Fatal("restated failed to reject repeated >120-rune decision against legacy prev.Reason")
		}
	})

	t.Run("signalDecision carries full question, option leads_to, and cost_of_waiting", func(t *testing.T) {
		s, _, _, _, _ := conclusionService(t, false)
		ask := &acceptAsk{
			Headline:          "Enable Region-B nightly?",
			Reason:            "Enable Region-B nightly?",
			EvidenceDetail:    "Backfill verified 1,516 rows with zero duplicates.",
			Recommend:         "Enable",
			WhyOwner:          whyPriority,
			Options:           []DecisionOption{{Label: "Enable", LeadsTo: "Starts daily run…"}},
			OptionLeadsFull:   []string{"Starts daily automated schedule on cluster-b and notifies service-alpha reviewers."},
			CostOfWaiting:     "Delays tomorrow's slot…",
			CostOfWaitingFull: "Delays tomorrow's 13:17 cluster-b rollout slot and pushes verification by 24h.",
		}
		sig := s.signalDecision(context.Background(), ask)
		if !strings.Contains(sig.Question, ask.Headline) || !strings.Contains(sig.Question, ask.EvidenceDetail) {
			t.Errorf("signalDecision.Question = %q, want headline + evidence_detail", sig.Question)
		}
		if sig.Cost != ask.CostOfWaitingFull {
			t.Errorf("signalDecision.Cost = %q, want %q", sig.Cost, ask.CostOfWaitingFull)
		}
		if len(sig.Options) != 1 || sig.Options[0].LeadsTo != ask.OptionLeadsFull[0] {
			t.Errorf("signalDecision.Options = %+v, want full LeadsTo", sig.Options)
		}
	})

	t.Run("outside_decisions fingerprint distinguishes tails past 80 runes", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		prefix := "Enables the automated Region-B daily schedule on cluster-b at 13:17 for team "
		in1 := outsideFixture()
		in1.Ref = "m2-tail-conflict"
		in1.Options[0].LeadsTo = prefix + "alpha with canary rollback enabled."
		in1.CostOfWaiting = "Holding delays tomorrow's 13:17 cluster-b rollout slot and blocks smoke suite A."
		_ = raiseOutside(t, e, "nightly", in1)

		in2 := in1
		in2.Options = append([]assistantwire.OutsideDecisionOption(nil), in1.Options...)
		in2.Options[0].LeadsTo = prefix + "beta with full production cutover."
		code, out := outsideCall(t, e, "nightly", "POST", "/api/v1/decisions", in2)
		if code != http.StatusConflict || out.Code != "decision_ref_conflict" {
			t.Fatalf("expected 409 decision_ref_conflict for different leads_to tail past 80 runes, got %d %+v", code, out)
		}
	})

	t.Run("0-option clipped recommendText is preserved in collapsible panel", func(t *testing.T) {
		needsLarkLayer(t)
		s, f, todo, _, _ := conclusionService(t, false)
		f.mu.Lock()
		f.hello.Locale = string(i18n.En)
		f.mu.Unlock()
		longRec := "Enable the staged Region-B rollout on cluster-b first and hold read-only audit provisioning until Monday morning review"
		ask := acceptAsk{
			Conclusion: true,
			Outcome:    outcomeDecide,
			Headline:   "Should we start the Region-B rollout now with the staged verification guardrails enabled across service-alpha?",
			Reason:     "Should we start the Region-B rollout now with the staged verification guardrails enabled across service-alpha?",
			Recommend:  longRec,
			WhyOwner:   whyPriority,
			AskedAt:    time.Now().UTC(),
		}
		js := s.conclusionCard(context.Background(), todo, ask).JSON()
		panel := extractCollapsibleContent(t, js)
		if !strings.Contains(panel, longRec) {
			t.Errorf("clipped 0-option recommendText was lost instead of preserved in collapsible panel:\n%s", panel)
		}
	})

	t.Run("askConclusion with Headline and Note does not pollute Reason or drop EvidenceDetail", func(t *testing.T) {
		s, _, todo, _, _ := conclusionService(t, false)
		s.askConclusion(context.Background(), todo, conclusionInput{
			Outcome:        outcomeDecide,
			Headline:       "Approve Region-B daily schedule?",
			EvidenceDetail: "Backfill passed: 1,516/1,516 rows verified.",
			Note:           "Internal supervisor review memo that must not replace Headline",
			Recommend:      "Enable",
			Decision: reviewDecision{
				WhyOwner:      whyPriority,
				Recommend:     "Enable",
				CostOfWaiting: "Delays next run.",
				Options:       []DecisionOption{{Label: "Enable", LeadsTo: "Starts daily run."}, {Label: "Hold", LeadsTo: "Stays paused."}},
			},
		})
		a := askOf(s, todo.ID)
		if a == nil {
			t.Fatal("missing ask")
		}
		if a.Reason != "Approve Region-B daily schedule?" {
			t.Errorf("ask.Reason = %q, expected Headline (not Note)", a.Reason)
		}
		full := decisionFullQuestion(a)
		if !strings.Contains(full, "Approve Region-B daily schedule?") || !strings.Contains(full, "1,516/1,516 rows verified.") {
			t.Errorf("decisionFullQuestion lost Headline or EvidenceDetail: %q", full)
		}
	})
}

func dbWorkBlocked(machine, session, did string) db.SessionWork {
	return db.SessionWork{
		MachineID: machine,
		SessionID: session,
		Work: proto.WorkState{
			Line:     "Waiting on owner decision",
			Closeout: &proto.Closeout{Status: proto.CloseoutBlocked, Did: []string{did}},
		},
	}
}

func firstBehavior(btn map[string]any) (kind, defaultURL string) {
	behs, _ := btn["behaviors"].([]any)
	if len(behs) == 0 {
		return "", ""
	}
	b, _ := behs[0].(map[string]any)
	kind, _ = b["type"].(string)
	defaultURL, _ = b["default_url"].(string)
	return kind, defaultURL
}

// TestDecisionCardDirectTodoLinkAndNoDeadOverflow verifies:
//   - Direct clickable Persona to-do PageBtn (open_url + desktop SidebarURL) appears on decision cards in BOTH pending
//     and resolved states across en/zh-Hans/ja when the hub has a valid http(s) public_url (including sub-paths);
//   - The Persona to-do button is omitted when public_url is unset or non-http(s);
//   - External evidence a.Link renders as a distinct open_url LinkBtn (deduplicated when equal to the to-do URL, omitted
//     when non-http(s)) and NEVER appears inside a callback overflow with multi_url/"_open";
//   - Pre-button visible runes remain <= decisionCardFirstScreenMaxRunes and 4+ options overflow remains callback-only.
func TestDecisionCardDirectTodoLinkAndNoDeadOverflow(t *testing.T) {
	needsLarkLayer(t)
	const extURL = "https://example.invalid/team/service-alpha/merge_requests/42"

	collectOpenURLButtons := func(t *testing.T, js string) map[string]map[string]any {
		t.Helper()
		var card renderedCard
		if err := json.Unmarshal([]byte(js), &card); err != nil {
			t.Fatalf("unmarshal card: %v", err)
		}
		out := map[string]map[string]any{}
		for _, el := range card.Body.Elements {
			if el["tag"] != "column_set" {
				continue
			}
			cols, _ := el["columns"].([]any)
			for _, rawCol := range cols {
				col, _ := rawCol.(map[string]any)
				els, _ := col["elements"].([]any)
				for _, rawBtn := range els {
					b, _ := rawBtn.(map[string]any)
					if b["tag"] != "button" {
						continue
					}
					behs, _ := b["behaviors"].([]any)
					if len(behs) == 0 {
						continue
					}
					beh, _ := behs[0].(map[string]any)
					if beh["type"] != "open_url" {
						continue
					}
					txt, _ := b["text"].(map[string]any)
					label, _ := txt["content"].(string)
					out[label] = beh
				}
			}
		}
		return out
	}

	t.Run("pending and resolved states across locales with hub URL and external link", func(t *testing.T) {
		for _, tc := range []struct {
			lang          i18n.Lang
			wantTodoLabel string
			wantExtLabel  string
		}{
			{i18n.En, "Open the to-do", "Take a look"},
			{i18n.ZhHans, "打开待办", "去看看"},
			{i18n.Ja, "ToDo を開く", "見てみる"},
		} {
			for _, resolved := range []bool{false, true} {
				stateName := "pending"
				if resolved {
					stateName = "resolved"
				}
				t.Run(string(tc.lang)+"/"+stateName, func(t *testing.T) {
					s, f, todo, _, _ := conclusionService(t, false)
					withWebBot(f, "https://hub.example.invalid/persona/")
					f.mu.Lock()
					f.hello.Locale = string(tc.lang)
					f.mu.Unlock()
					now := time.Now().UTC()
					ask := acceptAsk{
						Conclusion: true,
						Outcome:    outcomeDecide,
						Headline:   "Enable daily schedule on cluster-b?",
						Reason:     "Enable daily schedule on cluster-b?",
						Recommend:  "Enable all",
						WhyOwner:   whyPriority,
						Options: []DecisionOption{
							{Label: "Enable all", LeadsTo: "Starts daily run and audit request."},
							{Label: "Schedule only", LeadsTo: "Starts daily run only."},
							{Label: "Dry run", LeadsTo: "Runs shadow check only."},
							{Label: "Hold both", LeadsTo: "Keeps everything paused."},
						},
						CostOfWaiting: "Delays next run.",
						Link:          extURL,
						AskedAt:       now.Add(-time.Minute),
					}
					if resolved {
						ask.AcceptedAt = now
						ask.Superseded = true
						ask.SupersededReason = "Updated after latest check"
					}
					js := s.conclusionCard(context.Background(), todo, ask).JSON()
					if err := botcard.ValidateOverflowActions(js); err != nil {
						t.Fatalf("overflow invariant failed: %v\n%s", err, js)
					}
					if strings.Contains(js, `"multi_url"`) || strings.Contains(js, `"_open"`) {
						t.Fatalf("card emitted dead overflow URL payload:\n%s", js)
					}
					if resolved && (strings.Contains(js, `"type":"callback"`) || strings.Contains(js, `"tag":"overflow"`)) {
						t.Fatalf("resolved card retained callback/overflow actions:\n%s", js)
					}
					if !resolved {
						if !strings.Contains(js, `"tag":"overflow"`) {
							t.Fatalf("pending 4-option card missing callback overflow menu:\n%s", js)
						}
						// Enforce M2's pre-button first-screen visible rune budget (<= decisionCardFirstScreenMaxRunes).
						var card renderedCard
						if err := json.Unmarshal([]byte(js), &card); err != nil {
							t.Fatalf("unmarshal card: %v", err)
						}
						visibleRunes := 0
						for _, el := range card.Body.Elements {
							tag, _ := el["tag"].(string)
							if tag == "column_set" {
								break
							}
							if tag == "markdown" {
								content, _ := el["content"].(string)
								visibleRunes += visibleCardMarkdownRunes(content)
							}
						}
						if visibleRunes > decisionCardFirstScreenMaxRunes {
							t.Errorf("pending card visible runes before buttons = %d, want <= %d", visibleRunes, decisionCardFirstScreenMaxRunes)
						}
					}
					wantTodoURL := "https://hub.example.invalid/persona/todos/" + todo.ID
					links := collectOpenURLButtons(t, js)
					todoBeh, ok := links[tc.wantTodoLabel]
					if !ok || todoBeh["default_url"] != wantTodoURL || todoBeh["pc_url"] != botcard.SidebarURL(wantTodoURL) {
						t.Fatalf("todo button = %v (present=%v), want default_url=%q pc_url=%q; all links=%v",
							todoBeh, ok, wantTodoURL, botcard.SidebarURL(wantTodoURL), links)
					}
					extBeh, ok := links[tc.wantExtLabel]
					if !ok || extBeh["default_url"] != extURL {
						t.Fatalf("external link button = %v (present=%v), want %q; all links=%v", extBeh, ok, extURL, links)
					}
				})
			}
		}
	})

	t.Run("omits todo link when hub public_url is unset, empty-host, has whitespace, or non-http(s), keeps valid external link", func(t *testing.T) {
		for _, badWeb := range []string{
			"",
			"persona://open",
			"javascript:alert(1)",
			"hub.example.invalid",
			"https://",
			"https://:443",
			"https://:443/persona",
			"https://hub.example.invalid/has space",
			"https://hub.example.invalid/has\ttab",
		} {
			t.Run("web="+badWeb, func(t *testing.T) {
				s, f, todo, _, _ := conclusionService(t, false)
				withWebBot(f, badWeb)
				f.mu.Lock()
				f.hello.Locale = string(i18n.En)
				f.mu.Unlock()
				ask := acceptAsk{
					Conclusion: true,
					Outcome:    outcomeDecide,
					Headline:   "Approve rollout?",
					Reason:     "Approve rollout?",
					Recommend:  "Approve",
					WhyOwner:   whyPriority,
					Options:    []DecisionOption{{Label: "Approve", LeadsTo: "Ships."}, {Label: "Hold", LeadsTo: "Waits."}},
					Link:       extURL,
					AskedAt:    time.Now().UTC(),
				}
				js := s.conclusionCard(context.Background(), todo, ask).JSON()
				if err := botcard.ValidateOverflowActions(js); err != nil {
					t.Fatalf("overflow invariant failed: %v", err)
				}
				links := collectOpenURLButtons(t, js)
				if _, hasTodo := links["Open the to-do"]; hasTodo {
					t.Errorf("invalid public_url %q emitted todo button: %v", badWeb, links)
				}
				if links["Take a look"]["default_url"] != extURL {
					t.Errorf("external link missing when public_url=%q: %v", badWeb, links)
				}
			})
		}
	})

	t.Run("deduplicates normalized todo URLs, trims todo id and external links, and omits invalid external links", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		withWebBot(f, "https://hub.example.invalid")
		f.mu.Lock()
		f.hello.Locale = string(i18n.En)
		f.mu.Unlock()
		todoURL := "https://hub.example.invalid/todos/" + todo.ID

		// Equivalent URLs (exact, trailing slash, uppercase scheme/host, surrounding whitespace) must never duplicate.
		for _, equiv := range []string{
			todoURL,
			todoURL + "/",
			"HTTPS://HUB.EXAMPLE.INVALID/todos/" + todo.ID,
			"  HTTPS://HUB.EXAMPLE.INVALID/todos/" + todo.ID + "/  ",
		} {
			sameAsk := acceptAsk{
				Conclusion: true,
				Outcome:    outcomeDecide,
				Headline:   "Approve rollout?",
				Reason:     "Approve rollout?",
				Recommend:  "Approve",
				WhyOwner:   whyPriority,
				Link:       equiv,
				AskedAt:    time.Now().UTC(),
			}
			sameJS := s.conclusionCard(context.Background(), todo, sameAsk).JSON()
			sameLinks := collectOpenURLButtons(t, sameJS)
			if len(sameLinks) != 1 || sameLinks["Open the to-do"]["default_url"] != todoURL {
				t.Fatalf("equiv=%q: expected single deduplicated todo button, got %v", equiv, sameLinks)
			}
		}

		// Whitespace around todo.ID is trimmed before building /todos/<id>.
		paddedTodo := todo
		paddedTodo.ID = "  " + todo.ID + "  "
		paddedAsk := acceptAsk{
			Conclusion: true,
			Outcome:    outcomeDecide,
			Headline:   "Approve rollout?",
			Reason:     "Approve rollout?",
			Recommend:  "Approve",
			WhyOwner:   whyPriority,
			AskedAt:    time.Now().UTC(),
		}
		paddedLinks := collectOpenURLButtons(t, s.conclusionCard(context.Background(), paddedTodo, paddedAsk).JSON())
		if len(paddedLinks) != 1 || paddedLinks["Open the to-do"]["default_url"] != todoURL {
			t.Fatalf("padded todo.ID produced %v, want %q", paddedLinks, todoURL)
		}

		// Empty, non-http(s), port-only empty-hostname, or embedded-whitespace external links are omitted.
		for _, link := range []string{"", "javascript:alert(1)", "https://:443/mr/1", "https://example.invalid/mr/1 2"} {
			ask := paddedAsk
			ask.Link = link
			js := s.conclusionCard(context.Background(), todo, ask).JSON()
			links := collectOpenURLButtons(t, js)
			if len(links) != 1 || links["Open the to-do"]["default_url"] != todoURL {
				t.Fatalf("a.Link=%q: expected only todo button, got %v", link, links)
			}
			if strings.Contains(js, "javascript:alert") {
				t.Fatalf("javascript link leaked into card: %s", js)
			}
		}

		// Non-decision conclusionCard trims surrounding whitespace on a.Link before building the LinkBtn.
		doneAsk := acceptAsk{
			Conclusion: true,
			Outcome:    outcomeDone,
			Reason:     "Verified end-to-end.",
			Link:       "  " + extURL + "  ",
			AskedAt:    time.Now().UTC(),
		}
		doneLinks := collectOpenURLButtons(t, s.conclusionCard(context.Background(), todo, doneAsk).JSON())
		if doneLinks["Take a look"]["default_url"] != extURL {
			t.Fatalf("non-decision conclusionCard did not trim a.Link: got %v, want %q", doneLinks, extURL)
		}
	})
}

// TestDecisionCardDecoupledBudgetRealisticChineseAndMixedOptions verifies that a 75-110 rune headline
// NEVER starves 3 realistic Chinese or mixed CJK+English options into 10-char stubs: all 3 option
// labels and concise leads_to render completely on first screen, while long background/evidence/links
// stay inside the bordered+chevron collapsed Panel.
func TestDecisionCardDecoupledBudgetRealisticChineseAndMixedOptions(t *testing.T) {
	needsLarkLayer(t)
	const (
		mrURL          = "https://code.example.com/team/service-alpha/-/merge_requests/204"
		historicalDump = "Pending work list: 1. Gateway retry audit 2. Region-B phased rollout 3. Worker shard balance 4. Alert noise cleanup 5. Weekly metrics table"
		metricsDetail  = "Backfill verification passed on build 2.4.1 (1,240/1,240 rows matched, zero duplicates, zero staging leftovers across shard-1 and shard-2)."
	)

	cases := []struct {
		name     string
		lang     i18n.Lang
		headline string
		cost     string
		options  []map[string]string
		rec      string
	}{
		{
			name:     "realistic 3-option Chinese decision with 80-rune headline",
			lang:     i18n.ZhHans,
			headline: "阶段一全量补跑与四向回读已全部通过校验（二十个批次零重复、零残表、零数据偏移），是否现在同步开启每日定时日跑、提交年度只读审计权限申请并通知评审人完成合并终审？",
			cost:     "暂不拍板不影响已落库数据，仅推迟明日定时任务与合并终审。",
			rec:      "全开日跑并提交权限申请",
			options: []map[string]string{
				{"label": "全开日跑并提交权限申请", "leads_to": "开启每日定时日跑、提交年度只读权限工单并通知评审人完成终审合并。"},
				{"label": "仅开启定时日跑暂不申请权限", "leads_to": "先恢复每日定时日跑并推动代码终审合并，只读权限等下周审计复核后再提。"},
				{"label": "保持暂停仅送审代码改动", "leads_to": "仅请评审人审核当前代码改动，定时日跑继续暂停且暂不提交权限工单。"},
			},
		},
		{
			name:     "realistic 3-option mixed CJK and English decision with 90-rune headline",
			lang:     i18n.ZhHans,
			headline: "Region-B cluster-b 阶段一校验已达标（service-alpha build 2.4.1 全部通过），是否立即切换至每日 13:17 自动调度并申请只读审计权限？",
			cost:     "延迟拍板仅顺延下一个 13:17 调度窗口，不影响现有线上流量。",
			rec:      "启用 cluster-b 日跑 + 提交审计权限",
			options: []map[string]string{
				{"label": "启用 cluster-b 日跑 + 提交审计权限", "leads_to": "恢复 cluster-b 每日 13:17 调度、提交 365 天只读审计工单并触发 MR !204 终审。"},
				{"label": "仅启用 cluster-b 每日调度", "leads_to": "开启 cluster-b 13:17 自动调度并发送 MR !204 终审，跳过只读审计工单。"},
				{"label": "维持手动模式仅合入代码", "leads_to": "保持 cluster-b 暂停状态并跳过权限工单，只推动 MR !204 合并到主分支。"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if n := utf8.RuneCountInString(tc.headline); n < 70 || n > 110 {
				t.Fatalf("fixture headline len = %d, want 70..110", n)
			}
			s, f, todo, posts, _ := conclusionService(t, false)
			f.mu.Lock()
			f.hello.Locale = string(tc.lang)
			f.mu.Unlock()
			s.tbriefs.mu.Lock()
			if tb := s.tbriefs.briefs[s.tbriefs.links[todo.ID].Brief]; tb != nil {
				tb.rec.StartedBy = briefByOwner
				tb.rec.Request = &BriefRequest{Text: historicalDump, At: time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)}
			}
			s.tbriefs.mu.Unlock()

			waitsForReview(t, s, f, todo.ID, "Ready for decision.")
			before := len(posts())
			reviewTask(t, s, todo.ID, map[string]any{
				"verdict":         "needs_user",
				"why_owner":       whyVisible,
				"headline":        tc.headline,
				"evidence_detail": metricsDetail,
				"recommend":       tc.rec,
				"options":         tc.options,
				"cost_of_waiting": tc.cost,
				"link":            mrURL,
			})

			after := posts()[before:]
			if len(after) != 1 {
				t.Fatalf("posted %d cards, want 1", len(after))
			}
			js := after[0]
			assertStyledDecisionPanelAndCardLimits(t, js, true)

			var card renderedCard
			if err := json.Unmarshal([]byte(js), &card); err != nil {
				t.Fatalf("unmarshal card: %v", err)
			}
			var preButtonBlocks []string
			btnIdx := -1
			for i, el := range card.Body.Elements {
				tag, _ := el["tag"].(string)
				if tag == "column_set" {
					btnIdx = i
					break
				}
				if tag == "markdown" {
					content, _ := el["content"].(string)
					preButtonBlocks = append(preButtonBlocks, html.UnescapeString(content))
				}
			}
			if btnIdx < 0 || len(preButtonBlocks) < 2 {
				t.Fatalf("unexpected pre-button layout (btnIdx=%d blocks=%d):\n%s", btnIdx, len(preButtonBlocks), js)
			}
			headBlock, optBlock := preButtonBlocks[0], preButtonBlocks[1]
			if !strings.Contains(headBlock, tc.headline) {
				t.Errorf("headline was truncated:\ngot:  %q\nwant: %q", headBlock, tc.headline)
			}
			if strings.Contains(optBlock, "…") {
				t.Errorf("realistic 3-option block should not chop options with ellipsis:\n%s", optBlock)
			}
			for _, o := range tc.options {
				if !strings.Contains(optBlock, o["label"]) {
					t.Errorf("options block missing full label %q:\n%s", o["label"], optBlock)
				}
				if !strings.Contains(optBlock, o["leads_to"]) {
					t.Errorf("options block missing full leads_to %q:\n%s", o["leads_to"], optBlock)
				}
			}
			firstScreen := strings.Join(preButtonBlocks, "\n")
			for _, hidden := range []string{"1,240/1,240", "Gateway retry audit", "Weekly metrics table", mrURL} {
				if strings.Contains(firstScreen, hidden) {
					t.Errorf("first screen leaked background/evidence %q:\n%s", hidden, firstScreen)
				}
			}
			panel := extractCollapsibleContent(t, js)
			for _, wantInPanel := range []string{"1,240/1,240", "Gateway retry audit", "Weekly metrics table", mrURL} {
				if !strings.Contains(panel, wantInPanel) {
					t.Errorf("collapsed panel missing %q:\n%s", wantInPanel, panel)
				}
			}
		})
	}
}

// TestDecisionCardExtremeWorstCaseGracefulDegradation verifies that even an extreme worst-case
// decision (5 verbose options with long labels + 150-rune leads_to, 180-rune headline, huge
// evidence_detail, and 150-rune cost_of_waiting) degrades cleanly within each independent slot
// budget, stashes all full text inside the bordered+chevron collapsed Panel, and keeps buttons
// reachable under Feishu's byte and component caps.
func TestDecisionCardExtremeWorstCaseGracefulDegradation(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, _, _ := conclusionService(t, false)
	f.mu.Lock()
	f.hello.Locale = string(i18n.En)
	f.mu.Unlock()

	longHeadline := "Approve enabling the Region-B automated nightly schedule across shard-1, shard-2, and shard-3 on cluster-b while coordinating the 365-day read-only audit ticket and final release sign-off"
	longEvidence := strings.Repeat("Verification check line for build 2.4.1 on cluster-b passed cleanly without drift. ", 30)
	longCost := "Holding this rollout delays tomorrow's 13:17 cluster-b scheduled batch, keeps downstream staging consumers waiting, and defers weekly audit aggregation by 24 hours."
	fullLeads := []string{
		"Activates daily 13:17 schedule across all three cluster-b shards, files the 365-day read-only audit ticket, and notifies reviewers on service-alpha immediately.",
		"Activates daily 13:17 schedule on shard-1 and shard-2 only while leaving shard-3 in shadow mode until Monday verification completes cleanly.",
		"Runs a 48-hour dry-run replay on cluster-b staging tables, compares row checksums against service-beta, and posts a reconciliation diff before cutover.",
		"Keeps automated schedules paused on every cluster-b shard while submitting only the read-only audit ticket and merging the code refactoring changes.",
		"Cancels the current rollout candidate, rolls back staging feature flags on service-alpha, and schedules a fresh planning review for next sprint.",
	}
	opts := []DecisionOption{
		{Label: "Enable full multi-shard daily rollout and submit audit access", LeadsTo: clipWordSafe(fullLeads[0], decisionOptionLeadsToMaxRunes)},
		{Label: "Enable partial shard-1 and shard-2 rollout with shard-3 shadow", LeadsTo: clipWordSafe(fullLeads[1], decisionOptionLeadsToMaxRunes)},
		{Label: "Run 48-hour dry-run checksum replay on cluster-b staging first", LeadsTo: clipWordSafe(fullLeads[2], decisionOptionLeadsToMaxRunes)},
		{Label: "Keep schedule paused and merge code refactoring changes only", LeadsTo: clipWordSafe(fullLeads[3], decisionOptionLeadsToMaxRunes)},
		{Label: "Cancel rollout candidate and defer planning until next sprint", LeadsTo: clipWordSafe(fullLeads[4], decisionOptionLeadsToMaxRunes)},
	}
	ask := acceptAsk{
		Conclusion:        true,
		Outcome:           outcomeDecide,
		Headline:          longHeadline,
		Reason:            longHeadline,
		EvidenceDetail:    appendDecisionDetail(longEvidence),
		Recommend:         opts[0].Label,
		WhyOwner:          whyVisible,
		Options:           opts,
		OptionLeadsFull:   fullLeads,
		CostOfWaiting:     clipWordSafe(longCost, decisionCostOfWaitingMaxRunes),
		CostOfWaitingFull: longCost,
		Link:              "https://code.example.com/team/service-alpha/-/merge_requests/309",
		From:              &askFrom{Title: "Region-B rollout", Message: "Coordinate multi-shard cutover and audit sign-off.", At: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)},
		AskedAt:           time.Now().UTC(),
	}

	js := s.conclusionCard(context.Background(), todo, ask).JSON()
	assertStyledDecisionPanelAndCardLimits(t, js, true)

	var card renderedCard
	if err := json.Unmarshal([]byte(js), &card); err != nil {
		t.Fatalf("unmarshal card: %v", err)
	}
	btnIdx := -1
	var preBlocks []string
	totalPreRunes := 0
	for i, el := range card.Body.Elements {
		tag, _ := el["tag"].(string)
		if tag == "column_set" {
			btnIdx = i
			break
		}
		if tag == "markdown" {
			content, _ := el["content"].(string)
			preBlocks = append(preBlocks, content)
			totalPreRunes += visibleCardMarkdownRunes(content)
		}
	}
	if btnIdx < 0 || len(preBlocks) < 2 {
		t.Fatalf("missing buttons or pre-button blocks (btnIdx=%d blocks=%d):\n%s", btnIdx, len(preBlocks), js)
	}
	if got := visibleCardMarkdownRunes(preBlocks[0]); got > decisionHeadlineMaxRunes+decisionCardVerdictPrefixMargin {
		t.Errorf("headline block = %d runes, want <= %d", got, decisionHeadlineMaxRunes+decisionCardVerdictPrefixMargin)
	}
	if got := visibleCardMarkdownRunes(preBlocks[1]); got > decisionCardOptionsMaxRunes {
		t.Errorf("options block = %d runes, want <= %d:\n%s", got, decisionCardOptionsMaxRunes, preBlocks[1])
	}
	if totalPreRunes > decisionCardFirstScreenMaxRunes {
		t.Errorf("total pre-button runes = %d, want <= %d", totalPreRunes, decisionCardFirstScreenMaxRunes)
	}

	allSource := longHeadline + " " + longCost + " " + longEvidence
	for i, o := range opts {
		allSource += " " + o.Label + " " + fullLeads[i]
	}
	for _, blk := range preBlocks {
		assertNoMidWordCut(t, "extreme pre-button block", blk, allSource)
	}

	panel := html.UnescapeString(extractCollapsibleContent(t, js))
	if !strings.Contains(panel, longHeadline) {
		t.Errorf("panel missing full overflow headline:\n%s", panel)
	}
	if !strings.Contains(panel, longCost) {
		t.Errorf("panel missing full cost_of_waiting:\n%s", panel)
	}
	for i, o := range opts {
		if !strings.Contains(panel, o.Label) || !strings.Contains(panel, fullLeads[i]) {
			t.Errorf("panel missing full option %d (%q / %q):\n%s", i+1, o.Label, fullLeads[i], panel)
		}
	}
}

// TestFitDecisionOptionsWaterFillAndEdgeCases verifies fair water-filling allocation, readability
// floor (never shredding leads_to into tiny fragments), legacy >80-rune leads_to pre-capping,
// and extreme multi-option graceful degradation.
func TestFitDecisionOptionsWaterFillAndEdgeCases(t *testing.T) {
	t.Run("water-filling preserves short leads_to and allocates spare runes to long leads_to", func(t *testing.T) {
		shortLeads := "Stays paused."
		longLeads1 := "Activates daily 13:17 cluster-b schedule and notifies reviewers on service-alpha."
		longLeads2 := "Runs shadow verification on cluster-b staging tables before promoting changes."
		ask := &acceptAsk{
			Recommend: "Enable all",
			Options: []DecisionOption{
				{Label: "Enable all", LeadsTo: longLeads1},
				{Label: "Shadow run", LeadsTo: longLeads2},
				{Label: "Hold", LeadsTo: shortLeads},
			},
		}
		block, trimmed := fitDecisionOptions(i18n.En, ask, 190)
		if !trimmed {
			t.Fatalf("expected trimmed=true under 190-rune budget, got:\n%s", block)
		}
		if n := utf8.RuneCountInString(block); n > 190 {
			t.Fatalf("block len = %d > 190:\n%s", n, block)
		}
		if !strings.Contains(block, "3. Hold: "+shortLeads) {
			t.Errorf("short option should remain completely intact via water-filling:\n%s", block)
		}
		for _, lbl := range []string{"Enable all", "Shadow run", "Hold"} {
			if !strings.Contains(block, lbl) {
				t.Errorf("full label %q was unnecessarily truncated:\n%s", lbl, block)
			}
		}
		// Water-filling should leave >= 40 runes of leads_to for each of the two longer options.
		lines := strings.Split(block, "\n")
		if len(lines) != 3 {
			t.Fatalf("want 3 lines, got %d:\n%s", len(lines), block)
		}
		if utf8.RuneCountInString(lines[0]) < 60 || utf8.RuneCountInString(lines[1]) < 50 {
			t.Errorf("longer options starved instead of receiving spare water-filled budget:\n%s", block)
		}
	})

	t.Run("readability floor omits tiny fragments instead of shredding leads_to", func(t *testing.T) {
		ask := &acceptAsk{
			Recommend: "Option Alpha full descriptive label",
			Options: []DecisionOption{
				{Label: "Option Alpha full descriptive label", LeadsTo: "Long consequence explaining what choosing option alpha triggers on cluster-b."},
				{Label: "Option Beta full descriptive label", LeadsTo: "Long consequence explaining what choosing option beta triggers on cluster-b."},
				{Label: "Option Gamma full descriptive label", LeadsTo: "Long consequence explaining what choosing option gamma triggers on cluster-b."},
			},
		}
		// Label-only is ~135 runes; budget 165 leaves only ~10 runes per option (< decisionOptionMinLeadsRunes).
		block, trimmed := fitDecisionOptions(i18n.En, ask, 165)
		if !trimmed {
			t.Fatalf("expected trimmed=true")
		}
		if n := utf8.RuneCountInString(block); n > 165 {
			t.Fatalf("block len = %d > 165:\n%s", n, block)
		}
		if strings.Contains(block, "—") || strings.Contains(block, "Long con") {
			t.Errorf("should show clean full labels without shredded <16-rune leads_to fragments:\n%s", block)
		}
		for _, o := range ask.Options {
			if !strings.Contains(block, o.Label) {
				t.Errorf("full label %q missing:\n%s", o.Label, block)
			}
		}
	})

	t.Run("legacy >80-rune leads_to without OptionLeadsFull caps cleanly and marks trimmed", func(t *testing.T) {
		legacyLong := "Starts the automated daily 13:17 schedule across cluster-b shards, notifies service-alpha reviewers, and opens the post-cutover verification audit checklist."
		ask := &acceptAsk{
			Recommend: "Approve",
			Options: []DecisionOption{
				{Label: "Approve", LeadsTo: legacyLong},
				{Label: "Hold", LeadsTo: "Stays paused."},
			},
		}
		block, trimmed := fitDecisionOptions(i18n.En, ask, decisionCardOptionsMaxRunes)
		if !trimmed {
			t.Fatalf("legacy >80-rune leads_to must set trimmed=true so full text goes to collapsed Panel")
		}
		if strings.Contains(block, "post-cutover verification audit checklist") {
			t.Errorf("legacy >80-rune leads_to was not capped to %d runes:\n%s", decisionOptionLeadsToMaxRunes, block)
		}
		assertNoMidWordCut(t, "legacy leads_to", block, legacyLong)
	})

	t.Run("10-option stress input stays strictly within budget without mid-word cuts", func(t *testing.T) {
		opts := make([]DecisionOption, 10)
		for i := range opts {
			opts[i] = DecisionOption{
				Label:   "Rollout strategy variant for regional cluster deployment path",
				LeadsTo: "Applies the chosen rollout schedule and verification hooks across service-alpha.",
			}
		}
		ask := &acceptAsk{Recommend: opts[0].Label, Options: opts}
		block, trimmed := fitDecisionOptions(i18n.En, ask, decisionCardOptionsMaxRunes)
		if !trimmed {
			t.Fatalf("expected trimmed=true for 10 verbose options")
		}
		if n := utf8.RuneCountInString(block); n > decisionCardOptionsMaxRunes {
			t.Fatalf("10-option block len = %d > %d:\n%s", n, decisionCardOptionsMaxRunes, block)
		}
		assertNoMidWordCut(t, "10-option stress", block, opts[0].Label+" "+opts[0].LeadsTo)
	})

	t.Run("non-positive budget reports trimmed when options exist", func(t *testing.T) {
		ask := &acceptAsk{
			Recommend: "Approve",
			Options:   []DecisionOption{{Label: "Approve", LeadsTo: "Ships."}},
		}
		if block, trimmed := fitDecisionOptions(i18n.En, ask, 0); block != "" || !trimmed {
			t.Fatalf("fitDecisionOptions(budget=0) = (%q, %v), want (\"\", true)", block, trimmed)
		}
		if block, trimmed := fitDecisionOptions(i18n.En, &acceptAsk{}, 0); block != "" || trimmed {
			t.Fatalf("fitDecisionOptions(empty, budget=0) = (%q, %v), want (\"\", false)", block, trimmed)
		}
	})

	t.Run("mixed empty and long leads_to wastes zero pool budget and omits dangling separator in Panel", func(t *testing.T) {
		needsLarkLayer(t)
		longLeads := "Activates daily 13:17 schedule across cluster-b shards and notifies reviewers on service-alpha immediately."
		ask := acceptAsk{
			Conclusion: true,
			Outcome:    outcomeDecide,
			Headline:   "Enable daily schedule on cluster-b?",
			Reason:     "Enable daily schedule on cluster-b?",
			Recommend:  "Enable",
			WhyOwner:   whyPriority,
			Options: []DecisionOption{
				{Label: "Enable", LeadsTo: clipWordSafe(longLeads, decisionOptionLeadsToMaxRunes)},
				{Label: "Hold", LeadsTo: ""},
			},
			OptionLeadsFull: []string{longLeads, ""},
			AskedAt:         time.Now().UTC(),
		}
		// Tight 80-rune budget: shortLines take ~30 runes; empty option #2 consumes 0 separator/pool runes,
		// so option #1 gets the entire remaining ~47 runes of leads_to.
		block, trimmed := fitDecisionOptions(i18n.En, &ask, 80)
		if !trimmed || utf8.RuneCountInString(block) > 80 {
			t.Fatalf("fitDecisionOptions = (%q, %v), want trimmed <= 80 runes", block, trimmed)
		}
		lines := strings.Split(block, "\n")
		if len(lines) != 2 {
			t.Fatalf("want 2 lines, got %d:\n%s", len(lines), block)
		}
		if lines[1] != "2. Hold" {
			t.Errorf("empty leads_to line = %q, want %q without dangling separator", lines[1], "2. Hold")
		}
		if !strings.Contains(lines[0], "Activates daily 13:17") {
			t.Errorf("non-empty option did not receive full available pool:\n%s", block)
		}

		// Collapsed Panel also formats the empty leads_to option via decision_option_short (no trailing ": ").
		s, f, todo, _, _ := conclusionService(t, false)
		f.mu.Lock()
		f.hello.Locale = string(i18n.En)
		f.mu.Unlock()
		js := s.conclusionCard(context.Background(), todo, ask).JSON()
		assertStyledDecisionPanelAndCardLimits(t, js, true)
		panel := html.UnescapeString(extractCollapsibleContent(t, js))
		if !strings.Contains(panel, "1. Enable: "+longLeads) {
			t.Errorf("panel missing full long leads_to:\n%s", panel)
		}
		if strings.Contains(panel, "2. Hold:") {
			t.Errorf("panel emitted dangling separator for empty leads_to:\n%s", panel)
		}
		if !strings.Contains(panel, "2. Hold") {
			t.Errorf("panel missing short option line for empty leads_to:\n%s", panel)
		}
	})
}
