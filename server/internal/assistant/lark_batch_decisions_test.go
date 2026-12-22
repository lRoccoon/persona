//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/decisioncard"
)

// extractBatchButtons parses a rendered CardKit 2.0 JSON string and returns all "batch_decide"
// callback buttons (their value maps and confirm dialog maps) along with any collapsible panels.
type parsedBatchButton struct {
	text    string
	value   map[string]any
	confirm map[string]any
}

type parsedCollapsible struct {
	title        string
	expanded     bool
	markdown     string
	borderColor  string
	borderRadius string
	padding      string
	iconTag      string
	iconToken    string
	iconPosition string
}

func assertStyledBatchPanel(t *testing.T, p parsedCollapsible) {
	t.Helper()
	if p.expanded {
		t.Errorf("batch collapsible panel must default to expanded=false")
	}
	if p.borderColor != "grey" || p.borderRadius != "6px" {
		t.Errorf("batch collapsible panel border = (%q, %q), want (grey, 6px)", p.borderColor, p.borderRadius)
	}
	if p.padding == "" {
		t.Errorf("batch collapsible panel missing padding")
	}
	if p.iconTag != "standard_icon" || p.iconToken != "down-small-ccm_outlined" {
		t.Errorf("batch collapsible panel icon = (%q, %q), want (standard_icon, down-small-ccm_outlined)", p.iconTag, p.iconToken)
	}
	if p.iconPosition != "right" {
		t.Errorf("batch collapsible panel icon_position = %q, want right", p.iconPosition)
	}
}

func inspectBatchCardJSON(t *testing.T, raw string) (card decisioncard.RenderedCard, buttons []parsedBatchButton, panels []parsedCollapsible, allMarkdown string) {
	t.Helper()
	if err := botcard.ValidateOverflowActions(raw); err != nil {
		t.Fatalf("batch card violated overflow invariant: %v\n%s", err, raw)
	}
	if err := json.Unmarshal([]byte(raw), &card); err != nil {
		t.Fatalf("unmarshal CardKit JSON: %v\n%s", err, raw)
	}
	if card.Schema != "2.0" || card.Header == nil {
		t.Fatalf("unexpected card schema/header: %+v", card)
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(raw), &root); err == nil {
		if body, ok := root["body"].(map[string]any); ok {
			if bodyEls, ok := body["elements"].([]any); ok {
				if total := decisioncard.CountFeishuCardComponents(bodyEls); total > 200 {
					t.Fatalf("batch card component count = %d, exceeds Feishu limit 200", total)
				}
			}
		}
	}
	var mdParts []string
	var walk func(els []map[string]any)
	walk = func(els []map[string]any) {
		for _, el := range els {
			tag, _ := el["tag"].(string)
			switch tag {
			case "markdown":
				if content, _ := el["content"].(string); content != "" {
					mdParts = append(mdParts, content)
				}
			case "button":
				var val map[string]any
				if behaviors, ok := el["behaviors"].([]any); ok {
					for _, rawB := range behaviors {
						b, _ := rawB.(map[string]any)
						if b["type"] == "callback" {
							val, _ = b["value"].(map[string]any)
						}
					}
				}
				if val != nil && val["a"] == "batch_decide" {
					txtObj, _ := el["text"].(map[string]any)
					txt, _ := txtObj["content"].(string)
					conf, _ := el["confirm"].(map[string]any)
					buttons = append(buttons, parsedBatchButton{text: txt, value: val, confirm: conf})
				}
			case "column_set":
				if cols, ok := el["columns"].([]any); ok {
					for _, rawCol := range cols {
						col, _ := rawCol.(map[string]any)
						if sub, ok := col["elements"].([]any); ok {
							walk(anySliceToMaps(sub))
						}
					}
				}
			case "collapsible_panel":
				exp, _ := el["expanded"].(bool)
				hdr, _ := el["header"].(map[string]any)
				hdrTitle, _ := hdr["title"].(map[string]any)
				title, _ := hdrTitle["content"].(string)
				hdrIcon, _ := hdr["icon"].(map[string]any)
				iconTag, _ := hdrIcon["tag"].(string)
				iconToken, _ := hdrIcon["token"].(string)
				iconPos, _ := hdr["icon_position"].(string)
				border, _ := el["border"].(map[string]any)
				borderColor, _ := border["color"].(string)
				borderRadius, _ := border["corner_radius"].(string)
				padding, _ := el["padding"].(string)
				var pmd []string
				if sub, ok := el["elements"].([]any); ok {
					for _, subEl := range anySliceToMaps(sub) {
						if subEl["tag"] == "markdown" {
							if c, _ := subEl["content"].(string); c != "" {
								pmd = append(pmd, c)
							}
						}
					}
				}
				panels = append(panels, parsedCollapsible{
					title:        title,
					expanded:     exp,
					markdown:     strings.Join(pmd, "\n"),
					borderColor:  borderColor,
					borderRadius: borderRadius,
					padding:      padding,
					iconTag:      iconTag,
					iconToken:    iconToken,
					iconPosition: iconPos,
				})
			}
		}
	}
	walk(card.Body.Elements)
	return card, buttons, panels, strings.Join(mdParts, "\n")
}

func anySliceToMaps(in []any) []map[string]any {
	out := make([]map[string]any, 0, len(in))
	for _, x := range in {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func decodeButtonItems(t *testing.T, btn parsedBatchButton) ([]batchDecisionItem, string) {
	t.Helper()
	raw, ok := btn.value["items"].(string)
	if !ok || raw == "" {
		t.Fatalf("batch_decide button missing string items payload: %+v", btn.value)
	}
	var items []batchDecisionItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		t.Fatalf("unmarshal button items: %v\nraw=%s", err, raw)
	}
	return items, raw
}

func wireFakeFeishuForBatch(f *fakeHub, locale i18n.Lang, publicURL string) func() []map[string]any {
	f.mu.Lock()
	f.hello.Locale = string(locale)
	f.mu.Unlock()
	var mu sync.Mutex
	var posts []map[string]any
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{
			Ready:     true,
			Enabled:   true,
			Owner:     "ou_owner",
			PairedAt:  time.Unix(100, 0),
			PublicURL: publicURL,
			Features:  FeishuFeatures{Main: true, Cards: true, Reports: true},
		}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		mu.Lock()
		posts = append(posts, m)
		n := len(posts)
		mu.Unlock()
		return map[string]any{"message_id": fmt.Sprintf("om_batch_%d", n)}, nil
	})
	f.answerApp(AppFeishu, FeishuUpdateCard, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		m["update"] = true
		mu.Lock()
		posts = append(posts, m)
		mu.Unlock()
		return map[string]any{}, nil
	})
	return func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(posts)
	}
}

func safePriorityDecision(headline, detail, recommend, alt, link, cost string) map[string]any {
	if cost == "" {
		cost = "Delays the next step until confirmed."
	}
	d := map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":         "needs_user",
		"why_owner":       whyPriority,
		"headline":        headline,
		"evidence_detail": detail,
		"recommend":       recommend,
		"options": []map[string]string{
			{"label": recommend, "leads_to": "Proceeds with the recommended reversible setting"},
			{"label": alt, "leads_to": "Keeps the current alternative setting"},
		},
		"reversible":      true,
		"cost_of_waiting": cost,
	}
	if link != "" {
		d["link"] = link
	}
	return d
}

func clearAskRecommend(s *Service, todoID string) {
	s.accept.mu.Lock()
	if a := s.accept.asks[todoID]; a != nil {
		a.Recommend = ""
	}
	s.accept.mu.Unlock()
}

