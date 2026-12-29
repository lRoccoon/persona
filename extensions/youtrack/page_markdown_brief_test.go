package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownBriefSection(v *wire.View, title string) *wire.Section {
	if v == nil {
		return nil
	}
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func markdownToggleButton(v *wire.View) *wire.Component {
	if v == nil || len(v.Sections) == 0 {
		return nil
	}
	return focusPageFind(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Action != nil && (c.Action.ID == "markdown" || c.Action.ID == "md")
	})
}

func TestMarkdownBriefToggleVisibilityAndSecretID(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	base := focusIssue("2-1", "READ-1", "Visible title", "0-7", "Reading", "READ", now.UnixMilli(), 0)
	t.Run("no visible title or description hides toggle", func(t *testing.T) {
		empty := base
		empty.Summary = " \u200b\u034f "
		empty.Description = "\u200b\u202e"
		f := newFocusPageYouTrack(t, nil, map[string]issue{"2-1": empty}, nil, nil)
		v, err := f.app(now).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", IssueID: "2-1", ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if markdownToggleButton(v) != nil {
			t.Fatal("toggle shown without visible title or description")
		}
		if st := focusPageDecodeState(t, v.State); st.ShowMarkdown {
			t.Fatalf("ShowMarkdown survived without content: %+v", st)
		}
		if markdownBriefSection(v, textsFor("en").markdownTitle) != nil {
			t.Fatal("markdown section rendered without content")
		}
	})
	t.Run("brief has no trailing blank line and sanitizes header characters", func(t *testing.T) {
		item := base
		item.Summary = "Line\x1b[31m one\u202e\nLine two"
		item.Description = "Body\n"
		md := buildMarkdownBrief(item, nil, textsFor("en"), testToken)
		if md.Text == "" {
			t.Fatal("brief missing")
		}
		if strings.HasSuffix(md.Text, "\n") || strings.HasSuffix(md.Text, "\n\n") {
			t.Fatalf("brief has trailing blank line: %q", md.Text)
		}
		header := strings.Split(md.Text, "\n")[0]
		if strings.ContainsAny(header, "\n\r\x1b") || strings.ContainsRune(header, 0x202e) {
			t.Fatalf("header kept special characters: %q", header)
		}
		if !strings.HasPrefix(header, "# READ-1: Line") || !strings.HasSuffix(header, "Line two") {
			t.Fatalf("header = %q", header)
		}
		if strings.Contains(md.Text, "\u202e") || strings.Contains(md.Text, "\x1b") {
			t.Fatalf("brief kept invisible/control characters: %q", md.Text)
		}
	})
	t.Run("description only shows toggle and untitled header", func(t *testing.T) {
		item := base
		item.Summary = ""
		item.Description = "Only description"
		f := newFocusPageYouTrack(t, nil, map[string]issue{"2-1": item}, nil, nil)
		v, err := f.app(now).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", IssueID: "2-1", ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if markdownToggleButton(v) == nil {
			t.Fatal("toggle missing for description-only issue")
		}
		sec := markdownBriefSection(v, textsFor("en").markdownTitle)
		if sec == nil || len(sec.Items) != 1 || !strings.HasPrefix(sec.Items[0].Text, "# READ-1\n") {
			t.Fatalf("description-only brief = %+v", sec)
		}
	})
	t.Run("secret ID resets state and hides toggle", func(t *testing.T) {
		secretID := "2-" + testToken
		item := base
		item.ID = secretID
		item.Summary = "Title " + testToken
		item.Description = "Body " + testToken
		f := newFocusPageYouTrack(t, nil, map[string]issue{secretID: item}, nil, nil)
		v, err := f.app(now).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", IssueID: secretID, ShowMarkdown: true, FocusFilter: "recent"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if v.State != "{}" {
			t.Fatalf("secret detail state = %q, want {}", v.State)
		}
		if markdownToggleButton(v) != nil {
			t.Fatal("secret ID mounted markdown toggle")
		}
		if markdownBriefSection(v, textsFor("en").markdownTitle) != nil {
			t.Fatal("secret ID mounted markdown section")
		}
	})
}

