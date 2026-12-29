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

func focusTestNow() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

type focusFakeGitea struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	pages map[int][]pullRequest
}

func newFocusFakeGitea(t *testing.T, pages map[int][]pullRequest) *focusFakeGitea {
	t.Helper()
	f := &focusFakeGitea{pages: pages}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		if r.URL.Path != "/api/v1/repos/reading/notes/pulls" || r.URL.Query().Get("state") != "open" || r.URL.Query().Get("limit") != "50" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		w.Header().Set("Content-Type", "application/json")
		items := f.pages[page]
		if items == nil {
			items = []pullRequest{}
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *focusFakeGitea) app(now time.Time) *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return now }}
}

func (f *focusFakeGitea) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func focusBoolPtr(v bool) *bool { return &v }

func makeFocusPR(number int64, title, updated string) pullRequest {
	item := pullRequest{ID: number + 1000, Number: number, Title: title, State: "open", UpdatedAt: updated}
	item.User = user{ID: 1, Login: "author", FullName: "Example Author"}
	item.Head.Ref = "feature/change"
	item.Base.Ref = "main"
	return item
}

func focusBatch(start int64, n int, updated string) []pullRequest {
	out := make([]pullRequest, 0, n)
	for i := 0; i < n; i++ {
		number := start + int64(i)
		out = append(out, makeFocusPR(number, fmt.Sprintf("change-%d", number), updated))
	}
	return out
}

