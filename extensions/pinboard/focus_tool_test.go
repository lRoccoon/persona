package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

type focusFake struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []string
	pages    map[string]bookmarkList
	fail     bool
}

func newFocusFake(t *testing.T, pages map[string]bookmarkList) *focusFake {
	t.Helper()
	f := &focusFake{pages: pages}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("auth_token") != testToken || r.URL.Query().Get("format") != "json" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/posts/all" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.RequestURI())
		fail := f.fail
		items := f.pages[r.URL.Query().Get("start")]
		if items == nil {
			items = bookmarkList{}
		}
		f.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(items)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *focusFake) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func (f *focusFake) requested() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func focusBookmarks(prefix string, n int) bookmarkList {
	out := make(bookmarkList, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, bookmark{
			Href:        fmt.Sprintf("https://articles.example.com/%s-%d", prefix, i),
			Description: fmt.Sprintf("%s bookmark %d", prefix, i),
			Extended:    fmt.Sprintf("note %s %d", prefix, i),
			Tags:        "reading later",
			Time:        "2026-11-10T10:00:00Z",
			Shared:      "no",
			ToRead:      "yes",
		})
	}
	return out
}

func TestFocusToolSchemaAndValidationBeforeConfig(t *testing.T) {
	var focus *tool
	for i := range readTools {
		if readTools[i].Name == "pinboard_focus" {
			focus = &readTools[i]
		}
	}
	if focus == nil {
		t.Fatal("pinboard_focus missing from readTools")
	}
	if focus.InputSchema["additionalProperties"] != false {
		t.Fatalf("additionalProperties = %v, want false", focus.InputSchema["additionalProperties"])
	}
	props, _ := focus.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"filter", "tags", "query", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("schema missing property %q", key)
		}
	}
	if strings.Contains(focus.Description, "confirm_always") || strings.Contains(focus.Description, "approval prompt") {
		t.Fatalf("pinboard_focus description suggests a write: %s", focus.Description)
	}

	unconfigured := newApp()
	bad := []struct {
		name string
		raw  string
	}{
		{"unknown key", `{"unknown":1}`},
		{"duplicate key", `{"filter":"all","filter":"unread"}`},
		{"case folded key", `{"PAGES":1}`},
		{"unicode fold key", `{"pages":1,"pageſ":2}`},
		{"explicit null string", `{"filter":null}`},
		{"explicit null tags", `{"tags":null}`},
		{"explicit null int", `{"pages":null}`},
		{"explicit empty filter", `{"filter":""}`},
		{"explicit empty tags", `{"tags":""}`},
		{"explicit empty query", `{"query":""}`},
		{"whitespace tags", `{"tags":"   "}`},
		{"invisible tags", `{"tags":"\u200b"}`},
		{"invisible tags with spaces", `{"tags":"\u200b \u200d"}`},
		{"invisible query", `{"query":"\u200b"}`},
		{"invisible query with spaces", `{"query":"\u200b \u200d"}`},
		{"bidi tags", `{"tags":"reading\u202elater"}`},
		{"control tags", `{"tags":"reading\u0007"}`},
		{"line separator tags", `{"tags":"reading\u2028later"}`},
		{"control query", `{"query":"a\u0007b"}`},
		{"line separator query", `{"query":"a\u2028b"}`},
		{"float pages", `{"pages":1.0}`},
		{"scientific pages", `{"pages":1e2}`},
		{"float limit", `{"limit":2.5}`},
		{"pages zero", `{"pages":0}`},
		{"pages high", `{"pages":6}`},
		{"pages negative", `{"pages":-1}`},
		{"pages overflow", `{"pages":99999999999999999999}`},
		{"limit zero", `{"limit":0}`},
		{"limit high", `{"limit":51}`},
		{"bad filter", `{"filter":"today"}`},
		{"top-level null", `null`},
		{"array", `[]`},
		{"trailing object", `{} {}`},
		{"lone high surrogate", `{"query":"\ud800"}`},
		{"lone low surrogate", `{"tags":"\udc00"}`},
		{"query too long", `{"query":"` + strings.Repeat("q", 201) + `"}`},
		{"too many tags", `{"tags":"one two three four"}`},
		{"comma tag", `{"tags":"a,b"}`},
		{"oversized payload", `{"query":"` + strings.Repeat("q", 20000) + `"}`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, err := unconfigured.callTool(t.Context(), "pinboard_focus", json.RawMessage(tc.raw))
			if err == nil || !strings.Contains(err.Error(), "invalid arguments") {
				t.Fatalf("callTool accepted %s: %v", tc.name, err)
			}
		})
	}
	if _, err := unconfigured.callTool(t.Context(), "pinboard_focus", json.RawMessage("{\"query\":\"\xff\"}")); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("invalid UTF-8 accepted: %v", err)
	}
	valid := []string{
		`{}`,
		`{"filter":"all","tags":"reading later","query":"bug","pages":2,"limit":20}`,
		`{"filter":"unread","pages":1,"limit":1}`,
		`{"filter":"private","pages":5,"limit":50}`,
		`{"filter":"annotated"}`,
		`{"query":"` + strings.Repeat("q", 200) + `"}`,
		`{"query":"` + strings.Repeat("字", 200) + `"}`,
		`{"query":"\ud83d\ude00"}`,
		`{"query":"gam\u200bma"}`,
		`{"query":"a\u202eb"}`,
	}
	for _, raw := range valid {
		_, err := unconfigured.callTool(t.Context(), "pinboard_focus", json.RawMessage(raw))
		if err == nil || strings.Contains(err.Error(), "invalid arguments") || !strings.Contains(err.Error(), "not configured") {
			t.Fatalf("valid args %q did not reach config check: %v", raw, err)
		}
	}
	if _, err := unconfigured.callTool(t.Context(), "pinboard_missing", nil); err == nil || !strings.Contains(err.Error(), "no tool") {
		t.Fatalf("unknown tool error = %v", err)
	}
}

