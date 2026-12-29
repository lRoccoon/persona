package main

import (
	"context"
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

	"github.com/nwverse/persona/sdk/go/ext"
)

type focusServer struct {
	mu         sync.Mutex
	paths      []string
	violations []string
	token      string
	respond    func(scope string, page int) ([]mergeRequest, string)
	srv        *httptest.Server
}

func newFocusServer(t *testing.T, respond func(scope string, page int) ([]mergeRequest, string)) *focusServer {
	t.Helper()
	f := &focusServer{respond: respond}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expectedToken := f.token
		if expectedToken == "" {
			expectedToken = testToken
		}
		if r.Header.Get("PRIVATE-TOKEN") != expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/merge_requests" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		var problems []string
		if q.Get("state") != "opened" || q.Get("per_page") != "50" || q.Get("search") != "" || q.Get("in") != "" {
			problems = append(problems, "invalid merge request query "+r.URL.RawQuery)
		}
		scope := q.Get("scope")
		if scope != "assigned_to_me" && scope != "reviews_for_me" {
			problems = append(problems, "unsupported scope "+scope)
		}
		page, err := strconv.Atoi(q.Get("page"))
		if err != nil || page < 1 {
			problems = append(problems, "invalid page "+q.Get("page"))
		}
		for key := range q {
			switch key {
			case "scope", "state", "per_page", "page":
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
		items, next := f.respond(scope, page)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Next-Page", next)
		_ = json.NewEncoder(w).Encode(items)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *focusServer) app(now time.Time) *app {
	return &app{
		client:   newClient(f.srv.URL, testToken),
		receipts: newWriteStore(""),
		now:      func() time.Time { return now },
	}
}

func (f *focusServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *focusServer) takeViolations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.violations...)
	f.violations = nil
	return out
}

func focusTestNow() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

func boolPtr(v bool) *bool { return &v }

func focusMR(id, iid, project int64, title, updated string) mergeRequest {
	item := mergeRequest{
		ID:           id,
		IID:          iid,
		ProjectID:    project,
		Title:        title,
		Description:  "Description " + title,
		State:        "opened",
		SourceBranch: "feature/" + title,
		TargetBranch: "main",
		UpdatedAt:    updated,
		Author:       user{ID: 1, Username: "author", Name: "Example Author"},
		Reviewers:    []user{{ID: 2, Username: "reviewer", Name: "Example Reviewer"}},
	}
	item.References.Full = fmt.Sprintf("group/repo-%d!%d", project, iid)
	return item
}

func focusMRIDsInOrder(out string) []string {
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "- MR !") {
			rest := strings.TrimPrefix(line, "- MR !")
			id, _, _ := strings.Cut(rest, ":")
			ids = append(ids, id)
		}
	}
	return ids
}

