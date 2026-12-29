package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

type dueTestServer struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	calls atomic.Int32
	pages map[int][]workPackage
	next  map[int]bool
	user  currentUser
}

func newDueTestServer(t *testing.T, pages map[int][]workPackage) *dueTestServer {
	t.Helper()
	f := &dueTestServer{pages: pages, user: currentUser{ID: 42, Name: "Reader", Login: "reader"}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/hal+json")
		switch r.URL.Path {
		case "/api/v3/users/me":
			_ = json.NewEncoder(w).Encode(f.user)
		case "/api/v3/work_packages":
			if !strings.Contains(r.URL.Query().Get("filters"), "assigned_to") || !strings.Contains(r.URL.Query().Get("filters"), "42") || r.URL.Query().Get("pageSize") != "50" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			elements := f.pages[page]
			var out collection[workPackage]
			out.Embedded.Elements = elements
			out.Total, out.Count, out.PageSize, out.Offset = len(elements), len(elements), workPackagePageSize, page
			hasNext := len(elements) == workPackagePageSize
			if f.next != nil {
				if v, ok := f.next[page]; ok {
					hasNext = v
				}
			}
			if hasNext {
				out.Links.NextByOffset = link{Href: "/api/v3/work_packages?offset=" + strconv.Itoa(page+1)}
			}
			_ = json.NewEncoder(w).Encode(out)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *dueTestServer) app(now time.Time) *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return now }}
}

func (f *dueTestServer) requestCount() int32 { return f.calls.Load() }

func (f *dueTestServer) requestedPaths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func dueTestNow() time.Time {
	return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
}

func dueTestDay(offsetDays int) string {
	return dueTestNow().AddDate(0, 0, offsetDays).Format(time.DateOnly)
}

func dueTestItem(id int64, subject string, projectHref, projectTitle, status, due string) workPackage {
	item := workPackage{ID: id, Subject: subject, DueDate: due}
	item.Links.Project = link{Href: projectHref, Title: projectTitle}
	item.Links.Type = link{Href: "/api/v3/types/1", Title: "Task"}
	item.Links.Status = link{Href: "/api/v3/statuses/1", Title: status}
	return item
}

var dueOutputID = regexp.MustCompile(`(?m)^- Work package #([0-9]+): `)

