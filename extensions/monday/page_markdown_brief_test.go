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

func TestMarkdownBriefToggleAndExportAcrossUIVersionsAndLocales(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	items := focusPageItems(now)
	f := newFocusPageFake(t, now, map[string]itemsPage{"": {Items: items}}, items, sampleBoard())
	a := f.app(now)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			detail, err := a.page(t.Context(), r, pageState{Mode: "detail", BoardID: 7, BoardName: "Reading", ItemID: 1})
			if err != nil {
				t.Fatalf("%s v%d detail: %v", locale, version, err)
			}
			if err := wire.CheckView(detail); err != nil {
				t.Fatalf("%s v%d detail CheckView: %v", locale, version, err)
			}
			toggle := focusPageFind(detail.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if toggle == nil || toggle.Title != tx.showMarkdown {
				t.Fatalf("%s v%d markdown toggle = %+v, want %q", locale, version, toggle, tx.showMarkdown)
			}
			shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "markdown", State: detail.State}})
			if err != nil || shown.View == nil {
				t.Fatalf("%s v%d show markdown: %v %+v", locale, version, err, shown)
			}
			if err := wire.CheckView(shown.View); err != nil {
				t.Fatalf("%s v%d shown CheckView: %v", locale, version, err)
			}
			if st := decodePageState(t, shown.View.State); !st.ShowMarkdown || st.Mode != "detail" || st.ItemID != 1 {
				t.Fatalf("%s v%d state = %+v", locale, version, st)
			}
			sec := focusPageSection(shown.View, tx.markdownTitle)
			if sec == nil || len(sec.Items) < 1 {
				t.Fatalf("%s v%d missing markdown section: %+v", locale, version, shown.View.Sections)
			}
			mdText := sec.Items[0].Text
			for _, want := range []string{
				"Recent A",
				fmt.Sprintf(tx.markdownBoard, "Reading"),
				fmt.Sprintf(tx.markdownItemID, 1),
				fmt.Sprintf(tx.markdownCreated, tx.markdownNone),
				fmt.Sprintf(tx.markdownUpdated, "2026-12-29T11:00:00Z"),
				tx.markdownColumns,
				"To Do",
			} {
				if !strings.Contains(mdText, want) {
					t.Fatalf("%s v%d markdown brief missing %q:\n%s", locale, version, want, mdText)
				}
			}
			if utf8.RuneCountInString(mdText) > maxMarkdownRunes || len(mdText) > maxMarkdownBytes {
				t.Fatalf("%s v%d markdown brief exceeds 2000 limit: runes=%d bytes=%d", locale, version, utf8.RuneCountInString(mdText), len(mdText))
			}
			if version >= minCodeUIVersion {
				if sec.Items[0].Type != wire.ComponentCode || sec.Items[0].Language != "markdown" {
					t.Fatalf("%s v%d markdown component = %+v", locale, version, sec.Items[0])
				}
			} else if sec.Items[0].Type != wire.ComponentText || sec.Items[0].Style != wire.TextStyleCode {
				t.Fatalf("%s v%d markdown fallback = %+v", locale, version, sec.Items[0])
			}
			hideToggle := focusPageFind(shown.View.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if hideToggle == nil || hideToggle.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide toggle = %+v, want %q", locale, version, hideToggle, tx.hideMarkdown)
			}
			hidden, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "markdown", State: shown.View.State}})
			if err != nil || hidden.View == nil {
				t.Fatalf("%s v%d hide markdown: %v %+v", locale, version, err, hidden)
			}
			if focusPageSection(hidden.View, tx.markdownTitle) != nil {
				t.Fatalf("%s v%d markdown section stayed after hide", locale, version)
			}
		}
	}
}

func TestMarkdownBriefHiddenWhenNoContent(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	empty := item{ID: 9, Name: "", UpdatedAt: now.Format(time.RFC3339)}
	f := newFocusPageFake(t, now, map[string]itemsPage{"": {Items: []item{empty}}}, []item{empty}, sampleBoard())
	a := f.app(now)
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", BoardID: 7, BoardName: "Reading", ItemID: 9, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if toggle := focusPageFind(v.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }); toggle != nil {
		t.Fatalf("markdown toggle shown without content: %+v", toggle)
	}
	if focusPageSection(v, textsFor("en").markdownTitle) != nil {
		t.Fatal("markdown section shown without content")
	}
	if st := decodePageState(t, v.State); st.ShowMarkdown {
		t.Fatalf("ShowMarkdown stayed true without content: %+v", st)
	}
}

