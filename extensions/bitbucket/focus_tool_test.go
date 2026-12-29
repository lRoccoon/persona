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
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

type focusFake struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	pages map[int]prPage
}

func newFocusFake(t *testing.T, pages map[int]prPage) *focusFake {
	t.Helper()
	f := &focusFake{pages: pages}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/projects/ENG/repos/reader/pull-requests" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		if r.URL.Query().Get("state") != "OPEN" || r.URL.Query().Get("limit") != "50" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("start"))
		page, ok := f.pages[start]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *focusFake) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func (f *focusFake) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func focusPR(id int64, title string) pullRequest {
	var item pullRequest
	item.ID, item.Title, item.Description, item.State, item.Open = id, title, "Description for "+title, "OPEN", true
	item.Author.User = user{Name: "author", DisplayName: "Example Author"}
	item.FromRef.DisplayID, item.ToRef.DisplayID = "feature/x", "main"
	return item
}

func addReviewer(item *pullRequest, name, display, status string, approved bool) {
	item.Reviewers = append(item.Reviewers, struct {
		User     user   `json:"user"`
		Approved bool   `json:"approved"`
		Status   string `json:"status"`
	}{User: user{Name: name, DisplayName: display}, Approved: approved, Status: status})
}

func TestFocusToolSchemaAndValidationBeforeConfig(t *testing.T) {
	var focus *tool
	for i := range readTools {
		if readTools[i].Name == "bitbucket_focus" {
			focus = &readTools[i]
		}
	}
	if focus == nil {
		t.Fatal("bitbucket_focus missing from readTools")
	}
	if focus.InputSchema["additionalProperties"] != false {
		t.Fatalf("additionalProperties = %v, want false", focus.InputSchema["additionalProperties"])
	}
	props, _ := focus.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"project", "repo", "author", "reviewer", "query", "filter", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("schema missing property %q", key)
		}
	}
	if strings.Contains(focus.Description, "confirm_always") || strings.Contains(focus.Description, "approval prompt") {
		t.Fatalf("focus description suggests a write: %s", focus.Description)
	}

	a := newApp()
	badArgs := []string{
		`null`, `[]`, `"x"`, `{}`, `{"project":"ENG"}`,
		`{"project":"..","repo":"reader"}`,
		`{"project":"ENG","repo":"reader","unknown":1}`,
		`{"project":"ENG","repo":"reader","project":"OTHER"}`,
		`{"project":"ENG","repo":"reader","filter":"stale"}`,
		`{"project":"ENG","repo":"reader","pages":0}`,
		`{"project":"ENG","repo":"reader","pages":6}`,
		`{"project":"ENG","repo":"reader","limit":0}`,
		`{"project":"ENG","repo":"reader","limit":51}`,
		`{"project":"ENG","repo":"reader","pages":1.5}`,
		`{"project":"ENG","repo":"reader","pages":1e2}`,
		`{"project":"ENG","repo":"reader","pages":null}`,
		`{"project":"ENG","repo":"reader","author":null}`,
		`{"project":"ENG","repo":"reader","author":""}`,
		`{"project":"ENG","repo":"reader","author":"   "}`,
		`{"project":"ENG","repo":"reader","author":"\u200b\u200c"}`,
		`{"project":"ENG","repo":"reader","author":"bad\nname"}`,
		`{"project":"ENG","repo":"reader","author":"bad\u202ename"}`,
		`{"project":"ENG","repo":"reader","author":"` + strings.Repeat("a", 201) + `"}`,
		`{"project":"ENG","repo":"reader","reviewer":"bad\x00"}`,
		`{"project":"ENG","repo":"reader","reviewer":"\ufeff"}`,
		`{"project":"ENG","repo":"reader","query":""}`,
		`{"project":"ENG","repo":"reader","query":"  \t "}`,
		`{"project":"ENG","repo":"reader","query":"bad line"}`,
		`{"project":"ENG","repo":"reader","query":"` + strings.Repeat("q", 201) + `"}`,
		`{"project":"ENG","repo":"reader","query":"\ud800"}`,
		`{"project":"ENG","repo":"reader"} trailing`,
		`{"project":"ENG","repo":"reader","author":"` + strings.Repeat("a", maxFocusArgsBytes) + `"}`,
	}
	for _, raw := range badArgs {
		if _, err := a.callTool(t.Context(), "bitbucket_focus", json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
			t.Errorf("callTool(%s) = %v, want invalid arguments before config check", clipText(raw, 90), err)
		}
	}
	// Valid arguments pass validation and then report the missing configuration.
	valid := []string{
		`{"project":"ENG","repo":"reader"}`,
		`{"project":"ENG","repo":"reader","author":"` + strings.Repeat("名", 200) + `"}`,
		`{"project":"ENG","repo":"reader","reviewer":"` + strings.Repeat("a", 200) + `","query":"` + strings.Repeat("q", 200) + `","filter":"needs_work","pages":5,"limit":50}`,
	}
	for _, raw := range valid {
		if _, err := a.callTool(t.Context(), "bitbucket_focus", json.RawMessage(raw)); !errors.Is(err, errNotConfigured) {
			t.Errorf("valid call %s = %v, want errNotConfigured", clipText(raw, 60), err)
		}
	}
}

