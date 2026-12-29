package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownPR(title, description string, comments ...string) (pullRequest, []activity) {
	pr := focusPR(42, title)
	pr.Description = description
	pr.Reviewers = append(pr.Reviewers, struct {
		User     user   `json:"user"`
		Approved bool   `json:"approved"`
		Status   string `json:"status"`
	}{User: user{Name: "reviewer", DisplayName: "Reviewer"}, Approved: true, Status: "APPROVED"})
	pr.Reviewers = append(pr.Reviewers, struct {
		User     user   `json:"user"`
		Approved bool   `json:"approved"`
		Status   string `json:"status"`
	}{User: user{Name: "rev2", DisplayName: "Reviewer Two"}, Approved: false, Status: "NEEDS_WORK"})
	var activities []activity
	for i, text := range comments {
		var act activity
		act.ID = int64(i + 1)
		act.Action = "COMMENTED"
		act.Comment.Text = text
		act.Comment.Author = user{Name: "commenter", DisplayName: "Commenter"}
		activities = append(activities, act)
	}
	return pr, activities
}

func markdownSection(v *wire.View, title string) *wire.Section {
	return sectionByTitle(v, title)
}

func briefCodeText(sec *wire.Section) string {
	if sec == nil || len(sec.Items) == 0 {
		return ""
	}
	return sec.Items[0].Text
}

func TestMarkdownBriefToggleAndExportAcrossUIVersionsAndLocales(t *testing.T) {
	pr, activities := markdownPR("Review brief", "Line one\nLine two", "Looks good\nKeep it", "", "   ")
	f := newBitbucketPageFake(t, nil, map[int64]pullRequest{42: pr}, map[int64][]activity{42: activities})
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			if markdownSection(v, tx.markdownTitle) != nil {
				t.Fatalf("%s v%d markdown shown before toggle", locale, version)
			}
			btn := findComponent(v.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if btn == nil || btn.Title != tx.showMarkdown {
				t.Fatalf("%s v%d toggle button = %+v", locale, version, btn)
			}
			res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, State: v.State, Action: "markdown"}})
			if err != nil || res.View == nil {
				t.Fatalf("%s v%d toggle: %v %+v", locale, version, err, res)
			}
			if err := wire.CheckView(res.View); err != nil {
				t.Fatalf("%s v%d toggled CheckView: %v", locale, version, err)
			}
			sec := markdownSection(res.View, tx.markdownTitle)
			if sec == nil || len(sec.Items) == 0 {
				t.Fatalf("%s v%d missing markdown section: %+v", locale, version, res.View.Sections)
			}
			code := sec.Items[0]
			if version >= minCodeUIVersion {
				if code.Type != wire.ComponentCode || code.Language != "markdown" {
					t.Fatalf("%s v%d component = %+v", locale, version, code)
				}
			} else if code.Type != wire.ComponentText || code.Style != wire.TextStyleCode {
				t.Fatalf("%s v%d fallback component = %+v", locale, version, code)
			}
			text := code.Text
			if !strings.HasPrefix(text, "#42: Review brief") {
				t.Fatalf("%s v%d brief header = %q", locale, version, clipText(text, 120))
			}
			for _, want := range []string{
				"OPEN",
				"feature/x → main",
				"Example Author (@author)",
				"Reviewer (@reviewer)",
				"Reviewer Two (@rev2)",
				"APPROVED",
				"NEEDS_WORK",
				"Line one\nLine two",
				"Looks good\nKeep it",
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s v%d brief missing %q: %q", locale, version, want, clipText(text, 500))
				}
			}
			if got := strings.Count(text, tx.markdownCommentBy[:strings.Index(tx.markdownCommentBy, "%")]); got != 1 {
				t.Fatalf("%s v%d comment headings = %d, want 1: %q", locale, version, got, text)
			}
			if st := decodePageState(t, res.View.State); !st.ShowMarkdown || st.Mode != "detail" || st.PRID != 42 {
				t.Fatalf("%s v%d toggled state = %+v", locale, version, st)
			}
			hide := findComponent(res.View.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if hide == nil || hide.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide button = %+v", locale, version, hide)
			}
			back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, State: res.View.State, Action: "md"}})
			if err != nil || back.View == nil {
				t.Fatalf("%s v%d md toggle off: %v", locale, version, err)
			}
			if markdownSection(back.View, tx.markdownTitle) != nil {
				t.Fatalf("%s v%d markdown still shown after toggling off", locale, version)
			}
			if st := decodePageState(t, back.View.State); st.ShowMarkdown {
				t.Fatalf("%s v%d state kept ShowMarkdown: %+v", locale, version, st)
			}
		}
	}
}