func TestFocusToolPaginationProbeAndDedupe(t *testing.T) {
	t.Run("full final page with empty probe has no more", func(t *testing.T) {
		f := newFocusFake(t, map[string]bookmarkList{"0": focusBookmarks("a", 50)})
		out, err := f.app().callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"pages":1,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"bookmarks scanned: 50", "pages scanned: 1", "has more pages: no", "matched: 50", "showing: 50"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in:\n%s", want, out)
			}
		}
		reqs := f.requested()
		if len(reqs) != 2 || !strings.Contains(reqs[0], "start=0") || !strings.Contains(reqs[1], "start=50") {
			t.Fatalf("probe requests = %v", reqs)
		}
	})
	t.Run("probe sees unseen href", func(t *testing.T) {
		f := newFocusFake(t, map[string]bookmarkList{"0": focusBookmarks("a", 50), "50": focusBookmarks("b", 1)})
		out, err := f.app().callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"pages":1,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "bookmarks scanned: 50") || !strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "has more pages: yes") {
			t.Fatalf("probe report:\n%s", out)
		}
		if strings.Contains(out, "b bookmark") {
			t.Fatalf("probe items leaked into report:\n%s", out)
		}
	})
	t.Run("probe duplicate or empty href is not more", func(t *testing.T) {
		page0 := focusBookmarks("a", 50)
		dup := bookmarkList{page0[0], {Href: ""}}
		f := newFocusFake(t, map[string]bookmarkList{"0": page0, "50": dup})
		out, err := f.app().callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"pages":1,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "has more pages: no") {
			t.Fatalf("duplicate probe reported more:\n%s", out)
		}
	})
	t.Run("short page stops without probe", func(t *testing.T) {
		f := newFocusFake(t, map[string]bookmarkList{"0": focusBookmarks("a", 49)})
		out, err := f.app().callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(f.requested()) != 1 || !strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "has more pages: no") {
			t.Fatalf("short page requests=%v\n%s", f.requested(), out)
		}
	})
	t.Run("empty second page stops and is counted", func(t *testing.T) {
		f := newFocusFake(t, map[string]bookmarkList{"0": focusBookmarks("a", 50)})
		out, err := f.app().callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"pages":5,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(f.requested()) != 2 || !strings.Contains(out, "pages scanned: 2") || !strings.Contains(out, "bookmarks scanned: 50") || !strings.Contains(out, "has more pages: no") {
			t.Fatalf("empty page requests=%v\n%s", f.requested(), out)
		}
	})
	t.Run("dedupe by href across pages", func(t *testing.T) {
		page0 := focusBookmarks("a", 50)
		page1 := append(bookmarkList{}, page0[:10]...)
		page1 = append(page1, focusBookmarks("b", 40)...)
		f := newFocusFake(t, map[string]bookmarkList{"0": page0, "50": page1})
		out, err := f.app().callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"pages":2,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "bookmarks scanned: 90") || !strings.Contains(out, "pages scanned: 2") || !strings.Contains(out, "matched: 90") || !strings.Contains(out, "showing: 50") {
			t.Fatalf("dedupe report:\n%s", out[:min(len(out), 500)])
		}
		if strings.Count(out, "- a bookmark 0\n") != 1 {
			t.Fatalf("duplicate block emitted:\n%s", out[:min(len(out), 1000)])
		}
	})
	t.Run("search error propagates", func(t *testing.T) {
		f := newFocusFake(t, map[string]bookmarkList{"0": focusBookmarks("a", 1)})
		f.fail = true
		if _, err := f.app().callTool(t.Context(), "pinboard_focus", json.RawMessage(`{}`)); err == nil {
			t.Fatal("500 did not fail pinboard_focus")
		}
	})
}

