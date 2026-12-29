package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownFixtureStory() story {
	return story{
		ID:              42,
		Name:            "Review reading queue",
		Description:     "First line\nSecond line 上下文\nThird line",
		StoryType:       "feature",
		Deadline:        "2026-12-31",
		WorkflowID:      1,
		WorkflowStateID: 10,
		Comments:        []comment{{ID: 1, Text: "Keep context.", AuthorID: "member-2"}, {ID: 2, Text: "Deleted comment", Deleted: true}},
	}
}

func markdownSection(v *wire.View) *wire.Section {
	for i := range v.Sections {
		title := v.Sections[i].Title
		if title == textsFor("en").markdownTitle || title == textsFor("zh-Hans").markdownTitle || title == textsFor("ja").markdownTitle {
			return &v.Sections[i]
		}
	}
	return nil
}

func markdownServer(t *testing.T, item story) *listPageServer {
	t.Helper()
	return newListPageServer(t, map[string][]story{"": {item}}, nil, sampleWorkflows())
}

func TestMarkdownBriefToggleAndExportAcrossUIVersionsAndLocales(t *testing.T) {
	f := markdownServer(t, markdownFixtureStory())
	a := f.app(pageTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			detail, err := a.page(t.Context(), r, pageState{Mode: "detail", StoryID: 42, DraftID: "d1"})
			if err != nil {
				t.Fatalf("%s v%d detail: %v", locale, version, err)
			}
			if err := wire.CheckView(detail); err != nil {
				t.Fatalf("%s v%d detail CheckView: %v", locale, version, err)
			}
			toggle := findComponent(detail.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
			if toggle == nil || toggle.Title != tx.showMarkdown {
				t.Fatalf("%s v%d toggle = %+v", locale, version, toggle)
			}
			if markdownSection(detail) != nil {
				t.Fatalf("%s v%d markdown visible before toggle", locale, version)
			}
			shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "markdown", State: detail.State}})
			if err != nil || shown.View == nil {
				t.Fatalf("%s v%d toggle on: %v %+v", locale, version, err, shown)
			}
			if err := wire.CheckView(shown.View); err != nil {
				t.Fatalf("%s v%d toggle on CheckView: %v", locale, version, err)
			}
			if st := decodePageState(t, shown.View.State); !st.ShowMarkdown || st.Mode != "detail" || st.StoryID != 42 {
				t.Fatalf("%s v%d state after toggle on = %+v", locale, version, st)
			}
			toggleOff := findComponent(shown.View.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
			if toggleOff == nil || toggleOff.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide toggle = %+v", locale, version, toggleOff)
			}
			sec := markdownSection(shown.View)
			if sec == nil || sec.Title != tx.markdownTitle || len(sec.Items) != 1 {
				t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
			}
			code := sec.Items[0]
			if version >= 4 {
				if code.Type != wire.ComponentCode || code.Language != "markdown" {
					t.Fatalf("%s v%d markdown component = %+v", locale, version, code)
				}
			} else if code.Type != wire.ComponentText || code.Style != wire.TextStyleCode {
				t.Fatalf("%s v%d markdown fallback component = %+v", locale, version, code)
			}
			text := code.Text
			if !strings.HasPrefix(text, fmt.Sprintf(tx.markdownHeader, "42", "Review reading queue")+"\n") {
				t.Fatalf("%s v%d header missing:\n%s", locale, version, text)
			}
			for _, want := range []string{
				fmt.Sprintf(tx.markdownType, "feature") + "\n",
				fmt.Sprintf(tx.markdownStatus, "Backlog") + "\n",
				fmt.Sprintf(tx.markdownDeadline, "2026-12-31") + "\n",
				"\n" + tx.markdownDescription + "\n",
				"\n" + tx.markdownComments + "\n",
				"First line\nSecond line 上下文\nThird line",
				"- member-2: Keep context.",
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s v%d missing %q in:\n%s", locale, version, want, text)
				}
			}
			if strings.Contains(text, "Deleted comment") {
				t.Fatalf("%s v%d included deleted comment", locale, version)
			}
			if locale != "en" {
				for _, englishOnly := range []string{"# Story ", "Type: ", "Status: ", "Deadline: ", "## Description", "## Comments"} {
					if strings.Contains(text, englishOnly) {
						t.Fatalf("%s v%d kept hardcoded English label %q:\n%s", locale, version, englishOnly, text)
					}
				}
			}
			if utf8.RuneCountInString(text) > maxMarkdownRunes || len(text) > maxMarkdownBytes {
				t.Fatalf("%s v%d export bounds exceeded", locale, version)
			}
			hidden, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "markdown", State: shown.View.State}})
			if err != nil || hidden.View == nil {
				t.Fatalf("%s v%d toggle off: %v %+v", locale, version, err, hidden)
			}
			if st := decodePageState(t, hidden.View.State); st.ShowMarkdown {
				t.Fatalf("%s v%d state still shows markdown", locale, version)
			}
			if markdownSection(hidden.View) != nil {
				t.Fatalf("%s v%d markdown still visible after hide", locale, version)
			}
		}
	}
}