func TestMarkdownBriefHiddenWhenNoContent(t *testing.T) {
	empty, _ := markdownPR("", "", "", "   ", "\n\n")
	f := newBitbucketPageFake(t, nil, map[int64]pullRequest{42: empty}, map[int64][]activity{42: nil})
	v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if markdownSection(v, textsFor("en").markdownTitle) != nil {
		t.Fatal("markdown shown with no content")
	}
	if findComponent(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	}) != nil {
		t.Fatal("markdown toggle shown with no content")
	}
	if st := decodePageState(t, v.State); st.ShowMarkdown {
		t.Fatalf("state kept ShowMarkdown without content: %+v", st)
	}

	commentOnly, acts := markdownPR("", "", "Only a comment")
	f2 := newBitbucketPageFake(t, nil, map[int64]pullRequest{42: commentOnly}, map[int64][]activity{42: acts})
	v, err = f2.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42})
	if err != nil {
		t.Fatal(err)
	}
	if findComponent(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	}) == nil {
		t.Fatal("markdown toggle missing when only a comment has content")
	}
}

func TestBriefLineWriterSeparatorAndWholeLineLimits(t *testing.T) {
	var w briefLineWriter
	w.add(strings.Repeat("a", 1000))
	w.add(strings.Repeat("b", 998)) // 1000 + 1 + 998 = 1999 runes
	if w.shown != 2 || w.total != 2 || w.full {
		t.Fatalf("writer state = %+v", w)
	}
	w.add("") // separator makes 2000 runes, fits
	if w.shown != 3 || w.total != 3 || w.full || w.runes != 2000 {
		t.Fatalf("exact boundary writer state = %+v", w)
	}
	w.add("x")
	if w.shown != 3 || w.total != 4 || !w.full {
		t.Fatalf("overflow writer state = %+v", w)
	}
	w.addLines("one\ntwo\nthree")
	if w.shown != 3 || w.total != 7 {
		t.Fatalf("skipLines writer state = %+v", w)
	}
	if utf8.RuneCountInString(w.b.String()) != 2000 || len(w.b.String()) != 2000 {
		t.Fatalf("writer output size = %d/%d", utf8.RuneCountInString(w.b.String()), len(w.b.String()))
	}

	// Byte limit: two 700-byte CJK lines cannot both fit 2000 bytes with the separator.
	var wb briefLineWriter
	wb.add(strings.Repeat("中", 300)) // 900 bytes
	wb.add(strings.Repeat("文", 300)) // 900 bytes + separator = 1801 bytes
	wb.add(strings.Repeat("字", 100)) // 300 bytes would exceed 2000
	if wb.shown != 2 || wb.total != 3 || !wb.full || len(wb.b.String()) > maxMarkdownBytes {
		t.Fatalf("byte writer state = %+v len=%d", wb, len(wb.b.String()))
	}
}

