package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newPageFakePinboard(t *testing.T, items bookmarkList) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("auth_token") != testToken || r.URL.Query().Get("format") != "json" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/posts/recent":
			_ = json.NewEncoder(w).Encode(items)
		case "/posts/all":
			if r.URL.Query().Get("start") == "0" {
				_ = json.NewEncoder(w).Encode(items)
			} else {
				_ = json.NewEncoder(w).Encode(bookmarkList{})
			}
		case "/tags/get":
			_ = json.NewEncoder(w).Encode(map[string]int{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func pageFilterItems() bookmarkList {
	return bookmarkList{
		{Href: "https://articles.example.com/1", Description: "Unread one", Extended: "note one", Tags: "reading", Time: "2026-11-10T10:00:00Z", Shared: "no", ToRead: "yes"},
		{Href: "https://articles.example.com/2", Description: "Read two", Extended: "", Tags: "news", Time: "2026-11-09T10:00:00Z", Shared: "yes", ToRead: "no"},
		{Href: "https://articles.example.com/3", Description: "Annotated three", Extended: "note three", Tags: "reading", Time: "2026-11-08T10:00:00Z", Shared: "no", ToRead: "no"},
		{Href: "https://articles.example.com/4", Description: "Unread four", Extended: "  ", Tags: "later", Time: "2026-11-07T10:00:00Z", Shared: "yes", ToRead: "yes"},
	}
}

func pageFilterApp(t *testing.T) *app {
	t.Helper()
	srv := newPageFakePinboard(t, pageFilterItems())
	return &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
}

func decodeStateForTest(t *testing.T, raw string) pageState {
	t.Helper()
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
	if err != nil {
		t.Fatalf("decode state %q: %v", raw, err)
	}
	return st
}

func findComp(items []wire.Component, pred func(wire.Component) bool) *wire.Component {
	for i := range items {
		if pred(items[i]) {
			return &items[i]
		}
	}
	return nil
}

func sectionByTitle(v *wire.View, title string) *wire.Section {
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

func rowKeysOf(sec wire.Section) []string {
	var keys []string
	for _, item := range sec.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func viewText(v *wire.View) string {
	if v == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(v.Title)
	for _, sec := range v.Sections {
		b.WriteString("\n" + sec.Title + "\n" + sec.Footer)
		for _, item := range sec.Items {
			b.WriteString("\n" + item.Title + "\n" + item.Subtitle + "\n" + item.Text + "\n" + item.Detail)
			for _, ch := range item.Choices {
				b.WriteString("\n" + ch.Title + "\n" + ch.Value)
			}
		}
	}
	return b.String()
}

func applyFocusFilterAction(t *testing.T, a *app, locale string, version int, base *wire.View, filter string) *wire.ActionResult {
	t.Helper()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, State: base.State}}
	if version < minSegmentedUIVersion {
		r.Action = focusFilterActionPrefix + filter
	} else {
		r.Action = "focus-filter"
		r.Values = map[string]string{"focus": filter}
	}
	res, err := a.action(t.Context(), r)
	if err != nil || res == nil || res.View == nil {
		t.Fatalf("%s v%d filter %s: err=%v res=%+v", locale, version, filter, err, res)
	}
	return res
}

func TestListFocusFilterControlsAcrossUIVersionsAndLocales(t *testing.T) {
	a := pageFilterApp(t)
	loadedWording := map[string]string{"en": "loaded bookmarks", "zh-Hans": "当前已加载书签", "ja": "読み込み済みブックマーク"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}})
			if err != nil {
				t.Fatalf("%s v%d list: %v", locale, version, err)
			}
			if err := wire.CheckView(base); err != nil {
				t.Fatalf("%s v%d list CheckView: %v", locale, version, err)
			}
			if keys := rowKeysOf(base.Sections[0]); strings.Join(keys, ",") != "bookmark-0-0,bookmark-0-1,bookmark-0-2,bookmark-0-3" {
				t.Fatalf("%s v%d rows = %v", locale, version, keys)
			}
			filter := sectionByTitle(base, tx.focusFilter)
			if filter == nil {
				t.Fatalf("%s v%d missing filter section", locale, version)
			}
			status := findComp(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if status == nil || !strings.Contains(status.Text, loadedWording[locale]) || !strings.Contains(status.Text, "4") {
				t.Fatalf("%s v%d filter status = %+v", locale, version, status)
			}
			seg := findComp(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version >= minSegmentedUIVersion {
				if seg == nil {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				if seg.Value != "all" || seg.Name != "focus" || len(seg.Choices) != 3 {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				for i, choice := range seg.Choices {
					want := []string{"all", "unread", "annotated"}[i]
					if choice.Value != want || len([]rune(choice.Title)) > maxSegmentedTitleRunes || strings.TrimSpace(choice.Title) == "" {
						t.Fatalf("%s v%d choice %d = %+v", locale, version, i, choice)
					}
				}
				if seg.Action == nil || seg.Action.ID != "focus-filter" {
					t.Fatalf("%s v%d segmented action = %+v", locale, version, seg.Action)
				}
			} else if seg != nil {
				t.Fatalf("%s v%d rendered segmented control", locale, version)
			}
			if version < minSegmentedUIVersion {
				for _, value := range []string{"all", "unread", "annotated"} {
					btn := findComp(filter.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.Values["focus"] == value
					})
					if btn == nil || btn.Action.ID != focusFilterActionPrefix+value {
						t.Fatalf("%s v%d missing button %s: %+v", locale, version, value, btn)
					}
				}
			}
			if findComp(filter.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-focus-filter"
			}) != nil {
				t.Fatalf("%s v%d clear button shown for all filter", locale, version)
			}

			unread := applyFocusFilterAction(t, a, locale, version, base, "unread")
			if err := wire.CheckView(unread.View); err != nil {
				t.Fatalf("%s v%d unread CheckView: %v", locale, version, err)
			}
			if keys := rowKeysOf(unread.View.Sections[0]); strings.Join(keys, ",") != "bookmark-0-0,bookmark-0-3" {
				t.Fatalf("%s v%d unread rows = %v", locale, version, keys)
			}
			if st := decodeStateForTest(t, unread.View.State); st.Focus != "unread" {
				t.Fatalf("%s v%d unread state = %+v", locale, version, st)
			}
			ff := sectionByTitle(unread.View, tx.focusFilter)
			fstatus := findComp(ff.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if fstatus == nil || !strings.Contains(fstatus.Text, tx.focusUnread) || !strings.Contains(fstatus.Text, "2") {
				t.Fatalf("%s v%d filtered status = %+v", locale, version, fstatus)
			}
			clear := findComp(ff.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-focus-filter"
			})
			if clear == nil || clear.Title != tx.clearFocusFilter {
				t.Fatalf("%s v%d missing clear-focus-filter button: %+v", locale, version, clear)
			}
			if version >= minSegmentedUIVersion {
				fseg := findComp(ff.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if fseg == nil || fseg.Value != "unread" {
					t.Fatalf("%s v%d segmented after filter = %+v", locale, version, fseg)
				}
			}

			annotated := applyFocusFilterAction(t, a, locale, version, base, "annotated")
			if err := wire.CheckView(annotated.View); err != nil {
				t.Fatalf("%s v%d annotated CheckView: %v", locale, version, err)
			}
			if keys := rowKeysOf(annotated.View.Sections[0]); strings.Join(keys, ",") != "bookmark-0-0,bookmark-0-2" {
				t.Fatalf("%s v%d annotated rows = %v", locale, version, keys)
			}

			cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, Action: "clear-focus-filter", State: annotated.View.State,
			}})
			if err != nil || cleared.View == nil {
				t.Fatalf("%s v%d clear: %v %+v", locale, version, err, cleared)
			}
			if err := wire.CheckView(cleared.View); err != nil {
				t.Fatalf("%s v%d clear CheckView: %v", locale, version, err)
			}
			if keys := rowKeysOf(cleared.View.Sections[0]); len(keys) != 4 {
				t.Fatalf("%s v%d cleared rows = %v", locale, version, keys)
			}
			if st := decodeStateForTest(t, cleared.View.State); st.Focus != "" {
				t.Fatalf("%s v%d cleared state = %+v", locale, version, st)
			}
		}
	}
}

