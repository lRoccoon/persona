package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var pageItemByIDRe = regexp.MustCompile(`items\(ids: \[(\d+)\]\)`)

type focusPageFake struct {
	srv     *httptest.Server
	mu      sync.Mutex
	queries []string
	items   map[int64]item
	pages   map[string]itemsPage
	board   board
}

func newFocusPageFake(t *testing.T, now time.Time, pages map[string]itemsPage, items []item, boardInfo board) *focusPageFake {
	t.Helper()
	f := &focusPageFake{items: map[int64]item{}, pages: pages, board: boardInfo}
	for _, it := range items {
		f.items[it.ID] = it
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var in struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.queries = append(f.queries, in.Query)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case pageItemByIDRe.MatchString(in.Query):
			m := pageItemByIDRe.FindStringSubmatch(in.Query)
			var id int64
			_, _ = fmt.Sscanf(m[1], "%d", &id)
			it, ok := f.items[id]
			if !ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": []any{}}})
				return
			}
			fields := map[string]any{}
			raw, _ := json.Marshal(it)
			_ = json.Unmarshal(raw, &fields)
			fields["id"] = m[1]
			fields["board"] = map[string]string{"id": "7"}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": []map[string]any{fields}}})
		case strings.Contains(in.Query, "items_page"):
			cursor := ""
			if m := focusCursorRe.FindStringSubmatch(in.Query); m != nil {
				cursor = m[1]
			}
			page, ok := f.pages[cursor]
			if !ok {
				page = itemsPage{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"boards": []map[string]any{{"items_page": page}}}})
		case strings.Contains(in.Query, "boards(limit:"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": boardPage{Boards: []board{f.board}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": boardPage{Boards: []board{f.board}}})
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *focusPageFake) app(now time.Time) *app {
	a := &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
	if !now.IsZero() {
		a.now = func() time.Time { return now }
	}
	return a
}

func focusPageNow() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

func focusPageItems(now time.Time) []item {
	return []item{
		focusItem(1, "Recent A", now.Add(-time.Hour).Format(time.RFC3339Nano), "", focusColumn("status", "To Do")),
		focusItem(2, "Stale B", now.Add(-10*24*time.Hour).Format(time.RFC3339Nano), "", focusColumn("status", "Done")),
		focusItem(3, "Fallback C", "invalid-time", now.Add(-2*24*time.Hour).Format(time.RFC3339Nano), focusColumn("status", "In Progress")),
		focusItem(4, "No time D", "", "", focusColumn("status", "Done")),
		focusItem(5, "Page two E", now.Add(-30*time.Minute).Format(time.RFC3339Nano), "", focusColumn("status", "To Do")),
	}
}

func focusPageFakeDefault(t *testing.T, now time.Time) *focusPageFake {
	items := focusPageItems(now)
	boardInfo := board{ID: 7, Name: "Reading", URL: "https://example.monday.com/boards/7", Columns: []column{{ID: "status", Title: "Status", Type: "status", SettingsStr: `{"labels":{"0":"To Do","1":"In Progress","2":"Done"}}`}}}
	pages := map[string]itemsPage{
		"":   {Cursor: "c1", Items: items[:4]},
		"c1": {Items: items[4:]},
	}
	return newFocusPageFake(t, now, pages, items, boardInfo)
}

func focusPageSection(v *wire.View, title string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func focusPageFind(items []wire.Component, match func(wire.Component) bool) *wire.Component {
	for i := range items {
		if match(items[i]) {
			return &items[i]
		}
	}
	return nil
}

func focusPageRows(section *wire.Section) []string {
	if section == nil {
		return nil
	}
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Title)
		}
	}
	return keys
}

func focusPageAllText(v *wire.View) string {
	var b strings.Builder
	b.WriteString(v.Title)
	for _, section := range v.Sections {
		b.WriteString("\n" + section.Title + "\n" + section.Footer)
		for _, item := range section.Items {
			b.WriteString("\n" + item.Title + "\n" + item.Subtitle + "\n" + item.Text + "\n" + item.Detail + "\n" + item.Label + "\n" + item.Value)
			for _, choice := range item.Choices {
				b.WriteString("\n" + choice.Title + "\n" + choice.Value)
			}
		}
	}
	return b.String()
}

