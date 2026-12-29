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
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type focusPageYouTrack struct {
	srv      *httptest.Server
	mu       sync.Mutex
	paths    []string
	pages    map[int][]issue
	byID     map[string]issue
	comments map[string][]comment
	projects []project
}

func newFocusPageYouTrack(t *testing.T, pages map[int][]issue, byID map[string]issue, comments map[string][]comment, projects []project) *focusPageYouTrack {
	t.Helper()
	f := &focusPageYouTrack{pages: pages, byID: byID, comments: comments, projects: projects}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/issues":
			skip, _ := strconv.Atoi(r.URL.Query().Get("$skip"))
			batch := f.pages[skip]
			if batch == nil {
				batch = []issue{}
			}
			_ = json.NewEncoder(w).Encode(batch)
		case strings.HasPrefix(r.URL.Path, "/api/issues/") && strings.HasSuffix(r.URL.Path, "/comments"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/issues/"), "/comments")
			list := f.comments[id]
			if list == nil {
				list = []comment{}
			}
			_ = json.NewEncoder(w).Encode(list)
		case strings.HasPrefix(r.URL.Path, "/api/issues/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/issues/")
			item, ok := f.byID[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(item)
		case r.URL.Path == "/api/admin/projects":
			skip, _ := strconv.Atoi(r.URL.Query().Get("$skip"))
			if skip >= len(f.projects) {
				_ = json.NewEncoder(w).Encode([]project{})
				return
			}
			end := min(skip+100, len(f.projects))
			_ = json.NewEncoder(w).Encode(f.projects[skip:end])
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *focusPageYouTrack) app(now time.Time) *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return now }}
}

func focusPageIssues(now time.Time) ([]issue, map[string]issue, map[string][]comment) {
	ms := now.UnixMilli()
	day := int64(24 * time.Hour / time.Millisecond)
	items := []issue{
		focusIssue("2-1", "READ-1", "Recent discussed", "0-7", "Reading", "READ", ms-int64(time.Hour/time.Millisecond), 2),
		focusIssue("2-2", "READ-2", "Old discussed", "0-7", "Reading", "READ", ms-10*day, 1),
		focusIssue("2-3", "READ-3", "Recent plain", "0-7", "Reading", "READ", ms-2*day, 0),
		focusIssue("2-4", "READ-4", "Old plain", "0-7", "Reading", "READ", ms-20*day, 0),
		focusIssue("2-5", "READ-5", "Future plain", "0-7", "Reading", "READ", ms+int64(time.Hour/time.Millisecond), 0),
	}
	byID := map[string]issue{}
	for _, item := range items {
		byID[item.ID] = item
	}
	comments := map[string][]comment{
		"2-1": {{ID: "c1", Text: "Looks good", Author: &user{Name: "Ann"}, Created: ms}, {ID: "c2", Text: "Deleted", Deleted: true}},
	}
	return items, byID, comments
}

