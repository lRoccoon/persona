package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func focusTestNow() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

type pageFakeJira struct {
	srv    *httptest.Server
	mu     sync.Mutex
	tokens []string
	pages  map[string]string
	issues map[string]string
}

func newPageFakeJira(t *testing.T, pages map[string]string, issues map[string]string) *pageFakeJira {
	t.Helper()
	f := &pageFakeJira{pages: pages, issues: issues}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/search/jql":
			token := r.URL.Query().Get("nextPageToken")
			f.mu.Lock()
			f.tokens = append(f.tokens, token)
			f.mu.Unlock()
			body, ok := f.pages[token]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			fmt.Fprint(w, body)
		case strings.HasPrefix(r.URL.Path, "/issue/") && strings.HasSuffix(r.URL.Path, "/comment") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"c1"}`)
		case strings.HasPrefix(r.URL.Path, "/issue/") && r.Method == http.MethodGet:
			key := strings.TrimPrefix(r.URL.Path, "/issue/")
			body, ok := f.issues[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			fmt.Fprint(w, body)
		case r.URL.Path == "/issue" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"10002","key":"ENG-124"}`)
		case r.URL.Path == "/project":
			fmt.Fprint(w, `[{"id":"project-eng","key":"ENG","name":"Engineering"}]`)
		case r.URL.Path == "/issuetype":
			fmt.Fprint(w, `[{"id":"task","name":"Task","subtask":false}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *pageFakeJira) app(now time.Time) *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return now }}
}

func (f *pageFakeJira) requested() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.tokens...)
}

func singlePage(issues []map[string]any) map[string]string {
	return map[string]string{"": focusPageJSON(issues, "", true)}
}

func filterIssueJSON(key, summary, updated string) map[string]any {
	return focusIssueJSON(key, strings.TrimPrefix(key, "ENG-"), summary, "ENG", "Engineering", "High", "To Do", "Task", updated)
}

func filterIssues() []map[string]any {
	return []map[string]any{
		filterIssueJSON("ENG-1", "Recent one", "2026-12-28T10:00:00Z"),
		filterIssueJSON("ENG-2", "Recent boundary", "2026-12-22T12:00:00Z"),
		filterIssueJSON("ENG-3", "Stale one", "2026-12-22T11:59:59Z"),
		filterIssueJSON("ENG-4", "Unknown time", "not-a-date"),
	}
}

func applyFocusFilter(t *testing.T, a *app, locale string, version int, base *wire.View, filter string) *wire.ActionResult {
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
	f := newPageFakeJira(t, singlePage(filterIssues()), map[string]string{})
	a := f.app(focusTestNow())
	loadedWording := map[string]string{"en": "loaded issues", "zh-Hans": "当前已加载工作项", "ja": "読み込み済み課題"}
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
				t.Fatalf("%s v%d list has %d components", locale, version, n)
			}
			if keys := rowKeys(base.Sections[0]); strings.Join(keys, ",") != "issue-ENG-1,issue-ENG-2,issue-ENG-3,issue-ENG-4" {
				t.Fatalf("%s v%d rows = %v", locale, version, keys)
			}
			filter := sectionByTitle(base, tx.focusFilter)
			if filter == nil {
				t.Fatalf("%s v%d missing filter section", locale, version)
			}
			status := findComponent(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if status == nil || !strings.Contains(status.Text, loadedWording[locale]) || !strings.Contains(status.Text, "4") {
				t.Fatalf("%s v%d filter status = %+v", locale, version, status)
			}
			seg := findComponent(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version >= minSegmentedUIVersion {
				if seg == nil {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				if seg.Value != "all" || seg.Name != "focus" || len(seg.Choices) != 3 {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				for i, choice := range seg.Choices {
					want := []string{"all", "recent", "stale"}[i]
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
				for _, value := range []string{"all", "recent", "stale"} {
					btn := findComponent(filter.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.Values["focus"] == value
					})
					if btn == nil || btn.Action.ID != focusFilterActionPrefix+value {
						t.Fatalf("%s v%d missing button %s: %+v", locale, version, value, btn)
					}
				}
			}
			if findComponent(filter.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-focus-filter"
			}) != nil {
				t.Fatalf("%s v%d clear button shown for all filter", locale, version)
			}

			recent := applyFocusFilter(t, a, locale, version, base, "recent")
			if err := wire.CheckView(recent.View); err != nil {
				t.Fatalf("%s v%d recent CheckView: %v", locale, version, err)
			}
			if keys := rowKeys(recent.View.Sections[0]); strings.Join(keys, ",") != "issue-ENG-1,issue-ENG-2" {
				t.Fatalf("%s v%d recent rows = %v", locale, version, keys)
			}
			if st := decodePageState(t, recent.View.State); st.Focus != "recent" {
				t.Fatalf("%s v%d recent state = %+v", locale, version, st)
			}
			ff := sectionByTitle(recent.View, tx.focusFilter)
			if ff == nil {
				t.Fatalf("%s v%d missing filtered section", locale, version)
			}
			fstatus := findComponent(ff.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if fstatus == nil || !strings.Contains(fstatus.Text, tx.focusRecent) || !strings.Contains(fstatus.Text, "2") {
				t.Fatalf("%s v%d filtered status = %+v", locale, version, fstatus)
			}
			clear := findComponent(ff.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-focus-filter"
			})
			if clear == nil || clear.Title != tx.clearFocusFilter {
				t.Fatalf("%s v%d missing clear-focus-filter button: %+v", locale, version, clear)
			}
			if version >= minSegmentedUIVersion {
				fseg := findComponent(ff.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if fseg == nil || fseg.Value != "recent" {
					t.Fatalf("%s v%d segmented after filter = %+v", locale, version, fseg)
				}
			}

			stale := applyFocusFilter(t, a, locale, version, base, "stale")
			if err := wire.CheckView(stale.View); err != nil {
				t.Fatalf("%s v%d stale CheckView: %v", locale, version, err)
			}
			if keys := rowKeys(stale.View.Sections[0]); strings.Join(keys, ",") != "issue-ENG-3" {
				t.Fatalf("%s v%d stale rows = %v", locale, version, keys)
			}
			sf := sectionByTitle(stale.View, tx.focusFilter)
			if sf == nil {
				t.Fatalf("%s v%d missing stale section", locale, version)
			}
			sstatus := findComponent(sf.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if sstatus == nil || !strings.Contains(sstatus.Text, tx.focusStale) || !strings.Contains(sstatus.Text, "1") {
				t.Fatalf("%s v%d stale status = %+v", locale, version, sstatus)
			}

			cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, Action: "clear-focus-filter", State: stale.View.State,
			}})
			if err != nil || cleared.View == nil {
				t.Fatalf("%s v%d clear: %v %+v", locale, version, err, cleared)
			}
			if err := wire.CheckView(cleared.View); err != nil {
				t.Fatalf("%s v%d clear CheckView: %v", locale, version, err)
			}
			if keys := rowKeys(cleared.View.Sections[0]); len(keys) != 4 {
				t.Fatalf("%s v%d cleared rows = %v", locale, version, keys)
			}
			if st := decodePageState(t, cleared.View.State); st.Focus != "" {
				t.Fatalf("%s v%d cleared state = %+v", locale, version, st)
			}
			for _, section := range cleared.View.Sections {
				checkNoRawPlaceholder(t, locale, version, section.Title)
				for _, item := range section.Items {
					checkNoRawPlaceholder(t, locale, version, item.Title)
					checkNoRawPlaceholder(t, locale, version, item.Text)
					checkNoRawPlaceholder(t, locale, version, item.Subtitle)
				}
			}
		}
	}
}

func TestFocusFilterFallsBackToButtonsForLongTitles(t *testing.T) {
	tx := *textsFor("en")
	tx.focusStale = "Needs follow-up later than seven days"
	for _, version := range []int{2, 3, 4, 6} {
		sec := focusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: version}}, &tx, "", 4)
		if sec == nil {
			t.Fatalf("v%d nil filter section", version)
		}
		if findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
			t.Fatalf("v%d rendered segmented with long titles", version)
		}
		for _, value := range []string{"all", "recent", "stale"} {
			btn := findComponent(sec.Items, func(c wire.Component) bool {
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

func TestListFocusFilterSelectsLoadedIssuesAndRejectsBadValues(t *testing.T) {
	f := newPageFakeJira(t, singlePage(filterIssues()), map[string]string{})
	a := f.app(focusTestNow())
	base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	recent := applyFocusFilter(t, a, "en", 6, base, "recent")
	for _, item := range recent.View.Sections[0].Items {
		if item.Key == "issue-ENG-3" || item.Key == "issue-ENG-4" {
			t.Fatalf("stale or unparseable issue matched recent filter: %+v", item)
		}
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
		Locale: "en", UIVersion: 6, Action: "focus-filter", State: ext.EncodeState(pageState{Mode: "detail", IssueKey: "ENG-1"}), Values: map[string]string{"focus": "recent"},
	}}); err == nil {
		t.Fatal("focus-filter accepted in detail mode")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "clear-focus-filter", State: ext.EncodeState(pageState{Mode: "detail", IssueKey: "ENG-1"}),
	}}); err == nil {
		t.Fatal("clear-focus-filter accepted in detail mode")
	}
	// Filtered result smaller than loaded count does not claim truncation.
	text := allViewText(recent.View)
	tx := textsFor("en")
	if strings.Contains(text, tx.limited) || strings.Contains(text, "Only the first") {
		t.Fatalf("filter falsely reported truncation:\n%s", text)
	}
}

func TestDetailCreateBackAndSearchPreserveFocusFilter(t *testing.T) {
	issues := filterIssues()
	byKey := map[string]string{}
	for _, item := range issues {
		raw, _ := json.Marshal(item)
		key, _ := item["key"].(string)
		byKey[key] = string(raw)
	}
	f := newPageFakeJira(t, singlePage(issues), byKey)
	a := f.app(focusTestNow())
	for _, version := range []int{1, 3, 6} {
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatalf("v%d base: %v", version, err)
		}
		filtered := applyFocusFilter(t, a, "en", version, base, "recent")
		row := filtered.View.Sections[0].Items[1]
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
		dst := decodePageState(t, detail.View.State)
		if dst.Mode != "detail" || dst.IssueKey != "ENG-1" || dst.Focus != "recent" {
			t.Fatalf("v%d detail state = %+v", version, dst)
		}
		back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: detail.View.State, Action: "back",
		}})
		if err != nil || back.View == nil {
			t.Fatalf("v%d back: %v %+v", version, err, back)
		}
		if keys := rowKeys(back.View.Sections[0]); strings.Join(keys, ",") != "issue-ENG-1,issue-ENG-2" {
			t.Fatalf("v%d back rows = %v", version, keys)
		}
		if st := decodePageState(t, back.View.State); st.Focus != "recent" {
			t.Fatalf("v%d back state = %+v", version, st)
		}

		createBtn := back.View.Sections[0].Items[0]
		if createBtn.Type != wire.ComponentButton || createBtn.Action == nil || createBtn.Action.Push == nil {
			t.Fatalf("v%d create push missing: %+v", version, createBtn)
		}
		pst := decodePageState(t, createBtn.Action.Push.State)
		if pst.Mode != "create" || pst.DraftID == "" || pst.Focus != "recent" {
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
		if st := decodePageState(t, createView.State); st.Mode != "create" || st.Focus != "recent" {
			t.Fatalf("v%d create state = %+v", version, st)
		}
		backFromCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: createView.State, Action: "back",
		}})
		if err != nil || backFromCreate.View == nil {
			t.Fatalf("v%d back from create: %v", version, err)
		}
		if keys := rowKeys(backFromCreate.View.Sections[0]); strings.Join(keys, ",") != "issue-ENG-1,issue-ENG-2" {
			t.Fatalf("v%d back from create rows = %v", version, keys)
		}
		if st := decodePageState(t, backFromCreate.View.State); st.Focus != "recent" {
			t.Fatalf("v%d back from create state = %+v", version, st)
		}

		created, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: filtered.View.State, Action: "create",
		}})
		if err != nil || created.View == nil {
			t.Fatalf("v%d create action: %v %+v", version, err, created)
		}
		if st := decodePageState(t, created.View.State); st.Mode != "create" || st.Focus != "recent" || st.DraftID == "" {
			t.Fatalf("v%d create action state = %+v", version, st)
		}

		searched, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: filtered.View.State, Action: "search", Values: map[string]string{"q": "recent"},
		}})
		if err != nil || searched.View == nil {
			t.Fatalf("v%d search: %v %+v", version, err, searched)
		}
		if st := decodePageState(t, searched.View.State); st.Focus != "recent" || st.Query != "recent" {
			t.Fatalf("v%d search state = %+v", version, st)
		}
	}

	for _, bad := range []string{
		`{"f":"today"}`,
		`{"x":true}`,
		`{"m":"create","d":"d1","x":true}`,
		`{"m":"detail","k":"..","f":"recent"}`,
		`{"m":"detail","k":"ENG-1","x":true,"f":"bogus"}`,
		`{"m":"review","d":"d1","x":true}`,
		`{"m":"detail"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: bad}}); err == nil {
			t.Fatalf("readState accepted invalid state %s", bad)
		}
	}
	if st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"detail","k":"ENG-1","f":"recent","x":true}`}}); err != nil || st.Focus != "recent" || !st.ShowMarkdown {
		t.Fatalf("readState rejected valid detail state: %+v %v", st, err)
	}
}

func TestListDetailActionColonSuffixBeforeUIVersion4(t *testing.T) {
	issues := filterIssues()
	byKey := map[string]string{}
	for _, item := range issues {
		raw, _ := json.Marshal(item)
		key, _ := item["key"].(string)
		byKey[key] = string(raw)
	}
	f := newPageFakeJira(t, singlePage(issues), byKey)
	a := f.app(focusTestNow())
	for _, version := range []int{1, 3} {
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatalf("v%d base: %v", version, err)
		}
		row := base.Sections[0].Items[1]
		if row.Type != wire.ComponentRow || row.Action == nil {
			t.Fatalf("v%d row action missing: %+v", version, row)
		}
		if row.Action.ID != detailActionPrefix+"ENG-1" || row.Action.Values["id"] != "ENG-1" {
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
		if st := decodePageState(t, res.View.State); st.Mode != "detail" || st.IssueKey != "ENG-1" {
			t.Fatalf("v%d prefixed detail state = %+v", version, st)
		}
	}
	v6, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	if act := v6.Sections[0].Items[1].Action; act == nil || act.ID != "detail" || act.Values["id"] != "ENG-1" {
		t.Fatalf("v6 detail action = %+v", act)
	}
	base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"detail:", "detail:..", "detail:ENG 1", "detail:ENG-1?x=1"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 3, State: base.State, Action: bad,
		}}); err == nil {
			t.Fatalf("prefixed detail accepted invalid key %q", bad)
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 3, State: ext.EncodeState(pageState{Mode: "detail", IssueKey: "ENG-1"}), Action: "detail:ENG-2",
	}}); err == nil {
		t.Fatal("prefixed detail accepted in detail mode")
	}
	longKey := strings.Repeat("A", 130)
	if act := detailRowAction(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 3}}, longKey); act.ID != "detail" {
		t.Fatalf("overlong prefixed detail action = %+v", act)
	}
	if act := detailRowAction(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 3}}, "ENG-1"); act.ID != "detail:ENG-1" {
		t.Fatalf("short prefixed detail action = %+v", act)
	}
}

func TestMoreButtonFitsNextStateAndFilterDoesNotFalseTruncate(t *testing.T) {
	issues := make([]map[string]any, 0, 60)
	for i := 1; i <= 60; i++ {
		updated := "2026-12-28T10:00:00Z"
		if i == 1 {
			updated = "2026-11-01T10:00:00Z"
		}
		issues = append(issues, filterIssueJSON(fmt.Sprintf("ENG-%d", i), fmt.Sprintf("Issue %d", i), updated))
	}
	page1 := focusPageJSON(issues[:50], "t1", false)
	page2 := focusPageJSON(issues[50:], "", true)
	for _, version := range []int{3, 6} {
		f := newPageFakeJira(t, map[string]string{"": page1, "t1": page2}, map[string]string{})
		a := f.app(focusTestNow())
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatalf("v%d base: %v", version, err)
		}
		if err := wire.CheckView(base); err != nil {
			t.Fatalf("v%d CheckView: %v", version, err)
		}
		if keys := rowKeys(base.Sections[0]); len(keys) != 50 {
			t.Fatalf("v%d base rows = %d", version, len(keys))
		}
		if base.Sections[0].More == nil || base.Sections[0].More.Action.ID != "more" || base.Sections[0].More.Action.Values["token"] != "t1" {
			t.Fatalf("v%d More action = %+v", version, base.Sections[0].More)
		}
		moreReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: base.State, Action: base.Sections[0].More.Action.ID, Values: base.Sections[0].More.Action.Values}}
		next, err := a.action(t.Context(), moreReq)
		if err != nil || next.View == nil {
			t.Fatalf("v%d more: %v %+v", version, err, next)
		}
		if err := wire.CheckView(next.View); err != nil {
			t.Fatalf("v%d next CheckView: %v", version, err)
		}
		if keys := rowKeys(next.View.Sections[0]); len(keys) != 60 || next.View.Sections[0].More != nil {
			t.Fatalf("v%d page2 rows=%d more=%+v", version, len(keys), next.View.Sections[0].More)
		}

		filtered := applyFocusFilter(t, a, "en", version, base, "recent")
		if keys := rowKeys(filtered.View.Sections[0]); len(keys) != 49 {
			t.Fatalf("v%d filtered rows = %d", version, len(keys))
		}
		if filtered.View.Sections[0].More == nil {
			t.Fatalf("v%d filtered view missing More", version)
		}
		if text := allViewText(filtered.View); strings.Contains(text, textsFor("en").limited) || strings.Contains(text, "Only the first") {
			t.Fatalf("v%d filtered view falsely reported truncation:\n%s", version, text)
		}
		// Loading more keeps the focus filter active.
		moreFiltered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: filtered.View.State, Action: "more", Values: filtered.View.Sections[0].More.Action.Values,
		}})
		if err != nil || moreFiltered.View == nil {
			t.Fatalf("v%d more filtered: %v %+v", version, err, moreFiltered)
		}
		if keys := rowKeys(moreFiltered.View.Sections[0]); len(keys) != 59 {
			t.Fatalf("v%d more filtered rows = %d", version, len(keys))
		}
		if st := decodePageState(t, moreFiltered.View.State); st.Focus != "recent" {
			t.Fatalf("v%d more filtered state = %+v", version, st)
		}
	}

	// Loaded cap: 250 loaded of 500, none recent; the filter discloses both the
	// checked-loaded cap and the empty result honestly without claiming a plain
	// list limit.
	allOld := make([]map[string]any, 500)
	for i := range allOld {
		allOld[i] = filterIssueJSON(fmt.Sprintf("ENG-%d", i+1), fmt.Sprintf("Issue %d", i+1), "2026-11-01T10:00:00Z")
	}
	pages := map[string]string{}
	tokens := []string{"", "t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9"}
	for i, tok := range tokens {
		start := i * 50
		end := min(start+50, len(allOld))
		next := ""
		if i+1 < len(tokens) {
			next = tokens[i+1]
		}
		pages[tok] = focusPageJSON(allOld[start:end], next, next == "")
	}
	f := newPageFakeJira(t, pages, map[string]string{})
	a := f.app(focusTestNow())
	deepState := ext.EncodeState(pageState{Mode: "list", History: []string{"", "t1", "t2", "t3"}, Token: "t4"})
	allView, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: deepState}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(allView); err != nil {
		t.Fatal(err)
	}
	if got := len(rowKeys(allView.Sections[0])); got != maxViewIssues {
		t.Fatalf("loaded rows = %d, want %d", got, maxViewIssues)
	}
	filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: allView.State, Action: "focus-filter", Values: map[string]string{"focus": "recent"},
	}})
	if err != nil || filtered.View == nil {
		t.Fatalf("cap filtered: %v %+v", err, filtered)
	}
	if err := wire.CheckView(filtered.View); err != nil {
		t.Fatal(err)
	}
	if keys := rowKeys(filtered.View.Sections[0]); len(keys) != 0 {
		t.Fatalf("sparse filtered rows = %v, want 0", keys)
	}
	text := allViewText(filtered.View)
	if !strings.Contains(text, "250") || !strings.Contains(text, textsFor("en").noFocusMatches) {
		t.Fatalf("loaded cap filter notice missing:\n%s", text)
	}
	if !strings.Contains(text, "Only the first 250 loaded issues are checked") {
		t.Fatalf("filtered loaded-cap wording missing:\n%s", text)
	}
}