func TestFocusToolFiltersQueryTagsAndCounts(t *testing.T) {
	items := bookmarkList{
		{Href: "https://articles.example.com/unread", Description: "Alpha unread", Extended: "Keep source context", Tags: "reading later", Time: "2026-11-10T10:00:00Z", Shared: "no", ToRead: "yes"},
		{Href: "https://articles.example.com/public", Description: "Beta public", Extended: "", Tags: "news", Time: "2026-11-09T10:00:00Z", Shared: "yes", ToRead: "no"},
		{Href: "https://articles.example.com/annotated", Description: "Gamma \u200b notes", Extended: "Long note", Tags: "reading", Time: "2026-11-08T10:00:00Z", Shared: "no", ToRead: "no"},
	}
	f := newFocusFake(t, map[string]bookmarkList{"0": items})
	a := f.app()

	cases := []struct {
		args string
		want []string
		bad  []string
	}{
		{`{"filter":"all"}`, []string{"Alpha unread", "Beta public", "Gamma"}, nil},
		{`{"filter":"unread"}`, []string{"Alpha unread"}, []string{"Beta public", "Gamma"}},
		{`{"filter":"private"}`, []string{"Alpha unread", "Gamma"}, []string{"Beta public"}},
		{`{"filter":"annotated"}`, []string{"Alpha unread", "Gamma"}, []string{"Beta public"}},
		{`{"query":"ALPHA"}`, []string{"Alpha unread"}, []string{"Beta public", "Gamma"}},
		{`{"query":"source context"}`, []string{"Alpha unread"}, nil},
		{`{"query":"news"}`, []string{"Beta public"}, nil},
		{`{"query":"annotated"}`, []string{"Gamma"}, nil},
		{`{"query":"gamma notes"}`, []string{"Gamma"}, nil},
		{`{"query":"gam\u200bma"}`, []string{"Gamma"}, nil},
		{`{"query":"missing"}`, nil, []string{"Alpha", "Beta", "Gamma"}},
	}
	for _, tc := range cases {
		out, err := a.callTool(t.Context(), "pinboard_focus", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Fatalf("%s missing %q:\n%s", tc.args, want, out)
			}
		}
		for _, bad := range tc.bad {
			if strings.Contains(out, bad) {
				t.Fatalf("%s unexpectedly listed %q:\n%s", tc.args, bad, out)
			}
		}
	}

	// Tags are passed to the existing posts/all endpoint and max three enforced.
	_, err := a.callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"tags":"reading later"}`))
	if err != nil {
		t.Fatal(err)
	}
	foundTag := false
	for _, req := range f.requested() {
		if strings.Contains(req, "tag=reading+later") && strings.Contains(req, "results=50") && strings.Contains(req, "start=0") {
			foundTag = true
		}
	}
	if !foundTag {
		t.Fatalf("tag filter not sent: %v", f.requested())
	}
	if _, err := a.callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"tags":"one two three four"}`)); err == nil {
		t.Fatal("accepted more than three tags")
	}
}