func decodePageState(t *testing.T, raw string) pageState {
	t.Helper()
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&st); err != nil {
		t.Fatalf("decode state %q: %v", raw, err)
	}
	return st
}

func TestFocusFilterControlsAcrossUIVersionsAndLocales(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	f := focusPageFakeDefault(t, now)
	a := f.app(now)
	loadedWording := map[string]string{"en": "loaded items", "zh-Hans": "当前已加载工作项", "ja": "読み込み済み項目"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			v, err := a.page(t.Context(), r, pageState{Mode: "items", BoardID: 7, BoardName: "Reading"})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			filter := focusPageSection(v, tx.focusFilter)
			if filter == nil {
				t.Fatalf("%s v%d missing focus filter section", locale, version)
			}
			status := focusPageFind(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			wantStatus := fmt.Sprintf(tx.activeFocusFilter, tx.focusAll, 4)
			if status == nil || status.Text != wantStatus || !strings.Contains(status.Text, loadedWording[locale]) {
				t.Fatalf("%s v%d active filter status = %+v, want %q", locale, version, status, wantStatus)
			}
			seg := focusPageFind(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version >= 2 {
				if seg == nil || seg.Name != "focus" || seg.Value != "all" || seg.Action == nil || seg.Action.ID != "focus-filter" || len(seg.Choices) != 3 {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				if seg.Choices[0].Value != "all" || seg.Choices[1].Value != "recent" || seg.Choices[2].Value != "stale" {
					t.Fatalf("%s v%d segmented choices = %+v", locale, version, seg.Choices)
				}
				for _, choice := range seg.Choices {
					if utf8.RuneCountInString(choice.Title) > maxSegmentedTitleRunes {
						t.Fatalf("%s v%d choice title too long: %+v", locale, version, choice)
					}
				}
			} else {
				if seg != nil {
					t.Fatalf("%s v%d v1 should not have segmented", locale, version)
				}
				for _, value := range []string{"all", "recent", "stale"} {
					btn := focusPageFind(filter.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "focus-filter:"+value
					})
					if btn == nil || btn.Action.Values["focus"] != value {
						t.Fatalf("%s v%d missing button focus-filter:%s in %+v", locale, version, value, filter.Items)
					}
				}
			}
			if clear := focusPageFind(filter.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-focus-filter" }); clear != nil {
				t.Fatalf("%s v%d clear button shown for all filter", locale, version)
			}
			rows := v.Sections[0]
			if got := focusPageRows(&rows); len(got) != 4 {
				t.Fatalf("%s v%d rows = %v", locale, version, got)
			}
			first := rows.Items[0]
			if version < 4 {
				if first.Action == nil || first.Action.ID != "detail:1" {
					t.Fatalf("%s v%d row action = %+v", locale, version, first.Action)
				}
			} else if first.Action == nil || first.Action.ID != "detail" || first.Action.Values["id"] != "1" {
				t.Fatalf("%s v%d row action = %+v", locale, version, first.Action)
			}
		}
	}
	custom := *textsFor("en")
	custom.focusStale = "Very long stale label"
	for _, version := range []int{1, 3, 6} {
		sec := focusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: version}}, &custom, "recent", 2)
		if sec == nil {
			t.Fatal("custom filter section missing")
		}
		if focusPageFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
			t.Fatalf("v%d long titles should fall back to buttons", version)
		}
		wantID := "focus-filter"
		if version < 4 {
			wantID = "focus-filter:all"
		}
		allBtn := focusPageFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentButton && c.Title == custom.focusAll })
		if allBtn == nil || allBtn.Action == nil || allBtn.Action.ID != wantID {
			t.Fatalf("v%d all button = %+v, want id %s", version, allBtn, wantID)
		}
		clear := focusPageFind(sec.Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Title == custom.clearFocusFilter
		})
		if clear == nil || clear.Action == nil || clear.Action.ID != "clear-focus-filter" {
			t.Fatalf("v%d clear button = %+v", version, clear)
		}
		if err := wire.CheckView(&wire.View{Sections: []wire.Section{*sec}}); err != nil {
			t.Fatalf("v%d fallback CheckView: %v", version, err)
		}
	}
}

