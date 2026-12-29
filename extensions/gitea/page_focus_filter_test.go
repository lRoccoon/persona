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

type pageFakeGitea struct {
	srv      *httptest.Server
	mu       sync.Mutex
	pages    map[int][]pullRequest
	detail   pullRequest
	comments []comment
	posted   []string
	requests []string
}

func newPageFakeGitea(t *testing.T, pages map[int][]pullRequest) *pageFakeGitea {
	t.Helper()
	f := &pageFakeGitea{pages: pages}
	f.detail = samplePR()
	f.detail.Number = 42
	f.detail.ID = 42
	f.comments = []comment{{ID: 1, Body: "Keep the original context.", User: user{Login: "reviewer", FullName: "Example Reviewer"}}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/repos/reading/notes/pulls":
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			items := f.pages[page]
			if items == nil {
				items = []pullRequest{}
			}
			_ = json.NewEncoder(w).Encode(items)
		case "/api/v1/repos/reading/notes/pulls/42":
			_ = json.NewEncoder(w).Encode(f.detail)
		case "/api/v1/repos/reading/notes/issues/42/comments":
			if r.Method == http.MethodPost {
				var in commentRequest
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				f.mu.Lock()
				f.posted = append(f.posted, in.Body)
				f.mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(comment{ID: 2, Body: in.Body, User: user{Login: "reader", FullName: "Reader"}})
				return
			}
			_ = json.NewEncoder(w).Encode(f.comments)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *pageFakeGitea) app(now string) *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time {
		t, _ := parseGiteaTime(now)
		return t
	}}
}

func (f *pageFakeGitea) recorded() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.requests, "\n")
}

func listPR(number int64, title string, draft bool) pullRequest {
	item := makeFocusPR(number, title, "2026-12-28T10:00:00Z")
	item.Draft = focusBoolPtr(draft)
	return item
}

