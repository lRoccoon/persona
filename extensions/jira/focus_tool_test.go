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

	"github.com/nwverse/persona/sdk/go/wire"
)

type focusFake struct {
	srv    *httptest.Server
	mu     sync.Mutex
	tokens []string
}

func newFocusFake(t *testing.T, bodies map[string]string) *focusFake {
	t.Helper()
	f := &focusFake{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/search/jql" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		token := r.URL.Query().Get("nextPageToken")
		f.mu.Lock()
		f.tokens = append(f.tokens, token)
		f.mu.Unlock()
		body, ok := bodies[token]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *focusFake) app(now time.Time) *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return now }}
}

func (f *focusFake) requested() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.tokens...)
}

func focusIssueJSON(key, id, summary, projectKey, projectName, priority, status, issueType, updated string) map[string]any {
	return map[string]any{
		"id":  id,
		"key": key,
		"fields": map[string]any{
			"summary":   summary,
			"project":   map[string]any{"id": "p-" + projectKey, "key": projectKey, "name": projectName},
			"priority":  map[string]any{"id": "pr", "name": priority},
			"status":    map[string]any{"id": "s", "name": status},
			"issuetype": map[string]any{"id": "t", "name": issueType},
			"updated":   updated,
		},
	}
}

func focusPageJSON(issues []map[string]any, next string, isLast bool) string {
	payload := map[string]any{"issues": issues, "isLast": isLast}
	if next != "" {
		payload["nextPageToken"] = next
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

func TestFocusToolSchemaAndValidationBeforeConfig(t *testing.T) {
	var focus *tool
	for i := range readTools {
		if readTools[i].Name == "jira_focus" {
			focus = &readTools[i]
		}
	}
	if focus == nil {
		t.Fatal("jira_focus missing from readTools")
	}
	if focus.InputSchema["additionalProperties"] != false {
		t.Fatalf("additionalProperties = %v, want false", focus.InputSchema["additionalProperties"])
	}
	props, _ := focus.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"project", "priority", "query", "filter", "days", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("schema missing property %q", key)
		}
	}
	if strings.Contains(focus.Description, "confirm_always") || strings.Contains(focus.Description, "approval prompt") {
		t.Fatalf("jira_focus description suggests a write: %s", focus.Description)
	}

	unconfigured := newApp()
	bad := []struct {
		name string
		raw  string
	}{
		{"unknown key", `{"unknown":1}`},
		{"duplicate key", `{"project":"a","project":"b"}`},
		{"case folded key", `{"PAGES":1}`},
		{"unicode fold key", `{"pages":1,"pageſ":2}`},
		{"explicit null string", `{"project":null}`},
		{"explicit null int", `{"days":null}`},
		{"explicit empty project", `{"project":""}`},
		{"explicit empty priority", `{"priority":""}`},
		{"explicit empty query", `{"query":""}`},
		{"explicit empty filter", `{"filter":""}`},
		{"invisible query", `{"query":"\u200b"}`},
		{"invisible query with spaces", `{"query":"\u200b \u200d"}`},
		{"invisible project", `{"project":"\u200b"}`},
		{"invisible priority", `{"priority":"\u200b"}`},
		{"bidi project", `{"project":"EN\u202eG"}`},
		{"bidi priority", `{"priority":"Hi\u202egh"}`},
		{"control project", `{"project":"ENG\n"}`},
		{"tab priority", `{"priority":"\t"}`},
		{"whitespace project", `{"project":"   "}`},
		{"float days", `{"days":1.0}`},
		{"scientific days", `{"days":1e2}`},
		{"float limit", `{"limit":2.5}`},
		{"days zero", `{"days":0}`},
		{"days high", `{"days":91}`},
		{"days negative", `{"days":-1}`},
		{"days overflow", `{"days":99999999999999999999}`},
		{"pages zero", `{"pages":0}`},
		{"pages high", `{"pages":6}`},
		{"limit zero", `{"limit":0}`},
		{"limit high", `{"limit":51}`},
		{"bad filter", `{"filter":"today"}`},
		{"top-level null", `null`},
		{"array", `[]`},
		{"trailing object", `{} {}`},
		{"lone high surrogate", `{"query":"\ud800"}`},
		{"lone low surrogate", `{"project":"\udc00"}`},
		{"control in query", `{"query":"a\u0007b"}`},
		{"query too long", `{"query":"` + strings.Repeat("q", 201) + `"}`},
		{"project too long", `{"project":"` + strings.Repeat("p", 201) + `"}`},
		{"priority too long", `{"priority":"` + strings.Repeat("p", 101) + `"}`},
		{"oversized payload", `{"query":"` + strings.Repeat("q", 5000) + `"}`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, err := unconfigured.callTool(t.Context(), "jira_focus", json.RawMessage(tc.raw))
			if err == nil || !strings.Contains(err.Error(), "invalid arguments") {
				t.Fatalf("callTool accepted %s: %v", tc.name, err)
			}
		})
	}
	if _, err := unconfigured.callTool(t.Context(), "jira_focus", json.RawMessage("{\"query\":\"\xff\"}")); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("invalid UTF-8 accepted: %v", err)
	}

	// Valid arguments reach the configuration check instead of failing validation.
	for _, raw := range []string{
		`{}`,
		`{"project":"ENG","priority":"High","query":"bug","filter":"all","days":7,"pages":2,"limit":20}`,
		`{"filter":"recent","days":1,"pages":1,"limit":1}`,
		`{"filter":"stale","days":90,"pages":5,"limit":50}`,
		`{"query":"` + strings.Repeat("q", 200) + `"}`,
		`{"query":"\ud83d\ude00"}`,
		`{"query":"gam\u200bma"}`,
	} {
		_, err := unconfigured.callTool(t.Context(), "jira_focus", json.RawMessage(raw))
		if err == nil || strings.Contains(err.Error(), "invalid arguments") {
			t.Fatalf("valid args %q rejected before config check: %v", raw, err)
		}
		if !strings.Contains(err.Error(), "not configured") {
			t.Fatalf("valid args %q did not reach config check: %v", raw, err)
		}
	}
	if _, err := unconfigured.callTool(t.Context(), "jira_missing", nil); err == nil || !strings.Contains(err.Error(), "no tool") {
		t.Fatalf("unknown tool error = %v", err)
	}
}

