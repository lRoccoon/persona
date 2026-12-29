package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

type dueServer struct {
	mu         sync.Mutex
	paths      []string
	violations []string
	pages      map[string][]story
	next       map[string]string
	srv        *httptest.Server
}

func newDueServer(t *testing.T, pages map[string][]story, next map[string]string) *dueServer {
	t.Helper()
	f := &dueServer{pages: pages, next: next}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Shortcut-Token") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/member":
			_ = json.NewEncoder(w).Encode(member{ID: "member-1", MentionName: "reader", Name: "Example User"})
		case "/search/stories":
			q := r.URL.Query()
			var problems []string
			if q.Get("query") != "owner:reader is:story !is:done" || q.Get("page_size") != "50" || q.Get("detail") != "slim" || q.Get("entity_types") != "story" {
				problems = append(problems, "invalid stories query "+r.URL.RawQuery)
			}
			for key := range q {
				switch key {
				case "query", "page_size", "detail", "entity_types", "next":
				default:
					problems = append(problems, "unexpected query key "+key)
				}
			}
			if len(problems) > 0 {
				f.mu.Lock()
				f.violations = append(f.violations, problems...)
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
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *dueServer) app(now time.Time) *app {
	return &app{
		client:   newClient(f.srv.URL, testToken),
		receipts: newWriteStore(""),
		now:      func() time.Time { return now },
	}
}

func (f *dueServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *dueServer) takeViolations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.violations...)
	f.violations = nil
	return out
}

func dueTestNow() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

func dueFixturePages() (map[string][]story, map[string]string) {
	pages := map[string][]story{
		"": {
			{ID: 3, Name: "Overdue yesterday", StoryType: "bug", WorkflowID: 1, Deadline: "2026-12-28"},
			{ID: 9, Name: "Today earlier", StoryType: "feature", WorkflowID: 2, Deadline: "2026-12-29T08:00:00.000Z"},
			{ID: 1, Name: "Upcoming soon", StoryType: "feature", WorkflowID: 1, Deadline: "2026-12-31"},
			{ID: 7, Name: "Later beyond window", StoryType: "chore", WorkflowID: 1, Deadline: "2027-01-10"},
			{ID: 4, Name: "Undated", StoryType: "feature", WorkflowID: 1},
			{ID: 2, Name: "Done story", StoryType: "bug", WorkflowID: 2, Deadline: "2026-12-28", Completed: true},
			{ID: 0, Name: "Invalid ID", StoryType: "bug", WorkflowID: 1, Deadline: "2026-12-28"},
		},
		"tok-2": {
			{ID: 6, Name: "Due at now", StoryType: "feature", WorkflowID: 2, Deadline: "2026-12-29T12:00:00Z"},
			{ID: 4, Name: "Duplicate undated", StoryType: "feature", WorkflowID: 1},
			{ID: 3, Name: "Duplicate overdue", StoryType: "bug", WorkflowID: 1, Deadline: "2026-12-28"},
		},
		"tok-3": {
			{ID: 10, Name: "Third page story", StoryType: "bug", WorkflowID: 1, Deadline: "2026-12-30"},
			{ID: 12, Name: "Invalid deadline", StoryType: "feature", WorkflowID: 1, Deadline: "not-a-date"},
			{ID: 13, Name: "Offset to UTC tomorrow", StoryType: "feature", WorkflowID: 1, Deadline: "2026-12-29T23:59:59-02:00"},
		},
	}
	next := map[string]string{"": "tok-2", "tok-2": "tok-3"}
	return pages, next
}

