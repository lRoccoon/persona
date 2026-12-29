package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type listPageServer struct {
	mu         sync.Mutex
	paths      []string
	violations []string
	pages      map[string][]story
	next       map[string]string
	details    map[int64]story
	workflows  []workflow
	srv        *httptest.Server
}

func newListPageServer(t *testing.T, pages map[string][]story, next map[string]string, workflows []workflow) *listPageServer {
	t.Helper()
	f := &listPageServer{pages: pages, next: next, workflows: workflows, details: map[int64]story{}}
	for _, items := range pages {
		for _, item := range items {
			if _, ok := f.details[item.ID]; !ok && item.ID > 0 {
				f.details[item.ID] = item
			}
		}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Shortcut-Token") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/member":
			_ = json.NewEncoder(w).Encode(member{ID: "member-1", MentionName: "reader", Name: "Example User"})
		case r.URL.Path == "/search/stories":
			q := r.URL.Query()
			if q.Get("query") != "owner:reader is:story !is:done" || q.Get("page_size") != "50" || q.Get("detail") != "slim" || q.Get("entity_types") != "story" {
				f.mu.Lock()
				f.violations = append(f.violations, "invalid stories query "+r.URL.RawQuery)
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			tok := q.Get("next")
			out := storyPage{Data: f.pages[tok]}
			if nx := f.next[tok]; nx != "" {
				out.Next = "/api/v3/search/stories?next=" + url.QueryEscape(nx) + "&page_size=50"
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(r.URL.Path, "/stories/"):
			var id int64
			if _, err := fmt.Sscan(strings.TrimPrefix(r.URL.Path, "/stories/"), &id); err != nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if item, ok := f.details[id]; ok {
				_ = json.NewEncoder(w).Encode(item)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/workflows":
			_ = json.NewEncoder(w).Encode(f.workflows)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *listPageServer) app(now time.Time) *app {
	return &app{
		client:   newClient(f.srv.URL, testToken),
		receipts: newWriteStore(""),
		now:      func() time.Time { return now },
	}
}

func (f *listPageServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *listPageServer) takeViolations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.violations...)
	f.violations = nil
	return out
}

func pageTestNow() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

func pageFilterStories() []story {
	return []story{
		{ID: 1, Name: "Overdue yesterday", Description: "Keep source context.", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10, Deadline: "2026-12-28"},
		{ID: 2, Name: "Overdue earlier", StoryType: "bug", WorkflowID: 1, WorkflowStateID: 11, Deadline: "2026-12-27"},
		{ID: 3, Name: "Today story", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 11, Deadline: "2026-12-29T08:00:00.000Z"},
		{ID: 4, Name: "Upcoming soon", StoryType: "feature", WorkflowID: 2, WorkflowStateID: 20, Deadline: "2026-12-31"},
		{ID: 5, Name: "Later beyond week", StoryType: "feature", WorkflowID: 2, WorkflowStateID: 20, Deadline: "2027-01-10"},
		{ID: 6, Name: "Undated", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10},
		{ID: 7, Name: "Completed overdue", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 12, Deadline: "2026-12-28", Completed: true},
		{ID: 8, Name: "Completed upcoming", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 12, Deadline: "2026-12-31", Completed: true},
	}
}

func filterServer(t *testing.T) *listPageServer {
	t.Helper()
	return newListPageServer(t, map[string][]story{"": pageFilterStories()}, nil, sampleWorkflows())
}

func decodePageState(t *testing.T, raw string) pageState {
	t.Helper()
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&st); err != nil {
		t.Fatalf("decode state %q: %v", raw, err)
	}
	return st
}

func sectionByTitle(v *wire.View, title string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func findComponent(items []wire.Component, match func(wire.Component) bool) *wire.Component {
	for i := range items {
		if match(items[i]) {
			return &items[i]
		}
	}
	return nil
}

func rowKeys(section *wire.Section) []string {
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

func viewComponentCount(v *wire.View) int {
	n := 0
	if v == nil {
		return 0
	}
	for _, section := range v.Sections {
		n += len(section.Items)
	}
	return n
}

func checkNoRawPlaceholder(t *testing.T, locale string, version int, s string) {
	t.Helper()
	if strings.Contains(s, "%!") || strings.Contains(s, "%d") || strings.Contains(s, "%s") {
		t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
	}
}

func TestListDueFilterControlsAcrossUIVersionsAndLocales(t *testing.T) {
	f := filterServer(t)
	a := f.app(pageTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			v, err := a.page(t.Context(), r, pageState{})
			if err != nil {
				t.Fatalf("%s v%d list: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d list CheckView: %v", locale, version, err)
			}
			if n := viewComponentCount(v); n > wire.ItemsMost {
				t.Fatalf("%s v%d list has %d components", locale, version, n)
			}
			if keys := rowKeys(&v.Sections[0]); len(keys) != 8 {
				t.Fatalf("%s v%d rows = %v, want 8", locale, version, keys)
			}
			filterSec := sectionByTitle(v, tx.dueFilter)
			if filterSec == nil {
				t.Fatalf("%s v%d missing filter section", locale, version)
			}
			status := findComponent(filterSec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if status == nil || !strings.Contains(status.Text, fmt.Sprintf(tx.activeDueFilter, tx.allDue, 8)) {
				t.Fatalf("%s v%d filter status = %+v", locale, version, status)
			}
			seg := findComponent(filterSec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version >= 2 {
				if seg == nil || seg.Name != "due" || seg.Value != "all" || len(seg.Choices) != 3 || seg.Action == nil || seg.Action.ID != "due-filter" {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				wantValues := []string{"all", "overdue", "upcoming"}
				for i, choice := range seg.Choices {
					if choice.Value != wantValues[i] || strings.TrimSpace(choice.Title) == "" {
						t.Fatalf("%s v%d choice %d = %+v", locale, version, i, choice)
					}
				}
			} else if seg != nil {
				t.Fatalf("%s v1 rendered segmented control", locale)
			}
			if version < 2 {
				for _, value := range []string{"all", "overdue", "upcoming"} {
					btn := findComponent(filterSec.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == dueFilterActionPrefix+value
					})
					if btn == nil || btn.Action.Values["due"] != value {
						t.Fatalf("%s v1 missing button %s: %+v", locale, value, btn)
					}
				}
			}
			if findComponent(filterSec.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-due-filter" }) != nil {
				t.Fatalf("%s v%d clear button shown for all filter", locale, version)
			}

			// Select overdue through the version-specific action shape.
			var filtered *wire.ActionResult
			if version < 4 {
				filtered, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "due-filter:overdue", State: v.State}})
			} else {
				filtered, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "due-filter", State: v.State, Values: map[string]string{"due": "overdue"}}})
			}
			if err != nil || filtered.View == nil {
				t.Fatalf("%s v%d overdue filter: %v %+v", locale, version, err, filtered)
			}
			if err := wire.CheckView(filtered.View); err != nil {
				t.Fatalf("%s v%d overdue CheckView: %v", locale, version, err)
			}
			if keys := rowKeys(&filtered.View.Sections[0]); len(keys) != 2 || keys[0] != "story-1" || keys[1] != "story-2" {
				t.Fatalf("%s v%d overdue rows = %v", locale, version, keys)
			}
			if st := decodePageState(t, filtered.View.State); st.DueFilter != "overdue" {
				t.Fatalf("%s v%d overdue state = %+v", locale, version, st)
			}
			filteredSec := sectionByTitle(filtered.View, tx.dueFilter)
			if filteredSec == nil {
				t.Fatalf("%s v%d missing filtered section", locale, version)
			}
			status = findComponent(filteredSec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if status == nil || !strings.Contains(status.Text, fmt.Sprintf(tx.activeDueFilter, tx.overdueDue, 2)) {
				t.Fatalf("%s v%d filtered status = %+v", locale, version, status)
			}
			clearBtn := findComponent(filteredSec.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-due-filter" })
			if clearBtn == nil {
				t.Fatalf("%s v%d missing clear-due-filter button", locale, version)
			}
			if version >= 2 {
				seg = findComponent(filteredSec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if seg == nil || seg.Value != "overdue" {
					t.Fatalf("%s v%d segmented after filter = %+v", locale, version, seg)
				}
			}
			for _, section := range filtered.View.Sections {
				checkNoRawPlaceholder(t, locale, version, section.Title)
				for _, item := range section.Items {
					checkNoRawPlaceholder(t, locale, version, item.Title)
					checkNoRawPlaceholder(t, locale, version, item.Text)
					checkNoRawPlaceholder(t, locale, version, item.Subtitle)
					for _, choice := range item.Choices {
						checkNoRawPlaceholder(t, locale, version, choice.Title)
					}
				}
			}

			// Upcoming includes today and the next 7 days, but excludes completed stories.
			var upcoming *wire.ActionResult
			if version < 4 {
				upcoming, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "due-filter:upcoming", State: filtered.View.State}})
			} else {
				upcoming, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "due-filter", State: filtered.View.State, Values: map[string]string{"due": "upcoming"}}})
			}
			if err != nil || upcoming.View == nil {
				t.Fatalf("%s v%d upcoming filter: %v %+v", locale, version, err, upcoming)
			}
			if err := wire.CheckView(upcoming.View); err != nil {
				t.Fatalf("%s v%d upcoming CheckView: %v", locale, version, err)
			}
			if keys := rowKeys(&upcoming.View.Sections[0]); len(keys) != 2 || keys[0] != "story-3" || keys[1] != "story-4" {
				t.Fatalf("%s v%d upcoming rows = %v", locale, version, keys)
			}

			// The dedicated clear action resets the filter.
			cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "clear-due-filter", State: upcoming.View.State}})
			if err != nil || cleared.View == nil {
				t.Fatalf("%s v%d clear: %v %+v", locale, version, err, cleared)
			}
			if err := wire.CheckView(cleared.View); err != nil {
				t.Fatalf("%s v%d clear CheckView: %v", locale, version, err)
			}
			if keys := rowKeys(&cleared.View.Sections[0]); len(keys) != 8 {
				t.Fatalf("%s v%d cleared rows = %v", locale, version, keys)
			}
			if st := decodePageState(t, cleared.View.State); st.DueFilter != "" {
				t.Fatalf("%s v%d cleared state = %+v", locale, version, st)
			}
			if version >= 2 {
				seg = findComponent(sectionByTitle(cleared.View, tx.dueFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if seg == nil || seg.Value != "all" {
					t.Fatalf("%s v%d segmented after clear = %+v", locale, version, seg)
				}
			}
		}
	}

	long := *textsFor("en")
	long.allDue = "All loaded stories"
	long.overdueDue = "Overdue loaded stories"
	long.upcomingDue = "Upcoming loaded stories"
	sec := dueFilterSection(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, &long, "overdue", 2)
	if findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
		t.Fatal("long titles still rendered segmented control")
	}
	for _, value := range []string{"all", "overdue", "upcoming"} {
		btn := findComponent(sec.Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "due-filter" && c.Action.Values["due"] == value
		})
		if btn == nil {
			t.Fatalf("long-title buttons missing value %s", value)
		}
	}
	secOld := dueFilterSection(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, &long, "upcoming", 1)
	for _, value := range []string{"all", "overdue", "upcoming"} {
		btn := findComponent(secOld.Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == dueFilterActionPrefix+value
		})
		if btn == nil {
			t.Fatalf("old-app long-title buttons missing value %s", value)
		}
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestListDueFilterSelectsLoadedStoriesAndClearAction(t *testing.T) {
	f := filterServer(t)
	a := f.app(pageTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	v, err := a.page(t.Context(), r, pageState{})
	if err != nil || wire.CheckView(v) != nil {
		t.Fatalf("list page: %v", err)
	}
	overdue, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: v.State, Values: map[string]string{"due": "overdue"}}})
	if err != nil || overdue.View == nil || wire.CheckView(overdue.View) != nil {
		t.Fatalf("overdue: %v", err)
	}
	if keys := rowKeys(&overdue.View.Sections[0]); strings.Join(keys, ",") != "story-1,story-2" {
		t.Fatalf("overdue rows = %v", keys)
	}
	for _, section := range overdue.View.Sections {
		for _, item := range section.Items {
			if item.Key == "story-7" || item.Key == "story-8" {
				t.Fatalf("completed story matched due filter: %+v", item)
			}
		}
	}
	upcoming, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: v.State, Values: map[string]string{"due": "upcoming"}}})
	if err != nil || upcoming.View == nil || wire.CheckView(upcoming.View) != nil {
		t.Fatalf("upcoming: %v", err)
	}
	if keys := rowKeys(&upcoming.View.Sections[0]); strings.Join(keys, ",") != "story-3,story-4" {
		t.Fatalf("upcoming rows = %v", keys)
	}
	cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "clear-due-filter", State: upcoming.View.State}})
	if err != nil || cleared.View == nil || wire.CheckView(cleared.View) != nil {
		t.Fatalf("clear: %v", err)
	}
	if keys := rowKeys(&cleared.View.Sections[0]); len(keys) != 8 {
		t.Fatalf("cleared rows = %v", keys)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: ext.EncodeState(pageState{Mode: "detail", StoryID: 1}), Values: map[string]string{"due": "overdue"}}}); err == nil {
		t.Fatal("due filter accepted on detail page")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: v.State, Values: map[string]string{"due": "today"}}}); err == nil {
		t.Fatal("due filter accepted unsupported today value")
	}
}