func TestFocusToolScansScopesDedupesAndSortsDeterministically(t *testing.T) {
	itemA := focusMR(2, 5, 10, "Alpha", "2026-12-29T10:00:00.000Z")
	itemB := focusMR(1, 3, 20, "Beta", "2026-12-28T10:00:00Z")
	itemC := focusMR(3, 4, 10, "Gamma", "not-a-date")
	itemD := focusMR(4, 2, 10, "Delta", "2026-12-29T10:00:00Z")
	itemE := focusMR(5, 9, 30, "Epsilon", "2026-12-30T00:00:00+08:00")
	itemE.UpdatedAt = "2026-12-30T00:00:00Z"
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope == "assigned_to_me" {
			switch page {
			case 1:
				return []mergeRequest{itemA, itemB, {ID: 0, IID: 0, ProjectID: 0}}, "2"
			case 2:
				return []mergeRequest{itemC, itemA}, ""
			}
		}
		if scope == "reviews_for_me" {
			switch page {
			case 1:
				return []mergeRequest{itemD, itemE, itemA}, ""
			}
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
	out, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := focusMRIDsInOrder(out); strings.Join(got, ",") != "9,2,5,3,4" {
		t.Fatalf("sorted ids = %v\n%s", got, out)
	}
	for _, want := range []string{
		"scope: all | filter: all |",
		"merge requests scanned: 5",
		"pages scanned: 3",
		"has more pages: no",
		"scoped merge requests: 5",
		"matched: 5 | showing: 5\n",
		"- MR !5: Alpha",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("request violations: %v", v)
	}
	for _, line := range f.recorded() {
		if !strings.HasPrefix(line, "GET /merge_requests?") {
			t.Fatalf("unexpected request %q", line)
		}
	}
}

func TestFocusToolScopePagesHasMoreAndDedupeKey(t *testing.T) {
	noID1 := focusMR(0, 7, 10, "No ID one", "2026-12-29T10:00:00Z")
	noID2 := focusMR(0, 7, 10, "No ID duplicate", "2026-12-29T10:00:00Z")
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope != "reviews_for_me" {
			return nil, ""
		}
		if page == 1 {
			return []mergeRequest{noID1, noID2}, "2"
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
	out, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"scope":"reviews_for_me","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "scope: reviews_for_me |") || !strings.Contains(out, "merge requests scanned: 1") || !strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "has more pages: yes") || !strings.Contains(out, "showing: 1\n") {
		t.Fatalf("scope output wrong:\n%s", out)
	}
	for _, line := range f.recorded() {
		if !strings.Contains(line, "scope=reviews_for_me") {
			t.Fatalf("scanned wrong scope: %q", line)
		}
	}
}

func TestFocusToolProjectScopeNumericAndPathPrefix(t *testing.T) {
	items := []mergeRequest{
		focusMR(1, 1, 10, "One", "2026-12-29T10:00:00Z"),
		focusMR(2, 2, 20, "Two", "2026-12-29T09:00:00Z"),
		focusMR(3, 3, 10, "Three", "2026-12-29T08:00:00Z"),
	}
	items[0].References.Full = "Group/Repo!1"
	items[1].References.Full = "group/repo!2"
	items[2].References.Full = "group/repo/sub!3"
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope == "assigned_to_me" && page == 1 {
			return items, ""
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
	pathOut, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"project":"group/repo","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pathOut, "merge requests scanned: 3") || !strings.Contains(pathOut, "scoped merge requests: 2") || !strings.Contains(pathOut, "matched: 2 | showing: 2\n") {
		t.Fatalf("path scope wrong:\n%s", pathOut)
	}
	if got := focusMRIDsInOrder(pathOut); strings.Join(got, ",") != "1,2" {
		t.Fatalf("path scoped ids = %v", got)
	}
	idOut, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"project":"10","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(idOut, "scoped merge requests: 2") || !strings.Contains(idOut, "matched: 2 | showing: 2\n") {
		t.Fatalf("numeric project scope wrong:\n%s", idOut)
	}
	if got := focusMRIDsInOrder(idOut); strings.Join(got, ",") != "1,3" {
		t.Fatalf("numeric scoped ids = %v", got)
	}
	noneOut, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"project":"group","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(noneOut, "scoped merge requests: 0") || !strings.Contains(noneOut, "No merge requests match filter") {
		t.Fatalf("non-exact project prefix should not match:\n%s", noneOut)
	}
}

func TestFocusToolQueryNormalizesInvisibleCharactersAcrossFields(t *testing.T) {
	item := focusMR(1, 1, 10, "Fix\u200b Bug", "2026-12-29T10:00:00Z")
	item.SourceBranch = "feature/Fix\u034fBranch"
	item.TargetBranch = "release/Main"
	item.Author.Username = "User\u202eName"
	item.Author.Name = "Author\u2066Name"
	item.References.Full = "Group/Repo!1"
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope == "assigned_to_me" && page == 1 {
			return []mergeRequest{item}, ""
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
	for _, query := range []string{"fix bug", "FIX\u200b BUG", "fixbranch", "release/main", "usern\u200bame", "authorname", "group/repo!1"} {
		raw, _ := json.Marshal(map[string]any{"query": query, "pages": 1})
		out, err := a.callTool(t.Context(), "gitlab_mr_focus", raw)
		if err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		if !strings.Contains(out, "matched: 1 | showing: 1\n") {
			t.Fatalf("query %q did not match:\n%s", query, out)
		}
	}
	out, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"query":"missing","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 0 | showing: 0\n") || !strings.Contains(out, `No merge requests match filter "all"`) {
		t.Fatalf("non-matching query output wrong:\n%s", out)
	}
}

