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
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type bitbucketPageFake struct {
	srv        *httptest.Server
	mu         sync.Mutex
	requests   []string
	pages      map[int]prPage
	repoPages  map[string]map[int]prPage
	detail     map[int64]pullRequest
	activities map[int64][]activity
}

func newBitbucketPageFake(t *testing.T, pages map[int]prPage, detail map[int64]pullRequest, activities map[int64][]activity) *bitbucketPageFake {
	t.Helper()
	f := &bitbucketPageFake{pages: pages, detail: detail, activities: activities}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) == 5 && parts[0] == "projects" && parts[2] == "repos" && parts[4] == "pull-requests" {
			start, _ := strconv.Atoi(r.URL.Query().Get("start"))
			source := f.pages
			if f.repoPages != nil {
				if custom, ok := f.repoPages[parts[1]+"/"+parts[3]]; ok {
					source = custom
				}
			}
			if page, ok := source[start]; ok {
				_ = json.NewEncoder(w).Encode(page)
				return
			}
			_ = json.NewEncoder(w).Encode(prPage{IsLastPage: true})
			return
		}
		if len(parts) >= 6 && parts[0] == "projects" && parts[2] == "repos" && parts[4] == "pull-requests" {
			id, err := strconv.ParseInt(parts[5], 10, 64)
			if err != nil || id <= 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if len(parts) == 7 && parts[6] == "activities" {
				_ = json.NewEncoder(w).Encode(map[string]any{"values": f.activities[id]})
				return
			}
			if len(parts) == 6 {
				if item, ok := f.detail[id]; ok {
					_ = json.NewEncoder(w).Encode(item)
					return
				}
				for _, source := range []map[int]prPage{f.pages, f.repoPages["ENG/reader"], f.repoPages["OTHER/other"]} {
					for _, page := range source {
						for _, item := range page.Values {
							if item.ID == id {
								_ = json.NewEncoder(w).Encode(item)
								return
							}
						}
					}
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *bitbucketPageFake) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func intPtr(v int) *int { return &v }

func listPR(id int64, title string) pullRequest {
	item := focusPR(id, title)
	item.Reviewers = nil
	item.Author.User = user{Name: "author", DisplayName: "Author"}
	item.FromRef.DisplayID = "feature/x"
	return item
}

func approvedPR(id int64, title string) pullRequest {
	item := listPR(id, title)
	addReviewer(&item, "rev", "Reviewer", "APPROVED", true)
	return item
}

func needsReviewPR(id int64, title string) pullRequest {
	item := listPR(id, title)
	addReviewer(&item, "rev", "Reviewer", "UNAPPROVED", false)
	return item
}

func needsWorkPR(id int64, title string) pullRequest {
	item := listPR(id, title)
	addReviewer(&item, "rev", "Reviewer", "NEEDS_WORK", false)
	return item
}

func listAction(t *testing.T, a *app, locale string, version int, state string, action string, values map[string]string) *wire.ActionResult {
	t.Helper()
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, State: state, Action: action, Values: values}})
	if err != nil {
		t.Fatalf("action %s: %v", action, err)
	}
	if res.View != nil {
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("action %s CheckView: %v", action, err)
		}
	}
	return res
}

func TestListFocusFilterControlsAcrossUIVersionsAndLocales(t *testing.T) {
	items := []pullRequest{approvedPR(1, "approved one"), needsReviewPR(2, "needs review two")}
	f := newBitbucketPageFake(t, map[int]prPage{0: {Values: items, IsLastPage: true}}, nil, nil)
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Project: "ENG", Repo: "reader", Mode: "list"})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			sec := sectionByTitle(v, tx.focusFilter)
			if sec == nil {
				t.Fatalf("%s v%d missing focus filter section", locale, version)
			}
			if version >= 2 {
				seg := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if seg == nil || seg.Name != "focus" || seg.Value != "all" || len(seg.Choices) != 3 {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				wantValues := []string{"all", "needs_review", "approved"}
				for i, choice := range seg.Choices {
					if choice.Value != wantValues[i] {
						t.Fatalf("%s v%d choice %d = %+v", locale, version, i, choice)
					}
					if utf8.RuneCountInString(choice.Title) > maxSegmentedTitleRunes {
						t.Fatalf("%s v%d choice title too long: %q", locale, version, choice.Title)
					}
				}
				if findComponent(sec.Items, func(c wire.Component) bool {
					return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, "focus-filter")
				}) != nil {
					t.Fatalf("%s v%d mounted buttons beside segmented", locale, version)
				}
			} else {
				for _, want := range []string{"all", "needs_review", "approved"} {
					btn := findComponent(sec.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "focus-filter:"+want
					})
					if btn == nil || btn.Action.Values["focus"] != want {
						t.Fatalf("%s v%d missing button for %s: %+v", locale, version, want, sec.Items)
					}
				}
			}
			if findComponent(sec.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-focus-filter"
			}) != nil {
				t.Fatalf("%s v%d clear button shown with no active filter", locale, version)
			}
		}
	}
}