// TestLarkBatchDecisionGroupingAndSafetyIsolation verifies that /decisions groups reversible
// recommended P1 decisions under their shared cause with a botcard.Confirm dialog and M2
// decisionHeadlineAndDetail + botcard.Collapsible formatting, while strictly excluding every
// P0, neverDefault (irreversible / visible_to_others), only_owner_knows, acceptance,
// non-reversible, and unrecommended decision from every batch button payload.
func TestLarkBatchDecisionGroupingAndSafetyIsolation(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 8)
	f.mu.Lock()
	f.hello.Locale = string(i18n.En)
	f.mu.Unlock()
	ctx := context.Background()

	const sharedPR = "https://code.example.com/team/service-alpha/-/merge_requests/42"
	const longDetail = "Verification matrix passed across 120/120 test cases with zero regressions and deterministic replay logs."
	const waitCost = "Holding both tasks keeps the nightly canary queue paused."

	// 0 & 1: eligible reversible P1 items sharing the same PR cause URL.
	raiseDecision(t, s, f, todos[0], todos, safePriorityDecision(
		"Enable incremental cache warmup on staging worker pool?",
		longDetail,
		"Enable warmup",
		"Keep cold start",
		sharedPR,
		waitCost,
	))
	raiseDecision(t, s, f, todos[1], todos, safePriorityDecision(
		"Switch nightly benchmark threshold to p95 comparison?",
		"Median and p95 tracked within 2ms over the past seven runs.",
		"Use p95",
		"Keep median",
		sharedPR,
		"",
	))

	// 2: P0 irreversible (even with a recommend + shared PR URL) -> MUST NEVER be batched!
	raiseDecision(t, s, f, todos[2], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":         "needs_user",
		"why_owner":       whyIrreversible,
		"headline":        "Drop legacy migration table in production?",
		"recommend":       "Keep table",
		"cost_of_waiting": "Legacy rows stay allocated until decided.",
		"options": []map[string]string{
			{"label": "Keep table", "leads_to": "Retains backup rows"},
			{"label": "Drop table", "leads_to": "Permanently deletes backup rows"},
		},
		"link": sharedPR,
	})

	// 3: P0 visible_to_others (even with a recommend) -> MUST NEVER be batched!
	raiseDecision(t, s, f, todos[3], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":         "needs_user",
		"why_owner":       whyVisible,
		"headline":        "Post incident postmortem summary to the partner channel?",
		"recommend":       "Send summary",
		"cost_of_waiting": "Partner update waits for owner review.",
		"options": []map[string]string{
			{"label": "Send summary", "leads_to": "Publishes message to external partners"},
			{"label": "Hold draft", "leads_to": "Keeps draft private"},
		},
		"link": sharedPR,
	})

	// 4: P0 only_owner_knows -> MUST NEVER be batched!
	raiseDecision(t, s, f, todos[4], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":         "needs_user",
		"why_owner":       whyOnlyOwnerKnow,
		"headline":        "Which billing account should own the sandbox budget?",
		"recommend":       "Team sandbox",
		"cost_of_waiting": "Sandbox provisioning waits for billing owner.",
		"options": []map[string]string{
			{"label": "Team sandbox", "leads_to": "Charges team sandbox budget"},
			{"label": "Infra pool", "leads_to": "Charges shared infra pool"},
		},
	})

	// 5: P0 acceptance -> MUST NEVER be batched!
	raiseDecision(t, s, f, todos[5], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":         "needs_user",
		"why_owner":       whyAcceptance,
		"headline":        "Accept the final deliverable for Milestone A?",
		"recommend":       "Accept now",
		"cost_of_waiting": "Milestone A sign-off waits for approval.",
		"options": []map[string]string{
			{"label": "Accept now", "leads_to": "Marks milestone accepted"},
			{"label": "Request edits", "leads_to": "Sends back for another pass"},
		},
	})

	// 6: priority but explicitly reversible=false -> MUST NEVER be batched!
	raiseDecision(t, s, f, todos[6], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":         "needs_user",
		"why_owner":       whyPriority,
		"headline":        "Rotate legacy signing key immediately?",
		"recommend":       "Rotate now",
		"reversible":      false,
		"cost_of_waiting": "Key rotation window stays open.",
		"options": []map[string]string{
			{"label": "Rotate now", "leads_to": "Invalidates previous key"},
			{"label": "Defer", "leads_to": "Keeps previous key active"},
		},
	})

	// 7: priority + reversible=true but NO recommend -> MUST NEVER be batched!
	raiseDecision(t, s, f, todos[7], todos, safePriorityDecision(
		"Choose default theme palette for preview docs?", "", "Light slate", "Warm sand", "", "",
	))
	clearAskRecommend(s, todos[7].ID)
	setTodoPRURL(s, sharedPR, todos[0], todos[1], todos[2], todos[3])

	cards, fallbacks := s.decisionGroupsCards(ctx)
	if len(cards) != 1 || len(fallbacks) != 1 {
		t.Fatalf("got %d cards / %d fallbacks, want 1", len(cards), len(fallbacks))
	}
	rawJSON := cards[0].JSON()
	if len(rawJSON) > botcard.MaxBytes {
		t.Fatalf("card exceeds MaxBytes: %d > %d", len(rawJSON), botcard.MaxBytes)
	}
	if strings.Contains(rawJSON, "assistant-reports.") || strings.Contains(rawJSON, "assistant-feishu") {
		t.Fatalf("untranslated i18n key leaked into card JSON:\n%s", rawJSON)
	}

	card, buttons, panels, allMD := inspectBatchCardJSON(t, rawJSON)
	for _, tag := range card.Header.TextTagList {
		if n := utf8.RuneCountInString(tag.Text.Content); n > 12 {
			t.Errorf("header tag %q exceeds 12 runes (%d)", tag.Text.Content, n)
		}
	}
	if len(buttons) != 1 {
		t.Fatalf("got %d batch_decide buttons, want exactly 1:\n%s", len(buttons), rawJSON)
	}
	btn := buttons[0]
	if btn.confirm == nil {
		t.Fatalf("batch_decide button missing botcard.Confirm dialog: %+v", btn)
	}
	if _, hasGroup := btn.value["group"]; hasGroup {
		t.Fatalf("batch_decide button should omit unused group field: %+v", btn.value)
	}
	rawFullVal, err := json.Marshal(btn.value)
	if err != nil {
		t.Fatalf("marshal button value: %v", err)
	}
	if len(rawFullVal) > batchDecisionCallbackMaxBytes || len(rawFullVal) >= 2048 {
		t.Fatalf("full callback value payload exceeds limit: %d bytes (limit %d)", len(rawFullVal), batchDecisionCallbackMaxBytes)
	}
	items, _ := decodeButtonItems(t, btn)
	if len(items) != 2 {
		t.Fatalf("batch button carries %d items, want 2: %+v", len(items), items)
	}

	eligibleIDs := map[string]bool{todos[0].ID: true, todos[1].ID: true}
	forbiddenIDs := map[string]bool{
		todos[2].ID: true, todos[3].ID: true, todos[4].ID: true,
		todos[5].ID: true, todos[6].ID: true, todos[7].ID: true,
	}
	for _, it := range items {
		if !eligibleIDs[it.TodoID] || forbiddenIDs[it.TodoID] {
			t.Fatalf("unexpected todo %s in batch button payload (eligible=%v forbidden=%v)", it.TodoID, eligibleIDs[it.TodoID], forbiddenIDs[it.TodoID])
		}
		if it.Option == "" || it.ExpectedAskID == "" || it.ExpectedAskedAt == "" {
			t.Fatalf("item %s missing option or epoch fences: %+v", it.TodoID, it)
		}
	}

	// Verify collapsed panel exists, defaults to expanded=false, and carries grey border + expand chevron.
	if len(panels) != 1 {
		t.Fatalf("got %d collapsible panels, want 1", len(panels))
	}
	assertStyledBatchPanel(t, panels[0])
	// Inline individual-review list is capped at batchIndividualInlineMax (5), with the 6th folded into the collapsible panel.
	if !strings.Contains(allMD, "team/service-alpha !42") {
		t.Errorf("card markdown missing human-readable shared MR heading:\n%s", allMD)
	}
	if !strings.Contains(allMD, "Needs individual review") {
		t.Errorf("card markdown missing Needs individual review heading:\n%s", allMD)
	}
	if gotInlineIndiv := strings.Count(allMD, "<text_tag color='red'>Individual</text_tag>"); gotInlineIndiv != batchIndividualInlineMax {
		t.Errorf("inline individual items = %d, want %d (6th folds into collapsible):\n%s", gotInlineIndiv, batchIndividualInlineMax, allMD)
	}
	combined := allMD + "\n" + panels[0].markdown
	for _, want := range []string{
		"Irreversible",
		"Visible to others",
		"Only you can decide",
		"Acceptance decision",
		"Not reversible",
		"No recommended option",
	} {
		if !strings.Contains(combined, want) {
			t.Errorf("card + collapsible missing individual-review reason %q:\n%s", want, combined)
		}
	}
	for _, want := range []string{longDetail, waitCost} {
		if !strings.Contains(panels[0].markdown, want) {
			t.Errorf("collapsible panel missing %q:\n%s", want, panels[0].markdown)
		}
	}
	source := longDetail + " " + waitCost + " Enable incremental cache warmup on staging worker pool? Switch nightly benchmark threshold to p95 comparison? Drop legacy migration table in production? Post incident postmortem summary to the partner channel? Which billing account should own the sandbox budget? Accept the final deliverable for Milestone A? Rotate legacy signing key immediately? Choose default theme palette for preview docs?"
	decisioncard.AssertNoMidWordCut(t, "batch card markdown", allMD, source)
}

