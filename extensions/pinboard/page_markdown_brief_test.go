package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownBookmark(href, title, notes string) bookmark {
	return bookmark{
		Href:        href,
		Description: title,
		Extended:    notes,
		Tags:        "reading later",
		Time:        "2026-11-10T10:00:00Z",
		Shared:      "no",
		ToRead:      "yes",
	}
}

func TestDetailMarkdownBriefToggleAndExportAcrossUIVersionsAndLocales(t *testing.T) {
	item := markdownBookmark("https://articles.example.com/context", "Review reading context", "Keep the original context\nSecond line")
	srv := newPageFakePinboard(t, bookmarkList{item})
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			detail, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, State: ext.EncodeState(pageState{Mode: "detail", Href: item.Href}),
			}})
			if err != nil {
				t.Fatalf("%s v%d detail: %v", locale, version, err)
			}
			if err := wire.CheckView(detail); err != nil {
				t.Fatalf("%s v%d detail CheckView: %v", locale, version, err)
			}
			btn := findComp(detail.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if btn == nil || btn.Title != tx.showMarkdown {
				t.Fatalf("%s v%d markdown button = %+v", locale, version, btn)
			}
			if sectionByTitle(detail, tx.markdownTitle) != nil {
				t.Fatalf("%s v%d markdown shown before toggle", locale, version)
			}
			shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, State: detail.State, Action: "markdown",
			}})
			if err != nil || shown.View == nil {
				t.Fatalf("%s v%d toggle: %v %+v", locale, version, err, shown)
			}
			if err := wire.CheckView(shown.View); err != nil {
				t.Fatalf("%s v%d shown CheckView: %v", locale, version, err)
			}
			if st := decodeStateForTest(t, shown.View.State); !st.ShowMarkdown {
				t.Fatalf("%s v%d state ShowMarkdown = false", locale, version)
			}
			sec := sectionByTitle(shown.View, tx.markdownTitle)
			if sec == nil || len(sec.Items) == 0 {
				t.Fatalf("%s v%d markdown section missing: %+v", locale, version, sec)
			}
			md := sec.Items[0]
			if version >= minCodeUIVersion {
				if md.Type != wire.ComponentCode || md.Language != "markdown" {
					t.Fatalf("%s v%d markdown component = %+v", locale, version, md)
				}
			} else if md.Type != wire.ComponentText || md.Style != wire.TextStyleCode {
				t.Fatalf("%s v%d legacy markdown component = %+v", locale, version, md)
			}
			for _, want := range []string{
				"# Review reading context", "https://articles.example.com/context",
				fmt.Sprintf(tx.markdownReadLater, "yes"),
				fmt.Sprintf(tx.markdownPrivate, "yes"),
				fmt.Sprintf(tx.markdownTags, "reading later"),
				fmt.Sprintf(tx.markdownSaved, "2026-11-10T10:00:00Z"),
				tx.markdownNotes, "Keep the original context", "Second line",
			} {
				if !strings.Contains(md.Text, want) {
					t.Fatalf("%s v%d brief missing %q:\n%s", locale, version, want, md.Text)
				}
			}
			hideBtn := findComp(shown.View.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if hideBtn == nil || hideBtn.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide button = %+v", locale, version, hideBtn)
			}
			hidden, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, State: shown.View.State, Action: "markdown",
			}})
			if err != nil || hidden.View == nil {
				t.Fatalf("%s v%d hide: %v", locale, version, err)
			}
			if sectionByTitle(hidden.View, tx.markdownTitle) != nil {
				t.Fatalf("%s v%d markdown still shown after hide", locale, version)
			}
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: ext.EncodeState(pageState{}),
	}}); err == nil {
		t.Fatal("markdown toggle accepted in list mode")
	}
}

func TestMarkdownBriefHiddenWhenNoContent(t *testing.T) {
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	empty := bookmark{}
	v := detailView(r, pageState{Mode: "detail", Href: "https://articles.example.com/empty", ShowMarkdown: true}, empty)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if findComp(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	}) != nil {
		t.Fatal("markdown button shown with no content")
	}
	if st := decodeStateForTest(t, v.State); st.ShowMarkdown {
		t.Fatalf("ShowMarkdown not reset: %+v", st)
	}
	onlyInvisible := bookmark{Description: "\u200b\u202e \n\t"}
	v = detailView(r, pageState{Mode: "detail", Href: "https://articles.example.com/invisible", ShowMarkdown: true}, onlyInvisible)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if findComp(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	}) != nil {
		t.Fatal("markdown button shown for invisible-only content")
	}
}

