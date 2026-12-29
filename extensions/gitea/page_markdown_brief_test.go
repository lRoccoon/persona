package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownPR(title, body string, comments ...string) (pullRequest, []comment) {
	item := samplePR()
	item.ID = 42
	item.Number = 42
	item.Title = title
	item.Body = body
	item.State = "open"
	item.Draft = focusBoolPtr(false)
	item.User = user{ID: 1, Login: "author", FullName: "Example Author"}
	item.Head.Ref = "feature/reading"
	item.Base.Ref = "main"
	item.RequestedReviewers = []user{{ID: 2, Login: "reviewer", FullName: "Example Reviewer"}}
	item.UpdatedAt = "2026-12-29T10:00:00Z"
	var out []comment
	for i, body := range comments {
		out = append(out, comment{ID: int64(i + 1), Body: body, User: user{ID: 2, Login: "reviewer", FullName: "Reviewer"}})
	}
	return item, out
}

func markdownSection(v *wire.View, title string) *wire.Section {
	return sectionByTitle(v, title)
}

func TestMarkdownBriefToggleAndExportAcrossUIVersionsAndLocales(t *testing.T) {
	item, comments := markdownPR("Review reading context", "Keep the original context\nSecond line", "Please preserve it", "")
	f := newPageFakeGitea(t, map[int][]pullRequest{})
	f.detail, f.comments = item, comments
	a := f.app("2026-12-29T12:00:00Z")
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			detail, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, State: ext.EncodeState(pageState{Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42}),
			}})
			if err != nil {
				t.Fatalf("%s v%d detail: %v", locale, version, err)
			}
			if err := wire.CheckView(detail); err != nil {
				t.Fatalf("%s v%d detail CheckView: %v", locale, version, err)
			}
			btn := findComponent(detail.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if btn == nil || btn.Title != tx.showMarkdown {
				t.Fatalf("%s v%d markdown button = %+v", locale, version, btn)
			}
			if markdownSection(detail, tx.markdownTitle) != nil {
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
			if st := decodePageState(t, shown.View.State); !st.ShowMarkdown {
				t.Fatalf("%s v%d state ShowMarkdown = false", locale, version)
			}
			sec := markdownSection(shown.View, tx.markdownTitle)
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
				fmt.Sprintf(tx.markdownHeader, 42, "Review reading context"),
				fmt.Sprintf(tx.markdownStatus, "open"),
				fmt.Sprintf(tx.markdownDraft, tx.markdownNo),
				fmt.Sprintf(tx.markdownBranches, "feature/reading", "main"),
				fmt.Sprintf(tx.markdownAuthor, "Example Author (@author)"),
				fmt.Sprintf(tx.markdownReviewers, "Example Reviewer (@reviewer)"),
				fmt.Sprintf(tx.markdownUpdated, item.UpdatedAt),
				tx.markdownDescription, "Keep the original context", "Second line",
				tx.markdownCommentsSection,
				fmt.Sprintf(tx.markdownCommentBy, "Reviewer (@reviewer)"),
				"Please preserve it",
			} {
				if !strings.Contains(md.Text, want) {
					t.Fatalf("%s v%d brief missing %q:\n%s", locale, version, want, md.Text)
				}
			}
			if strings.Contains(md.Text, tx.markdownNone+"\n\n"+tx.markdownCommentBy) {
				t.Fatalf("%s v%d empty comment was not skipped:\n%s", locale, version, md.Text)
			}
			hideBtn := findComponent(shown.View.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if hideBtn == nil || hideBtn.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide button = %+v", locale, version, hideBtn)
			}
			hidden, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, State: shown.View.State, Action: "markdown",
			}})
			if err != nil || hidden.View == nil {
				t.Fatalf("%s v%d hide: %v %+v", locale, version, err, hidden)
			}
			if markdownSection(hidden.View, tx.markdownTitle) != nil {
				t.Fatalf("%s v%d markdown still shown after hide", locale, version)
			}
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: ext.EncodeState(pageState{Owner: "reading", Repo: "notes", Mode: "list"}),
	}}); err == nil {
		t.Fatal("markdown toggle accepted in list mode")
	}
}

