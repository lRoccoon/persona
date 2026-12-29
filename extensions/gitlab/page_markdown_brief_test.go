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

func briefDetailServer(t *testing.T, item mergeRequest, notes []note) *pageFocusServer {
	t.Helper()
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		return nil, ""
	})
	item.ProjectID = 17
	item.IID = 42
	if item.References.Full == "" {
		item.References.Full = "group/repo!42"
	}
	f.detail = item
	f.notes = notes
	return f
}

func briefRender(t *testing.T, a *app, locale string, version int, st pageState) *wire.View {
	t.Helper()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, st)
	if err != nil || v == nil {
		t.Fatalf("%s v%d detail render: %v", locale, version, err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("%s v%d detail CheckView: %v", locale, version, err)
	}
	return v
}

func TestMarkdownBriefToggleAndExportAcrossUIVersionsAndLocales(t *testing.T) {
	item := sampleMR()
	item.Draft = boolPtr(false)
	item.UpdatedAt = "2026-12-29T10:00:00Z"
	notes := []note{
		{ID: 1, Body: "Looks good\nShip it", Author: user{Name: "Reviewer", Username: "reviewer"}, CreatedAt: "2026-12-29T11:00:00Z"},
		{ID: 2, Body: "System note should stay out", System: true, Author: user{Name: "Bot", Username: "bot"}},
	}
	f := briefDetailServer(t, item, notes)
	a := f.app(focusTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			detail := briefRender(t, a, locale, version, pageState{Mode: "detail", Project: "17", IID: 42})
			btn := pfFindComponent(detail.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if btn == nil || btn.Title != tx.showMarkdown {
				t.Fatalf("%s v%d missing show markdown button: %+v", locale, version, btn)
			}
			toggled, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, State: detail.State, Action: "markdown"}})
			if err != nil || toggled.View == nil {
				t.Fatalf("%s v%d toggle: %v %+v", locale, version, err, toggled)
			}
			if err := wire.CheckView(toggled.View); err != nil {
				t.Fatalf("%s v%d toggled CheckView: %v", locale, version, err)
			}
			if st := pfDecodeState(t, toggled.View.State); !st.ShowMarkdown || st.Mode != "detail" {
				t.Fatalf("%s v%d toggled state = %+v", locale, version, st)
			}
			mdSec := pfSectionByTitle(toggled.View, tx.markdownTitle)
			if mdSec == nil || len(mdSec.Items) == 0 {
				t.Fatalf("%s v%d missing markdown section", locale, version)
			}
			comp := mdSec.Items[0]
			if version >= minCodeUIVersion {
				if comp.Type != wire.ComponentCode || comp.Language != "markdown" {
					t.Fatalf("%s v%d markdown component = %+v", locale, version, comp)
				}
			} else if comp.Type != wire.ComponentText || comp.Style != wire.TextStyleCode {
				t.Fatalf("%s v%d legacy markdown component = %+v", locale, version, comp)
			}
			text := comp.Text
			label := func(format string) string {
				if i := strings.Index(format, "%s"); i >= 0 {
					return format[:i]
				}
				return format
			}
			for _, want := range []string{
				"# group/repo!42",
				"Preserve reading context",
				label(tx.markdownStatus),
				label(tx.markdownDraft),
				label(tx.markdownBranches),
				"feature/reading",
				"main",
				label(tx.markdownAuthor),
				"Example Author",
				label(tx.markdownReviewers),
				"Example Reviewer",
				label(tx.markdownUpdated),
				"2026-12-29T10:00:00Z",
				tx.markdownDescription,
				"Keep notes with their source",
				tx.markdownComments,
				"Looks good",
				"Ship it",
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s v%d brief missing %q:\n%s", locale, version, want, text)
				}
			}
			if strings.Contains(text, "System note should stay out") {
				t.Fatalf("%s v%d brief included system note:\n%s", locale, version, text)
			}
			if utf8.RuneCountInString(text) > maxMarkdownRunes || len(text) > maxMarkdownBytes {
				t.Fatalf("%s v%d brief exceeds limit: runes=%d bytes=%d", locale, version, utf8.RuneCountInString(text), len(text))
			}
			// Toggle off again through the hide button.
			hide := pfFindComponent(toggled.View.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if hide == nil || hide.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide button = %+v", locale, version, hide)
			}
			hidden, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, State: toggled.View.State, Action: "markdown"}})
			if err != nil || hidden.View == nil {
				t.Fatalf("%s v%d hide: %v", locale, version, err)
			}
			if pfSectionByTitle(hidden.View, tx.markdownTitle) != nil {
				t.Fatalf("%s v%d markdown section still visible after hide", locale, version)
			}
			if st := pfDecodeState(t, hidden.View.State); st.ShowMarkdown {
				t.Fatalf("%s v%d hide kept ShowMarkdown", locale, version)
			}
		}
	}
}

