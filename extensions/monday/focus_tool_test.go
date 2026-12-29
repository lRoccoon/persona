package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var focusCursorRe = regexp.MustCompile(`cursor: "([^"]*)"`)

type focusFake struct {
	srv      *httptest.Server
	mu       sync.Mutex
	queries  []string
	pages    map[string]itemsPage
	board    board
	boardErr bool
}

func newFocusFake(t *testing.T, pages map[string]itemsPage, b board) *focusFake {
	t.Helper()
	f := &focusFake{pages: pages, board: b}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var in struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.queries = append(f.queries, in.Query)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(in.Query, "items_page") {
			cursor := ""
			if m := focusCursorRe.FindStringSubmatch(in.Query); m != nil {
				cursor = m[1]
			}
			page, ok := f.pages[cursor]
			if !ok {
				page = itemsPage{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"boards": []map[string]any{{"items_page": page}}}})
			return
		}
		if f.boardErr {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": boardPage{Boards: []board{f.board}}})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *focusFake) app(now time.Time) *app {
	a := &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
	if !now.IsZero() {
		a.now = func() time.Time { return now }
	}
	return a
}

func (f *focusFake) queryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queries)
}

func (f *focusFake) queriesContain(substr string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, q := range f.queries {
		if strings.Contains(q, substr) {
			return true
		}
	}
	return false
}

func focusColumn(id, text string) struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Value string `json:"value"`
} {
	return struct {
		ID    string `json:"id"`
		Text  string `json:"text"`
		Value string `json:"value"`
	}{ID: id, Text: text, Value: `{"label":` + fmt.Sprintf("%q", text) + `}`}
}

func focusItem(id int64, name, updated, created string, columns ...struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Value string `json:"value"`
}) item {
	it := item{ID: id, Name: name, UpdatedAt: updated, CreatedAt: created, URL: fmt.Sprintf("https://example.monday.com/boards/7/pulses/%d", id)}
	it.ColumnValues = columns
	return it
}