func TestFocusFilterFallsBackToButtonsForLongTitles(t *testing.T) {
	items := []pullRequest{approvedPR(1, "one")}
	f := newBitbucketPageFake(t, map[int]prPage{0: {Values: items, IsLastPage: true}}, nil, nil)
	a := f.app()
	tx := locales["en"]
	old := tx.focusApproved
	tx.focusApproved = "Approved by a reviewer"
	t.Cleanup(func() { tx.focusApproved = old })
	for _, version := range []int{2, 4, 6} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{Project: "ENG", Repo: "reader", Mode: "list"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		sec := sectionByTitle(v, tx.focusFilter)
		if findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
			t.Fatalf("v%d used segmented with a long title", version)
		}
		wantID := "focus-filter"
		if version < minActionValuesUIVersion {
			wantID = "focus-filter:approved"
		}
		btn := findComponent(sec.Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == wantID && c.Action.Values["focus"] == "approved"
		})
		if btn == nil {
			t.Fatalf("v%d missing fallback button %s: %+v", version, wantID, sec.Items)
		}
	}
}

func TestListFocusFilterSelectsLoadedPRsAndRejectsBadValues(t *testing.T) {
	items := []pullRequest{
		approvedPR(1, "approved one"),
		needsReviewPR(2, "needs review two"),
		needsWorkPR(3, "needs work three"),
	}
	// PR 4 has both an approval and a NEEDS_WORK reviewer: needs review, not approved.
	both := approvedPR(4, "mixed four")
	addReviewer(&both, "rev2", "Reviewer Two", "NEEDS_WORK", false)
	items = append(items, both)
	f := newBitbucketPageFake(t, map[int]prPage{0: {Values: items, IsLastPage: true}}, nil, nil)
	a := f.app()
	base := &wire.View{State: ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list"})}

	for _, tc := range []struct {
		filter string
		ids    []string
	}{
		{"all", []string{"pr-1", "pr-2", "pr-3", "pr-4"}},
		{"needs_review", []string{"pr-2", "pr-3", "pr-4"}},
		{"approved", []string{"pr-1"}},
	} {
		res := listAction(t, a, "en", 6, base.State, "focus-filter", map[string]string{"focus": tc.filter})
		sec := sectionByTitle(res.View, textsFor("en").focusFilter)
		want := tc.filter
		if want == "all" {
			want = "all"
		}
		seg := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
		if seg == nil || seg.Value != want {
			t.Fatalf("filter %s segmented = %+v", tc.filter, seg)
		}
		got := rowKeys(res.View.Sections[0])
		if strings.Join(got, ",") != strings.Join(tc.ids, ",") {
			t.Fatalf("filter %s rows = %v, want %v", tc.filter, got, tc.ids)
		}
		if tc.filter != "all" {
			if findComponent(sec.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-focus-filter"
			}) == nil {
				t.Fatalf("filter %s missing clear button", tc.filter)
			}
		}
		cleared := listAction(t, a, "en", 6, res.View.State, "clear-focus-filter", nil)
		if got := rowKeys(cleared.View.Sections[0]); len(got) != 4 {
			t.Fatalf("clear-focus-filter rows = %v", got)
		}
	}
	for _, bad := range []string{"bogus", "needs_work", "", "ALL"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: base.State, Action: "focus-filter", Values: map[string]string{"focus": bad}}}); err == nil {
			t.Errorf("focus-filter accepted %q", bad)
		}
	}
	// Prefix actions are validated strictly.
	for _, bad := range []string{"focus-filter:", "focus-filter:bogus", "focus-filter:needs_work"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, State: base.State, Action: bad}}); err == nil {
			t.Errorf("action %q accepted", bad)
		}
	}
	for _, bad := range []string{"detail:", "detail:0", "detail:-1", "detail:+1", "detail:abc", "detail:042", "detail:" + strings.Repeat("1", 130)} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, State: base.State, Action: bad}}); err == nil {
			t.Errorf("action %q accepted", bad)
		}
	}
	// Prefix focus-filter and detail actions work for older clients without Values.
	old := listAction(t, a, "en", 3, base.State, "focus-filter:needs_review", nil)
	if got := rowKeys(old.View.Sections[0]); len(got) != 3 {
		t.Fatalf("focus-filter:needs_review rows = %v", got)
	}
	detail := listAction(t, a, "en", 3, old.View.State, "detail:2", nil)
	if detail.View.Title != "PR #2" {
		t.Fatalf("detail:2 title = %q", detail.View.Title)
	}
	// Focus actions are rejected outside the list.
	detailState := detail.View.State
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: detailState, Action: "focus-filter", Values: map[string]string{"focus": "approved"}}}); err == nil {
		t.Fatal("focus-filter accepted in detail mode")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: detailState, Action: "clear-focus-filter"}}); err == nil {
		t.Fatal("clear-focus-filter accepted in detail mode")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, State: detailState, Action: "detail:2"}}); err == nil {
		t.Fatal("detail:2 accepted in detail mode")
	}
}