func TestMarkdownBriefHiddenWhenNoContent(t *testing.T) {
	item := mergeRequest{
		ID:           1,
		Title:        "   \u200b",
		Description:  "\u202e\u2066",
		State:        "opened",
		SourceBranch: "feature/x",
		TargetBranch: "main",
	}
	item.References.Full = "group/repo!42"
	notes := []note{{ID: 1, Body: "   ", System: true}}
	f := briefDetailServer(t, item, notes)
	a := f.app(focusTestNow())
	for _, version := range []int{1, 6} {
		v := briefRender(t, a, "en", version, pageState{Mode: "detail", Project: "17", IID: 42, ShowMarkdown: true})
		if pfFindComponent(v.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
		}) != nil {
			t.Fatalf("v%d rendered markdown button without content", version)
		}
		if pfSectionByTitle(v, textsFor("en").markdownTitle) != nil {
			t.Fatalf("v%d rendered markdown section without content", version)
		}
		if st := pfDecodeState(t, v.State); st.ShowMarkdown {
			t.Fatalf("v%d state kept ShowMarkdown without content: %+v", version, st)
		}
	}
}

func TestBriefLineWriterSeparatorAndWholeLineLimits(t *testing.T) {
	var w briefLineWriter
	w.add("a")
	w.add("b")
	if w.b.String() != "a\nb" || w.shown != 2 || w.total != 2 || w.runes != 3 {
		t.Fatalf("writer basic = %q shown=%d total=%d runes=%d", w.b.String(), w.shown, w.total, w.runes)
	}
	// The first line takes the whole rune budget; a second line cannot fit because of the separator.
	w = briefLineWriter{}
	w.add(strings.Repeat("a", maxMarkdownRunes))
	w.add("b")
	if w.shown != 1 || w.total != 2 || !w.full || len(w.b.String()) != maxMarkdownRunes {
		t.Fatalf("exact rune limit writer: shown=%d total=%d full=%v len=%d", w.shown, w.total, w.full, len(w.b.String()))
	}
	// A multibyte line is rejected by the byte budget even when its rune count fits.
	w = briefLineWriter{}
	w.add(strings.Repeat("字", 700))
	if w.shown != 0 || w.total != 1 || !w.full || w.b.Len() != 0 {
		t.Fatalf("byte limit writer: shown=%d total=%d full=%v bytes=%d", w.shown, w.total, w.full, w.b.Len())
	}
	// addLines after full still counts every remaining line for the truncation notice.
	w.addLines("x\ny\nz")
	if w.total != 4 || w.shown != 0 {
		t.Fatalf("skipLines total=%d shown=%d", w.total, w.shown)
	}
	// The separator is only written after the first shown line, even when that line is empty.
	w = briefLineWriter{}
	w.add("")
	w.add("b")
	if w.b.String() != "\nb" || w.shown != 2 || w.runes != 2 || w.b.Len() != 2 {
		t.Fatalf("empty first line writer = %q shown=%d runes=%d bytes=%d", w.b.String(), w.shown, w.runes, w.b.Len())
	}
}

