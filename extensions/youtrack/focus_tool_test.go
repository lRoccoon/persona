package main

import (
	"encoding/json"
	"errors"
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

type focusYouTrack struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	pages map[int][]issue
}

func newFocusYouTrack(t *testing.T, pages map[int][]issue) *focusYouTrack {
	t.Helper()
	f := &focusYouTrack{pages: pages}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/issues" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		if q.Get("query") != "for: me #Unresolved" || q.Get("$top") != "50" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		skip, _ := strconv.Atoi(q.Get("$skip"))
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		batch := f.pages[skip]
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if batch == nil {
			batch = []issue{}
		}
		_ = json.NewEncoder(w).Encode(batch)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *focusYouTrack) app(now time.Time) *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return now }}
}

func (f *focusYouTrack) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func focusIssue(id, readable, summary, projectID, projectName, shortName string, updated int64, comments int) issue {
	return issue{
		ID: id, IDReadable: readable, Summary: summary, Updated: updated, CommentsCount: comments,
		Project: project{ID: projectID, Name: projectName, ShortName: shortName},
	}
}

func focusBatch(start int, n int, updated int64) []issue {
	out := make([]issue, 0, n)
	for i := 0; i < n; i++ {
		idx := start + i
		out = append(out, focusIssue(fmt.Sprintf("2-%d", idx), fmt.Sprintf("READ-%d", idx), fmt.Sprintf("Issue %d", idx), "0-7", "Reading", "READ", updated-int64(idx), 0))
	}
	return out
}

func TestFocusToolSchemaAndRegistration(t *testing.T) {
	found := false
	for _, item := range readTools {
		if item.Name != "youtrack_focus" {
			continue
		}
		found = true
		if got, ok := item.InputSchema["additionalProperties"].(bool); !ok || got {
			t.Fatalf("youtrack_focus additionalProperties = %v, want false", item.InputSchema["additionalProperties"])
		}
		if item.InputSchema["type"] != "object" {
			t.Fatalf("youtrack_focus type = %v", item.InputSchema["type"])
		}
		props, _ := item.InputSchema["properties"].(map[string]any)
		for _, key := range []string{"project", "query", "filter", "days", "pages", "limit"} {
			if _, ok := props[key]; !ok {
				t.Fatalf("youtrack_focus schema missing %s", key)
			}
		}
		if len(props) != 6 {
			t.Fatalf("youtrack_focus schema properties = %v", props)
		}
		filterSchema, _ := props["filter"].(map[string]any)
		enum, _ := filterSchema["enum"].([]string)
		if strings.Join(enum, ",") != "all,recent,discussed" {
			t.Fatalf("youtrack_focus filter enum = %v", filterSchema["enum"])
		}
		if item.Description == "" || strings.Contains(strings.ToLower(item.Description), "phone") {
			t.Fatalf("youtrack_focus description = %q", item.Description)
		}
	}
	if !found {
		t.Fatal("youtrack_focus not registered in readTools")
	}
}