func TestListDueFilterEmptyStateUsesLoadedStoriesWording(t *testing.T) {
	now := pageTestNow()
	later := story{ID: 1, Name: "Later", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10, Deadline: "2027-06-01"}
	overdue := story{ID: 2, Name: "Overdue on next page", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10, Deadline: "2026-12-28"}
	f := newListPageServer(t, map[string][]story{"": {later}, "tok-2": {overdue}}, map[string]string{"": "tok-2"}, sampleWorkflows())
	a := f.app(now)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{DueFilter: "overdue"})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		sec := &v.Sections[0]
		empty := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noDueMatches {
			t.Fatalf("%s empty = %+v, want %q", locale, empty, tx.noDueMatches)
		}
		if findComponent(sec.Items, func(c wire.Component) bool { return c.Text == tx.noDueMatchesMorePages }) == nil {
			t.Fatalf("%s missing more-pages wording", locale)
		}
		if sec.More == nil {
			t.Fatalf("%s missing More with a next page", locale)
		}
		for _, unwanted := range []string{tx.listTruncated, tx.filteredTruncated} {
			if strings.Contains(allViewText(v), unwanted) {
				t.Fatalf("%s falsely reported truncation: %q", locale, unwanted)
			}
		}
	}
	fNoNext := newListPageServer(t, map[string][]story{"": {later}}, nil, sampleWorkflows())
	v, err := fNoNext.app(now).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{DueFilter: "overdue"})
	if err != nil || wire.CheckView(v) != nil {
		t.Fatalf("no-next empty: %v", err)
	}
	if strings.Contains(allViewText(v), textsFor("en").noDueMatchesMorePages) {
		t.Fatal("no-next empty state claimed more server pages")
	}
	if v.Sections[0].More != nil {
		t.Fatal("no-next empty state mounted More")
	}
}