func TestFocusToolSchemaAndValidationBeforeConfig(t *testing.T) {
	var focus *tool
	for i := range readTools {
		if readTools[i].Name == "gitea_focus" {
			focus = &readTools[i]
		}
	}
	if focus == nil {
		t.Fatal("gitea_focus missing from readTools")
	}
	if focus.InputSchema["additionalProperties"] != false {
		t.Fatalf("additionalProperties = %v, want false", focus.InputSchema["additionalProperties"])
	}
	props, _ := focus.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"owner", "repo", "author", "reviewer", "query", "filter", "days", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("schema missing property %q", key)
		}
	}
	if strings.Contains(focus.Description, "confirm_always") || strings.Contains(focus.Description, "approval prompt") {
		t.Fatalf("gitea_focus description suggests a write: %s", focus.Description)
	}

	// Validation must run before any configuration check: an unconfigured app
	// still reports invalid arguments for malformed calls.
	a := newApp()
	bad := []string{
		``,
		`null`,
		`[]`,
		`"owner"`,
		`{}`,
		`{"owner":"reading"}`,
		`{"repo":"notes"}`,
		`{"owner":"","repo":"notes"}`,
		`{"owner":"reading","repo":""}`,
		`{"owner":null,"repo":"notes"}`,
		`{"owner":"reading","repo":"notes","days":null}`,
		`{"owner":"reading","repo":"notes","unknown":1}`,
		`{"owner":"reading","repo":"notes","filter":"all","filter":"ready"}`,
		`{"owner":"reading","repo":"notes","Owner":"evil"}`,
		`{"owner":"reading","repo":"notes","page\u017f":1}`,
		`{"owner":"reading","repo":"notes","author":""}`,
		`{"owner":"reading","repo":"notes","reviewer":""}`,
		`{"owner":"reading","repo":"notes","query":""}`,
		`{"owner":"reading","repo":"notes","filter":""}`,
		`{"owner":"reading","repo":"notes","query":"   "}`,
		`{"owner":"reading","repo":"notes","query":"\u200b"}`,
		`{"owner":"reading","repo":"notes","query":"\u200b\u034f\ufeff\u00ad"}`,
		`{"owner":"reading","repo":"notes","author":"\u200b"}`,
		`{"owner":"reading","repo":"notes","reviewer":" \u200b "}`,
		`{"owner":"reading","repo":"notes","author":"a\u202eb"}`,
		`{"owner":"reading","repo":"notes","reviewer":"a\u202eb"}`,
		`{"owner":"\u200b","repo":"notes"}`,
		`{"owner":"reading","repo":"notes","days":1.5}`,
		`{"owner":"reading","repo":"notes","pages":2.0}`,
		`{"owner":"reading","repo":"notes","limit":1e1}`,
		`{"owner":"reading","repo":"notes","days":0}`,
		`{"owner":"reading","repo":"notes","days":91}`,
		`{"owner":"reading","repo":"notes","pages":0}`,
		`{"owner":"reading","repo":"notes","pages":6}`,
		`{"owner":"reading","repo":"notes","limit":0}`,
		`{"owner":"reading","repo":"notes","limit":51}`,
		`{"owner":"reading","repo":"notes","filter":"recent"}`,
		`{"owner":"reading","repo":"notes","query":"\ud800"}`,
		`{"owner":"reading","repo":"notes","query":"a\u0000b"}`,
		`{"owner":"reading","repo":"notes","query":"line1\u2028line2"}`,
		`{"owner":"a/b","repo":"notes"}`,
		"{\"owner\":\"reading\",\"repo\":\"notes\",\"query\":\"a\xffb\"}",
	}
	for _, raw := range bad {
		_, err := a.focusTool(t.Context(), json.RawMessage(raw))
		if err == nil {
			t.Fatalf("focusTool accepted invalid arguments %q", raw)
		}
		if !strings.Contains(err.Error(), "invalid arguments") {
			t.Fatalf("focusTool(%q) error = %v, want invalid arguments before config", raw, err)
		}
	}

	// Valid multi-byte 200-rune Unicode values are accepted: no byte cap below
	// maxRunes*4 may reject legal CJK or 4-byte Unicode strings.
	cjk := strings.Repeat("😀", maxFocusQueryRunes)
	if utf8.RuneCountInString(cjk) != 200 || len(cjk) != 800 {
		t.Fatalf("fixture: runes=%d bytes=%d", utf8.RuneCountInString(cjk), len(cjk))
	}
	args, err := decodeFocusArgs(json.RawMessage(`{"owner":"reading","repo":"notes","query":"` + cjk + `","author":"` + cjk + `","reviewer":"` + cjk + `"}`))
	if err != nil {
		t.Fatalf("200-rune 4-byte Unicode arguments rejected: %v", err)
	}
	if args.query != cjk || args.author != cjk || args.reviewer != cjk {
		t.Fatalf("multi-byte arguments changed: %+v", args)
	}
	tooLong := strings.Repeat("😀", maxFocusQueryRunes+1)
	for _, raw := range []string{
		`{"owner":"reading","repo":"notes","query":"` + tooLong + `"}`,
		`{"owner":"reading","repo":"notes","author":"` + tooLong + `"}`,
		`{"owner":"reading","repo":"notes","reviewer":"` + tooLong + `"}`,
	} {
		if _, err := decodeFocusArgs(json.RawMessage(raw)); err == nil {
			t.Fatalf("201-rune query/author/reviewer accepted")
		}
	}
	// Schema-valid 200-rune multi-byte CJK and 4-byte Unicode combinations pass
	// even when JSON-escaped input exceeds the old 4096-byte budget.
	cjk200 := strings.Repeat("中", maxFocusQueryRunes)
	rawCJK := `{"owner":"reading","repo":"notes","author":"` + cjk200 + `","reviewer":"` + cjk200 + `","query":"` + cjk200 + `"}`
	if len(rawCJK) > maxFocusArgsBytes {
		t.Fatalf("fixture raw CJK size = %d", len(rawCJK))
	}
	argsCJK, err := decodeFocusArgs(json.RawMessage(rawCJK))
	if err != nil {
		t.Fatalf("200-rune CJK combination rejected: %v", err)
	}
	if argsCJK.author != cjk200 || argsCJK.reviewer != cjk200 || argsCJK.query != cjk200 {
		t.Fatalf("CJK combination changed: %+v", argsCJK)
	}
	escapedEmoji := strings.Repeat(`\ud83d\ude00`, maxFocusQueryRunes)
	rawEscaped := `{"owner":"reading","repo":"notes","author":"` + escapedEmoji + `","reviewer":"` + escapedEmoji + `","query":"` + escapedEmoji + `"}`
	if len(rawEscaped) <= 4096 || len(rawEscaped) > maxFocusArgsBytes {
		t.Fatalf("fixture escaped emoji size = %d", len(rawEscaped))
	}
	argsEscaped, err := decodeFocusArgs(json.RawMessage(rawEscaped))
	if err != nil {
		t.Fatalf("200-rune escaped 4-byte Unicode combination rejected: %v", err)
	}
	if utf8.RuneCountInString(argsEscaped.author) != 200 || utf8.RuneCountInString(argsEscaped.reviewer) != 200 || utf8.RuneCountInString(argsEscaped.query) != 200 {
		t.Fatalf("escaped emoji rune counts wrong: %d %d %d", utf8.RuneCountInString(argsEscaped.author), utf8.RuneCountInString(argsEscaped.reviewer), utf8.RuneCountInString(argsEscaped.query))
	}
	// Query tolerates BiDi overrides for invisible-resistant matching while
	// author and reviewer reject them.
	if _, err := decodeFocusArgs(json.RawMessage(`{"owner":"reading","repo":"notes","query":"sec\u202ecret"}`)); err != nil {
		t.Fatalf("query with BiDi override rejected: %v", err)
	}
}