func TestFocusToolFiltersReadyDraftDiscussedAndStale(t *testing.T) {
	ready := focusMR(1, 1, 10, "Ready", "2026-12-29T10:00:00Z")
	draft := focusMR(2, 2, 10, "Draft", "2026-12-29T10:00:00Z")
	draft.Draft = boolPtr(true)
	wip := focusMR(3, 3, 10, "WIP", "2026-12-29T10:00:00Z")
	wip.WorkInProgress = boolPtr(true)
	discussed := focusMR(4, 4, 10, "Discussed", "2026-12-22T12:00:00Z")
	discussed.UserNotesCount = 3
	discussed.Draft = boolPtr(true)
	stale := focusMR(5, 5, 10, "Stale", "2026-12-22T11:59:59Z")
	stale.WorkInProgress = boolPtr(true)
	invalid := focusMR(6, 6, 10, "Invalid time", "bad")
	invalid.Draft = boolPtr(true)
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope == "assigned_to_me" && page == 1 {
			return []mergeRequest{ready, draft, wip, discussed, stale, invalid}, ""
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
	cases := []struct {
		filter string
		days   int
		ids    string
	}{
		{"ready", 7, "1"},
		{"draft", 7, "2,3,4,5,6"},
		{"discussed", 7, "4"},
		{"stale", 7, "5"},
		{"all", 7, "1,2,3,4,5,6"},
	}
	for _, tc := range cases {
		raw, _ := json.Marshal(map[string]any{"filter": tc.filter, "days": tc.days, "pages": 1})
		out, err := a.callTool(t.Context(), "gitlab_mr_focus", raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.filter, err)
		}
		if got := focusMRIDsInOrder(out); strings.Join(got, ",") != tc.ids {
			t.Fatalf("filter %s ids = %v, want %s\n%s", tc.filter, got, tc.ids, out)
		}
	}
	// The exact stale cutoff is not stale; one second older is.
	raw, _ := json.Marshal(map[string]any{"filter": "stale", "days": 6, "pages": 1})
	out, err := a.callTool(t.Context(), "gitlab_mr_focus", raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := focusMRIDsInOrder(out); strings.Join(got, ",") != "4,5" {
		t.Fatalf("stale days=6 ids = %v\n%s", got, out)
	}
}

func TestFocusToolClockInjectionAndUTCDeterminism(t *testing.T) {
	item := focusMR(1, 1, 10, "Boundary", "2026-12-22T12:00:00Z")
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope == "assigned_to_me" && page == 1 {
			return []mergeRequest{item}, ""
		}
		return nil, ""
	})
	for _, loc := range []*time.Location{time.UTC, time.FixedZone("plus8", 8*3600), time.FixedZone("minus5", -5*3600)} {
		now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC).In(loc)
		a := f.app(now)
		out, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"filter":"stale","days":7,"pages":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "- MR !1:") {
			t.Fatalf("exact cutoff was treated as stale in %s:\n%s", loc, out)
		}
		// One second later in UTC makes the same timestamp stale in every zone.
		a2 := f.app(now.Add(time.Second))
		out2, err := a2.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"filter":"stale","days":7,"pages":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out2, "- MR !1:") {
			t.Fatalf("timestamp one second past cutoff was not stale in %s:\n%s", loc, out2)
		}
	}
}

