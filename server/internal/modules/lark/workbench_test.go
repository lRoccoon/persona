package lark

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A card names where an item came from in words: a connector's label for it, else its source's name (a subscription's
// one row has no label, #5671), never the source's id.
func TestWorkbenchSourceIsAName(t *testing.T) {
	for _, c := range []struct {
		it   assistantwire.WorkbenchItem
		want string
	}{
		{assistantwire.WorkbenchItem{Source: "github", AccountName: "GitHub", Connector: true, ConnectorLabel: "Review requested"}, "Review requested"},
		{assistantwire.WorkbenchItem{Source: "sub_example", AccountName: "Example group", Connector: true}, "Example group"},
		{assistantwire.WorkbenchItem{Source: "sub_example", Connector: true}, "sub_example"},
	} {
		if got := wbSource(i18n.En, c.it); got != c.want {
			t.Errorf("%+v: %q, want %q", c.it, got, c.want)
		}
	}
}

// Sending a draft goes out under the owner's name: its button asks first in Feishu's dialog, Redraft does not.
func TestDraftCardSendAsksFirst(t *testing.T) {
	s := newTestService(t, newFakeHub())
	it := assistantwire.WorkbenchItem{ID: "i1", Source: "lark", Title: "项目群", Sender: "张三", Preview: "明天能发吗？"}
	js := s.sink().s.draftCard(context.Background(), it, "可以，明早发。", nil, "").JSON()
	if n := strings.Count(js, `"confirm":`); n != 1 || !strings.Contains(js, `"op":"send"`) || !strings.Contains(js, `"op":"redraft"`) {
		t.Fatalf("the draft card asks first %d times: %s", n, js)
	}
}

// Home card companion bot links must render as real open_url buttons (never inside the callback nav overflow menu),
// and inboxCard's mute overflow menu stays strictly callback-only.
func TestHomeCardCompanionsAndInboxCardNoDeadOverflowLinks(t *testing.T) {
	s := newTestService(t, newFakeHub())
	ctx := context.Background()
	s.sink().s.book(ctx, func(b chatBook) {
		b.SetCompanions([]CompanionBot{
			{Kind: CompanionInbox, Name: "Inbox", AppID: "cli_inboxbot01"},
			{Kind: CompanionNotify, Name: "Notices", AppID: "cli_noticebot1"},
			{Kind: CompanionNotify, Name: "Digest", AppID: "cli_digestbot2"},
		})
	})
	features := assistantwire.FeishuFeatures{Main: true, Agents: true, Workbench: true}
	home, _, _ := s.sink().s.homeCard(ctx, features)
	homeJS := home.JSON()
	if err := botcard.ValidateOverflowActions(homeJS); err != nil {
		t.Fatalf("homeCard failed overflow invariant: %v\n%s", err, homeJS)
	}
	if strings.Contains(homeJS, `"multi_url"`) || strings.Contains(homeJS, `"_open"`) {
		t.Fatalf("homeCard contains dead overflow link payload:\n%s", homeJS)
	}
	// Verify all three companion bots render as real open_url buttons.
	var doc map[string]any
	if err := json.Unmarshal([]byte(homeJS), &doc); err != nil {
		t.Fatal(err)
	}
	openURLs := map[string]bool{}
	var walk func(any)
	walk = func(n any) {
		switch v := n.(type) {
		case map[string]any:
			if v["tag"] == "button" {
				if behs, ok := v["behaviors"].([]any); ok {
					for _, raw := range behs {
						if b, ok := raw.(map[string]any); ok && b["type"] == "open_url" {
							if u, _ := b["default_url"].(string); u != "" {
								openURLs[u] = true
							}
						}
					}
				}
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(doc)
	for _, appID := range []string{"cli_inboxbot01", "cli_noticebot1", "cli_digestbot2"} {
		found := false
		for u := range openURLs {
			if strings.Contains(u, "appId="+appID) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("homeCard missing open_url button for %s; got open_url targets %v\n%s", appID, openURLs, homeJS)
		}
	}

	// Inbox card mute overflow stays callback-only with zero URL options.
	s.wb().inbox = []assistantwire.WorkbenchItem{
		{
			ID:     "ib_1",
			Source: "lark",
			Sender: "Alice",
			Title:  "Project chat",
			Tier:   tierAction,
			Lark:   true,
			Mutes:  []assistantwire.WorkbenchMute{{Tag: "sender", Value: "u1", Name: "Alice"}},
		},
	}
	inbox, _ := s.sink().s.inboxCard(ctx)
	inboxJS := inbox.JSON()
	if err := botcard.ValidateOverflowActions(inboxJS); err != nil {
		t.Fatalf("inboxCard failed overflow invariant: %v\n%s", err, inboxJS)
	}
	if !strings.Contains(inboxJS, `"tag":"overflow"`) || !strings.Contains(inboxJS, `op=mute`) {
		t.Fatalf("inboxCard missing callback mute overflow:\n%s", inboxJS)
	}
}

func TestInboxCardTaskStatusLineRendering(t *testing.T) {
	ctx := context.Background()

	// 1. Empty or whitespace-only TaskStatusLine leaves the rendered card byte-for-byte identical.
	baseItem := assistantwire.WorkbenchItem{
		ID:      "ib_base",
		Source:  "lark",
		Sender:  "Alice",
		Title:   "Release chat",
		Summary: "Ready to cut the build?",
		Tier:    tierAction,
		Lark:    true,
		Mutes:   []assistantwire.WorkbenchMute{{Tag: "sender", Value: "u1", Name: "Alice"}},
	}
	sBase := newTestService(t, newFakeHub())
	sBase.wb().inbox = []assistantwire.WorkbenchItem{baseItem}
	baseCard, baseFB := sBase.sink().s.inboxCard(ctx)
	baseJS := baseCard.JSON()

	wsItem := baseItem
	wsItem.TaskStatusLine = "  \n\t  "
	sBlank := newTestService(t, newFakeHub())
	sBlank.wb().inbox = []assistantwire.WorkbenchItem{wsItem}
	blankCard, blankFB := sBlank.sink().s.inboxCard(ctx)
	if blankCard.JSON() != baseJS || blankFB != baseFB {
		t.Fatalf("whitespace-only TaskStatusLine changed inboxCard output:\ngot  %s\nwant %s", blankCard.JSON(), baseJS)
	}

	// 2. Renders TaskStatusLine flat inside grey font, escapes Markdown & HTML tag chars, flattens newlines,
	// truncates long CJK+Emoji safely at 90 runes, avoids green/approve badges, obeys 24KB & card invariants,
	// and forwards the current Feishu bot language to Host.WorkbenchInbox.
	longUTF8 := strings.Repeat("支付验证🚀", 25) // 125 runes (> 90)
	s := newTestService(t, newFakeHub())
	s.lang = string(i18n.ZhHans)
	s.wb().inbox = []assistantwire.WorkbenchItem{
		{
			ID:             "ib_1",
			Source:         "lark",
			Sender:         "Alice",
			Title:          "Payments",
			Summary:        "Check settlement retries",
			Tier:           tierAction,
			Lark:           true,
			TaskStatusLine: "Payments · *Waiting* _on_ [you]\n</font><text_tag color='green'>Approved</text_tag>",
			Mutes:          []assistantwire.WorkbenchMute{{Tag: "sender", Value: "u1", Name: "Alice"}},
		},
		{
			ID:             "ib_2",
			Source:         "mail",
			Sender:         "Bob",
			Summary:        "Status update",
			Tier:           "fyi",
			Mail:           true,
			TaskStatusLine: longUTF8,
		},
		{
			ID:             "ib_3",
			Source:         "github",
			AccountName:    "GitHub",
			Connector:      true,
			ConnectorLabel: "PR #42",
			Sender:         "Carol",
			Summary:        "CI check",
			Tier:           tierAction,
			TaskStatusLine: "</font><font color='red'>Alert</font> <at id=all> " + strings.Repeat("进度✅", 8),
		},
		{
			ID:             "ib_4",
			Source:         "lark",
			Sender:         "Dave",
			Summary:        "Follow-up",
			Tier:           tierAction,
			Lark:           true,
			TaskStatusLine: strings.Repeat("確認中🔔", 25),
		},
		{
			ID:             "ib_5",
			Source:         "lark",
			Sender:         "Eve",
			Summary:        "Deployment window",
			Tier:           "fyi",
			Lark:           true,
			TaskStatusLine: strings.Repeat("Waiting⏳", 20),
		},
		{
			ID:             "ib_6",
			Source:         "mail",
			Sender:         "Frank",
			Summary:        "Audit log",
			Tier:           "fyi",
			Mail:           true,
			TaskStatusLine: strings.Repeat("审查中📌", 25),
		},
	}

	card, _ := s.sink().s.inboxCard(ctx)
	js := card.JSON()

	if s.wb().inboxLang != i18n.ZhHans {
		t.Fatalf("inboxCard passed lang %q to Host.WorkbenchInbox, want %q", s.wb().inboxLang, i18n.ZhHans)
	}
	if len(s.wb().inboxLimits) != 1 || s.wb().inboxLimits[0] != wbInboxMost {
		t.Fatalf("inboxCard passed projectLimits %v to Host.WorkbenchInbox, want [%d]", s.wb().inboxLimits, wbInboxMost)
	}
	if !utf8.ValidString(js) {
		t.Fatal("inboxCard JSON contains invalid UTF-8")
	}
	if len(js) >= 24*1024 {
		t.Fatalf("inboxCard JSON exceeds 24KB budget: %d bytes", len(js))
	}
	if err := botcard.ValidateCardNesting(js); err != nil {
		t.Fatalf("inboxCard failed ValidateCardNesting: %v\n%s", err, js)
	}
	if err := botcard.ValidateOverflowActions(js); err != nil {
		t.Fatalf("inboxCard failed ValidateOverflowActions: %v\n%s", err, js)
	}
	if strings.Contains(js, "<text_tag color='green'>") || strings.Contains(js, "<font color='green'>") ||
		strings.Contains(js, "<font color='red'>") || strings.Contains(js, "<at id=all>") ||
		strings.Contains(js, `"color":"green"`) || strings.Contains(js, `"template":"green"`) {
		t.Fatalf("inboxCard must never render injected tags/mentions or green/approve badges from TaskStatusLine:\n%s", js)
	}

	var doc struct {
		Body struct {
			Elements []struct {
				Tag     string `json:"tag"`
				Content string `json:"content"`
			} `json:"elements"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(js), &doc); err != nil {
		t.Fatalf("unmarshal inboxCard JSON: %v", err)
	}
	var mdBlocks []string
	for _, el := range doc.Body.Elements {
		if el.Tag == "markdown" {
			mdBlocks = append(mdBlocks, el.Content)
		}
	}
	if len(mdBlocks) != 6 {
		t.Fatalf("expected 6 flat markdown blocks, got %d", len(mdBlocks))
	}

	// Verify Markdown/HTML escaping & newline flattening on item 1.
	wantEscaped := "\n<font color='grey'>" +
		botcard.EscapeMarkdown(clip(oneLine("Payments · *Waiting* _on_ [you]\n</font><text_tag color='green'>Approved</text_tag>"), 90)) +
		"</font>"
	if !strings.HasSuffix(mdBlocks[0], wantEscaped) {
		t.Fatalf("item 1 markdown block missing escaped TaskStatusLine:\ngot  %q\nwant suffix %q", mdBlocks[0], wantEscaped)
	}
	if strings.Contains(mdBlocks[0], "<text_tag color='green'>") {
		t.Fatalf("unescaped tag leaked into markdown block: %q", mdBlocks[0])
	}

	// Verify UTF-8 90-rune truncation on item 2.
	wantClipped := clip(longUTF8, 90)
	if gotRunes := utf8.RuneCountInString(wantClipped); gotRunes != 91 || !strings.HasSuffix(wantClipped, "…") {
		t.Fatalf("unexpected clip result: runes=%d %q", gotRunes, wantClipped)
	}
	wantUTF8Line := "\n<font color='grey'>" + botcard.EscapeMarkdown(wantClipped) + "</font>"
	if !strings.HasSuffix(mdBlocks[1], wantUTF8Line) {
		t.Fatalf("item 2 markdown block missing 90-rune truncated UTF-8 TaskStatusLine:\ngot  %q\nwant suffix %q", mdBlocks[1], wantUTF8Line)
	}

	// Verify explicit escaping of </font><font color='red'> and <at id=all> on item 3.
	if !strings.Contains(mdBlocks[2], "&#60;/font&#62;&#60;font color='red'&#62;Alert&#60;/font&#62; &#60;at id=all&#62;") {
		t.Fatalf("item 3 markdown block did not escape font/mention injection: %q", mdBlocks[2])
	}
	if strings.Contains(mdBlocks[2], "<font color='red'>") || strings.Contains(mdBlocks[2], "<at id=all>") {
		t.Fatalf("unescaped font or mention tag leaked into item 3: %q", mdBlocks[2])
	}

	// Verify language forwarding and wbInboxMost projectLimit for En and Ja as well.
	for _, lang := range []i18n.Lang{i18n.En, i18n.Ja} {
		s.lang = string(lang)
		_, _ = s.sink().s.inboxCard(ctx)
		if s.wb().inboxLang != lang {
			t.Fatalf("inboxCard passed lang %q, want %q", s.wb().inboxLang, lang)
		}
		if limits := s.wb().inboxLimits; limits[len(limits)-1] != wbInboxMost {
			t.Fatalf("inboxCard passed projectLimit %d for lang %s, want %d", limits[len(limits)-1], lang, wbInboxMost)
		}
	}
}

func TestWorkbenchHomeAndTodayPassZeroProjectLimit(t *testing.T) {
	ctx := context.Background()
	features := assistantwire.FeishuFeatures{Main: true, Agents: true, Workbench: true}

	sHome := newTestService(t, newFakeHub())
	sHome.wb().inbox = []assistantwire.WorkbenchItem{
		{ID: "ib_1", Source: "lark", Sender: "Alice", Summary: "Check release", Tier: tierAction, Lark: true},
	}
	_, _, _ = sHome.sink().s.homeCard(ctx, features)
	if limits := sHome.wb().inboxLimits; len(limits) != 1 || limits[0] != 0 {
		t.Fatalf("homeCard must call WorkbenchInbox once with projectLimit=0, got %v", limits)
	}

	sToday := newTestService(t, newFakeHub())
	sToday.wb().inbox = []assistantwire.WorkbenchItem{
		{ID: "ib_1", Source: "lark", Sender: "Alice", Summary: "Check release", Tier: tierAction, Lark: true},
	}
	_, _ = sToday.sink().s.todayCard(ctx)
	if limits := sToday.wb().inboxLimits; len(limits) != 1 || limits[0] != 0 {
		t.Fatalf("todayCard must call WorkbenchInbox once with projectLimit=0, got %v", limits)
	}
}