// TestLarkBatchDecisionCallbackHappyPathAndRedraw verifies clicking the grouped confirm button
// resolves all eligible items, notifies their agents, leaves P0 items untouched, and redraws the
// card honestly (including green all-clear redraw when nothing remains).
func TestLarkBatchDecisionCallbackHappyPathAndRedraw(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 3)
	wireFakeFeishuForBatch(f, i18n.En, "https://hub.example.com")
	ctx := context.Background()

	const sharedPR = "https://code.example.com/team/service-alpha/-/merge_requests/77"
	raiseDecision(t, s, f, todos[0], todos, safePriorityDecision(
		"Use incremental build cache for lint step?", "", "Enable cache", "Disable cache", sharedPR, "",
	))
	raiseDecision(t, s, f, todos[1], todos, safePriorityDecision(
		"Enable parallel doc checks in CI?", "", "Parallelize", "Keep serial", sharedPR, "",
	))
	raiseDecision(t, s, f, todos[2], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":         "needs_user",
		"why_owner":       whyIrreversible,
		"headline":        "Delete archived snapshots permanently?",
		"recommend":       "Keep snapshots",
		"cost_of_waiting": "Archived snapshots remain stored until decided.",
		"options": []map[string]string{
			{"label": "Keep snapshots", "leads_to": "Preserves snapshots"},
			{"label": "Delete snapshots", "leads_to": "Deletes snapshots permanently"},
		},
		"link": sharedPR,
	})
	setTodoPRURL(s, sharedPR, todos[0], todos[1], todos[2])

	cards, _ := s.decisionGroupsCards(ctx)
	_, buttons, _, _ := inspectBatchCardJSON(t, cards[0].JSON())
	if len(buttons) != 1 {
		t.Fatalf("got %d batch buttons, want 1", len(buttons))
	}

	sentBefore := len(sentToAgent(f))
	resp := pressBatchCard(t, s, buttons[0].value, "om_batch_happy")
	if resp.Toast == nil || resp.Toast.Type != "success" || !strings.Contains(resp.Toast.Content, "2") {
		t.Fatalf("unexpected toast: %+v", resp.Toast)
	}
	if resp.Card == nil {
		t.Fatalf("expected redrawn card in response")
	}
	redrawn, ok := resp.Card.Data.(*botcard.Card)
	if !ok {
		t.Fatalf("unexpected card data type: %T", resp.Card.Data)
	}
	if got := len(sentToAgent(f)) - sentBefore; got != 2 {
		t.Fatalf("agent sends = %d, want 2 (only the 2 eligible todos)", got)
	}

	// Eligible asks must be answered; P0 irreversible ask must still be open.
	for i := range 2 {
		if a, _ := s.askRound(ctx, todos[i].ID, ""); a != nil {
			t.Fatalf("eligible todo %s still has open ask after batch confirm: %+v", todos[i].ID, a)
		}
	}
	if a, err := s.askRound(ctx, todos[2].ID, ""); err != nil || a == nil {
		t.Fatalf("P0 todo %s should still be pending after batch confirm, got ask=%v err=%v", todos[2].ID, a, err)
	}

	_, remainBtns, _, redrawMD := inspectBatchCardJSON(t, redrawn.JSON())
	if len(remainBtns) != 0 {
		t.Fatalf("expected 0 batch buttons when only P0 item remains, got %d", len(remainBtns))
	}
	for _, want := range []string{"Confirmed", "Enable cache", "Parallelize", "Still waiting", "Needs individual review", "Irreversible"} {
		if !strings.Contains(redrawMD, want) {
			t.Errorf("redrawn card missing %q:\n%s", want, redrawMD)
		}
	}

	// All-clear scenario: only 2 eligible items, zero P0 items -> green done card with zero buttons.
	s2, f2, todos2 := newLarkBatchDecisionEnv(t, 2)
	wireFakeFeishuForBatch(f2, i18n.En, "https://hub.example.com")
	raiseDecision(t, s2, f2, todos2[0], todos2, safePriorityDecision("Retry flaky linter automatically?", "", "Auto retry", "Fail fast", sharedPR, ""))
	raiseDecision(t, s2, f2, todos2[1], todos2, safePriorityDecision("Compact verbose test output?", "", "Compact", "Full log", sharedPR, ""))
	cards2, _ := s2.decisionGroupsCards(ctx)
	_, btns2, _, _ := inspectBatchCardJSON(t, cards2[0].JSON())
	resp2 := pressBatchCard(t, s2, btns2[0].value, "om_batch_clear")
	if resp2.Toast == nil || resp2.Toast.Type != "success" {
		t.Fatalf("all-clear toast = %+v, want success", resp2.Toast)
	}
	clearCard := resp2.Card.Data.(*botcard.Card)
	parsedClear, clearBtns, _, clearMD := inspectBatchCardJSON(t, clearCard.JSON())
	if parsedClear.Header.Template != botcard.Green {
		t.Fatalf("all-clear card color = %q, want %q", parsedClear.Header.Template, botcard.Green)
	}
	if len(clearBtns) != 0 {
		t.Fatalf("all-clear card should have 0 batch buttons, got %d", len(clearBtns))
	}
	if !strings.Contains(clearCard.JSON(), "All pending decisions are clear.") || !strings.Contains(clearMD, "Confirmed") {
		t.Fatalf("all-clear card missing expected summary:\n%s", clearCard.JSON())
	}
}

// TestLarkBatchDecisionCallbackStaleEpochPartialSuccess verifies that when one item in a rendered
// batch card is replaced by a newer round with identical options before the button is tapped, the
// stale epoch fence (expected_ask_id + expected_asked_at) skips the replaced item without answering
// its newer round while still resolving the unchanged item and redrawing an honest partial report.
func TestLarkBatchDecisionCallbackStaleEpochPartialSuccess(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 2)
	wireFakeFeishuForBatch(f, i18n.En, "https://hub.example.com")
	ctx := context.Background()

	const sharedPR = "https://code.example.com/team/service-alpha/-/merge_requests/88"
	raiseDecision(t, s, f, todos[0], todos, safePriorityDecision("Enable canary metric export?", "", "Enable", "Skip", sharedPR, ""))
	raiseDecision(t, s, f, todos[1], todos, safePriorityDecision("Enable trace sampling on staging?", "", "Enable", "Skip", sharedPR, ""))
	setTodoPRURL(s, sharedPR, todos[0], todos[1])
	// Ensure round 1's timestamp is strictly earlier than round 2 without sleeping.
	s.accept.mu.Lock()
	if a := s.accept.asks[todos[1].ID]; a != nil {
		a.AskedAt = a.AskedAt.Add(-time.Second)
	}
	s.accept.mu.Unlock()

	cards, _ := s.decisionGroupsCards(ctx)
	_, buttons, _, _ := inspectBatchCardJSON(t, cards[0].JSON())
	if len(buttons) != 1 {
		t.Fatalf("got %d buttons, want 1", len(buttons))
	}
	staleVal := buttons[0].value
	origItems, _ := decodeButtonItems(t, buttons[0])
	if len(origItems) != 2 {
		t.Fatalf("expected 2 items in original button, got %d", len(origItems))
	}

	// Replace todos[1]'s ask with a brand-new round carrying the EXACT SAME option labels ("Enable" / "Skip").
	if _, err := s.chooseOption(ctx, todos[1].ID, "", "Skip"); err != nil {
		t.Fatalf("answer round 1 on %s: %v", todos[1].ID, err)
	}
	raiseDecision(t, s, f, todos[1], todos, safePriorityDecision("Enable trace sampling on staging (round 2)?", "", "Enable", "Skip", sharedPR, ""))
	round2Ask, err := s.askRound(ctx, todos[1].ID, "")
	if err != nil || round2Ask == nil {
		t.Fatalf("expected fresh round 2 on %s: ask=%v err=%v", todos[1].ID, round2Ask, err)
	}
	round2AskedAt := round2Ask.AskedAt.Format(timeKeyLayout)

	sentBefore := len(sentToAgent(f))
	resp := pressBatchCard(t, s, staleVal, "om_batch_stale")
	if resp.Toast == nil || resp.Toast.Type != "warning" {
		t.Fatalf("expected warning partial-success toast, got %+v", resp.Toast)
	}
	if got := len(sentToAgent(f)) - sentBefore; got != 1 {
		t.Fatalf("agent sends = %d, want 1 (stale item must not answer round 2)", got)
	}

	// todos[0] must be answered; todos[1]'s newer round 2 MUST still be open!
	if a, _ := s.askRound(ctx, todos[0].ID, ""); a != nil {
		t.Fatalf("unchanged todo %s should be resolved, got %+v", todos[0].ID, a)
	}
	stillOpen, err := s.askRound(ctx, todos[1].ID, "")
	if err != nil || stillOpen == nil {
		t.Fatalf("replaced todo %s round 2 must remain open, got ask=%v err=%v", todos[1].ID, stillOpen, err)
	}
	if stillOpen.AskedAt.Format(timeKeyLayout) != round2AskedAt {
		t.Fatalf("round 2 timestamp changed unexpectedly")
	}

	redrawn := resp.Card.Data.(*botcard.Card)
	_, newBtns, _, redrawMD := inspectBatchCardJSON(t, redrawn.JSON())
	for _, want := range []string{"Confirmed 1, skipped or failed 1", "Changed or already handled", "Still waiting", "round 2"} {
		if !strings.Contains(redrawMD, want) {
			t.Errorf("partial-success redraw missing %q:\n%s", want, redrawMD)
		}
	}
	// Redrawn card should carry a fresh button with round 2's NEW epoch fence.
	if len(newBtns) != 1 {
		t.Fatalf("expected 1 fresh button for remaining round 2, got %d", len(newBtns))
	}
	freshItems, _ := decodeButtonItems(t, newBtns[0])
	if len(freshItems) != 1 || freshItems[0].TodoID != todos[1].ID || freshItems[0].ExpectedAskedAt != round2AskedAt {
		t.Fatalf("fresh redraw button items = %+v, want todo %s with round 2 asked_at %s", freshItems, todos[1].ID, round2AskedAt)
	}
}