func dueOutputIDs(out string) []string {
	var ids []string
	for _, m := range dueOutputID.FindAllStringSubmatch(out, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

func dueHeaderShowing(t *testing.T, out string) int {
	t.Helper()
	m := regexp.MustCompile(`\| showing: ([0-9]+)\n`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("missing showing header:\n%s", out)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDueToolSchemaAndStrictValidation(t *testing.T) {
	openprojectClearProxyEnv(t)
	toolDef := dueTool()
	if toolDef.Name != "openproject_due" {
		t.Fatalf("tool name = %q", toolDef.Name)
	}
	if got, ok := toolDef.InputSchema["additionalProperties"].(bool); !ok || got {
		t.Fatalf("additionalProperties must be false: %+v", toolDef.InputSchema)
	}
	props, _ := toolDef.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"project", "bucket", "days", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("missing property %q", key)
		}
	}

	srv := newDueTestServer(t, map[int][]workPackage{1: nil})
	a := srv.app(dueTestNow())
	invalid := []string{
		`null`,
		`[]`,
		`"x"`,
		`{"project":""}`,
		`{"project":"   "}`,
		`{"project":null}`,
		`{"project":123}`,
		`{"project":"bad\u202evalue"}`,
		`{"project":"\ud800"}`,
		`{"project":"\udc00"}`,
		`{"project":"\ud800x"}`,
		`{"bucket":"later"}`,
		`{"bucket":""}`,
		`{"bucket":null}`,
		`{"days":0}`,
		`{"days":31}`,
		`{"days":-1}`,
		`{"days":1.0}`,
		`{"days":1e2}`,
		`{"days":"7"}`,
		`{"days":null}`,
		`{"days":9223372036854775808}`,
		`{"pages":0}`,
		`{"pages":6}`,
		`{"pages":1.5}`,
		`{"pages":null}`,
		`{"limit":0}`,
		`{"limit":51}`,
		`{"limit":2e1}`,
		`{"limit":null}`,
		`{"extra":1}`,
		`{"project":"x","project":"y"}`,
		`{"bucket":"all","bucket":"overdue"}`,
		`{"bucket":"all","Bucket":"overdue"}`,
		`{"BUCKET":"overdue"}`,
		`{"Days":7}`,
		`{"project":"x","Project":"y"}`,
		`{"project":"x"} {}`,
		"{\"project\":\"bad\xff\"}",
	}
	for _, raw := range invalid {
		if _, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(raw)); err == nil {
			t.Errorf("invalid arguments accepted: %s", raw)
		}
	}
	if got := srv.requestCount(); got != 0 {
		t.Fatalf("invalid arguments made %d requests", got)
	}

	// Validation happens before configuration is checked.
	unconfigured := newApp()
	if _, err := unconfigured.callTool(t.Context(), "openproject_due", json.RawMessage(`{"days":0}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unconfigured app did not validate arguments first: %v", err)
	}
	if _, err := unconfigured.callTool(t.Context(), "openproject_due", json.RawMessage(`{"project":"reading"}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured valid call = %v", err)
	}

	// Empty object uses defaults; a valid surrogate pair is accepted.
	out, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(out, "showing: 0") {
		t.Fatalf("default call: %v\n%s", err, out)
	}
	if out, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"project":"proj-\ud83d\ude00"}`)); err != nil || !strings.Contains(out, "showing: 0") {
		t.Fatalf("valid surrogate pair rejected: %v\n%s", err, out)
	}
}

func TestDueToolPaginationHasMoreAndDedupe(t *testing.T) {
	openprojectClearProxyEnv(t)
	page1 := make([]workPackage, workPackagePageSize)
	for i := range page1 {
		page1[i] = dueTestItem(int64(i+1), "Work package", "/api/v3/projects/7", "Reading", "New", dueTestDay(0))
	}
	page2 := make([]workPackage, workPackagePageSize)
	for i := range page2 {
		page2[i] = dueTestItem(int64(50+i+1), "Work package", "/api/v3/projects/7", "Reading", "New", dueTestDay(0))
	}
	page2[0] = page1[0] // duplicate across pages
	srv := newDueTestServer(t, map[int][]workPackage{1: page1, 2: page2})
	srv.next = map[int]bool{1: true, 2: false}
	a := srv.app(dueTestNow())

	out, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"pages":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "work packages scanned: 99 | pages scanned: 2 | has more pages: no |") {
		t.Fatalf("pagination counts wrong:\n%s", out)
	}
	paths := srv.requestedPaths()
	if len(paths) != 3 || !strings.Contains(paths[0], "/api/v3/users/me") || !strings.Contains(paths[1], "offset=1") || !strings.Contains(paths[2], "offset=2") {
		t.Fatalf("unexpected requests: %v", paths)
	}

	out, err = a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "work packages scanned: 50 | pages scanned: 1 | has more pages: yes |") {
		t.Fatalf("full page did not report has more pages:\n%s", out)
	}
	paths = srv.requestedPaths()
	if len(paths) != 5 || !strings.Contains(paths[3], "/api/v3/users/me") || !strings.Contains(paths[4], "offset=1") {
		t.Fatalf("pages=1 made extra requests: %v", paths)
	}

	short := newDueTestServer(t, map[int][]workPackage{1: page1[:10]})
	out, err = short.app(dueTestNow()).callTool(t.Context(), "openproject_due", json.RawMessage(`{"pages":5}`))
	if err != nil || !strings.Contains(out, "pages scanned: 1 | has more pages: no |") {
		t.Fatalf("short page should stop immediately: %v\n%s", err, out)
	}
	if got := short.requestCount(); got != 2 {
		t.Fatalf("short page fetched beyond page 1: %d requests", got)
	}

	shortLinked := newDueTestServer(t, map[int][]workPackage{1: page1[:10], 2: page2})
	shortLinked.next = map[int]bool{1: true, 2: true}
	out, err = shortLinked.app(dueTestNow()).callTool(t.Context(), "openproject_due", json.RawMessage(`{"pages":5}`))
	if err != nil || !strings.Contains(out, "pages scanned: 1 | has more pages: no |") {
		t.Fatalf("short page with a next link should still stop early and report no more pages: %v\n%s", err, out)
	}
	if got := shortLinked.requestCount(); got != 2 {
		t.Fatalf("short linked page fetched beyond page 1: %d requests", got)
	}

	empty := newDueTestServer(t, map[int][]workPackage{1: nil})
	empty.next = map[int]bool{1: true}
	out, err = empty.app(dueTestNow()).callTool(t.Context(), "openproject_due", json.RawMessage(`{"pages":5}`))
	if err != nil || !strings.Contains(out, "work packages scanned: 0 | pages scanned: 1 | has more pages: no |") || !strings.Contains(out, `No work packages match bucket "all"`) {
		t.Fatalf("empty page: %v\n%s", err, out)
	}
	if got := empty.requestCount(); got != 2 {
		t.Fatalf("empty page fetched beyond page 1: %d requests", got)
	}

	fullTwo := newDueTestServer(t, map[int][]workPackage{1: page1, 2: page1})
	out, err = fullTwo.app(dueTestNow()).callTool(t.Context(), "openproject_due", json.RawMessage(`{"pages":2}`))
	if err != nil || !strings.Contains(out, "work packages scanned: 50 | pages scanned: 2 | has more pages: yes |") {
		t.Fatalf("two full pages should dedupe and keep has more pages: %v\n%s", err, out)
	}
}

func TestDueToolProjectScopeCountsBeforeBuckets(t *testing.T) {
	openprojectClearProxyEnv(t)
	items := []workPackage{
		dueTestItem(1, "R1 overdue", "/api/v3/projects/7", "Reading", "New", dueTestDay(-1)),
		dueTestItem(2, "R1 today", "/api/v3/projects/7", "Reading", "New", dueTestDay(0)),
		dueTestItem(3, "R1 upcoming", "/api/v3/projects/7", "Reading", "New", dueTestDay(2)),
		dueTestItem(4, "R1 undated", "/api/v3/projects/7", "Reading", "New", ""),
		dueTestItem(5, "R1 done", "/api/v3/projects/7", "Reading", "Done", dueTestDay(-1)),
		dueTestItem(6, "W1 overdue", "/api/v3/projects/8", "Work", "New", dueTestDay(-1)),
		dueTestItem(7, "W1 today", "/api/v3/projects/8", "Work", "New", dueTestDay(0)),
		dueTestItem(8, "W1 upcoming", "/api/v3/projects/8", "Work", "New", dueTestDay(1)),
		dueTestItem(9, "W1 undated", "/api/v3/projects/8", "Work", "New", ""),
	}
	srv := newDueTestServer(t, map[int][]workPackage{1: items})
	a := srv.app(dueTestNow())

	for _, project := range []string{"/api/v3/projects/7", "7", "reading", "READING"} {
		out, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"project":`+strconv.Quote(project)+`}`))
		if err != nil {
			t.Fatalf("%s: %v", project, err)
		}
		want := "work packages scanned: 9 | pages scanned: 1 | has more pages: no | scoped work packages: 5 | overdue: 1 | due today: 1 | upcoming within 7 days: 2 | no due date: 1 | matched: 5 | showing: 5\n"
		if !strings.Contains(out, want) {
			t.Fatalf("project %q scoped counts wrong:\n%s", project, out)
		}
		ids := dueOutputIDs(out)
		if strings.Join(ids, ",") != "1,5,2,3,4" {
			t.Fatalf("project %q scoped output mixed projects or order wrong: %v", project, ids)
		}
		if strings.Contains(out, "W1 ") {
			t.Fatalf("project %q scoped output leaked another project:\n%s", project, out)
		}
		for _, bucket := range []string{"overdue", "today", "upcoming"} {
			bout, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"project":`+strconv.Quote(project)+`,"bucket":"`+bucket+`"}`))
			if err != nil {
				t.Fatalf("%s %s: %v", project, bucket, err)
			}
			if strings.Contains(bout, "W1 ") {
				t.Fatalf("%s %s leaked another project:\n%s", project, bucket, bout)
			}
			if strings.Contains(bout, "- Work package #5:") {
				t.Fatalf("%s %s included closed work package:\n%s", project, bucket, bout)
			}
		}
	}

	all, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(all, "work packages scanned: 9 | pages scanned: 1 | has more pages: no | scoped work packages: 9 | overdue: 2 | due today: 2 | upcoming within 7 days: 4 | no due date: 2 | matched: 9 | showing: 9\n") {
		t.Fatalf("unscoped counts wrong:\n%s", all)
	}
	missing, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"project":"No such project"}`))
	if err != nil || !strings.Contains(missing, "scoped work packages: 0 | overdue: 0 | due today: 0 | upcoming within 7 days: 0 | no due date: 0 | matched: 0 | showing: 0\n") || !strings.Contains(missing, `No work packages match bucket "all"`) {
		t.Fatalf("missing project scope: %v\n%s", err, missing)
	}
}