func TestFocusFilterSelectsLoadedItemsAndClearAction(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	f := focusPageFakeDefault(t, now)
	a := f.app(now)
	tx := textsFor("en")
	base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", BoardID: 7, BoardName: "Reading"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: base.State, Values: map[string]string{"focus": "recent"}}})
	if err != nil || result.View == nil {
		t.Fatalf("select recent: %v %+v", err, result)
	}
	if err := wire.CheckView(result.View); err != nil {
		t.Fatal(err)
	}
	if st := decodePageState(t, result.View.State); st.FocusFilter != "recent" {
		t.Fatalf("state focus filter = %+v", st)
	}
	filter := focusPageSection(result.View, tx.focusFilter)
	status := focusPageFind(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
	if status == nil || status.Text != fmt.Sprintf(tx.activeFocusFilter, tx.focusRecent, 2) {
		t.Fatalf("active status = %+v", status)
	}
	seg := focusPageFind(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "recent" {
		t.Fatalf("segmented = %+v", seg)
	}
	clear := focusPageFind(filter.Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-focus-filter"
	})
	if clear == nil {
		t.Fatalf("missing dedicated clear-focus-filter button: %+v", filter.Items)
	}
	if rows := focusPageRows(&result.View.Sections[0]); len(rows) != 2 || rows[0] != "Recent A" || rows[1] != "Fallback C" {
		t.Fatalf("recent rows = %v", rows)
	}

	stale, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: result.View.State, Values: map[string]string{"focus": "stale"}}})
	if err != nil || stale.View == nil {
		t.Fatalf("select stale: %v %+v", err, stale)
	}
	if rows := focusPageRows(&stale.View.Sections[0]); len(rows) != 2 || rows[0] != "Stale B" || rows[1] != "No time D" {
		t.Fatalf("stale rows = %v", rows)
	}
	cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "clear-focus-filter", State: stale.View.State}})
	if err != nil || cleared.View == nil {
		t.Fatalf("clear: %v %+v", err, cleared)
	}
	if st := decodePageState(t, cleared.View.State); st.FocusFilter != "" {
		t.Fatalf("state after clear = %+v", st)
	}
	if rows := focusPageRows(&cleared.View.Sections[0]); len(rows) != 4 {
		t.Fatalf("rows after clear = %v", rows)
	}
	if clear := focusPageFind(focusPageSection(cleared.View, tx.focusFilter).Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-focus-filter" }); clear != nil {
		t.Fatal("clear button remained after clearing")
	}
	for _, value := range []string{"all", ""} {
		allResult, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: stale.View.State, Values: map[string]string{"focus": value}}})
		if err != nil || allResult.View == nil || decodePageState(t, allResult.View.State).FocusFilter != "" {
			t.Fatalf("select %q via focus-filter: %v %+v", value, err, allResult)
		}
	}

	baseV3, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{Mode: "items", BoardID: 7, BoardName: "Reading"})
	if err != nil {
		t.Fatal(err)
	}
	v3, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "focus-filter:stale", State: baseV3.State}})
	if err != nil || v3.View == nil {
		t.Fatalf("v3 colon focus filter: %v %+v", err, v3)
	}
	if err := wire.CheckView(v3.View); err != nil {
		t.Fatal(err)
	}
	if rows := focusPageRows(&v3.View.Sections[0]); len(rows) != 2 || rows[0] != "Stale B" || rows[1] != "No time D" {
		t.Fatalf("v3 stale rows = %v", rows)
	}
	for _, bad := range []string{"focus-filter:today", "focus-filter:", "focus-filter:all:extra", "focus-filter:bogus"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: bad, State: baseV3.State}}); err == nil {
			t.Fatalf("accepted invalid action %q", bad)
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: base.State, Values: map[string]string{"focus": "today"}}}); err == nil {
		t.Fatal("accepted today page filter")
	}
	for _, bad := range []string{"detail:", "detail:0", "detail:-1", "detail:abc", "detail:01", "detail:1.5", "detail: 1", "detail:99999999999999999999"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: bad, State: baseV3.State}}); err == nil {
			t.Fatalf("accepted invalid action %q", bad)
		}
	}
}