func TestDetailBackPreservesFocusFilterAndScopeResets(t *testing.T) {
	items := []pullRequest{approvedPR(1, "approved one"), needsReviewPR(2, "needs review two")}
	other := []pullRequest{needsReviewPR(9, "other repo PR")}
	f := newBitbucketPageFake(t, map[int]prPage{0: {Values: items, IsLastPage: true}}, nil, nil)
	f.repoPages = map[string]map[int]prPage{"OTHER/other": {0: {Values: other, IsLastPage: true}}}
	a := f.app()
	tx := textsFor("en")

	// Filter then open detail: filter stays in state.
	filtered := listAction(t, a, "en", 6, ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list"}), "focus-filter", map[string]string{"focus": "needs_review"})
	if got := rowKeys(filtered.View.Sections[0]); len(got) != 1 || got[0] != "pr-2" {
		t.Fatalf("filtered rows = %v", got)
	}
	if st := decodePageState(t, filtered.View.State); st.FocusFilter != "needs_review" {
		t.Fatalf("filtered state = %+v", st)
	}
	// Row action for UI version 3 carries detail:<id>.
	rowView, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{Project: "ENG", Repo: "reader", Mode: "list", FocusFilter: "needs_review"})
	if err != nil {
		t.Fatal(err)
	}
	row := findComponent(rowView.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentRow })
	if row == nil || row.Action == nil || row.Action.ID != "detail:2" || row.Action.Values["id"] != "2" {
		t.Fatalf("v3 row action = %+v", row)
	}
	// Open detail keeps the filter in state.
	detail := listAction(t, a, "en", 6, filtered.View.State, "detail", map[string]string{"id": "2"})
	if st := decodePageState(t, detail.View.State); st.Mode != "detail" || st.FocusFilter != "needs_review" || st.PRID != 2 {
		t.Fatalf("detail state = %+v", st)
	}
	// Back returns to the filtered list.
	back := listAction(t, a, "en", 6, detail.View.State, "back", nil)
	if st := decodePageState(t, back.View.State); st.Mode != "list" || st.FocusFilter != "needs_review" {
		t.Fatalf("back state = %+v", st)
	}
	if got := rowKeys(back.View.Sections[0]); len(got) != 1 || got[0] != "pr-2" {
		t.Fatalf("back rows = %v", got)
	}
	seg := findComponent(sectionByTitle(back.View, tx.focusFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "needs_review" {
		t.Fatalf("back segmented = %+v", seg)
	}
	// Switching repository resets the focus filter.
	scoped := listAction(t, a, "en", 6, back.View.State, "scope", map[string]string{"project": "OTHER", "repo": "other"})
	if st := decodePageState(t, scoped.View.State); st.FocusFilter != "" || st.Project != "OTHER" || st.Repo != "other" {
		t.Fatalf("scope state = %+v", st)
	}
	if got := rowKeys(scoped.View.Sections[0]); len(got) != 1 || got[0] != "pr-9" {
		t.Fatalf("scope rows = %v", got)
	}
	seg = findComponent(sectionByTitle(scoped.View, tx.focusFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "all" {
		t.Fatalf("scope segmented = %+v", seg)
	}
	// Search preserves the filter.
	searched := listAction(t, a, "en", 6, filtered.View.State, "search", map[string]string{"q": "needs"})
	if st := decodePageState(t, searched.View.State); st.FocusFilter != "needs_review" {
		t.Fatalf("search state = %+v", st)
	}
}

func TestPageStateTagsAndBounds(t *testing.T) {
	// Existing pageState JSON tags must stay exactly p, r, q, s, i, m, d.
	raw, err := json.Marshal(pageState{Project: "ENG", Repo: "reader", Query: "q", Start: 1, PRID: 2, Mode: "detail", DraftID: "d", FocusFilter: "approved", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"p":"ENG"`, `"r":"reader"`, `"q":"q"`, `"s":1`, `"i":2`, `"m":"detail"`, `"d":"d"`, `"f":"approved"`, `"x":true`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("pageState JSON missing %s: %s", want, raw)
		}
	}
	// Old client states with only the original tags decode with empty new fields.
	old := decodePageState(t, `{"p":"ENG","r":"reader","q":"old","s":0,"i":0,"m":"list","d":""}`)
	if old.FocusFilter != "" || old.ShowMarkdown || old.Project != "ENG" || old.Query != "old" {
		t.Fatalf("old state decoded = %+v", old)
	}
	// New state tags decode and validate.
	if st := decodePageState(t, `{"p":"ENG","r":"reader","m":"detail","i":42,"f":"approved","x":true}`); st.FocusFilter != "approved" || !st.ShowMarkdown {
		t.Fatalf("new state decoded = %+v", st)
	}
	for _, bad := range []string{
		`{"p":"ENG","r":"reader","m":"list","f":"needs_work"}`,
		`{"p":"ENG","r":"reader","m":"list","x":true}`,
		`{"p":"ENG","r":"reader","m":"list","f":"bogus"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: bad}}); err == nil {
			t.Errorf("readState accepted %s", bad)
		}
	}

	// boundStateForView drops optional fields to fit wire.StateMost.
	hugeQuery := strings.Repeat("q", 30000)
	st := pageState{Project: "ENG", Repo: "reader", Mode: "list", Query: hugeQuery, Start: 50, FocusFilter: "approved", ShowMarkdown: false}
	bounded, encoded := boundStateForView(st)
	if len(encoded) > wire.StateMost || bounded.Query != "" || bounded.FocusFilter != "approved" || bounded.Start != 50 {
		t.Fatalf("list bounded = %+v len=%d", bounded, len(encoded))
	}
	detail := pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, DraftID: "d", Query: hugeQuery, FocusFilter: "approved", ShowMarkdown: true}
	bounded, encoded = boundStateForView(detail)
	if len(encoded) > wire.StateMost || bounded.Mode != "detail" || bounded.PRID != 42 || bounded.DraftID != "d" || !bounded.ShowMarkdown || bounded.Query != "" || bounded.FocusFilter != "approved" {
		t.Fatalf("detail bounded = %+v len=%d", bounded, len(encoded))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: encoded}}); err != nil {
		t.Fatalf("bounded detail state rejected: %v", err)
	}
	// Invalid identity falls back to the empty root state.
	if _, raw := boundStateForView(pageState{Mode: "detail", Project: "..", Repo: "reader", PRID: 42}); raw != ext.EncodeState(pageState{}) {
		t.Fatalf("invalid identity fallback = %q", raw)
	}
	if _, raw := boundStateForView(pageState{Mode: "bogus"}); raw != ext.EncodeState(pageState{}) {
		t.Fatalf("invalid mode fallback = %q", raw)
	}

	// Page paths pass CheckView even with an oversized query state.
	pr := focusPR(42, "Review")
	f := newBitbucketPageFake(t, map[int]prPage{0: {Values: []pullRequest{pr}, IsLastPage: true}}, map[int64]pullRequest{42: pr}, nil)
	a := f.app()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Project: "ENG", Repo: "reader", Mode: "list", Query: hugeQuery, FocusFilter: "approved"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("view state exceeds StateMost: %d", len(v.State))
	}
	dv, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, DraftID: "d", Query: hugeQuery, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(dv); err != nil {
		t.Fatal(err)
	}
	if len(dv.State) > wire.StateMost {
		t.Fatalf("detail view state exceeds StateMost: %d", len(dv.State))
	}
}