func TestDueToolSummarizesBucketsAndSortsDeterministically(t *testing.T) {
	pages, next := dueFixturePages()
	f := newDueServer(t, pages, next)
	a := f.app(dueTestNow())
	out, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{"pages":2,"limit":20}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Shortcut due | bucket: all | story type: all | workflow: all | stories scanned: 6 | pages scanned: 2 | has more pages: yes | scoped stories: 6 | overdue: 1 | due today: 2 | upcoming within 7 days: 3 | no deadline: 1 | matched: 6 | showing: 6\n",
		"state: overdue", "state: today", "state: upcoming", "state: later", "state: no deadline",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	order := []string{"- Story #3:", "- Story #6:", "- Story #9:", "- Story #1:", "- Story #7:", "- Story #4:"}
	pos := -1
	for _, want := range order {
		idx := strings.Index(out, want)
		if idx <= pos {
			t.Fatalf("story order wrong at %q (pos %d <= %d):\n%s", want, idx, pos, out)
		}
		pos = idx
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
	paths := strings.Join(f.recorded(), "\n")
	if !strings.Contains(paths, "/search/stories?") || !strings.Contains(paths, "next=tok-2") || strings.Contains(paths, "next=tok-3") {
		t.Fatalf("unexpected paths:\n%s", paths)
	}

	bucketCases := []struct {
		args    string
		matched int
		shown   int
		ids     []string
		notice  string
	}{
		{`{"bucket":"overdue","pages":2}`, 1, 1, []string{"3"}, ""},
		{`{"bucket":"today","pages":2}`, 2, 2, []string{"6", "9"}, ""},
		{`{"bucket":"upcoming","days":1,"pages":2}`, 2, 2, []string{"6", "9"}, ""},
		{`{"bucket":"upcoming","days":7,"pages":2}`, 3, 3, []string{"6", "9", "1"}, ""},
		{`{"bucket":"upcoming","days":30,"pages":2}`, 4, 4, []string{"6", "9", "1", "7"}, ""},
		{`{"bucket":"all","story_type":"bug","pages":2}`, 1, 1, []string{"3"}, ""},
		{`{"bucket":"all","story_type":"feature","workflow_id":1,"pages":2}`, 2, 2, []string{"1", "4"}, ""},
		{`{"bucket":"all","story_type":"chore","pages":2}`, 1, 1, []string{"7"}, ""},
		{`{"bucket":"all","story_type":"feature","workflow_id":1,"pages":3}`, 4, 4, []string{"13", "1", "4", "12"}, ""},
		{`{"bucket":"overdue","story_type":"feature","pages":2}`, 0, 0, nil, `No stories match bucket "overdue" in the scanned pages.`},
		{`{"bucket":"all","limit":1,"pages":2}`, 6, 1, []string{"3"}, "Showing first 1 of 6 matched stories; raise limit to see more."},
	}
	for _, tc := range bucketCases {
		out, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		wantCounts := fmt.Sprintf("matched: %d | showing: %d\n", tc.matched, tc.shown)
		if !strings.Contains(out, wantCounts) {
			t.Fatalf("%s missing %q:\n%s", tc.args, wantCounts, out)
		}
		if got := strings.Count(out, "\n- Story #"); got != len(tc.ids) {
			t.Fatalf("%s listed %d stories, want %d:\n%s", tc.args, got, len(tc.ids), out)
		}
		pos := -1
		for _, id := range tc.ids {
			idx := strings.Index(out, "- Story #"+id+":")
			if idx <= pos {
				t.Fatalf("%s order wrong for %s:\n%s", tc.args, id, out)
			}
			pos = idx
		}
		if tc.notice != "" && !strings.Contains(out, tc.notice) {
			t.Fatalf("%s missing notice %q:\n%s", tc.args, tc.notice, out)
		}
	}
	defaultOut, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{}`))
	wantDefaultHeader := "Shortcut due | bucket: all | story type: all | workflow: all | stories scanned: 6 | pages scanned: 2 | has more pages: yes | scoped stories: 6 | overdue: 1 | due today: 2 | upcoming within 7 days: 3 | no deadline: 1 | matched: 6 | showing: 6\n"
	if err != nil || !strings.HasPrefix(defaultOut, wantDefaultHeader) {
		t.Fatalf("default header wrong: %v\n%s", err, defaultOut)
	}
	if out, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{"pages":1}`)); err != nil ||
		!strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "has more pages: yes") || !strings.Contains(out, "stories scanned: 5") ||
		!strings.Contains(out, "matched: 5 | showing: 5") || strings.Count(out, "\n- Story #") != 5 {
		t.Fatalf("page bound wrong: %v\n%s", err, out)
	}
	fullOut, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{"pages":5}`))
	if err != nil ||
		!strings.Contains(fullOut, "pages scanned: 3") || !strings.Contains(fullOut, "has more pages: no") || !strings.Contains(fullOut, "stories scanned: 9") ||
		!strings.Contains(fullOut, "scoped stories: 9") || !strings.Contains(fullOut, "overdue: 1") || !strings.Contains(fullOut, "due today: 2") ||
		!strings.Contains(fullOut, "upcoming within 7 days: 5") || !strings.Contains(fullOut, "no deadline: 2") || !strings.Contains(fullOut, "matched: 9 | showing: 9") {
		t.Fatalf("full scan wrong: %v\n%s", err, fullOut)
	}
	last4 := strings.Index(fullOut, "- Story #4:")
	last12 := strings.Index(fullOut, "- Story #12:")
	if last4 < 0 || last12 < 0 || last4 > last12 {
		t.Fatalf("undated stories not sorted by ID ascending:\n%s", fullOut)
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations after bucket calls: %v", v)
	}
}

func TestDueToolStopsOnEmptyRepeatedAndCyclicNextLinks(t *testing.T) {
	cases := []struct {
		name      string
		pages     map[string][]story
		next      map[string]string
		pagesReq  int
		wantPages int
		wantMore  string
		wantTasks int
		forbid    string
	}{
		{
			name:      "empty next link",
			pages:     map[string][]story{"": {{ID: 1, Name: "One"}}},
			next:      map[string]string{"": ""},
			pagesReq:  3,
			wantPages: 1,
			wantMore:  "no",
			wantTasks: 1,
		},
		{
			name: "empty page stops scanning",
			pages: map[string][]story{
				"":      {{ID: 1, Name: "One"}},
				"tok-1": {},
			},
			next:      map[string]string{"": "tok-1", "tok-1": "tok-2"},
			pagesReq:  5,
			wantPages: 2,
			wantMore:  "yes",
			wantTasks: 1,
			forbid:    "next=tok-2",
		},
		{
			name: "repeated token",
			pages: map[string][]story{
				"":      {{ID: 1, Name: "One"}},
				"tok-1": {{ID: 2, Name: "Two"}},
			},
			next:      map[string]string{"": "tok-1", "tok-1": "tok-1"},
			pagesReq:  5,
			wantPages: 2,
			wantMore:  "no",
			wantTasks: 2,
		},
		{
			name: "cyclic token",
			pages: map[string][]story{
				"":      {{ID: 1, Name: "One"}},
				"tok-1": {{ID: 2, Name: "Two"}},
				"tok-2": {{ID: 3, Name: "Three"}},
			},
			next:      map[string]string{"": "tok-1", "tok-1": "tok-2", "tok-2": "tok-1"},
			pagesReq:  5,
			wantPages: 3,
			wantMore:  "no",
			wantTasks: 3,
		},
		{
			name: "page bound reached with more pages",
			pages: map[string][]story{
				"":      {{ID: 1, Name: "One"}},
				"tok-1": {{ID: 2, Name: "Two"}},
				"tok-2": {{ID: 3, Name: "Three"}},
			},
			next:      map[string]string{"": "tok-1", "tok-1": "tok-2"},
			pagesReq:  2,
			wantPages: 2,
			wantMore:  "yes",
			wantTasks: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDueServer(t, tc.pages, tc.next)
			a := f.app(dueTestNow())
			out, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(fmt.Sprintf(`{"pages":%d}`, tc.pagesReq)))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				fmt.Sprintf("pages scanned: %d", tc.wantPages),
				"has more pages: " + tc.wantMore,
				fmt.Sprintf("stories scanned: %d", tc.wantTasks),
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("missing %q in:\n%s", want, out)
				}
			}
			if tc.forbid != "" && strings.Contains(strings.Join(f.recorded(), "\n"), tc.forbid) {
				t.Fatalf("followed forbidden next token %q: %v", tc.forbid, f.recorded())
			}
			if v := f.takeViolations(); len(v) > 0 {
				t.Fatalf("violations: %v", v)
			}
		})
	}
}

func TestDueToolRejectsInvalidArguments(t *testing.T) {
	f := newDueServer(t, map[string][]story{}, nil)
	a := f.app(dueTestNow())
	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"null root", []byte(`null`), "expected JSON object"},
		{"unknown field", []byte(`{"extra":1}`), "unknown JSON field"},
		{"unknown case field", []byte(`{"BUCKET":"all"}`), "must match exact key"},
		{"duplicate key", []byte(`{"bucket":"all","bucket":"overdue"}`), "duplicate JSON key"},
		{"case-folded duplicate", []byte(`{"bucket":"all","BUCKET":"overdue"}`), "case-conflicting"},
		{"escaped duplicate key", []byte(`{"bucket":"all","\u0062ucket":"overdue"}`), "duplicate JSON key"},
		{"long s folded key", []byte(`{"story_type":"all","\u017ftory_type":"bug"}`), "case-conflicting"},
		{"story_type wrong type number", []byte(`{"story_type":5}`), "must be a string"},
		{"story_type wrong type bool", []byte(`{"story_type":true}`), "must be a string"},
		{"story_type wrong type object", []byte(`{"story_type":{}}`), "must be a string"},
		{"story_type wrong type array", []byte(`{"story_type":[]}`), "must be a string"},
		{"story_type null", []byte(`{"story_type":null}`), "must be a string"},
		{"story_type empty string", []byte(`{"story_type":""}`), "story_type must be"},
		{"story_type invalid value", []byte(`{"story_type":"task"}`), "story_type must be"},
		{"story_type wrong case", []byte(`{"story_type":"Feature"}`), "story_type must be"},
		{"story_type spaces", []byte(`{"story_type":"   "}`), "story_type must be"},
		{"workflow_id wrong type", []byte(`{"workflow_id":"1"}`), "must be an integer"},
		{"workflow_id bool", []byte(`{"workflow_id":true}`), "must be an integer"},
		{"workflow_id fractional", []byte(`{"workflow_id":1.5}`), "must be an integer"},
		{"workflow_id float integer", []byte(`{"workflow_id":1.0}`), "must be an integer"},
		{"workflow_id exponent", []byte(`{"workflow_id":1e1}`), "must be an integer"},
		{"workflow_id null", []byte(`{"workflow_id":null}`), "must be an integer"},
		{"workflow_id zero", []byte(`{"workflow_id":0}`), "workflow_id must be"},
		{"workflow_id negative", []byte(`{"workflow_id":-1}`), "workflow_id must be"},
		{"workflow_id overflow", []byte(`{"workflow_id":99999999999999999999}`), "must be an integer"},
		{"bucket wrong type number", []byte(`{"bucket":5}`), "must be a string"},
		{"bucket wrong type bool", []byte(`{"bucket":true}`), "must be a string"},
		{"bucket wrong type object", []byte(`{"bucket":{}}`), "must be a string"},
		{"bucket wrong type array", []byte(`{"bucket":[]}`), "must be a string"},
		{"bucket null", []byte(`{"bucket":null}`), "must be a string"},
		{"bucket empty string", []byte(`{"bucket":""}`), "bucket must be"},
		{"bucket invalid value", []byte(`{"bucket":"later"}`), "bucket must be"},
		{"bucket wrong case", []byte(`{"bucket":"All"}`), "bucket must be"},
		{"bucket spaces", []byte(`{"bucket":"   "}`), "bucket must be"},
		{"days wrong type", []byte(`{"days":"7"}`), "must be an integer"},
		{"days bool", []byte(`{"days":true}`), "must be an integer"},
		{"days fractional", []byte(`{"days":1.5}`), "must be an integer"},
		{"days float integer", []byte(`{"days":1.0}`), "must be an integer"},
		{"days exponent", []byte(`{"days":1e1}`), "must be an integer"},
		{"days null", []byte(`{"days":null}`), "must be an integer"},
		{"days zero", []byte(`{"days":0}`), "days must be"},
		{"days too high", []byte(`{"days":31}`), "days must be"},
		{"days negative", []byte(`{"days":-1}`), "days must be"},
		{"days overflow", []byte(`{"days":99999999999999999999}`), "must be an integer"},
		{"pages wrong type", []byte(`{"pages":"2"}`), "must be an integer"},
		{"pages bool", []byte(`{"pages":true}`), "must be an integer"},
		{"pages fractional", []byte(`{"pages":1.5}`), "must be an integer"},
		{"pages float integer", []byte(`{"pages":1.0}`), "must be an integer"},
		{"pages exponent", []byte(`{"pages":1e1}`), "must be an integer"},
		{"pages null", []byte(`{"pages":null}`), "must be an integer"},
		{"pages zero", []byte(`{"pages":0}`), "pages must be"},
		{"pages too high", []byte(`{"pages":6}`), "pages must be"},
		{"pages negative", []byte(`{"pages":-1}`), "pages must be"},
		{"pages overflow", []byte(`{"pages":99999999999999999999}`), "must be an integer"},
		{"limit wrong type", []byte(`{"limit":"5"}`), "must be an integer"},
		{"limit bool", []byte(`{"limit":false}`), "must be an integer"},
		{"limit fractional", []byte(`{"limit":2.5}`), "must be an integer"},
		{"limit float integer", []byte(`{"limit":2.0}`), "must be an integer"},
		{"limit exponent", []byte(`{"limit":2e1}`), "must be an integer"},
		{"limit null", []byte(`{"limit":null}`), "must be an integer"},
		{"limit zero", []byte(`{"limit":0}`), "limit must be"},
		{"limit too high", []byte(`{"limit":51}`), "limit must be"},
		{"limit negative", []byte(`{"limit":-1}`), "limit must be"},
		{"limit overflow", []byte(`{"limit":99999999999999999999}`), "must be an integer"},
		{"trailing token", []byte(`{} {}`), "trailing JSON value"},
		{"array root", []byte(`[]`), "expected JSON object"},
		{"string root", []byte(`"all"`), "expected JSON object"},
		{"number root", []byte(`123`), "expected JSON object"},
		{"bool root", []byte(`true`), "expected JSON object"},
		{"deep nesting", []byte(`{"bucket":` + strings.Repeat(`{"a":`, 70) + `{}` + strings.Repeat(`}`, 70) + `}`), "nesting depth"},
		{"oversized payload", []byte(`{"bucket":"` + strings.Repeat("x", maxDueArgsBytes+10) + `"}`), "too large"},
		{"invalid UTF-8", []byte{'{', '"', 'b', 'u', 'c', 'k', 'e', 't', '"', ':', '"', 0xff, '"', '}'}, "UTF-8"},
		{"lone high surrogate", []byte(`{"bucket":"\ud800"}`), "lone surrogates"},
		{"lone low surrogate", []byte(`{"bucket":"\udc00"}`), "lone surrogates"},
		{"lone high then text", []byte(`{"bucket":"\ud800x"}`), "lone surrogates"},
		{"text then lone low", []byte(`{"bucket":"x\udc00"}`), "lone surrogates"},
		{"lone surrogate in key", []byte(`{"\ud800":1}`), "lone surrogates"},
		{"escaped control in bucket", []byte(`{"bucket":"\u0007\u202e"}`), "bucket must be"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := a.callTool(t.Context(), "shortcut_due", tc.raw)
			if err == nil {
				t.Fatalf("accepted invalid arguments %s: %s", tc.raw, out)
			}
			if !strings.Contains(err.Error(), "invalid arguments") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q for %s does not contain %q", err, tc.raw, tc.want)
			}
		})
	}
	if paths := f.recorded(); len(paths) != 0 {
		t.Fatalf("invalid arguments made requests: %v", paths)
	}
}

func TestDueToolValidationBeforeConfigurationAndUnknownTool(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{"bucket":"all"}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured shortcut_due error = %v", err)
	}
	if _, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{"unknown":true}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unknown field on unconfigured app = %v", err)
	}
	for _, raw := range []string{`{"story_type":"other"}`, `{"workflow_id":0}`, `{"limit":51}`} {
		if _, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
			t.Fatalf("invalid %s on unconfigured app = %v", raw, err)
		}
	}
	f := newDueServer(t, map[string][]story{}, nil)
	fa := f.app(dueTestNow())
	if _, err := fa.callTool(t.Context(), "shortcut_due", json.RawMessage(`{"bucket":"all","unknown":true}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unknown field error = %v", err)
	}
	if paths := f.recorded(); len(paths) != 0 {
		t.Fatalf("unknown field made a request: %v", paths)
	}
	for _, raw := range []string{`{"story_id":"not-a-number"}`, `{"story_id":0}`} {
		if _, err := fa.callTool(t.Context(), "shortcut_story", json.RawMessage(raw)); err == nil {
			t.Fatalf("shortcut_story accepted %s", raw)
		}
	}
	if _, err := fa.callTool(t.Context(), "no_such_tool", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "no tool") {
		t.Fatalf("unknown tool error = %v", err)
	}
}