func TestFocusFilterFallsBackToButtonsForLongTitles(t *testing.T) {
	tx := *textsFor("en")
	tx.focusAnnotated = "Needs a very long title"
	for _, version := range []int{2, 3, 4, 6} {
		sec := focusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: version}}, &tx, "", 4)
		if sec == nil {
			t.Fatalf("v%d nil filter section", version)
		}
		if findComp(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
			t.Fatalf("v%d rendered segmented with long titles", version)
		}
		for _, value := range []string{"all", "unread", "annotated"} {
			btn := findComp(sec.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.Values["focus"] == value
			})
			if btn == nil {
				t.Fatalf("v%d long-title buttons missing value %s", version, value)
			}
			wantID := "focus-filter"
			if version < minActionValuesUIVersion {
				wantID = focusFilterActionPrefix + value
			}
			if btn.Action.ID != wantID {
				t.Fatalf("v%d long-title button %s action = %q, want %q", version, value, btn.Action.ID, wantID)
			}
		}
	}
}

func TestListFocusFilterRejectsBadValuesAndModes(t *testing.T) {
	a := pageFilterApp(t)
	base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "focus-filter", State: base.State, Values: map[string]string{"focus": "today"},
	}}); err == nil {
		t.Fatal("focus-filter accepted unsupported today filter")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 3, Action: "focus-filter:later", State: base.State,
	}}); err == nil {
		t.Fatal("focus-filter accepted invalid colon suffix")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "focus-filter", State: ext.EncodeState(pageState{Mode: "detail", Href: "https://articles.example.com/1"}), Values: map[string]string{"focus": "unread"},
	}}); err == nil {
		t.Fatal("focus-filter accepted in detail mode")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "clear-focus-filter", State: ext.EncodeState(pageState{Mode: "detail", Href: "https://articles.example.com/1"}),
	}}); err == nil {
		t.Fatal("clear-focus-filter accepted in detail mode")
	}
}