func TestMarkdownBriefHiddenWhenNoContent(t *testing.T) {
	item := story{ID: 7, StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10}
	f := markdownServer(t, item)
	a := f.app(pageTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	detail, err := a.page(t.Context(), r, pageState{Mode: "detail", StoryID: 7, DraftID: "d1"})
	if err != nil || wire.CheckView(detail) != nil {
		t.Fatalf("detail: %v", err)
	}
	if findComponent(detail.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil {
		t.Fatal("markdown toggle shown for an empty story")
	}
	shown, err := a.page(t.Context(), r, pageState{Mode: "detail", StoryID: 7, DraftID: "d1", ShowMarkdown: true})
	if err != nil || wire.CheckView(shown) != nil {
		t.Fatalf("shown: %v", err)
	}
	if markdownSection(shown) != nil {
		t.Fatal("markdown section rendered for an empty story")
	}
	if st := decodePageState(t, shown.State); st.ShowMarkdown {
		t.Fatalf("empty story state kept ShowMarkdown: %+v", st)
	}
}

func TestBriefLineWriterSeparatorAndWholeLineLimits(t *testing.T) {
	var w briefLineWriter
	w.add("first")
	w.add("second")
	if w.b.String() != "first\nsecond" || w.shown != 2 || w.total != 2 {
		t.Fatalf("writer = %q shown=%d total=%d", w.b.String(), w.shown, w.total)
	}
	var empty briefLineWriter
	empty.add("")
	if empty.b.String() != "" || empty.shown != 1 {
		t.Fatalf("empty first line = %q shown=%d", empty.b.String(), empty.shown)
	}
	empty.add("x")
	if empty.b.String() != "\nx" || empty.shown != 2 {
		t.Fatalf("separator after empty first line = %q shown=%d", empty.b.String(), empty.shown)
	}
	var runes briefLineWriter
	runes.add(strings.Repeat("a", maxMarkdownRunes-1))
	runes.add("b")
	if runes.shown != 1 || runes.total != 2 || !runes.full || utf8.RuneCountInString(runes.b.String()) > maxMarkdownRunes || len(runes.b.String()) > maxMarkdownBytes {
		t.Fatalf("rune boundary writer shown=%d total=%d full=%v len=%d", runes.shown, runes.total, runes.full, len(runes.b.String()))
	}
	var bytes briefLineWriter
	bytes.add(strings.Repeat("字", 666))
	bytes.add("字")
	if bytes.shown != 1 || bytes.total != 2 || !bytes.full || len(bytes.b.String()) > maxMarkdownBytes || utf8.RuneCountInString(bytes.b.String()) > maxMarkdownRunes {
		t.Fatalf("byte boundary writer shown=%d total=%d full=%v bytes=%d", bytes.shown, bytes.total, bytes.full, len(bytes.b.String()))
	}
	var exact briefLineWriter
	exact.add(strings.Repeat("a", maxMarkdownBytes))
	if exact.b.Len() != maxMarkdownBytes || exact.shown != 1 {
		t.Fatalf("exact byte limit writer bytes=%d shown=%d", exact.b.Len(), exact.shown)
	}
	exact.addLines("x\ny")
	if exact.shown != 1 || exact.total != 3 || !exact.full {
		t.Fatalf("lines after full = shown %d total %d", exact.shown, exact.total)
	}
}

func TestMarkdownBriefTruncatesAtWholeLineBoundariesForRunesAndBytes(t *testing.T) {
	var many strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&many, "line %03d\n", i)
	}
	item := markdownFixtureStory()
	item.Description = many.String()
	md := buildMarkdownBrief(item, sampleWorkflows(), textsFor("en"), "")
	if !md.Truncated || md.Shown >= md.Total || md.Shown <= 0 {
		t.Fatalf("brief truncation = %+v", md)
	}
	if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatalf("brief bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
	}
	if got := strings.Count(md.Text, "\n") + 1; got != md.Shown {
		t.Fatalf("shown lines = %d, newline count + 1 = %d", md.Shown, got)
	}
	for _, line := range strings.Split(md.Text, "\n") {
		if utf8.RuneCountInString(line) > maxMarkdownRunes || len(line) > maxMarkdownBytes {
			t.Fatalf("line over limit: %q", line)
		}
	}
	// A single oversized line is skipped whole, with real shown/total counts.
	big := markdownFixtureStory()
	big.Description = "short line\n" + strings.Repeat("x", maxMarkdownRunes+10) + "\nafter"
	mdBig := buildMarkdownBrief(big, sampleWorkflows(), textsFor("en"), "")
	if !mdBig.Truncated || mdBig.Shown >= mdBig.Total || strings.Contains(mdBig.Text, strings.Repeat("x", 50)) {
		t.Fatalf("oversized line brief = %+v", mdBig)
	}
	if !strings.Contains(mdBig.Text, "short line") {
		t.Fatalf("short line before oversized line missing:\n%s", mdBig.Text)
	}
	// A long title is clipped in the header and marks the brief truncated.
	longTitle := markdownFixtureStory()
	longTitle.Name = strings.Repeat("N", 2100)
	mdTitle := buildMarkdownBrief(longTitle, sampleWorkflows(), textsFor("en"), "")
	if !mdTitle.Truncated || utf8.RuneCountInString(mdTitle.Text) > maxMarkdownRunes || len(mdTitle.Text) > maxMarkdownBytes {
		t.Fatalf("long title brief = truncated:%v runes:%d bytes:%d", mdTitle.Truncated, utf8.RuneCountInString(mdTitle.Text), len(mdTitle.Text))
	}
	if !strings.Contains(mdTitle.Text, "…") {
		t.Fatal("long title was not clipped")
	}
}