func TestMarkdownBriefContentLocalizationAndRedaction(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	resolved := now.UnixMilli()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		item := focusIssue("2-1", "READ-1", "Title "+testToken, "0-7", "Reading", "READ", now.UnixMilli(), 2)
		item.Description = "Line one\nAuthorization: Bearer " + testToken + "\nLine three"
		item.Resolved = &resolved
		comments := []comment{
			{ID: "c1", Text: "First comment line\nsecond line", Author: &user{Name: "Ann"}},
			{ID: "c2", Text: "Deleted comment", Deleted: true},
			{ID: "c3", Text: "Second comment " + testToken, Author: nil},
		}
		f := newFocusPageYouTrack(t, nil, map[string]issue{"2-1": item}, map[string][]comment{"2-1": comments}, nil)
		v, err := f.app(now).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", IssueID: "2-1", ShowMarkdown: true})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		sec := markdownBriefSection(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 1 {
			t.Fatalf("%s markdown section = %+v", locale, sec)
		}
		md := sec.Items[0].Text
		if utf8.RuneCountInString(md) > maxMarkdownRunes || len(md) > maxMarkdownBytes {
			t.Fatalf("%s brief exceeds budget: runes=%d bytes=%d", locale, utf8.RuneCountInString(md), len(md))
		}
		if strings.Contains(md, testToken) {
			t.Fatalf("%s brief leaked token:\n%s", locale, md)
		}
		if !strings.HasPrefix(md, fmt.Sprintf(tx.markdownHeader, "READ-1", "Title [REDACTED]")) {
			t.Fatalf("%s header = %q", locale, md)
		}
		for _, want := range []string{
			fmt.Sprintf(tx.markdownProject, "Reading (READ)"),
			fmt.Sprintf(tx.markdownUpdated, issueTime(item.Updated)),
			fmt.Sprintf(tx.markdownStatus, tx.markdownResolved),
			fmt.Sprintf(tx.markdownComments, 2),
			tx.markdownDescription,
			"Line one",
			"Line three",
			tx.markdownCommentsSection,
			fmt.Sprintf(tx.markdownCommentBy, "Ann"),
			"First comment line",
			"second line",
			fmt.Sprintf(tx.markdownCommentBy, "YouTrack user"),
			"Second comment [REDACTED]",
		} {
			if !strings.Contains(md, want) {
				t.Fatalf("%s brief missing %q:\n%s", locale, want, md)
			}
		}
		if strings.Contains(md, "Deleted comment") {
			t.Fatalf("%s brief included deleted comment:\n%s", locale, md)
		}
		if strings.Contains(md, "Line one\nLine three") || !strings.Contains(md, "Line one\n") {
			t.Fatalf("%s description line breaks not preserved:\n%s", locale, md)
		}
	}
}

func TestMarkdownBriefUIComponentByVersionAndComponentBudget(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	item := focusIssue("2-1", "READ-1", "Title", "0-7", "Reading", "READ", now.UnixMilli(), 0)
	item.Description = strings.Repeat("line\n", 300)
	var comments []comment
	for i := 0; i < 100; i++ {
		comments = append(comments, comment{ID: fmt.Sprint(i), Text: fmt.Sprintf("comment %d\nmore", i), Author: &user{Name: "Ann"}})
	}
	f := newFocusPageYouTrack(t, nil, map[string]issue{"2-1": item}, map[string][]comment{"2-1": comments}, nil)
	a := f.app(now)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Mode: "detail", IssueID: "2-1", ShowMarkdown: true})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			if n := focusPageComponentCount(v); n > wire.ItemsMost {
				t.Fatalf("%s v%d components = %d > %d", locale, version, n, wire.ItemsMost)
			}
			sec := markdownBriefSection(v, tx.markdownTitle)
			if sec == nil || len(sec.Items) == 0 {
				t.Fatalf("%s v%d markdown section missing", locale, version)
			}
			comp := sec.Items[0]
			if version >= minCodeUIVersion {
				if comp.Type != wire.ComponentCode || comp.Language != "markdown" {
					t.Fatalf("%s v%d markdown component = %+v", locale, version, comp)
				}
			} else if comp.Type != wire.ComponentText || comp.Style != wire.TextStyleCode {
				t.Fatalf("%s v%d markdown fallback = %+v", locale, version, comp)
			}
			if !strings.Contains(comp.Text, "# READ-1: Title") && locale == "en" {
				t.Fatalf("%s v%d header = %q", locale, version, comp.Text)
			}
		}
	}
}

func TestMarkdownBriefLineTruncationBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	t.Run("first line may use full byte budget without separator", func(t *testing.T) {
		var w briefLineWriter
		line := strings.Repeat("a", maxMarkdownBytes)
		w.add(line)
		if w.shown != 1 || w.b.Len() != maxMarkdownBytes || w.full {
			t.Fatalf("first full-size line rejected: shown=%d len=%d full=%v", w.shown, w.b.Len(), w.full)
		}
		w.add("b")
		if !w.full || w.shown != 1 || w.total != 2 {
			t.Fatalf("second line accounting: shown=%d total=%d", w.shown, w.total)
		}
	})
	t.Run("separator counted only after first shown line", func(t *testing.T) {
		var w briefLineWriter
		w.add(strings.Repeat("a", 1000))
		w.add(strings.Repeat("b", 998))
		if w.shown != 2 || w.b.Len() != 1999 {
			t.Fatalf("two lines: shown=%d len=%d", w.shown, w.b.Len())
		}
		w.add("c")
		if w.shown != 2 || !w.full {
			t.Fatalf("line over byte budget accepted: shown=%d len=%d", w.shown, w.b.Len())
		}
	})
	t.Run("whole lines only and honest counts", func(t *testing.T) {
		var desc strings.Builder
		for i := 0; i < 200; i++ {
			fmt.Fprintf(&desc, "line %03d %s\n", i, strings.Repeat("x", 50))
		}
		item := focusIssue("2-1", "READ-1", "Title", "0-7", "Reading", "READ", now.UnixMilli(), 0)
		item.Description = desc.String()
		md := buildMarkdownBrief(item, nil, textsFor("en"), "")
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("brief exceeds budget: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		if !md.Truncated || md.Shown >= md.Total || md.Shown <= 0 {
			t.Fatalf("truncation accounting: shown=%d total=%d truncated=%v", md.Shown, md.Total, md.Truncated)
		}
		if !strings.Contains(md.Text, "line 000") {
			t.Fatal("first description line missing")
		}
		if strings.Contains(md.Text, "line 199") {
			t.Fatal("last description line should be truncated")
		}
		lines := strings.Split(md.Text, "\n")
		if len(lines) != md.Shown {
			t.Fatalf("line count %d != shown %d", len(lines), md.Shown)
		}
		// Every included description line is whole (not clipped mid-line).
		for _, line := range lines {
			if strings.HasPrefix(line, "line ") && !strings.HasSuffix(line, strings.Repeat("x", 50)) {
				t.Fatalf("description line clipped mid-line: %q", line)
			}
		}
	})
	t.Run("multibyte rune and byte limits", func(t *testing.T) {
		var desc strings.Builder
		for i := 0; i < 100; i++ {
			fmt.Fprintf(&desc, "%02d%s\n", i, strings.Repeat("😀", 40))
		}
		item := focusIssue("2-1", "READ-1", "Title", "0-7", "Reading", "READ", now.UnixMilli(), 0)
		item.Description = desc.String()
		md := buildMarkdownBrief(item, nil, textsFor("en"), "")
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("multibyte brief exceeds budget: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		if !md.Truncated || md.Shown < 2 {
			t.Fatalf("multibyte truncation: shown=%d total=%d truncated=%v", md.Shown, md.Total, md.Truncated)
		}
	})
	t.Run("long title clipped separately from line truncation", func(t *testing.T) {
		item := focusIssue("2-1", "READ-1", strings.Repeat("题", 2500), "0-7", "Reading", "READ", now.UnixMilli(), 0)
		md := buildMarkdownBrief(item, nil, textsFor("en"), "")
		if !md.TitleClipped || md.Truncated || md.Shown != md.Total || utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("long title: titleClipped=%v truncated=%v shown=%d total=%d runes=%d bytes=%d", md.TitleClipped, md.Truncated, md.Shown, md.Total, utf8.RuneCountInString(md.Text), len(md.Text))
		}
		if !strings.HasSuffix(strings.Split(md.Text, "\n")[0], "…") {
			t.Fatalf("clipped title header = %q", strings.Split(md.Text, "\n")[0])
		}
	})
}

func TestMarkdownBriefTitleClippedNotice(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		item := focusIssue("2-1", "READ-1", strings.Repeat("a", 1801), "0-7", "Reading", "READ", now.UnixMilli(), 0)
		item.Description = "body"
		md := buildMarkdownBrief(item, nil, tx, "")
		if !md.TitleClipped || md.Truncated || md.Shown != md.Total {
			t.Fatalf("%s 1801 title: titleClipped=%v truncated=%v shown=%d total=%d", locale, md.TitleClipped, md.Truncated, md.Shown, md.Total)
		}
		f := newFocusPageYouTrack(t, nil, map[string]issue{"2-1": item}, nil, nil)
		v, err := f.app(now).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", IssueID: "2-1", ShowMarkdown: true})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		sec := markdownBriefSection(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 2 {
			t.Fatalf("%s title-clipped section = %+v", locale, sec)
		}
		notice := sec.Items[1].Text
		if notice != tx.markdownTitleTruncated || !strings.Contains(notice, "1800") || strings.Contains(notice, "2000") || strings.Contains(notice, "Showing") {
			t.Fatalf("%s title notice = %q", locale, notice)
		}
	}
	// A title at the 1800-character limit is not clipped and has no notice.
	item := focusIssue("2-1", "READ-1", strings.Repeat("a", 1800), "0-7", "Reading", "READ", now.UnixMilli(), 0)
	md := buildMarkdownBrief(item, nil, textsFor("en"), "")
	if md.TitleClipped || md.Truncated || md.Shown != md.Total {
		t.Fatalf("1800 title: titleClipped=%v truncated=%v shown=%d total=%d", md.TitleClipped, md.Truncated, md.Shown, md.Total)
	}
	f := newFocusPageYouTrack(t, nil, map[string]issue{"2-1": item}, nil, nil)
	v, err := f.app(now).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", IssueID: "2-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if sec := markdownBriefSection(v, textsFor("en").markdownTitle); sec == nil || len(sec.Items) != 1 {
		t.Fatalf("1800 title section = %+v, want only code component", sec)
	}
}