func TestBriefLineWriterSeparatorAndWholeLineLimits(t *testing.T) {
	var w briefLineWriter
	w.add("first")
	w.add("second")
	if w.b.String() != "first\nsecond" || w.shown != 2 || w.total != 2 {
		t.Fatalf("writer = %q shown=%d total=%d", w.b.String(), w.shown, w.total)
	}
	if strings.HasPrefix(w.b.String(), "\n") || strings.HasSuffix(w.b.String(), "\n") {
		t.Fatalf("separator placed at edge: %q", w.b.String())
	}
	w.addLines("a\nb\nc")
	if w.shown != 5 || w.total != 5 || strings.Count(w.b.String(), "\n") != 4 {
		t.Fatalf("addLines = %q shown=%d total=%d", w.b.String(), w.shown, w.total)
	}
	var over briefLineWriter
	over.add(strings.Repeat("x", maxMarkdownRunes))
	over.add("next")
	if over.shown != 1 || over.total != 2 || !over.full {
		t.Fatalf("over-limit writer shown=%d total=%d full=%v", over.shown, over.total, over.full)
	}
	over.addLines("l1\nl2\nl3")
	if over.total != 5 {
		t.Fatalf("skipped line count = %d, want 5", over.total)
	}
	var bytesLimit briefLineWriter
	bytesLimit.add(strings.Repeat("字", 600))
	bytesLimit.add(strings.Repeat("a", 300))
	if bytesLimit.shown != 1 || bytesLimit.b.Len() != 1800 || !bytesLimit.full || bytesLimit.total != 2 {
		t.Fatalf("byte limit writer bytes=%d shown=%d total=%d full=%v", bytesLimit.b.Len(), bytesLimit.shown, bytesLimit.total, bytesLimit.full)
	}
}

func TestMarkdownBriefTruncatesAtWholeLineBoundariesForRunesAndBytes(t *testing.T) {
	tx := textsFor("en")
	t.Run("rune limit", func(t *testing.T) {
		lines := make([]string, 30)
		for i := range lines {
			lines[i] = fmt.Sprintf("%02d", i) + strings.Repeat("a", 98)
		}
		item := markdownBookmark("https://articles.example.com/runes", "Runes", strings.Join(lines, "\n"))
		md := buildMarkdownBrief(item, tx, "")
		if !md.Truncated || md.Shown >= md.Total {
			t.Fatalf("rune limit not truncated: shown=%d total=%d", md.Shown, md.Total)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("rune brief bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		for _, line := range strings.Split(md.Text, "\n") {
			if strings.HasPrefix(line, "00") || strings.Contains(line, "aaaaaaaaaa") {
				if len(line) != 100 {
					t.Fatalf("partial line emitted: %q", line)
				}
			}
		}
	})
	t.Run("byte limit", func(t *testing.T) {
		lines := make([]string, 12)
		for i := range lines {
			lines[i] = strings.Repeat("字", 100)
		}
		item := markdownBookmark("https://articles.example.com/bytes", "Bytes", strings.Join(lines, "\n"))
		md := buildMarkdownBrief(item, tx, "")
		if !md.Truncated {
			t.Fatal("byte limit not truncated")
		}
		if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
			t.Fatalf("byte brief bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		for _, line := range strings.Split(md.Text, "\n") {
			if strings.Contains(line, "字") && utf8.RuneCountInString(line) != 100 {
				t.Fatalf("partial CJK line emitted: %d runes", utf8.RuneCountInString(line))
			}
		}
	})
	t.Run("single huge line skipped whole", func(t *testing.T) {
		item := markdownBookmark("https://articles.example.com/huge", "Huge", strings.Repeat("x", 3000)+"\nshort line")
		md := buildMarkdownBrief(item, tx, "")
		if !md.Truncated || md.Shown == 0 {
			t.Fatalf("huge line brief: shown=%d total=%d truncated=%v", md.Shown, md.Total, md.Truncated)
		}
		if strings.Contains(md.Text, "xxxx") || strings.Contains(md.Text, "short line") {
			t.Fatalf("huge line or following line partially emitted:\n%s", md.Text)
		}
	})
}

func TestMarkdownBriefRedactsSplitSecretsAndPreservesNewlines(t *testing.T) {
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	item := markdownBookmark("https://articles.example.com/secret", "Title "+splitZero, "Line one "+splitBidi+"\nLine two https://user:secretpass@articles.example.com/x")
	md := buildMarkdownBrief(item, textsFor("en"), token)
	for _, leaked := range []string{token, splitZero, splitBidi, "secretpass", "user:secretpass", "\u200b", "\u202e"} {
		if strings.Contains(md.Text, leaked) {
			t.Fatalf("brief leaked %q:\n%s", leaked, md.Text)
		}
	}
	if !strings.Contains(md.Text, "[REDACTED]") {
		t.Fatalf("brief missing redaction marker:\n%s", md.Text)
	}
	if !strings.Contains(md.Text, "Line one [REDACTED]\nLine two https://[REDACTED]@articles.example.com/x") {
		t.Fatalf("brief lost line structure:\n%s", md.Text)
	}
}

func TestMarkdownBriefLocalizedTruncationNoticeAndLabels(t *testing.T) {
	lines := make([]string, 40)
	for i := range lines {
		lines[i] = strings.Repeat("字", 100)
	}
	item := markdownBookmark("https://articles.example.com/long", "Long", strings.Join(lines, "\n"))
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", Href: item.Href, ShowMarkdown: true}, item)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		sec := sectionByTitle(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 2 {
			t.Fatalf("%s markdown items = %+v", locale, sec)
		}
		md := buildMarkdownBrief(item, tx, "")
		want := fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
		if sec.Items[1].Text != want {
			t.Fatalf("%s truncation notice = %q, want %q", locale, sec.Items[1].Text, want)
		}
		if sec.Items[1].Style != wire.TextStyleSecondary {
			t.Fatalf("%s notice style = %q", locale, sec.Items[1].Style)
		}
	}
	sparse := markdownBookmark("https://articles.example.com/sparse", "Sparse", "")
	sparse.Tags = ""
	sparse.Time = ""
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildMarkdownBrief(sparse, tx, "")
		for _, label := range []string{
			fmt.Sprintf(tx.markdownTags, tx.markdownNone),
			fmt.Sprintf(tx.markdownSaved, tx.markdownNone),
		} {
			if !strings.Contains(md.Text, label) {
				t.Fatalf("%s sparse brief missing %q:\n%s", locale, label, md.Text)
			}
		}
		if strings.Contains(md.Text, tx.markdownNotes) {
			t.Fatalf("%s sparse brief has empty notes section:\n%s", locale, md.Text)
		}
	}
}