func TestDetailAndBackPreserveDueFilterAndStrictModes(t *testing.T) {
	f := filterServer(t)
	a := f.app(pageTestNow())
	for version := 1; version <= 6; version++ {
		base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{DueFilter: "overdue"})
		if err != nil {
			t.Fatalf("v%d base: %v", version, err)
		}
		var detail *wire.ActionResult
		if version < 4 {
			detail, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "detail:1", State: base.State}})
		} else {
			detail, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "detail", State: base.State, Values: map[string]string{"id": "1"}}})
		}
		if err != nil || detail.View == nil {
			t.Fatalf("v%d detail: %v %+v", version, err, detail)
		}
		if err := wire.CheckView(detail.View); err != nil {
			t.Fatalf("v%d detail CheckView: %v", version, err)
		}
		st := decodePageState(t, detail.View.State)
		if st.Mode != "detail" || st.StoryID != 1 || st.DueFilter != "overdue" {
			t.Fatalf("v%d detail state = %+v", version, st)
		}
		if detail.View.Title != "Overdue yesterday" {
			t.Fatalf("v%d detail title = %q", version, detail.View.Title)
		}
		back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "back", State: detail.View.State}})
		if err != nil || back.View == nil || wire.CheckView(back.View) != nil {
			t.Fatalf("v%d back: %v", version, err)
		}
		if keys := rowKeys(&back.View.Sections[0]); strings.Join(keys, ",") != "story-1,story-2" {
			t.Fatalf("v%d back rows = %v", version, keys)
		}
		if st := decodePageState(t, back.View.State); st.DueFilter != "overdue" || st.Mode != "" {
			t.Fatalf("v%d back state = %+v", version, st)
		}
		// Entering create from the filtered list keeps the filter and returning restores it.
		created, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "create", State: base.State}})
		if err != nil || created.View == nil || wire.CheckView(created.View) != nil {
			t.Fatalf("v%d create: %v", version, err)
		}
		if cst := decodePageState(t, created.View.State); cst.Mode != "create" || cst.DueFilter != "overdue" {
			t.Fatalf("v%d create state = %+v", version, cst)
		}
		backCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "back", State: created.View.State}})
		if err != nil || backCreate.View == nil || wire.CheckView(backCreate.View) != nil {
			t.Fatalf("v%d back from create: %v", version, err)
		}
		if keys := rowKeys(&backCreate.View.Sections[0]); strings.Join(keys, ",") != "story-1,story-2" {
			t.Fatalf("v%d back from create rows = %v", version, keys)
		}
		// The create Push state keeps the filter as well.
		var push *wire.Push
		for _, section := range base.Sections {
			for _, item := range section.Items {
				if item.Action != nil && item.Action.ID == "create" && item.Action.Push != nil {
					push = item.Action.Push
				}
			}
		}
		if push == nil || push.State == "" || len(push.State) > wire.StateMost {
			t.Fatalf("v%d create push missing: %+v", version, push)
		}
		if pst := decodePageState(t, push.State); pst.Mode != "create" || pst.DueFilter != "overdue" {
			t.Fatalf("v%d create push state = %+v", version, pst)
		}
		// The detail edit Push state keeps the filter and story ID.
		var editPush *wire.Push
		for _, section := range detail.View.Sections {
			for _, item := range section.Items {
				if item.Action != nil && item.Action.ID == "edit" && item.Action.Push != nil {
					editPush = item.Action.Push
				}
			}
		}
		if editPush == nil || editPush.State == "" || len(editPush.State) > wire.StateMost {
			t.Fatalf("v%d edit push missing: %+v", version, editPush)
		}
		if est := decodePageState(t, editPush.State); est.Mode != "edit" || est.StoryID != 1 || est.DueFilter != "overdue" {
			t.Fatalf("v%d edit push state = %+v", version, est)
		}
	}

	// Strict state validation.
	for _, raw := range []string{
		`{"f":"today"}`,
		`{"f":"bogus"}`,
		`{"m":"detail"}`,
		`{"m":"edit","i":0}`,
		`{"x":true}`,
		`{"m":"","unknown":1}`,
		`{"m":"","m":"detail"}`,
		`{"m":"","F":"overdue"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
			t.Fatalf("readState accepted invalid state %s", raw)
		}
	}
	if st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"detail","i":1,"x":true,"f":"overdue"}`}}); err != nil || !st.ShowMarkdown || st.DueFilter != "overdue" {
		t.Fatalf("readState rejected valid detail state: %+v %v", st, err)
	}
}