func TestMarkdownBriefTitleClippedSeparateFromLineTruncation(t *testing.T) {
	clearProxyEnv(t)
	boardInfo := board{ID: 7, Name: "Reading", Columns: []column{{ID: "status", Title: "Status", Type: "status"}}}
	tx := textsFor("en")
	t.Run("only title exceeds 1800 runes", func(t *testing.T) {
		it := item{ID: 42, Name: strings.Repeat("a", 1900), UpdatedAt: "2026-12-29T11:00:00Z", CreatedAt: "2026-12-28T11:00:00Z"}
		it.ColumnValues = []struct {
			ID    string `json:"id"`
			Text  string `json:"text"`
			Value string `json:"value"`
		}{{ID: "status", Text: "To Do", Value: `{"label":"To Do"}`}}
		md := buildMarkdownBrief(it, boardInfo, tx, "")
		if !md.TitleClipped || md.Truncated || md.Shown != md.Total {
			t.Fatalf("title-only clipping status wrong: %+v", md)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("brief exceeds limits: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		header := strings.SplitN(md.Text, "\n", 2)[0]
		if !strings.HasSuffix(header, "…") || len(header) > maxMarkdownTitleRunes+len("# Item #42: ") {
			t.Fatalf("title header not shortened at limit: %d %q", len(header), header)
		}
		v := detailViewWithToken(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", BoardID: 7, BoardName: "Reading", ItemID: 42, ShowMarkdown: true}, boardInfo, it, "")
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		sec := focusPageSection(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 2 {
			t.Fatalf("title-only markdown section = %+v", sec)
		}
		if !strings.Contains(sec.Items[1].Text, "1800") || strings.Contains(sec.Items[1].Text, "2000") {
			t.Fatalf("title notice wrong: %q", sec.Items[1].Text)
		}
		if focusPageFind(sec.Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentText && c.Text != tx.markdownTitleTruncated
		}) != nil {
			t.Fatalf("title-only brief also showed a line truncation notice: %+v", sec.Items)
		}
	})
	t.Run("title exceeds 1800 bytes in multibyte runes", func(t *testing.T) {
		it := item{ID: 43, Name: strings.Repeat("字", 700), UpdatedAt: "2026-12-29T11:00:00Z"}
		it.ColumnValues = []struct {
			ID    string `json:"id"`
			Text  string `json:"text"`
			Value string `json:"value"`
		}{{ID: "status", Text: "To Do", Value: `{"label":"To Do"}`}}
		if utf8.RuneCountInString(it.Name) > maxMarkdownTitleRunes {
			t.Fatal("test title should be within rune limit but over byte limit")
		}
		md := buildMarkdownBrief(it, boardInfo, tx, "")
		if !md.TitleClipped || md.Truncated {
			t.Fatalf("multibyte title clipping status wrong: %+v", md)
		}
		header := strings.SplitN(md.Text, "\n", 2)[0]
		titlePart := strings.TrimPrefix(header, "# Item #43: ")
		if len(titlePart) > maxMarkdownTitleBytes || utf8.RuneCountInString(titlePart) > maxMarkdownTitleRunes {
			t.Fatalf("clipped title exceeds byte limit: %d bytes", len(titlePart))
		}
	})
	t.Run("title and lines both truncated", func(t *testing.T) {
		it := item{ID: 44, Name: strings.Repeat("a", 1900), UpdatedAt: "2026-12-29T11:00:00Z"}
		for i := 0; i < 20; i++ {
			it.ColumnValues = append(it.ColumnValues, struct {
				ID    string `json:"id"`
				Text  string `json:"text"`
				Value string `json:"value"`
			}{ID: fmt.Sprintf("col%d", i), Text: strings.Repeat("x", 150)})
		}
		md := buildMarkdownBrief(it, boardInfo, tx, "")
		if !md.TitleClipped || !md.Truncated || md.Shown >= md.Total {
			t.Fatalf("combined truncation status wrong: %+v", md)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("brief exceeds limits: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		v := detailViewWithToken(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", BoardID: 7, BoardName: "Reading", ItemID: 44, ShowMarkdown: true}, boardInfo, it, "")
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		sec := focusPageSection(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 3 {
			t.Fatalf("combined markdown section = %+v", sec)
		}
		if !strings.Contains(sec.Items[1].Text, fmt.Sprintf("%d", md.Shown)) || !strings.Contains(sec.Items[1].Text, "2000") {
			t.Fatalf("line truncation notice wrong: %q", sec.Items[1].Text)
		}
		if !strings.Contains(sec.Items[2].Text, "1800") || !strings.Contains(sec.Items[2].Text, "1800-byte") {
			t.Fatalf("title truncation notice wrong: %q", sec.Items[2].Text)
		}
	})
}

func TestMarkdownTitleTruncatedCopyIsTrilingualAndNonContradictory(t *testing.T) {
	clearProxyEnv(t)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		lower := strings.ToLower(tx.markdownTitleTruncated)
		for _, forbidden := range []string{"all lines", "all the lines", "所有行", "全部行", "すべての行", "全文"} {
			if strings.Contains(lower, strings.ToLower(forbidden)) {
				t.Fatalf("%s markdownTitleTruncated contradicts line truncation: %q", locale, tx.markdownTitleTruncated)
			}
		}
		if !strings.Contains(tx.markdownTitleTruncated, "1800") {
			t.Fatalf("%s markdownTitleTruncated missing 1800 limit: %q", locale, tx.markdownTitleTruncated)
		}
	}
}

func TestMarkdownBriefWholeLineTruncationRunesAndBytes(t *testing.T) {
	clearProxyEnv(t)
	boardInfo := board{ID: 7, Name: "Reading", Columns: []column{{ID: "status", Title: "Status", Type: "status"}}}
	tx := textsFor("en")
	makeItem := func(text string, cols int) item {
		it := item{ID: 50, Name: "Title", UpdatedAt: "2026-12-29T11:00:00Z"}
		for i := 0; i < cols; i++ {
			it.ColumnValues = append(it.ColumnValues, struct {
				ID    string `json:"id"`
				Text  string `json:"text"`
				Value string `json:"value"`
			}{ID: fmt.Sprintf("col%d", i), Text: text})
		}
		return it
	}
	for name, tc := range map[string]struct {
		it   item
		text string
	}{
		"rune limit": {makeItem(strings.Repeat("字", 120), 40), strings.Repeat("字", 120)},
		"byte limit": {makeItem(strings.Repeat("é", 120), 40), strings.Repeat("é", 120)},
	} {
		t.Run(name, func(t *testing.T) {
			md := buildMarkdownBrief(tc.it, boardInfo, tx, "")
			if !md.Truncated || md.Shown >= md.Total {
				t.Fatalf("expected truncation: %+v", md)
			}
			if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
				t.Fatalf("brief exceeds limits: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
			}
			for _, line := range strings.Split(md.Text, "\n") {
				if strings.HasPrefix(line, "- col") && !strings.HasSuffix(line, tc.text) {
					t.Fatalf("line was cut mid-line: %q", line)
				}
			}
			if md.TitleClipped {
				t.Fatalf("short title flagged clipped: %+v", md)
			}
		})
	}
	t.Run("exact 2000 character boundary fits without truncation", func(t *testing.T) {
		it := item{ID: 51, Name: "Title", UpdatedAt: "2026-12-29T11:00:00Z"}
		// Build a single column line that makes the total exactly 2000 runes.
		base := buildMarkdownBrief(item{ID: 51, Name: "Title", UpdatedAt: "2026-12-29T11:00:00Z"}, boardInfo, tx, "")
		// base has no columns; adding a blank line, the column heading and one
		// column line must total exactly maxMarkdownRunes.
		linePrefix := "- col0: "
		fill := maxMarkdownRunes - utf8.RuneCountInString(base.Text) - 3 - utf8.RuneCountInString(tx.markdownColumns) - utf8.RuneCountInString(linePrefix)
		if fill < 1 {
			t.Skip("not enough budget")
		}
		it.ColumnValues = []struct {
			ID    string `json:"id"`
			Text  string `json:"text"`
			Value string `json:"value"`
		}{{ID: "col0", Text: strings.Repeat("x", fill)}}
		md := buildMarkdownBrief(it, boardInfo, tx, "")
		if md.Truncated {
			t.Fatalf("exact-boundary line reported truncated: %+v", md)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("exact-boundary brief exceeds limit: %d", utf8.RuneCountInString(md.Text))
		}
	})
}

func TestMarkdownBriefRedactsSecretsAndPreservesBoundaries(t *testing.T) {
	clearProxyEnv(t)
	token := testToken
	split := token[:6] + "\u200b" + token[6:]
	boardInfo := board{ID: 7, Name: "Board " + split, Columns: []column{{ID: "status", Title: "Status", Type: "status"}}}
	it := item{ID: 42, Name: "Title " + split, UpdatedAt: "2026-12-29T11:00:00Z", URL: "https://example.monday.com/boards/7?api_token=secret123"}
	it.ColumnValues = []struct {
		ID    string `json:"id"`
		Text  string `json:"text"`
		Value string `json:"value"`
	}{{ID: "status", Text: "Authorization: Bearer abc123456789", Value: `{"label":"Authorization: Bearer abc123456789"}`}}
	md := buildMarkdownBrief(it, boardInfo, textsFor("en"), token)
	if !md.HasContent || md.Text == "" {
		t.Fatalf("empty brief: %+v", md)
	}
	for _, leaked := range []string{token, split, "abc123456789", "secret123"} {
		if strings.Contains(md.Text, leaked) {
			t.Fatalf("brief leaked %q:\n%s", leaked, md.Text)
		}
	}
	if !strings.Contains(md.Text, "[REDACTED]") {
		t.Fatalf("brief missing redaction marker:\n%s", md.Text)
	}
	if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatalf("brief exceeds limits")
	}
}

func TestDetailViewWithManyColumnsAndMarkdownPassesCheckView(t *testing.T) {
	clearProxyEnv(t)
	it := sampleItem()
	for i := range 320 {
		it.ColumnValues = append(it.ColumnValues, struct {
			ID    string `json:"id"`
			Text  string `json:"text"`
			Value string `json:"value"`
		}{ID: fmt.Sprintf("col_%d", i), Text: fmt.Sprintf("value %d", i)})
	}
	v := detailViewWithToken(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", BoardID: 7, BoardName: "Reading", ItemID: 42, DraftID: "draft-cap", ShowMarkdown: true}, sampleBoard(), it, "")
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("detail view with markdown and many columns failed CheckView: %v", err)
	}
	if n := viewItemCount(v); n > wire.ItemsMost {
		t.Fatalf("detail view has %d components", n)
	}
}

func TestDetailMarkdownStateNearLimitKeepsShowMarkdown(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	items := focusPageItems(now)
	f := newFocusPageFake(t, now, map[string]itemsPage{"": {Items: items}}, items, sampleBoard())
	a := f.app(now)
	mdv, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", BoardID: 7, BoardName: strings.Repeat("N", wire.StateMost), ItemID: 1, ShowMarkdown: true})
	if err != nil {
		t.Fatalf("detail ShowMarkdown overflow: %v", err)
	}
	if err := wire.CheckView(mdv); err != nil {
		t.Fatalf("detail ShowMarkdown overflow CheckView: %v", err)
	}
	if len(mdv.State) > wire.StateMost {
		t.Fatalf("detail state exceeds StateMost: %d", len(mdv.State))
	}
	if st := decodePageState(t, mdv.State); !st.ShowMarkdown || st.Mode != "detail" || st.ItemID != 1 {
		t.Fatalf("detail state lost ShowMarkdown: %+v", st)
	}
	if focusPageSection(mdv, textsFor("en").markdownTitle) == nil {
		t.Fatal("detail view lost Markdown section after state degradation")
	}
}

func TestMarkdownTitleAndLineTruncationNoticesAreTrilingualAndPassCheckView(t *testing.T) {
	clearProxyEnv(t)
	boardInfo := board{ID: 7, Name: "Reading", Columns: []column{{ID: "status", Title: "Status", Type: "status"}}}
	titleOnly := item{ID: 42, Name: strings.Repeat("a", 1900), UpdatedAt: "2026-12-29T11:00:00Z"}
	titleOnly.ColumnValues = []struct {
		ID    string `json:"id"`
		Text  string `json:"text"`
		Value string `json:"value"`
	}{{ID: "status", Text: "To Do", Value: `{"label":"To Do"}`}}
	both := item{ID: 43, Name: strings.Repeat("a", 1900), UpdatedAt: "2026-12-29T11:00:00Z"}
	for i := 0; i < 20; i++ {
		both.ColumnValues = append(both.ColumnValues, struct {
			ID    string `json:"id"`
			Text  string `json:"text"`
			Value string `json:"value"`
		}{ID: fmt.Sprintf("col%d", i), Text: strings.Repeat("x", 150)})
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for name, it := range map[string]item{"title-only": titleOnly, "title-and-lines": both} {
			v := detailViewWithToken(&ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", BoardID: 7, BoardName: "Reading", ItemID: it.ID, ShowMarkdown: true}, boardInfo, it, "")
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s %s CheckView: %v", locale, name, err)
			}
			sec := focusPageSection(v, tx.markdownTitle)
			if sec == nil {
				t.Fatalf("%s %s missing markdown section", locale, name)
			}
			hasLineNotice := focusPageFind(sec.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
			}) != nil
			hasTitleNotice := focusPageFind(sec.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, "1800")
			}) != nil
			if !hasTitleNotice {
				t.Fatalf("%s %s missing title truncation notice: %+v", locale, name, sec.Items)
			}
			if name == "title-only" && hasLineNotice {
				t.Fatalf("%s title-only showed line truncation notice: %+v", locale, sec.Items)
			}
			if name == "title-and-lines" && !hasLineNotice {
				t.Fatalf("%s title-and-lines missing line truncation notice: %+v", locale, sec.Items)
			}
			if name == "title-only" && len(sec.Items) != 2 {
				t.Fatalf("%s title-only section items = %d, want 2", locale, len(sec.Items))
			}
			if name == "title-and-lines" && len(sec.Items) != 3 {
				t.Fatalf("%s title-and-lines section items = %d, want 3", locale, len(sec.Items))
			}
		}
	}
}

