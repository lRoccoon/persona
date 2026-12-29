package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageFocusServer struct {
	mu       sync.Mutex
	requests []string
	token    string
	respond  func(scope, query string, page int) ([]mergeRequest, string)
	detail   mergeRequest
	notes    []note
	srv      *httptest.Server
}

func newPageFocusServer(t *testing.T, respond func(scope, query string, page int) ([]mergeRequest, string)) *pageFocusServer {
	t.Helper()
	f := &pageFocusServer{respond: respond}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expectedToken := f.token
		if expectedToken == "" {
			expectedToken = testToken
		}
		if r.Header.Get("PRIVATE-TOKEN") != expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/merge_requests" {
			q := r.URL.Query()
			if r.Method != http.MethodGet || q.Get("state") != "opened" || q.Get("per_page") != "50" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			scope := q.Get("scope")
			if scope != "assigned_to_me" && scope != "reviews_for_me" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			page, err := strconv.Atoi(q.Get("page"))
			if err != nil || page < 1 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			items, next := f.respond(scope, q.Get("search"), page)
			w.Header().Set("X-Next-Page", next)
			_ = json.NewEncoder(w).Encode(items)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/projects/17/merge_requests/") {
			rest := strings.TrimPrefix(r.URL.Path, "/projects/17/merge_requests/")
			if strings.HasSuffix(rest, "/notes") {
				_ = json.NewEncoder(w).Encode(f.notes)
				return
			}
			iid, err := strconv.ParseInt(rest, 10, 64)
			if err != nil || iid <= 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			item := f.detail
			if item.IID == 0 {
				item = sampleMR()
				item.ProjectID = 17
			}
			item.IID = iid
			item.References.Full = fmt.Sprintf("group/repo!%d", iid)
			_ = json.NewEncoder(w).Encode(item)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *pageFocusServer) app(now time.Time) *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return now }}
}