func TestMarkdownBriefTruncatesAtWholeLineBoundariesForRunesAndBytes(t *testing.T) {
	var lines []string
	for i := 0; i < 80; i++ {
		lines = append(lines, fmt.Sprintf("description line %02d %s", i, strings.Repeat("x", 40)))
	}
	pr, _ := markdownPR("Title", strings.Join(lines, "\n"))
	md := buildMarkdownBrief(pr, nil, textsFor("en"), "")
	if !md.Truncated || md.Shown >= md.Total {
		t.Fatalf("brief not truncated: %+v", md)
	}
	if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatalf("brief exceeds limits: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
	}
	if md.TitleClipped {
		t.Fatalf("short title clipped: %+v", md)
	}
	// Every description line in the output must be complete.
	for _, line := range strings.Split(md.Text, "\n") {
		if strings.HasPrefix(line, "description line ") && len(line) != len(lines[0]) {
			t.Fatalf("partial line emitted: %q", line)
		}
	}
	// Byte-bound truncation: many multibyte lines fit in runes but not bytes.
	var cjk []string
	for i := 0; i < 40; i++ {
		cjk = append(cjk, strings.Repeat("中", 50))
	}
	pr2, _ := markdownPR("Title", strings.Join(cjk, "\n"))
	md2 := buildMarkdownBrief(pr2, nil, textsFor("en"), "")
	if !md2.Truncated || md2.Shown >= md2.Total {
		t.Fatalf("cjk brief not truncated: %+v", md2)
	}
	if utf8.RuneCountInString(md2.Text) > maxMarkdownRunes || len(md2.Text) > maxMarkdownBytes {
		t.Fatalf("cjk brief exceeds limits: runes=%d bytes=%d", utf8.RuneCountInString(md2.Text), len(md2.Text))
	}
	if utf8.RuneCountInString(md2.Text) >= maxMarkdownRunes {
		t.Fatalf("cjk brief should stop on the byte limit first: runes=%d", utf8.RuneCountInString(md2.Text))
	}
	for _, line := range strings.Split(md2.Text, "\n") {
		if strings.Contains(line, "中") && utf8.RuneCountInString(line) != 50 {
			t.Fatalf("partial cjk line emitted: runes=%d", utf8.RuneCountInString(line))
		}
	}
}

func TestMarkdownBriefTitleClippedNotice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		title  string
		cliped bool
	}{
		{"ascii 1800", strings.Repeat("a", 1800), false},
		{"ascii 1801", strings.Repeat("a", 1801), true},
		{"two-byte 900", strings.Repeat("é", 900), false},
		{"two-byte 901", strings.Repeat("é", 901), true},
		{"cjk 600", strings.Repeat("中", 600), false},
		{"cjk 601", strings.Repeat("中", 601), true},
	} {
		pr := focusPR(42, tc.title)
		pr.Description = ""
		md := buildMarkdownBrief(pr, nil, textsFor("en"), "")
		if md.TitleClipped != tc.cliped {
			t.Fatalf("%s: TitleClipped=%v, want %v", tc.name, md.TitleClipped, tc.cliped)
		}
		if md.Truncated {
			t.Fatalf("%s: title clipping leaked into Truncated: %+v", tc.name, md)
		}
		if md.Shown != md.Total {
			t.Fatalf("%s: title-only brief Shown=%d Total=%d", tc.name, md.Shown, md.Total)
		}
		header := strings.SplitN(md.Text, "\n", 2)[0]
		titlePart := strings.TrimPrefix(header, "#42: ")
		if utf8.RuneCountInString(titlePart) > maxMarkdownTitleRunes || len(titlePart) > maxMarkdownTitleBytes {
			t.Fatalf("%s: header title exceeds limit: runes=%d bytes=%d", tc.name, utf8.RuneCountInString(titlePart), len(titlePart))
		}
		if tc.cliped && !strings.HasSuffix(titlePart, "…") {
			t.Fatalf("%s: clipped title lacks ellipsis: %q", tc.name, clipText(titlePart, 80))
		}
	}

	// Title-only clipping mounts only the title notice, never the line notice.
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		pr := focusPR(42, strings.Repeat("a", 1801))
		pr.Description = ""
		f := newBitbucketPageFake(t, nil, map[int64]pullRequest{42: pr}, nil)
		for version := 1; version <= 6; version++ {
			v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, ShowMarkdown: true})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			sec := markdownSection(v, tx.markdownTitle)
			if sec == nil || len(sec.Items) != 2 {
				t.Fatalf("%s v%d title-only items = %+v", locale, version, sec)
			}
			notice := sec.Items[1]
			if notice.Type != wire.ComponentText || notice.Style != wire.TextStyleSecondary || notice.Text != tx.markdownTitleTruncated {
				t.Fatalf("%s v%d title notice = %+v, want %q", locale, version, notice, tx.markdownTitleTruncated)
			}
			if !strings.Contains(notice.Text, "1800") || strings.Contains(notice.Text, "2000") ||
				strings.Contains(strings.ToLower(notice.Text), "showing") || strings.Contains(strings.ToLower(notice.Text), "lines") ||
				strings.Contains(notice.Text, "所有行") || strings.Contains(notice.Text, "行のみ") {
				t.Fatalf("%s v%d title notice contradicts or mentions line truncation: %q", locale, version, notice.Text)
			}
			if md := buildMarkdownBrief(pr, nil, tx, ""); md.Truncated || !md.TitleClipped || md.Shown != md.Total {
				t.Fatalf("%s title-only brief flags = %+v", locale, md)
			}
		}
	}
}