func applyFocusFilterAction(t *testing.T, a *app, locale string, version int, base *wire.View, filter string) *wire.ActionResult {
	t.Helper()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, State: base.State}}
	if version < minActionValuesUIVersion {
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
	pages := map[int][]pullRequest{1: {
		listPR(1, "Ready one", false),
		listPR(2, "Draft two", true),
		listPR(3, "Ready three", false),
	}}
	f := newPageFakeGitea(t, pages)
	a := f.app("2026-12-29T12:00:00Z")
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Owner: "reading", Repo: "notes", Page: 1, Mode: "list"})
			if err != nil {
				t.Fatalf("%s v%d list: %v", locale, version, err)
			}
			if err := wire.CheckView(base); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			sec := sectionByTitle(base, tx.focusFilter)
			if sec == nil {
				t.Fatalf("%s v%d missing focus filter section", locale, version)
			}
			status := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if status == nil || !strings.Contains(status.Text, fmt.Sprintf(tx.activeFocusFilter, tx.focusAll, 3)) {
				t.Fatalf("%s v%d status = %+v", locale, version, status)
			}
			if version >= minSegmentedUIVersion {
				seg := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if seg == nil || seg.Name != "focus" || seg.Value != "all" || seg.Action == nil || seg.Action.ID != "focus-filter" {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				if len(seg.Choices) != 3 || seg.Choices[0].Value != "all" || seg.Choices[0].Title != tx.focusAll ||
					seg.Choices[1].Value != "ready" || seg.Choices[1].Title != tx.focusReady ||
					seg.Choices[2].Value != "draft" || seg.Choices[2].Title != tx.focusDraft {
					t.Fatalf("%s v%d choices = %+v", locale, version, seg.Choices)
				}
				for _, choice := range seg.Choices {
					if choice.Value == "" {
						t.Fatalf("%s v%d empty choice value", locale, version)
					}
				}
			} else {
				if seg := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }); seg != nil {
					t.Fatalf("%s v%d used segmented before UI v2", locale, version)
				}
				for _, value := range []string{"all", "ready", "draft"} {
					btn := findComponent(sec.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == focusFilterActionPrefix+value
					})
					if btn == nil || btn.Action.Values["focus"] != value {
						t.Fatalf("%s v%d missing colon-suffixed button %s: %+v", locale, version, value, sec.Items)
					}
				}
			}
			if clear := findComponent(sec.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-focus-filter"
			}); clear != nil {
				t.Fatalf("%s v%d clear button shown while all selected", locale, version)
			}

			ready := applyFocusFilterAction(t, a, locale, version, base, "ready")
			if err := wire.CheckView(ready.View); err != nil {
				t.Fatalf("%s v%d ready CheckView: %v", locale, version, err)
			}
			if st := decodePageState(t, ready.View.State); st.FocusFilter != "ready" {
				t.Fatalf("%s v%d ready state = %+v", locale, version, st)
			}
			if keys := rowKeys(ready.View.Sections[0]); len(keys) != 2 || keys[0] != "pr-1" || keys[1] != "pr-3" {
				t.Fatalf("%s v%d ready rows = %v", locale, version, keys)
			}
			readySec := sectionByTitle(ready.View, tx.focusFilter)
			readyStatus := findComponent(readySec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if readyStatus == nil || !strings.Contains(readyStatus.Text, fmt.Sprintf(tx.activeFocusFilter, tx.focusReady, 2)) {
				t.Fatalf("%s v%d ready status = %+v", locale, version, readyStatus)
			}
			clearBtn := findComponent(readySec.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-focus-filter"
			})
			if clearBtn == nil || clearBtn.Title != tx.clearFocusFilter {
				t.Fatalf("%s v%d missing clear button: %+v", locale, version, readySec.Items)
			}
			if version >= minSegmentedUIVersion {
				seg := findComponent(readySec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if seg == nil || seg.Value != "ready" {
					t.Fatalf("%s v%d segmented active = %+v", locale, version, seg)
				}
			}

			draft := applyFocusFilterAction(t, a, locale, version, ready.View, "draft")
			if err := wire.CheckView(draft.View); err != nil {
				t.Fatalf("%s v%d draft CheckView: %v", locale, version, err)
			}
			if keys := rowKeys(draft.View.Sections[0]); len(keys) != 1 || keys[0] != "pr-2" {
				t.Fatalf("%s v%d draft rows = %v", locale, version, keys)
			}

			cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "clear-focus-filter", State: draft.View.State}})
			if err != nil || cleared.View == nil {
				t.Fatalf("%s v%d clear: %v %+v", locale, version, err, cleared)
			}
			if err := wire.CheckView(cleared.View); err != nil {
				t.Fatalf("%s v%d clear CheckView: %v", locale, version, err)
			}
			if st := decodePageState(t, cleared.View.State); st.FocusFilter != "" {
				t.Fatalf("%s v%d clear state = %+v", locale, version, st)
			}
			if keys := rowKeys(cleared.View.Sections[0]); len(keys) != 3 {
				t.Fatalf("%s v%d clear rows = %v", locale, version, keys)
			}
		}
	}
}

func TestFocusFilterFallsBackToButtonsForLongTitles(t *testing.T) {
	tx := *textsFor("en")
	tx.focusReady = "Ready for review now"
	sec := focusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6}}, &tx, "", 0)
	if findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
		t.Fatalf("long titles still used segmented: %+v", sec.Items)
	}
	for _, value := range []string{"all", "ready", "draft"} {
		btn := findComponent(sec.Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "focus-filter" && c.Action.Values["focus"] == value
		})
		if btn == nil {
			t.Fatalf("missing button %s: %+v", value, sec.Items)
		}
	}
	short := focusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 3}}, textsFor("en"), "", 0)
	if findComponent(short.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) == nil {
		t.Fatalf("UI v3 short titles did not use segmented: %+v", short.Items)
	}
	old := focusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 3}}, &tx, "", 0)
	if findComponent(old.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
		t.Fatalf("UI v3 long titles used segmented: %+v", old.Items)
	}
	if findComponent(old.Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "focus-filter:ready"
	}) == nil {
		t.Fatalf("UI v3 long titles missing colon-suffixed button: %+v", old.Items)
	}
}