// TestLarkBatchDecisionCallbackServerSideTamperRejection verifies that tampering with a callback
// payload to sneak in forbidden P0 / irreversible / visible_to_others / only_owner_knows /
// acceptance / non-reversible / unrecommended / non-recommended-option / free-text / unfenced items
// is strictly rejected server-side under the action lock.
func TestLarkBatchDecisionCallbackServerSideTamperRejection(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 7)
	wireFakeFeishuForBatch(f, i18n.En, "https://hub.example.com")
	ctx := context.Background()

	// 0: irreversible
	raiseDecision(t, s, f, todos[0], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict": "needs_user", "why_owner": whyIrreversible, "headline": "Purge production cache?",
		"recommend": "Purge", "cost_of_waiting": "Old cache entries stay warm.",
		"options": []map[string]string{{"label": "Purge", "leads_to": "Purges"}, {"label": "Keep", "leads_to": "Keeps"}},
	})
	// 1: visible_to_others
	raiseDecision(t, s, f, todos[1], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict": "needs_user", "why_owner": whyVisible, "headline": "Publish release notes externally?",
		"recommend": "Publish", "cost_of_waiting": "Release notes stay unpublished.",
		"options": []map[string]string{{"label": "Publish", "leads_to": "Publishes"}, {"label": "Wait", "leads_to": "Waits"}},
	})
	// 2: only_owner_knows
	raiseDecision(t, s, f, todos[2], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict": "needs_user", "why_owner": whyOnlyOwnerKnow, "headline": "Which owner owns this service?",
		"recommend": "Team A", "cost_of_waiting": "Ownership stays unassigned.",
		"options": []map[string]string{{"label": "Team A", "leads_to": "Team A"}, {"label": "Team B", "leads_to": "Team B"}},
	})
	// 3: acceptance
	raiseDecision(t, s, f, todos[3], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict": "needs_user", "why_owner": whyAcceptance, "headline": "Accept final audit?",
		"recommend": "Accept", "cost_of_waiting": "Audit remains open.",
		"options": []map[string]string{{"label": "Accept", "leads_to": "Accepts"}, {"label": "Reject", "leads_to": "Rejects"}},
	})
	// 4: priority + reversible=false
	raiseDecision(t, s, f, todos[4], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict": "needs_user", "why_owner": whyPriority, "headline": "Force-overwrite branch?",
		"recommend": "Overwrite", "reversible": false, "cost_of_waiting": "Branch update waits.",
		"options": []map[string]string{{"label": "Overwrite", "leads_to": "Overwrites"}, {"label": "Abort", "leads_to": "Aborts"}},
	})
	// 5: priority + reversible=true + NO recommend
	raiseDecision(t, s, f, todos[5], todos, safePriorityDecision("Pick chart color?", "", "Blue", "Green", "", ""))
	clearAskRecommend(s, todos[5].ID)
	// 6: valid eligible reversible P1 item
	raiseDecision(t, s, f, todos[6], todos, safePriorityDecision("Enable verbose debug logs on staging?", "", "Enable", "Keep quiet", "", ""))

	liveFence := func(todoID, opt string) batchDecisionItem {
		a, err := s.askRound(ctx, todoID, "")
		if err != nil || a == nil {
			t.Fatalf("missing ask on %s: %v", todoID, err)
		}
		return batchDecisionItem{
			TodoID:          todoID,
			Option:          opt,
			ExpectedAskID:   "todo:decision@" + a.AskedAt.Format(timeKeyLayout),
			ExpectedAskedAt: a.AskedAt.Format(timeKeyLayout),
		}
	}
	makeAction := func(items []batchDecisionItem) map[string]any {
		raw, _ := json.Marshal(items)
		return map[string]any{"a": "batch_decide", "group": "tamper", "label": "Tamper test", "items": string(raw)}
	}

	sentBefore := len(sentToAgent(f))

	// Case 1: sneak ALL 6 forbidden items with real live fences -> ALL rejected!
	tamperedAll := []batchDecisionItem{
		liveFence(todos[0].ID, "Purge"),
		liveFence(todos[1].ID, "Publish"),
		liveFence(todos[2].ID, "Team A"),
		liveFence(todos[3].ID, "Accept"),
		liveFence(todos[4].ID, "Overwrite"),
		liveFence(todos[5].ID, "Blue"),
	}
	resp := pressBatchCard(t, s, makeAction(tamperedAll), "om_tamper_1")
	if resp.Toast == nil || resp.Toast.Type != "warning" || !strings.Contains(resp.Toast.Content, "None confirmed") {
		t.Fatalf("tampered forbidden batch toast = %+v, want warning None confirmed", resp.Toast)
	}
	if len(sentToAgent(f)) != sentBefore {
		t.Fatalf("tampered forbidden batch must send 0 agent messages, sent %d", len(sentToAgent(f))-sentBefore)
	}
	for i := range 6 {
		if a, _ := s.askRound(ctx, todos[i].ID, ""); a == nil {
			t.Fatalf("forbidden todo %d (%s) was wrongly resolved!", i, todos[i].ID)
		}
	}

	// Case 2: sneak non-recommended option on eligible item -> rejected!
	resp = pressBatchCard(t, s, makeAction([]batchDecisionItem{liveFence(todos[6].ID, "Keep quiet")}), "om_tamper_2")
	if resp.Toast == nil || !strings.Contains(resp.Toast.Content, "None confirmed") {
		t.Fatalf("non-recommended option tamper toast = %+v, want None confirmed", resp.Toast)
	}
	if a, _ := s.askRound(ctx, todos[6].ID, ""); a == nil {
		t.Fatalf("eligible todo %s should stay open when non-recommended option was tampered", todos[6].ID)
	}

	// Case 3: missing epoch fence OR free-text reply -> rejected at parse time!
	validItem := liveFence(todos[6].ID, "Enable")
	for name, bad := range map[string]batchDecisionItem{
		"missing_ask_id":   {TodoID: validItem.TodoID, Option: validItem.Option, ExpectedAskedAt: validItem.ExpectedAskedAt},
		"missing_asked_at": {TodoID: validItem.TodoID, Option: validItem.Option, ExpectedAskID: validItem.ExpectedAskID},
		"free_text_reply":  {TodoID: validItem.TodoID, Reply: "Do something else", ExpectedAskID: validItem.ExpectedAskID, ExpectedAskedAt: validItem.ExpectedAskedAt},
	} {
		resp = pressBatchCard(t, s, makeAction([]batchDecisionItem{bad}), "om_tamper_"+name)
		if resp.Toast == nil || resp.Toast.Type != "info" {
			t.Fatalf("%s: expected info card_expired toast, got %+v", name, resp.Toast)
		}
		if a, _ := s.askRound(ctx, todos[6].ID, ""); a == nil {
			t.Fatalf("%s: ask should remain open", name)
		}
	}

	// Case 4: mixed batch with 1 valid eligible item + 1 tampered P0 irreversible item -> ONLY valid item succeeds!
	mixed := []batchDecisionItem{validItem, liveFence(todos[0].ID, "Purge")}
	resp = pressBatchCard(t, s, makeAction(mixed), "om_tamper_mixed")
	if resp.Toast == nil || resp.Toast.Type != "warning" || !strings.Contains(resp.Toast.Content, "Confirmed 1, skipped or failed 1") {
		t.Fatalf("mixed tamper toast = %+v, want partial warning", resp.Toast)
	}
	if got := len(sentToAgent(f)) - sentBefore; got != 1 {
		t.Fatalf("mixed tamper agent sends = %d, want 1", got)
	}
	if a, _ := s.askRound(ctx, todos[6].ID, ""); a != nil {
		t.Fatalf("eligible item should be resolved")
	}
	if a, _ := s.askRound(ctx, todos[0].ID, ""); a == nil {
		t.Fatalf("tampered irreversible P0 item MUST remain open")
	}
	redrawMD := resp.Card.Data.(*botcard.Card).JSON()
	if !strings.Contains(redrawMD, "Not eligible for batch confirm") {
		t.Fatalf("mixed tamper redraw should explain ineligibility:\n%s", redrawMD)
	}
}