func TestDueToolRedactsSplitSecretsAndErrors(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	splitVariation := token[:4] + "\ufe0f" + token[4:]
	stories := []story{{
		ID:          1,
		Name:        "Title " + splitZero,
		Description: "Line one https://user:secretpass@shortcut.example/x\nLine two " + splitBidi + "\nProxy http://proxyuser:proxy\u200bpass@proxy.example:8080",
		Deadline:    "2026-12-28",
		StoryType:   "feature",
		WorkflowID:  1,
	}}
	f := newDueServer(t, map[string][]story{"": stories}, nil)
	out, err := f.app(dueTestNow()).callTool(t.Context(), "shortcut_due", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("missing redaction marker:\n%s", out)
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitVariation, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00", "\ufe0f"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("due output leaked %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "Title [REDACTED]") || !strings.Contains(out, "https://[REDACTED]@shortcut.example/x") {
		t.Fatalf("due output missing positive redaction:\n%s", out)
	}

	raw := errors.New("proxyconnect http://proxyuser:proxypass@proxy.example failed: Shortcut-Token: " + splitZero)
	cl := newClient("https://api.app.shortcut.com/api/v3", token)
	cl.http = &http.Client{Transport: failingTransport{err: raw}}
	ea := &app{client: cl, receipts: newWriteStore(""), now: func() time.Time { return dueTestNow() }}
	_, err = ea.callTool(t.Context(), "shortcut_due", json.RawMessage(`{}`))
	if !errors.Is(err, errUnavailable) || !errors.Is(err, raw) {
		t.Fatalf("transport error chain = %v", err)
	}
	for _, leaked := range []string{token, splitZero, "proxyuser", "proxypass", "secretpass"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("transport error leaked %q: %s", leaked, err)
		}
	}
	if strings.Contains(err.Error(), "\u200b") {
		t.Fatalf("transport error kept invisible character: %q", err.Error())
	}
}