func TestDueToolClosedStatesExcludedFromBuckets(t *testing.T) {
	openprojectClearProxyEnv(t)
	items := []workPackage{
		dueTestItem(1, "open overdue", "/api/v3/projects/7", "Reading", "New", dueTestDay(-1)),
		dueTestItem(2, "done overdue", "/api/v3/projects/7", "Reading", "Done", dueTestDay(-1)),
		dueTestItem(3, "closed overdue", "/api/v3/projects/7", "Reading", "Closed", dueTestDay(-1)),
		dueTestItem(4, "open today", "/api/v3/projects/7", "Reading", "In progress", dueTestDay(0)),
		dueTestItem(5, "completed today", "/api/v3/projects/7", "Reading", "Completed", dueTestDay(0)),
		dueTestItem(6, "open upcoming", "/api/v3/projects/7", "Reading", "New", dueTestDay(2)),
		dueTestItem(7, "rejected upcoming", "/api/v3/projects/7", "Reading", "Rejected", dueTestDay(2)),
		dueTestItem(8, "cancelled upcoming", "/api/v3/projects/7", "Reading", "Cancelled", dueTestDay(2)),
		dueTestItem(9, "canceled upcoming", "/api/v3/projects/7", "Reading", "Canceled", dueTestDay(2)),
		dueTestItem(10, "closed undated", "/api/v3/projects/7", "Reading", "CLOSED", ""),
	}
	srv := newDueTestServer(t, map[int][]workPackage{1: items})
	a := srv.app(dueTestNow())
	out, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "work packages scanned: 10 | pages scanned: 1 | has more pages: no | scoped work packages: 10 | overdue: 1 | due today: 1 | upcoming within 7 days: 2 | no due date: 1 | matched: 10 | showing: 10\n"
	if !strings.Contains(out, want) {
		t.Fatalf("closed-state counts wrong, missing %q:\n%s", want, out)
	}
	if !strings.Contains(out, "- Work package #2: done overdue") || !strings.Contains(out, "| bucket: closed") {
		t.Fatalf("all bucket should list closed work packages with a closed label:\n%s", out)
	}
	bucketCases := []struct {
		args string
		ids  []string
	}{
		{`{"bucket":"overdue","pages":1}`, []string{"1"}},
		{`{"bucket":"today","pages":1}`, []string{"4"}},
		{`{"bucket":"upcoming","pages":1}`, []string{"4", "6"}},
	}
	for _, tc := range bucketCases {
		out, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		if got := dueOutputIDs(out); strings.Join(got, ",") != strings.Join(tc.ids, ",") {
			t.Fatalf("%s listed %v, want %v:\n%s", tc.args, got, tc.ids, out)
		}
		for _, closed := range []string{"2", "3", "5", "7", "8", "9"} {
			if strings.Contains(out, "- Work package #"+closed+":") {
				t.Fatalf("%s included closed work package %s:\n%s", tc.args, closed, out)
			}
		}
	}
}