func TestFocusScanPaginationDedupAndHasMore(t *testing.T) {
	next := func(v int) *int { return &v }
	t.Run("follows nextPageStart, dedupes IDs and reports more at page budget", func(t *testing.T) {
		page1 := prPage{Values: []pullRequest{focusPR(1, "one"), focusPR(2, "two")}, NextPageStart: next(2)}
		page2 := prPage{Values: []pullRequest{focusPR(2, "two dup"), focusPR(3, "three")}, NextPageStart: next(5)}
		page3 := prPage{Values: []pullRequest{focusPR(4, "four")}, IsLastPage: true}
		f := newFocusFake(t, map[int]prPage{0: page1, 2: page2, 5: page3})
		out, err := f.app().callTool(t.Context(), "bitbucket_focus", json.RawMessage(`{"project":"ENG","repo":"reader","pages":2}`))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"pages scanned: 2", "pull requests scanned: 3", "has more pages: yes", "matched: 3", "showing: 3", "PR #1:", "PR #2:", "PR #3:"} {
			if !strings.Contains(out, want) {
				t.Fatalf("output missing %q: %q", want, out)
			}
		}
		if strings.Contains(out, "PR #4") {
			t.Fatalf("scanned past page budget: %q", out)
		}
		reqs := f.requests()
		if len(reqs) != 2 || !strings.Contains(reqs[0], "start=0") || !strings.Contains(reqs[1], "start=2") {
			t.Fatalf("requests = %v", reqs)
		}
	})
	t.Run("last page and missing cursor report no more", func(t *testing.T) {
		f := newFocusFake(t, map[int]prPage{0: {Values: []pullRequest{focusPR(1, "one")}, IsLastPage: true}})
		out, err := f.app().callTool(t.Context(), "bitbucket_focus", json.RawMessage(`{"project":"ENG","repo":"reader","pages":2}`))
		if err != nil || !strings.Contains(out, "has more pages: no") {
			t.Fatalf("%v %q", err, out)
		}
		f2 := newFocusFake(t, map[int]prPage{0: {Values: []pullRequest{focusPR(1, "one")}}})
		out, err = f2.app().callTool(t.Context(), "bitbucket_focus", json.RawMessage(`{"project":"ENG","repo":"reader","pages":2}`))
		if err != nil || !strings.Contains(out, "has more pages: no") {
			t.Fatalf("%v %q", err, out)
		}
	})
	t.Run("non-advancing and looping cursors stop with no more", func(t *testing.T) {
		f := newFocusFake(t, map[int]prPage{0: {Values: []pullRequest{focusPR(1, "one")}, NextPageStart: next(0)}})
		out, err := f.app().callTool(t.Context(), "bitbucket_focus", json.RawMessage(`{"project":"ENG","repo":"reader","pages":5}`))
		if err != nil || !strings.Contains(out, "has more pages: no") || len(f.requests()) != 1 {
			t.Fatalf("%v %q %v", err, out, f.requests())
		}
		f2 := newFocusFake(t, map[int]prPage{
			0: {Values: []pullRequest{focusPR(1, "one")}, NextPageStart: next(5)},
			5: {Values: []pullRequest{focusPR(2, "two")}, NextPageStart: next(0)},
		})
		out, err = f2.app().callTool(t.Context(), "bitbucket_focus", json.RawMessage(`{"project":"ENG","repo":"reader","pages":5}`))
		if err != nil || !strings.Contains(out, "has more pages: no") || len(f2.requests()) != 2 {
			t.Fatalf("%v %q %v", err, out, f2.requests())
		}
	})
}