func TestDueToolClockInjectionAndTimeZoneDeterminism(t *testing.T) {
	pages := map[string][]story{"": {
		{ID: 1, Name: "Past today", Deadline: "2026-12-29T22:00:00Z"},
		{ID: 2, Name: "Later today", Deadline: "2026-12-29T23:45:00Z"},
		{ID: 3, Name: "Tomorrow UTC", Deadline: "2026-12-30T00:15:00Z"},
		{ID: 4, Name: "Offset to tomorrow", Deadline: "2026-12-29T23:59:59-02:00"},
	}}
	f := newDueServer(t, pages, nil)
	instant := time.Date(2026, 12, 29, 23, 30, 0, 0, time.UTC)
	var outputs []string
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)} {
		a := &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return instant.In(zone) }}
		out, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, out)
	}
	for i := 1; i < len(outputs); i++ {
		if outputs[i] != outputs[0] {
			t.Fatalf("output depends on clock zone:\n%s\n---\n%s", outputs[0], outputs[i])
		}
	}
	for _, want := range []string{"scoped stories: 4", "overdue: 0", "due today: 2", "upcoming within 7 days: 4", "no deadline: 0"} {
		if !strings.Contains(outputs[0], want) {
			t.Fatalf("missing %q in:\n%s", want, outputs[0])
		}
	}
	if !strings.Contains(outputs[0], "- Story #3:") || !strings.Contains(outputs[0], "state: upcoming") {
		t.Fatalf("UTC offset timestamp not classified by UTC date:\n%s", outputs[0])
	}
}