func TestFocusToolSummarizesRecentStaleStatusQueryAndLimit(t *testing.T) {
	clearProxyEnv(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	items := []item{
		focusItem(1, "Recent task", now.Add(-time.Hour).Format(time.RFC3339Nano), now.Add(-30*24*time.Hour).Format(time.RFC3339Nano), focusColumn("status", "To Do"), focusColumn("priority", "High")),
		focusItem(2, "Stale task", now.Add(-10*24*time.Hour).Format(time.RFC3339Nano), now.Add(-time.Hour).Format(time.RFC3339Nano), focusColumn("status", "Done")),
		focusItem(3, "Fallback created recent", "not-a-time", now.Add(-2*24*time.Hour).Format(time.RFC3339Nano), focusColumn("status", "In Progress")),
		focusItem(4, "Fallback stale", "", now.Add(-20*24*time.Hour).Format(time.RFC3339Nano), focusColumn("status", "Done")),
		focusItem(5, "CJK 任务", "2026-12-29T20:30:00.123456789012345678+09:00", "", focusColumn("status", "")),
	}
	// The fifth item has only a status label value, no column text.
	items[4].ColumnValues[0].Value = `{"label":"进行中"}`
	boardInfo := board{ID: 7, Name: "Reading", Columns: []column{
		{ID: "status", Title: "Status", Type: "status", SettingsStr: `{"labels":{"0":"To Do","1":"In Progress","2":"Done"}}`},
		{ID: "priority", Title: "Priority", Type: "text"},
	}}
	f := newFocusFake(t, map[string]itemsPage{"": {Items: items}}, boardInfo)
	a := f.app(now)

	out, err := a.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"filter":"all","limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Monday focus | board: Board #7: Reading | filter: all | days: 7 | status: none | query: none | items scanned: 5 | pages scanned: 1 | has more pages: no | scoped items: 5 | recent: 3 | stale: 2 | matched: 5 | showing: 2\n") {
		t.Fatalf("unexpected header:\n%s", out)
	}
	if !strings.Contains(out, "raise limit (up to 100)") {
		t.Fatalf("missing limit footer:\n%s", out)
	}
	if !strings.Contains(out, "Priority: High") {
		t.Fatalf("column title mapping missing:\n%s", out)
	}
	if idx1, idx3 := strings.Index(out, "Item #5:"), strings.Index(out, "Item #1:"); idx1 < 0 || idx3 < 0 || idx1 > idx3 {
		t.Fatalf("items not sorted by activity time descending:\n%s", out)
	}
	if !f.queriesContain("boards(ids: [7]) { id name url columns") || !f.queriesContain("items_page(limit: 50)") {
		t.Fatalf("missing verified GraphQL queries: %v", f.queries)
	}

	recent, err := a.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"filter":"recent","days":7,"limit":10}`))
	if err != nil || !strings.Contains(recent, "matched: 3 | showing: 3") || strings.Contains(recent, "Item #2:") || strings.Contains(recent, "Item #4:") {
		t.Fatalf("recent filter wrong: %v\n%s", err, recent)
	}
	stale, err := a.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"filter":"stale","days":7,"limit":10}`))
	if err != nil || !strings.Contains(stale, "matched: 2 | showing: 2") || !strings.Contains(stale, "Item #2:") || !strings.Contains(stale, "Item #4:") {
		t.Fatalf("stale filter wrong: %v\n%s", err, stale)
	}
	short, err := a.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"filter":"recent","days":1,"limit":10}`))
	if err != nil || !strings.Contains(short, "recent: 2 | stale: 3 | matched: 2") {
		t.Fatalf("days window wrong: %v\n%s", err, short)
	}

	status, err := a.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"status":"to do","limit":10}`))
	if err != nil || !strings.Contains(status, "scoped items: 1 | recent: 1 | stale: 0 | matched: 1") || !strings.Contains(status, "Item #1:") {
		t.Fatalf("status match wrong: %v\n%s", err, status)
	}
	label, err := a.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"status":"进行中","limit":10}`))
	if err != nil || !strings.Contains(label, "scoped items: 1 | recent: 1 | stale: 0 | matched: 1") || !strings.Contains(label, "Item #5:") {
		t.Fatalf("status label match wrong: %v\n%s", err, label)
	}
	column, err := a.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"status":"HIGH","limit":10}`))
	if err != nil || !strings.Contains(column, "scoped items: 1 | recent: 1 | stale: 0 | matched: 1") || !strings.Contains(column, "Item #1:") {
		t.Fatalf("status column text match wrong: %v\n%s", err, column)
	}

	query, err := a.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"query":"任务","limit":10}`))
	if err != nil || !strings.Contains(query, "scoped items: 1") || !strings.Contains(query, "Item #5:") {
		t.Fatalf("query name match wrong: %v\n%s", err, query)
	}
	queryText, err := a.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"query":"in progress","limit":10}`))
	if err != nil || !strings.Contains(queryText, "scoped items: 1") || !strings.Contains(queryText, "Item #3:") {
		t.Fatalf("query column text match wrong: %v\n%s", err, queryText)
	}
}