func (f *pageFocusServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func pfMR(id, iid, project int64, title string, draft bool, notes int) mergeRequest {
	item := mergeRequest{
		ID:             id,
		IID:            iid,
		ProjectID:      project,
		Title:          title,
		Description:    "Description " + title,
		State:          "opened",
		SourceBranch:   "feature/" + title,
		TargetBranch:   "main",
		UpdatedAt:      "2026-12-29T10:00:00Z",
		Author:         user{ID: 1, Username: "author", Name: "Example Author"},
		UserNotesCount: notes,
		WebURL:         fmt.Sprintf("https://gitlab.example.com/group/repo/-/merge_requests/%d", iid),
	}
	item.References.Full = fmt.Sprintf("group/repo!%d", iid)
	if draft {
		item.Draft = boolPtr(true)
	}
	return item
}

func pfFindComponent(items []wire.Component, pred func(wire.Component) bool) *wire.Component {
	for i := range items {
		if pred(items[i]) {
			return &items[i]
		}
	}
	return nil
}

func pfSectionByTitle(v *wire.View, title string) *wire.Section {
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

func pfRowKeys(section wire.Section) []string {
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func pfViewText(v *wire.View) string {
	var b strings.Builder
	for _, sec := range v.Sections {
		b.WriteString(sec.Title + "\n")
		if sec.More != nil {
			b.WriteString(sec.More.Title + "\n")
		}
		for _, item := range sec.Items {
			b.WriteString(item.Title + " " + item.Text + " " + item.Subtitle + "\n")
		}
	}
	return b.String()
}

func pfDecodeState(t *testing.T, raw string) pageState {
	t.Helper()
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
	if err != nil {
		t.Fatalf("decode state %q: %v", raw, err)
	}
	return st
}

func pfApplyFilter(t *testing.T, a *app, locale string, version int, base *wire.View, filter string) *wire.ActionResult {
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

func pfFilterItems() []mergeRequest {
	return []mergeRequest{
		pfMR(101, 1, 17, "Ready one", false, 0),
		pfMR(102, 2, 17, "Ready two", false, 0),
		pfMR(103, 3, 17, "Draft one", true, 0),
		pfMR(104, 4, 17, "Discussed ready", false, 2),
	}
}

func TestListFocusFilterControlsAcrossUIVersionsAndLocales(t *testing.T) {
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		if page == 1 {
			return pfFilterItems(), ""
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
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
			if n := viewItemCount(base); n > wire.ItemsMost {
				t.Fatalf("%s v%d list items=%d > %d", locale, version, n, wire.ItemsMost)
			}
			sec := pfSectionByTitle(base, tx.focusFilter)
			if sec == nil {
				t.Fatalf("%s v%d missing focus filter section", locale, version)
			}
			activeText := fmt.Sprintf(tx.activeFocusFilter, tx.allFocus, 4)
			if !strings.Contains(pfViewText(&wire.View{Sections: []wire.Section{*sec}}), activeText) {
				t.Fatalf("%s v%d active filter text missing %q", locale, version, activeText)
			}
			seg := pfFindComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			buttons := 0
			for _, c := range sec.Items {
				if c.Type == wire.ComponentButton && c.Action != nil && (c.Action.ID == "focus-filter" || strings.HasPrefix(c.Action.ID, focusFilterActionPrefix)) {
					buttons++
				}
			}
			if version >= minSegmentedUIVersion {
				if seg == nil {
					t.Fatalf("%s v%d expected segmented control", locale, version)
				}
				if seg.Name != "focus" || seg.Value != "all" || seg.Action == nil || seg.Action.ID != "focus-filter" {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				if len(seg.Choices) != 3 || seg.Choices[0].Value != "all" || seg.Choices[0].Value == "" {
					t.Fatalf("%s v%d choices = %+v", locale, version, seg.Choices)
				}
				if buttons != 0 {
					t.Fatalf("%s v%d rendered %d filter buttons beside segmented", locale, version, buttons)
				}
			} else {
				if seg != nil {
					t.Fatalf("%s v%d rendered segmented on old UI", locale, version)
				}
				if buttons != 3 {
					t.Fatalf("%s v%d filter buttons = %d", locale, version, buttons)
				}
				for _, opt := range []string{"all", "ready", "discussed"} {
					btn := pfFindComponent(sec.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == focusFilterActionPrefix+opt
					})
					if btn == nil || btn.Action.Values["focus"] != opt {
						t.Fatalf("%s v%d missing legacy button %s", locale, version, opt)
					}
				}
			}
			if pfFindComponent(sec.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-focus-filter" }) != nil {
				t.Fatalf("%s v%d clear button shown with all active", locale, version)
			}
			filtered := pfApplyFilter(t, a, locale, version, base, "ready")
			if err := wire.CheckView(filtered.View); err != nil {
				t.Fatalf("%s v%d filtered CheckView: %v", locale, version, err)
			}
			if got := len(pfRowKeys(filtered.View.Sections[0])); got != 3 {
				t.Fatalf("%s v%d ready rows = %d, want 3", locale, version, got)
			}
			fsec := pfSectionByTitle(filtered.View, tx.focusFilter)
			if fsec == nil {
				t.Fatalf("%s v%d missing filtered focus section", locale, version)
			}
			if pfFindComponent(fsec.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-focus-filter" }) == nil {
				t.Fatalf("%s v%d missing clear button", locale, version)
			}
			if version >= minSegmentedUIVersion {
				seg2 := pfFindComponent(fsec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if seg2 == nil || seg2.Value != "ready" {
					t.Fatalf("%s v%d filtered segmented = %+v", locale, version, seg2)
				}
			}
		}
	}
}

func TestFocusFilterFallsBackToButtonsForLongTitles(t *testing.T) {
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		return pfFilterItems(), ""
	})
	a := f.app(focusTestNow())
	orig := *locales["en"]
	modified := orig
	modified.readyFocus = strings.Repeat("R", 13)
	locales["en"] = &modified
	defer func() { locales["en"] = &orig }()
	for _, version := range []int{1, 3, 6} {
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatal(err)
		}
		sec := pfSectionByTitle(base, modified.focusFilter)
		if sec == nil {
			t.Fatalf("v%d missing focus section", version)
		}
		if pfFindComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
			t.Fatalf("v%d should fall back to buttons for long title", version)
		}
		wantID := "focus-filter"
		if version < minActionValuesUIVersion {
			wantID = focusFilterActionPrefix + "ready"
		}
		if pfFindComponent(sec.Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == wantID && c.Action.Values["focus"] == "ready"
		}) == nil {
			t.Fatalf("v%d missing fallback button %s: %+v", version, wantID, sec.Items)
		}
	}
}