func TestDueToolOutputBounds(t *testing.T) {
	ascii := strings.Repeat("a", 90001)
	clippedASCII := clipOutput(ascii, maxDueOutputRunes, maxDueOutputBytes)
	if len([]rune(clippedASCII)) > maxDueOutputRunes || len(clippedASCII) > maxDueOutputBytes || !strings.HasSuffix(clippedASCII, "…") || len(clippedASCII) == 0 {
		t.Fatalf("ASCII clip wrong: runes=%d bytes=%d", len([]rune(clippedASCII)), len(clippedASCII))
	}
	cjk := strings.Repeat("字", 40000)
	clippedCJK := clipOutput(cjk, maxDueOutputRunes, maxDueOutputBytes)
	if len([]rune(clippedCJK)) > maxDueOutputRunes || len(clippedCJK) > maxDueOutputBytes || !strings.HasSuffix(clippedCJK, "…") || len(clippedCJK) == 0 {
		t.Fatalf("CJK clip wrong: runes=%d bytes=%d", len([]rune(clippedCJK)), len(clippedCJK))
	}
	stories := make([]story, 50)
	for i := range stories {
		stories[i] = story{
			ID:          int64(i + 1),
			Name:        strings.Repeat("字", 600),
			Description: strings.Repeat("文", 600),
			Deadline:    "2026-12-28",
			StoryType:   "feature",
			WorkflowID:  1,
		}
	}
	f := newDueServer(t, map[string][]story{"": stories}, nil)
	out, err := f.app(dueTestNow()).callTool(t.Context(), "shortcut_due", json.RawMessage(`{"pages":1,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(out)) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
		t.Fatalf("tool output bounds exceeded: runes=%d bytes=%d", len([]rune(out)), len(out))
	}
	if out == "" || !strings.Contains(out, "- Story #1:") || !strings.Contains(out, "(output cap reached)") {
		t.Fatalf("tool output was not capped with a clear notice: prefix=%q", clipText(out, 80))
	}
	emitted := strings.Count(out, "\n- Story #")
	if emitted == 0 || emitted >= 50 {
		t.Fatalf("emitted = %d, want 0 < emitted < 50", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("matched: 50 | showing: %d\n", emitted)) {
		t.Fatalf("header showing does not match emitted %d:\n%s", emitted, out[:min(len(out), 400)])
	}
	if got := strings.Count(out, "  Type: "); got != emitted {
		t.Fatalf("Type lines = %d, want %d complete story blocks", got, emitted)
	}
	if !strings.HasSuffix(out, "(output cap reached).\n") {
		t.Fatalf("capped output tail = %q", out[max(0, len(out)-60):])
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "- Story #") {
			if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "  Type: ") {
				t.Fatalf("partial story block emitted at line %d: %q", i, line)
			}
		}
	}
}

func TestDueToolOutputCapKeepsWholeStoriesAndAccurateHeader(t *testing.T) {
	stories := make([]story, 40)
	for i := range stories {
		stories[i] = story{
			ID:          int64(i + 1),
			Name:        fmt.Sprintf("Story %d ", i+1) + strings.Repeat("名", 600),
			Description: strings.Repeat("注", 700),
			Deadline:    "2026-12-28",
			StoryType:   "feature",
			WorkflowID:  1,
		}
	}
	f := newDueServer(t, map[string][]story{"": stories}, nil)
	a := f.app(dueTestNow())
	out, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{"pages":1,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(out)) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
		t.Fatalf("capped output bounds exceeded: runes=%d bytes=%d", len([]rune(out)), len(out))
	}
	emitted := strings.Count(out, "\n- Story #")
	if emitted == 0 || emitted >= 40 {
		t.Fatalf("emitted = %d, want 0 < emitted < 40", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("matched: 40 | showing: %d\n", emitted)) {
		t.Fatalf("header showing wrong for emitted %d", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("Showing first %d of 40 matched stories; (output cap reached).\n", emitted)) {
		t.Fatalf("cap notice wrong for matched <= limit:\n%s", out[max(0, len(out)-200):])
	}
	if strings.Contains(out, "raise limit") || strings.Contains(out, "narrow story_type") {
		t.Fatal("capped output suggested raising limit or narrowing")
	}
	if strings.Count(out, "  Type: ") != emitted || strings.Count(out, "  Description: ") != emitted {
		t.Fatalf("story blocks incomplete: type=%d description=%d emitted=%d", strings.Count(out, "  Type: "), strings.Count(out, "  Description: "), emitted)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	blocks := 0
	for i, line := range lines {
		if strings.HasPrefix(line, "- Story #") {
			blocks++
			if i+2 >= len(lines) || !strings.HasPrefix(lines[i+1], "  Type: ") || !strings.HasPrefix(lines[i+2], "  Description: ") {
				t.Fatalf("block %d incomplete at line %d: %q", blocks, i, lines[max(0, i-1):min(len(lines), i+3)])
			}
		}
	}
	if blocks != emitted {
		t.Fatalf("blocks = %d, emitted = %d", blocks, emitted)
	}
	small := make([]story, 3)
	for i := range small {
		small[i] = story{ID: int64(i + 1), Name: fmt.Sprintf("Small %d", i+1), Deadline: "2026-12-28", StoryType: "feature", WorkflowID: 1}
	}
	sf := newDueServer(t, map[string][]story{"": small}, nil)
	smallOut, err := sf.app(dueTestNow()).callTool(t.Context(), "shortcut_due", json.RawMessage(`{"pages":1,"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(smallOut, "matched: 3 | showing: 2\n") || !strings.Contains(smallOut, "Showing first 2 of 3 matched stories; raise limit to see more.") || strings.Contains(smallOut, "output cap reached") {
		t.Fatalf("small output notice wrong:\n%s", smallOut)
	}
}

func TestDueToolReportRedactsFieldsWithoutSecondPass(t *testing.T) {
	clearProxyEnv(t)
	token := testToken
	stories := []story{{
		ID:          42,
		Name:        "Title " + token + " Shortcut-Token: " + token,
		Description: "Notes https://user:secretpass@shortcut.example/x\nSecond " + token,
		Deadline:    "2026-12-31",
		StoryType:   "feature",
		WorkflowID:  1,
	}}
	f := newDueServer(t, map[string][]story{"": stories}, nil)
	out, err := f.app(dueTestNow()).callTool(t.Context(), "shortcut_due", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{token, "secretpass", "user:secretpass"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("due report leaked %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "- Story #42: Title [REDACTED] Shortcut-Token: [REDACTED]") {
		t.Fatalf("title/header redaction missing:\n%s", out)
	}
	if !strings.Contains(out, "https://[REDACTED]@shortcut.example/x") {
		t.Fatalf("description URL userinfo redaction missing:\n%s", out)
	}
	if strings.Contains(out, "[REDACTED] [REDACTED]") {
		t.Fatalf("double redaction artifact:\n%s", out)
	}

	single := []story{{ID: 42, Name: "Alpha", Deadline: "2026-12-31", StoryType: "feature", WorkflowID: 1}}
	sf := newDueServer(t, map[string][]story{"": single}, nil)
	shortToken := "1"
	sf.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Shortcut-Token") != shortToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/member":
			_ = json.NewEncoder(w).Encode(member{ID: "member-1", MentionName: "reader"})
		default:
			_ = json.NewEncoder(w).Encode(storyPage{Data: single})
		}
	})
	sa := &app{client: newClient(sf.srv.URL, shortToken), receipts: newWriteStore(""), now: func() time.Time { return dueTestNow() }}
	shortOut, err := sa.callTool(t.Context(), "shortcut_due", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"stories scanned: 1", "scoped stories: 1", "workflow ID: 1", "matched: 1 | showing: 1\n", "- Story #42: Alpha"} {
		if !strings.Contains(shortOut, want) {
			t.Fatalf("short token rewrote report counters, missing %q:\n%s", want, shortOut)
		}
	}
}

func TestDueToolTransportErrorPreservesContextChain(t *testing.T) {
	cl := newClient("https://api.app.shortcut.com/api/v3", testToken)
	cl.http = &http.Client{Transport: failingTransport{err: context.DeadlineExceeded}}
	a := &app{client: cl, receipts: newWriteStore("")}
	_, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{}`))
	if !errors.Is(err, errUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline error chain = %v", err)
	}
	cl = newClient("https://api.app.shortcut.com/api/v3", testToken)
	cl.http = &http.Client{Transport: failingTransport{err: context.Canceled}}
	a = &app{client: cl, receipts: newWriteStore("")}
	_, err = a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{}`))
	if !errors.Is(err, errUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error chain = %v", err)
	}
}