func TestParseGiteaTimeArbitraryFractionalSeconds(t *testing.T) {
	cases := map[string]time.Time{
		"2026-12-29T10:00:00.123456789+0800": time.Date(2026, 12, 29, 2, 0, 0, 123456789, time.UTC),
		"2026-12-29T10:00:00.5-0700":         time.Date(2026, 12, 29, 17, 0, 0, 500000000, time.UTC),
		"2026-12-29T10:00:00.123456+0000":    time.Date(2026, 12, 29, 10, 0, 0, 123456000, time.UTC),
		"2026-12-29T10:00:00.123456789Z":     time.Date(2026, 12, 29, 10, 0, 0, 123456789, time.UTC),
		"2026-12-29T10:00:00+08:00":          time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC),
	}
	for raw, want := range cases {
		got, ok := parseGiteaTime(raw)
		if !ok || !got.Equal(want) || got.Location() != time.UTC {
			t.Fatalf("parseGiteaTime(%q) = %v %v, want %v", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"", "not-a-date", "2026-12-29"} {
		if _, ok := parseGiteaTime(raw); ok {
			t.Fatalf("parseGiteaTime(%q) unexpectedly parsed", raw)
		}
	}
}

func TestFocusScanPaginationDedupAndHasMore(t *testing.T) {
	now := focusTestNow()
	t.Run("short page stops early without probing", func(t *testing.T) {
		f := newFocusFakeGitea(t, map[int][]pullRequest{1: focusBatch(1, 10, "2026-12-28T10:00:00Z")})
		text, err := f.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","pages":3,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "pull requests scanned: 10") || !strings.Contains(text, "pages scanned: 1") || !strings.Contains(text, "has more pages: no") {
			t.Fatalf("header:\n%s", text)
		}
		paths := strings.Join(f.requests(), "\n")
		if strings.Count(paths, "page=1") != 1 || strings.Contains(paths, "page=2") {
			t.Fatalf("requests = %v", f.requests())
		}
	})
	t.Run("empty page stops with zero scanned", func(t *testing.T) {
		f := newFocusFakeGitea(t, map[int][]pullRequest{})
		text, err := f.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "pull requests scanned: 0") || !strings.Contains(text, "pages scanned: 1") || !strings.Contains(text, "has more pages: no") {
			t.Fatalf("header:\n%s", text)
		}
		if !strings.Contains(text, `No pull requests match filter "all" in the scanned pages.`) {
			t.Fatalf("empty wording:\n%s", text)
		}
	})
	t.Run("duplicate numbers deduplicated across pages", func(t *testing.T) {
		page1 := focusBatch(1, 50, "2026-12-28T10:00:00Z")
		page2 := append([]pullRequest{page1[0], page1[1]}, focusBatch(51, 2, "2026-12-28T10:00:00Z")...)
		f := newFocusFakeGitea(t, map[int][]pullRequest{1: page1, 2: page2})
		text, err := f.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","pages":2,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "pull requests scanned: 52") || !strings.Contains(text, "pages scanned: 2") || !strings.Contains(text, "has more pages: no") {
			t.Fatalf("header:\n%s", text)
		}
	})
	t.Run("deduplicates by ID when Number is missing", func(t *testing.T) {
		items := []pullRequest{
			{ID: 7, Title: "id seven", UpdatedAt: "2026-12-28T10:00:00Z"},
			{ID: 7, Title: "id seven dup", UpdatedAt: "2026-12-28T10:00:00Z"},
			{ID: 8, Title: "id eight", UpdatedAt: "2026-12-28T10:00:00Z"},
			{ID: 0, Number: 0, Title: "empty", UpdatedAt: "2026-12-28T10:00:00Z"},
		}
		f := newFocusFakeGitea(t, map[int][]pullRequest{1: items})
		text, err := f.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "pull requests scanned: 2") {
			t.Fatalf("header:\n%s", text)
		}
	})
	t.Run("exactly pages times 50 has no more pages", func(t *testing.T) {
		page1 := focusBatch(1, 50, "2026-12-28T10:00:00Z")
		page2 := focusBatch(51, 50, "2026-12-28T10:00:00Z")
		f := newFocusFakeGitea(t, map[int][]pullRequest{1: page1, 2: page2})
		text, err := f.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","pages":2,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "pull requests scanned: 100") || !strings.Contains(text, "pages scanned: 2") || !strings.Contains(text, "has more pages: no") {
			t.Fatalf("header:\n%s", text)
		}
		paths := strings.Join(f.requests(), "\n")
		if strings.Count(paths, "page=3") != 1 || strings.Contains(paths, "page=4") {
			t.Fatalf("probe requests = %v", f.requests())
		}
	})
	t.Run("probe with only seen IDs has no more pages", func(t *testing.T) {
		page1 := focusBatch(1, 50, "2026-12-28T10:00:00Z")
		page2 := focusBatch(51, 50, "2026-12-28T10:00:00Z")
		f := newFocusFakeGitea(t, map[int][]pullRequest{1: page1, 2: page2, 3: []pullRequest{page1[0], page1[1]}})
		text, err := f.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","pages":2,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "pull requests scanned: 100") || !strings.Contains(text, "pages scanned: 2") || !strings.Contains(text, "has more pages: no") {
			t.Fatalf("header:\n%s", text)
		}
	})
	t.Run("probe with unseen PR sets has more pages without counting probe", func(t *testing.T) {
		page1 := focusBatch(1, 50, "2026-12-28T10:00:00Z")
		f := newFocusFakeGitea(t, map[int][]pullRequest{1: page1, 2: focusBatch(51, 1, "2026-12-28T10:00:00Z")})
		text, err := f.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","pages":1,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "pull requests scanned: 50") || !strings.Contains(text, "pages scanned: 1") || !strings.Contains(text, "has more pages: yes") {
			t.Fatalf("header:\n%s", text)
		}
		paths := strings.Join(f.requests(), "\n")
		if strings.Count(paths, "page=2") != 1 || strings.Contains(paths, "page=3") {
			t.Fatalf("probe requests = %v", f.requests())
		}
	})
}