func TestMarkdownBriefRedactsSplitSecretsAndPreservesNewlines(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	item := markdownFixtureStory()
	item.Name = "Title " + splitZero
	item.Description = "First " + splitBidi + "\nSecond " + token + "\nThird line"
	item.Comments = []comment{{ID: 1, Text: "Comment " + splitZero, AuthorID: "member-" + splitBidi}}
	md := buildMarkdownBrief(item, sampleWorkflows(), textsFor("en"), token)
	if md.Text == "" || !md.HasContent {
		t.Fatal("brief empty")
	}
	for _, leaked := range []string{token, splitZero, splitBidi, "proxyuser", "proxypass", "\u200b", "\u202e"} {
		if strings.Contains(md.Text, leaked) {
			t.Fatalf("brief leaked %q:\n%s", leaked, md.Text)
		}
	}
	if !strings.Contains(md.Text, "Title [REDACTED]") || !strings.Contains(md.Text, "First [REDACTED]\nSecond [REDACTED]\nThird line") {
		t.Fatalf("brief redaction or line breaks wrong:\n%s", md.Text)
	}
	if !strings.Contains(md.Text, "- member-[REDACTED]: Comment [REDACTED]") {
		t.Fatalf("brief comment redaction wrong:\n%s", md.Text)
	}
}

func TestMarkdownBriefLocalizedTruncationNotice(t *testing.T) {
	var many strings.Builder
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&many, "行 %03d context\n", i)
	}
	item := markdownFixtureStory()
	item.Description = many.String()
	f := markdownServer(t, item)
	a := f.app(pageTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", StoryID: 42, DraftID: "d1", ShowMarkdown: true})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		sec := markdownSection(v)
		if sec == nil || len(sec.Items) != 2 {
			t.Fatalf("%s markdown section = %+v", locale, sec)
		}
		md := buildMarkdownBrief(item, sampleWorkflows(), tx, testToken)
		if md.Shown >= md.Total || md.Shown == 0 {
			t.Fatalf("%s truncation counts = %d/%d", locale, md.Shown, md.Total)
		}
		wantNotice := fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
		if sec.Items[1].Text != wantNotice {
			t.Fatalf("%s notice = %q, want %q", locale, sec.Items[1].Text, wantNotice)
		}
		if !strings.Contains(sec.Items[1].Text, fmt.Sprint(md.Shown)) || !strings.Contains(sec.Items[1].Text, fmt.Sprint(md.Total)) {
			t.Fatalf("%s notice lacks real N/M: %q", locale, sec.Items[1].Text)
		}
	}
}