// TestLarkBatchDecisionPayloadCapAndPagination verifies that a large shared-cause group (>8 items)
// respects batchDecisionMaxButtonItems, batchDecisionCallbackMaxBytes, botcard.MaxBytes, and
// botcard.MaxElements, folds overflow items into the collapsible panel, and reveals the remainder
// on card redraw after confirming the first chunk.
func TestLarkBatchDecisionPayloadCapAndPagination(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 10)
	wireFakeFeishuForBatch(f, i18n.En, "https://hub.example.com")
	ctx := context.Background()

	const sharedPR = "https://code.example.com/team/service-alpha/-/merge_requests/101"
	for i, td := range todos {
		raiseDecision(t, s, f, td, todos, safePriorityDecision(
			fmt.Sprintf("Enable incremental check #%d for staged build?", i+1),
			"",
			"Enable check",
			"Keep disabled",
			sharedPR,
			"",
		))
	}
	setTodoPRURL(s, sharedPR, todos...)

	cards, fallbacks := s.decisionGroupsCards(ctx)
	if len(cards) == 0 || len(cards) != len(fallbacks) {
		t.Fatalf("unexpected cards/fallbacks lengths: %d / %d", len(cards), len(fallbacks))
	}
	for i, c := range cards {
		js := c.JSON()
		if len(js) > botcard.MaxBytes {
			t.Fatalf("card %d exceeds MaxBytes: %d > %d", i, len(js), botcard.MaxBytes)
		}
		if len(c.Body.Elements) > botcard.MaxElements {
			t.Fatalf("card %d exceeds MaxElements: %d > %d", i, len(c.Body.Elements), botcard.MaxElements)
		}
		if fallbacks[i] == "" {
			t.Fatalf("card %d missing plain-text fallback", i)
		}
	}

	_, buttons, panels, _ := inspectBatchCardJSON(t, cards[0].JSON())
	if len(buttons) != 1 {
		t.Fatalf("expected 1 batch button for 10-item group, got %d", len(buttons))
	}
	firstChunk, rawChunk := decodeButtonItems(t, buttons[0])
	if len(firstChunk) != batchDecisionMaxButtonItems {
		t.Fatalf("button carried %d items, want cap %d", len(firstChunk), batchDecisionMaxButtonItems)
	}
	if len(rawChunk) > batchDecisionCallbackMaxBytes {
		t.Fatalf("serialized items payload = %d bytes, want <= %d", len(rawChunk), batchDecisionCallbackMaxBytes)
	}
	if !strings.Contains(cards[0].JSON(), "first 8 of 10") {
		t.Fatalf("expected cap note in card:\n%s", cards[0].JSON())
	}
	if len(panels) != 1 || panels[0].expanded {
		t.Fatalf("expected 1 collapsed overflow detail panel, got %+v", panels)
	}
	assertStyledBatchPanel(t, panels[0])

	// Confirm the first 8 items -> redrawn card exposes a fresh button for the remaining 2!
	resp := pressBatchCard(t, s, buttons[0].value, "om_batch_cap")
	if resp.Toast == nil || resp.Toast.Type != "success" || !strings.Contains(resp.Toast.Content, "8") {
		t.Fatalf("first chunk toast = %+v, want success for 8 items", resp.Toast)
	}
	redrawn := resp.Card.Data.(*botcard.Card)
	if len(redrawn.JSON()) > botcard.MaxBytes {
		t.Fatalf("redrawn card exceeds MaxBytes: %d", len(redrawn.JSON()))
	}
	_, nextBtns, _, _ := inspectBatchCardJSON(t, redrawn.JSON())
	if len(nextBtns) != 1 {
		t.Fatalf("expected 1 button for remaining 2 items, got %d", len(nextBtns))
	}
	secondChunk, _ := decodeButtonItems(t, nextBtns[0])
	if len(secondChunk) != 2 {
		t.Fatalf("remaining chunk = %d items, want 2", len(secondChunk))
	}
}

// TestLarkBatchDecisionCommandRoutingEmptyAndLocales exercises /decisions and its aliases end-to-end
// through FeishuMessage for empty state and renders populated cards across en, zh-Hans, and ja.
func TestLarkBatchDecisionCommandRoutingEmptyAndLocales(t *testing.T) {
	needsLarkLayer(t)

	// Empty state across all command aliases.
	for _, cmd := range []string{"/decisions", "/decision", "/拍板", "/待拍板"} {
		t.Run("empty_"+cmd, func(t *testing.T) {
			s, f, posts := overviewHub(t, "https://hub.example.com")
			_ = f
			hub := s.hub.(*fakeHub)
			beforeSend := len(sendOnces(hub))
			feishuSay(t, s, hub, nil, p2pText("om_cmd", cmd, "", ""), "")
			if len(sendOnces(hub)) != beforeSend {
				t.Fatalf("%s fell through to conversation", cmd)
			}
			if len(*posts) != 1 {
				t.Fatalf("%s posted %d cards, want 1", cmd, len(*posts))
			}
			cardJSON := (*posts)[0]["card"].(string)
			if !strings.Contains(cardJSON, "暂时没有等你拍板的事。") {
				t.Fatalf("%s empty card missing empty copy:\n%s", cmd, cardJSON)
			}
			if strings.Contains(cardJSON, `"batch_decide"`) {
				t.Fatalf("%s empty card should not render batch buttons:\n%s", cmd, cardJSON)
			}
		})
	}

	// 3-locale rendering check (en, zh-Hans, ja).
	locales := []struct {
		lang           i18n.Lang
		wantBtnSub     string
		wantIndivSub   string
		wantReasonSub  string
		wantDetailsSub string
		wantConfirmSub string
	}{
		{i18n.En, "Confirm all recommended (2)", "Needs individual review", "Irreversible", "View details & overflow items", "Confirm 2 recommended decisions?"},
		{i18n.ZhHans, "一键确认推荐（2 项）", "需逐项确认", "不可逆操作", "展开详情与更多条目", "确认这 2 项推荐决定？"},
		{i18n.Ja, "おすすめを一括確認（2 件）", "個別確認が必要", "取り消し不可", "詳細と残りの項目を表示", "おすすめ 2 件を一括確定しますか？"},
	}

	const sharedPR = "https://code.example.com/team/service-alpha/-/merge_requests/99"
	s, f, todos := newLarkBatchDecisionEnv(t, 3)
	raiseDecision(t, s, f, todos[0], todos, safePriorityDecision("Enable retry jitter?", "Detailed evidence note.", "Enable", "Keep fixed", sharedPR, ""))
	raiseDecision(t, s, f, todos[1], todos, safePriorityDecision("Enable structured JSON logs?", "", "JSON logs", "Plain text", sharedPR, ""))
	raiseDecision(t, s, f, todos[2], todos, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict": "needs_user", "why_owner": whyIrreversible, "headline": "Delete staging database?",
		"recommend": "Keep DB", "cost_of_waiting": "Staging database stays provisioned.",
		"options": []map[string]string{{"label": "Keep DB", "leads_to": "Keeps DB"}, {"label": "Drop DB", "leads_to": "Drops DB"}},
	})
	setTodoPRURL(s, sharedPR, todos[0], todos[1])

	for _, tc := range locales {
		t.Run("locale_"+string(tc.lang), func(t *testing.T) {
			posts := wireFakeFeishuForBatch(f, tc.lang, "https://hub.example.com")
			before := len(posts())
			feishuSay(t, s, f, nil, p2pText("om_loc_"+string(tc.lang), "/decisions", "", ""), "")
			got := posts()[before:]
			if len(got) != 1 {
				t.Fatalf("posted %d cards for %s, want 1", len(got), tc.lang)
			}
			raw := got[0]["card"].(string)
			if strings.Contains(raw, "assistant-reports.") || strings.Contains(raw, "assistant-feishu") {
				t.Fatalf("%s card leaked raw i18n key:\n%s", tc.lang, raw)
			}
			card, buttons, panels, allMD := inspectBatchCardJSON(t, raw)
			for _, tag := range card.Header.TextTagList {
				if n := utf8.RuneCountInString(tag.Text.Content); n > 12 {
					t.Errorf("%s header tag %q exceeds 12 runes (%d)", tc.lang, tag.Text.Content, n)
				}
			}
			if len(buttons) != 1 || !strings.Contains(buttons[0].text, tc.wantBtnSub) {
				t.Fatalf("%s buttons = %+v, want text containing %q", tc.lang, buttons, tc.wantBtnSub)
			}
			confTitle, _ := buttons[0].confirm["title"].(map[string]any)
			if gotTitle, _ := confTitle["content"].(string); !strings.Contains(gotTitle, tc.wantConfirmSub) {
				t.Fatalf("%s confirm title = %q, want %q", tc.lang, gotTitle, tc.wantConfirmSub)
			}
			if !strings.Contains(allMD, tc.wantIndivSub) || !strings.Contains(allMD, tc.wantReasonSub) {
				t.Fatalf("%s markdown missing %q or %q:\n%s", tc.lang, tc.wantIndivSub, tc.wantReasonSub, allMD)
			}
			if len(panels) != 1 || panels[0].title != tc.wantDetailsSub || panels[0].expanded {
				t.Fatalf("%s collapsible panel = %+v, want collapsed title %q", tc.lang, panels, tc.wantDetailsSub)
			}
		})
	}
}