func TestFocusToolFiltersQuerySortAndCounts(t *testing.T) {
	now := focusTestNow()
	prs := []pullRequest{
		makeFocusPR(1, "Recent ready", "2026-12-28T10:00:00Z"),
		makeFocusPR(2, "Boundary draft", "2026-12-22T12:00:00Z"),
		makeFocusPR(3, "Stale ready", "2026-12-22T11:59:59Z"),
		makeFocusPR(4, "Unknown time", "not-a-date"),
		makeFocusPR(5, "Created fallback", ""),
		makeFocusPR(6, "Tie lower", "2026-12-28T10:00:00Z"),
	}
	prs[1].Draft = focusBoolPtr(true)
	prs[2].Draft = focusBoolPtr(false)
	prs[0].User = user{Login: "Alice", FullName: "Alice Example"}
	prs[0].RequestedReviewers = []user{{Login: "Bob", FullName: "Bob Reviewer"}, {Login: "carol"}}
	prs[0].Body = "Body mentions Sec\u200bret word"
	prs[0].Head.Ref = "feature/Focus"
	prs[0].Base.Ref = "release-1"
	prs[4].CreatedAt = "2026-12-20T10:00:00Z"
	prs[4].Draft = focusBoolPtr(false)
	f := newFocusFakeGitea(t, map[int][]pullRequest{1: prs})
	a := f.app(now)

	run := func(args string) string {
		t.Helper()
		text, err := a.callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","limit":50,`+args+`}`))
		if err != nil {
			t.Fatalf("args %s: %v", args, err)
		}
		return text
	}
	// Default all: sorted by parsed UpdatedAt desc, unparseable last, ties by number.
	all := run(`"filter":"all"`)
	order := []string{"- PR #1:", "- PR #6:", "- PR #2:", "- PR #3:", "- PR #5:", "- PR #4:"}
	last := -1
	for _, marker := range order {
		idx := strings.Index(all, marker)
		if idx < 0 || idx <= last {
			t.Fatalf("sort order broken at %q:\n%s", marker, all)
		}
		last = idx
	}
	if !strings.Contains(all, "pull requests scanned: 6") || !strings.Contains(all, "matched: 6") || !strings.Contains(all, "showing: 6") {
		t.Fatalf("counts:\n%s", all)
	}
	if !strings.Contains(all, "State: open | draft: no | author: Alice Example (@Alice)") {
		t.Fatalf("block format:\n%s", all)
	}
	if !strings.Contains(all, "reviewers: Bob Reviewer (@Bob), @carol") {
		t.Fatalf("reviewer format:\n%s", all)
	}
	// ready excludes only Draft true.
	ready := run(`"filter":"ready"`)
	if strings.Contains(ready, "- PR #2:") || !strings.Contains(ready, "- PR #1:") || !strings.Contains(ready, "matched: 5") {
		t.Fatalf("ready filter:\n%s", ready)
	}
	// draft includes only Draft true.
	draft := run(`"filter":"draft"`)
	if !strings.Contains(draft, "- PR #2:") || strings.Contains(draft, "- PR #1:") || !strings.Contains(draft, "matched: 1") {
		t.Fatalf("draft filter:\n%s", draft)
	}
	// stale: strictly older than 7 days; exact boundary is not stale.
	stale := run(`"filter":"stale","days":7`)
	if strings.Contains(stale, "- PR #2:") || !strings.Contains(stale, "- PR #3:") || !strings.Contains(stale, "- PR #5:") || !strings.Contains(stale, "matched: 2") {
		t.Fatalf("stale filter:\n%s", stale)
	}
	// author matches Login or FullName case-insensitively exactly.
	if got := run(`"author":"alice"`); !strings.Contains(got, "- PR #1:") || !strings.Contains(got, "matched: 1") {
		t.Fatalf("author login match:\n%s", got)
	}
	if got := run(`"author":"ALICE EXAMPLE"`); !strings.Contains(got, "- PR #1:") || !strings.Contains(got, "matched: 1") {
		t.Fatalf("author full name match:\n%s", got)
	}
	if got := run(`"author":"Ali"`); !strings.Contains(got, "matched: 0") {
		t.Fatalf("author partial match should not match:\n%s", got)
	}
	// reviewer matches any requested reviewer Login or FullName.
	if got := run(`"reviewer":"bob"`); !strings.Contains(got, "- PR #1:") || !strings.Contains(got, "matched: 1") {
		t.Fatalf("reviewer login match:\n%s", got)
	}
	if got := run(`"reviewer":"BOB REVIEWER"`); !strings.Contains(got, "- PR #1:") || !strings.Contains(got, "matched: 1") {
		t.Fatalf("reviewer full name match:\n%s", got)
	}
	if got := run(`"reviewer":"nobody"`); !strings.Contains(got, "matched: 0") {
		t.Fatalf("reviewer mismatch:\n%s", got)
	}
	// query covers #Number, Title, Body, Head.Ref, Base.Ref, User.Login and ignores invisible characters.
	for _, tc := range []struct{ query, want string }{
		{"#2", "- PR #2:"},
		{"recent ready", "- PR #1:"},
		{"secret", "- PR #1:"},
		{"feature/focus", "- PR #1:"},
		{"release-1", "- PR #1:"},
		{"alice", "- PR #1:"},
	} {
		got := run(`"query":"` + tc.query + `"`)
		if !strings.Contains(got, tc.want) || !strings.Contains(got, "matched: 1") {
			t.Fatalf("query %q:\n%s", tc.query, got)
		}
	}
	// Query containing invisible characters still matches clean remote text.
	got := run(`"query":"sec\u200bret"`)
	if !strings.Contains(got, "- PR #1:") || !strings.Contains(got, "matched: 1") {
		t.Fatalf("invisible query:\n%s", got)
	}
	// 0 matches wording.
	empty := run(`"query":"no-such-thing"`)
	if !strings.Contains(empty, `No pull requests match filter "all" in the scanned pages.`) || !strings.Contains(empty, "matched: 0") || !strings.Contains(empty, "showing: 0") {
		t.Fatalf("empty report:\n%s", empty)
	}
}