func TestMarkdownBriefTitleAndLineTruncationNoticesCoexist(t *testing.T) {
	lines := make([]string, 0, 80)
	for i := 0; i < 80; i++ {
		lines = append(lines, fmt.Sprintf("detail line %02d %s", i, strings.Repeat("y", 40)))
	}
	pr, _ := markdownPR(strings.Repeat("a", 1801), strings.Join(lines, "\n"))
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildMarkdownBrief(pr, nil, tx, "")
		if !md.TitleClipped || !md.Truncated || md.Shown >= md.Total {
			t.Fatalf("%s both flags = %+v", locale, md)
		}
		f := newBitbucketPageFake(t, nil, map[int64]pullRequest{42: pr}, nil)
		for version := 1; version <= 6; version++ {
			v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, ShowMarkdown: true})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			sec := markdownSection(v, tx.markdownTitle)
			if sec == nil || len(sec.Items) != 3 {
				t.Fatalf("%s v%d both-truncated items = %+v", locale, version, sec)
			}
			if !strings.Contains(sec.Items[1].Text, "2000") || !strings.Contains(sec.Items[1].Text, fmt.Sprintf("%d", md.Shown)) || !strings.Contains(sec.Items[1].Text, fmt.Sprintf("%d", md.Total)) {
				t.Fatalf("%s v%d line notice = %q (shown=%d total=%d)", locale, version, sec.Items[1].Text, md.Shown, md.Total)
			}
			if sec.Items[2].Text != tx.markdownTitleTruncated {
				t.Fatalf("%s v%d title notice = %q, want %q", locale, version, sec.Items[2].Text, tx.markdownTitleTruncated)
			}
			if strings.Contains(sec.Items[2].Text, "2000") || strings.Contains(sec.Items[2].Text, "行のみ") || strings.Contains(sec.Items[2].Text, "所有行") {
				t.Fatalf("%s v%d title notice claims line details: %q", locale, version, sec.Items[2].Text)
			}
			// The title notice must never claim all lines were included.
			if strings.Contains(strings.ToLower(sec.Items[2].Text), "all lines") || strings.Contains(sec.Items[2].Text, "すべての行") || strings.Contains(sec.Items[2].Text, "全部") {
				t.Fatalf("%s v%d title notice claims all lines: %q", locale, version, sec.Items[2].Text)
			}
		}
	}
}

func TestMarkdownBriefRedactsSplitSecretsAndPreservesNewlines(t *testing.T) {
	clearProxyEnv(t)
	token := testToken
	split := token[:4] + "\u200b" + token[4:]
	pr, acts := markdownPR("Title "+split, "first "+split+"\nsecond", "comment "+split+"\nnext line")
	acts[0].Comment.Author.DisplayName = "Author " + split
	md := buildMarkdownBrief(pr, acts, textsFor("en"), token)
	for _, leaked := range []string{token, split, "\u200b"} {
		if strings.Contains(md.Text, leaked) {
			t.Fatalf("brief leaked %q: %q", leaked, md.Text)
		}
	}
	if !strings.Contains(md.Text, "[REDACTED]") {
		t.Fatalf("brief did not redact: %q", md.Text)
	}
	for _, want := range []string{"\nfirst [REDACTED]\nsecond", "\ncomment [REDACTED]\nnext line", "Author [REDACTED]"} {
		if !strings.Contains(md.Text, want) {
			t.Fatalf("brief lost multiline content %q: %q", want, md.Text)
		}
	}
}