func TestListFocusFilterSelectsLoadedAndClearAction(t *testing.T) {
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		if page == 1 {
			return pfFilterItems(), ""
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
	for _, version := range []int{1, 3, 6} {
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatal(err)
		}
		if got := len(pfRowKeys(base.Sections[0])); got != 4 {
			t.Fatalf("v%d all rows = %d", version, got)
		}
		ready := pfApplyFilter(t, a, "en", version, base, "ready")
		if keys := pfRowKeys(ready.View.Sections[0]); strings.Join(keys, ",") != "mr-101,mr-102,mr-104" {
			t.Fatalf("v%d ready rows = %v", version, keys)
		}
		if st := pfDecodeState(t, ready.View.State); st.FocusFilter != "ready" {
			t.Fatalf("v%d ready state = %+v", version, st)
		}
		discussed := pfApplyFilter(t, a, "en", version, ready.View, "discussed")
		if keys := pfRowKeys(discussed.View.Sections[0]); strings.Join(keys, ",") != "mr-104" {
			t.Fatalf("v%d discussed rows = %v", version, keys)
		}
		cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: discussed.View.State, Action: "clear-focus-filter"}})
		if err != nil || cleared.View == nil {
			t.Fatalf("v%d clear: %v %+v", version, err, cleared)
		}
		if keys := pfRowKeys(cleared.View.Sections[0]); len(keys) != 4 {
			t.Fatalf("v%d cleared rows = %v", version, keys)
		}
		if st := pfDecodeState(t, cleared.View.State); st.FocusFilter != "" {
			t.Fatalf("v%d cleared state = %+v", version, st)
		}
		if err := wire.CheckView(cleared.View); err != nil {
			t.Fatalf("v%d cleared CheckView: %v", version, err)
		}
	}
	// Legacy prefixed action IDs also work on newer UI versions.
	base, _ := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	legacy, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: base.State, Action: "focus-filter:discussed"}})
	if err != nil || legacy.View == nil || len(pfRowKeys(legacy.View.Sections[0])) != 1 {
		t.Fatalf("legacy prefix action: %v %+v", err, legacy)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: base.State, Action: "focus-filter", Values: map[string]string{"focus": "bogus"}}}); err == nil {
		t.Fatal("focus-filter accepted bogus value")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: base.State, Action: "focus-filter:bogus"}}); err == nil {
		t.Fatal("focus-filter:bogus accepted")
	}
	detailState := ext.EncodeState(pageState{Mode: "detail", Project: "17", IID: 42, DraftID: "draft-1"})
	for _, act := range []string{"focus-filter", "clear-focus-filter", "focus-filter:ready"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: detailState, Action: act, Values: map[string]string{"focus": "ready"}}}); err == nil {
			t.Fatalf("%s accepted in detail mode", act)
		}
	}
}