func TestMarkdownToggleActionAndTruncationNotice(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var desc strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&desc, "line %03d %s\n", i, strings.Repeat("x", 50))
	}
	item := focusIssue("2-1", "READ-1", "Title", "0-7", "Reading", "READ", now.UnixMilli(), 0)
	item.Description = desc.String()
	f := newFocusPageYouTrack(t, nil, map[string]issue{"2-1": item}, nil, nil)
	a := f.app(now)
	tx := textsFor("en")
	detail, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", IssueID: "2-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	if markdownToggleButton(detail) == nil || markdownBriefSection(detail, tx.markdownTitle) != nil {
		t.Fatalf("initial detail toggle/section wrong: %+v", detail.Sections)
	}
	shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "markdown", State: detail.State}})
	if err != nil || shown.View == nil {
		t.Fatalf("show markdown: %v %+v", err, shown)
	}
	if err := wire.CheckView(shown.View); err != nil {
		t.Fatal(err)
	}
	if st := focusPageDecodeState(t, shown.View.State); !st.ShowMarkdown || st.Mode != "detail" || st.IssueID != "2-1" {
		t.Fatalf("shown state = %+v", st)
	}
	sec := markdownBriefSection(shown.View, tx.markdownTitle)
	if sec == nil || len(sec.Items) != 2 {
		t.Fatalf("truncated markdown section = %+v", sec)
	}
	if sec.Items[0].Type != wire.ComponentCode || sec.Items[0].Language != "markdown" {
		t.Fatalf("markdown component = %+v", sec.Items[0])
	}
	if !strings.Contains(sec.Items[1].Text, "2000") || !strings.Contains(sec.Items[1].Text, "of") {
		t.Fatalf("truncation notice = %q", sec.Items[1].Text)
	}
	btn := markdownToggleButton(shown.View)
	if btn == nil || btn.Title != tx.hideMarkdown {
		t.Fatalf("hide toggle = %+v", btn)
	}
	hidden, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "md", State: shown.View.State}})
	if err != nil || hidden.View == nil {
		t.Fatalf("hide markdown: %v %+v", err, hidden)
	}
	if st := focusPageDecodeState(t, hidden.View.State); st.ShowMarkdown {
		t.Fatalf("hidden state = %+v", st)
	}
	if markdownBriefSection(hidden.View, tx.markdownTitle) != nil {
		t.Fatal("markdown section remained after hide")
	}
}

func TestMarkdownBriefTitleAndLineTruncationNoticesCoexist(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var desc strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&desc, "line %02d %s\n", i, strings.Repeat("x", 80))
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		item := focusIssue("2-1", "READ-1", strings.Repeat("a", 1801), "0-7", "Reading", "READ", now.UnixMilli(), 0)
		item.Description = desc.String()
		md := buildMarkdownBrief(item, nil, tx, "")
		if !md.TitleClipped || !md.Truncated || md.Shown >= md.Total {
			t.Fatalf("%s both-truncated brief: titleClipped=%v truncated=%v shown=%d total=%d", locale, md.TitleClipped, md.Truncated, md.Shown, md.Total)
		}
		f := newFocusPageYouTrack(t, nil, map[string]issue{"2-1": item}, nil, nil)
		v, err := f.app(now).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", IssueID: "2-1", ShowMarkdown: true})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		sec := markdownBriefSection(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 3 {
			t.Fatalf("%s both-truncated section = %+v, want code and two notices", locale, sec)
		}
		lineNotice := sec.Items[1].Text
		titleNotice := sec.Items[2].Text
		if lineNotice != fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total) || !strings.Contains(lineNotice, "2000") {
			t.Fatalf("%s line notice = %q", locale, lineNotice)
		}
		if titleNotice != tx.markdownTitleTruncated || !strings.Contains(titleNotice, "1800") {
			t.Fatalf("%s title notice = %q", locale, titleNotice)
		}
		for _, banned := range []string{"all brief lines", "全部包含", "すべて含まれています"} {
			if strings.Contains(titleNotice, banned) {
				t.Fatalf("%s title notice keeps contradictory wording %q: %q", locale, banned, titleNotice)
			}
		}
	}
}