func TestFocusStrictArgumentValidationBeforeConfig(t *testing.T) {
	f := newFocusYouTrack(t, map[int][]issue{})
	a := f.app(time.Now())
	bad := []string{
		`{"bogus":1}`,
		`{"Filter":"all"}`,
		`{"PROJECT":"0-7"}`,
		`{"filter":"all","filter":"recent"}`,
		`{"filter":"all","Filter":"recent"}`,
		`{"pages":1,"page\u017f":2}`,
		`{"project":null}`,
		`{"query":null}`,
		`{"filter":null}`,
		`{"days":null}`,
		`{"pages":null}`,
		`{"limit":null}`,
		`{"project":""}`,
		`{"query":""}`,
		`{"filter":""}`,
		`{"days":1.0}`,
		`{"days":1e1}`,
		`{"pages":2.5}`,
		`{"limit":1E1}`,
		`{"days":0}`,
		`{"days":91}`,
		`{"days":-1}`,
		`{"pages":0}`,
		`{"pages":6}`,
		`{"limit":0}`,
		`{"limit":51}`,
		`{"limit":999999999999999999999999}`,
		`{"query":"a` + "\xff" + `b"}`,
		`{"query":"\ud800"}`,
		`{"project":"\udc00"}`,
		`{"query":"\ud800\ud800"}`,
		`[]`,
		`"object"`,
		`null`,
		`{"filter":"all"} {}`,
		`{"query":"   "}`,
		`{"query":"\u200b"}`,
		`{"project":"   "}`,
		`{"project":"\u200b"}`,
		`{"project":"\u200b\u034f\ufeff\u00ad"}`,
		`{"project":" \u200b "}`,
		`{"project":"a\u0000b"}`,
	}
	for _, raw := range bad {
		if _, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(raw)); err == nil {
			t.Fatalf("youtrack_focus accepted invalid arguments %q", raw)
		}
	}
	if got := f.requests(); len(got) != 0 {
		t.Fatalf("invalid arguments reached the network: %v", got)
	}
	// Validation runs before the configuration check.
	unconfigured := newApp()
	if _, err := unconfigured.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"bogus":1}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("invalid args on unconfigured app err = %v", err)
	}
	if _, err := unconfigured.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{}`)); !errors.Is(err, errNotConfigured) {
		t.Fatalf("valid args on unconfigured app err = %v, want errNotConfigured", err)
	}
	// Valid boundary arguments pass.
	for _, raw := range []string{`{}`, `{"project":"READ","query":"Issue","filter":"all","days":1,"pages":1,"limit":1}`, `{"days":90,"pages":5,"limit":50}`} {
		if _, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(raw)); err != nil {
			t.Fatalf("valid args %s rejected: %v", raw, err)
		}
	}
}

func TestFocusScanPaginationDedupAndHasMore(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	t.Run("short page stops early", func(t *testing.T) {
		page0 := focusBatch(1, 50, now.UnixMilli())
		page1 := focusBatch(51, 3, now.UnixMilli())
		f := newFocusYouTrack(t, map[int][]issue{0: page0, 50: page1, 100: focusBatch(101, 1, now.UnixMilli())})
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "issues scanned: 53") || !strings.Contains(text, "pages scanned: 2") || !strings.Contains(text, "has more pages: no") {
			t.Fatalf("header:\n%s", text)
		}
		for _, path := range f.requests() {
			if strings.Contains(path, "%24skip=100") {
				t.Fatalf("scanned past short page: %v", f.requests())
			}
		}
	})
	t.Run("full pages leave has more pages true", func(t *testing.T) {
		page0 := focusBatch(1, 50, now.UnixMilli())
		page1 := focusBatch(51, 50, now.UnixMilli())
		f := newFocusYouTrack(t, map[int][]issue{0: page0, 50: page1, 100: focusBatch(101, 1, now.UnixMilli())})
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"pages":2,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "issues scanned: 100") || !strings.Contains(text, "pages scanned: 2") || !strings.Contains(text, "has more pages: yes") {
			t.Fatalf("header:\n%s", text)
		}
		if !strings.Contains(text, "More pages remain unscanned; increase pages (up to 5)") {
			t.Fatalf("missing more footer:\n%s", text)
		}
	})
	t.Run("exactly pages times 50 has no more pages", func(t *testing.T) {
		page0 := focusBatch(1, 50, now.UnixMilli())
		page1 := focusBatch(51, 50, now.UnixMilli())
		f := newFocusYouTrack(t, map[int][]issue{0: page0, 50: page1})
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"pages":2,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "issues scanned: 100") || !strings.Contains(text, "pages scanned: 2") || !strings.Contains(text, "has more pages: no") {
			t.Fatalf("header:\n%s", text)
		}
		if strings.Contains(text, "More pages remain") {
			t.Fatalf("exact pages*50 reported more pages:\n%s", text)
		}
		paths := strings.Join(f.requests(), "\n")
		if strings.Count(paths, "%24skip=100") != 1 || strings.Contains(paths, "%24skip=150") {
			t.Fatalf("probe requests = %v", f.requests())
		}
	})
	t.Run("probe with only seen IDs has no more pages", func(t *testing.T) {
		page0 := focusBatch(1, 50, now.UnixMilli())
		page1 := focusBatch(51, 50, now.UnixMilli())
		f := newFocusYouTrack(t, map[int][]issue{0: page0, 50: page1, 100: []issue{page0[0], page0[1]}})
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"pages":2,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "issues scanned: 100") || !strings.Contains(text, "pages scanned: 2") || !strings.Contains(text, "has more pages: no") {
			t.Fatalf("header:\n%s", text)
		}
	})
	t.Run("probe with unseen issue sets has more pages without counting probe", func(t *testing.T) {
		page0 := focusBatch(1, 50, now.UnixMilli())
		f := newFocusYouTrack(t, map[int][]issue{0: page0, 50: focusBatch(51, 1, now.UnixMilli())})
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"pages":1,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "issues scanned: 50") || !strings.Contains(text, "pages scanned: 1") || !strings.Contains(text, "has more pages: yes") {
			t.Fatalf("header:\n%s", text)
		}
		if !strings.Contains(text, "More pages remain unscanned; increase pages (up to 5)") {
			t.Fatalf("missing more footer:\n%s", text)
		}
		paths := strings.Join(f.requests(), "\n")
		if strings.Count(paths, "%24skip=50") != 1 || strings.Contains(paths, "%24skip=100") {
			t.Fatalf("probe requests = %v", f.requests())
		}
	})
	t.Run("duplicate IDs deduplicated across pages", func(t *testing.T) {
		page0 := focusBatch(1, 50, now.UnixMilli())
		page1 := append([]issue{page0[0], page0[1]}, focusBatch(51, 2, now.UnixMilli())...)
		f := newFocusYouTrack(t, map[int][]issue{0: page0, 50: page1})
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"pages":2}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "issues scanned: 52") || !strings.Contains(text, "pages scanned: 2") || !strings.Contains(text, "has more pages: no") {
			t.Fatalf("header:\n%s", text)
		}
	})
	t.Run("empty first page stops", func(t *testing.T) {
		f := newFocusYouTrack(t, map[int][]issue{})
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "issues scanned: 0") || !strings.Contains(text, "pages scanned: 1") || !strings.Contains(text, "has more pages: no") {
			t.Fatalf("header:\n%s", text)
		}
		if !strings.Contains(text, "No issues match filter") {
			t.Fatalf("empty output:\n%s", text)
		}
	})
}

func TestFocusSummarizeScopeQueryFiltersAndSort(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	day := int64(24 * time.Hour / time.Millisecond)
	issues := []issue{
		focusIssue("2-1", "READ-1", "Alpha context", "0-7", "Reading", "READ", nowMS-1000, 2),
		focusIssue("2-2", "READ-2", "Beta old", "0-7", "Reading", "READ", nowMS-10*day, 0),
		focusIssue("2-3", "READ-3", "Gamma edge", "0-7", "Reading", "READ", nowMS-7*day, 0),
		focusIssue("2-4", "READ-4", "Delta future", "0-7", "Reading", "READ", nowMS+1, 1),
		focusIssue("2-5", "READ-0", "Alpha same time", "0-7", "Reading", "READ", nowMS-1000, 0),
		focusIssue("2-6", "OPS-1", "Ops item", "0-8", "Operations", "OPS", nowMS-1000, 3),
		focusIssue("2-7", "READ-5", "Invisible \u200b split", "0-7", "Reading", "READ", nowMS-2*day, 0),
	}
	issues[0].Description = "alpha description"
	issues[6].Description = "has al\u200bpha inside"
	f := newFocusYouTrack(t, map[int][]issue{0: issues})
	a := f.app(now)

	text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"filter":"all"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "issues scanned: 7") || !strings.Contains(text, "scoped issues: 7") || !strings.Contains(text, "matched: 7") || !strings.Contains(text, "showing: 7") {
		t.Fatalf("header:\n%s", text)
	}
	// Sorted Updated descending, then IDReadable ascending: future first, then
	// now-1s (READ-0 before READ-1), then older.
	order := []string{"READ-4", "OPS-1", "READ-0", "READ-1", "READ-5", "READ-3", "READ-2"}
	pos := 0
	for _, want := range order {
		idx := strings.Index(text[pos:], "- Issue "+want+":")
		if idx < 0 {
			t.Fatalf("missing or out of order %s in:\n%s", want, text)
		}
		pos += idx
	}

	// Project scope by ShortName case-insensitively: all bucket counts and
	// output stay scoped while issues scanned reports the full deduped total.
	text, err = a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"project":"read","filter":"recent","days":7}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "issues scanned: 7") || !strings.Contains(text, "scoped issues: 6") {
		t.Fatalf("project scope header:\n%s", text)
	}
	if strings.Contains(text, "OPS-1") {
		t.Fatalf("out-of-project issue leaked:\n%s", text)
	}
	// recent includes now-7d boundary and now-1s, excludes now-10d and future.
	for _, want := range []string{"READ-0", "READ-1", "READ-5", "READ-3"} {
		if !strings.Contains(text, "- Issue "+want+":") {
			t.Fatalf("recent missing %s:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"READ-2", "READ-4", "OPS-1"} {
		if strings.Contains(text, "- Issue "+unwanted+":") {
			t.Fatalf("recent included %s:\n%s", unwanted, text)
		}
	}
	if !strings.Contains(text, "matched: 4") || !strings.Contains(text, "recent: 4") || !strings.Contains(text, "discussed: 2") {
		t.Fatalf("recent counts:\n%s", text)
	}

	// Project scope by ID and discussed filter.
	text, err = a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"project":"0-7","filter":"discussed"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "- Issue READ-1:") || strings.Contains(text, "- Issue READ-0:") || strings.Contains(text, "matched: 1") || !strings.Contains(text, "discussed: 2") {
		t.Fatalf("discussed filter:\n%s", text)
	}

	// Query matching is case-insensitive, covers the five fields, and ignores
	// invisible format characters in both query and searchable text.
	for _, tc := range []struct {
		args string
		want []string
		not  []string
	}{
		{`{"query":"ALPHA"}`, []string{"READ-1", "READ-0", "READ-5"}, []string{"READ-2", "OPS-1"}},
		{`{"query":"al\u200bpha"}`, []string{"READ-1", "READ-0", "READ-5"}, []string{"READ-2", "OPS-1"}},
		{`{"query":"operations"}`, []string{"OPS-1"}, []string{"READ-1"}},
		{`{"query":"ops"}`, []string{"OPS-1"}, []string{"READ-1"}},
		{`{"query":"read-2"}`, []string{"READ-2"}, []string{"READ-1"}},
		{`{"query":"2-1"}`, nil, []string{"READ-1", "OPS-1"}},
	} {
		out, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, "- Issue "+want+":") {
				t.Fatalf("%s missing %s:\n%s", tc.args, want, out)
			}
		}
		for _, not := range tc.not {
			if strings.Contains(out, "- Issue "+not+":") {
				t.Fatalf("%s included %s:\n%s", tc.args, not, out)
			}
		}
	}
}

func TestFocusReportBudgetFootersAndLimitWording(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()

	t.Run("default limit raises limit hint", func(t *testing.T) {
		issues := focusBatch(1, 25, nowMS)
		f := newFocusYouTrack(t, map[int][]issue{0: issues})
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "matched: 25") || !strings.Contains(text, "showing: 20") {
			t.Fatalf("header:\n%s", text)
		}
		if !strings.Contains(text, "raise limit (up to 50) or narrow project, query, or filter to see more") {
			t.Fatalf("missing raise limit footer:\n%s", text)
		}
	})
	t.Run("limit 50 narrows filters instead of raise limit", func(t *testing.T) {
		page0 := focusBatch(1, 50, nowMS)
		page1 := focusBatch(51, 15, nowMS)
		f := newFocusYouTrack(t, map[int][]issue{0: page0, 50: page1})
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"pages":2,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "matched: 65") || !strings.Contains(text, "showing: 50") {
			t.Fatalf("header:\n%s", text)
		}
		if strings.Contains(text, "raise limit") {
			t.Fatalf("limit 50 suggested raising limit:\n%s", text)
		}
		if !strings.Contains(text, "narrow project, query, or filter to see more") {
			t.Fatalf("missing narrow footer:\n%s", text)
		}
	})
	t.Run("output cap reached and dual budget", func(t *testing.T) {
		big := make([]issue, 0, 50)
		for i := 0; i < 50; i++ {
			item := focusIssue(fmt.Sprintf("2-%d", i+1), fmt.Sprintf("READ-%d", i+1), strings.Repeat("题", 500), "0-7", "Reading", "READ", nowMS-int64(i), 0)
			item.Description = strings.Repeat("详", 500)
			big = append(big, item)
		}
		f := newFocusYouTrack(t, map[int][]issue{0: big})
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if utf8.RuneCountInString(text) > maxFocusOutputRunes || len(text) > maxFocusOutputBytes {
			t.Fatalf("output exceeds dual budget: runes=%d bytes=%d", utf8.RuneCountInString(text), len(text))
		}
		if !strings.Contains(text, "(output cap reached)") {
			t.Fatalf("missing cap disclosure:\n%s", text[:min(len(text), 500)])
		}
		headerEnd := strings.IndexByte(text, '\n')
		header := text[:headerEnd]
		showing := 0
		if _, err := fmt.Sscanf(header[strings.Index(header, "showing: "):], "showing: %d", &showing); err != nil {
			t.Fatalf("parse showing: %v (%s)", err, header)
		}
		blocks := strings.Count(text, "\n- Issue ")
		if blocks != showing || showing <= 0 || showing >= 50 {
			t.Fatalf("showing=%d blocks=%d header=%s", showing, blocks, header)
		}
		if !strings.Contains(text, fmt.Sprintf("Showing first %d of 50 matched issues; (output cap reached).", showing)) {
			t.Fatalf("cap footer mismatch:\n%s", text[len(text)-200:])
		}
	})
	t.Run("worst tail reserves real limit footer plus more footer", func(t *testing.T) {
		page0 := focusBatch(1, 50, nowMS)
		page1 := focusBatch(51, 10, nowMS)
		scan := focusScan{Issues: append(append([]issue(nil), page0...), page1...), Pages: 2, HasMore: true}
		req := focusRequest{Filter: "all", Days: 7, Pages: 2, Limit: 20}
		shown, counts := summarizeFocus(scan, req, now, testToken)
		if len(shown) != 20 || counts.Matched != 60 {
			t.Fatalf("setup shown=%d matched=%d", len(shown), counts.Matched)
		}
		full := formatFocusReport(scan, req, shown, counts, now, testToken)
		if utf8.RuneCountInString(full) > maxFocusOutputRunes || len(full) > maxFocusOutputBytes {
			t.Fatalf("full report exceeds budget")
		}
		if !strings.Contains(full, "Showing first 20 of 60 matched issues; raise limit (up to 50)") {
			t.Fatalf("missing limit footer:\n%s", full)
		}
		// Tighten both budgets to exactly the full report size. The worst tail
		// must include the real limit footer plus the more-pages footer so all
		// 20 issues still fit without clipping or a false cap notice.
		exactRunes := utf8.RuneCountInString(full)
		exactBytes := len(full)
		tight := formatFocusReportBudget(scan, req, shown, counts, now, testToken, exactRunes, exactBytes)
		if tight != full {
			t.Fatalf("tight rune/byte budget clipped output: len=%d want=%d", len(tight), len(full))
		}
		oneLess := formatFocusReportBudget(scan, req, shown, counts, now, testToken, exactRunes-1, exactBytes)
		if utf8.RuneCountInString(oneLess) > exactRunes-1 {
			t.Fatalf("rune budget exceeded: %d > %d", utf8.RuneCountInString(oneLess), exactRunes-1)
		}
	})
}

func TestFocusReportRedactsSecretsAndPreservesErrorChain(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://pa\u200bss:wo\u200brd@proxy.example:8080")
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	item := focusIssue("2-1", "READ-1", "pass and word stay plain token "+testToken, "0-7", "Reading", "READ", now.UnixMilli(), 1)
	item.Description = "Authorization: Bearer " + testToken
	f := newFocusYouTrack(t, map[int][]issue{0: {item}})
	a := f.app(now)
	text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, testToken) {
		t.Fatalf("token leaked:\n%s", text)
	}
	if !strings.Contains(text, "pass and word stay plain") {
		t.Fatalf("short proxy fragments were over-redacted:\n%s", text)
	}
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("redaction marker missing:\n%s", text)
	}
	// Transport errors keep errors.Is chains through redaction.
	base := errors.New("boom " + testToken)
	err = sanitizeTransportError(t.Context(), base, testToken)
	if !errors.Is(err, errUnavailable) || !errors.Is(err, base) {
		t.Fatalf("error chain lost: %v", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("token leaked in error: %v", err)
	}
}

func TestFocusUTCWindowDeterministicAcrossZone(t *testing.T) {
	nowUTC := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	zone := time.FixedZone("UTC+14", 14*3600)
	nowLocal := nowUTC.In(zone)
	day := int64(24 * time.Hour / time.Millisecond)
	items := []issue{
		focusIssue("2-1", "READ-1", "edge in", "0-7", "Reading", "READ", nowUTC.UnixMilli()-7*day, 0),
		focusIssue("2-2", "READ-2", "edge out", "0-7", "Reading", "READ", nowUTC.UnixMilli()-7*day-1, 0),
		focusIssue("2-3", "READ-3", "now exact", "0-7", "Reading", "READ", nowUTC.UnixMilli(), 0),
		focusIssue("2-4", "READ-4", "future", "0-7", "Reading", "READ", nowUTC.UnixMilli()+1, 0),
	}
	f := newFocusYouTrack(t, map[int][]issue{0: items})
	for _, now := range []time.Time{nowUTC, nowLocal} {
		a := f.app(now)
		text, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"filter":"recent","days":7}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "- Issue READ-1:") || !strings.Contains(text, "- Issue READ-3:") {
			t.Fatalf("boundary inclusive failed:\n%s", text)
		}
		if strings.Contains(text, "- Issue READ-2:") || strings.Contains(text, "- Issue READ-4:") {
			t.Fatalf("boundary excluded failed:\n%s", text)
		}
		if !strings.Contains(text, "matched: 2") {
			t.Fatalf("matched count:\n%s", text)
		}
	}
}

func TestFocusAndPageConcurrentAccessRaceFree(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	items, byID, comments := focusPageIssues(now)
	f := newFocusPageYouTrack(t, map[int][]issue{0: items}, byID, comments, []project{{ID: "0-7", Name: "Reading", ShortName: "READ"}})
	a := f.app(now)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if _, err := a.callTool(t.Context(), "youtrack_focus", json.RawMessage(`{"filter":"recent","days":7,"pages":2,"limit":5}`)); err != nil {
					t.Errorf("focus: %v", err)
					return
				}
				v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{FocusFilter: "discussed"})
				if err != nil || wire.CheckView(v) != nil {
					t.Errorf("page: %v %v", err, wire.CheckView(v))
					return
				}
				res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter:recent", State: v.State}})
				if err != nil || res.View == nil || wire.CheckView(res.View) != nil {
					t.Errorf("action: %v %+v", err, res)
					return
				}
			}
		}()
	}
	wg.Wait()
}