func TestListFocusFilterEmptyStateHonesty(t *testing.T) {
	readyItems := make([]mergeRequest, 50)
	for i := range readyItems {
		readyItems[i] = pfMR(int64(1000+i), int64(i+1), 17, fmt.Sprintf("Ready %d", i+1), false, 0)
	}
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		if page == 1 {
			return readyItems, "2"
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
	base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	if len(pfRowKeys(base.Sections[0])) != 50 || base.Sections[0].More == nil {
		t.Fatalf("base rows=%d more=%+v", len(pfRowKeys(base.Sections[0])), base.Sections[0].More)
	}
	empty := pfApplyFilter(t, a, "en", 6, base, "discussed")
	if err := wire.CheckView(empty.View); err != nil {
		t.Fatal(err)
	}
	if len(pfRowKeys(empty.View.Sections[0])) != 0 {
		t.Fatalf("discussed rows = %v", pfRowKeys(empty.View.Sections[0]))
	}
	if empty.View.Sections[0].More == nil {
		t.Fatal("filtered view lost More while server has unscanned pages")
	}
	emptyComp := pfFindComponent(empty.View.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
	if emptyComp == nil || emptyComp.Title != textsFor("en").noFocusMatchesMore {
		t.Fatalf("empty component = %+v", emptyComp)
	}
	text := pfViewText(empty.View)
	if strings.Contains(text, "Showing the first") || strings.Contains(text, "Showing matches among") {
		t.Fatalf("filter falsely reported truncation:\n%s", text)
	}

	// No unscanned server pages: the plain empty wording is used.
	f2 := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		if page == 1 {
			return pfFilterItems(), ""
		}
		return nil, ""
	})
	base2, err := f2.app(focusTestNow()).render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	empty2 := pfApplyFilter(t, f2.app(focusTestNow()), "en", 6, base2, "discussed")
	if len(pfRowKeys(empty2.View.Sections[0])) != 1 {
		t.Fatalf("expected one discussed row")
	}
	f3 := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		if page == 1 {
			return []mergeRequest{pfMR(1, 1, 17, "Ready only", false, 0)}, ""
		}
		return nil, ""
	})
	base3, _ := f3.app(focusTestNow()).render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	empty3 := pfApplyFilter(t, f3.app(focusTestNow()), "en", 6, base3, "discussed")
	comp3 := pfFindComponent(empty3.View.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
	if comp3 == nil || comp3.Title != textsFor("en").noFocusMatches {
		t.Fatalf("no-more empty wording = %+v", comp3)
	}
}

func TestDetailBackCommentAndScopePreserveFocusFilter(t *testing.T) {
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		if page == 1 {
			return pfFilterItems(), ""
		}
		return nil, ""
	})
	f.detail = sampleMR()
	f.detail.ProjectID = 17
	f.detail.IID = 42
	f.detail.References.Full = "group/repo!42"
	f.notes = []note{{ID: 1, Body: "Looks good", Author: user{Name: "Reviewer", Username: "reviewer"}}}
	a := f.app(focusTestNow())
	for _, version := range []int{3, 6} {
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatal(err)
		}
		ready := pfApplyFilter(t, a, "en", version, base, "ready")
		row := pfFindComponent(ready.View.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentRow && strings.HasPrefix(c.Title, "!1 ")
		})
		if row == nil || row.Action == nil {
			t.Fatalf("v%d missing row action", version)
		}
		if version < minActionValuesUIVersion && row.Action.ID != "detail:17:1" {
			t.Fatalf("v%d legacy detail action = %q", version, row.Action.ID)
		}
		detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: ready.View.State, Action: row.Action.ID, Values: row.Action.Values}})
		if err != nil || detail.View == nil {
			t.Fatalf("v%d detail: %v %+v", version, err, detail)
		}
		if err := wire.CheckView(detail.View); err != nil {
			t.Fatalf("v%d detail CheckView: %v", version, err)
		}
		if st := pfDecodeState(t, detail.View.State); st.Mode != "detail" || st.FocusFilter != "ready" {
			t.Fatalf("v%d detail state = %+v", version, st)
		}
		// Toggle Markdown and back preserves the filter.
		toggled, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: detail.View.State, Action: "markdown"}})
		if err != nil || toggled.View == nil {
			t.Fatalf("v%d markdown: %v", version, err)
		}
		if st := pfDecodeState(t, toggled.View.State); !st.ShowMarkdown || st.FocusFilter != "ready" {
			t.Fatalf("v%d markdown state = %+v", version, st)
		}
		back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: toggled.View.State, Action: "back"}})
		if err != nil || back.View == nil {
			t.Fatalf("v%d back: %v", version, err)
		}
		if st := pfDecodeState(t, back.View.State); st.Mode != "list" || st.FocusFilter != "ready" {
			t.Fatalf("v%d back state = %+v", version, st)
		}
		// Comment push state preserves the filter, and back from comment returns to the list with it.
		commentBtn := pfFindComponent(detail.View.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "comment"
		})
		if commentBtn == nil || commentBtn.Action.Push == nil {
			t.Fatalf("v%d missing comment push", version)
		}
		if st := pfDecodeState(t, commentBtn.Action.Push.State); st.Mode != "comment" || st.FocusFilter != "ready" {
			t.Fatalf("v%d comment push state = %+v", version, st)
		}
		commentBack, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: commentBtn.Action.Push.State, Action: "back"}})
		if err != nil || commentBack.View == nil {
			t.Fatalf("v%d back from comment: %v", version, err)
		}
		if st := pfDecodeState(t, commentBack.View.State); st.Mode != "list" || st.FocusFilter != "ready" {
			t.Fatalf("v%d back from comment state = %+v", version, st)
		}
		// Switching scope preserves the filter.
		scoped, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: ready.View.State, Action: "scope", Values: map[string]string{"view": "reviews_for_me"}}})
		if err != nil || scoped.View == nil {
			t.Fatalf("v%d scope: %v", version, err)
		}
		if st := pfDecodeState(t, scoped.View.State); st.Scope != "reviews_for_me" || st.FocusFilter != "ready" {
			t.Fatalf("v%d scope state = %+v", version, st)
		}
		if scoped.View.Filter == nil || scoped.View.Filter.Value != "reviews_for_me" {
			t.Fatalf("v%d scope filter = %+v", version, scoped.View.Filter)
		}
	}
}