func focusPageSection(v *wire.View, title string) *wire.Section {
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

func focusPageFind(items []wire.Component, pred func(wire.Component) bool) *wire.Component {
	for i := range items {
		if pred(items[i]) {
			return &items[i]
		}
	}
	return nil
}

func focusPageRowKeys(section *wire.Section) []string {
	if section == nil {
		return nil
	}
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func focusPageDecodeState(t *testing.T, raw string) pageState {
	t.Helper()
	var st pageState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("decode state %q: %v", raw, err)
	}
	return st
}

func focusPageComponentCount(v *wire.View) int {
	n := 0
	for _, section := range v.Sections {
		n += len(section.Items)
	}
	return n
}

func TestIssueListFocusFilterAcrossLocalesVersionsAndActions(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	items, byID, comments := focusPageIssues(now)
	f := newFocusPageYouTrack(t, map[int][]issue{0: items}, byID, comments, []project{{ID: "0-7", Name: "Reading", ShortName: "READ"}})
	a := f.app(now)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC"}}
			v, err := a.page(t.Context(), r, pageState{})
			if err != nil {
				t.Fatalf("%s v%d list: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			if n := focusPageComponentCount(v); n > wire.ItemsMost {
				t.Fatalf("%s v%d components = %d", locale, version, n)
			}
			if keys := focusPageRowKeys(&v.Sections[0]); len(keys) != 5 {
				t.Fatalf("%s v%d all rows = %v", locale, version, keys)
			}
			sec := focusPageSection(v, tx.focusFilter)
			if sec == nil {
				t.Fatalf("%s v%d missing filter section", locale, version)
			}
			active := focusPageFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if active == nil || !strings.Contains(active.Text, tx.focusAll) || !strings.Contains(active.Text, "5") {
				t.Fatalf("%s v%d active text = %+v", locale, version, active)
			}
			if version >= minSegmentedUIVersion {
				seg := focusPageFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if seg == nil || seg.Name != "focus" || seg.Action == nil || seg.Action.ID != "focus-filter" || seg.Value != "all" {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				if len(seg.Choices) != 3 || seg.Choices[0].Value != "all" || seg.Choices[1].Value != "recent" || seg.Choices[2].Value != "discussed" {
					t.Fatalf("%s v%d choices = %+v", locale, version, seg.Choices)
				}
				if seg.Choices[0].Title != tx.focusAll || seg.Choices[1].Title != tx.focusRecent || seg.Choices[2].Title != tx.focusDiscussed {
					t.Fatalf("%s v%d choice titles = %+v", locale, version, seg.Choices)
				}
				if focusPageFind(sec.Items, func(c wire.Component) bool {
					return c.Action != nil && strings.HasPrefix(c.Action.ID, focusFilterActionPrefix)
				}) != nil {
					t.Fatalf("%s v%d segmented page still has colon filter buttons", locale, version)
				}
			} else {
				if focusPageFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
					t.Fatalf("%s v%d old app got segmented", locale, version)
				}
				for _, want := range []struct{ id, value string }{
					{"focus-filter:all", "all"},
					{"focus-filter:recent", "recent"},
					{"focus-filter:discussed", "discussed"},
				} {
					btn := focusPageFind(sec.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == want.id
					})
					if btn == nil || btn.Action.Values["focus"] != want.value {
						t.Fatalf("%s v%d missing button %s: %+v", locale, version, want.id, sec.Items)
					}
				}
			}
			if focusPageFind(sec.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-focus-filter" }) != nil {
				t.Fatalf("%s v%d clear button shown without active filter", locale, version)
			}
			row := v.Sections[0].Items[0]
			if row.Action == nil {
				t.Fatalf("%s v%d row missing action", locale, version)
			}
			if version < minActionValuesUIVersion {
				if row.Action.ID != "detail:2-1" {
					t.Fatalf("%s v%d row action = %q, want detail:2-1", locale, version, row.Action.ID)
				}
			} else if row.Action.ID != "detail" || row.Action.Values["id"] != "2-1" {
				t.Fatalf("%s v%d row action = %+v", locale, version, row.Action)
			}

			var filtered *wire.ActionResult
			if version < minActionValuesUIVersion {
				filtered, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC", Action: "focus-filter:recent", State: v.State}})
			} else {
				filtered, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC", Action: "focus-filter", State: v.State, Values: map[string]string{"focus": "recent"}}})
			}
			if err != nil || filtered.View == nil {
				t.Fatalf("%s v%d recent filter: %v %+v", locale, version, err, filtered)
			}
			if err := wire.CheckView(filtered.View); err != nil {
				t.Fatalf("%s v%d recent CheckView: %v", locale, version, err)
			}
			if keys := focusPageRowKeys(&filtered.View.Sections[0]); strings.Join(keys, ",") != "issue-2-1,issue-2-3" {
				t.Fatalf("%s v%d recent rows = %v", locale, version, keys)
			}
			if st := focusPageDecodeState(t, filtered.View.State); st.FocusFilter != "recent" {
				t.Fatalf("%s v%d state = %+v", locale, version, st)
			}
			fsec := focusPageSection(filtered.View, tx.focusFilter)
			active = focusPageFind(fsec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if active == nil || !strings.Contains(active.Text, tx.focusRecent) || !strings.Contains(active.Text, "2") {
				t.Fatalf("%s v%d recent active text = %+v", locale, version, active)
			}
			if focusPageFind(fsec.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-focus-filter" }) == nil {
				t.Fatalf("%s v%d clear button missing", locale, version)
			}
			if version >= minSegmentedUIVersion {
				seg := focusPageFind(fsec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if seg == nil || seg.Value != "recent" {
					t.Fatalf("%s v%d active segmented = %+v", locale, version, seg)
				}
			}

			discussedAction := "focus-filter"
			if version < minActionValuesUIVersion {
				discussedAction = "focus-filter:discussed"
			}
			discussed, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC", Action: discussedAction, State: filtered.View.State, Values: map[string]string{"focus": "discussed"}}})
			if err != nil || discussed.View == nil {
				t.Fatalf("%s v%d discussed: %v %+v", locale, version, err, discussed)
			}
			if keys := focusPageRowKeys(&discussed.View.Sections[0]); strings.Join(keys, ",") != "issue-2-1,issue-2-2" {
				t.Fatalf("%s v%d discussed rows = %v", locale, version, keys)
			}
			if st := focusPageDecodeState(t, discussed.View.State); st.FocusFilter != "discussed" {
				t.Fatalf("%s v%d discussed state = %+v", locale, version, st)
			}
			cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC", Action: "clear-focus-filter", State: discussed.View.State}})
			if err != nil || cleared.View == nil {
				t.Fatalf("%s v%d clear: %v %+v", locale, version, err, cleared)
			}
			if err := wire.CheckView(cleared.View); err != nil {
				t.Fatalf("%s v%d clear CheckView: %v", locale, version, err)
			}
			if keys := focusPageRowKeys(&cleared.View.Sections[0]); len(keys) != 5 {
				t.Fatalf("%s v%d cleared rows = %v", locale, version, keys)
			}
			if st := focusPageDecodeState(t, cleared.View.State); st.FocusFilter != "" {
				t.Fatalf("%s v%d clear state = %+v", locale, version, st)
			}
			if focusPageFind(focusPageSection(cleared.View, tx.focusFilter).Items, func(c wire.Component) bool {
				return c.Action != nil && c.Action.ID == "clear-focus-filter"
			}) != nil {
				t.Fatalf("%s v%d clear button remained after clear", locale, version)
			}
		}
	}
}

func TestFocusFilterLongTitlesUseButtonsAndColonActionIDs(t *testing.T) {
	tx := *textsFor("en")
	tx.focusAll = "All issues with any state"
	tx.focusRecent = "Recently updated issues only"
	tx.focusDiscussed = "Issues with discussions"
	for _, tc := range []struct {
		version   int
		wantID    string
		segmented bool
	}{
		{1, "focus-filter:all", false},
		{2, "focus-filter:all", false},
		{3, "focus-filter:all", false},
		{4, "focus-filter", false},
		{6, "focus-filter", false},
	} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: tc.version}}
		sec := focusFilterSection(r, &tx, "", 5)
		if got := focusPageFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }); (got != nil) != tc.segmented {
			t.Fatalf("v%d segmented = %v, want %v", tc.version, got != nil, tc.segmented)
		}
		btn := focusPageFind(sec.Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.Values["focus"] == "all"
		})
		if btn == nil || btn.Action.ID != tc.wantID {
			t.Fatalf("v%d all button = %+v, want id %q", tc.version, btn, tc.wantID)
		}
	}
	short := textsFor("en")
	for _, tc := range []struct {
		version   int
		segmented bool
	}{{1, false}, {2, true}, {3, true}, {4, true}, {6, true}} {
		sec := focusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: tc.version}}, short, "", 0)
		if got := focusPageFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }); (got != nil) != tc.segmented {
			t.Fatalf("short v%d segmented = %v, want %v", tc.version, got != nil, tc.segmented)
		}
	}
}