func TestMoreButtonFitsNextStateAndFilterDoesNotFalseTruncate(t *testing.T) {
	now := pageTestNow()
	stories := make([]story, 51)
	for i := range stories {
		deadline := "2027-06-01"
		if i < 3 {
			deadline = "2026-12-28"
		}
		stories[i] = story{ID: int64(i + 1), Name: fmt.Sprintf("Story %d", i+1), StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10, Deadline: deadline}
	}
	page2 := []story{{ID: 52, Name: "Story 52", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10, Deadline: "2026-12-28"}}
	f := newListPageServer(t, map[string][]story{"": stories, "tok-2": page2}, map[string]string{"": "tok-2"}, sampleWorkflows())
	a := f.app(now)
	nextLink := "/api/v3/search/stories?next=tok-2&page_size=50"
	for version := 1; version <= 6; version++ {
		base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{DueFilter: "overdue"})
		if err != nil {
			t.Fatalf("v%d base: %v", version, err)
		}
		if err := wire.CheckView(base); err != nil {
			t.Fatalf("v%d CheckView: %v", version, err)
		}
		sec := &base.Sections[0]
		if keys := rowKeys(sec); len(keys) != 3 {
			t.Fatalf("v%d rows = %v", version, keys)
		}
		if strings.Contains(allViewText(base), textsFor("en").filteredTruncated) {
			t.Fatalf("v%d filter produced a false truncation notice", version)
		}
		if sec.More == nil {
			t.Fatalf("v%d missing More", version)
		}
		if version < 4 {
			if sec.More.Action.ID != moreActionPrefix+nextLink || sec.More.Action.Values["next"] != nextLink {
				t.Fatalf("v%d More action = %+v", version, sec.More.Action)
			}
		} else if sec.More.Action.ID != "more" || sec.More.Action.Values["next"] != nextLink {
			t.Fatalf("v%d More action = %+v", version, sec.More.Action)
		}
		var next *wire.ActionResult
		if version < 4 {
			next, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: sec.More.Action.ID, State: base.State}})
		} else {
			next, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: sec.More.Action.ID, State: base.State, Values: sec.More.Action.Values}})
		}
		if err != nil || next.View == nil {
			t.Fatalf("v%d more: %v %+v", version, err, next)
		}
		if err := wire.CheckView(next.View); err != nil {
			t.Fatalf("v%d next CheckView: %v", version, err)
		}
		nextSec := &next.View.Sections[0]
		if keys := rowKeys(nextSec); len(keys) != 1 || keys[0] != "story-52" || nextSec.More != nil {
			t.Fatalf("v%d page2 rows=%v more=%+v", version, keys, nextSec.More)
		}
		if nst := decodePageState(t, next.View.State); nst.DueFilter != "overdue" || nst.Next != nextLink {
			t.Fatalf("v%d next state = %+v", version, nst)
		}
	}

	// Loaded cap: 260 stories, only the last ten overdue, with an unscanned next page.
	many := make([]story, 260)
	for i := range many {
		deadline := "2027-06-01"
		if i >= 250 {
			deadline = "2026-12-28"
		}
		many[i] = story{ID: int64(i + 1), Name: fmt.Sprintf("Many %d", i+1), StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10, Deadline: deadline}
	}
	capServer := newListPageServer(t, map[string][]story{"": many, "tok-2": {}}, map[string]string{"": "tok-2"}, sampleWorkflows())
	capApp := capServer.app(now)
	allView, err := capApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil || wire.CheckView(allView) != nil {
		t.Fatalf("cap all: %v", err)
	}
	if len(rowKeys(&allView.Sections[0])) != maxViewItems {
		t.Fatalf("loaded rows = %d, want %d", len(rowKeys(&allView.Sections[0])), maxViewItems)
	}
	if !strings.Contains(allViewText(allView), textsFor("en").listTruncated) {
		t.Fatal("loaded cap did not disclose listTruncated")
	}
	filteredView, err := capApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{DueFilter: "overdue"})
	if err != nil || wire.CheckView(filteredView) != nil {
		t.Fatalf("cap filtered: %v", err)
	}
	sec := &filteredView.Sections[0]
	if keys := rowKeys(sec); len(keys) != 0 {
		t.Fatalf("sparse filtered rows = %v, want 0", keys)
	}
	text := allViewText(filteredView)
	if !strings.Contains(text, fmt.Sprintf(textsFor("en").filteredTruncated, maxViewItems)) {
		t.Fatalf("loaded cap filter notice missing:\n%s", text)
	}
	if !strings.Contains(text, textsFor("en").noDueMatches) || !strings.Contains(text, textsFor("en").noDueMatchesMorePages) {
		t.Fatalf("sparse empty wording missing:\n%s", text)
	}
	if sec.More == nil {
		t.Fatal("cap filtered view missing More")
	}

	// Long next token cannot fit an old-app action id: no More and an honest notice.
	longToken := strings.Repeat("q", 200)
	longServer := newListPageServer(t, map[string][]story{"": {{ID: 1, Name: "One", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10, Deadline: "2026-12-28"}}}, map[string]string{"": longToken}, sampleWorkflows())
	longApp := longServer.app(now)
	lv, err := longApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{})
	if err != nil || wire.CheckView(lv) != nil {
		t.Fatalf("long token v3: %v", err)
	}
	if lv.Sections[0].More != nil {
		t.Fatalf("v3 long token mounted More: %+v", lv.Sections[0].More)
	}
	if findComponent(lv.Sections[0].Items, func(c wire.Component) bool { return c.Text == textsFor("en").nextPageUnavailable }) == nil {
		t.Fatal("v3 long token missing nextPageUnavailable notice")
	}
	nv, err := longApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil || wire.CheckView(nv) != nil {
		t.Fatalf("long token v6: %v", err)
	}
	if nv.Sections[0].More == nil {
		t.Fatal("v6 long token did not mount More")
	}
	if _, ok := nextPageState(pageState{}, strings.Repeat("\\", wire.StateMost+100)); ok {
		t.Fatal("nextPageState accepted a state over StateMost")
	}
	if canCarryMoreAction(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 3}}, "/api/v3/search/stories?next="+longToken) {
		t.Fatal("v3 canCarryMoreAction accepted a long token")
	}
	if !canCarryMoreAction(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6}}, "/api/v3/search/stories?next="+longToken) {
		t.Fatal("v6 canCarryMoreAction rejected a long token")
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestBoundStateFallbackUsesRootState(t *testing.T) {
	huge := strings.Repeat("x", wire.StateMost+100)
	detail, raw := boundStateForView(pageState{Mode: "detail", StoryID: 42, Next: huge, DueFilter: "overdue", ShowMarkdown: true})
	if detail.Mode != "detail" || detail.StoryID != 42 || detail.Next != "" || !detail.ShowMarkdown || detail.DueFilter != "overdue" || len(raw) > wire.StateMost {
		t.Fatalf("detail degradation = %+v raw=%d", detail, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded detail state rejected: %v", err)
	}
	// Core draft payloads and DraftID are never stripped; an over-limit draft
	// falls back to the safe root state instead.
	create, raw := boundStateForView(pageState{Mode: "create", DraftID: "draft-1", Name: "Draft", Description: huge, WorkflowStateID: 10, DueFilter: "overdue"})
	if create.Mode != "" || create.DraftID != "" || raw != "{}" {
		t.Fatalf("over-limit create fallback = %+v raw=%q, want root", create, raw)
	}
	review, raw := boundStateForView(pageState{Mode: "review-create", DraftID: "draft-1", Name: "Draft", Description: huge, WorkflowStateID: 10})
	if review.Mode != "" || review.DraftID != "" || raw != "{}" {
		t.Fatalf("over-limit review-create fallback = %+v raw=%q, want root", review, raw)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("root fallback rejected: %v", err)
	}
	reviewNext, raw := boundStateForView(pageState{Mode: "review-create", DraftID: "draft-1", Name: "Draft", Description: "Keep description", WorkflowStateID: 10, StoryType: "feature", Deadline: "2026-12-31", Next: huge, DueFilter: "overdue"})
	if reviewNext.Mode != "review-create" || reviewNext.Name != "Draft" || reviewNext.Description != "Keep description" || reviewNext.WorkflowStateID != 10 || reviewNext.StoryType != "feature" || reviewNext.Deadline != "2026-12-31" || reviewNext.DraftID != "draft-1" || reviewNext.Next != "" || reviewNext.DueFilter != "overdue" || len(raw) > wire.StateMost {
		t.Fatalf("review-create next degradation = %+v", reviewNext)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded review-create next state rejected: %v", err)
	}
	reviewEdit, raw := boundStateForView(pageState{Mode: "review-edit", StoryID: 1, DraftID: "d1", WorkflowStateID: 11, Next: huge, DueFilter: "overdue"})
	if reviewEdit.Mode != "review-edit" || reviewEdit.StoryID != 1 || reviewEdit.WorkflowStateID != 11 || reviewEdit.DraftID != "d1" || reviewEdit.DueFilter != "overdue" || len(raw) > wire.StateMost {
		t.Fatalf("review-edit degradation = %+v", reviewEdit)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded review-edit state rejected: %v", err)
	}
	// The page render for a review-create with a long next cursor keeps the
	// user's description and DraftID in its bounded state.
	f := filterServer(t)
	a := f.app(pageTestNow())
	rv, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "review-create", DraftID: "draft-1", Name: "Draft", Description: "Keep description", WorkflowStateID: 10, Next: huge})
	if err != nil || wire.CheckView(rv) != nil {
		t.Fatalf("review-create page with long next: %v", err)
	}
	rst := decodePageState(t, rv.State)
	if rst.Mode != "review-create" || rst.Description != "Keep description" || rst.DraftID != "draft-1" || rst.Next != "" {
		t.Fatalf("review-create page state = %+v", rst)
	}
	for _, bad := range []pageState{
		{Mode: "review-edit", StoryID: 1, WorkflowStateID: 0},
		{Mode: "review-create", DraftID: "d1", Name: "", WorkflowStateID: 10},
		{Mode: "review-create", DraftID: "d1", Name: "Draft", WorkflowStateID: 0},
	} {
		got, raw := boundStateForView(bad)
		if got.Mode != "" || raw != "{}" {
			t.Fatalf("unsafe review state %+v fallback = %+v raw=%q, want root", bad, got, raw)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("root fallback rejected: %v", err)
		}
	}
	for _, bad := range []pageState{
		{Mode: "detail"},
		{Mode: "edit"},
		{Mode: "review-edit", WorkflowStateID: 10},
		{Mode: "bogus", StoryID: 42, DueFilter: "overdue"},
	} {
		got, raw := boundStateForView(bad)
		if got.Mode != "" || got.StoryID != 0 || raw != "{}" {
			t.Fatalf("unsafe state %+v fallback = %+v raw=%q, want root", bad, got, raw)
		}
		if len(raw) > wire.StateMost {
			t.Fatalf("root fallback raw exceeds StateMost")
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("root fallback rejected: %v", err)
		}
	}
	ok, raw := boundStateForView(pageState{DueFilter: "overdue"})
	if ok.DueFilter != "overdue" || raw == "{}" {
		t.Fatalf("valid state degraded: %+v raw=%q", ok, raw)
	}
	// Page render with an oversized direct state degrades instead of failing.
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "create", DraftID: "d1", Description: huge})
	if err != nil {
		t.Fatalf("create render with huge state: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("create degraded view CheckView: %v", err)
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("create degraded state exceeds StateMost: %d", len(v.State))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}); err != nil {
		t.Fatalf("create degraded state rejected: %v", err)
	}
	dv, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", StoryID: 1, Description: huge, DraftID: "d1"})
	if err != nil || wire.CheckView(dv) != nil || len(dv.State) > wire.StateMost {
		t.Fatalf("detail render with stale huge fields: %v", err)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: dv.State}}); err != nil {
		t.Fatalf("detail degraded state rejected: %v", err)
	}
}