func TestMarkdownBriefTitleTruncationNoticeSeparate(t *testing.T) {
	tx := textsFor("en")
	t.Run("only title clipped", func(t *testing.T) {
		item := markdownBookmark("https://articles.example.com/context", strings.Repeat("T", 2000), "short line")
		md := buildMarkdownBrief(item, tx, "")
		if !md.TitleClipped || md.Truncated || md.Shown != md.Total {
			t.Fatalf("title-only brief: titleClipped=%v truncated=%v shown=%d total=%d", md.TitleClipped, md.Truncated, md.Shown, md.Total)
		}
		if !strings.Contains(md.Text, "short line") || !strings.Contains(md.Text, "…") {
			t.Fatalf("title-only brief text wrong:\n%s", md.Text)
		}
		v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Href: item.Href, ShowMarkdown: true}, item)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("title-only detail CheckView: %v", err)
		}
		sec := sectionByTitle(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 2 {
			t.Fatalf("title-only markdown items = %+v", sec)
		}
		if sec.Items[1].Text != tx.markdownTitleTruncated {
			t.Fatalf("title-only notice = %q, want %q", sec.Items[1].Text, tx.markdownTitleTruncated)
		}
		if strings.Contains(viewText(v), "Showing ") {
			t.Fatalf("title-only brief reported line truncation:\n%s", viewText(v))
		}
	})
	t.Run("title and lines both clipped", func(t *testing.T) {
		lines := make([]string, 40)
		for i := range lines {
			lines[i] = strings.Repeat("字", 100)
		}
		item := markdownBookmark("https://articles.example.com/context", strings.Repeat("T", 2000), strings.Join(lines, "\n"))
		md := buildMarkdownBrief(item, tx, "")
		if !md.TitleClipped || !md.Truncated || md.Shown >= md.Total {
			t.Fatalf("both-clipped brief: titleClipped=%v truncated=%v shown=%d total=%d", md.TitleClipped, md.Truncated, md.Shown, md.Total)
		}
		v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Href: item.Href, ShowMarkdown: true}, item)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("both-clipped detail CheckView: %v", err)
		}
		sec := sectionByTitle(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 3 {
			t.Fatalf("both-clipped markdown items = %+v", sec)
		}
		wantLine := fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
		if sec.Items[1].Text != wantLine {
			t.Fatalf("line notice = %q, want %q", sec.Items[1].Text, wantLine)
		}
		if sec.Items[2].Text != tx.markdownTitleTruncated {
			t.Fatalf("title notice = %q, want %q", sec.Items[2].Text, tx.markdownTitleTruncated)
		}
		if strings.Contains(sec.Items[1].Text, fmt.Sprintf("%d of %d", md.Total, md.Total)) {
			t.Fatalf("line notice claims all lines while truncated: %q", sec.Items[1].Text)
		}
		if strings.Contains(sec.Items[2].Text, "all lines") || strings.Contains(sec.Items[2].Text, "Showing") {
			t.Fatalf("title notice claims line coverage: %q", sec.Items[2].Text)
		}
	})
	t.Run("localized title notice", func(t *testing.T) {
		item := markdownBookmark("https://articles.example.com/context", strings.Repeat("T", 2000), "short line")
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			tx := textsFor(locale)
			md := buildMarkdownBrief(item, tx, "")
			if !md.TitleClipped {
				t.Fatalf("%s title not clipped", locale)
			}
			v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", Href: item.Href, ShowMarkdown: true}, item)
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s CheckView: %v", locale, err)
			}
			sec := sectionByTitle(v, tx.markdownTitle)
			if sec == nil {
				t.Fatalf("%s missing markdown section", locale)
			}
			wantItems := 2
			if md.Truncated {
				wantItems = 3
			}
			if len(sec.Items) != wantItems {
				t.Fatalf("%s markdown items = %d, want %d (truncated=%v)", locale, len(sec.Items), wantItems, md.Truncated)
			}
			if sec.Items[len(sec.Items)-1].Text != tx.markdownTitleTruncated {
				t.Fatalf("%s title notice = %q, want %q", locale, sec.Items[len(sec.Items)-1].Text, tx.markdownTitleTruncated)
			}
			if !md.Truncated && strings.Contains(viewText(v), "Showing ") {
				t.Fatalf("%s title-only brief reported line truncation", locale)
			}
		}
	})
}

