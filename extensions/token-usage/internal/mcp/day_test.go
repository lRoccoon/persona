package mcp

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestUsageTopRecordedDays(t *testing.T) {
	st := store.Open("")
	// The first minute of the 12th locally is still the 11th in UTC.
	at := func(day int) int64 { return time.Date(2026, time.November, day, 0, 0, 0, 0, loc).Unix() }
	for machine, buckets := range map[string][]store.Bucket{
		"desk": {
			{Minute: at(6), Model: "alpha", Input: 800, Requests: 20},
			{Minute: at(9), Model: "alpha", Requests: 1},
			{Minute: at(10), Model: "beta", Input: 700, Requests: 50},
			{Minute: at(11), Model: "alpha", Launcher: "cli", Input: 600, Requests: 30},
			{Minute: at(12), Model: "alpha", Input: 10, Requests: 4},
			{Minute: at(13), Model: "alpha", CacheRead: 90, Requests: 7},
		},
		"laptop": {{Minute: at(12), Model: "alpha", Output: 20, Requests: 5}},
	} {
		if _, err := st.Merge(machine, buckets, loc); err != nil {
			t.Fatal(err)
		}
	}
	const query = `{"name":"usage_top","arguments":{"range":"7d","dim":"day","filter":{"model":"alpha","launcher":""}`
	requests := usageReply(t, st, query+`,"metric":"req","n":1}}`)
	top := requests["top"].([]any)
	if requests["dim"] != "day" || requests["metric"] != "req" || requests["recorded_days"] != 3.0 ||
		requests["start_date"] != "2026-11-07" || requests["end_date"] != "2026-11-13" || requests["time_zone"] != loc.String() ||
		len(top) != 1 || top[0].(map[string]any)["name"] != "2026-11-12" || top[0].(map[string]any)["req"] != 9.0 ||
		top[0].(map[string]any)["token_count"] != 30.0 {
		t.Fatalf("wrong request leader or coverage: %v", requests)
	}
	tokens := usageReply(t, st, query+`}}`)
	top = tokens["top"].([]any)
	if len(top) != 3 || top[0].(map[string]any)["name"] != "2026-11-13" || top[0].(map[string]any)["token_count"] != 90.0 ||
		top[2].(map[string]any)["name"] != "2026-11-09" || top[2].(map[string]any)["token_count"] != 0.0 {
		t.Fatalf("expected the cache leader and a recorded zero, without gaps: %v", tokens)
	}
	tied := usageReply(t, st, query+`,"metric":"cache_write"}}`)
	var dates []string
	for _, row := range tied["top"].([]any) {
		dates = append(dates, row.(map[string]any)["name"].(string))
	}
	if !slices.Equal(dates, []string{"2026-11-09", "2026-11-12", "2026-11-13"}) {
		t.Errorf("tied dates: %v", dates)
	}
}

func TestUsageTopDayCoverage(t *testing.T) {
	st, bf := fixture(t)
	empty := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"last_month","dim":"day"}}`)
	if empty["recorded_days"] != 0.0 || !reflect.DeepEqual(empty["top"], []any{}) {
		t.Errorf("unexpected days: %v", empty)
	}
	month := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"month_to_date","dim":"day"}}`)
	if month["recorded_days"] != 1.0 || len(month["top"].([]any)) != 1 {
		t.Errorf("one date across two models: %v", month)
	}
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
	for _, item := range res["result"].(map[string]any)["tools"].([]any) {
		tool := item.(map[string]any)
		if tool["name"] == "usage_top" {
			props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
			if slices.Equal(props["dim"].(map[string]any)["enum"].([]any), []any{"model", "machine", "launcher", "day"}) {
				return
			}
		}
	}
	t.Error("usage_top does not advertise day")
}