func TestMarkdownActionValidationAndDetailBounds(t *testing.T) {
	pr, acts := markdownPR("Review", "Line one\nLine two", "Looks good")
	f := newBitbucketPageFake(t, map[int]prPage{0: {Values: []pullRequest{pr}, IsLastPage: true}}, map[int64]pullRequest{42: pr}, map[int64][]activity{42: acts})
	a := f.app()
	listState := ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list"})
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: listState, Action: "markdown"}}); err == nil {
		t.Fatal("markdown accepted in list mode")
	}
	for _, st := range []pageState{
		{Mode: "detail", Project: "..", Repo: "reader", PRID: 42},
		{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 0},
	} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(st), Action: "markdown"}}); err == nil {
			t.Fatalf("markdown accepted invalid state %+v", st)
		}
	}
	// Toggling preserves detail identity and passes CheckView with an oversized query.
	huge := strings.Repeat("q", 30000)
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, Query: huge, ShowMarkdown: true, FocusFilter: "approved"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("state exceeds StateMost: %d", len(v.State))
	}
	if st := decodePageState(t, v.State); st.Mode != "detail" || st.PRID != 42 || !st.ShowMarkdown || st.Query != "" {
		t.Fatalf("bounded markdown state = %+v", st)
	}

	// Busy pull request with markdown shown stays within the view limits.
	busy := focusPR(7, "Busy")
	busy.Description = strings.Repeat("- change\n", 500)
	var many []activity
	for i := 1; i <= 100; i++ {
		var act activity
		act.ID = int64(i)
		act.Comment.Text = fmt.Sprintf("comment %d\nsecond line\nthird line", i)
		act.Comment.Author.DisplayName = "Reviewer"
		many = append(many, act)
	}
	busyView := detailViewWithToken(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 7, DraftID: "d1", ShowMarkdown: true}, busy, many, "")
	if err := wire.CheckView(busyView); err != nil {
		t.Fatal(err)
	}
}

func TestDetailBoundStateKeepsMarkdownWhileTrimmingQuery(t *testing.T) {
	huge := strings.Repeat("q", 30000)
	st := pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, DraftID: "d", Query: huge, ShowMarkdown: true, FocusFilter: "approved"}
	bounded, encoded := boundStateForView(st)
	if !bounded.ShowMarkdown || bounded.Query != "" || bounded.FocusFilter != "approved" || bounded.Mode != "detail" || bounded.PRID != 42 || len(encoded) > wire.StateMost {
		t.Fatalf("detail bound order = %+v len=%d", bounded, len(encoded))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: encoded}}); err != nil {
		t.Fatalf("bounded detail state rejected: %v", err)
	}
	// Toggling Markdown on keeps ShowMarkdown even with a long query state.
	pr, acts := markdownPR("Review", "Line one", "Looks good")
	f := newBitbucketPageFake(t, nil, map[int64]pullRequest{42: pr}, map[int64][]activity{42: acts})
	res, err := f.app().action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown",
		State: ext.EncodeState(pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, DraftID: "d", Query: strings.Repeat("q", 199), FocusFilter: "approved"}),
	}})
	if err != nil || res.View == nil {
		t.Fatalf("markdown toggle: %v %+v", err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if st := decodePageState(t, res.View.State); !st.ShowMarkdown || st.Query != strings.Repeat("q", 199) || st.FocusFilter != "approved" {
		t.Fatalf("toggled state lost fields: %+v", st)
	}
}

func TestDetailCommentBudgetCountsMarkdownComponents(t *testing.T) {
	pr := focusPR(7, strings.Repeat("T", 1801))
	pr.Description = strings.Repeat("- change\n", 500)
	for i := 0; i < 25; i++ {
		addReviewer(&pr, fmt.Sprintf("rev%d", i), fmt.Sprintf("Reviewer %d", i), "UNAPPROVED", false)
	}
	var many []activity
	for i := 1; i <= 100; i++ {
		var act activity
		act.ID = int64(i)
		act.Comment.Text = fmt.Sprintf("comment %d\nsecond line\nthird line", i)
		act.Comment.Author.DisplayName = "Reviewer"
		many = append(many, act)
	}
	v := detailViewWithToken(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 7, DraftID: "d1", ShowMarkdown: true}, pr, many, "")
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	md := markdownSection(v, textsFor("en").markdownTitle)
	if md == nil || len(md.Items) != 3 {
		t.Fatalf("markdown items = %+v, want 3 (code + line notice + title notice)", md)
	}
	total := 0
	for _, sec := range v.Sections {
		total += len(sec.Items)
	}
	if total > maxViewItems {
		t.Fatalf("total components = %d, want <= %d", total, maxViewItems)
	}
	if total != maxViewItems {
		t.Fatalf("total components = %d, want %d so markdown items count toward the budget", total, maxViewItems)
	}
}