func TestDueToolUTCClassificationSortingAndClock(t *testing.T) {
	openprojectClearProxyEnv(t)
	items := []workPackage{
		dueTestItem(9, "Z overdue", "/api/v3/projects/7", "Reading", "New", dueTestDay(-1)),
		dueTestItem(3, "B today", "/api/v3/projects/7", "Reading", "New", "2026-12-29T23:59:00Z"),
		dueTestItem(2, "A today", "/api/v3/projects/7", "Reading", "New", "2026-12-30T01:00:00+08:00"),
		dueTestItem(4, "Offset today", "/api/v3/projects/7", "Reading", "New", "2026-12-28T23:00:00-05:00"),
		dueTestItem(5, "Upcoming edge", "/api/v3/projects/7", "Reading", "New", "2027-01-05"),
		dueTestItem(6, "Later", "/api/v3/projects/7", "Reading", "New", "2027-01-06"),
		dueTestItem(7, "Undated B", "/api/v3/projects/7", "Reading", "New", ""),
		dueTestItem(8, "Undated A", "/api/v3/projects/7", "Reading", "New", "not-a-date"),
		dueTestItem(1, "Far future", "/api/v3/projects/7", "Reading", "New", "10000-01-01"),
		dueTestItem(10, "Invalid date", "/api/v3/projects/7", "Reading", "New", "2026-02-30"),
	}
	srv := newDueTestServer(t, map[int][]workPackage{1: items})
	a := srv.app(dueTestNow())
	out, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"bucket":"all"}`))
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{"9", "2", "3", "4", "5", "6", "1", "7", "8", "10"}
	if got := dueOutputIDs(out); strings.Join(got, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("sort order = %v, want %v:\n%s", got, wantOrder, out)
	}
	if !strings.Contains(out, "overdue: 1 | due today: 3 | upcoming within 7 days: 4 | no due date: 3 | matched: 10 | showing: 10\n") {
		t.Fatalf("UTC bucket counts wrong:\n%s", out)
	}
	if !strings.Contains(out, "- Work package #1: Far future\n  Project: Reading | type: Task | status: New | start: none | due: 10000-01-01 | bucket: later") {
		t.Fatalf("five-digit year classification wrong:\n%s", out)
	}
	if !strings.Contains(out, "- Work package #9: Z overdue\n  Project: Reading | type: Task | status: New | start: none | due: "+dueTestDay(-1)+" | bucket: overdue") {
		t.Fatalf("overdue block wrong:\n%s", out)
	}
	upcoming, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"bucket":"upcoming"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := dueOutputIDs(upcoming); strings.Join(got, ",") != "2,3,4,5" {
		t.Fatalf("upcoming bucket = %v", got)
	}
	today, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"bucket":"today"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := dueOutputIDs(today); strings.Join(got, ",") != "2,3,4" {
		t.Fatalf("today bucket = %v", got)
	}
	again, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{"bucket":"all"}`))
	if err != nil || again != out {
		t.Fatalf("due output is not deterministic: %v\n%s\n---\n%s", err, out, again)
	}
	zoneNow := func() time.Time { return time.Date(2026, 12, 29, 1, 0, 0, 0, time.FixedZone("SH", 8*3600)) }
	a2 := &app{now: zoneNow}
	got := a2.nowTime()
	if got.Location() != time.UTC || got.Format(time.RFC3339) != "2026-12-28T17:00:00Z" {
		t.Fatalf("nowTime = %v", got)
	}
}