func TestFocusMatchesRedactedRemoteFieldsNoOracle(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	split := token[:5] + "\u200b" + token[5:]
	secret := makeFocusPR(1, "Visible title "+token, "2026-12-28T10:00:00Z")
	secret.Body = "Body https://user:secretpass@gitea.example.com/x and proxypass"
	secret.Head.Ref = "feature/" + token
	secret.Base.Ref = "release-" + token
	secret.User = user{Login: token, FullName: "Proxy " + token}
	secret.RequestedReviewers = []user{{Login: "rev-" + token, FullName: "Reviewer proxyuser"}}
	visible := makeFocusPR(2, "Visible ordinary title", "2026-12-28T11:00:00Z")
	visible.Body = "Plain description"
	visible.Head.Ref = "feature/plain"
	visible.Base.Ref = "main"
	visible.User = user{Login: "alice", FullName: "Alice Example"}
	visible.RequestedReviewers = []user{{Login: "bob", FullName: "Bob Reviewer"}}
	f := newFocusFakeGitea(t, map[int][]pullRequest{1: {secret, visible}})
	a := f.app(focusTestNow())
	run := func(args string) string {
		t.Helper()
		text, err := a.callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","limit":50`+args+`}`))
		if err != nil {
			t.Fatalf("args %s: %v", args, err)
		}
		return text
	}
	// Hidden credentials in title, body, branches, author and reviewers must not
	// be discoverable through query, author or reviewer matching.
	for _, probe := range []string{
		`,"query":"` + token + `"`,
		`,"query":"` + split + `"`,
		`,"query":"synthetic"`,
		`,"query":"proxypass"`,
		`,"query":"proxyuser"`,
		`,"query":"secretpass"`,
		`,"query":"user:secretpass"`,
		`,"author":"` + token + `"`,
		`,"author":"` + split + `"`,
		`,"author":"Proxy ` + token + `"`,
		`,"author":"proxyuser"`,
		`,"reviewer":"` + token + `"`,
		`,"reviewer":"rev-` + token + `"`,
		`,"reviewer":"proxyuser"`,
	} {
		got := run(probe)
		if !strings.Contains(got, "matched: 0 | showing: 0\n") {
			t.Fatalf("credential probe %s was discoverable:\n%s", probe, got)
		}
	}
	// Ordinary visible text still matches normally.
	for probe, marker := range map[string]string{
		`,"query":"ordinary"`:       "- PR #2:",
		`,"author":"alice"`:         "- PR #2:",
		`,"author":"ALICE EXAMPLE"`: "- PR #2:",
		`,"reviewer":"bob"`:         "- PR #2:",
		`,"query":"visible title"`:  "- PR #1:",
	} {
		got := run(probe)
		if !strings.Contains(got, marker) || !strings.Contains(got, "matched: 1 | showing: 1\n") {
			t.Fatalf("ordinary probe %s did not match:\n%s", probe, got)
		}
	}
	// Full report output never echoes hidden credentials.
	all := run(``)
	for _, leaked := range []string{token, split, "proxypass", "proxyuser", "secretpass", "user:secretpass"} {
		if strings.Contains(all, leaked) {
			t.Fatalf("focus report leaked %q:\n%s", leaked, all)
		}
	}
}