// TestLarkBatchDecisionFullCallbackValueByteBudget verifies that selectBatchButtonItems measures
// the ENTIRE marshaled CardKit behaviors[0].value map (including "a", CJK "label", and JSON-escaped
// "items") and strictly caps it at <= batchDecisionCallbackMaxBytes (< 2048 B) even with 8 long CJK
// option labels and a long PR URL.
func TestLarkBatchDecisionFullCallbackValueByteBudget(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 8)
	wireFakeFeishuForBatch(f, i18n.ZhHans, "https://hub.example.com")
	ctx := context.Background()

	longPR := "https://code.example.com/organization-alpha/platform-subsystem/service-worker-pipeline/-/merge_requests/987654321"
	for i, td := range todos {
		// Each CJK recommended option (~48 runes = ~144 UTF-8 bytes + escaped quotes) forces 8 items
		// well above 1800 bytes when marshaled inside the full callback value map.
		rec := fmt.Sprintf("第%d项：启用\"增量缓存\"与阶段性回读校验（完整配置方案，支持一键回滚）", i+1)
		raiseDecision(t, s, f, td, todos, safePriorityDecision(
			fmt.Sprintf("是否对任务 %d 启用增量缓存与阶段性回读校验？", i+1),
			"",
			rec,
			"暂不启用",
			longPR,
			"",
		))
	}
	setTodoPRURL(s, longPR, todos...)

	cards, _ := s.decisionGroupsCards(ctx)
	if len(cards) == 0 {
		t.Fatal("expected at least 1 card")
	}
	_, buttons, _, _ := inspectBatchCardJSON(t, cards[0].JSON())
	if len(buttons) != 1 {
		t.Fatalf("got %d batch buttons, want 1", len(buttons))
	}
	btn := buttons[0]
	if _, hasGroup := btn.value["group"]; hasGroup {
		t.Fatalf("button value must omit unused group field: %+v", btn.value)
	}
	rawFull, err := json.Marshal(btn.value)
	if err != nil {
		t.Fatalf("marshal full button value: %v", err)
	}
	if len(rawFull) > batchDecisionCallbackMaxBytes || len(rawFull) >= 2048 {
		t.Fatalf("full marshaled behaviors[0].value = %d bytes, want <= %d (< 2048)\n%s", len(rawFull), batchDecisionCallbackMaxBytes, string(rawFull))
	}
	btnItems, _ := decodeButtonItems(t, btn)
	if len(btnItems) == 0 || len(btnItems) >= 8 {
		t.Fatalf("expected full callback byte budget to cap long CJK batch below 8 items (got %d, full=%d bytes)", len(btnItems), len(rawFull))
	}
	if !strings.Contains(cards[0].JSON(), fmt.Sprintf("%d / 8", len(btnItems))) {
		t.Fatalf("expected batch cap note showing %d / 8:\n%s", len(btnItems), cards[0].JSON())
	}

	// Clicking the button confirms all carried items cleanly and exposes the remaining items on redraw.
	resp := pressBatchCard(t, s, btn.value, "om_cjk_budget")
	if resp.Toast == nil || resp.Toast.Type != "success" {
		t.Fatalf("CJK budget batch toast = %+v, want success", resp.Toast)
	}
	redrawn := resp.Card.Data.(*botcard.Card)
	_, nextBtns, _, _ := inspectBatchCardJSON(t, redrawn.JSON())
	if len(nextBtns) != 1 {
		t.Fatalf("expected 1 button for remaining items, got %d", len(nextBtns))
	}
	nextRaw, _ := json.Marshal(nextBtns[0].value)
	if len(nextRaw) > batchDecisionCallbackMaxBytes || len(nextRaw) >= 2048 {
		t.Fatalf("redrawn full callback value = %d bytes, want <= %d", len(nextRaw), batchDecisionCallbackMaxBytes)
	}
}

// TestLarkBatchDecisionRedactedAndHealthTitleLeakBlocked verifies that Health/redacted todos
// (via todoPolicyBlocked OR exitPolicy) are excluded from /decisions cards, rejected server-side
// under the lock on tampered callbacks, and NEVER leak their titles into redrawn Feishu cards
// (even on tampered or stale callbacks).
func TestLarkBatchDecisionRedactedAndHealthTitleLeakBlocked(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 3)
	wireFakeFeishuForBatch(f, i18n.En, "https://hub.example.com")
	ctx := context.Background()

	const (
		healthSecretTitle = "Cardiology lab follow-up results"
		originSecretTitle = "Sleep apnea monitor calibration"
	)

	// Mark todos[0] as belonging to SpaceHealth (todoPolicyBlocked via t.Spaces).
	// Mark todos[1] as originating from a Health-space session (todoPolicyBlocked + exitPolicy via session space).
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "health-sess-1", MachineID: "server", Cwd: "/home/u/.persona/health", Assistant: true, Space: SpaceHealth, Status: proto.StatusIdle},
	)
	s.todos.mu.Lock()
	s.todos.todos[todos[0].ID].Title = healthSecretTitle
	s.todos.todos[todos[0].ID].Spaces = []TodoSpace{{Space: SpaceHealth}}
	s.todos.todos[todos[1].ID].Title = originSecretTitle
	s.todos.todos[todos[1].ID].Origin = "health-sess-1"
	s.todos.todos[todos[2].ID].Title = "Normal staging check"
	s.todos.mu.Unlock()

	raiseDecision(t, s, f, todos[0], todos, safePriorityDecision("Share clinic summary?", "", "Share", "Hold", "", ""))
	raiseDecision(t, s, f, todos[1], todos, safePriorityDecision("Adjust nightly tracking?", "", "Adjust", "Keep", "", ""))
	raiseDecision(t, s, f, todos[2], todos, safePriorityDecision("Enable staging lint?", "", "Enable", "Skip", "", ""))

	// 1. /decisions card MUST exclude both Health/redacted todos and never mention their titles.
	cards, fallbacks := s.decisionGroupsCards(ctx)
	if len(cards) != 1 {
		t.Fatalf("got %d cards, want 1", len(cards))
	}
	rawCard := cards[0].JSON()
	for _, secret := range []string{healthSecretTitle, originSecretTitle} {
		if strings.Contains(rawCard, secret) || strings.Contains(fallbacks[0], secret) {
			t.Fatalf("redacted secret title %q leaked into /decisions card or fallback!\ncard=%s\nfb=%s", secret, rawCard, fallbacks[0])
		}
	}
	_, btns, _, _ := inspectBatchCardJSON(t, rawCard)
	if len(btns) != 1 {
		t.Fatalf("got %d batch buttons, want 1 (normal todo only)", len(btns))
	}
	btnItems, _ := decodeButtonItems(t, btns[0])
	if len(btnItems) != 1 || btnItems[0].TodoID != todos[2].ID {
		t.Fatalf("batch button items = %+v, want only normal todo %s", btnItems, todos[2].ID)
	}

	// 2. Tampered callback targeting both Health todos with their real live fences -> rejected AND zero title leak!
	liveFence := func(todoID, opt string) batchDecisionItem {
		a, err := s.askRound(ctx, todoID, "")
		if err != nil || a == nil {
			t.Fatalf("missing ask on %s: %v", todoID, err)
		}
		return batchDecisionItem{
			TodoID:          todoID,
			Option:          opt,
			ExpectedAskID:   "todo:decision@" + a.AskedAt.Format(timeKeyLayout),
			ExpectedAskedAt: a.AskedAt.Format(timeKeyLayout),
		}
	}
	tampered := []batchDecisionItem{
		liveFence(todos[0].ID, "Share"),
		liveFence(todos[1].ID, "Adjust"),
	}
	rawTampered, _ := json.Marshal(tampered)
	sentBefore := len(sentToAgent(f))
	resp := pressBatchCard(t, s, map[string]any{"a": "batch_decide", "items": string(rawTampered)}, "om_health_tamper")
	if resp.Toast == nil || !strings.Contains(resp.Toast.Content, "None confirmed") {
		t.Fatalf("health tamper toast = %+v, want None confirmed", resp.Toast)
	}
	if len(sentToAgent(f)) != sentBefore {
		t.Fatalf("health tamper sent %d agent messages, want 0", len(sentToAgent(f))-sentBefore)
	}
	redrawJSON := resp.Card.Data.(*botcard.Card).JSON()
	for _, secret := range []string{healthSecretTitle, originSecretTitle} {
		if strings.Contains(redrawJSON, secret) {
			t.Fatalf("tampered callback leaked redacted title %q into redrawn card:\n%s", secret, redrawJSON)
		}
	}
	if !strings.Contains(redrawJSON, "Private task") {
		t.Fatalf("redrawn card should use neutral Private task label:\n%s", redrawJSON)
	}

	// 3. Even a STALE callback targeting a Health todo (wrong fence) must NOT leak its title!
	staleHealth := []batchDecisionItem{{
		TodoID:          todos[0].ID,
		Option:          "Share",
		ExpectedAskID:   "todo:decision@2020-01-01T00:00:00Z",
		ExpectedAskedAt: "2020-01-01T00:00:00Z",
	}}
	rawStale, _ := json.Marshal(staleHealth)
	staleResp := pressBatchCard(t, s, map[string]any{"a": "batch_decide", "items": string(rawStale)}, "om_health_stale")
	staleJSON := staleResp.Card.Data.(*botcard.Card).JSON()
	if strings.Contains(staleJSON, healthSecretTitle) {
		t.Fatalf("stale callback leaked redacted title %q:\n%s", healthSecretTitle, staleJSON)
	}
}