func TestFocusFilterPreservedAcrossDetailCreateEditAndReset(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	f := focusPageFakeDefault(t, now)
	a := f.app(now)
	for _, version := range []int{3, 6} {
		base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{Mode: "items", BoardID: 7, BoardName: "Reading"})
		if err != nil {
			t.Fatal(err)
		}
		filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "focus-filter:stale", State: base.State}})
		if err != nil || filtered.View == nil {
			t.Fatalf("v%d filter: %v", version, err)
		}
		detailAction := "detail:2"
		values := map[string]string{"id": "2"}
		if version >= 4 {
			detailAction = "detail"
		} else {
			values = nil
		}
		detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: detailAction, State: filtered.View.State, Values: values}})
		if err != nil || detail.View == nil {
			t.Fatalf("v%d detail: %v %+v", version, err, detail)
		}
		if err := wire.CheckView(detail.View); err != nil {
			t.Fatalf("v%d detail CheckView: %v", version, err)
		}
		dst := decodePageState(t, detail.View.State)
		if dst.Mode != "detail" || dst.ItemID != 2 || dst.FocusFilter != "stale" {
			t.Fatalf("v%d detail state = %+v", version, dst)
		}
		back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "back", State: detail.View.State}})
		if err != nil || back.View == nil {
			t.Fatalf("v%d back: %v %+v", version, err, back)
		}
		if err := wire.CheckView(back.View); err != nil {
			t.Fatalf("v%d back CheckView: %v", version, err)
		}
		bst := decodePageState(t, back.View.State)
		if bst.Mode != "items" || bst.FocusFilter != "stale" {
			t.Fatalf("v%d state after back = %+v", version, bst)
		}
		if rows := focusPageRows(&back.View.Sections[0]); len(rows) != 2 || rows[0] != "Stale B" {
			t.Fatalf("v%d rows after back = %v", version, rows)
		}
		create, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "create", State: filtered.View.State}})
		if err != nil || create.View == nil {
			t.Fatalf("v%d create: %v %+v", version, err, create)
		}
		if err := wire.CheckView(create.View); err != nil {
			t.Fatalf("v%d create CheckView: %v", version, err)
		}
		cst := decodePageState(t, create.View.State)
		if cst.Mode != "create" || cst.FocusFilter != "stale" {
			t.Fatalf("v%d create state = %+v", version, cst)
		}
		backCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "back", State: create.View.State}})
		if err != nil || backCreate.View == nil {
			t.Fatalf("v%d back from create: %v %+v", version, err, backCreate)
		}
		if rows := focusPageRows(&backCreate.View.Sections[0]); len(rows) != 2 || rows[0] != "Stale B" {
			t.Fatalf("v%d rows after create back = %v", version, rows)
		}
		review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "review-create", State: create.View.State, Values: map[string]string{"name": "Draft item"}}})
		if err != nil || review.View == nil {
			t.Fatalf("v%d review-create: %v %+v", version, err, review)
		}
		if rst := decodePageState(t, review.View.State); rst.FocusFilter != "stale" || rst.Mode != "review-create" {
			t.Fatalf("v%d review-create state = %+v", version, rst)
		}
		backToForm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "create", State: review.View.State}})
		if err != nil || backToForm.View == nil {
			t.Fatalf("v%d review back to form: %v %+v", version, err, backToForm)
		}
		if fst := decodePageState(t, backToForm.View.State); fst.Mode != "create" || fst.FocusFilter != "stale" {
			t.Fatalf("v%d form state = %+v", version, fst)
		}
		edit, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "edit", State: detail.View.State}})
		if err != nil || edit.View == nil {
			t.Fatalf("v%d edit: %v %+v", version, err, edit)
		}
		if est := decodePageState(t, edit.View.State); est.Mode != "edit" || est.FocusFilter != "stale" {
			t.Fatalf("v%d edit state = %+v", version, est)
		}
		backEdit, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "back", State: edit.View.State}})
		if err != nil || backEdit.View == nil {
			t.Fatalf("v%d back from edit: %v %+v", version, err, backEdit)
		}
		if rows := focusPageRows(&backEdit.View.Sections[0]); len(rows) != 2 || rows[0] != "Stale B" {
			t.Fatalf("v%d rows after edit back = %v", version, rows)
		}
		// Switching board or returning to the board list resets the focus filter.
		boards, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "boards", State: filtered.View.State}})
		if err != nil || boards.View == nil {
			t.Fatalf("v%d boards: %v %+v", version, err, boards)
		}
		if st := decodePageState(t, boards.View.State); st.FocusFilter != "" || st.Mode != "" {
			t.Fatalf("v%d boards state kept focus: %+v", version, st)
		}
		switched, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "board", State: filtered.View.State, Values: map[string]string{"id": "7", "name": "Reading"}}})
		if err != nil || switched.View == nil {
			t.Fatalf("v%d board switch: %v %+v", version, err, switched)
		}
		if st := decodePageState(t, switched.View.State); st.FocusFilter != "" {
			t.Fatalf("v%d board switch kept focus: %+v", version, st)
		}
	}

	detailState := ext.EncodeState(pageState{Mode: "detail", BoardID: 7, BoardName: "Reading", ItemID: 2, FocusFilter: "stale"})
	for _, action := range []string{"focus-filter:recent", "focus-filter", "clear-focus-filter", "detail:1", "detail", "more"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: action, State: detailState, Values: map[string]string{"focus": "recent", "id": "1"}}}); err == nil {
			t.Fatalf("detail state accepted list action %q", action)
		}
	}
	boardsState := ext.EncodeState(pageState{})
	for _, action := range []string{"focus-filter:recent", "clear-focus-filter", "detail:1", "detail", "markdown"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: action, State: boardsState, Values: map[string]string{"id": "1"}}}); err == nil {
			t.Fatalf("boards state accepted list action %q", action)
		}
	}
	itemsState := ext.EncodeState(pageState{Mode: "items", BoardID: 7, BoardName: "Reading"})
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "markdown", State: itemsState}}); err == nil {
		t.Fatal("list state accepted markdown toggle")
	}
	for _, bad := range []string{"detail:", "detail:..", "detail:a/b", "detail:0", "focus-filter:", "focus-filter:all", "focus-filter:all"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: bad, State: itemsState}}); err == nil && bad != "focus-filter:all" {
			t.Fatalf("accepted invalid action %q", bad)
		}
	}
}