func TestMarkdownBriefTruncatesAtWholeLineBoundariesForRunesAndBytes(t *testing.T) {
	item := sampleMR()
	lines := make([]string, 400)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%03d-%s", i, strings.Repeat("字", 20))
	}
	item.Description = strings.Join(lines, "\n")
	notes := []note{{ID: 1, Body: "comment line", Author: user{Name: "Reviewer", Username: "reviewer"}}}
	f := briefDetailServer(t, item, notes)
	a := f.app(focusTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v := briefRender(t, a, locale, 6, pageState{Mode: "detail", Project: "17", IID: 42, ShowMarkdown: true})
		sec := pfSectionByTitle(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) < 2 {
			t.Fatalf("%s missing truncated brief notice: %+v", locale, sec)
		}
		text := sec.Items[0].Text
		if utf8.RuneCountInString(text) > maxMarkdownRunes || len(text) > maxMarkdownBytes {
			t.Fatalf("%s brief exceeds limits: runes=%d bytes=%d", locale, utf8.RuneCountInString(text), len(text))
		}
		md := buildMarkdownBrief(item, notes, tx, "")
		if !md.Truncated || md.Shown >= md.Total || md.Shown <= 0 {
			t.Fatalf("%s markdownBrief truncation = shown=%d total=%d truncated=%v", locale, md.Shown, md.Total, md.Truncated)
		}
		if sec.Items[1].Text != fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total) {
			t.Fatalf("%s truncation notice = %q, want %q", locale, sec.Items[1].Text, fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total))
		}
		// Every emitted description line is complete: no partial "line-NNN-" or cut "字" run.
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "line-") {
				if len([]rune(line)) != len([]rune(lines[0])) {
					t.Fatalf("%s partial description line emitted: %q", locale, line)
				}
			}
		}
	}
	// A single oversized line is skipped whole rather than cut mid-line.
	big := sampleMR()
	big.Description = strings.Repeat("a", 5000)
	md := buildMarkdownBrief(big, nil, textsFor("en"), "")
	if md.Text == "" || md.Shown <= 0 || !md.Truncated {
		t.Fatalf("oversized line brief = shown=%d total=%d truncated=%v text=%q", md.Shown, md.Total, md.Truncated, md.Text)
	}
	if strings.Contains(md.Text, strings.Repeat("a", 100)) {
		t.Fatalf("oversized line was emitted partially:\n%s", md.Text)
	}
}

func TestMarkdownBriefRedactsSplitSecretsAndPreservesNewlines(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")
	token := testToken
	split := token[:4] + "\u200b" + token[4:]
	item := sampleMR()
	item.Title = "Title " + token
	item.Description = "First line\nSecond line with " + split + " and " + token + "\nThird line"
	item.SourceBranch = "feature/" + token
	item.Author.Name = "Author " + token
	notes := []note{{ID: 1, Body: "Comment with " + token + "\nNext line", Author: user{Name: "Reviewer " + token, Username: "reviewer"}}}
	f := briefDetailServer(t, item, notes)
	a := f.app(focusTestNow())
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Project: "17", IID: 42, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	sec := pfSectionByTitle(v, textsFor("en").markdownTitle)
	if sec == nil {
		t.Fatal("missing markdown section")
	}
	text := sec.Items[0].Text
	for _, leak := range []string{token, split} {
		if strings.Contains(text, leak) {
			t.Fatalf("brief leaked %q:\n%s", leak, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("brief missing redaction marker:\n%s", text)
	}
	if !strings.Contains(text, "First line\nSecond line") || !strings.Contains(text, "\nThird line") {
		t.Fatalf("brief did not preserve description newlines:\n%s", text)
	}
	if !strings.Contains(text, "Next line") {
		t.Fatalf("brief did not keep comment continuation line:\n%s", text)
	}
}

func TestDetailComponentCountFitsItemsMost(t *testing.T) {
	item := sampleMR()
	item.Description = changelog(400)
	for i := range 100 {
		item.Reviewers = append(item.Reviewers, user{Name: fmt.Sprintf("Reviewer %d", i), Username: fmt.Sprintf("rev%d", i)})
	}
	notes := make([]note, 150)
	for i := range notes {
		notes[i] = note{ID: int64(i + 1), Body: fmt.Sprintf("Comment line %d", i), Author: user{Name: "Ann", Username: "ann"}}
	}
	v := detailViewWithToken(
		&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Project: "17", IID: 42, Mode: "detail", DraftID: "draft-1", ShowMarkdown: true},
		item, notes, testToken, "6",
	)
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("detailView with brief failed CheckView: %v", err)
	}
	if n := viewItemCount(v); n > wire.ItemsMost {
		t.Fatalf("detailView items=%d > ItemsMost %d", n, wire.ItemsMost)
	}
	if n := viewItemCount(v); n > maxViewMergeRequests {
		t.Fatalf("detailView items=%d > maxViewMergeRequests %d", n, maxViewMergeRequests)
	}
	if pfSectionByTitle(v, textsFor("en").markdownTitle) == nil {
		t.Fatal("markdown section missing from large detail view")
	}
}