// TestLarkBatchDecisionNineItemTamperRejected verifies that submitting > batchDecisionMaxButtonItems (9)
// valid items in a tampered callback fails closed at parse time with zero items applied.
func TestLarkBatchDecisionNineItemTamperRejected(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 9)
	wireFakeFeishuForBatch(f, i18n.En, "https://hub.example.com")
	ctx := context.Background()

	items := make([]batchDecisionItem, 0, 9)
	for i, td := range todos {
		raiseDecision(t, s, f, td, todos, safePriorityDecision(fmt.Sprintf("Enable check %d?", i+1), "", "Enable", "Skip", "", ""))
		a, err := s.askRound(ctx, td.ID, "")
		if err != nil || a == nil {
			t.Fatalf("missing ask on %s: %v", td.ID, err)
		}
		items = append(items, batchDecisionItem{
			TodoID:          td.ID,
			Option:          "Enable",
			ExpectedAskID:   "todo:decision@" + a.AskedAt.Format(timeKeyLayout),
			ExpectedAskedAt: a.AskedAt.Format(timeKeyLayout),
		})
	}
	raw, _ := json.Marshal(items)
	sentBefore := len(sentToAgent(f))
	resp := pressBatchCard(t, s, map[string]any{"a": "batch_decide", "items": string(raw)}, "om_nine_tamper")
	if resp.Toast == nil || resp.Toast.Type != "info" || resp.Card != nil {
		t.Fatalf("9-item tampered callback = %+v, want fail-closed info toast with nil card", resp)
	}
	if len(sentToAgent(f)) != sentBefore {
		t.Fatalf("9-item tampered callback sent %d agent messages, want 0", len(sentToAgent(f))-sentBefore)
	}
	for _, td := range todos {
		if a, _ := s.askRound(ctx, td.ID, ""); a == nil {
			t.Fatalf("todo %s was wrongly resolved by oversized 9-item payload", td.ID)
		}
	}
}

// TestLarkBatchDecisionDismissTOCTOUBlocked verifies that if a user dismisses a decision in the App
// after a Feishu batch card was rendered, tapping the old batch button skips the dismissed item
// atomically under the action lock rather than un-dismissing and executing it.
func TestLarkBatchDecisionDismissTOCTOUBlocked(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 2)
	wireFakeFeishuForBatch(f, i18n.En, "https://hub.example.com")
	ctx := context.Background()

	const sharedPR = "https://code.example.com/team/service-alpha/-/merge_requests/123"
	raiseDecision(t, s, f, todos[0], todos, safePriorityDecision("Enable retry on staging?", "", "Enable", "Skip", sharedPR, ""))
	raiseDecision(t, s, f, todos[1], todos, safePriorityDecision("Enable verbose metrics?", "", "Enable", "Skip", sharedPR, ""))
	setTodoPRURL(s, sharedPR, todos[0], todos[1])

	cards, _ := s.decisionGroupsCards(ctx)
	_, btns, _, _ := inspectBatchCardJSON(t, cards[0].JSON())
	if len(btns) != 1 {
		t.Fatalf("got %d buttons, want 1", len(btns))
	}
	oldVal := btns[0].value

	// User dismisses todos[1]'s review in the App before tapping the old Feishu card button.
	td1 := todoNow(s, todos[1].ID)
	rev := currentDecisionReview(td1)
	if rev == nil {
		t.Fatalf("expected active decision review on %s", todos[1].ID)
	}
	s.reviewDismissals.mu.Lock()
	s.reviewDismissals.loaded = true
	if s.reviewDismissals.byTodo == nil {
		s.reviewDismissals.byTodo = map[string]taskReviewDismissal{}
	}
	s.reviewDismissals.byTodo[todos[1].ID] = taskReviewDismissal{
		decisionReview: decisionReview{ReviewAt: rev.ReviewAt, DismissalID: "dism_test_1"},
	}
	s.reviewDismissals.mu.Unlock()

	sentBefore := len(sentToAgent(f))
	resp := pressBatchCard(t, s, oldVal, "om_dismiss_toctou")
	if resp.Toast == nil || resp.Toast.Type != "warning" || !strings.Contains(resp.Toast.Content, "Confirmed 1, skipped or failed 1") {
		t.Fatalf("dismiss TOCTOU toast = %+v, want partial warning", resp.Toast)
	}
	if got := len(sentToAgent(f)) - sentBefore; got != 1 {
		t.Fatalf("agent sends = %d, want 1 (dismissed item must not be executed)", got)
	}
	if a, _ := s.askRound(ctx, todos[0].ID, ""); a != nil {
		t.Fatalf("non-dismissed todo %s should be resolved", todos[0].ID)
	}
	if a, _ := s.askRound(ctx, todos[1].ID, ""); a == nil {
		t.Fatalf("dismissed todo %s ask must not be answered by stale batch card", todos[1].ID)
	}
	dismissed, err := s.decisionDismissed(ctx, todoNow(s, todos[1].ID))
	if err != nil || !dismissed {
		t.Fatalf("todos[1] must remain dismissed (dismissed=%v err=%v)", dismissed, err)
	}
	redrawJSON := resp.Card.Data.(*botcard.Card).JSON()
	if !strings.Contains(redrawJSON, "Changed or already handled") {
		t.Fatalf("redrawn card should explain dismissed item was skipped:\n%s", redrawJSON)
	}
}

// batchTestStore wraps profileTaskStore + todoStore to inject controlled ListTodos errors and
// active todoBlockerStore rows for testing reload failures and todos_v2 blocker gating.
type batchTestStore struct {
	*profileTaskStore
	todoStore
	mu          sync.Mutex
	failList    bool
	blockerRows []db.TodoBlockerRow
}

func (st *batchTestStore) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	st.mu.Lock()
	fail := st.failList
	st.mu.Unlock()
	if fail {
		return nil, errors.New("todo store temporarily unavailable")
	}
	return nil, nil
}

func (st *batchTestStore) ListActiveTodoBlockers(context.Context) ([]db.TodoBlockerRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(st.blockerRows), nil
}

func (st *batchTestStore) ListTodoReadinessBlockers(context.Context, []string) ([]db.TodoBlockerRow, error) {
	return nil, nil
}

func (st *batchTestStore) ListTodoBlockersByTodo(context.Context, string) ([]db.TodoBlockerRow, error) {
	return nil, nil
}

func (st *batchTestStore) ListActiveTodoBlockersByTarget(context.Context, string) ([]db.TodoBlockerRow, error) {
	return nil, nil
}

