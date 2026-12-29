package mcp

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

var loc = time.FixedZone("UTC+8", 8*3600)

func nowAt() time.Time {
	t, _ := time.ParseInLocation("2006-01-02 15", "2026-11-13 12", loc)
	return t
}

func fixture(t *testing.T) (*store.Store, *budget.File) {
	t.Helper()
	st := store.Open("")
	at := func(hour int) int64 { return nowAt().Add(time.Duration(hour-12) * time.Hour).Unix() }
	if _, err := st.Merge("m-a", []store.Bucket{
		{Minute: at(9), Model: "alpha", Launcher: "cli", Input: 1000, Requests: 1},
		{Minute: at(10), Model: "beta", Input: 300, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	return st, budget.Open("")
}

// call runs one request through a fresh server and returns the decoded answer.
func call(t *testing.T, st *store.Store, bf *budget.File, line string) map[string]any {
	t.Helper()
	var out strings.Builder
	err := Serve(context.Background(), strings.NewReader(line), &out, st, bf, loc, nowAt)
	if err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out.String()), &res); err != nil {
		t.Fatalf("answer %q: %v", out.String(), err)
	}
	return res
}

func toolText(t *testing.T, res map[string]any) string {
	t.Helper()
	result, _ := res["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("no content in %+v", res)
	}
	first, _ := content[0].(map[string]any)
	return first["text"].(string)
}

func TestSummaryAndTop(t *testing.T) {
	st, bf := fixture(t)
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"usage_summary","arguments":{"range":"today"}}}`+"\n")
	text := toolText(t, res)
	if !strings.Contains(text, "\"in\":1300") && !strings.Contains(text, "1300") {
		t.Fatalf("summary does not total 1300: %s", text)
	}

	res = call(t, st, bf, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"usage_top","arguments":{"range":"today","dim":"model","n":1}}}`+"\n")
	text = toolText(t, res)
	if !strings.Contains(text, "alpha") || strings.Contains(text, "beta") {
		t.Fatalf("top 1 should be alpha only: %s", text)
	}
}

func TestBudgetToolsRoundTrip(t *testing.T) {
	st, bf := fixture(t)
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_set","arguments":{"model":"alpha","span":"day","limit":10000}}}`+"\n")
	if strings.Contains(toolText(t, res), "true") && res["result"].(map[string]any)["isError"] == true {
		t.Fatalf("set failed: %s", toolText(t, res))
	}
	res = call(t, st, bf, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	if !strings.Contains(toolText(t, res), "alpha") {
		t.Fatalf("status lost the budget: %s", toolText(t, res))
	}
	_ = call(t, st, bf, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"budget_delete","arguments":{"model":"alpha","span":"day"}}}`+"\n")
	res = call(t, st, bf, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	if strings.Contains(toolText(t, res), "alpha") {
		t.Fatalf("the budget survived deletion: %s", toolText(t, res))
	}
}

func TestBudgetDeleteReportsOnlyActualRemovals(t *testing.T) {
	st, bf := fixture(t)
	for _, model := range []string{"alpha", ""} {
		if err := bf.Set(budget.Budget{Span: budget.Daily, Model: model, Limit: 1000}); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		args string
		want bool
	}{
		{`{"span":"week","model":"alpha"}`, false},
		{`{"span":"day","model":"beta"}`, false},
		{`{"span":"day","model":"alpha"}`, true},
		{`{"span":"day","model":"alpha"}`, false},
		{`{"span":"day"}`, true},
	} {
		res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_delete","arguments":`+step.args+`}}`+"\n")
		result := res["result"].(map[string]any)
		fields, _ := result["structuredContent"].(map[string]any)
		var text map[string]any
		if json.Unmarshal([]byte(toolText(t, res)), &text) != nil || text["deleted"] != step.want || fields["deleted"] != step.want {
			t.Errorf("delete %s: want deleted=%t, got %v", step.args, step.want, result)
		}
	}
	if left, err := bf.List(); err != nil || len(left) != 0 {
		t.Fatalf("remaining budgets: %v, %v", left, err)
	}
}

func TestBudgetDeleteRejectsInvalidSpan(t *testing.T) {
	st, bf := fixture(t)
	for _, args := range []string{`{}`, `{"span":"month"}`} {
		res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_delete","arguments":`+args+`}}`+"\n")
		if res["result"].(map[string]any)["isError"] != true || toolText(t, res) != budget.ErrInvalidSpan.Error() {
			t.Errorf("delete %s: want a span error, got %v", args, res)
		}
	}
}

func TestReadToolsDoNotWrite(t *testing.T) {
	var reads, writes []string
	for _, tool := range Tools() {
		if tool.Read {
			reads = append(reads, tool.Name)
		} else {
			writes = append(writes, tool.Name)
		}
	}
	if strings.Join(reads, ",") != "usage_summary,usage_top,usage_changes,budget_status" {
		t.Fatalf("read tools %v", reads)
	}
	if strings.Join(writes, ",") != "budget_set,budget_delete" {
		t.Fatalf("write tools %v", writes)
	}
}