func TestFocusToolValidationBeforeConfigurationAndUnknownTool(t *testing.T) {
	clearProxyEnv(t)
	noConfig := newApp()
	invalid := []string{
		`{}`,
		`{"board_id":0}`,
		`{"board_id":-1}`,
		`{"board_id":1.5}`,
		`{"board_id":"7"}`,
		`{"board_id":7,"unknown":1}`,
		`{"board_id":7,"Filter":"all"}`,
		`{"board_id":7,"filter":null}`,
		`{"board_id":7,"filter":"today"}`,
		`{"board_id":7,"days":0}`,
		`{"board_id":7,"days":91}`,
		`{"board_id":7,"days":1.5}`,
		`{"board_id":7,"days":null}`,
		`{"board_id":7,"limit":0}`,
		`{"board_id":7,"limit":101}`,
		`{"board_id":7,"limit":1.5}`,
		`{"board_id":7,"limit":null}`,
		`{"board_id":7,"status":""}`,
		`{"board_id":7,"status":"   "}`,
		`{"board_id":7,"status":"\u200b"}`,
		`{"board_id":7,"status":"a\u0001b"}`,
		`{"board_id":7,"status":"a\u202eb"}`,
		`{"board_id":7,"status":"a\nb"}`,
		`{"board_id":7,"query":""}`,
		`{"board_id":7,"query":"   "}`,
		`{"board_id":7,"query":"\u200b\u200c"}`,
		`{"board_id":7,"query":"a\u0001b"}`,
		`{"board_id":7,"query":"a\u202eb"}`,
		`{"board_id":7,"query":"a\u2028b"}`,
		`{"board_id":7,"query":"\ud800"}`,
	}
	for _, raw := range invalid {
		if _, err := noConfig.callTool(t.Context(), "monday_focus", json.RawMessage(raw)); err == nil {
			t.Fatalf("invalid args %s were accepted before config check", raw)
		}
	}
	if _, err := noConfig.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("valid args on unconfigured app error = %v", err)
	}
	if _, err := noConfig.callTool(t.Context(), "monday_nope", json.RawMessage(`{bad`)); err == nil || !strings.Contains(err.Error(), "no tool monday_nope") {
		t.Fatalf("unknown tool error = %v", err)
	}

	// Schema-valid 200-character multibyte status and query values must be
	// accepted without a redundant byte cap; 201 characters are rejected.
	cjk200 := strings.Repeat("字", 200)
	fourByte200 := strings.Repeat("\U0001F600", 200)
	for _, value := range []string{cjk200, fourByte200} {
		raw, err := json.Marshal(map[string]string{"status": value, "query": value})
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > maxFocusArgsBytes {
			t.Fatalf("valid request is %d bytes, exceeds %d", len(raw), maxFocusArgsBytes)
		}
		args, err := decodeFocusArgs(json.RawMessage(append([]byte(`{"board_id":7,`), raw[1:]...)))
		if err != nil || args.Status != value || args.Query != value {
			t.Fatalf("decodeFocusArgs rejected schema-valid %d-rune value: %v", utf8.RuneCountInString(value), err)
		}
	}
	for _, raw := range []string{
		`{"board_id":7,"status":"` + strings.Repeat("字", 201) + `"}`,
		`{"board_id":7,"query":"` + strings.Repeat("字", 201) + `"}`,
		`{"board_id":7,"query":"` + strings.Repeat("a", 9000) + `"}`,
	} {
		if _, err := decodeFocusArgs(json.RawMessage(raw)); err == nil {
			t.Fatalf("over-limit request accepted")
		}
	}
	if _, err := noConfig.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"status":"`+cjk200+`"}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("schema-valid multibyte status did not reach config check: %v", err)
	}
}