func TestListFocusFilterSelectsLoadedPRsAndRejectsBadValues(t *testing.T) {
	pages := map[int][]pullRequest{1: {
		listPR(1, "Ready one", false),
		listPR(2, "Draft two", true),
		listPR(3, "Ready three", false),
	}}
	f := newPageFakeGitea(t, pages)
	a := f.app("2026-12-29T12:00:00Z")
	base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Owner: "reading", Repo: "notes", Page: 1, Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"focus-filter:stale", "focus-filter:ready:"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: action, State: base.State}}); err == nil {
			t.Fatalf("accepted bad focus filter action %q", action)
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: base.State, Values: map[string]string{"focus": "stale"}}}); err == nil {
		t.Fatal("accepted stale focus filter on the list page")
	}
	detailState := ext.EncodeState(pageState{Owner: "reading", Repo: "notes", Page: 1, PRID: 42, Mode: "detail", DraftID: "d1"})
	for _, action := range []string{"focus-filter", "focus-filter:ready", "clear-focus-filter"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: action, State: detailState, Values: map[string]string{"focus": "ready"}}}); err == nil {
			t.Fatalf("accepted %q in detail mode", action)
		}
	}
	all, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: base.State, Values: map[string]string{"focus": "all"}}})
	if err != nil || all.View == nil {
		t.Fatalf("all focus filter: %v %+v", err, all)
	}
	if st := decodePageState(t, all.View.State); st.FocusFilter != "" {
		t.Fatalf("all focus filter state = %+v", st)
	}
	prefixAll, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "focus-filter:all", State: base.State}})
	if err != nil || prefixAll.View == nil {
		t.Fatalf("prefix all focus filter: %v %+v", err, prefixAll)
	}
	if st := decodePageState(t, prefixAll.View.State); st.FocusFilter != "" {
		t.Fatalf("prefix all state = %+v", st)
	}
}

func TestDetailCommentBackPreserveFocusFilter(t *testing.T) {
	f := newPageFakeGitea(t, map[int][]pullRequest{1: {listPR(42, "Focus PR", false)}})
	a := f.app("2026-12-29T12:00:00Z")
	list, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Owner: "reading", Repo: "notes", Page: 1, Mode: "list", FocusFilter: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(list); err != nil {
		t.Fatal(err)
	}
	// UI v6: detail action with Values.
	detailRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "detail", State: list.State, Values: map[string]string{"id": "42"}}})
	if err != nil || detailRes.View == nil {
		t.Fatalf("detail action: %v %+v", err, detailRes)
	}
	if err := wire.CheckView(detailRes.View); err != nil {
		t.Fatal(err)
	}
	st := decodePageState(t, detailRes.View.State)
	if st.Mode != "detail" || st.PRID != 42 || st.FocusFilter != "ready" || st.Page != 1 {
		t.Fatalf("detail state = %+v", st)
	}
	// Comment push state from the detail view preserves the filter.
	var pushState string
	for _, item := range detailRes.View.Sections[0].Items {
		if item.Type == wire.ComponentButton && item.Action != nil && item.Action.ID == "comment" && item.Action.Push != nil {
			pushState = item.Action.Push.State
		}
	}
	if pushState == "" {
		t.Fatal("detail comment button missing bounded push state")
	}
	pushed := decodePageState(t, pushState)
	if pushed.Mode != "comment" || pushed.FocusFilter != "ready" || pushed.DraftID == "" || pushed.PRID != 42 {
		t.Fatalf("comment push state = %+v", pushed)
	}
	// Back from detail keeps the filter.
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "back", State: detailRes.View.State}})
	if err != nil || back.View == nil {
		t.Fatalf("back from detail: %v %+v", err, back)
	}
	if err := wire.CheckView(back.View); err != nil {
		t.Fatal(err)
	}
	if st := decodePageState(t, back.View.State); st.Mode != "list" || st.FocusFilter != "ready" || st.Page != 1 {
		t.Fatalf("back list state = %+v", st)
	}
	// Enter comment, review, and back to comment and list, all keeping the filter.
	comment, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "comment", State: detailRes.View.State}})
	if err != nil || comment.View == nil {
		t.Fatalf("comment action: %v %+v", err, comment)
	}
	if st := decodePageState(t, comment.View.State); st.Mode != "comment" || st.FocusFilter != "ready" || st.DraftID == "" {
		t.Fatalf("comment state = %+v", st)
	}
	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "review-comment", State: comment.View.State, Values: map[string]string{"body": "Looks good."}}})
	if err != nil || review.View == nil {
		t.Fatalf("review-comment: %v %+v", err, review)
	}
	if st := decodePageState(t, review.View.State); st.Mode != "review-comment" || st.FocusFilter != "ready" {
		t.Fatalf("review state = %+v", st)
	}
	backDraft, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "comment", State: review.View.State}})
	if err != nil || backDraft.View == nil {
		t.Fatalf("back to draft: %v %+v", err, backDraft)
	}
	if st := decodePageState(t, backDraft.View.State); st.Mode != "comment" || st.FocusFilter != "ready" || st.Body != "Looks good." {
		t.Fatalf("back-to-draft state = %+v", st)
	}
	backList, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "back", State: backDraft.View.State}})
	if err != nil || backList.View == nil {
		t.Fatalf("back from comment: %v %+v", err, backList)
	}
	if st := decodePageState(t, backList.View.State); st.Mode != "list" || st.FocusFilter != "ready" || st.Body != "" || st.DraftID != "" {
		t.Fatalf("back from comment state = %+v", st)
	}
	// UI v3 uses colon-suffixed detail action ids.
	old, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{Owner: "reading", Repo: "notes", Page: 1, Mode: "list", FocusFilter: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(old); err != nil {
		t.Fatal(err)
	}
	row := old.Sections[0].Items[0]
	if row.Action == nil || row.Action.ID != "detail:42" || row.Action.Values["id"] != "42" {
		t.Fatalf("UI v3 row action = %+v", row.Action)
	}
	oldDetail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "detail:42", State: old.State}})
	if err != nil || oldDetail.View == nil {
		t.Fatalf("detail:42 action: %v %+v", err, oldDetail)
	}
	if st := decodePageState(t, oldDetail.View.State); st.Mode != "detail" || st.PRID != 42 || st.FocusFilter != "ready" {
		t.Fatalf("UI v3 detail state = %+v", st)
	}
}