func TestUnknownToolIsAnError(t *testing.T) {
	st, bf := fixture(t)
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nope","arguments":{}}}`+"\n")
	result := res["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("an unknown tool was not an error: %+v", result)
	}
}

func TestInvalidBudgetScopeLeavesEveryLimitIntact(t *testing.T) {
	st, bf := fixture(t)
	want := []budget.Budget{
		{Span: budget.Daily, Limit: 1000},
		{Span: budget.Daily, Model: "alpha", Limit: 300},
	}
	for _, b := range want {
		if err := bf.Set(b); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"budget_set", "budget_delete"} {
		for _, scope := range []string{`"model_name":"alpha"`, `"Model":"alpha"`, `"model":null`} {
			args := `"span":"day",` + scope
			if tool == "budget_set" {
				args += `,"limit":10`
			}
			res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":{`+args+`}}}`+"\n")
			if res["result"].(map[string]any)["isError"] != true {
				t.Errorf("%s accepted %s: %v", tool, args, res)
			}
			if got, err := bf.List(); err != nil || !slices.Equal(got, want) {
				t.Fatalf("%s with %s left budgets %v, want %v (err %v)", tool, args, got, want, err)
			}
		}
	}
}

func TestReadToolsRejectUnsupportedFilters(t *testing.T) {
	st, bf := fixture(t)
	for _, params := range []string{
		`{"name":"usage_summary","arguments":{"range":"today","model":"alpha"}}`,
		`{"name":"usage_top","arguments":{"range":"today","dim":"model","machine":"m-a"}}`,
		`{"name":"budget_status","arguments":{"model":"alpha"}}`,
		`{"name":"budget_status","arguments":null}`,
	} {
		res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+params+"}\n")
		if res["result"].(map[string]any)["isError"] != true {
			t.Errorf("accepted %s: %v", params, res)
		}
	}
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status"}}`+"\n")
	if !strings.Contains(toolText(t, res), `"budgets":[]`) {
		t.Fatalf("budget_status without arguments: %v", res)
	}
}

func TestUsageOptionsOnlyDefaultWhenOmitted(t *testing.T) {
	st, bf := fixture(t)
	for _, tc := range []struct {
		tool, args string
		fail       bool
	}{
		{"usage_summary", `"group_by":""`, true},
		{"usage_summary", `"group_by":null`, true},
		{"usage_summary", `"group_by":"day"`, false},
		{"usage_top", `"dim":"model","n":0`, true},
		{"usage_top", `"dim":"day"`, false},
		{"usage_top", `"dim":"hour"`, true},
		{"usage_top", `"dim":""`, true},
		{"usage_top", `"dim":"model","n":-1`, true},
		{"usage_top", `"dim":"model","n":51`, true},
		{"usage_top", `"dim":"model","n":null`, true},
		{"usage_top", `"dim":"model","n":50`, false},
		{"usage_top", `"dim":"model"`, false},
	} {
		res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tc.tool+`","arguments":{"range":"today",`+tc.args+`}}}`+"\n")
		if failed := res["result"].(map[string]any)["isError"] == true; failed != tc.fail {
			t.Errorf("%s with %s: %v", tc.tool, tc.args, res)
		}
	}
}

func TestBudgetStatusBalances(t *testing.T) {
	st, bf := fixture(t)
	for _, b := range []budget.Budget{
		{Span: budget.Daily, Limit: 1200},
		{Span: budget.Weekly, Model: "alpha", Limit: 1500},
		{Span: budget.Daily, Model: "beta", Limit: 300},
	} {
		if err := bf.Set(b); err != nil {
			t.Fatal(err)
		}
	}
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	report := res["result"].(map[string]any)["structuredContent"].(map[string]any)
	var decoded map[string]any
	if json.Unmarshal([]byte(toolText(t, res)), &decoded) != nil || !reflect.DeepEqual(decoded, report) {
		t.Fatalf("budget representations disagree: %v", res)
	}
	rows := report["budgets"].([]any)
	if report["time_zone"] != loc.String() || len(rows) != 3 {
		t.Fatalf("missing reporting zone or budgets: %v", report)
	}
	for i, want := range []struct {
		used, remaining, over float64
		reset                 string
	}{{1300, 0, 100, "2026-11-14"}, {1000, 500, 0, "2026-11-16"}, {300, 0, 0, "2026-11-14"}} {
		r := rows[i].(map[string]any)
		if r["used"] != want.used || r["remaining"] != want.remaining || r["over_by"] != want.over ||
			r["resets_on"] != want.reset || r["ratio"] == nil || r["budget"] == nil {
			t.Errorf("row %d: %v, want %+v", i, r, want)
		}
	}
}