func TestFocusToolRejectsInvalidArgumentsBeforeConfiguration(t *testing.T) {
	a := newApp()
	cases := []struct {
		name string
		raw  string
	}{
		{"unknown key", `{"unknown":1}`},
		{"duplicate key", `{"scope":"all","scope":"all"}`},
		{"case collision", `{"scope":"all","Scope":"all"}`},
		{"unicode fold collision", `{"scope":"all","\u017fcope":"all"}`},
		{"top-level null", `null`},
		{"top-level array", `[]`},
		{"field null", `{"days":null}`},
		{"scope null", `{"scope":null}`},
		{"empty scope", `{"scope":""}`},
		{"empty project", `{"project":""}`},
		{"empty query", `{"query":""}`},
		{"empty filter", `{"filter":""}`},
		{"bad scope", `{"scope":"all_scope"}`},
		{"bad filter", `{"filter":"recent"}`},
		{"float days", `{"days":7.0}`},
		{"scientific limit", `{"limit":1e1}`},
		{"days zero", `{"days":0}`},
		{"days high", `{"days":91}`},
		{"pages zero", `{"pages":0}`},
		{"pages high", `{"pages":6}`},
		{"limit zero", `{"limit":0}`},
		{"limit high", `{"limit":51}`},
		{"overflow", `{"limit":99999999999999999999}`},
		{"negative", `{"days":-1}`},
		{"query too long", `{"query":"` + strings.Repeat("a", 201) + `"}`},
		{"lone high surrogate", `{"query":"\ud800"}`},
		{"lone low surrogate", `{"query":"\udc00"}`},
		{"query invisible only", `{"query":"\u200b\u034f"}`},
		{"project control", `{"project":"group\u0000repo"}`},
		{"project invisible only", `{"project":"\u200b\u034f"}`},
		{"trailing value", `{"limit":1} {}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(tc.raw))
			if err == nil || !strings.Contains(err.Error(), "invalid arguments") {
				t.Fatalf("err = %v, want invalid arguments", err)
			}
		})
	}
	// Invalid UTF-8 bytes are rejected before configuration too.
	if _, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage([]byte("{\"query\":\"\xff\"}"))); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("invalid UTF-8 err = %v", err)
	}
	// Valid arguments on an unconfigured app reach the configuration check.
	if _, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"scope":"assigned_to_me"}`)); err == nil || strings.Contains(err.Error(), "invalid arguments") || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("valid args on unconfigured app err = %v", err)
	}
	// A valid surrogate pair is accepted as UTF-8 input.
	if _, err := decodeFocusArgs(json.RawMessage(`{"query":"\ud83d\ude00"}`)); err != nil {
		t.Fatalf("valid surrogate pair rejected: %v", err)
	}
}