func TestDetailSecretIDResetsStateAndOmitsMarkdownButton(t *testing.T) {
	token := "secretref"
	item := sampleMR()
	item.References.Full = "group/repo!" + token
	notes := []note{{ID: 1, Body: "Comment", Author: user{Name: "Reviewer", Username: "reviewer"}}}
	v := detailViewWithToken(
		&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "detail", Project: "17", IID: 42, DraftID: "draft-1", FocusFilter: "ready", ShowMarkdown: true},
		item, notes, token, "",
	)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if pfFindComponent(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	}) != nil {
		t.Fatal("markdown button mounted for secret-bearing reference")
	}
	if pfSectionByTitle(v, textsFor("en").markdownTitle) != nil {
		t.Fatal("markdown section mounted for secret-bearing reference")
	}
	if v.State != ext.EncodeState(pageState{}) {
		t.Fatalf("secret ID state was not reset: %q", v.State)
	}
	for _, sec := range v.Sections {
		for _, comp := range sec.Items {
			if strings.Contains(comp.Title+comp.Text+comp.Subtitle, token) {
				t.Fatalf("view leaked secret-bearing reference: %+v", comp)
			}
		}
	}
}

func TestDetailMarkdownRenderConcurrentDeterministic(t *testing.T) {
	item := sampleMR()
	item.Description = changelog(80)
	notes := []note{{ID: 1, Body: "Looks good", Author: user{Name: "Reviewer", Username: "reviewer"}}}
	f := briefDetailServer(t, item, notes)
	a := f.app(focusTestNow())
	render := func() string {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Project: "17", IID: 42, DraftID: "draft-1", ShowMarkdown: true})
		if err != nil || v == nil {
			return "error"
		}
		sec := pfSectionByTitle(v, textsFor("en").markdownTitle)
		if sec == nil || len(sec.Items) == 0 {
			return "missing"
		}
		return sec.Items[0].Text
	}
	want := render()
	var wg sync.WaitGroup
	results := make(chan string, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- render()
		}()
	}
	wg.Wait()
	close(results)
	for got := range results {
		if got != want {
			t.Fatalf("concurrent markdown render differs")
		}
	}
}