func TestMoreButtonAndFilterDoNotFalseTruncate(t *testing.T) {
	items := make([]mergeRequest, 60)
	items[0] = pfMR(1001, 1, 17, "Draft first", true, 0)
	for i := 1; i < len(items); i++ {
		items[i] = pfMR(int64(1000+i+1), int64(i+1), 17, fmt.Sprintf("Ready %d", i+1), false, 0)
	}
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		switch page {
		case 1:
			return items[:50], "2"
		case 2:
			return items[50:], ""
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
	for _, version := range []int{3, 6} {
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatalf("v%d base: %v", version, err)
		}
		if err := wire.CheckView(base); err != nil {
			t.Fatalf("v%d base CheckView: %v", version, err)
		}
		if keys := pfRowKeys(base.Sections[0]); len(keys) != 50 {
			t.Fatalf("v%d base rows = %d", version, len(keys))
		}
		more := base.Sections[0].More
		if more == nil {
			t.Fatalf("v%d missing More", version)
		}
		if version < minActionValuesUIVersion {
			if more.Action.ID != "more:2" || more.Action.Values["page"] != "2" {
				t.Fatalf("v%d More action = %+v", version, more.Action)
			}
		} else if more.Action.ID != "more" || more.Action.Values["page"] != "2" {
			t.Fatalf("v%d More action = %+v", version, more.Action)
		}
		next, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: base.State, Action: more.Action.ID, Values: more.Action.Values}})
		if err != nil || next.View == nil {
			t.Fatalf("v%d more: %v %+v", version, err, next)
		}
		if err := wire.CheckView(next.View); err != nil {
			t.Fatalf("v%d next CheckView: %v", version, err)
		}
		if keys := pfRowKeys(next.View.Sections[0]); len(keys) != 60 || next.View.Sections[0].More != nil {
			t.Fatalf("v%d page2 rows=%d more=%+v", version, len(keys), next.View.Sections[0].More)
		}
		filtered := pfApplyFilter(t, a, "en", version, base, "ready")
		if keys := pfRowKeys(filtered.View.Sections[0]); len(keys) != 49 {
			t.Fatalf("v%d filtered rows = %d", version, len(keys))
		}
		if filtered.View.Sections[0].More == nil {
			t.Fatalf("v%d filtered view missing More", version)
		}
		if text := pfViewText(filtered.View); strings.Contains(text, "Showing the first") || strings.Contains(text, "Showing matches among") {
			t.Fatalf("v%d filter produced false truncation notice:\n%s", version, text)
		}
	}

	// Loaded cap: 250 of 500 loaded; sparse filtered list discloses both cap and empty filter honestly.
	f500 := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		total := 500
		start := (page - 1) * 50
		if start >= total {
			return nil, ""
		}
		end := min(start+50, total)
		pageItems := make([]mergeRequest, 0, end-start)
		for i := start; i < end; i++ {
			pageItems = append(pageItems, pfMR(int64(2000+i), int64(i+1), 17, fmt.Sprintf("Draft %d", i+1), true, 0))
		}
		next := ""
		if end < total {
			next = strconv.Itoa(page + 1)
		}
		return pageItems, next
	})
	a500 := f500.app(focusTestNow())
	allView, err := a500.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Scope: "assigned_to_me", Page: 5})}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(allView); err != nil {
		t.Fatal(err)
	}
	if got := len(pfRowKeys(allView.Sections[0])); got != maxViewMergeRequests {
		t.Fatalf("loaded rows = %d, want %d", got, maxViewMergeRequests)
	}
	if text := pfViewText(allView); !strings.Contains(text, fmt.Sprintf(textsFor("en").listCapped, maxViewMergeRequests)) {
		t.Fatalf("loaded cap notice missing:\n%s", text)
	}
	filtered, err := a500.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: allView.State, Action: "focus-filter", Values: map[string]string{"focus": "ready"},
	}})
	if err != nil || filtered.View == nil {
		t.Fatalf("cap filtered: %v %+v", err, filtered)
	}
	if err := wire.CheckView(filtered.View); err != nil {
		t.Fatal(err)
	}
	if keys := pfRowKeys(filtered.View.Sections[0]); len(keys) != 0 {
		t.Fatalf("sparse filtered rows = %v", keys)
	}
	text := pfViewText(filtered.View)
	if !strings.Contains(text, "250") {
		t.Fatalf("loaded cap filter notice missing:\n%s", text)
	}
	if !strings.Contains(text, textsFor("en").noFocusMatchesMore) {
		t.Fatalf("sparse empty wording missing:\n%s", text)
	}
}