func TestFocusToolOutputCapAndLimitNotices(t *testing.T) {
	now := focusTestNow()
	t.Run("limit footer raises limit below 50 and narrows filters at 50", func(t *testing.T) {
		prs := focusBatch(1, 5, "2026-12-28T10:00:00Z")
		f := newFocusFakeGitea(t, map[int][]pullRequest{1: prs})
		text, err := f.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","limit":2}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "matched: 5 | showing: 2\n") || !strings.Contains(text, "Showing first 2 of 5 matched pull requests; raise limit to see more") {
			t.Fatalf("limit 2 report:\n%s", text)
		}
		page1 := focusBatch(1, 50, "2026-12-28T10:00:00Z")
		page2 := focusBatch(51, 5, "2026-12-28T10:00:00Z")
		f2 := newFocusFakeGitea(t, map[int][]pullRequest{1: page1, 2: page2})
		text2, err := f2.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","pages":2,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text2, "matched: 55 | showing: 50\n") {
			t.Fatalf("limit 50 header:\n%s", text2)
		}
		if strings.Contains(text2, "raise limit") || !strings.Contains(text2, "narrow author, reviewer, query, filter or days to see more.") {
			t.Fatalf("limit 50 footer:\n%s", text2)
		}
	})
	t.Run("output cap emits whole blocks within rune and byte budgets", func(t *testing.T) {
		// 50 candidates with 4-byte titles, branches, author and reviewers
		// exceed the 90000-byte output budget before 50 blocks fit.
		big := strings.Repeat("😀", 300)
		prs := make([]pullRequest, 0, 50)
		for i := int64(1); i <= 50; i++ {
			item := makeFocusPR(i, big+fmt.Sprint(i), "2026-12-28T10:00:00Z")
			item.User = user{Login: big, FullName: big}
			item.Head.Ref = big
			item.Base.Ref = big
			item.RequestedReviewers = []user{{Login: big, FullName: big}, {Login: big, FullName: big}}
			prs = append(prs, item)
		}
		f := newFocusFakeGitea(t, map[int][]pullRequest{1: prs})
		text, err := f.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if utf8.RuneCountInString(text) > maxFocusOutputRunes || len(text) > maxFocusOutputBytes {
			t.Fatalf("output exceeds budget: runes=%d bytes=%d", utf8.RuneCountInString(text), len(text))
		}
		if !strings.Contains(text, "(output cap reached)") {
			t.Fatalf("missing output cap notice:\n%s", text[:min(len(text), 400)])
		}
		emitted := strings.Count(text, "\n- PR #")
		if emitted >= 50 {
			t.Fatalf("emitted %d blocks, expected cap before 50", emitted)
		}
		if !strings.Contains(text, fmt.Sprintf("matched: 50 | showing: %d\n", emitted)) {
			t.Fatalf("header showing does not match emitted %d:\n%s", emitted, text[:min(len(text), 400)])
		}
		again, err := f.app(now).callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","limit":50}`))
		if err != nil || again != text {
			t.Fatalf("focus output not deterministic")
		}
	})
}