func TestParseJiraUpdatedFractionalSeconds(t *testing.T) {
	want := time.Date(2026, 12, 28, 10, 0, 0, 500000000, time.UTC)
	cases := map[string]time.Time{
		"2026-12-28T10:00:00.5+0000":         want,
		"2026-12-28T10:00:00.500-0000":       want,
		"2026-12-28T10:00:00.500000+0000":    want,
		"2026-12-28T17:00:00.5+0700":         want,
		"2026-12-28T10:00:00.5Z":             want,
		"2026-12-28T10:00:00.123456789+0000": time.Date(2026, 12, 28, 10, 0, 0, 123456789, time.UTC),
		"2026-12-28T10:00:00+0000":           time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC),
	}
	for raw, expected := range cases {
		parsed, ok := parseJiraUpdated(raw)
		if !ok || !parsed.Equal(expected) || parsed.Location() != time.UTC {
			t.Fatalf("parseJiraUpdated(%q) = %v ok=%v, want %v", raw, parsed, ok, expected)
		}
	}
	for _, bad := range []string{"", "not-a-date", "2026-12-28", "2026-12-28T10:00:00"} {
		if _, ok := parseJiraUpdated(bad); ok {
			t.Fatalf("parseJiraUpdated accepted %q", bad)
		}
	}
}