func TestBoundStateFallbackAndReviewCommentTrim(t *testing.T) {
	huge := strings.Repeat("x", 20000)
	t.Run("detail drops only stale huge optional fields", func(t *testing.T) {
		st, raw := boundStateForView(pageState{Mode: "detail", Project: "17", IID: 42, Page: 20, FocusFilter: "ready", ShowMarkdown: true, Query: huge, Body: huge, DraftID: "draft-1"})
		if len(raw) > wire.StateMost {
			t.Fatalf("detail degradation raw=%d", len(raw))
		}
		if st.Mode != "detail" || st.Project != "17" || st.IID != 42 || st.FocusFilter != "ready" || !st.ShowMarkdown || st.Page != 20 {
			t.Fatalf("detail degradation = %+v", st)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("degraded detail state rejected: %v", err)
		}
	})
	t.Run("over-limit comment drafts fall back to root", func(t *testing.T) {
		for _, mode := range []string{"comment", "review-comment"} {
			comment, raw := boundStateForView(pageState{Mode: mode, Project: "17", IID: 42, DraftID: "draft-1", Body: huge})
			if comment != (pageState{}) || raw != ext.EncodeState(pageState{}) {
				t.Fatalf("%s over-limit fallback = %+v raw=%q, want root", mode, comment, raw)
			}
			if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
				t.Fatalf("root fallback rejected: %v", err)
			}
		}
	})
	t.Run("comment degradation never silently drops core draft fields", func(t *testing.T) {
		st, raw := boundStateForView(pageState{Mode: "review-comment", Project: "17", IID: 42, DraftID: "draft-1", Body: "Keep body", FocusFilter: strings.Repeat("f", 20000), Query: "search"})
		if len(raw) > wire.StateMost {
			t.Fatalf("comment degradation raw=%d", len(raw))
		}
		if st.Mode != "review-comment" || st.Project != "17" || st.IID != 42 || st.DraftID != "draft-1" || st.Body != "Keep body" {
			t.Fatalf("comment degradation lost core payload: %+v", st)
		}
		if st.FocusFilter != "" {
			t.Fatalf("comment degradation kept oversized filter: %+v", st)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("degraded comment state rejected: %v", err)
		}
	})
	t.Run("comment render with huge core state errors instead of dropping draft", func(t *testing.T) {
		a := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) { return nil, "" }).app(focusTestNow())
		for _, mode := range []string{"comment", "review-comment"} {
			_, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: mode, Project: "17", IID: 42, DraftID: "draft-1", Body: huge})
			if err == nil || !strings.Contains(err.Error(), "exceeds page state limit") {
				t.Fatalf("%s huge core render err = %v", mode, err)
			}
		}
	})
	t.Run("detail render with stale huge query keeps bounded state", func(t *testing.T) {
		f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) { return nil, "" })
		f.detail = sampleMR()
		f.detail.ProjectID = 17
		f.detail.IID = 42
		a := f.app(focusTestNow())
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Project: "17", IID: 42, DraftID: "draft-1", FocusFilter: "ready", ShowMarkdown: true, Query: huge})
		if err != nil || v == nil {
			t.Fatalf("detail render: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if st := pfDecodeState(t, v.State); st.Mode != "detail" || st.IID != 42 || st.FocusFilter != "ready" || !st.ShowMarkdown {
			t.Fatalf("detail state = %+v", st)
		}
	})
	t.Run("review-comment bounds optional fields before rejecting draft", func(t *testing.T) {
		f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) { return nil, "" })
		a := f.app(focusTestNow())
		query := strings.Repeat("q", maxFocusQueryRunes)
		base := pageState{Mode: "comment", Project: "17", IID: 42, DraftID: "draft-1", Query: query, FocusFilter: "ready"}
		// Find a body that exceeds StateMost with the optional query and filter but fits without them.
		var body string
		for n := 4000; n <= 5600; n++ {
			candidate := strings.Repeat("文", n)
			full := base
			full.Mode = "review-comment"
			full.Body = candidate
			noQuery := full
			noQuery.Query = ""
			core := noQuery
			core.FocusFilter = ""
			if len(ext.EncodeState(stateForMode(full))) > wire.StateMost &&
				len(ext.EncodeState(stateForMode(noQuery))) > wire.StateMost &&
				len(ext.EncodeState(stateForMode(core))) <= wire.StateMost {
				body = candidate
				break
			}
		}
		if body == "" {
			t.Fatal("could not build a state fixture over StateMost with a trimmable query")
		}
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "review-comment",
			State:  ext.EncodeState(base),
			Values: map[string]string{"body": body},
		}})
		if err != nil || res == nil || res.View == nil {
			t.Fatalf("review-comment rejected a draft with trimmable optional fields: %v %+v", err, res)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("review-comment degraded view CheckView: %v", err)
		}
		st := pfDecodeState(t, res.View.State)
		if st.Mode != "review-comment" || st.Project != "17" || st.IID != 42 || st.DraftID != "draft-1" || st.Body != body {
			t.Fatalf("review-comment degraded state lost core draft: %+v", st)
		}
		if st.Query != "" || st.FocusFilter != "" {
			t.Fatalf("review-comment kept oversized optional fields: query=%d filter=%q", len(st.Query), st.FocusFilter)
		}
		// Confirm sends the exact preserved body and DraftID.
		confirm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "confirm-comment", State: res.View.State,
		}})
		if err != nil || confirm == nil || !confirm.Pop {
			t.Fatalf("confirm-comment: %v %+v", err, confirm)
		}
		// A core draft that still exceeds StateMost after trimming optional fields is refused.
		_, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "review-comment",
			State:  ext.EncodeState(pageState{Mode: "comment", Project: "17", IID: 42, DraftID: "draft-1"}),
			Values: map[string]string{"body": strings.Repeat("文", 6000)},
		}})
		if err == nil || !strings.Contains(err.Error(), "exceeds page state limit") {
			t.Fatalf("oversized core draft error = %v", err)
		}
	})
}