// TestLarkBatchDecisionReloadFailureNotAllClear verifies that when reloading remaining pending
// decisions fails during result-card rendering, the card does NOT falsely claim "All pending
// decisions are clear" in green and instead prompts the user to refresh with /decisions.
func TestLarkBatchDecisionReloadFailureNotAllClear(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 1)
	wireFakeFeishuForBatch(f, i18n.En, "https://hub.example.com")
	ctx := context.Background()

	st := &batchTestStore{
		profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
		failList:         true,
	}
	s.setStore(func() Store { return st })
	s.todos.mu.Lock()
	s.todos.loaded = false
	s.todos.mu.Unlock()

	card := s.renderBatchDecisionResultCard(
		ctx,
		i18n.En,
		"Staging checks",
		[]batchDecisionItem{{TodoID: todos[0].ID, Option: "Enable"}},
		map[string]string{todos[0].ID: "Task 1"},
		batchDecisionResponse{
			Succeeded: 1,
			Results:   []batchDecisionResult{{TodoID: todos[0].ID, OK: true}},
		},
	)
	raw := card.JSON()
	parsed, _, _, _ := inspectBatchCardJSON(t, raw)
	if parsed.Header.Template == botcard.Green {
		t.Fatalf("reload failure card must NOT render green all-clear header:\n%s", raw)
	}
	if strings.Contains(raw, "All pending decisions are clear.") {
		t.Fatalf("reload failure card must NOT claim all pending decisions are clear:\n%s", raw)
	}
	if !strings.Contains(raw, "Could not refresh remaining pending decisions") || !strings.Contains(raw, "/decisions") {
		t.Fatalf("reload failure card missing refresh guidance note:\n%s", raw)
	}
}

// TestLarkBatchDecisionSharedBlockerGrouping verifies that saved blockers group related decisions.
func TestLarkBatchDecisionSharedBlockerGrouping(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 2)
	wireFakeFeishuForBatch(f, i18n.En, "https://hub.example.com")
	ctx := context.Background()

	raiseDecision(t, s, f, todos[0], todos, safePriorityDecision("Enable canary probe A?", "", "Enable", "Skip", "", ""))
	raiseDecision(t, s, f, todos[1], todos, safePriorityDecision("Enable canary probe B?", "", "Enable", "Skip", "", ""))

	const sharedBlockerRef = "https://code.example.com/team/core/-/merge_requests/55"
	st := &batchTestStore{
		profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
		blockerRows: []db.TodoBlockerRow{
			{ID: "blk_1", TodoID: todos[0].ID, Kind: "pr", TargetRef: sharedBlockerRef},
			{ID: "blk_2", TodoID: todos[1].ID, Kind: "pr", TargetRef: sharedBlockerRef},
		},
	}
	s.setStore(func() Store { return st })

	onGroups := s.pendingDecisionGroups(ctx, false)
	foundBlocker := false
	for _, g := range onGroups.Groups {
		if g.CauseKind == assistantwire.TodoDecisionCauseKindSharedBlocker && g.Count == 2 {
			foundBlocker = true
		}
	}
	if !foundBlocker {
		t.Fatalf("todos_v2=true should group by shared_blocker: %+v", onGroups.Groups)
	}
}

// TestLarkBatchDecisionCollapsiblePreservesValidTagsAndMarkdown verifies that decisionformat.AppendBoundedCollapsible
// drops whole sections/lines first and sanitizes any single-line clip so CardKit <text_tag>, links,
// and bold markers never break under tight byte budgets.
func TestLarkBatchDecisionCollapsiblePreservesValidTagsAndMarkdown(t *testing.T) {
	// Case 1: multiple sections exceed budget -> trailing section dropped whole, kept sections intact.
	c := botcard.NewCard("Pending", botcard.Orange, "Pending")
	c.Markdown(strings.Repeat("x", botcard.MaxBytes-1300))
	sec1 := "**Task A**\n" + botcard.InlineTag("Irreversible", botcard.Red) + "\n[Take a look](https://example.com/a)"
	sec2 := "**Task B**\n" + botcard.InlineTag("Visible to others", botcard.Red) + "\n" + strings.Repeat("details ", 160)
	decisionformat.AppendBoundedCollapsible(c, i18n.En, []string{sec1, sec2})
	js := c.JSON()
	if len(js) > botcard.MaxBytes {
		t.Fatalf("card exceeds MaxBytes: %d > %d", len(js), botcard.MaxBytes)
	}
	_, _, panels, _ := inspectBatchCardJSON(t, js)
	if len(panels) != 1 {
		t.Fatalf("expected 1 collapsible panel, got %d", len(panels))
	}
	assertStyledBatchPanel(t, panels[0])
	if !strings.Contains(panels[0].markdown, sec1) || strings.Contains(panels[0].markdown, "Task B") {
		t.Fatalf("expected sec1 intact and sec2 dropped whole:\n%s", panels[0].markdown)
	}

	// Case 2: single line with trailing <text_tag> and markdown link clipped under tight budget -> tags stay balanced.
	sanitized := decisionformat.SanitizeTruncatedMarkdown("**Important** context <text_tag color='red'>Irrevers")
	if strings.Count(sanitized, "<text_tag") != strings.Count(sanitized, "</text_tag>") {
		t.Fatalf("unbalanced text_tag after sanitize: %q", sanitized)
	}
	if strings.Count(sanitized, "**")%2 != 0 {
		t.Fatalf("unbalanced bold markers after sanitize: %q", sanitized)
	}
	sanitizedLink := decisionformat.SanitizeTruncatedMarkdown("**Note** details [Open](https://example.com/very/long")
	if strings.Contains(sanitizedLink, "[Open](") {
		t.Fatalf("broken markdown link survived sanitize: %q", sanitizedLink)
	}
}

// TestLarkBatchDecisionPageBtnAndTrimmedOptionAlignment verifies that in-app /todos/<id> links
// use botcard.PageBtn (with desktop sidebar pc_url) while external PR URLs use LinkBtn, and that
// legacy asks with untrimmed Recommend whitespace are excluded from batch eligibility so
// chooseOptionLocked cannot fail with 400.
func TestLarkBatchDecisionPageBtnAndTrimmedOptionAlignment(t *testing.T) {
	needsLarkLayer(t)
	s, f, todos := newLarkBatchDecisionEnv(t, 2)
	wireFakeFeishuForBatch(f, i18n.En, "https://hub.example.com")
	ctx := context.Background()

	// 1. Single reversible item with in-app session link uses botcard.PageBtn (desktop sidebar pc_url).
	raiseDecision(t, s, f, todos[0], todos, safePriorityDecision("Enable incremental tests?", "", "Enable", "Skip", "", ""))
	cards, _ := s.decisionGroupsCards(ctx)
	js := cards[0].JSON()
	if !strings.Contains(js, "applink.feishu.cn/client/web_url/open?mode=sidebar-semi") || !strings.Contains(js, "https://hub.example.com/") {
		t.Fatalf("in-app link button should use PageBtn sidebar pc_url:\n%s", js)
	}

	// 2. When ask.Link is empty, falls back to /todos/<id> and also uses botcard.PageBtn.
	s.accept.mu.Lock()
	if a := s.accept.asks[todos[0].ID]; a != nil {
		a.Link = ""
	}
	s.accept.mu.Unlock()
	cardsTodo, _ := s.decisionGroupsCards(ctx)
	jsTodo := cardsTodo[0].JSON()
	if !strings.Contains(jsTodo, "applink.feishu.cn/client/web_url/open?mode=sidebar-semi") || !strings.Contains(jsTodo, "/todos/"+todos[0].ID) {
		t.Fatalf("in-app /todos/<id> fallback button should use PageBtn sidebar pc_url:\n%s", jsTodo)
	}

	// Shared external PR URL -> uses plain LinkBtn (no sidebar pc_url).
	const extPR = "https://code.example.com/team/service-alpha/-/merge_requests/31"
	raiseDecision(t, s, f, todos[1], todos, safePriorityDecision("Enable strict lint?", "", "Enable", "Skip", extPR, ""))
	setTodoPRURL(s, extPR, todos[0], todos[1])
	cards2, _ := s.decisionGroupsCards(ctx)
	js2 := cards2[0].JSON()
	if strings.Contains(js2, "applink.feishu.cn/client/web_url/open?mode=sidebar-semi") {
		t.Fatalf("external PR link button should use plain LinkBtn, not PageBtn:\n%s", js2)
	}

	// Untrimmed Recommend whitespace must be rejected by batchRecommendEligible (matching chooseOptionLocked).
	ask, err := s.askRound(ctx, todos[0].ID, "")
	if err != nil || ask == nil {
		t.Fatalf("missing ask on %s", todos[0].ID)
	}
	askCopy := *ask
	askCopy.Recommend = " " + askCopy.Recommend + " "
	if batchRecommendEligible(todoNow(s, todos[0].ID), &askCopy) {
		t.Fatalf("batchRecommendEligible must reject untrimmed Recommend %q", askCopy.Recommend)
	}
}