func TestPRLinksWithSecretsAreOmitted(t *testing.T) {
	clearProxyEnv(t)
	if safePRLink("https://bitbucket.example.com/x?token=abc", "") {
		t.Fatal("safePRLink accepted a query credential")
	}
	if safePRLink("https://bitbucket.example.com/[REDACTED]", "") {
		t.Fatal("safePRLink accepted a redaction marker")
	}
	if !safePRLink("https://bitbucket.example.com/projects/ENG/repos/reader/pull-requests/42", testToken) {
		t.Fatal("safePRLink rejected a clean link")
	}
	cases := []struct {
		name  string
		href  string
		allow bool
	}{
		{"configured token", "https://bitbucket.example.com/projects/ENG/repos/reader/pull-requests/42?access_token=" + testToken, false},
		{"query token", "https://bitbucket.example.com/projects/ENG/repos/reader/pull-requests/42?token=secret123", false},
		{"query api key", "https://bitbucket.example.com/projects/ENG/repos/reader/pull-requests/42?api_key=abc", false},
		{"userinfo", "https://user:pass@bitbucket.example.com/projects/ENG/repos/reader/pull-requests/42", false},
		{"literal marker", "https://bitbucket.example.com/projects/ENG/repos/reader/pull-requests/42?note=[REDACTED]", false},
		{"clean", "https://bitbucket.example.com/projects/ENG/repos/reader/pull-requests/42", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr := focusPR(42, "Review")
			pr.Links.Self = []struct {
				Href string `json:"href"`
			}{{Href: tc.href}}
			f := newBitbucketPageFake(t, map[int]prPage{0: {Values: []pullRequest{pr}, IsLastPage: true}}, map[int64]pullRequest{42: pr}, map[int64][]activity{42: nil})
			a := f.app()
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			link := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentLink })
			if tc.allow {
				if link == nil || link.URL != tc.href {
					t.Fatalf("detail link = %+v, want %q", link, tc.href)
				}
			} else if link != nil {
				t.Fatalf("detail link kept secret href %q", link.URL)
			}
			out, err := a.callTool(t.Context(), "bitbucket_pr", json.RawMessage(`{"project":"ENG","repo":"reader","id":42}`))
			if err != nil {
				t.Fatal(err)
			}
			if tc.allow {
				if !strings.Contains(out, "\n"+tc.href+"\n") {
					t.Fatalf("bitbucket_pr missing clean link: %q", out)
				}
			} else {
				for _, leaked := range []string{tc.href, "secret123", "user:pass", "?token=", "access_token", "api_key"} {
					if strings.Contains(out, leaked) {
						t.Fatalf("bitbucket_pr leaked %q: %q", leaked, out)
					}
				}
			}
		})
	}
}

func TestMarkdownBriefReviewerApprovalUsesLocaleWords(t *testing.T) {
	pr, acts := markdownPR("Review", "Line one")
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildMarkdownBrief(pr, acts, tx, "")
		wantYes := fmt.Sprintf(tx.markdownReviewerItem, "Reviewer (@reviewer)", tx.markdownYes, "APPROVED")
		wantNo := fmt.Sprintf(tx.markdownReviewerItem, "Reviewer Two (@rev2)", tx.markdownNo, "NEEDS_WORK")
		if !strings.Contains(md.Text, wantYes) {
			t.Fatalf("%s brief missing localized approved reviewer %q: %q", locale, wantYes, md.Text)
		}
		if !strings.Contains(md.Text, wantNo) {
			t.Fatalf("%s brief missing localized unapproved reviewer %q: %q", locale, wantNo, md.Text)
		}
		if locale != "en" && (strings.Contains(md.Text, "approved=yes") || strings.Contains(md.Text, "approved=no")) {
			t.Fatalf("%s brief leaked English approval words: %q", locale, md.Text)
		}
	}
}