func TestFocusToolLimitAndOutputCap(t *testing.T) {
	f := newFocusFake(t, map[string]bookmarkList{"0": focusBookmarks("a", 3)})
	out, err := f.app().callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 3 | showing: 1") || !strings.Contains(out, "Showing first 1 of 3 matched bookmarks; raise limit to see more.") {
		t.Fatalf("limit 1 notice:\n%s", out)
	}
	if strings.Contains(out, "a bookmark 1") || strings.Contains(out, "a bookmark 2") {
		t.Fatalf("limit 1 listed too many:\n%s", out)
	}

	many := focusBookmarks("m", 51)
	f = newFocusFake(t, map[string]bookmarkList{"0": many})
	out, err = f.app().callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing first 50 of 51 matched bookmarks; narrow tags, query or filter to see more.") || strings.Contains(out, "raise limit") {
		t.Fatalf("limit 50 notice:\n%s", out[:min(len(out), 500)])
	}

	big := make(bookmarkList, 50)
	for i := range big {
		big[i] = bookmark{
			Href:        fmt.Sprintf("https://articles.example.com/big-%d", i),
			Description: strings.Repeat("字", 500),
			Extended:    strings.Repeat("注", 500),
			Tags:        strings.Repeat("签", 200),
			Time:        "2026-11-10T10:00:00Z",
			Shared:      "no",
			ToRead:      "yes",
		}
	}
	f = newFocusFake(t, map[string]bookmarkList{"0": big})
	out, err = f.app().callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "(output cap reached)") {
		t.Fatalf("expected output cap notice:\n%s", out[:min(len(out), 400)])
	}
	emitted := strings.Count(out, "\n- ")
	if emitted == 0 || emitted >= 50 {
		t.Fatalf("emitted %d blocks, want partial", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("matched: 50 | showing: %d\n", emitted)) {
		t.Fatalf("header showing does not match emitted %d:\n%s", emitted, out[:min(len(out), 300)])
	}
	if utf8.RuneCountInString(out) > maxFocusOutputRunes || len(out) > maxFocusOutputBytes {
		t.Fatalf("output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(out), len(out))
	}
	if !strings.Contains(out, fmt.Sprintf("Showing first %d of 50 matched bookmarks; (output cap reached).", emitted)) {
		t.Fatalf("cap notice count wrong:\n%s", out[len(out)-200:])
	}
}

func TestFocusToolRedactsAndReadToolsKeepNewlines(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")
	token := testToken
	split := token[:5] + "\u200b" + token[5:]
	items := bookmarkList{
		{Href: "https://articles.example.com/one?auth_token=" + token, Description: "Title " + split, Extended: "Note https://user:secretpass@example.com/x\nsecond line", Tags: "reading " + split, Time: "2026-11-10T10:00:00Z", Shared: "no", ToRead: "yes"},
		{Href: "https://articles.example.com/two", Description: "Second", Extended: "Second note", Tags: "reading", Time: "2026-11-09T10:00:00Z", Shared: "no", ToRead: "no"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("auth_token") != token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/posts/recent", "/posts/all":
			_ = json.NewEncoder(w).Encode(items)
		case "/tags/get":
			_ = json.NewEncoder(w).Encode(map[string]int{"reading": 2})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, token), receipts: newWriteStore("")}

	for _, tc := range []struct{ name, args string }{
		{"pinboard_recent", `{}`},
		{"pinboard_all", `{}`},
		{"pinboard_focus", `{}`},
	} {
		out, err := a.callTool(t.Context(), tc.name, json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for _, leak := range []string{token, split, "secretpass", "user:secretpass", "\u200b"} {
			if strings.Contains(out, leak) {
				t.Fatalf("%s leaked %q:\n%s", tc.name, leak, out)
			}
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("%s missing redaction marker:\n%s", tc.name, out)
		}
		if !strings.Contains(out, "\n") || strings.Count(out, "\n") < 2 {
			t.Fatalf("%s lost multiline output:\n%s", tc.name, out)
		}
	}
	tags, err := a.callTool(t.Context(), "pinboard_tags", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(tags, "reading: 2") || !strings.HasSuffix(tags, "\n") {
		t.Fatalf("tags output: %v %q", err, tags)
	}
}

func TestFocusToolConcurrentAndConnector(t *testing.T) {
	f := newFocusFake(t, map[string]bookmarkList{"0": focusBookmarks("c", 3)})
	a := f.app()
	want, err := a.callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"query":"bookmark"}`))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := a.callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"query":"bookmark"}`))
			if err != nil || got != want {
				t.Errorf("concurrent pinboard_focus mismatch: %v %q", err, got)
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
		if tool.Name == "pinboard_focus" {
			found = true
		}
	}
	if !found {
		t.Fatalf("tools.list missing pinboard_focus: %+v", tools)
	}
	result, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"name":"pinboard_focus","args":{"query":"bookmark"}}`))
	if err != nil {
		t.Fatal(err)
	}
	text, _ := result.(map[string]any)["text"].(string)
	if text != want {
		t.Fatalf("connector tools.call text mismatch: %q", text)
	}
	var _ = wire.Component{}
}