func TestDetailCreateBackAndSearchPreserveFocusFilter(t *testing.T) {
	a := pageFilterApp(t)
	for _, version := range []int{1, 3, 6} {
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatalf("v%d base: %v", version, err)
		}
		filtered := applyFocusFilterAction(t, a, "en", version, base, "unread")
		row := filtered.View.Sections[0].Items[0]
		if row.Type != wire.ComponentRow || row.Action == nil {
			t.Fatalf("v%d row action missing: %+v", version, row)
		}
		detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: filtered.View.State, Action: row.Action.ID, Values: row.Action.Values,
		}})
		if err != nil || detail.View == nil {
			t.Fatalf("v%d detail: %v %+v", version, err, detail)
		}
		if err := wire.CheckView(detail.View); err != nil {
			t.Fatalf("v%d detail CheckView: %v", version, err)
		}
		dst := decodeStateForTest(t, detail.View.State)
		if dst.Mode != "detail" || dst.Focus != "unread" || (dst.Href != "https://articles.example.com/1" && dst.URL != "https://articles.example.com/1") {
			t.Fatalf("v%d detail state = %+v", version, dst)
		}
		back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: detail.View.State, Action: "back",
		}})
		if err != nil || back.View == nil {
			t.Fatalf("v%d back: %v %+v", version, err, back)
		}
		if keys := rowKeysOf(back.View.Sections[0]); strings.Join(keys, ",") != "bookmark-0-0,bookmark-0-3" {
			t.Fatalf("v%d back rows = %v", version, keys)
		}
		if st := decodeStateForTest(t, back.View.State); st.Focus != "unread" {
			t.Fatalf("v%d back state = %+v", version, st)
		}

		var createBtn *wire.Component
		for i := range back.View.Sections {
			if c := findComp(back.View.Sections[i].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "create"
			}); c != nil {
				createBtn = c
				break
			}
		}
		if createBtn == nil || createBtn.Action.Push == nil {
			t.Fatalf("v%d create push missing: %+v", version, createBtn)
		}
		pst := decodeStateForTest(t, createBtn.Action.Push.State)
		if pst.Mode != "create" || pst.DraftID == "" || pst.Focus != "unread" {
			t.Fatalf("v%d create push state = %+v", version, pst)
		}
		createView, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: createBtn.Action.Push.State,
		}})
		if err != nil || createView == nil {
			t.Fatalf("v%d create render: %v", version, err)
		}
		if err := wire.CheckView(createView); err != nil {
			t.Fatalf("v%d create CheckView: %v", version, err)
		}
		if st := decodeStateForTest(t, createView.State); st.Mode != "create" || st.Focus != "unread" {
			t.Fatalf("v%d create state = %+v", version, st)
		}
		backFromCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: createView.State, Action: "back",
		}})
		if err != nil || backFromCreate.View == nil {
			t.Fatalf("v%d back from create: %v", version, err)
		}
		if keys := rowKeysOf(backFromCreate.View.Sections[0]); strings.Join(keys, ",") != "bookmark-0-0,bookmark-0-3" {
			t.Fatalf("v%d back from create rows = %v", version, keys)
		}

		created, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: filtered.View.State, Action: "create",
		}})
		if err != nil || created.View == nil {
			t.Fatalf("v%d create action: %v %+v", version, err, created)
		}
		if st := decodeStateForTest(t, created.View.State); st.Mode != "create" || st.Focus != "unread" || st.DraftID == "" {
			t.Fatalf("v%d create action state = %+v", version, st)
		}

		searched, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: filtered.View.State, Action: "search", Values: map[string]string{"q": "reading"},
		}})
		if err != nil || searched.View == nil {
			t.Fatalf("v%d search: %v %+v", version, err, searched)
		}
		if st := decodeStateForTest(t, searched.View.State); st.Focus != "unread" || st.Tags != "reading" {
			t.Fatalf("v%d search state = %+v", version, st)
		}
	}
	for _, bad := range []string{
		`{"f":"today"}`,
		`{"x":true}`,
		`{"m":"create","d":"d1","x":true}`,
		`{"m":"detail"}`,
		`{"m":"detail","h":"..","f":"unread"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: bad}}); err == nil {
			t.Fatalf("readState accepted invalid state %s", bad)
		}
	}
	if st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"detail","h":"https://articles.example.com/1","f":"unread","x":true}`}}); err != nil || st.Focus != "unread" || !st.ShowMarkdown {
		t.Fatalf("readState rejected valid detail state: %+v %v", st, err)
	}
}