func TestMarkdownBriefHiddenWhenNoContent(t *testing.T) {
	tx := textsFor("en")
	t.Run("invisible title body and comments hide the toggle", func(t *testing.T) {
		item, comments := markdownPR("", "", "\u200b", "   ")
		f := newPageFakeGitea(t, map[int][]pullRequest{})
		f.detail, f.comments = item, comments
		a := f.app("2026-12-29T12:00:00Z")
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if findComponent(v.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
		}) != nil {
			t.Fatalf("markdown button shown without content: %+v", v.Sections[0].Items)
		}
		if markdownSection(v, tx.markdownTitle) != nil {
			t.Fatalf("markdown section shown without content: %+v", v.Sections)
		}
		if st := decodePageState(t, v.State); st.ShowMarkdown {
			t.Fatalf("state kept ShowMarkdown without content: %+v", st)
		}
	})
	t.Run("visible comments alone keep the toggle", func(t *testing.T) {
		item, comments := markdownPR("", "", "Visible note")
		f := newPageFakeGitea(t, map[int][]pullRequest{})
		f.detail, f.comments = item, comments
		a := f.app("2026-12-29T12:00:00Z")
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if findComponent(v.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
		}) == nil {
			t.Fatalf("markdown button missing with visible comment: %+v", v.Sections[0].Items)
		}
		sec := markdownSection(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) == 0 || !strings.Contains(sec.Items[0].Text, "Visible note") {
			t.Fatalf("comment brief = %+v", sec)
		}
	})
}

func TestBriefLineWriterSeparatorAndWholeLineLimits(t *testing.T) {
	var w briefLineWriter
	w.add("a")
	w.add("b")
	if w.b.String() != "a\nb" || w.shown != 2 || w.total != 2 || w.runes != 3 {
		t.Fatalf("writer after two lines: %q shown=%d total=%d runes=%d", w.b.String(), w.shown, w.total, w.runes)
	}
	var r briefLineWriter
	r.add(strings.Repeat("x", maxMarkdownRunes))
	if r.shown != 1 || r.runes != maxMarkdownRunes {
		t.Fatalf("exact rune limit line: shown=%d runes=%d", r.shown, r.runes)
	}
	r.add("y")
	if r.shown != 1 || r.total != 2 || !r.full {
		t.Fatalf("over rune limit line: shown=%d total=%d full=%v", r.shown, r.total, r.full)
	}
	r.addLines("one\ntwo\nthree")
	if r.total != 5 || r.shown != 1 {
		t.Fatalf("skipped lines counted wrong: shown=%d total=%d", r.shown, r.total)
	}
	var b briefLineWriter
	b.add(strings.Repeat("é", maxMarkdownBytes/2))
	if b.shown != 1 || b.b.Len() != maxMarkdownBytes {
		t.Fatalf("exact byte limit line: shown=%d bytes=%d", b.shown, b.b.Len())
	}
	b.add("z")
	if b.shown != 1 || !b.full {
		t.Fatalf("over byte limit line: shown=%d full=%v", b.shown, b.full)
	}
	// addLines preserves whole lines and counts the rest.
	var m briefLineWriter
	m.addLines("first\nsecond\nthird")
	if m.b.String() != "first\nsecond\nthird" || m.shown != 3 || m.total != 3 {
		t.Fatalf("addLines = %q shown=%d total=%d", m.b.String(), m.shown, m.total)
	}
}