func TestFocusFilterPreservedAcrossDetailCreateAndBack(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	items, byID, comments := focusPageIssues(now)
	f := newFocusPageYouTrack(t, map[int][]issue{0: items}, byID, comments, []project{{ID: "0-7", Name: "Reading", ShortName: "READ"}})
	a := f.app(now)
	list, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{FocusFilter: "recent"})
	if err != nil {
		t.Fatal(err)
	}
	if keys := focusPageRowKeys(&list.Sections[0]); strings.Join(keys, ",") != "issue-2-1,issue-2-3" {
		t.Fatalf("filtered rows = %v", keys)
	}
	row := list.Sections[0].Items[0]
	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: row.Action.ID, State: list.State, Values: row.Action.Values}})
	if err != nil || detail.View == nil {
		t.Fatalf("detail: %v %+v", err, detail)
	}
	if err := wire.CheckView(detail.View); err != nil {
		t.Fatalf("detail CheckView: %v", err)
	}
	if st := focusPageDecodeState(t, detail.View.State); st.Mode != "detail" || st.IssueID != "2-1" || st.FocusFilter != "recent" {
		t.Fatalf("detail state = %+v", st)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "back", State: detail.View.State}})
	if err != nil || back.View == nil {
		t.Fatalf("back from detail: %v %+v", err, back)
	}
	if st := focusPageDecodeState(t, back.View.State); st.Mode != "" || st.FocusFilter != "recent" {
		t.Fatalf("back from detail state = %+v", st)
	}
	if keys := focusPageRowKeys(&back.View.Sections[0]); strings.Join(keys, ",") != "issue-2-1,issue-2-3" {
		t.Fatalf("back rows = %v", keys)
	}

	// Create flow keeps the filter through projects, create, review and back.
	createBtn := focusPageFind(list.Sections[len(list.Sections)-1].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "projects" })
	if createBtn == nil || createBtn.Action.Push == nil {
		t.Fatalf("create push missing: %+v", list.Sections)
	}
	if push := focusPageDecodeState(t, createBtn.Action.Push.State); push.Mode != "projects" || push.FocusFilter != "recent" {
		t.Fatalf("projects push state = %+v", push)
	}
	projects, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "projects", State: list.State}})
	if err != nil || projects.View == nil {
		t.Fatalf("projects: %v %+v", err, projects)
	}
	if st := focusPageDecodeState(t, projects.View.State); st.Mode != "projects" || st.FocusFilter != "recent" {
		t.Fatalf("projects state = %+v", st)
	}
	projRow := focusPageFind(projects.View.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "create" })
	if projRow == nil || projRow.Action.Push == nil {
		t.Fatalf("project create push missing: %+v", projects.View.Sections[0].Items)
	}
	createPush := focusPageDecodeState(t, projRow.Action.Push.State)
	if createPush.Mode != "create" || createPush.ProjectID != "0-7" || createPush.FocusFilter != "recent" || validDraftID(createPush.DraftID) != nil {
		t.Fatalf("create push state = %+v", createPush)
	}
	createView, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: projRow.Action.Push.State}})
	if err != nil {
		t.Fatalf("create view: %v", err)
	}
	if err := wire.CheckView(createView); err != nil {
		t.Fatalf("create CheckView: %v", err)
	}
	if st := focusPageDecodeState(t, createView.State); st.Mode != "create" || st.ProjectID != "0-7" || st.FocusFilter != "recent" {
		t.Fatalf("create state = %+v", st)
	}
	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create", State: createView.State,
		Values: map[string]string{"project_id": "0-7", "summary": "Keep filter", "description": "Body"},
	}})
	if err != nil || review.View == nil {
		t.Fatalf("review: %v %+v", err, review)
	}
	if st := focusPageDecodeState(t, review.View.State); st.Mode != "review-create" || st.FocusFilter != "recent" || st.Summary != "Keep filter" || st.Description != "Body" || st.DraftID != createPush.DraftID {
		t.Fatalf("review state = %+v", st)
	}
	edit, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "create", State: review.View.State}})
	if err != nil || edit.View == nil {
		t.Fatalf("back to create: %v %+v", err, edit)
	}
	if st := focusPageDecodeState(t, edit.View.State); st.Mode != "create" || st.FocusFilter != "recent" || st.Summary != "Keep filter" || st.Description != "Body" || st.DraftID != createPush.DraftID {
		t.Fatalf("create after review back = %+v", st)
	}
	backToList, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "back", State: edit.View.State}})
	if err != nil || backToList.View == nil {
		t.Fatalf("back to list: %v %+v", err, backToList)
	}
	if st := focusPageDecodeState(t, backToList.View.State); st.Mode != "" || st.FocusFilter != "recent" {
		t.Fatalf("list after create back = %+v", st)
	}
	if keys := focusPageRowKeys(&backToList.View.Sections[0]); strings.Join(keys, ",") != "issue-2-1,issue-2-3" {
		t.Fatalf("list after create back rows = %v", keys)
	}
}