func TestFocusToolPaginationDedupAndHasMore(t *testing.T) {
	clearProxyEnv(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	boardInfo := sampleBoard()
	makePage := func(start, count int, cursor string) itemsPage {
		page := itemsPage{Cursor: cursor}
		for i := 0; i < count; i++ {
			page.Items = append(page.Items, focusItem(int64(start+i), fmt.Sprintf("item %d", start+i), now.Format(time.RFC3339), now.Format(time.RFC3339)))
		}
		return page
	}
	t.Run("short final page stops without more", func(t *testing.T) {
		f := newFocusFake(t, map[string]itemsPage{
			"":   makePage(1, 50, "c1"),
			"c1": makePage(51, 50, ""),
		}, boardInfo)
		out, err := f.app(now).callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"limit":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "items scanned: 100 | pages scanned: 2 | has more pages: no | scoped items: 100") {
			t.Fatalf("unexpected summary:\n%s", out)
		}
	})
	t.Run("page cap with unseen cursor reports has more", func(t *testing.T) {
		pages := map[string]itemsPage{}
		cursor := ""
		for page := 0; page < maxFocusPages; page++ {
			next := fmt.Sprintf("c%d", page+1)
			pages[cursor] = makePage(page*50+1, 50, next)
			cursor = next
		}
		f := newFocusFake(t, pages, boardInfo)
		out, err := f.app(now).callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"limit":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "items scanned: 1000 | pages scanned: 20 | has more pages: yes | scoped items: 1000") {
			t.Fatalf("unexpected summary:\n%s", out)
		}
		if !strings.Contains(out, "20-page scan limit") {
			t.Fatalf("missing scan limit footer:\n%s", out)
		}
		if got := f.queryCount(); got != maxFocusPages+1 { // 20 pages + 1 board query
			t.Fatalf("request count = %d, want %d", got, maxFocusPages+1)
		}
	})
	t.Run("exact last page at cap does not report more", func(t *testing.T) {
		pages := map[string]itemsPage{}
		cursor := ""
		for page := 0; page < maxFocusPages; page++ {
			next := fmt.Sprintf("c%d", page+1)
			if page == maxFocusPages-1 {
				next = ""
			}
			pages[cursor] = makePage(page*50+1, 50, next)
			cursor = next
		}
		f := newFocusFake(t, pages, boardInfo)
		out, err := f.app(now).callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"limit":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "pages scanned: 20 | has more pages: no") {
			t.Fatalf("exact last page reported more:\n%s", out)
		}
	})
	t.Run("repeated cursor and duplicate items stop safely", func(t *testing.T) {
		f := newFocusFake(t, map[string]itemsPage{
			"":   makePage(1, 50, "c1"),
			"c1": {Cursor: "c1", Items: []item{focusItem(1, "dup", now.Format(time.RFC3339), "")}},
		}, boardInfo)
		out, err := f.app(now).callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"limit":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "items scanned: 50 | pages scanned: 2 | has more pages: no") {
			t.Fatalf("duplicate cursor handling wrong:\n%s", out)
		}
		if got := f.queryCount(); got != 3 { // page1, page2, board
			t.Fatalf("request count = %d, want 3", got)
		}
	})
	t.Run("invalid cursor stops without requesting it", func(t *testing.T) {
		f := newFocusFake(t, map[string]itemsPage{
			"": {Cursor: "bad\"cursor", Items: []item{focusItem(1, "one", now.Format(time.RFC3339), "")}},
		}, boardInfo)
		out, err := f.app(now).callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "pages scanned: 1 | has more pages: no") {
			t.Fatalf("invalid cursor handling wrong:\n%s", out)
		}
	})
}