func TestMarkdownBriefSafeURL(t *testing.T) {
	cases := []struct {
		url     string
		wantURL bool
	}{
		{"https://articles.example.com/a?b=1", true},
		{"HTTPS://articles.example.com/a?b=1", true},
		{"http://articles.example.com/a", false},
		{"https://user:pass@articles.example.com/a", false},
		{"https://articles.example.com/a b", false},
		{"https://articles.example.com/\u202ea", false},
		{"https://articles.example.com/\u200ba", false},
		{"https://articles.example.com/\u200da", false},
		{"https://articles.example.com/\ufeffa", false},
		{"https://articles.example.com:99999/a", false},
		{"https://./a", false},
		{"javascript:alert(1)", false},
		{"", false},
	}
	for _, tc := range cases {
		item := markdownBookmark(tc.url, "Title", "note")
		md := buildMarkdownBrief(item, textsFor("en"), "")
		got := tc.url != "" && strings.Contains(md.Text, "https://articles.example.com/a")
		if tc.url == "https://user:pass@articles.example.com/a" {
			got = strings.Contains(md.Text, "https://articles.example.com/a")
		}
		if got != tc.wantURL {
			t.Fatalf("url %q present=%v want %v:\n%s", tc.url, got, tc.wantURL, md.Text)
		}
		if tc.url == "HTTPS://articles.example.com/a?b=1" && strings.Contains(md.Text, "HTTPS://") {
			t.Fatalf("uppercase scheme kept:\n%s", md.Text)
		}
	}
}

func TestDetailComponentCountFitsItemsMost(t *testing.T) {
	item := markdownBookmark("https://articles.example.com/big", "Big", strings.Repeat("line\n", 500))
	for _, version := range []int{1, 3, 4, 6} {
		v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{Mode: "detail", Href: item.Href, ShowMarkdown: true}, item)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d CheckView: %v", version, err)
		}
		n := 0
		for _, sec := range v.Sections {
			n += len(sec.Items)
		}
		if n > wire.ItemsMost {
			t.Fatalf("v%d has %d components", version, n)
		}
		if sectionByTitle(v, textsFor("en").markdownTitle) == nil {
			t.Fatalf("v%d markdown section missing", version)
		}
	}
}

func TestPageAndMarkdownRenderConcurrentDeterministic(t *testing.T) {
	item := markdownBookmark("https://articles.example.com/context", "Concurrent", "Line one\nLine two")
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	st := pageState{Mode: "detail", Href: item.Href, ShowMarkdown: true, Focus: "unread"}
	want, _ := json.Marshal(detailView(r, st, item))
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				got, _ := json.Marshal(detailView(r, st, item))
				if string(got) != string(want) {
					t.Errorf("detail view not deterministic")
				}
			}
		}()
	}
	wg.Wait()
}