func TestEditViewWithoutWorkflowPreservesBoundedState(t *testing.T) {
	item := story{ID: 42, Name: "No workflow story", StoryType: "feature", WorkflowID: 0, WorkflowStateID: 10}
	f := newListPageServer(t, map[string][]story{"": {item}}, nil, sampleWorkflows())
	f.details[42] = item
	a := f.app(pageTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	for _, mode := range []string{"edit", "review-edit"} {
		st := pageState{Mode: mode, StoryID: 42, DraftID: "d1", WorkflowStateID: 10}
		var v *wire.View
		var err error
		if mode == "edit" {
			v, err = a.page(t.Context(), r, st)
		} else {
			v = editViewWithToken(r, st, item, sampleWorkflows(), testToken)
		}
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", mode, err)
		}
		if v.State == "" || len(v.State) > wire.StateMost {
			t.Fatalf("%s state missing or oversized: %q", mode, v.State)
		}
		if dst := decodePageState(t, v.State); dst.Mode != mode || dst.StoryID != 42 {
			t.Fatalf("%s state = %+v", mode, dst)
		}
	}
}

func TestReadStateRejectsReencodedOversizedState(t *testing.T) {
	raw := `{"m":"create","d":"d1","b":"` + strings.Repeat("\u2028", 4000) + `"}`
	if len(raw) > wire.StateMost {
		t.Fatalf("test raw length %d exceeds StateMost", len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
		t.Fatal("accepted state that re-encodes past StateMost")
	}
	ok := ext.EncodeState(pageState{Mode: "create", DraftID: "d1", Description: strings.Repeat("a", maxDescriptionChars)})
	if len(ok) > wire.StateMost {
		t.Fatalf("valid near-limit state length %d exceeds StateMost", len(ok))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ok}}); err != nil {
		t.Fatalf("rejected valid near-limit state: %v", err)
	}
	oversized := ext.EncodeState(pageState{Mode: "create", DraftID: "d1", Description: strings.Repeat("故", 6000)})
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: oversized}}); err == nil {
		t.Fatal("accepted raw state over StateMost")
	}
}