func TestReadStateDeepPaginationAndCommentDraftTrimRegression(t *testing.T) {
	if maxViewListPages < 6 {
		t.Fatalf("maxViewListPages = %d, must not borrow the focus 5-page scan limit", maxViewListPages)
	}
	for _, page := range []int{0, 1, 5, 6, 20} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Scope: "assigned_to_me", Page: page})}}); err != nil {
			t.Fatalf("readState rejected valid page %d: %v", page, err)
		}
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Scope: "assigned_to_me", Page: 21})}}); err == nil {
		t.Fatal("readState accepted page above maxViewListPages")
	}
	// Deep page state reaches the network instead of being rejected as invalid state.
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		start := (page - 1) * 50
		if start >= 500 {
			return nil, ""
		}
		out := make([]mergeRequest, 50)
		for i := range out {
			id := int64(start + i + 1)
			out[i] = pfMR(id, id, 17, fmt.Sprintf("MR %d", id), false, 0)
		}
		return out, strconv.Itoa(page + 1)
	})
	a := f.app(focusTestNow())
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Scope: "assigned_to_me", Page: 6})}})
	if err != nil {
		t.Fatalf("deep page render: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if got := len(pfRowKeys(v.Sections[0])); got != maxViewMergeRequests {
		t.Fatalf("deep page rows = %d", got)
	}
	if st := pfDecodeState(t, v.State); st.Page != 6 {
		t.Fatalf("deep page state = %+v", st)
	}
	// Page 20 state also renders without invalid-state rejection.
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Scope: "assigned_to_me", Page: 20})}}); err != nil {
		t.Fatalf("page 20 render: %v", err)
	}
	// Comment draft state near StateMost keeps its raw body and DraftID through render.
	body := strings.Repeat("文", 5200)
	state := ext.EncodeState(pageState{Mode: "comment", Project: "17", IID: 42, DraftID: "draft-1", Body: body})
	if len(state) > wire.StateMost {
		t.Fatalf("fixture state unexpectedly over StateMost: %d", len(state))
	}
	f.detail = sampleMR()
	f.detail.ProjectID = 17
	f.detail.IID = 42
	comment, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: state}})
	if err != nil || comment == nil {
		t.Fatalf("comment render: %v", err)
	}
	if err := wire.CheckView(comment); err != nil {
		t.Fatal(err)
	}
	st := pfDecodeState(t, comment.State)
	if st.Body != body || st.DraftID != "draft-1" {
		t.Fatalf("comment render dropped draft: body_len=%d draft=%q", len([]rune(st.Body)), st.DraftID)
	}
}