func TestFocusToolTimeZoneDeterminism(t *testing.T) {
	prs := []pullRequest{makeFocusPR(1, "Old", "2026-12-22T11:59:59Z"), makeFocusPR(2, "Boundary", "2026-12-22T12:00:00Z")}
	f := newFocusFakeGitea(t, map[int][]pullRequest{1: prs})
	base := focusTestNow()
	zone := time.FixedZone("UTC+8", 8*3600)
	for name, nowFn := range map[string]func() time.Time{
		"utc":    func() time.Time { return base },
		"offset": func() time.Time { return base.In(zone) },
	} {
		a := &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: nowFn}
		text, err := a.callTool(t.Context(), "gitea_focus", json.RawMessage(`{"owner":"reading","repo":"notes","filter":"stale","days":7}`))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(text, "- PR #1:") || strings.Contains(text, "- PR #2:") || !strings.Contains(text, "matched: 1") {
			t.Fatalf("%s stale result:\n%s", name, text)
		}
	}
}

func TestFocusToolConcurrentAndConnector(t *testing.T) {
	now := focusTestNow()
	prs := focusBatch(1, 8, "2026-12-28T10:00:00Z")
	f := newFocusFakeGitea(t, map[int][]pullRequest{1: prs})
	a := f.app(now)
	raw := json.RawMessage(`{"owner":"reading","repo":"notes","query":"change","limit":5}`)
	want, err := a.callTool(t.Context(), "gitea_focus", raw)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := a.callTool(t.Context(), "gitea_focus", raw)
			if err != nil || got != want {
				t.Errorf("concurrent focus = %q err=%v, want %q", got, err, want)
			}
		}()
	}
	wg.Wait()
	envelope, _ := json.Marshal(map[string]any{"contribution": "gitea", "name": "gitea_focus", "args": raw})
	out, err := a.connector(t.Context(), "tools.call", envelope)
	if err != nil {
		t.Fatal(err)
	}
	resp, ok := out.(toolCallResponse)
	if !ok || resp.Text != want {
		t.Fatalf("connector focus response = %#v", out)
	}
	list, err := a.connector(t.Context(), "tools.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range list.(toolsListResponse).Tools {
		if item.Name == "gitea_focus" {
			found = true
		}
	}
	if !found {
		t.Fatal("tools.list missing gitea_focus")
	}
}