func TestListSearchCombinesWithFocusFilter(t *testing.T) {
	items := []pullRequest{
		approvedPR(1, "Fix login bug"),
		needsReviewPR(2, "Fix login layout"),
		needsReviewPR(3, "Docs update"),
		approvedPR(4, "Docs approved"),
	}
	f := newBitbucketPageFake(t, map[int]prPage{0: {Values: items, IsLastPage: true}}, nil, nil)
	a := f.app()
	tx := textsFor("en")
	render := func(st pageState) *wire.View {
		t.Helper()
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	activeText := func(v *wire.View) string {
		t.Helper()
		sec := sectionByTitle(v, tx.focusFilter)
		if sec == nil {
			t.Fatal("missing focus filter section")
		}
		text := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
		if text == nil {
			t.Fatal("missing active focus filter text")
		}
		return text.Text
	}

	// Query alone filters the loaded rows by title, case-insensitively.
	v := render(pageState{Project: "ENG", Repo: "reader", Mode: "list", Query: "LOGIN"})
	if got := rowKeys(v.Sections[0]); strings.Join(got, ",") != "pr-1,pr-2" {
		t.Fatalf("query rows = %v, want [pr-1 pr-2]", got)
	}
	if v.Sections[0].Title != fmt.Sprintf(tx.results, 2) {
		t.Fatalf("query section title = %q", v.Sections[0].Title)
	}
	if got, want := activeText(v), fmt.Sprintf(tx.activeFocusFilter, tx.focusAll, 2); got != want {
		t.Fatalf("query active text = %q, want %q", got, want)
	}

	// Query and focus filter combine; counts reflect the intersection.
	v = render(pageState{Project: "ENG", Repo: "reader", Mode: "list", Query: "login", FocusFilter: "needs_review"})
	if got := rowKeys(v.Sections[0]); strings.Join(got, ",") != "pr-2" {
		t.Fatalf("combined rows = %v, want [pr-2]", got)
	}
	if v.Sections[0].Title != fmt.Sprintf(tx.results, 1) {
		t.Fatalf("combined section title = %q", v.Sections[0].Title)
	}
	if got, want := activeText(v), fmt.Sprintf(tx.activeFocusFilter, tx.focusNeedsReview, 1); got != want {
		t.Fatalf("combined active text = %q, want %q", got, want)
	}
	seg := findComponent(sectionByTitle(v, tx.focusFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "needs_review" {
		t.Fatalf("combined segmented = %+v", seg)
	}

	v = render(pageState{Project: "ENG", Repo: "reader", Mode: "list", Query: "docs", FocusFilter: "approved"})
	if got := rowKeys(v.Sections[0]); strings.Join(got, ",") != "pr-4" {
		t.Fatalf("docs+approved rows = %v, want [pr-4]", got)
	}
	if v.Sections[0].Title != fmt.Sprintf(tx.results, 1) || !strings.Contains(activeText(v), "1 matching") {
		t.Fatalf("docs+approved counts: title=%q active=%q", v.Sections[0].Title, activeText(v))
	}

	// Zero combined matches show the focus empty wording and zero counts.
	v = render(pageState{Project: "ENG", Repo: "reader", Mode: "list", Query: "layout", FocusFilter: "approved"})
	empty := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
	if empty == nil || empty.Title != tx.noFocusMatches {
		t.Fatalf("combined empty = %+v, want %q", empty, tx.noFocusMatches)
	}
	if v.Sections[0].Title != fmt.Sprintf(tx.results, 0) {
		t.Fatalf("combined empty title = %q", v.Sections[0].Title)
	}
	if got, want := activeText(v), fmt.Sprintf(tx.activeFocusFilter, tx.focusApproved, 0); got != want {
		t.Fatalf("combined empty active text = %q, want %q", got, want)
	}

	// Zero query-only matches show the query empty wording and zero count.
	v = render(pageState{Project: "ENG", Repo: "reader", Mode: "list", Query: "nomatch"})
	empty = findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
	if empty == nil || empty.Title != tx.noQueryMatches {
		t.Fatalf("query empty = %+v, want %q", empty, tx.noQueryMatches)
	}
	if v.Sections[0].Title != fmt.Sprintf(tx.results, 0) {
		t.Fatalf("query empty title = %q", v.Sections[0].Title)
	}

	// The search action keeps the active focus filter and combines with it.
	filtered := listAction(t, a, "en", 6, ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list", FocusFilter: "approved"}), "search", map[string]string{"q": "docs"})
	if got := rowKeys(filtered.View.Sections[0]); strings.Join(got, ",") != "pr-4" {
		t.Fatalf("search action rows = %v, want [pr-4]", got)
	}
	if st := decodePageState(t, filtered.View.State); st.Query != "docs" || st.FocusFilter != "approved" {
		t.Fatalf("search action state = %+v", st)
	}
	if filtered.View.Sections[0].Title != fmt.Sprintf(tx.results, 1) {
		t.Fatalf("search action title = %q", filtered.View.Sections[0].Title)
	}
}

func TestListSearchAndFocusEmptyWordingWithMorePages(t *testing.T) {
	page1 := make([]pullRequest, 0, 50)
	for i := int64(1); i <= 50; i++ {
		page1 = append(page1, approvedPR(i, fmt.Sprintf("alpha %d", i)))
	}
	f := newBitbucketPageFake(t, map[int]prPage{
		0:  {Values: page1, NextPageStart: intPtr(50)},
		50: {Values: []pullRequest{needsReviewPR(51, "beta 51")}, IsLastPage: true},
	}, nil, nil)
	a := f.app()
	tx := textsFor("en")
	for _, tc := range []struct {
		state pageState
		want  string
	}{
		{pageState{Project: "ENG", Repo: "reader", Mode: "list", Query: "beta"}, tx.noQueryMatchesMorePages},
		{pageState{Project: "ENG", Repo: "reader", Mode: "list", Query: "beta", FocusFilter: "needs_review"}, tx.noFocusMatchesMorePages},
	} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, tc.state)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if findComponent(v.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentText && c.Text == tc.want
		}) == nil {
			t.Fatalf("state %+v missing %q: %+v", tc.state, tc.want, v.Sections[0].Items)
		}
		if v.Sections[0].More == nil {
			t.Fatalf("state %+v missing More", tc.state)
		}
	}
}

func TestListMoreOmittedWhenNextPageStateExceedsLimit(t *testing.T) {
	base := pageState{Project: "ENG", Repo: "reader", Mode: "list"}
	st := base
	st.Query = strings.Repeat("a", wire.StateMost)
	excess := len(ext.EncodeState(st)) - wire.StateMost
	st.Query = strings.Repeat("a", len(st.Query)-excess)
	if got := len(ext.EncodeState(st)); got != wire.StateMost {
		t.Fatalf("current state length = %d, want %d", got, wire.StateMost)
	}
	f := newBitbucketPageFake(t, map[int]prPage{
		0:  {Values: []pullRequest{listPR(1, st.Query+" one")}, NextPageStart: intPtr(50)},
		50: {Values: []pullRequest{listPR(2, "a two")}, IsLastPage: true},
	}, nil, nil)
	a := f.app()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatalf("More mounted when next state would exceed StateMost: %+v", v.Sections[0].More)
	}
	if len(rowKeys(v.Sections[0])) != 1 {
		t.Fatalf("rows missing: %+v", v.Sections[0].Items)
	}
	// Shrink the query so the next page state fits and More is offered again.
	st.Query = strings.Repeat("a", len(st.Query)-10)
	v, err = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More == nil {
		t.Fatal("More missing when the next page state fits")
	}
}