func TestMarkdownBriefTruncatesAtWholeLineBoundariesForRunesAndBytes(t *testing.T) {
	t.Run("rune limit keeps whole lines", func(t *testing.T) {
		var body strings.Builder
		lines := make([]string, 0, 40)
		for i := 0; i < 40; i++ {
			line := fmt.Sprintf("line %02d %s", i, strings.Repeat("x", 80))
			lines = append(lines, line)
			body.WriteString(line + "\n")
		}
		item, _ := markdownPR("Rune limit", body.String())
		md := buildMarkdownBrief(item, nil, textsFor("en"), "")
		if !md.Truncated || md.Shown >= md.Total || md.Shown == 0 {
			t.Fatalf("rune truncation: truncated=%v shown=%d total=%d", md.Truncated, md.Shown, md.Total)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("rune brief bounds: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		valid := map[string]bool{}
		for _, line := range lines {
			valid[line] = true
		}
		found := 0
		for _, line := range strings.Split(md.Text, "\n") {
			if strings.HasPrefix(line, "line ") {
				if !valid[line] {
					t.Fatalf("partial or unknown line in brief: %q", line)
				}
				found++
			}
		}
		if found != 18 && found < 15 {
			t.Fatalf("unexpected whole description lines in brief: %d", found)
		}
	})
	t.Run("byte limit keeps whole multibyte lines", func(t *testing.T) {
		var body strings.Builder
		line := strings.Repeat("题", 100) // 300 bytes
		for i := 0; i < 10; i++ {
			body.WriteString(line + "\n")
		}
		item, _ := markdownPR("Byte limit", body.String())
		md := buildMarkdownBrief(item, nil, textsFor("en"), "")
		if !md.Truncated || md.Shown >= md.Total || md.Shown == 0 {
			t.Fatalf("byte truncation: truncated=%v shown=%d total=%d", md.Truncated, md.Shown, md.Total)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("byte brief bounds: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		found := 0
		for _, got := range strings.Split(md.Text, "\n") {
			if strings.Contains(got, "题") {
				if utf8.RuneCountInString(got) != 100 || got != line {
					t.Fatalf("multibyte line cut mid-line: runes=%d", utf8.RuneCountInString(got))
				}
				found++
			}
		}
		if found == 0 {
			t.Fatalf("no whole multibyte lines kept:\n%s", md.Text)
		}
	})
	t.Run("title boundary at 1800 characters and bytes", func(t *testing.T) {
		for _, tc := range []struct {
			title   string
			clipped bool
		}{
			{strings.Repeat("a", 1800), false},
			{strings.Repeat("a", 1801), true},
			{strings.Repeat("题", 600), false},
			{strings.Repeat("题", 601), true},
		} {
			item, _ := markdownPR(tc.title, "body")
			md := buildMarkdownBrief(item, nil, textsFor("en"), "")
			if md.TitleClipped != tc.clipped {
				t.Fatalf("title len=%d bytes=%d: TitleClipped=%v, want %v", utf8.RuneCountInString(tc.title), len(tc.title), md.TitleClipped, tc.clipped)
			}
			if md.Truncated || md.Shown != md.Total {
				t.Fatalf("title-only clipping marked line truncation: truncated=%v shown=%d total=%d", md.Truncated, md.Shown, md.Total)
			}
			if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
				t.Fatalf("title brief bounds exceeded")
			}
			if tc.clipped && !strings.HasSuffix(strings.Split(md.Text, "\n")[0], "…") {
				t.Fatalf("clipped title header = %q", strings.Split(md.Text, "\n")[0])
			}
		}
	})
}

func TestMarkdownBriefTitleClippedNotice(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		item := pullRequest{ID: 42, Number: 42, Title: strings.Repeat("a", 1801), Body: "body", State: "open"}
		var comments []comment
		md := buildMarkdownBrief(item, comments, tx, "")
		if !md.TitleClipped || md.Truncated || md.Shown != md.Total {
			t.Fatalf("%s 1801 title: titleClipped=%v truncated=%v shown=%d total=%d", locale, md.TitleClipped, md.Truncated, md.Shown, md.Total)
		}
		f := newPageFakeGitea(t, map[int][]pullRequest{})
		f.detail, f.comments = item, comments
		v, err := f.app("2026-12-29T12:00:00Z").page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, ShowMarkdown: true})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		sec := markdownSection(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 2 {
			t.Fatalf("%s title-clipped section = %+v", locale, sec)
		}
		notice := sec.Items[1].Text
		if notice != tx.markdownTitleTruncated || !strings.Contains(notice, "1800") || strings.Contains(notice, "2000") || strings.Contains(notice, "Showing") {
			t.Fatalf("%s title notice = %q", locale, notice)
		}
	}
	// A title at the 1800-character limit is not clipped and has no notice.
	item := pullRequest{ID: 42, Number: 42, Title: strings.Repeat("a", 1800), Body: "body", State: "open"}
	var comments []comment
	md := buildMarkdownBrief(item, comments, textsFor("en"), "")
	if md.TitleClipped || md.Truncated || md.Shown != md.Total {
		t.Fatalf("1800 title: titleClipped=%v truncated=%v shown=%d total=%d", md.TitleClipped, md.Truncated, md.Shown, md.Total)
	}
	f := newPageFakeGitea(t, map[int][]pullRequest{})
	f.detail, f.comments = item, comments
	v, err := f.app("2026-12-29T12:00:00Z").page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if sec := markdownSection(v, textsFor("en").markdownTitle); sec == nil || len(sec.Items) != 1 {
		t.Fatalf("1800 title section = %+v, want only code component", sec)
	}
}

func TestMarkdownBriefTitleAndLineTruncationNoticesCoexist(t *testing.T) {
	var desc strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&desc, "line %02d %s\n", i, strings.Repeat("x", 80))
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		item, comments := markdownPR(strings.Repeat("a", 1801), desc.String())
		md := buildMarkdownBrief(item, comments, tx, "")
		if !md.TitleClipped || !md.Truncated || md.Shown >= md.Total {
			t.Fatalf("%s both-truncated brief: titleClipped=%v truncated=%v shown=%d total=%d", locale, md.TitleClipped, md.Truncated, md.Shown, md.Total)
		}
		f := newPageFakeGitea(t, map[int][]pullRequest{})
		f.detail, f.comments = item, comments
		v, err := f.app("2026-12-29T12:00:00Z").page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, ShowMarkdown: true})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		sec := markdownSection(v, tx.markdownTitle)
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
		for _, banned := range []string{"all brief lines", "all lines", "全部包含", "所有行均已包含", "すべて含まれています", "すべての行"} {
			if strings.Contains(titleNotice, banned) {
				t.Fatalf("%s title notice keeps contradictory wording %q: %q", locale, banned, titleNotice)
			}
		}
	}
}