func TestListAndDetailRedactSplitSecretsInAllFields(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	item := story{
		ID:          1,
		Name:        "Overdue " + splitZero,
		Description: "Desc " + splitBidi + " https://user:secretpass@shortcut.example/x\nSecond line " + splitZero,
		AppURL:      "https://app.shortcut.com/example/story/" + token,
		StoryType:   "feature",
		Deadline:    "2026-12-28",
		WorkflowID:  1, WorkflowStateID: 10,
		Comments: []comment{{ID: 1, Text: "Comment " + splitZero, AuthorID: "member-" + splitBidi}},
	}
	workflows := []workflow{{ID: 1, Name: "Flow " + splitZero, States: []state{{ID: 10, Name: "State " + splitBidi, Type: "unstarted"}}}}
	f := newListPageServer(t, map[string][]story{"": {item}}, nil, workflows)
	a := f.app(pageTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	leaks := []string{token, splitZero, splitBidi, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e"}
	check := func(name string, v *wire.View) {
		t.Helper()
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", name, err)
		}
		text := allViewText(v)
		if !strings.Contains(text, "[REDACTED]") {
			t.Fatalf("%s missing redaction marker:\n%s", name, text)
		}
		for _, leak := range leaks {
			if strings.Contains(text, leak) {
				t.Fatalf("%s leaked %q:\n%s", name, leak, text)
			}
		}
	}
	list, err := a.page(t.Context(), r, pageState{DueFilter: "overdue"})
	if err != nil {
		t.Fatal(err)
	}
	check("list", list)
	detail, err := a.page(t.Context(), r, pageState{Mode: "detail", StoryID: 1, DraftID: "d1"})
	if err != nil {
		t.Fatal(err)
	}
	check("detail", detail)
	if strings.Contains(allViewText(detail), "app.shortcut.com") {
		t.Fatalf("detail rendered credential link:\n%s", allViewText(detail))
	}
	mdDetail, err := a.page(t.Context(), r, pageState{Mode: "detail", StoryID: 1, DraftID: "d1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	check("detail markdown", mdDetail)
	mdSec := sectionByTitle(mdDetail, textsFor("en").markdownTitle)
	if mdSec == nil || len(mdSec.Items) == 0 {
		t.Fatal("markdown section missing")
	}
	if !strings.Contains(mdSec.Items[0].Text, "\nSecond line [REDACTED]") {
		t.Fatalf("markdown brief lost line breaks:\n%s", mdSec.Items[0].Text)
	}
	for name, st := range map[string]pageState{
		"edit":          {Mode: "edit", StoryID: 1, DraftID: "d1", WorkflowStateID: 10},
		"review-edit":   {Mode: "review-edit", StoryID: 1, DraftID: "d1", WorkflowStateID: 10},
		"review-create": {Mode: "review-create", DraftID: "d1", Name: "Draft " + testToken, Description: "Notes " + splitZero, WorkflowStateID: 10, StoryType: "feature"},
	} {
		v, err := a.page(t.Context(), r, st)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		check(name, v)
	}
}

func TestPageDueFilterTimeZoneDeterminism(t *testing.T) {
	f := filterServer(t)
	instant := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, filter := range []string{"overdue", "upcoming"} {
		var baseline string
		for _, zone := range []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)} {
			a := &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return instant.In(zone) }}
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{DueFilter: filter})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			text := allViewText(v)
			if baseline == "" {
				baseline = text
			} else if text != baseline {
				t.Fatalf("%s view depends on local zone:\n%s\n---\n%s", filter, baseline, text)
			}
		}
	}
}