func TestMarkdownBriefLocalizedLabelsAndNone(t *testing.T) {
	item := story{ID: 9, Name: "Bare story", Completed: true}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildMarkdownBrief(item, nil, tx, "")
		for _, want := range []string{
			fmt.Sprintf(tx.markdownHeader, "9", "Bare story"),
			fmt.Sprintf(tx.markdownType, tx.markdownNone),
			fmt.Sprintf(tx.markdownStatus, tx.markdownCompleted),
			fmt.Sprintf(tx.markdownDeadline, tx.markdownNone),
		} {
			if !strings.Contains(md.Text, want) {
				t.Fatalf("%s brief missing %q:\n%s", locale, want, md.Text)
			}
		}
		if strings.Contains(md.Text, tx.markdownDescription) || strings.Contains(md.Text, tx.markdownComments) {
			t.Fatalf("%s brief included empty sections:\n%s", locale, md.Text)
		}
	}
	open := story{ID: 10, Name: "Open story", StoryType: "bug", Deadline: "2026-12-29T10:00:00Z"}
	md := buildMarkdownBrief(open, sampleWorkflows(), textsFor("en"), "")
	for _, want := range []string{
		fmt.Sprintf(textsFor("en").markdownType, "bug"),
		fmt.Sprintf(textsFor("en").markdownStatus, textsFor("en").markdownOpen),
		fmt.Sprintf(textsFor("en").markdownDeadline, "2026-12-29T10:00:00Z"),
	} {
		if !strings.Contains(md.Text, want) {
			t.Fatalf("open brief missing %q:\n%s", want, md.Text)
		}
	}
	untitled := story{ID: 11, Description: "Only description"}
	mdUntitled := buildMarkdownBrief(untitled, nil, textsFor("en"), "")
	if !strings.HasPrefix(mdUntitled.Text, fmt.Sprintf(textsFor("en").markdownHeaderUntitled, "11")+"\n") {
		t.Fatalf("untitled header wrong:\n%s", mdUntitled.Text)
	}
}

func TestDetailComponentCountFitsItemsMost(t *testing.T) {
	item := story{ID: 42, Name: "Busy story", Description: strings.Repeat("- [ ] step\n", 500), StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10}
	for n := 1; n <= 400; n++ {
		item.Comments = append(item.Comments, comment{ID: int64(n), Text: fmt.Sprintf("comment %d", n), AuthorID: "member-2"})
	}
	f := markdownServer(t, item)
	a := f.app(pageTestNow())
	for _, version := range []int{1, 3, 6} {
		for _, show := range []bool{false, true} {
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{Mode: "detail", StoryID: 42, DraftID: "d1", ShowMarkdown: show})
			if err != nil {
				t.Fatalf("v%d show=%v: %v", version, show, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("v%d show=%v CheckView: %v", version, show, err)
			}
			if n := viewComponentCount(v); n > wire.ItemsMost {
				t.Fatalf("v%d show=%v components = %d > %d", version, show, n, wire.ItemsMost)
			}
		}
	}
}

func TestPageAndMarkdownRenderConcurrentDeterministic(t *testing.T) {
	item := markdownFixtureStory()
	item.Description = strings.Repeat("line context\n", 80)
	f := markdownServer(t, item)
	a := f.app(pageTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	base, err := a.page(t.Context(), r, pageState{Mode: "detail", StoryID: 42, DraftID: "d1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	baseText := allViewText(base)
	mdBase := buildMarkdownBrief(item, sampleWorkflows(), textsFor("en"), testToken)
	var wg sync.WaitGroup
	for w := range 12 {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for range 3 {
				v, err := a.page(t.Context(), r, pageState{Mode: "detail", StoryID: 42, DraftID: "d1", ShowMarkdown: true})
				if err != nil {
					t.Errorf("worker %d: %v", w, err)
					return
				}
				if allViewText(v) != baseText {
					t.Errorf("worker %d view differs", w)
					return
				}
				if md := buildMarkdownBrief(item, sampleWorkflows(), textsFor("en"), testToken); md != mdBase {
					t.Errorf("worker %d brief differs", w)
					return
				}
			}
		}(w)
	}
	wg.Wait()
}