func TestDueDateParsingExtendedYearsAndFormats(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"2026-11-30", "2026-11-30", true},
		{"2026-11-30T23:30:00-05:00", "2026-12-01", true},
		{"2026-11-30T01:00:00+08:00", "2026-11-29", true},
		{"2026-11-30T10:00:00.123Z", "2026-11-30", true},
		{"10000-01-01", "10000-01-01", true},
		{"10000-01-01T23:30:00-05:00", "10000-01-02", true},
		{"2026-02-30", "", false},
		{"10000-02-30", "", false},
		{"not-a-date", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := parseDueDateValue(tc.raw)
		if ok != tc.ok {
			t.Fatalf("parseDueDateValue(%q) ok=%v, want %v", tc.raw, ok, tc.ok)
		}
		if ok && got.Format(time.DateOnly) != tc.want {
			t.Fatalf("parseDueDateValue(%q) = %s, want %s", tc.raw, got.Format(time.DateOnly), tc.want)
		}
	}
}

func dueReportFullItem(id int64, subject, desc string, now time.Time) dueWorkPackage {
	item := dueTestItem(id, subject, "/api/v3/projects/7", "Reading", "New", now.UTC().Format(time.DateOnly))
	item.Description.Raw = desc
	return dueWorkPackageInfo(item)
}