func TestFocusToolCursorPaginationAndLoopProtection(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	p1 := focusPageJSON([]map[string]any{
		focusIssueJSON("ENG-1", "1", "One", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-28T10:00:00.000+0000"),
		focusIssueJSON("ENG-2", "2", "Two", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-27T10:00:00Z"),
	}, "t1", false)
	p2 := focusPageJSON([]map[string]any{
		focusIssueJSON("ENG-2", "2", "Two", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-27T10:00:00Z"),
		focusIssueJSON("ENG-3", "3", "Three", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-26T10:00:00Z"),
	}, "t2", false)
	p3 := focusPageJSON([]map[string]any{
		focusIssueJSON("ENG-4", "4", "Four", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-25T10:00:00Z"),
	}, "", true)

	t.Run("all pages", func(t *testing.T) {
		f := newFocusFake(t, map[string]string{"": p1, "t1": p2, "t2": p3})
		out, err := f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{"pages":5,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(f.requested(), ","); got != ",t1,t2" {
			t.Fatalf("tokens requested = %q", got)
		}
		for _, want := range []string{"issues scanned: 4", "pages scanned: 3", "has more pages: no", "matched: 4", "showing: 4"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in:\n%s", want, out)
			}
		}
		for _, key := range []string{"ENG-1", "ENG-2", "ENG-3", "ENG-4"} {
			if strings.Count(out, "- "+key+":") != 1 {
				t.Fatalf("%s not listed exactly once:\n%s", key, out)
			}
		}
	})

	t.Run("pages cap reports more", func(t *testing.T) {
		f := newFocusFake(t, map[string]string{"": p1, "t1": p2, "t2": p3})
		out, err := f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{"pages":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(f.requested(), ","); got != "" {
			t.Fatalf("tokens requested = %q", got)
		}
		if !strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "has more pages: yes") {
			t.Fatalf("pages cap report:\n%s", out)
		}
		f = newFocusFake(t, map[string]string{"": p1, "t1": p2, "t2": p3})
		out, err = f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{"pages":2}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "pages scanned: 2") || !strings.Contains(out, "has more pages: yes") {
			t.Fatalf("pages 2 report:\n%s", out)
		}
	})

	t.Run("empty page stops", func(t *testing.T) {
		empty := focusPageJSON(nil, "t2", false)
		f := newFocusFake(t, map[string]string{"": p1, "t1": empty})
		out, err := f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(f.requested(), ","); got != ",t1" {
			t.Fatalf("tokens requested = %q", got)
		}
		if !strings.Contains(out, "pages scanned: 2") || !strings.Contains(out, "has more pages: no") {
			t.Fatalf("empty page report:\n%s", out)
		}
	})

	t.Run("missing token stops", func(t *testing.T) {
		last := focusPageJSON([]map[string]any{focusIssueJSON("ENG-9", "9", "Nine", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-28T10:00:00Z")}, "", false)
		f := newFocusFake(t, map[string]string{"": last})
		out, err := f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "has more pages: no") {
			t.Fatalf("missing token report:\n%s", out)
		}
	})

	t.Run("repeated token cycle stops", func(t *testing.T) {
		cycle1 := focusPageJSON([]map[string]any{focusIssueJSON("ENG-1", "1", "One", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-28T10:00:00Z")}, "t1", false)
		cycle2 := focusPageJSON([]map[string]any{focusIssueJSON("ENG-2", "2", "Two", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-27T10:00:00Z")}, "t1", false)
		f := newFocusFake(t, map[string]string{"": cycle1, "t1": cycle2})
		out, err := f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(f.requested(), ","); got != ",t1" {
			t.Fatalf("tokens requested = %q", got)
		}
		if !strings.Contains(out, "pages scanned: 2") || !strings.Contains(out, "has more pages: no") {
			t.Fatalf("cycle report:\n%s", out)
		}
	})

	t.Run("invalid next token stops without request", func(t *testing.T) {
		badToken := strings.Repeat("x", 3000)
		page := focusPageJSON([]map[string]any{focusIssueJSON("ENG-1", "1", "One", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-28T10:00:00Z")}, badToken, false)
		f := newFocusFake(t, map[string]string{"": page})
		out, err := f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(f.requested()) != 1 || !strings.Contains(out, "has more pages: no") {
			t.Fatalf("invalid next token was followed: %v\n%s", f.requested(), out)
		}
	})

	t.Run("dedupe by ID when key is empty", func(t *testing.T) {
		page := focusPageJSON([]map[string]any{
			focusIssueJSON("", "7", "No key A", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-28T10:00:00Z"),
			focusIssueJSON("", "7", "No key A again", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-28T10:00:00Z"),
			focusIssueJSON("", "8", "No key B", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-27T10:00:00Z"),
		}, "", true)
		f := newFocusFake(t, map[string]string{"": page})
		out, err := f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "issues scanned: 2") || !strings.Contains(out, "- 7: No key A") || !strings.Contains(out, "- 8: No key B") {
			t.Fatalf("ID dedupe report:\n%s", out)
		}
	})

	t.Run("search error propagates", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		if _, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{}`)); err == nil {
			t.Fatal("500 did not fail jira_focus")
		}
	})
}

func TestFocusToolScopeQueryFilterSortAndCounts(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	issues := []map[string]any{
		focusIssueJSON("ENG-1", "1", "Alpha bug", "ENG", "Engineering", "High", "In Progress", "Task", "2026-12-28T10:00:00.000+0000"),
		focusIssueJSON("ENG-2", "2", "Beta feature", "OPS", "Operations", "Low", "Done", "Bug", "2026-12-20T10:00:00Z"),
		focusIssueJSON("ENG-3", "3", "Gamma \u200b bug", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-22T12:00:00Z"),
		focusIssueJSON("ENG-4", "4", "Unparseable", "ENG", "Engineering", "High", "To Do", "Task", "not-a-date"),
		focusIssueJSON("ENG-5", "5", "Zeta", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-28T05:00:00.000-0700"),
	}
	f := newFocusFake(t, map[string]string{"": focusPageJSON(issues, "", true)})
	a := f.app(now)

	t.Run("project matches key or name case-insensitively and separates scanned from scoped", func(t *testing.T) {
		for _, project := range []string{"eng", "ENGINEERING", "Engineering"} {
			out, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"project":"`+project+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, "issues scanned: 5") || !strings.Contains(out, "scoped issues: 4") || !strings.Contains(out, "matched: 4") {
				t.Fatalf("project %q counts:\n%s", project, out)
			}
			if strings.Contains(out, "ENG-2:") {
				t.Fatalf("project %q included OPS issue:\n%s", project, out)
			}
		}
		out, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"project":"operations"}`))
		if err != nil || !strings.Contains(out, "scoped issues: 1") || !strings.Contains(out, "ENG-2:") {
			t.Fatalf("project name match: %v\n%s", err, out)
		}
	})

	t.Run("priority exact case-insensitive", func(t *testing.T) {
		out, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"priority":"high"}`))
		if err != nil || !strings.Contains(out, "scoped issues: 4") || strings.Contains(out, "ENG-2:") {
			t.Fatalf("priority high: %v\n%s", err, out)
		}
		out, err = a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"priority":"LOW"}`))
		if err != nil || !strings.Contains(out, "scoped issues: 1") || !strings.Contains(out, "ENG-2:") {
			t.Fatalf("priority LOW: %v\n%s", err, out)
		}
		out, err = a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"priority":"hig"}`))
		if err != nil || !strings.Contains(out, "scoped issues: 0") {
			t.Fatalf("priority partial must not match: %v\n%s", err, out)
		}
	})

	t.Run("query covers all fields and ignores invisible characters", func(t *testing.T) {
		cases := map[string]string{
			`{"query":"eng-1"}`:      "ENG-1:",
			`{"query":"alpha"}`:      "ENG-1:",
			`{"query":"operations"}`: "ENG-2:",
			`{"query":"ops"}`:        "ENG-2:",
			`{"query":"done"}`:       "ENG-2:",
			`{"query":"low"}`:        "ENG-2:",
			`{"query":"bug"}`:        "ENG-2:",
			`{"query":"task"}`:       "ENG-1:",
			`{"query":"gamma bug"}`:  "ENG-3:",
		}
		for raw, wantKey := range cases {
			out, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(raw))
			if err != nil {
				t.Fatalf("%s: %v", raw, err)
			}
			if !strings.Contains(out, wantKey) {
				t.Fatalf("%s missing %s:\n%s", raw, wantKey, out)
			}
		}
		// Invisible characters in the query itself are ignored.
		out, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"query":"gam\u200bma bug"}`))
		if err != nil || !strings.Contains(out, "ENG-3:") || !strings.Contains(out, "matched: 1") {
			t.Fatalf("invisible query: %v\n%s", err, out)
		}
	})

	t.Run("recent and stale boundaries use injected UTC clock", func(t *testing.T) {
		out, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"filter":"recent","days":7}`))
		if err != nil || !strings.Contains(out, "matched: 3") {
			t.Fatalf("recent 7: %v\n%s", err, out)
		}
		// ENG-5 is 2026-12-28T05:00:00.000-0700 = 2026-12-28T12:00:00Z, newer than
		// ENG-1 at 10:00Z; ENG-3 is exactly 7 days old and still recent.
		i5, i1, i3 := strings.Index(out, "- ENG-5:"), strings.Index(out, "- ENG-1:"), strings.Index(out, "- ENG-3:")
		if !(i5 >= 0 && i5 < i1 && i1 < i3) {
			t.Fatalf("recent order wrong: %d %d %d\n%s", i5, i1, i3, out)
		}
		if strings.Contains(out, "ENG-2:") || strings.Contains(out, "ENG-4:") {
			t.Fatalf("recent included stale or unparseable issue:\n%s", out)
		}
		out, err = a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"filter":"stale","days":7}`))
		if err != nil || !strings.Contains(out, "matched: 1") || !strings.Contains(out, "ENG-2:") {
			t.Fatalf("stale 7: %v\n%s", err, out)
		}
		if strings.Contains(out, "ENG-3:") {
			t.Fatalf("exact 7-day boundary counted stale:\n%s", out)
		}
		out, err = a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"filter":"stale","days":6}`))
		if err != nil || !strings.Contains(out, "matched: 2") || !strings.Contains(out, "ENG-3:") {
			t.Fatalf("stale 6: %v\n%s", err, out)
		}
	})

	t.Run("all sorts updated desc then key asc with unparseable last", func(t *testing.T) {
		out, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		order := []string{"- ENG-5:", "- ENG-1:", "- ENG-3:", "- ENG-2:", "- ENG-4:"}
		last := -1
		for _, key := range order {
			idx := strings.Index(out, key)
			if idx <= last {
				t.Fatalf("sort order broken at %s:\n%s", key, out)
			}
			last = idx
		}
		if !strings.Contains(out, "filter: all") || !strings.Contains(out, "days: 7") {
			t.Fatalf("header defaults missing:\n%s", out)
		}
	})

	t.Run("clock injection flips recent and stale", func(t *testing.T) {
		later := f.app(now.AddDate(0, 0, 10))
		out, err := later.callTool(t.Context(), "jira_focus", json.RawMessage(`{"filter":"recent","days":7}`))
		if err != nil || !strings.Contains(out, "matched: 0") {
			t.Fatalf("clock did not advance: %v\n%s", err, out)
		}
		out, err = later.callTool(t.Context(), "jira_focus", json.RawMessage(`{"filter":"stale","days":7}`))
		if err != nil || !strings.Contains(out, "matched: 4") {
			t.Fatalf("stale after clock advance: %v\n%s", err, out)
		}
	})
}

func TestFocusToolOutputCapAndLimitNotices(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	small := make([]map[string]any, 0, 3)
	for i := 1; i <= 3; i++ {
		small = append(small, focusIssueJSON(fmt.Sprintf("ENG-%d", i), fmt.Sprint(i), fmt.Sprintf("Issue %d", i), "ENG", "Engineering", "High", "To Do", "Task", "2026-12-28T10:00:00Z"))
	}
	f := newFocusFake(t, map[string]string{"": focusPageJSON(small, "", true)})
	out, err := f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{"limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 3 | showing: 1") || !strings.Contains(out, "Showing first 1 of 3 matched issues; raise limit to see more.") {
		t.Fatalf("limit 1 notice:\n%s", out)
	}
	if strings.Contains(out, "ENG-2:") || strings.Contains(out, "ENG-3:") {
		t.Fatalf("limit 1 listed too many:\n%s", out)
	}

	// limit == 50 suggests narrowing filters instead of raising limit.
	many := make([]map[string]any, 0, 51)
	for i := 1; i <= 51; i++ {
		many = append(many, focusIssueJSON(fmt.Sprintf("ENG-%02d", i), fmt.Sprint(i), fmt.Sprintf("Issue %d", i), "ENG", "Engineering", "High", "To Do", "Task", "2026-12-28T10:00:00Z"))
	}
	f = newFocusFake(t, map[string]string{"": focusPageJSON(many, "", true)})
	out, err = f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing first 50 of 51 matched issues; narrow project, priority, query, filter or days to see more.") {
		t.Fatalf("limit 50 notice:\n%s", out)
	}
	if strings.Contains(out, "raise limit") {
		t.Fatalf("limit 50 suggested raising limit:\n%s", out)
	}
	if strings.Contains(out, "ENG-51:") {
		t.Fatalf("limit 50 listed issue 51:\n%s", out)
	}

	// Byte budget cap with multibyte fields.
	big := make([]map[string]any, 0, 50)
	for i := 1; i <= 50; i++ {
		issue := focusIssueJSON(fmt.Sprintf("ENG-%d", i), fmt.Sprint(i), strings.Repeat("字", 500), "ENG", strings.Repeat("项", 200), strings.Repeat("高", 100), strings.Repeat("态", 100), strings.Repeat("类", 100), "2026-12-28T10:00:00Z")
		issue["fields"].(map[string]any)["assignee"] = map[string]any{"accountId": "u", "displayName": strings.Repeat("人", 200)}
		big = append(big, issue)
	}
	f = newFocusFake(t, map[string]string{"": focusPageJSON(big, "", true)})
	out, err = f.app(now).callTool(t.Context(), "jira_focus", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "(output cap reached)") {
		t.Fatalf("expected output cap notice:\n%s", out[:min(len(out), 400)])
	}
	emitted := strings.Count(out, "\n- ENG-")
	if emitted == 0 || emitted >= 50 {
		t.Fatalf("emitted %d blocks, want partial", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("matched: 50 | showing: %d\n", emitted)) {
		t.Fatalf("header showing does not match emitted %d:\n%s", emitted, out[:min(len(out), 300)])
	}
	if utf8Len := len([]rune(out)); utf8Len > maxFocusOutputRunes || len(out) > maxFocusOutputBytes {
		t.Fatalf("output bounds exceeded: runes=%d bytes=%d", utf8Len, len(out))
	}
	if !strings.Contains(out, fmt.Sprintf("Showing first %d of 50 matched issues; (output cap reached).", emitted)) {
		t.Fatalf("cap notice count wrong:\n%s", out[len(out)-200:])
	}
}

func TestFocusToolTimeZoneDeterminism(t *testing.T) {
	// The same instant written with different offsets parses to the same UTC
	// time and produces identical filtering and ordering regardless of the
	// process time zone.
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	forms := []string{
		"2026-12-28T10:00:00Z",
		"2026-12-28T12:00:00.000+0200",
		"2026-12-28T03:00:00.000-0700",
		"2026-12-28T19:00:00.000+0900",
	}
	for _, form := range forms {
		parsed, ok := parseJiraUpdated(form)
		if !ok || !parsed.Equal(time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)) || parsed.Location() != time.UTC {
			t.Fatalf("parseJiraUpdated(%q) = %v ok=%v, want 2026-12-28T10:00:00Z", form, parsed, ok)
		}
	}
	issues := make([]map[string]any, 0, len(forms))
	for i, form := range forms {
		issues = append(issues, focusIssueJSON(fmt.Sprintf("ENG-%d", i+1), fmt.Sprint(i+1), "Same instant", "ENG", "Engineering", "High", "To Do", "Task", form))
	}
	page := focusPageJSON(issues, "", true)
	f := newFocusFake(t, map[string]string{"": page})
	a := f.app(now)
	out, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"filter":"recent","days":7}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 4") || !strings.Contains(out, "showing: 4") {
		t.Fatalf("offset forms not treated as one UTC instant:\n%s", out)
	}
	// Same instant ties break by key ascending.
	last := -1
	for i := 1; i <= 4; i++ {
		idx := strings.Index(out, fmt.Sprintf("- ENG-%d:", i))
		if idx <= last {
			t.Fatalf("tie order not by key:\n%s", out)
		}
		last = idx
	}
	stale, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"filter":"stale","days":7}`))
	if err != nil || !strings.Contains(stale, "matched: 0") {
		t.Fatalf("same instant counted stale: %v\n%s", err, stale)
	}
}

func TestFocusToolConcurrentAndConnector(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	page := focusPageJSON([]map[string]any{
		focusIssueJSON("ENG-1", "1", "One", "ENG", "Engineering", "High", "To Do", "Task", "2026-12-28T10:00:00Z"),
	}, "", true)
	f := newFocusFake(t, map[string]string{"": page})
	a := f.app(now)
	want, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"query":"one"}`))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := a.callTool(t.Context(), "jira_focus", json.RawMessage(`{"query":"one"}`))
			if err != nil || got != want {
				t.Errorf("concurrent jira_focus mismatch: %v %q", err, got)
			}
		}()
	}
	wg.Wait()
	raw, err := a.connector(t.Context(), "tools.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := raw.(map[string]any)
	tools, _ := list["tools"].([]tool)
	found := false
	for _, tool := range tools {
		if tool.Name == "jira_focus" {
			found = true
		}
	}
	if !found {
		t.Fatalf("tools.list missing jira_focus: %+v", tools)
	}
	result, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"name":"jira_focus","args":{"query":"one"}}`))
	if err != nil {
		t.Fatal(err)
	}
	text, _ := result.(map[string]any)["text"].(string)
	if text != want {
		t.Fatalf("connector tools.call text mismatch: %q", text)
	}
	var _ = wire.Component{}
}