func TestFocusToolFiltersAuthorReviewerQueryAndCounts(t *testing.T) {
	pr1 := focusPR(1, "Add Lo\u200bgin flow")
	pr1.Author.User = user{Name: "alice", DisplayName: "Alice Wang"}
	addReviewer(&pr1, "bob", "Bob Li", "APPROVED", true)

	pr2 := focusPR(2, "Fix payment bug")
	pr2.Author.User = user{Name: "carol", DisplayName: "Carol"}
	addReviewer(&pr2, "dave", "Dave", "NEEDS_WORK", false)

	pr3 := focusPR(3, "Refactor parser")
	pr3.Author.User = user{Name: "alice", DisplayName: "Alice Wang"}
	pr3.Description = "Touches the login parser\nsecond line"
	pr3.FromRef.DisplayID = "feature/Login-Branch"
	addReviewer(&pr3, "bob", "Bob Li", "UNAPPROVED", false)
	addReviewer(&pr3, "dave", "Dave", "NEEDS_WORK", false)

	pr4 := focusPR(4, "Docs update")
	pr4.Author.User = user{Name: "erin", DisplayName: "Erin"}
	addReviewer(&pr4, "frank", "Frank", "APPROVED", true)

	page := prPage{Values: []pullRequest{pr1, pr2, pr3, pr4}, IsLastPage: true}
	f := newFocusFake(t, map[int]prPage{0: page})
	a := f.app()

	run := func(args string) string {
		t.Helper()
		out, err := a.callTool(t.Context(), "bitbucket_focus", json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		return out
	}
	if out := run(`{"project":"ENG","repo":"reader","filter":"needs_review"}`); !strings.Contains(out, "matched: 2") || strings.Contains(out, "PR #4:") || strings.Contains(out, "PR #1:") || !strings.Contains(out, "PR #2:") || !strings.Contains(out, "PR #3:") {
		t.Fatalf("needs_review wrong: %q", out)
	}
	if out := run(`{"project":"ENG","repo":"reader","filter":"approved"}`); !strings.Contains(out, "matched: 2") || !strings.Contains(out, "PR #4:") || !strings.Contains(out, "PR #1:") || strings.Contains(out, "PR #2:") {
		t.Fatalf("approved wrong: %q", out)
	}
	if out := run(`{"project":"ENG","repo":"reader","filter":"needs_work"}`); !strings.Contains(out, "matched: 2") || !strings.Contains(out, "PR #2:") || !strings.Contains(out, "PR #3:") {
		t.Fatalf("needs_work wrong: %q", out)
	}
	if out := run(`{"project":"ENG","repo":"reader","author":"alice wang"}`); !strings.Contains(out, "matched: 2") || strings.Contains(out, "PR #2:") {
		t.Fatalf("author display name wrong: %q", out)
	}
	if out := run(`{"project":"ENG","repo":"reader","author":"CAROL"}`); !strings.Contains(out, "matched: 1") || !strings.Contains(out, "PR #2:") {
		t.Fatalf("author name wrong: %q", out)
	}
	if out := run(`{"project":"ENG","repo":"reader","author":"ali"}`); !strings.Contains(out, "matched: 0") {
		t.Fatalf("author substring matched: %q", out)
	}
	if out := run(`{"project":"ENG","repo":"reader","reviewer":"bob li"}`); !strings.Contains(out, "matched: 2") || strings.Contains(out, "PR #2:") || strings.Contains(out, "PR #4:") {
		t.Fatalf("reviewer display name wrong: %q", out)
	}
	if out := run(`{"project":"ENG","repo":"reader","reviewer":"DAVE"}`); !strings.Contains(out, "matched: 2") || !strings.Contains(out, "PR #2:") || !strings.Contains(out, "PR #3:") {
		t.Fatalf("reviewer name wrong: %q", out)
	}
	for _, q := range []string{`"#2"`, `"PAYMENT"`, `"login parser"`, `"feature/login-branch"`, `"docs update"`, `"erin"`} {
		out := run(`{"project":"ENG","repo":"reader","query":` + q + `}`)
		if !strings.Contains(out, "matched: 1") {
			t.Fatalf("query %s wrong: %q", q, out)
		}
	}
	// Invisible characters in the query and in the field are ignored.
	out := run(`{"project":"ENG","repo":"reader","query":"login\u200b flow"}`)
	if !strings.Contains(out, "matched: 1") || !strings.Contains(out, "PR #1:") {
		t.Fatalf("query invisible char wrong: %q", out)
	}
	out = run(`{"project":"ENG","repo":"reader","query":"parser"}`)
	if !strings.Contains(out, "matched: 1") || !strings.Contains(out, "PR #3:") {
		t.Fatalf("query description wrong: %q", out)
	}
	// Limit and counts.
	out = run(`{"project":"ENG","repo":"reader","limit":2}`)
	if !strings.Contains(out, "matched: 4") || !strings.Contains(out, "showing: 2") || !strings.Contains(out, "Showing first 2 of 4 matched pull requests") {
		t.Fatalf("limit wrong: %q", out)
	}
	// Empty result.
	out = run(`{"project":"ENG","repo":"reader","filter":"approved","author":"nobody"}`)
	if !strings.Contains(out, "matched: 0") || !strings.Contains(out, "No pull requests match filter") {
		t.Fatalf("empty wrong: %q", out)
	}
}

func TestFocusToolOutputBudgetAndRedaction(t *testing.T) {
	var items []pullRequest
	for i := int64(1); i <= 50; i++ {
		item := focusPR(i, strings.Repeat("标题", 300)+fmt.Sprintf(" %d", i))
		item.Author.User = user{Name: "author", DisplayName: strings.Repeat("作者", 120)}
		item.FromRef.DisplayID = strings.Repeat("分支", 120)
		item.ToRef.DisplayID = strings.Repeat("目标", 120)
		for r := 0; r < 4; r++ {
			addReviewer(&item, fmt.Sprintf("rev%d", r), strings.Repeat("评审", 100)+fmt.Sprintf("%d", r), "UNAPPROVED", false)
		}
		items = append(items, item)
	}
	f := newFocusFake(t, map[int]prPage{0: {Values: items, IsLastPage: true}})
	out, err := f.app().callTool(t.Context(), "bitbucket_focus", json.RawMessage(`{"project":"ENG","repo":"reader","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(out) > maxFocusOutputRunes || len(out) > maxFocusOutputBytes {
		t.Fatalf("output exceeds budget: runes=%d bytes=%d", utf8.RuneCountInString(out), len(out))
	}
	if !strings.Contains(out, "(output cap reached)") {
		t.Fatalf("missing cap notice: %q", clipText(out, 300))
	}
	// Every emitted block must be complete (header line + state line).
	for _, block := range strings.Split(strings.TrimPrefix(out, strings.SplitN(out, "\n", 2)[0]+"\n"), "\n- PR #") {
		if strings.TrimSpace(block) == "" || strings.HasPrefix(block, "Showing first") {
			continue
		}
		if !strings.Contains(block, "\n  State: ") {
			t.Fatalf("incomplete block: %q", clipText(block, 200))
		}
	}
	if len(out) > 0 && strings.Contains(out, "PR #50:") {
		t.Fatalf("emitted past cap without truncation")
	}

	// Token split by invisible characters in every field is redacted once.
	token := testToken
	split := token[:4] + "\u200b" + token[4:]
	pr := focusPR(7, "Title "+split)
	pr.Description = "desc " + split
	pr.Author.User = user{Name: "author", DisplayName: "Author " + split}
	addReviewer(&pr, "rev-"+split, "Reviewer "+split, "APPROVED", true)
	f2 := newFocusFake(t, map[int]prPage{0: {Values: []pullRequest{pr}, IsLastPage: true}})
	out, err = f2.app().callTool(t.Context(), "bitbucket_focus", json.RawMessage(`{"project":"ENG","repo":"reader"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, token) || strings.Contains(out, split) || strings.Contains(out, "\u200b") {
		t.Fatalf("focus output leaked token: %q", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("focus output did not redact: %q", out)
	}
}

func TestFocusToolConnectorAndToolsList(t *testing.T) {
	f := newFocusFake(t, map[int]prPage{0: {Values: []pullRequest{focusPR(1, "one")}, IsLastPage: true}})
	a := f.app()
	raw, _ := json.Marshal(map[string]any{
		"contribution": connectorID,
		"name":         "bitbucket_focus",
		"args":         map[string]any{"project": "ENG", "repo": "reader"},
	})
	res, err := a.connector(t.Context(), "tools.call", raw)
	if err != nil {
		t.Fatal(err)
	}
	call, ok := res.(toolCallResult)
	if !ok || !strings.Contains(call.Text, "PR #1:") {
		t.Fatalf("connector result = %+v", res)
	}
	listRes, err := a.connector(t.Context(), "tools.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	list := listRes.(toolsListResult)
	found := false
	for _, item := range list.Tools {
		if item.Name == "bitbucket_focus" {
			found = true
			if item.InputSchema["additionalProperties"] != false {
				t.Fatalf("tools.list schema lost additionalProperties:false")
			}
		}
	}
	if !found {
		t.Fatal("tools.list missing bitbucket_focus")
	}
	_ = wire.StateMost
}

func TestFocusSideChannelRedactsRemoteFieldsBeforeMatching(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	split := token[:4] + "\u200b" + token[4:]

	pr1 := focusPR(1, "Fix "+split)
	pr1.Description = "Authorization: Bearer secret-token-xyz\nlink ?token=querysecret\nproxy proxypass"
	pr1.FromRef.DisplayID = "feature/" + token
	pr1.ToRef.DisplayID = "main-" + split
	pr1.Author.User = user{Name: "author-" + token, DisplayName: "Author " + split}
	addReviewer(&pr1, "rev-"+token, "Reviewer "+split, "APPROVED", true)

	pr2 := focusPR(2, "Normal PR")
	pr2.Author.User = user{Name: "normal", DisplayName: "Normal Author"}
	addReviewer(&pr2, "normal-rev", "Normal Reviewer", "UNAPPROVED", false)

	f := newFocusFake(t, map[int]prPage{0: {Values: []pullRequest{pr1, pr2}, IsLastPage: true}})
	a := f.app()
	run := func(args string) string {
		t.Helper()
		out, err := a.callTool(t.Context(), "bitbucket_focus", json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		return out
	}

	// Secrets in remote fields must not match raw secret queries.
	for _, secretQuery := range []string{token, split, "secret-token-xyz", "querysecret", "proxypass", "feature/" + token} {
		args, _ := json.Marshal(map[string]any{"project": "ENG", "repo": "reader", "query": secretQuery})
		if out := run(string(args)); !strings.Contains(out, "matched: 0") {
			t.Fatalf("query %q revealed a redacted secret: %q", secretQuery, out)
		}
	}
	for _, secretAuthor := range []string{token, "author-" + token, "Author " + split} {
		args, _ := json.Marshal(map[string]any{"project": "ENG", "repo": "reader", "author": secretAuthor})
		if out := run(string(args)); !strings.Contains(out, "matched: 0") {
			t.Fatalf("author %q revealed a redacted secret: %q", secretAuthor, out)
		}
	}
	for _, secretReviewer := range []string{token, "rev-" + token, "Reviewer " + split} {
		args, _ := json.Marshal(map[string]any{"project": "ENG", "repo": "reader", "reviewer": secretReviewer})
		if out := run(string(args)); !strings.Contains(out, "matched: 0") {
			t.Fatalf("reviewer %q revealed a redacted secret: %q", secretReviewer, out)
		}
	}
	// Matching still works on the visible redacted text and unaffected rows.
	if out := run(`{"project":"ENG","repo":"reader","query":"Fix"}`); !strings.Contains(out, "matched: 1") || !strings.Contains(out, "PR #1:") {
		t.Fatalf("visible title text did not match: %q", out)
	}
	if out := run(`{"project":"ENG","repo":"reader","query":"Normal"}`); !strings.Contains(out, "matched: 1") || !strings.Contains(out, "PR #2:") {
		t.Fatalf("unaffected row did not match: %q", out)
	}
	if out := run(`{"project":"ENG","repo":"reader","query":"[REDACTED]"}`); !strings.Contains(out, "matched: 1") {
		t.Fatalf("redacted placeholder did not match: %q", out)
	}
	// Output itself stays redacted as well.
	out := run(`{"project":"ENG","repo":"reader"}`)
	for _, leaked := range []string{token, split, "secret-token-xyz", "querysecret", "proxypass"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("focus output leaked %q: %q", leaked, out)
		}
	}
}