func TestLocalizedViewsAcrossLocalesAndUIVersions(t *testing.T) {
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		if page == 1 {
			return pfFilterItems(), ""
		}
		return nil, ""
	})
	f.detail = sampleMR()
	f.detail.ProjectID = 17
	f.detail.IID = 42
	f.notes = []note{
		{ID: 1, Body: "User comment", Author: user{Name: "Reviewer", Username: "reviewer"}},
		{ID: 2, Body: "System note", System: true, Author: user{Name: "Bot", Username: "bot"}},
	}
	a := f.app(focusTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for version := 1; version <= 6; version++ {
			for _, mode := range []string{"list", "detail", "detail-markdown", "comment", "review-comment"} {
				st := pageState{Scope: "assigned_to_me", Project: "17", IID: 42, Mode: "detail", DraftID: "draft-1"}
				switch mode {
				case "list":
					st = pageState{Scope: "assigned_to_me", FocusFilter: "ready"}
				case "detail-markdown":
					st.ShowMarkdown = true
				case "comment":
					st.Mode = "comment"
					st.Body = "Draft body"
				case "review-comment":
					st.Mode = "review-comment"
					st.Body = "Review body"
				}
				v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, st)
				if err != nil || v == nil {
					t.Fatalf("%s v%d %s: %v", locale, version, mode, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %s CheckView: %v", locale, version, mode, err)
				}
				if n := viewItemCount(v); n > wire.ItemsMost {
					t.Fatalf("%s v%d %s items=%d > %d", locale, version, mode, n, wire.ItemsMost)
				}
				for _, sec := range v.Sections {
					if strings.Contains(sec.Title, "%!") || strings.Contains(sec.Title, "%s") || strings.Contains(sec.Title, "%d") {
						t.Fatalf("%s v%d %s raw placeholder in section title %q", locale, version, mode, sec.Title)
					}
					for _, item := range sec.Items {
						for _, field := range []string{item.Title, item.Text, item.Subtitle} {
							if strings.Contains(field, "%!") || strings.Contains(field, "%s") || strings.Contains(field, "%d") {
								t.Fatalf("%s v%d %s raw placeholder in %q", locale, version, mode, field)
							}
						}
					}
				}
			}
		}
	}
}