func TestDueToolConcurrentReadsDeterministic(t *testing.T) {
	pages, next := dueFixturePages()
	f := newDueServer(t, pages, next)
	a := f.app(dueTestNow())
	const workers = 16
	const iterations = 4
	results := make([][]string, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for range iterations {
				out, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(`{"bucket":"all","pages":2,"limit":20}`))
				if err != nil {
					errs <- err
					return
				}
				results[w] = append(results[w], out)
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	wantHeader := "Shortcut due | bucket: all | story type: all | workflow: all | stories scanned: 6 | pages scanned: 2 | has more pages: yes | scoped stories: 6 | overdue: 1 | due today: 2 | upcoming within 7 days: 3 | no deadline: 1 | matched: 6 | showing: 6\n"
	for w := range workers {
		if len(results[w]) != iterations {
			t.Fatalf("worker %d returned %d results", w, len(results[w]))
		}
		for i := range results[w] {
			if !strings.HasPrefix(results[w][i], wantHeader) || !strings.Contains(results[w][i], "- Story #3:") {
				t.Fatalf("worker %d iteration %d output wrong:\n%s", w, i, results[w][i])
			}
			if results[w][i] != results[0][i] {
				t.Fatalf("concurrent output differs for worker %d iteration %d", w, i)
			}
		}
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("concurrent query violations: %v", v)
	}
}

func TestDueToolScopeFilterIsolatesCounts(t *testing.T) {
	pages, next := dueFixturePages()
	f := newDueServer(t, pages, next)
	a := f.app(dueTestNow())
	cases := []struct {
		args    string
		header  string
		matched int
	}{
		{
			`{"story_type":"feature","pages":2}`,
			"Shortcut due | bucket: all | story type: feature | workflow: all | stories scanned: 6 | pages scanned: 2 | has more pages: yes | scoped stories: 4 | overdue: 0 | due today: 2 | upcoming within 7 days: 3 | no deadline: 1 | matched: 4 | showing: 4\n",
			4,
		},
		{
			`{"workflow_id":2,"pages":2}`,
			"Shortcut due | bucket: all | story type: all | workflow: 2 | stories scanned: 6 | pages scanned: 2 | has more pages: yes | scoped stories: 2 | overdue: 0 | due today: 2 | upcoming within 7 days: 2 | no deadline: 0 | matched: 2 | showing: 2\n",
			2,
		},
		{
			`{"story_type":"bug","workflow_id":1,"pages":3}`,
			"Shortcut due | bucket: all | story type: bug | workflow: 1 | stories scanned: 9 | pages scanned: 3 | has more pages: no | scoped stories: 2 | overdue: 1 | due today: 0 | upcoming within 7 days: 1 | no deadline: 0 | matched: 2 | showing: 2\n",
			2,
		},
		{
			`{"story_type":"feature","workflow_id":1,"bucket":"overdue","pages":3}`,
			"Shortcut due | bucket: overdue | story type: feature | workflow: 1 | stories scanned: 9 | pages scanned: 3 | has more pages: no | scoped stories: 4 | overdue: 0 | due today: 0 | upcoming within 7 days: 2 | no deadline: 2 | matched: 0 | showing: 0\n",
			0,
		},
	}
	for _, tc := range cases {
		out, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		if !strings.HasPrefix(out, tc.header) {
			t.Fatalf("%s header mismatch\nwant: %q\ngot:\n%s", tc.args, tc.header, out)
		}
		if got := strings.Count(out, "\n- Story #"); got != tc.matched {
			t.Fatalf("%s listed %d stories, want %d:\n%s", tc.args, got, tc.matched, out)
		}
	}
}

func TestDueToolLimitNoticeAtMaximum(t *testing.T) {
	stories := make([]story, 55)
	for i := range stories {
		stories[i] = story{ID: int64(i + 1), Name: fmt.Sprintf("Story %d", i+1), Deadline: "2026-12-31", StoryType: "feature", WorkflowID: 1}
	}
	f := newDueServer(t, map[string][]story{"": stories}, nil)
	out, err := f.app(dueTestNow()).callTool(t.Context(), "shortcut_due", json.RawMessage(`{"pages":1,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 55 | showing: 50\n") {
		t.Fatalf("header wrong:\n%s", out[:min(len(out), 400)])
	}
	if !strings.Contains(out, "Showing first 50 of 55 matched stories; narrow story_type, workflow_id, bucket or days to see more.") {
		t.Fatalf("max-limit notice wrong:\n%s", out[max(0, len(out)-200):])
	}
	if strings.Contains(out, "raise limit") {
		t.Fatal("max-limit notice suggested raising limit")
	}
	if strings.Count(out, "\n- Story #") != 50 {
		t.Fatalf("expected 50 stories, got %d", strings.Count(out, "\n- Story #"))
	}
}

func TestDueToolClassifiesEarlyYearDeadlines(t *testing.T) {
	stories := []story{
		{ID: 1, Name: "Date year one", Deadline: "0001-01-01", StoryType: "feature", WorkflowID: 1},
		{ID: 2, Name: "Timestamp year one", Deadline: "0001-01-01T00:00:00Z", StoryType: "feature", WorkflowID: 1},
	}
	f := newDueServer(t, map[string][]story{"": stories}, nil)
	out, err := f.app(dueTestNow()).callTool(t.Context(), "shortcut_due", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"overdue: 2", "due today: 0", "upcoming within 7 days: 0", "no deadline: 0", "matched: 2 | showing: 2", "- Story #1: Date year one", "state: overdue"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestDueToolSortsDeadlinesAcrossYearBoundaries(t *testing.T) {
	stories := []story{
		{ID: 4, Name: "Undated", StoryType: "feature", WorkflowID: 1},
		{ID: 3, Name: "Next year", Deadline: "2027-01-01", StoryType: "feature", WorkflowID: 1},
		{ID: 2, Name: "This week", Deadline: "2026-12-28", StoryType: "feature", WorkflowID: 1},
		{ID: 1, Name: "Early year", Deadline: "0001-12-31", StoryType: "feature", WorkflowID: 1},
		{ID: 5, Name: "Offset next year", Deadline: "2026-12-31T23:30:00-02:00", StoryType: "feature", WorkflowID: 1},
	}
	f := newDueServer(t, map[string][]story{"": stories}, nil)
	out, err := f.app(dueTestNow()).callTool(t.Context(), "shortcut_due", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"overdue: 2", "upcoming within 7 days: 2", "no deadline: 1", "matched: 5 | showing: 5"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	order := []string{"- Story #1:", "- Story #2:", "- Story #3:", "- Story #5:", "- Story #4:"}
	pos := -1
	for _, want := range order {
		idx := strings.Index(out, want)
		if idx <= pos {
			t.Fatalf("cross-year order wrong at %q:\n%s", want, out)
		}
		pos = idx
	}
}

func TestSharedDecodeRejectsInvalidUTF8AndLoneSurrogates(t *testing.T) {
	var out struct {
		Next string `json:"next"`
	}
	if err := decode(json.RawMessage{'{', '"', 'n', 'e', 'x', 't', '"', ':', '"', 0xff, '"', '}'}, &out); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("decode accepted invalid UTF-8: %v", err)
	}
	if err := decode(json.RawMessage(`{"next":"\ud800"}`), &out); err == nil || !strings.Contains(err.Error(), "surrogates") {
		t.Fatalf("decode accepted lone surrogate: %v", err)
	}
	a := newFakeShortcut(t).app()
	if _, err := a.callTool(t.Context(), "shortcut_stories", json.RawMessage(`{"next":"\ud800"}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("shortcut_stories accepted lone surrogate: %v", err)
	}
}