func TestStateDegradationPreservesIdentityCoreAndFallbackRoot(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	items, byID, comments := focusPageIssues(now)
	f := newFocusPageYouTrack(t, map[int][]issue{0: items}, byID, comments, []project{{ID: "0-7", Name: "Reading", ShortName: "READ"}})
	a := f.app(now)
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}

	listHuge := pageState{Mode: "", Skip: 50, ProjectName: strings.Repeat("N", wire.StateMost), FocusFilter: "recent"}
	bound, raw := boundStateForView(listHuge)
	if len(raw) > wire.StateMost || bound.Mode != "" || bound.ProjectName != "" || bound.FocusFilter != "recent" || bound.Skip != 50 {
		t.Fatalf("list degraded = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded list state rejected: %v", err)
	}
	nextList, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(nextList) != nil {
		t.Fatalf("next list page: %v %v", err, wire.CheckView(nextList))
	}

	detailHuge := pageState{Mode: "detail", IssueID: "2-1", Skip: 50, ProjectName: strings.Repeat("N", wire.StateMost), FocusFilter: "recent", ShowMarkdown: true}
	bound, raw = boundStateForView(detailHuge)
	if len(raw) > wire.StateMost || bound.Mode != "detail" || bound.IssueID != "2-1" || bound.ProjectName != "" || bound.ShowMarkdown || bound.FocusFilter != "recent" {
		t.Fatalf("detail degraded = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded detail state rejected: %v", err)
	}
	nextDetail, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(nextDetail) != nil {
		t.Fatalf("next detail page: %v %v", err, wire.CheckView(nextDetail))
	}

	createDisplay := pageState{Mode: "create", ProjectID: "0-7", ProjectName: strings.Repeat("N", wire.StateMost), DraftID: "draft-1", Summary: "Keep title", Description: "Keep body", FocusFilter: "discussed"}
	bound, raw = boundStateForView(createDisplay)
	if len(raw) > wire.StateMost || bound.Mode != "create" || bound.ProjectID != "0-7" || bound.DraftID != "draft-1" || bound.Summary != "Keep title" || bound.Description != "Keep body" || bound.ProjectName != "" {
		t.Fatalf("create display degradation = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded create state rejected: %v", err)
	}

	reviewDisplay := pageState{Mode: "review-create", ProjectID: "0-7", ProjectName: strings.Repeat("N", wire.StateMost), DraftID: "draft-1", Summary: "Keep title", Description: "Keep body", FocusFilter: "recent"}
	bound, raw = boundStateForView(reviewDisplay)
	if len(raw) > wire.StateMost || bound.Mode != "review-create" || bound.ProjectID != "0-7" || bound.DraftID != "draft-1" || bound.Summary != "Keep title" || bound.Description != "Keep body" || bound.ProjectName != "" {
		t.Fatalf("review display degradation = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded review state rejected: %v", err)
	}

	createHuge := pageState{Mode: "create", ProjectID: "0-7", DraftID: "draft-1", Summary: "Big", Description: strings.Repeat("详", maxDescriptionChars)}
	if bound, raw := boundStateForView(createHuge); raw != "{}" || bound.Mode != "" || bound.Description != "" {
		t.Fatalf("oversized create core = %+v raw=%q, want root state", bound, raw)
	}
	reviewHuge := pageState{Mode: "review-create", ProjectID: "0-7", DraftID: "draft-1", Summary: strings.Repeat("题", maxSummaryChars), Description: strings.Repeat("详", maxDescriptionChars)}
	if bound, raw := boundStateForView(reviewHuge); raw != "{}" || bound.Mode != "" || bound.Summary != "" {
		t.Fatalf("oversized review core = %+v raw=%q, want root state", bound, raw)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: "{}"}}); err != nil {
		t.Fatalf("empty root fallback rejected: %v", err)
	}

	// Missing required identity never produces an invalid state.
	for name, raw := range map[string]string{
		"detail missing issue":   encodeStateForView(pageState{Mode: "detail", ProjectName: strings.Repeat("N", wire.StateMost)}),
		"detail invalid issue":   encodeStateForView(pageState{Mode: "detail", IssueID: "a/b"}),
		"create missing project": encodeStateForView(pageState{Mode: "create", DraftID: "d1"}),
		"create invalid project": encodeStateForView(pageState{Mode: "create", ProjectID: "../x", DraftID: "d1"}),
	} {
		if raw != "{}" {
			t.Fatalf("%s state = %q, want {}", name, raw)
		}
	}
	fallback := detailViewWithToken(r, pageState{Mode: "detail", IssueID: strings.Repeat("i", wire.StateMost)}, sampleIssue(), nil, "")
	if err := wire.CheckView(fallback); err != nil {
		t.Fatalf("fallback detail CheckView: %v", err)
	}
	if fallback.State != "{}" {
		t.Fatalf("fallback state = %q, want {}", fallback.State)
	}
	if got := encodeStateForView(pageState{Mode: "detail", IssueID: strings.Repeat("i", wire.StateMost)}); got != "{}" {
		t.Fatalf("detail fallback state = %q, want {}", got)
	}

	// Push states are bounded and never drop ProjectID or DraftID.
	pushState, ok := encodePushState(pageState{Mode: "create", ProjectID: "0-7", ProjectName: strings.Repeat("N", wire.StateMost), DraftID: "draft-1", FocusFilter: "recent"})
	if !ok || len(pushState) > wire.StateMost {
		t.Fatalf("create push state = %q ok=%v", pushState, ok)
	}
	push := focusPageDecodeState(t, pushState)
	if push.Mode != "create" || push.ProjectID != "0-7" || push.DraftID != "draft-1" || push.FocusFilter != "recent" {
		t.Fatalf("create push decoded = %+v", push)
	}
	if _, ok := encodePushState(pageState{Mode: "create", ProjectID: strings.Repeat("p", wire.StateMost), DraftID: "draft-1"}); ok {
		t.Fatal("oversized create identity push unexpectedly fit")
	}
}