func TestMoreButtonFitsNextStateAndFilterDoesNotFalseTruncate(t *testing.T) {
	t.Run("filtered matches fewer than loaded do not report truncation", func(t *testing.T) {
		page1 := make([]pullRequest, 0, 50)
		for i := int64(1); i <= 30; i++ {
			page1 = append(page1, listPR(i, fmt.Sprintf("ready-%d", i), false))
		}
		for i := int64(31); i <= 50; i++ {
			page1 = append(page1, listPR(i, fmt.Sprintf("draft-%d", i), true))
		}
		page2 := make([]pullRequest, 0, 10)
		for i := int64(51); i <= 55; i++ {
			page2 = append(page2, listPR(i, fmt.Sprintf("ready-%d", i), false))
		}
		for i := int64(56); i <= 60; i++ {
			page2 = append(page2, listPR(i, fmt.Sprintf("draft-%d", i), true))
		}
		f := newPageFakeGitea(t, map[int][]pullRequest{1: page1, 2: page2})
		a := f.app("2026-12-29T12:00:00Z")
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Owner: "reading", Repo: "notes", Page: 1, Mode: "list", FocusFilter: "ready"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if rows := rowKeys(v.Sections[0]); len(rows) != 30 {
			t.Fatalf("ready rows = %d, want 30", len(rows))
		}
		tx := textsFor("en")
		if findComponent(v.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentText && strings.Contains(c.Text, fmt.Sprintf(tx.filteredTruncated, 50))
		}) != nil {
			t.Fatalf("false filtered truncation notice: %+v", v.Sections[0].Items)
		}
		if v.Sections[0].More == nil {
			t.Fatal("missing More on page 1")
		}
		more, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "more", State: v.State}})
		if err != nil || more.View == nil {
			t.Fatalf("more: %v %+v", err, more)
		}
		if err := wire.CheckView(more.View); err != nil {
			t.Fatal(err)
		}
		if rows := rowKeys(more.View.Sections[0]); len(rows) != 35 {
			t.Fatalf("page 2 ready rows = %d, want 35", len(rows))
		}
		if more.View.Sections[0].More != nil {
			t.Fatal("short final page still offers More")
		}
	})
	t.Run("zero matches with server pages left discloses more pages honestly", func(t *testing.T) {
		page1 := make([]pullRequest, 0, 50)
		for i := int64(1); i <= 50; i++ {
			page1 = append(page1, listPR(i, fmt.Sprintf("ready-%d", i), false))
		}
		f := newPageFakeGitea(t, map[int][]pullRequest{1: page1, 2: {listPR(51, "draft-51", true)}})
		a := f.app("2026-12-29T12:00:00Z")
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Owner: "reading", Repo: "notes", Page: 1, Mode: "list", FocusFilter: "draft"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		tx := textsFor("en")
		empty := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noFocusMatches {
			t.Fatalf("empty = %+v, want %q", empty, tx.noFocusMatches)
		}
		hint := findComponent(v.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentText && strings.Contains(c.Text, tx.noFocusMatchesMorePages)
		})
		if hint == nil {
			t.Fatalf("missing honest more-pages hint: %+v", v.Sections[0].Items)
		}
		if v.Sections[0].More == nil {
			t.Fatal("zero-match filtered page with more pages must still offer More")
		}
	})
	t.Run("zero matches with no server pages left has no more-pages wording", func(t *testing.T) {
		f := newPageFakeGitea(t, map[int][]pullRequest{1: {
			listPR(1, "ready-1", false), listPR(2, "ready-2", false), listPR(3, "ready-3", false),
		}})
		a := f.app("2026-12-29T12:00:00Z")
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Owner: "reading", Repo: "notes", Page: 1, Mode: "list", FocusFilter: "draft"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		tx := textsFor("en")
		empty := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noFocusMatches {
			t.Fatalf("empty = %+v, want %q", empty, tx.noFocusMatches)
		}
		if v.Sections[0].More != nil {
			t.Fatalf("no-more page mounted More: %+v", v.Sections[0].More)
		}
		if hint := findComponent(v.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentText && strings.Contains(c.Text, tx.noFocusMatchesMorePages)
		}); hint != nil {
			t.Fatalf("no-more page claimed more pages: %+v", v.Sections[0].Items)
		}
	})
	t.Run("deep pagination cap truncation and filtered truncation notice", func(t *testing.T) {
		pages := map[int][]pullRequest{}
		for page := 1; page <= 5; page++ {
			items := make([]pullRequest, 0, 50)
			for i := 0; i < 50; i++ {
				number := int64((page-1)*50 + i + 1)
				draft := number > 240
				items = append(items, listPR(number, fmt.Sprintf("pr-%d", number), draft))
			}
			pages[page] = items
		}
		f := newPageFakeGitea(t, pages)
		a := f.app("2026-12-29T12:00:00Z")
		// Page 5 unfiltered: 250 rows, truncated notice, no More, no page 6 request.
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Owner: "reading", Repo: "notes", Page: 5, Mode: "list"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if len(v.Sections[0].Items) != 250 || v.Sections[0].More != nil {
			t.Fatalf("cap rows=%d more=%+v", len(v.Sections[0].Items), v.Sections[0].More)
		}
		tx := textsFor("en")
		foundTruncated := false
		for _, sec := range v.Sections[1:] {
			if len(sec.Items) == 1 && sec.Items[0].Type == wire.ComponentEmpty && sec.Items[0].Title == fmt.Sprintf(tx.truncated, 250) {
				foundTruncated = true
			}
		}
		if !foundTruncated {
			t.Fatalf("missing unfiltered truncation notice: %+v", v.Sections)
		}
		if strings.Contains(f.recorded(), "page=6") {
			t.Fatalf("list loaded past the cap: %s", f.recorded())
		}
		// Page 5 filtered ready: 240 rows, filtered truncation notice, no unfiltered notice section.
		vr, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Owner: "reading", Repo: "notes", Page: 5, Mode: "list", FocusFilter: "ready"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(vr); err != nil {
			t.Fatal(err)
		}
		if rows := rowKeys(vr.Sections[0]); len(rows) != 240 {
			t.Fatalf("filtered rows = %d, want 240", len(rows))
		}
		notice := findComponent(vr.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentText && c.Text == fmt.Sprintf(tx.filteredTruncated, 250)
		})
		if notice == nil {
			t.Fatalf("missing filtered truncation notice: %+v", vr.Sections[0].Items)
		}
		if len(vr.Sections) != 2 {
			t.Fatalf("filtered page mounted extra truncated section: %+v", vr.Sections)
		}
		// Page 5 filtered draft: 10 rows, still filtered truncation notice.
		vd, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Owner: "reading", Repo: "notes", Page: 5, Mode: "list", FocusFilter: "draft"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(vd); err != nil {
			t.Fatal(err)
		}
		if rows := rowKeys(vd.Sections[0]); len(rows) != 10 {
			t.Fatalf("draft rows = %d, want 10", len(rows))
		}
	})
}