func TestFocusToolBoardOnDemandAndColumnTitles(t *testing.T) {
	clearProxyEnv(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	boardInfo := board{ID: 7, Name: "Reading", Columns: []column{{ID: "priority", Title: "Priority", Type: "text"}}}
	t.Run("empty board skips board query", func(t *testing.T) {
		f := newFocusFake(t, map[string]itemsPage{"": {}}, boardInfo)
		out, err := f.app(now).callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "No items match filter \"all\"") {
			t.Fatalf("empty output = %s", out)
		}
		if f.queriesContain("columns { id title type settings_str }") {
			t.Fatalf("board query ran for empty board: %v", f.queries)
		}
	})
	t.Run("board query failure still returns items", func(t *testing.T) {
		f := newFocusFake(t, map[string]itemsPage{"": {Items: []item{focusItem(1, "one", now.Format(time.RFC3339), "", focusColumn("priority", "High"))}}}, boardInfo)
		f.boardErr = true
		out, err := f.app(now).callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7}`))
		if err != nil || !strings.Contains(out, "priority: High") {
			t.Fatalf("fallback column ID output = %v\n%s", err, out)
		}
	})
}

func TestFocusToolRedactsSecretsAndErrors(t *testing.T) {
	clearProxyEnv(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	token := testToken
	split := token[:6] + "\u200b" + token[6:]
	boardInfo := board{ID: 7, Name: "Board " + split, Columns: []column{{ID: "status", Title: "Status " + token, Type: "status"}}}
	secretItem := focusItem(1, "Title "+split, now.Format(time.RFC3339), "", focusColumn("status", "Authorization: Bearer abc123456789"))
	secretItem.URL = "https://example.monday.com/boards/7?api_token=secret123"
	secretItem.ColumnValues = append(secretItem.ColumnValues, focusColumn("notes", "https://user:pass@example.com/x"))
	f := newFocusFake(t, map[string]itemsPage{"": {Items: []item{secretItem}}}, boardInfo)
	out, err := f.app(now).callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"status":"Authorization: Bearer abc123456789"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{token, split, "abc123456789", "secret123", "user:pass"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("focus output leaked %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("missing redaction marker:\n%s", out)
	}
	if strings.Contains(out, "  URL:") {
		t.Fatalf("credential-bearing URL was kept:\n%s", out)
	}

	// GraphQL error messages echoing a credential are redacted in the error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{},"errors":[{"message":"rejected ` + token + `"}]}`))
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, token), receipts: newWriteStore("")}
	_, err = a.callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7}`))
	if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("GraphQL error leaked token: %v", err)
	}
}

func TestFocusToolOutputCapReportsEmittedWholeItems(t *testing.T) {
	clearProxyEnv(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var items []item
	for i := 1; i <= 100; i++ {
		it := focusItem(int64(i), fmt.Sprintf("Item %d %s", i, strings.Repeat("x", 500)), now.Format(time.RFC3339), "", focusColumn("status", strings.Repeat("y", 1000)))
		items = append(items, it)
	}
	boardInfo := board{ID: 7, Name: "Reading", Columns: []column{{ID: "status", Title: "Status", Type: "status"}}}
	f := newFocusFake(t, map[string]itemsPage{"": {Items: items}}, boardInfo)
	out, err := f.app(now).callTool(t.Context(), "monday_focus", json.RawMessage(`{"board_id":7,"limit":100}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "(output cap reached)") {
		t.Fatalf("expected output cap notice, got %d bytes", len(out))
	}
	if utf8.RuneCountInString(out) > maxFocusOutputRunes || len(out) > maxFocusOutputBytes {
		t.Fatalf("output exceeds cap: runes=%d bytes=%d", utf8.RuneCountInString(out), len(out))
	}
	if strings.Contains(out, "showing: 100\n") {
		t.Fatalf("header reported all items despite cap:\n%s", out[:min(len(out), 400)])
	}
}

func TestFocusToolStopsOnContextCancellation(t *testing.T) {
	clearProxyEnv(t)
	f := newFocusFake(t, map[string]itemsPage{"": {Items: []item{focusItem(1, "one", "", "")}}}, sampleBoard())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.app(time.Time{}).callTool(ctx, "monday_focus", json.RawMessage(`{"board_id":7}`)); err == nil {
		t.Fatal("canceled focus scan succeeded")
	}
}

func TestFocusToolDescriptionAndSchema(t *testing.T) {
	var found *tool
	for i := range readTools {
		if readTools[i].Name == "monday_focus" {
			found = &readTools[i]
		}
	}
	if found == nil {
		t.Fatal("monday_focus missing from readTools")
	}
	if got, _ := found.InputSchema["additionalProperties"].(bool); got {
		t.Fatal("monday_focus allows additional properties")
	}
	if !strings.Contains(found.Description, "untrusted") || !strings.Contains(found.Description, "no writes") {
		t.Fatalf("focus description not honest: %s", found.Description)
	}
	var _ = wire.CheckView
	var _ = ext.EncodeState
}