func TestDetailMarkdownBoundaryKeepsStateAndRenderingConsistent(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	items := focusPageItems(now)
	f := newFocusPageFake(t, now, map[string]itemsPage{"": {Items: items}}, items, sampleBoard())
	a := f.app(now)
	tx := textsFor("en")

	// A near-limit state with a huge BoardName still keeps ShowMarkdown by
	// dropping the presentation-only BoardName first; state and rendering agree.
	keep, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", BoardID: 7, BoardName: strings.Repeat("N", wire.StateMost), ItemID: 1, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(keep); err != nil {
		t.Fatal(err)
	}
	if len(keep.State) > wire.StateMost {
		t.Fatalf("keep state exceeds StateMost: %d", len(keep.State))
	}
	if st := decodePageState(t, keep.State); !st.ShowMarkdown {
		t.Fatalf("state dropped ShowMarkdown while brief was kept: %+v", st)
	}
	if focusPageSection(keep, tx.markdownTitle) == nil {
		t.Fatal("markdown section missing while state kept ShowMarkdown")
	}
	if toggle := focusPageFind(keep.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }); toggle == nil || toggle.Title != tx.hideMarkdown {
		t.Fatalf("toggle = %+v, want %q", toggle, tx.hideMarkdown)
	}

	// When even the bounded state has to cut ShowMarkdown, no brief section is
	// rendered and the toggle says Show, matching the md=false state.
	cut := detailViewWithToken(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", BoardID: 7, ItemID: 1, FocusFilter: strings.Repeat("x", wire.StateMost), ShowMarkdown: true}, sampleBoard(), sampleItem(), "")
	if err := wire.CheckView(cut); err != nil {
		t.Fatal(err)
	}
	if len(cut.State) > wire.StateMost {
		t.Fatalf("cut state exceeds StateMost: %d", len(cut.State))
	}
	if st := decodePageState(t, cut.State); st.ShowMarkdown {
		t.Fatalf("cut state kept ShowMarkdown: %+v", st)
	}
	if focusPageSection(cut, tx.markdownTitle) != nil {
		t.Fatal("markdown section rendered while state cut ShowMarkdown")
	}
	if toggle := focusPageFind(cut.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }); toggle == nil || toggle.Title != tx.showMarkdown {
		t.Fatalf("toggle = %+v, want %q", toggle, tx.showMarkdown)
	}
}