func TestFocusFilterReadStateStrictnessAndOverflowDegradation(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	f := focusPageFakeDefault(t, now)
	a := f.app(now)

	for _, raw := range []string{
		`{"f":"all"}`,
		`{"f":"today"}`,
		`{"f":"recent","m":"items","b":7,"md":true}`,
		`{"md":true}`,
		`{"m":"detail","b":7,"i":2,"md":true,"f":"recent"}`, // valid detail with markdown
	} {
		_, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
		if raw == `{"m":"detail","b":7,"i":2,"md":true,"f":"recent"}` {
			if err != nil {
				t.Fatalf("valid detail state rejected: %v", err)
			}
		} else if err == nil {
			t.Fatalf("invalid state accepted: %s", raw)
		}
	}
	for _, raw := range []string{
		`{"m":"detail","b":7,"i":2,"md":true,"f":"recent","unknown":1}`,
		`{"m":"items","b":0}`,
		`{"m":"detail","b":7}`,
		`{"m":"detail","b":7,"i":0}`,
		`{"m":"items","b":7,"f":"all"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
			t.Fatalf("invalid state accepted: %s", raw)
		}
	}

	// The legacy cursor tag x still decodes into Next for old clients.
	if st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"items","b":7,"x":"c1"}`}}); err != nil || st.Next != "c1" {
		t.Fatalf("legacy cursor state rejected or lost: %+v %v", st, err)
	}
	if st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"detail","b":7,"i":2,"md":true}`}}); err != nil || !st.ShowMarkdown {
		t.Fatalf("md show-markdown state rejected or lost: %+v %v", st, err)
	}

	// A raw state within StateMost whose re-encoding would exceed StateMost is
	// rejected.
	rawEscaped := []byte(`{"m":"items","b":7,"n":"` + strings.Repeat("<", 4000) + `"}`)
	if len(rawEscaped) > wire.StateMost {
		t.Fatalf("test state raw length %d exceeds StateMost", len(rawEscaped))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(rawEscaped)}}); err == nil {
		t.Fatal("accepted state that re-encodes past StateMost")
	}

	// Near-limit state: selecting a focus filter must degrade other fields and
	// keep the filter while staying within StateMost and passing CheckView.
	// The raw state uses literal "<" characters so it fits StateMost while its
	// re-encoding is close to the limit.
	best := -1
	var rawNear string
	for n := 0; n <= 2048; n++ {
		raw := []byte(`{"m":"items","b":7,"n":"Reading","c":"` + strings.Repeat("<", 2048) + `","x":"` + strings.Repeat("<", n) + `"}`)
		if len(raw) > wire.StateMost {
			break
		}
		st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(raw)}})
		if err != nil {
			continue
		}
		withFilter := st
		withFilter.FocusFilter = "stale"
		if len(ext.EncodeState(withFilter)) > wire.StateMost {
			best = n
			rawNear = string(raw)
			break
		}
	}
	if best < 0 {
		t.Fatal("could not construct near-limit state")
	}
	result, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: rawNear, Values: map[string]string{"focus": "stale"}}})
	if err != nil || result.View == nil {
		t.Fatalf("focus-filter on near-limit state: %v %+v", err, result)
	}
	if err := wire.CheckView(result.View); err != nil {
		t.Fatalf("mutated view CheckView: %v", err)
	}
	if len(result.View.State) > wire.StateMost {
		t.Fatalf("mutated state exceeds StateMost: %d", len(result.View.State))
	}
	if decoded := decodePageState(t, result.View.State); decoded.FocusFilter != "stale" {
		t.Fatalf("mutated state lost filter: %+v", decoded)
	}

	// Direct page call with an oversized BoardName must degrade state and omit
	// More when the next state cannot fit.
	big, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", BoardID: 7, BoardName: strings.Repeat("N", wire.StateMost)})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(big); err != nil {
		t.Fatalf("oversized state view CheckView: %v", err)
	}
	if len(big.State) > wire.StateMost {
		t.Fatalf("oversized state view exceeds StateMost: %d", len(big.State))
	}
	if decoded := decodePageState(t, big.State); decoded.Mode != "items" || decoded.BoardID != 7 {
		t.Fatalf("oversized state lost identity: %+v", decoded)
	}
	if createBtn := focusPageFind(big.Sections[2].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "create" }); createBtn == nil || createBtn.Action.Push == nil || len(createBtn.Action.Push.State) > wire.StateMost {
		t.Fatalf("create push state not bounded: %+v", createBtn)
	}
	if raw := encodeStateForView(pageState{Mode: "items", BoardID: 7, BoardName: strings.Repeat("N", wire.StateMost), FocusFilter: "stale"}); len(raw) > wire.StateMost || decodePageState(t, raw).FocusFilter != "stale" {
		t.Fatalf("bounded state lost focus filter or exceeded limit: len=%d %s", len(raw), raw)
	}
}

func TestFocusFilterTimeZoneDeterminism(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	f := focusPageFakeDefault(t, now)
	for _, filter := range []string{"recent", "stale"} {
		var baseline string
		for _, zone := range []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)} {
			a := &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return now.In(zone) }}
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", BoardID: 7, BoardName: "Reading", FocusFilter: filter})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			text := focusPageAllText(v)
			if baseline == "" {
				baseline = text
			} else if text != baseline {
				t.Fatalf("%s view depends on local zone:\n%s\n---\n%s", filter, baseline, text)
			}
		}
	}
}

func TestFocusFilterEmptyStateAndRedaction(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	token := testToken
	split := token[:6] + "\u200b" + token[6:]
	items := []item{
		focusItem(1, "Title "+split, now.Add(-time.Hour).Format(time.RFC3339), "", focusColumn("status", "Authorization: Bearer abc123456789")),
		focusItem(2, "Old "+token, now.Add(-30*24*time.Hour).Format(time.RFC3339), "", focusColumn("status", "Done")),
	}
	items[0].URL = "https://example.monday.com/boards/7?api_token=secret123"
	boardInfo := board{ID: 7, Name: "Board " + split, Columns: []column{{ID: "status", Title: "Status " + token, Type: "status", SettingsStr: `{"labels":{"0":"To Do","1":"Done"}}`}}}
	f := newFocusPageFake(t, now, map[string]itemsPage{"": {Items: items}}, items, boardInfo)
	a := f.app(now)
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", BoardID: 7, BoardName: "Board " + split})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	for _, leaked := range []string{token, split, "abc123456789"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("list view leaked %q: %s", leaked, raw)
		}
	}
	if !strings.Contains(string(raw), "[REDACTED]") {
		t.Fatalf("list view missing redaction marker: %s", raw)
	}

	// Empty filtered result uses the localized no-match copy, and mentions
	// more pages when a next cursor exists.
	empty, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", BoardID: 7, BoardName: "Reading", FocusFilter: "recent", Cursor: "c1", Next: "c2"})
	if err != nil {
		t.Fatal(err)
	}
	if empty.Sections[0].Items[0].Type != wire.ComponentEmpty {
		t.Fatalf("empty filtered section = %+v", empty.Sections[0].Items)
	}
}

func TestListItemEmptyRedactedTitleFallsBackToID(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	items := []item{
		focusItem(1, "\u200b", now.Add(-time.Hour).Format(time.RFC3339), "", focusColumn("status", "To Do")),
		focusItem(2, "Normal", now.Add(-time.Hour).Format(time.RFC3339), "", focusColumn("status", "To Do")),
	}
	f := newFocusPageFake(t, now, map[string]itemsPage{"": {Items: items}}, items, sampleBoard())
	v, err := f.app(now).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", BoardID: 7, BoardName: "Reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	rows := v.Sections[0].Items
	if len(rows) != 2 || rows[0].Title != "#1" || rows[1].Title != "Normal" {
		t.Fatalf("empty redacted title rows = %+v", rows)
	}
}

func TestBoardsEmptyRedactedNameFallsBackToID(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	boardInfo := board{ID: 7, Name: "\u200b", URL: "https://example.monday.com/boards/7", Columns: []column{{ID: "status", Title: "Status", Type: "status", SettingsStr: `{"labels":{"0":"To Do"}}`}}}
	f := newFocusPageFake(t, now, map[string]itemsPage{"": {}}, nil, boardInfo)
	a := f.app(now)
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	rows := v.Sections[0].Items
	if len(rows) != 1 || rows[0].Title != "#7" || rows[0].Action == nil || rows[0].Action.Values["name"] != "#7" {
		t.Fatalf("empty redacted board name row = %+v", rows)
	}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: rows[0].Action.ID, State: v.State, Values: rows[0].Action.Values}})
	if err != nil || res.View == nil {
		t.Fatalf("opening fallback-named board failed: %v %+v", err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if st := decodePageState(t, res.View.State); st.Mode != "items" || st.BoardName != "#7" {
		t.Fatalf("board state = %+v", st)
	}
}