func TestMarkdownBriefTitleTruncationSeparateFromLineTruncation(t *testing.T) {
	longTitle := strings.Repeat("名", 700)
	single := mergeRequest{ID: 920, IID: 42, ProjectID: 17, Title: longTitle, State: "opened", SourceBranch: "a", TargetBranch: "b", UpdatedAt: "2026-12-29T10:00:00Z"}
	single.References.Full = "group/repo!42"
	dual := sampleMR()
	dual.Title = longTitle
	dual.UpdatedAt = "2026-12-29T10:00:00Z"
	lines := make([]string, 400)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%03d-%s", i, strings.Repeat("字", 20))
	}
	dual.Description = strings.Join(lines, "\n")

	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		if !strings.Contains(tx.markdownTitleTruncated, "1800") {
			t.Fatalf("%s title truncation notice does not state the 1800 limit: %q", locale, tx.markdownTitleTruncated)
		}
		// Single title truncation: lines are complete, so only the title notice appears.
		md := buildMarkdownBrief(single, nil, tx, "")
		if !md.TitleClipped || md.Truncated || md.Shown != md.Total || md.Shown <= 0 {
			t.Fatalf("%s single title truncation brief = %+v", locale, md)
		}
		f := briefDetailServer(t, single, nil)
		v := briefRender(t, f.app(focusTestNow()), locale, 6, pageState{Mode: "detail", Project: "17", IID: 42, ShowMarkdown: true})
		sec := pfSectionByTitle(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 2 {
			t.Fatalf("%s single title truncation section = %+v", locale, sec)
		}
		if sec.Items[1].Text != tx.markdownTitleTruncated {
			t.Fatalf("%s single title notice = %q, want %q", locale, sec.Items[1].Text, tx.markdownTitleTruncated)
		}
		if strings.Contains(sec.Items[1].Text, "%!") || strings.Contains(sec.Items[1].Text, "%s") || strings.Contains(sec.Items[1].Text, "%d") {
			t.Fatalf("%s title notice has raw placeholder: %q", locale, sec.Items[1].Text)
		}
		for _, item := range sec.Items {
			if strings.Contains(item.Text, fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)) {
				t.Fatalf("%s single title truncation falsely emitted line truncation notice: %q", locale, item.Text)
			}
		}

		// Dual truncation: both notices mount as separate components.
		mdDual := buildMarkdownBrief(dual, nil, tx, "")
		if !mdDual.TitleClipped || !mdDual.Truncated || mdDual.Shown >= mdDual.Total {
			t.Fatalf("%s dual truncation brief = %+v", locale, mdDual)
		}
		fd := briefDetailServer(t, dual, nil)
		vd := briefRender(t, fd.app(focusTestNow()), locale, 6, pageState{Mode: "detail", Project: "17", IID: 42, ShowMarkdown: true})
		secd := pfSectionByTitle(vd, tx.markdownTitle)
		if secd == nil || len(secd.Items) != 3 {
			t.Fatalf("%s dual truncation section = %+v", locale, secd)
		}
		if secd.Items[1].Text != fmt.Sprintf(tx.markdownTruncated, mdDual.Shown, mdDual.Total) {
			t.Fatalf("%s dual line notice = %q", locale, secd.Items[1].Text)
		}
		if secd.Items[2].Text != tx.markdownTitleTruncated {
			t.Fatalf("%s dual title notice = %q", locale, secd.Items[2].Text)
		}
	}
	// ASCII rune-count title boundary also clips separately.
	ascii := mergeRequest{ID: 921, IID: 43, ProjectID: 17, Title: strings.Repeat("a", 1801), State: "opened", SourceBranch: "a", TargetBranch: "b", UpdatedAt: "2026-12-29T10:00:00Z"}
	ascii.References.Full = "group/repo!43"
	mdASCII := buildMarkdownBrief(ascii, nil, textsFor("en"), "")
	if !mdASCII.TitleClipped || mdASCII.Truncated {
		t.Fatalf("ASCII title boundary brief = %+v", mdASCII)
	}
}