func TestMarkdownBriefRedactsSplitSecretsAndPreservesNewlines(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-gitea-token-abc123"
	split := token[:5] + "\u200b" + token[5:]
	item, comments := markdownPR("Title "+split, "First line "+split+"\nSecond https://user:secretpass@gitea.example.com/x\nThird", "Comment "+split)
	md := buildMarkdownBrief(item, comments, textsFor("en"), token)
	for _, leaked := range []string{token, split, "secretpass", "user:secretpass"} {
		if strings.Contains(md.Text, leaked) {
			t.Fatalf("brief leaked %q:\n%s", leaked, md.Text)
		}
	}
	if !strings.Contains(md.Text, "[REDACTED]") {
		t.Fatalf("brief missing redaction marker:\n%s", md.Text)
	}
	if !strings.Contains(md.Text, "First line [REDACTED]") || !strings.Contains(md.Text, "\nThird") || !strings.Contains(md.Text, "\nSecond https://[REDACTED]@gitea.example.com/x") {
		t.Fatalf("newlines or redaction wrong:\n%s", md.Text)
	}
}

func TestDetailComponentCountFitsItemsMost(t *testing.T) {
	var body strings.Builder
	for i := 1; i <= 400; i++ {
		fmt.Fprintf(&body, "- change %d\n", i)
	}
	var commentBodies []string
	for i := 1; i <= 200; i++ {
		commentBodies = append(commentBodies, fmt.Sprintf("comment %d\nsecond line", i))
	}
	item, comments := markdownPR("Many components", body.String(), commentBodies...)
	f := newPageFakeGitea(t, map[int][]pullRequest{})
	f.detail, f.comments = item, comments
	v, err := f.app("2026-12-29T12:00:00Z").page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	if n := viewItemCount(v); n > wire.ItemsMost {
		t.Fatalf("detail view has %d components, over wire.ItemsMost=%d", n, wire.ItemsMost)
	}
	if n := viewItemCount(v); n > maxViewItems+1 {
		t.Fatalf("detail view has %d components, over maxViewItems=%d", n, maxViewItems)
	}
}