func TestFilteredListDoesNotFalseDiscloseTruncationAndHonestZeroMatches(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ms := now.UnixMilli()
	old := ms - int64(30*24*time.Hour/time.Millisecond)
	// 251 loaded issues: one recent, the rest old without comments, so the
	// server has an unloaded page beyond the 250-row view cap.
	page0 := make([]issue, 0, 50)
	for i := 0; i < 50; i++ {
		page0 = append(page0, focusIssue(fmt.Sprintf("2-%d", i+1), fmt.Sprintf("READ-%d", i+1), fmt.Sprintf("Old %d", i+1), "0-7", "Reading", "READ", old-int64(i), 0))
	}
	page0[0] = focusIssue("2-1", "READ-1", "Recent one", "0-7", "Reading", "READ", ms-1000, 0)
	pages := map[int][]issue{0: page0}
	byID := map[string]issue{}
	for i := 1; i <= 4; i++ {
		batch := make([]issue, 50)
		for j := 0; j < 50; j++ {
			idx := (i-1)*50 + j + 50
			batch[j] = focusIssue(fmt.Sprintf("2-%d", idx+1), fmt.Sprintf("READ-%d", idx+1), fmt.Sprintf("Old %d", idx+1), "0-7", "Reading", "READ", old-int64(idx), 0)
			byID[batch[j].ID] = batch[j]
		}
		pages[i*50] = batch
	}
	// The 251st issue makes the server have more pages.
	pages[250] = []issue{focusIssue("2-251", "READ-251", "Extra", "0-7", "Reading", "READ", old, 0)}
	f := newFocusPageYouTrack(t, pages, byID, nil, nil)
	a := f.app(now)
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}

	recent, err := a.page(t.Context(), r, pageState{Skip: 200, FocusFilter: "recent"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(recent); err != nil {
		t.Fatal(err)
	}
	if keys := focusPageRowKeys(&recent.Sections[0]); strings.Join(keys, ",") != "issue-2-1" {
		t.Fatalf("recent rows = %v", keys)
	}
	var texts []string
	for _, sec := range recent.Sections {
		for _, item := range sec.Items {
			texts = append(texts, item.Title+" "+item.Text)
		}
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, fmt.Sprintf(textsFor("en").filteredTruncated, 250)) {
		t.Fatalf("missing honest filtered truncation notice with loaded count:\n%s", joined)
	}
	if strings.Contains(joined, "Only the first 1 items are shown") {
		t.Fatalf("false truncation notice with filtered count:\n%s", joined)
	}

	zero, err := a.page(t.Context(), r, pageState{Skip: 200, FocusFilter: "discussed"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(zero); err != nil {
		t.Fatal(err)
	}
	if keys := focusPageRowKeys(&zero.Sections[0]); len(keys) != 0 {
		t.Fatalf("discussed rows = %v", keys)
	}
	empty := focusPageFind(zero.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
	if empty == nil || empty.Title != textsFor("en").noFocusMatchesMorePages {
		t.Fatalf("zero-match hint = %+v", empty)
	}
}

func TestReadStateRejectsInvalidFilterAndMarkdownState(t *testing.T) {
	for _, raw := range []string{
		`{"m":"","f":"all"}`,
		`{"m":"detail","i":"2-1","f":"later"}`,
		`{"m":"","x":true}`,
		`{"m":"create","p":"0-7","x":true}`,
		`{"m":"detail","i":"2-1","f":"recent","s":-1}`,
		strings.Repeat("x", wire.StateMost+1),
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
			t.Errorf("readState accepted invalid state %q", raw[:min(len(raw), 80)])
		}
	}
	for _, raw := range []string{
		`{"m":"","f":"recent"}`,
		`{"m":"","f":"discussed"}`,
		`{"m":"detail","i":"2-1","f":"recent","x":true}`,
		`{"m":"create","p":"0-7","d":"d1","f":"recent"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Errorf("readState rejected valid state %q: %v", raw, err)
		}
	}
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	items, byID, comments := focusPageIssues(now)
	f := newFocusPageYouTrack(t, map[int][]issue{0: items}, byID, comments, nil)
	a := f.app(now)
	detailState := ext.EncodeState(pageState{Mode: "detail", IssueID: "2-1"})
	for _, tc := range []struct {
		action string
		state  string
		values map[string]string
	}{
		{"focus-filter", ext.EncodeState(pageState{}), map[string]string{"focus": "bogus"}},
		{"focus-filter:bogus", ext.EncodeState(pageState{}), nil},
		{"focus-filter", detailState, map[string]string{"focus": "recent"}},
		{"clear-focus-filter", detailState, nil},
		{"more", detailState, nil},
		{"more:999", ext.EncodeState(pageState{}), nil},
		{"detail", detailState, map[string]string{"id": "2-1"}},
		{"detail:2-1", detailState, nil},
		{"markdown", ext.EncodeState(pageState{}), nil},
		{"markdown", ext.EncodeState(pageState{Mode: "detail", IssueID: "a/b"}), nil},
		{"review-create", ext.EncodeState(pageState{Mode: "create", ProjectID: "0-7"}), map[string]string{"project_id": "0-7", "summary": ""}},
		{"unknown", ext.EncodeState(pageState{}), nil},
	} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: tc.action, State: tc.state, Values: tc.values}}); err == nil {
			t.Errorf("action %q state %s values %v was accepted", tc.action, tc.state, tc.values)
		}
	}
}

func TestSecretIDsHashedKeysAndNoMarkdownButton(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	secretIssueID := "2-" + testToken
	secretProjectID := "0-" + testToken
	item := focusIssue(secretIssueID, "READ-1", "Visible title", secretProjectID, "Project "+testToken, "SEC", now.UnixMilli(), 1)
	item.Description = "Body with " + testToken
	f := newFocusPageYouTrack(t,
		map[int][]issue{0: {item}},
		map[string]issue{secretIssueID: item},
		map[string][]comment{secretIssueID: {{ID: "c1", Text: "Comment " + testToken, Author: &user{Name: "Ann " + testToken}}}},
		[]project{{ID: secretProjectID, Name: "Project " + testToken, ShortName: "SEC"}},
	)
	a := f.app(now)
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	list, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(list); err != nil {
		t.Fatal(err)
	}
	rawList, _ := json.Marshal(list)
	if strings.Contains(string(rawList), testToken) {
		t.Fatalf("list view leaked secret ID/name: %s", rawList)
	}
	row := list.Sections[0].Items[0]
	if strings.Contains(row.Key, testToken) || row.Action != nil {
		t.Fatalf("secret row key/action = %+v", row)
	}

	projects, err := a.page(t.Context(), r, pageState{Mode: "projects"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(projects); err != nil {
		t.Fatal(err)
	}
	rawProjects, _ := json.Marshal(projects)
	if strings.Contains(string(rawProjects), testToken) {
		t.Fatalf("projects view leaked secret: %s", rawProjects)
	}
	if projRow := projects.Sections[0].Items[0]; projRow.Action != nil || strings.Contains(projRow.Key, testToken) {
		t.Fatalf("secret project row key/action = %+v", projRow)
	}

	detail, err := a.page(t.Context(), r, pageState{Mode: "detail", IssueID: secretIssueID})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	rawDetail, _ := json.Marshal(detail)
	if strings.Contains(string(rawDetail), testToken) {
		t.Fatalf("detail view leaked secret: %s", rawDetail)
	}
	if detail.State != "{}" {
		t.Fatalf("secret detail state = %q, want {}", detail.State)
	}
	if focusPageFind(detail.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil {
		t.Fatalf("secret detail mounted markdown button: %+v", detail.Sections[0].Items)
	}
}

func TestFocusFilterComponentCountStaysWithinItemsMost(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ms := now.UnixMilli()
	items := make([]issue, 250)
	for i := range items {
		items[i] = focusIssue(fmt.Sprintf("2-%d", i+1), fmt.Sprintf("READ-%d", i+1), fmt.Sprintf("Issue %d", i+1), "0-7", "Reading", "READ", ms-int64(i), 0)
	}
	f := newFocusPageYouTrack(t, map[int][]issue{0: items, 250: []issue{focusIssue("2-251", "READ-251", "Extra", "0-7", "Reading", "READ", ms, 0)}}, nil, nil, nil)
	a := f.app(now)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, filter := range []string{"", "recent", "discussed"} {
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, TZ: "UTC"}}, pageState{Skip: 200, FocusFilter: filter})
			if err != nil {
				t.Fatalf("%s %q: %v", locale, filter, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s %q CheckView: %v", locale, filter, err)
			}
			if n := focusPageComponentCount(v); n > wire.ItemsMost {
				t.Fatalf("%s %q components = %d > %d", locale, filter, n, wire.ItemsMost)
			}
			if utf8.RuneCountInString(v.Title) > wire.StringMost {
				t.Fatalf("title too long")
			}
		}
	}
}