func TestFocusPropertyBoundedAndDeterministic(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	updatedFormats := []string{
		"", "not-a-date", "2026-12-28T10:00:00Z", "2026-12-22T12:00:00Z",
		"2026-12-22T11:59:59Z", "2026-12-28T05:00:00.000-0700",
		"2026-12-20T10:00:00.000+0800", "2026-01-01T00:00:00Z",
	}
	filters := []string{"all", "ready", "draft", "stale"}
	users := []user{{Login: "alice", FullName: "Alice Example"}, {Login: "bob", FullName: "Bob Reviewer"}, {Login: "", FullName: ""}}
	token := testToken
	for seed := int64(0); seed < 20; seed++ {
		rng := newFocusRand(20261229 + seed)
		for iter := 0; iter < 12; iter++ {
			n := rng.Intn(40)
			scan := focusScan{Pages: 1 + rng.Intn(maxFocusScanPages), HasMore: rng.Intn(2) == 0}
			for i := 0; i < n; i++ {
				number := int64(rng.Intn(80) + 1)
				title := strings.Repeat("字", rng.Intn(12)) + fmt.Sprintf(" pull %d", i)
				if rng.Intn(6) == 0 {
					title += " " + token
				}
				item := makeFocusPR(number, title, updatedFormats[rng.Intn(len(updatedFormats))])
				if rng.Intn(4) == 0 {
					item.CreatedAt = "2026-12-21T10:00:00Z"
				}
				item.User = users[rng.Intn(len(users))]
				if rng.Intn(2) == 0 {
					item.RequestedReviewers = []user{users[rng.Intn(len(users))]}
				}
				switch rng.Intn(3) {
				case 0:
					item.Draft = nil
				case 1:
					item.Draft = focusBoolPtr(false)
				default:
					item.Draft = focusBoolPtr(true)
				}
				scan.Items = append(scan.Items, focusPRInfo(item))
			}
			args := focusArgs{
				owner:  "reading",
				repo:   "notes",
				filter: filters[rng.Intn(len(filters))],
				days:   1 + rng.Intn(maxFocusDays),
				limit:  1 + rng.Intn(maxFocusLimit),
				pages:  scan.Pages,
			}
			if rng.Intn(2) == 0 {
				args.author = []string{"alice", "ALICE EXAMPLE", "bob", "missing"}[rng.Intn(4)]
			}
			if rng.Intn(2) == 0 {
				args.reviewer = []string{"bob", "BOB REVIEWER", "alice", "missing"}[rng.Intn(4)]
			}
			if rng.Intn(2) == 0 {
				args.query = []string{"pull", "字", "alice", "missing"}[rng.Intn(4)]
			}
			candidates, counts := summarizeFocus(scan, args, now, token)
			if counts.Scanned != len(scan.Items) || counts.Matched != len(candidates) {
				t.Fatalf("seed %d iter %d inconsistent counts: %+v candidates=%d scanned=%d", seed, iter, counts, len(candidates), len(scan.Items))
			}
			for i := 1; i < len(candidates); i++ {
				a, b := candidates[i-1], candidates[i]
				if a.hasUpdated != b.hasUpdated {
					if !a.hasUpdated {
						t.Fatalf("seed %d iter %d unparseable updated before parsed", seed, iter)
					}
					continue
				}
				if a.hasUpdated && a.updated.Before(b.updated) {
					t.Fatalf("seed %d iter %d updated order broken: %v < %v", seed, iter, a.updated, b.updated)
				}
				if (!a.hasUpdated || a.updated.Equal(b.updated)) && a.item.Number > b.item.Number {
					t.Fatalf("seed %d iter %d tie number order broken: %d > %d", seed, iter, a.item.Number, b.item.Number)
				}
			}
			for _, fi := range candidates {
				if !focusAuthorMatches(fi.item, args.author, token) || !focusReviewerMatches(fi.item, args.reviewer, token) ||
					!focusPRMatchesQuery(fi.item, args.query, token) || !focusFilterMatches(fi, args.filter, now, args.days) {
					t.Fatalf("seed %d iter %d matched out-of-scope pull request: %+v args=%+v", seed, iter, fi, args)
				}
			}
			out := formatFocusReport(scan, args, candidates, counts, now, token)
			if utf8.RuneCountInString(out) > maxFocusOutputRunes || len(out) > maxFocusOutputBytes {
				t.Fatalf("seed %d iter %d output bounds exceeded: runes=%d bytes=%d", seed, iter, utf8.RuneCountInString(out), len(out))
			}
			if strings.Contains(out, token) {
				t.Fatalf("seed %d iter %d output leaked token", seed, iter)
			}
			emitted := strings.Count(out, "\n- PR #")
			if emitted > args.limit || emitted > len(candidates) {
				t.Fatalf("seed %d iter %d emitted %d > limit %d / matched %d", seed, iter, emitted, args.limit, len(candidates))
			}
			if !strings.Contains(out, fmt.Sprintf("matched: %d | showing: %d\n", counts.Matched, emitted)) {
				t.Fatalf("seed %d iter %d header showing mismatch: emitted=%d counts=%+v\n%s", seed, iter, emitted, counts, out[:min(len(out), 300)])
			}
			if emitted < min(args.limit, len(candidates)) && !strings.Contains(out, "(output cap reached)") {
				t.Fatalf("seed %d iter %d short output without cap notice: emitted=%d limit=%d matched=%d", seed, iter, emitted, args.limit, len(candidates))
			}
			if len(candidates) == 0 && !strings.Contains(out, fmt.Sprintf("No pull requests match filter %q in the scanned pages.", args.filter)) {
				t.Fatalf("seed %d iter %d empty report wording missing:\n%s", seed, iter, out)
			}
			again := formatFocusReport(scan, args, candidates, counts, now, token)
			if again != out {
				t.Fatalf("seed %d iter %d report not deterministic", seed, iter)
			}
		}
	}
}

// newFocusRand is a tiny deterministic generator so the property test does not
// depend on shared global state.
type focusRand struct{ state uint64 }

func newFocusRand(seed int64) *focusRand {
	return &focusRand{state: uint64(seed)*6364136223846793005 + 1442695040888963407}
}

func (r *focusRand) next() uint64 {
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return r.state >> 33
}

func (r *focusRand) Intn(n int) int {
	if n <= 0 {
		return 0
	}
	return int(r.next() % uint64(n))
}

var _ = ext.EncodeState
var _ = wire.CheckView