func TestDetailSecretKeyResetsStateAndHashesComponentKeys(t *testing.T) {
	clearProxyEnv(t)
	secretToken := "42"
	pr := samplePR()
	pr.ID = 42
	pr.Number = 42
	pr.Title = "Secret number PR"
	pr.Body = "Body"
	pr.UpdatedAt = "2026-12-29T10:00:00Z"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token "+secretToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/repos/reading/notes/pulls":
			_ = json.NewEncoder(w).Encode([]pullRequest{pr})
		case "/api/v1/repos/reading/notes/pulls/42":
			_ = json.NewEncoder(w).Encode(pr)
		case "/api/v1/repos/reading/notes/issues/42/comments":
			_ = json.NewEncoder(w).Encode([]comment{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, secretToken), receipts: newWriteStore(""), now: focusTestNow}
	list, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Owner: "reading", Repo: "notes", Page: 1, Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(list); err != nil {
		t.Fatal(err)
	}
	rows := list.Sections[0].Items
	if len(rows) != 1 || !strings.HasPrefix(rows[0].Key, "pr-h-") || strings.Contains(rows[0].Key, "42") {
		t.Fatalf("secret component key not hashed: %+v", rows)
	}
	detail, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Owner: "reading", Repo: "notes", PRID: 42, Mode: "detail"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	if detail.State != "{}" {
		t.Fatalf("secret ID state = %q, want safe root {}", detail.State)
	}
	rawDetail, _ := json.Marshal(detail)
	if strings.Contains(string(rawDetail), secretToken) {
		t.Fatalf("secret ID leaked in detail view JSON: %s", rawDetail)
	}
	var buttons []wire.Component
	for _, item := range detail.Sections[0].Items {
		if item.Type == wire.ComponentButton {
			buttons = append(buttons, item)
		}
	}
	if len(buttons) != 1 || buttons[0].Action == nil || buttons[0].Action.ID != "back" {
		t.Fatalf("secret ID detail buttons = %+v, want only safe back", buttons)
	}
}

func TestPageAndMarkdownRenderConcurrentDeterministic(t *testing.T) {
	item, comments := markdownPR("Concurrent brief", "Line one\nLine two", "Comment one")
	f := newPageFakeGitea(t, map[int][]pullRequest{1: {listPR(42, "Concurrent brief", false)}})
	f.detail, f.comments = item, comments
	a := f.app("2026-12-29T12:00:00Z")
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	base, err := a.page(t.Context(), r, pageState{Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	want := allViewText(base)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := a.page(t.Context(), r, pageState{Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, ShowMarkdown: true})
			if err != nil {
				t.Errorf("render: %v", err)
				return
			}
			st := decodePageState(t, v.State)
			if st.Mode != "detail" || st.PRID != 42 || !st.ShowMarkdown || st.DraftID == "" {
				t.Errorf("concurrent state = %+v", st)
			}
			if got := allViewText(v); got != want {
				t.Errorf("concurrent render differs:\n%s\n---\n%s", got, want)
			}
		}()
	}
	wg.Wait()
}