func TestFocusToolRedactsSplitSecretsAndPreservesErrorChain(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")
	token := "glpat-secret-token-value"
	item := focusMR(1, 1, 10, "Title "+token+" end", "2026-12-29T10:00:00Z")
	item.Description = "Body with " + token + " and Authorization: Bearer abc123456789"
	item.Author.Name = "Author " + token
	item.SourceBranch = "feature/" + token
	item.WebURL = "https://user:pass@gitlab.example.com/group/repo/-/merge_requests/1?token=xyz"
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope == "assigned_to_me" && page == 1 {
			return []mergeRequest{item}, ""
		}
		return nil, ""
	})
	f.token = token
	a := &app{client: newClient(f.srv.URL, token), receipts: newWriteStore(""), now: focusTestNow}
	out, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"scope":"assigned_to_me","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{token, "abc123456789", "pass@gitlab"} {
		if strings.Contains(out, leak) {
			t.Fatalf("focus output leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("focus output missing redaction marker:\n%s", out)
	}

	// Transport errors keep errors.Is chains and redact the token.
	c := newClient("https://gitlab.example.test/api/v4", token)
	c.http = ext.NewSafeHTTPClient(5*time.Second, ext.WithTransport(focusRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("dial failed with %s: %w", token, context.Canceled)
	})))
	a2 := &app{client: c, receipts: newWriteStore(""), now: focusTestNow}
	_, err = a2.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"scope":"assigned_to_me","pages":1}`))
	if err == nil {
		t.Fatal("expected transport error")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("transport error leaked token: %v", err)
	}
	if !errors.Is(err, errUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("error chain lost: %v", err)
	}
}

type focusRoundTripFunc func(*http.Request) (*http.Response, error)

func (f focusRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFocusToolOutputCapKeepsWholeBlocksAndAccurateHeader(t *testing.T) {
	items := make([]mergeRequest, 50)
	for i := range items {
		items[i] = focusMR(int64(i+1), int64(i+1), 10, fmt.Sprintf("MR %d ", i+1)+strings.Repeat("名", 600), "2026-12-29T10:00:00Z")
		items[i].Description = strings.Repeat("注", 600)
	}
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope == "assigned_to_me" && page == 1 {
			return items, ""
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
	out, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"scope":"assigned_to_me","pages":1,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(out)) > maxFocusOutputRunes || len(out) > maxFocusOutputBytes {
		t.Fatalf("output bounds exceeded: runes=%d bytes=%d", len([]rune(out)), len(out))
	}
	emitted := strings.Count(out, "\n- MR !")
	if emitted == 0 || emitted >= 50 {
		t.Fatalf("emitted = %d, want 0 < emitted < 50", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("matched: 50 | showing: %d\n", emitted)) {
		t.Fatalf("header showing wrong for emitted %d:\n%s", emitted, out[:min(len(out), 400)])
	}
	if !strings.Contains(out, fmt.Sprintf("Showing first %d of 50 matched merge requests; (output cap reached).\n", emitted)) {
		t.Fatalf("cap notice wrong:\n%s", out[max(0, len(out)-200):])
	}
	if strings.Contains(out, "raise limit") || strings.Contains(out, "narrow") {
		t.Fatal("capped output suggested raising limit or narrowing")
	}
	if got := strings.Count(out, "  Project: "); got != emitted {
		t.Fatalf("Project lines = %d, want %d", got, emitted)
	}
	if got := strings.Count(out, "  Description: "); got != emitted {
		t.Fatalf("Description lines = %d, want %d", got, emitted)
	}
	if !strings.HasSuffix(out, "(output cap reached).\n") {
		t.Fatalf("capped output tail = %q", out[max(0, len(out)-60):])
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "- MR !") {
			if i+2 >= len(lines) || !strings.HasPrefix(lines[i+1], "  Project: ") || !strings.HasPrefix(lines[i+2], "  Description: ") {
				t.Fatalf("partial block at line %d: %q", i, line)
			}
		}
	}

	small := make([]mergeRequest, 3)
	for i := range small {
		small[i] = focusMR(int64(i+1), int64(i+1), 10, fmt.Sprintf("Small %d", i+1), "2026-12-29T10:00:00Z")
	}
	sf := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope == "assigned_to_me" && page == 1 {
			return small, ""
		}
		return nil, ""
	})
	smallOut, err := sf.app(focusTestNow()).callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"scope":"assigned_to_me","pages":1,"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(smallOut, "matched: 3 | showing: 2\n") || !strings.Contains(smallOut, "Showing first 2 of 3 matched merge requests; raise limit to see more.") || strings.Contains(smallOut, "output cap reached") {
		t.Fatalf("small limit output wrong:\n%s", smallOut)
	}
}

func TestFocusToolLimitNoticeAtMaximum(t *testing.T) {
	items := make([]mergeRequest, 60)
	for i := range items {
		items[i] = focusMR(int64(i+1), int64(i+1), 10, fmt.Sprintf("MR %d", i+1), "2026-12-29T10:00:00Z")
	}
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope != "assigned_to_me" {
			return nil, ""
		}
		start := (page - 1) * 50
		if start >= len(items) {
			return nil, ""
		}
		end := min(start+50, len(items))
		next := ""
		if end < len(items) {
			next = strconv.Itoa(page + 1)
		}
		return items[start:end], next
	})
	out, err := f.app(focusTestNow()).callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"scope":"assigned_to_me","pages":2,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 60 | showing: 50\n") {
		t.Fatalf("max limit header wrong:\n%s", out[:min(len(out), 400)])
	}
	if !strings.Contains(out, "Showing first 50 of 60 matched merge requests; narrow scope, project, query or filter to see more.") {
		t.Fatalf("max limit footer wrong:\n%s", out[max(0, len(out)-200):])
	}
	if strings.Contains(out, "raise limit") {
		t.Fatal("max limit footer still asks to raise limit")
	}
}

func TestFocusToolEmptyAndNoMatchOutput(t *testing.T) {
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		return nil, ""
	})
	out, err := f.app(focusTestNow()).callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "merge requests scanned: 0") || !strings.Contains(out, "matched: 0 | showing: 0\n") || !strings.Contains(out, `No merge requests match filter "all" in the scanned pages.`) {
		t.Fatalf("empty output wrong:\n%s", out)
	}
	if strings.Contains(out, "- MR !") {
		t.Fatalf("empty output listed merge requests:\n%s", out)
	}
}

func TestFocusToolConcurrentReadsDeterministic(t *testing.T) {
	items := make([]mergeRequest, 10)
	for i := range items {
		items[i] = focusMR(int64(i+1), int64(i+1), 10, fmt.Sprintf("MR %d", i+1), fmt.Sprintf("2026-12-2%dT10:00:00Z", i%9+1))
	}
	f := newFocusServer(t, func(scope string, page int) ([]mergeRequest, string) {
		if scope == "assigned_to_me" && page == 1 {
			return items, ""
		}
		return nil, ""
	})
	a := f.app(focusTestNow())
	want, err := a.callTool(t.Context(), "gitlab_mr_focus", json.RawMessage(`{"scope":"assigned_to_me","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := a.callTool(context.Background(), "gitlab_mr_focus", json.RawMessage(`{"scope":"assigned_to_me","pages":1}`))
			if err != nil {
				errs <- err
				return
			}
			if got != want {
				errs <- fmt.Errorf("concurrent output differs")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestFocusToolSchemaAndToolListing(t *testing.T) {
	var focus *tool
	for i := range readTools {
		if readTools[i].Name == "gitlab_mr_focus" {
			focus = &readTools[i]
		}
	}
	if focus == nil {
		t.Fatal("gitlab_mr_focus missing from readTools")
	}
	if focus.InputSchema["additionalProperties"] != false {
		t.Fatalf("additionalProperties = %v, want false", focus.InputSchema["additionalProperties"])
	}
	props, _ := focus.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"scope", "project", "query", "filter", "days", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("schema missing property %q", key)
		}
	}
	if strings.Contains(focus.Description, "confirm_always") || strings.Contains(focus.Description, "approval prompt") {
		t.Fatalf("focus tool description suggests a write: %s", focus.Description)
	}
	if _, err := json.Marshal(readTools); err != nil {
		t.Fatalf("readTools not JSON serializable: %v", err)
	}
}

func TestFocusToolArgsSizeLimit(t *testing.T) {
	padded := `{"scope":"all"` + strings.Repeat(" ", 5000) + `}`
	if len(padded) <= 4096 || len(padded) >= maxFocusArgsBytes {
		t.Fatalf("fixture size = %d, want between 4096 and %d", len(padded), maxFocusArgsBytes)
	}
	if _, err := decodeFocusArgs(json.RawMessage(padded)); err != nil {
		t.Fatalf("valid arguments between old and new size limit were rejected: %v", err)
	}
	big := `{"scope":"all"` + strings.Repeat(" ", maxFocusArgsBytes) + `}`
	if _, err := decodeFocusArgs(json.RawMessage(big)); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized arguments err = %v, want too large", err)
	}
}