func TestDueOutputCapReportsEmittedWholeWorkPackages(t *testing.T) {
	openprojectClearProxyEnv(t)
	now := dueTestNow()
	args := dueArgs{bucket: "all", days: 7, pages: 2, limit: 20}
	mk := func(id int64, subject, desc string) dueWorkPackage {
		return dueReportFullItem(id, subject, desc, now)
	}
	full := func(id int64) dueWorkPackage {
		return mk(id, strings.Repeat("字", 500), strings.Repeat("详", 500))
	}
	build := func(shown []dueWorkPackage, matched int) string {
		scan := dueScan{Items: shown, Pages: 1}
		counts := dueCounts{Scanned: len(shown), Scoped: len(shown), Today: len(shown), Upcoming: len(shown), Matched: matched, Shown: len(shown)}
		return formatDueReport(scan, args, shown, counts, now, "")
	}
	all := make([]dueWorkPackage, 0, 40)
	for i := int64(1); i <= 40; i++ {
		all = append(all, full(i))
	}
	out := build(all, len(all))
	if !strings.Contains(out, "(output cap reached)") {
		t.Fatalf("expected output cap notice:\n%s", out)
	}
	emitted := dueHeaderShowing(t, out)
	if emitted <= 0 || emitted >= len(all) {
		t.Fatalf("emitted = %d, want between 1 and %d", emitted, len(all)-1)
	}
	if got := strings.Count(out, "- Work package #"); got != emitted {
		t.Fatalf("listed work packages = %d, want emitted %d", got, emitted)
	}
	if got := strings.Count(out, "\n  Project: "); got != emitted {
		t.Fatalf("complete project lines = %d, want %d", got, emitted)
	}
	if got := strings.Count(out, "\n  Description: "); got != emitted {
		t.Fatalf("complete Description lines = %d, want %d", got, emitted)
	}
	if !strings.HasSuffix(out, fmt.Sprintf("Showing first %d of %d matched work packages; (output cap reached).\n", emitted, len(all))) {
		t.Fatalf("cap notice mismatch:\n%s", out)
	}
	if utf8.RuneCountInString(out) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
		t.Fatalf("cap output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(out), len(out))
	}

	var base, maxV = emitted, -1
	for v := 0; v <= 1000; v++ {
		titleLen := min(v, 500)
		descLen := v - titleLen
		subject := "V"
		if titleLen > 0 {
			subject = strings.Repeat("题", titleLen)
		}
		shown := make([]dueWorkPackage, 0, base+1)
		for i := 1; i <= base; i++ {
			shown = append(shown, full(int64(i)))
		}
		shown = append(shown, mk(int64(base+1), subject, strings.Repeat("详", descLen)))
		vout := build(shown, len(shown))
		if !strings.Contains(vout, "(output cap reached)") && strings.Count(vout, "- Work package #") == len(shown) && dueHeaderShowing(t, vout) == len(shown) {
			maxV = v
			continue
		}
		break
	}
	if maxV == 1000 {
		t.Fatalf("variable item range did not reach boundary")
	}
	if maxV < 0 {
		baseOut := build(all[:base], base)
		if strings.Contains(baseOut, "(output cap reached)") || dueHeaderShowing(t, baseOut) != base {
			t.Fatalf("base full items should fit without cap:\n%s", baseOut)
		}
		extraOut := build(all[:base+1], base+1)
		if !strings.Contains(extraOut, "(output cap reached)") || dueHeaderShowing(t, extraOut) != base {
			t.Fatalf("minimal extra item should trigger cap:\n%s", extraOut)
		}
		return
	}
	fitV := func(v int) string {
		titleLen := min(v, 500)
		descLen := v - titleLen
		subject := "V"
		if titleLen > 0 {
			subject = strings.Repeat("题", titleLen)
		}
		shown := make([]dueWorkPackage, 0, base+1)
		for i := 1; i <= base; i++ {
			shown = append(shown, full(int64(i)))
		}
		shown = append(shown, mk(int64(base+1), subject, strings.Repeat("详", descLen)))
		return build(shown, len(shown))
	}
	fits := fitV(maxV)
	if strings.Contains(fits, "(output cap reached)") || dueHeaderShowing(t, fits) != base+1 || strings.Count(fits, "- Work package #") != base+1 {
		t.Fatalf("boundary item at maxV should fit whole:\n%s", fits)
	}
	if utf8.RuneCountInString(fits) > maxDueOutputRunes || len(fits) > maxDueOutputBytes {
		t.Fatalf("boundary output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(fits), len(fits))
	}
	over := fitV(maxV + 1)
	if !strings.Contains(over, "(output cap reached)") || dueHeaderShowing(t, over) != base || strings.Count(over, "- Work package #") != base {
		t.Fatalf("one more rune should drop the whole item:\n%s", over)
	}
	if !strings.HasSuffix(over, fmt.Sprintf("Showing first %d of %d matched work packages; (output cap reached).\n", base, base+1)) {
		t.Fatalf("boundary cap notice wrong:\n%s", over)
	}
	if utf8.RuneCountInString(over) > maxDueOutputRunes || len(over) > maxDueOutputBytes {
		t.Fatalf("over-boundary output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(over), len(over))
	}

	bigShown := make([]dueWorkPackage, 0, 50)
	for i := int64(1); i <= 50; i++ {
		bigShown = append(bigShown, full(i))
	}
	scan := dueScan{Items: bigShown, Pages: 1}
	counts := dueCounts{Scanned: 50, Scoped: 50, Today: 50, Upcoming: 50, Matched: 60, Shown: 50}
	limited := formatDueReport(scan, args, bigShown, counts, now, "")
	limEmitted := dueHeaderShowing(t, limited)
	if limEmitted <= 0 || limEmitted >= 50 {
		t.Fatalf("limited emitted = %d", limEmitted)
	}
	if !strings.Contains(limited, "matched: 60 | showing: ") || !strings.HasSuffix(limited, fmt.Sprintf("Showing first %d of 60 matched work packages; (output cap reached).\n", limEmitted)) {
		t.Fatalf("limited cap notice wrong:\n%s", limited)
	}
	if utf8.RuneCountInString(limited) > maxDueOutputRunes || len(limited) > maxDueOutputBytes {
		t.Fatalf("limited output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(limited), len(limited))
	}
}

func TestDueLimitFootersAndSingleSourceFieldRedaction(t *testing.T) {
	openprojectClearProxyEnv(t)
	now := dueTestNow()
	args := dueArgs{bucket: "all", days: 7, pages: 2, limit: 1}
	items := []dueWorkPackage{
		dueWorkPackageInfo(dueTestItem(1, "First", "/api/v3/projects/7", "Reading", "New", dueTestDay(0))),
		dueWorkPackageInfo(dueTestItem(2, "Second", "/api/v3/projects/7", "Reading", "New", dueTestDay(0))),
		dueWorkPackageInfo(dueTestItem(3, "Third", "/api/v3/projects/7", "Reading", "New", dueTestDay(0))),
	}
	scan := dueScan{Items: items, Pages: 1}
	counts := dueCounts{Scanned: 3, Scoped: 3, Today: 3, Upcoming: 3, Matched: 3, Shown: 3}
	out := formatDueReport(scan, args, items[:1], counts, now, "")
	if !strings.HasSuffix(out, "Showing first 1 of 3 matched work packages; raise limit to see more.\n") {
		t.Fatalf("raise limit footer missing:\n%s", out)
	}

	args50 := args
	args50.limit = maxDueLimit
	small := make([]dueWorkPackage, 0, 50)
	for i := int64(1); i <= 50; i++ {
		small = append(small, dueWorkPackageInfo(dueTestItem(i, "Small", "/api/v3/projects/7", "Reading", "New", dueTestDay(0))))
	}
	scan50 := dueScan{Items: small, Pages: 1}
	counts50 := dueCounts{Scanned: 50, Scoped: 50, Today: 50, Upcoming: 50, Matched: 60, Shown: 50}
	out50 := formatDueReport(scan50, args50, small, counts50, now, "")
	if strings.Contains(out50, "(output cap reached)") {
		t.Fatalf("small items should not hit output cap:\n%s", out50)
	}
	if !strings.HasSuffix(out50, "Showing first 50 of 60 matched work packages; narrow project, bucket, or days to see more.\n") {
		t.Fatalf("limit 50 footer wrong:\n%s", out50)
	}
	if strings.Contains(out50, "raise limit") {
		t.Fatalf("limit 50 suggested raising limit:\n%s", out50)
	}

	token := "synthetic-token-abc123"
	redactedArgs := args
	redactedArgs.project = "project-" + token
	redactedItem := dueWorkPackageInfo(workPackage{
		ID:      7,
		Subject: "Name " + token + " Authorization: Bearer abc123456789",
		DueDate: dueTestDay(0),
	})
	redactedItem.item.Description.Raw = "Desc " + token + "\nSecond https://user:pass@openproject.example/x"
	redactedItem.item.Links.Project = link{Href: "/api/v3/projects/7", Title: "Reading " + token}
	redactedItem.item.Links.Type = link{Href: "/api/v3/types/1", Title: "Task " + token}
	redactedItem.item.Links.Status = link{Href: "/api/v3/statuses/1", Title: "to do " + token}
	redactedScan := dueScan{Items: []dueWorkPackage{redactedItem}, Pages: 1}
	redactedCounts := dueCounts{Scanned: 1, Scoped: 1, Today: 1, Upcoming: 1, Matched: 1, Shown: 1}
	redactedOut := formatDueReport(redactedScan, redactedArgs, []dueWorkPackage{redactedItem}, redactedCounts, now, token)
	for _, leaked := range []string{token, "abc123456789", "user:pass"} {
		if strings.Contains(redactedOut, leaked) {
			t.Fatalf("due report leaked %q:\n%s", leaked, redactedOut)
		}
	}
	for _, want := range []string{
		"project: project-[redacted]",
		"- Work package #7: Name [redacted] Authorization: [redacted]",
		"Project: Reading [redacted] | type: Task [redacted] | status: to do [redacted]",
		"Description: Desc [redacted] Second https://[redacted]@openproject.example/x",
	} {
		if !strings.Contains(redactedOut, want) {
			t.Fatalf("due report missing redacted field %q:\n%s", want, redactedOut)
		}
	}

	keywordItem := dueWorkPackageInfo(dueTestItem(11, "First redacted", "/api/v3/projects/7", "Reading", "New", dueTestDay(0)))
	keywordScan := dueScan{Items: []dueWorkPackage{keywordItem}, Pages: 1}
	keywordCounts := dueCounts{Scanned: 1, Scoped: 1, Today: 1, Upcoming: 1, Matched: 1, Shown: 1}
	keyword := formatDueReport(keywordScan, args, []dueWorkPackage{keywordItem}, keywordCounts, now, "redacted")
	if strings.Contains(keyword, "redacted") || !strings.Contains(keyword, "[removed]") {
		t.Fatalf("keyword secret marker wrong:\n%s", keyword)
	}
}

func TestDueToolErrorsRecordedAndRedacted(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "synthetic-token-abc123"

	t.Run("unauthorized", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), now: dueTestNow}
		if _, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{}`)); !errors.Is(err, errToken) {
			t.Fatalf("err = %v, want errToken", err)
		}
		if got := a.status()["state"]; got != "not_signed_in" {
			t.Fatalf("status state = %v", got)
		}
	})

	t.Run("rate limited", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), now: dueTestNow}
		if _, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{}`)); !errors.Is(err, errRateLimited) {
			t.Fatalf("err = %v, want errRateLimited", err)
		}
		if got := a.status()["state"]; got != "rate_limited" {
			t.Fatalf("status state = %v", got)
		}
	})

	t.Run("http 500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), now: dueTestNow}
		_, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{}`))
		if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("err = %v", err)
		}
		if got := a.status()["state"]; got != "error" {
			t.Fatalf("status state = %v", got)
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/hal+json")
			_, _ = w.Write([]byte(`{bad`))
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), now: dueTestNow}
		if _, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "invalid HAL JSON") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("transport error keeps chain and redacts", func(t *testing.T) {
		original := errors.New("dial http://user:secretpass@proxy.example failed token=" + token)
		c := newClient("https://openproject.example.com", token)
		c.http = &http.Client{Transport: dueRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, original
		})}
		a := &app{client: c, receipts: newWriteStore(""), now: dueTestNow}
		_, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(`{}`))
		if !errors.Is(err, errUnavailable) || !errors.Is(err, original) {
			t.Fatalf("error chain lost: %v", err)
		}
		for _, leaked := range []string{token, "secretpass", "user:secretpass"} {
			if strings.Contains(err.Error(), leaked) {
				t.Fatalf("due error leaked %q: %s", leaked, err)
			}
		}
		st := a.status()
		msg, _ := st["error"].(string)
		for _, leaked := range []string{token, "secretpass", "user:secretpass"} {
			if strings.Contains(msg, leaked) {
				t.Fatalf("status error leaked %q: %s", leaked, msg)
			}
		}
		if st["state"] != "error" {
			t.Fatalf("status state = %v", st)
		}
	})
}

type dueRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn dueRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestDueToolProjectUnicodeLengthBoundary(t *testing.T) {
	openprojectClearProxyEnv(t)
	cjk171 := strings.Repeat("字", 171)               // 513 bytes, schema-valid 171 characters
	cjk200 := strings.Repeat("字", 200)               // 600 bytes, schema-valid 200 characters
	fourByte200 := strings.Repeat("\U0001F600", 200) // 800 bytes, schema-valid 200 characters
	for _, value := range []string{cjk171, cjk200, fourByte200} {
		if err := validDueProjectValue(value); err != nil {
			t.Fatalf("schema-valid project of %d runes and %d bytes rejected: %v", utf8.RuneCountInString(value), len(value), err)
		}
		raw, err := json.Marshal(map[string]string{"project": value})
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > maxDueArgsBytes {
			t.Fatalf("request with %d runes is %d bytes, exceeds maxDueArgsBytes %d", utf8.RuneCountInString(value), len(raw), maxDueArgsBytes)
		}
		args, err := decodeDueArgs(raw)
		if err != nil || args.project != value {
			t.Fatalf("decodeDueArgs for %d runes: %v %+v", utf8.RuneCountInString(value), err, args)
		}
	}
	for _, value := range []string{strings.Repeat("字", 201), strings.Repeat("\U0001F600", 201)} {
		if err := validDueProjectValue(value); err == nil {
			t.Fatalf("project of %d runes was accepted", utf8.RuneCountInString(value))
		}
		if _, err := decodeDueArgs([]byte(`{"project":` + strconv.Quote(value) + `}`)); err == nil {
			t.Fatalf("decodeDueArgs accepted project of %d runes", utf8.RuneCountInString(value))
		}
	}

	for _, tc := range []struct {
		name   string
		title  string
		dueDay string
	}{
		{"171 rune CJK title", cjk171, dueTestDay(0)},
		{"200 rune CJK title", cjk200, dueTestDay(0)},
		{"200 rune four-byte Unicode title", fourByte200, dueTestDay(0)},
	} {
		item := dueTestItem(7, "Unicode project work package", "/api/v3/projects/7", tc.title, "New", tc.dueDay)
		srv := newDueTestServer(t, map[int][]workPackage{1: {item}})
		a := srv.app(dueTestNow())
		raw, err := json.Marshal(map[string]string{"project": tc.title})
		if err != nil {
			t.Fatal(err)
		}
		out, err := a.callTool(t.Context(), "openproject_due", raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !strings.Contains(out, "work packages scanned: 1 | pages scanned: 1 | has more pages: no | scoped work packages: 1 | overdue: 0 | due today: 1 | upcoming within 7 days: 1 | no due date: 0 | matched: 1 | showing: 1\n") {
			t.Fatalf("%s scoped counts wrong:\n%s", tc.name, out)
		}
		if got := dueOutputIDs(out); strings.Join(got, ",") != "7" {
			t.Fatalf("%s scoped ids = %v", tc.name, got)
		}
	}
	srv := newDueTestServer(t, map[int][]workPackage{1: nil})
	a := srv.app(dueTestNow())
	raw, _ := json.Marshal(map[string]string{"project": strings.Repeat("字", 201)})
	if _, err := a.callTool(t.Context(), "openproject_due", raw); err == nil {
		t.Fatal("201 rune project title was accepted")
	}
	if got := srv.requestCount(); got != 0 {
		t.Fatalf("201 rune project title reached the server %d times", got)
	}
}