func TestListDetailActionColonSuffixBeforeUIVersion4(t *testing.T) {
	a := pageFilterApp(t)
	for _, version := range []int{1, 3} {
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatalf("v%d base: %v", version, err)
		}
		row := base.Sections[0].Items[1]
		if row.Type != wire.ComponentRow || row.Action == nil {
			t.Fatalf("v%d row action missing: %+v", version, row)
		}
		want := "https://articles.example.com/2"
		if row.Action.ID != detailActionPrefix+want || row.Action.Values["id"] != want {
			t.Fatalf("v%d detail action = %+v", version, row.Action)
		}
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: base.State, Action: row.Action.ID, Values: row.Action.Values,
		}})
		if err != nil || res.View == nil {
			t.Fatalf("v%d prefixed detail: %v %+v", version, err, res)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("v%d prefixed detail CheckView: %v", version, err)
		}
		if st := decodeStateForTest(t, res.View.State); st.Mode != "detail" {
			t.Fatalf("v%d prefixed detail state = %+v", version, st)
		}
	}
	v6, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	if act := v6.Sections[0].Items[1].Action; act == nil || act.ID != "detail" || act.Values["id"] != "https://articles.example.com/2" {
		t.Fatalf("v6 detail action = %+v", act)
	}
	base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"detail:", "detail:..", "detail:not a url", "detail:http://articles.example.com/2", "detail:javascript:alert(1)"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 3, State: base.State, Action: bad,
		}}); err == nil {
			t.Fatalf("prefixed detail accepted invalid href %q", bad)
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 3, State: ext.EncodeState(pageState{Mode: "detail", Href: "https://articles.example.com/1"}), Action: "detail:https://articles.example.com/2",
	}}); err == nil {
		t.Fatal("prefixed detail accepted in detail mode")
	}
	longHref := "https://articles.example.com/" + strings.Repeat("a", 130)
	if act := detailRowAction(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 3}}, longHref); act.ID != "detail" {
		t.Fatalf("overlong prefixed detail action = %+v", act)
	}
	if act := detailRowAction(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 3}}, "https://articles.example.com/1"); act.ID != "detail:https://articles.example.com/1" {
		t.Fatalf("short prefixed detail action = %+v", act)
	}
}

func TestListFilterEmptyWordingAndNoFalseTruncation(t *testing.T) {
	items := bookmarkList{{Href: "https://articles.example.com/1", Description: "Old one", Tags: "reading", Time: "2026-11-10T10:00:00Z", ToRead: "no"}}
	srv := newPageFakePinboard(t, items)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, State: ext.EncodeState(pageState{Focus: "unread"})}})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		empty := findComp(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noFocusMatches {
			t.Fatalf("%s empty = %+v, want %q", locale, empty, tx.noFocusMatches)
		}
		if strings.Contains(viewText(v), tx.truncated) || strings.Contains(viewText(v), "Only the first") {
			t.Fatalf("%s filter falsely reported truncation:\n%s", locale, viewText(v))
		}
	}
	// Empty filtered result on a full archive page still discloses more pages.
	full := focusBookmarks("f", 50)
	for i := range full {
		full[i].ToRead = "no"
		full[i].Extended = ""
	}
	srv2 := newPageFakePinboard(t, full)
	a2 := &app{client: newClient(srv2.URL, testToken), receipts: newWriteStore("")}
	v, err := a2.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "archive", Focus: "unread"})}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	tx := textsFor("en")
	if findComp(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, tx.noFocusMatchesMorePages)
	}) == nil {
		t.Fatalf("missing more-pages wording: %+v", v.Sections[0].Items)
	}
	if v.Sections[0].More == nil {
		t.Fatal("missing More with next archive page")
	}
	_ = fmt.Sprint()
}