func TestMarkdownBriefDropsLinksWithCredentialsOrRedactionTraces(t *testing.T) {
	clearRedactProxyEnv(t)
	token := testToken
	safeURL := "https://gitlab.example.com/group/repo/-/merge_requests/42"
	cases := []struct {
		name string
		url  string
		want bool
	}{
		{"safe", safeURL, true},
		{"query token", "https://gitlab.example.com/mr/1?token=" + token, false},
		{"configured token in path", "https://gitlab.example.com/" + token + "/mr/1", false},
		{"userinfo", "https://user:pass@gitlab.example.com/mr/1", false},
		{"redaction trace", "https://gitlab.example.com/mr/[REDACTED]", false},
		{"lower redaction trace", "https://gitlab.example.com/mr/[redacted]", false},
		{"query secret key", "https://gitlab.example.com/mr/1?api_key=secret", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := sampleMR()
			item.WebURL = tc.url
			item.UpdatedAt = "2026-12-29T10:00:00Z"
			v := detailViewWithToken(
				&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
				pageState{Mode: "detail", Project: "17", IID: 42, DraftID: "draft-1"},
				item, nil, token,
			)
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			link := pfFindComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentLink })
			if tc.want {
				if link == nil || link.URL != tc.url {
					t.Fatalf("safe link missing: %+v", link)
				}
			} else {
				if link != nil {
					t.Fatalf("unsafe link rendered: %+v", link)
				}
				for _, sec := range v.Sections {
					for _, comp := range sec.Items {
						for _, field := range []string{comp.Title, comp.Text, comp.Subtitle, comp.URL} {
							if strings.Contains(field, "[REDACTED]") || strings.Contains(field, "user:pass@") || strings.Contains(field, token) {
								t.Fatalf("view leaked unsafe link field %q", field)
							}
						}
					}
				}
			}
			out := formatMRWithToken(item, true, token)
			if tc.want {
				if !strings.Contains(out, tc.url) {
					t.Fatalf("safe tool link missing:\n%s", out)
				}
			} else if strings.Contains(out, "https://") || strings.Contains(out, "[REDACTED]") {
				t.Fatalf("tool output rendered unsafe link:\n%s", out)
			}
		})
	}
	// Tool call path also drops the unsafe link.
	item := sampleMR()
	item.WebURL = "https://user:pass@gitlab.example.com/mr/1"
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) { return nil, "" })
	f.detail = item
	f.token = token
	a := &app{client: newClient(f.srv.URL, token), receipts: newWriteStore(""), now: focusTestNow}
	out, err := a.callTool(t.Context(), "gitlab_merge_request", json.RawMessage(`{"project":"17","iid":42}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "https://") || strings.Contains(out, "user:pass@") || strings.Contains(out, "[REDACTED]") {
		t.Fatalf("tool call output rendered unsafe link:\n%s", out)
	}
}

func TestDetailSecretIDOmitsWriteButtonsKeepsBack(t *testing.T) {
	token := "secretref"
	item := sampleMR()
	item.References.Full = "group/repo!" + token
	item.UpdatedAt = "2026-12-29T10:00:00Z"
	v := detailViewWithToken(
		&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "detail", Project: "17", IID: 42, DraftID: "draft-1", FocusFilter: "ready", ShowMarkdown: true},
		item, nil, token, "",
	)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	for _, sec := range v.Sections {
		for _, comp := range sec.Items {
			if comp.Type == wire.ComponentButton && comp.Action != nil {
				switch comp.Action.ID {
				case "approve", "unapprove", "comment", "markdown":
					t.Fatalf("button %q mounted for secret-bearing reference", comp.Action.ID)
				}
			}
		}
	}
	back := pfFindComponent(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "back"
	})
	if back == nil {
		t.Fatal("back button missing for secret-bearing reference")
	}
	if v.State != ext.EncodeState(pageState{}) {
		t.Fatalf("secret ID state = %q, want root", v.State)
	}

	// An ordinary reference keeps the write buttons.
	normal := detailViewWithToken(
		&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "detail", Project: "17", IID: 42, DraftID: "draft-1"},
		sampleMR(), nil, "unrelated-token", "",
	)
	for _, id := range []string{"approve", "unapprove", "comment", "back"} {
		if pfFindComponent(normal.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == id
		}) == nil {
			t.Fatalf("ordinary detail missing %q button", id)
		}
	}
}
