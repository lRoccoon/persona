package conversationhistory

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
)

// The chat search index's list (#24999): the live list, then every machine's assistant history (no window) that is not
// in it and passes the deletion and visibility checks, the index's own rule in place of the extension's. The history
// is read again only after CacheRefresh, and a machine whose read fails keeps the rows it had.
func TestCacheMergesTheWholeHistoryAndRereadsItRarely(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	live := []proto.Session{{SessionID: "recent", MachineID: "m1", Title: "Live title", UpdatedAt: now.Add(-time.Hour)}}
	rows := []sessionhistory.Row{
		testRow("recent", now.Add(-time.Hour), func(r *sessionhistory.Row) { r.Session.Title = "Disk title" }),
		testRow("old", now.Add(-30*24*time.Hour), nil),
		testRow("deleted", now.Add(-30*24*time.Hour), nil),
		testRow("health", now.Add(-30*24*time.Hour), nil),
	}
	calls, fail := 0, false
	call := func(_ context.Context, machine, method string, params, out any) error {
		if method != "sessions.history" || machine != "m1" || params.(map[string]any)["assistant"] != true {
			t.Fatalf("unexpected call %s %s %v", machine, method, params)
		}
		if p := params.(map[string]any); p["since"] != (time.Time{}).UTC().Format(time.RFC3339Nano) {
			t.Fatalf("the history is read with no window: since %v", p["since"])
		}
		calls++
		if fail {
			return errors.New("offline")
		}
		ans := out.(*sessionhistory.Answer)
		ans.Rows, ans.Complete = rows, true
		return nil
	}
	clock := now
	o := NewOptions(true, []string{"m1"}, func(m string) string { return m }, call, func() time.Time { return clock }).Ledgers(
		nil, func(context.Context, proto.Session) bool { return true }, // the extension's rule hides everything: Keep replaces it
		nil, func(_ context.Context, _, id string) bool { return id == "deleted" },
	).Keep(func(_ context.Context, c proto.Session) bool { return c.SessionID != "health" })
	ids := func(list []proto.Session) []string {
		var out []string
		for _, c := range list {
			out = append(out, c.MachineID+"/"+c.SessionID)
		}
		return out
	}
	var c Cache
	got := c.Sessions(context.Background(), o, live)
	if want := []string{"m1/recent", "m1/old"}; !slices.Equal(ids(got), want) || got[0].Title != "Live title" {
		t.Fatalf("merged: %v (first %q), want %v with the live row first", ids(got), got[0].Title, want)
	}
	clock = now.Add(CacheRefresh - time.Second)
	c.Sessions(context.Background(), o, live)
	if calls != 1 {
		t.Fatalf("the history was read %d times within CacheRefresh, want once", calls)
	}
	clock, fail = now.Add(CacheRefresh), true
	if got := c.Sessions(context.Background(), o, live); calls != 2 || !slices.Equal(ids(got), []string{"m1/recent", "m1/old"}) {
		t.Fatalf("after CacheRefresh with the machine offline: %d calls, %v (want its rows kept)", calls, ids(got))
	}
	if got := c.Sessions(context.Background(), o, nil); !slices.Equal(ids(got), []string{"m1/recent", "m1/old"}) {
		t.Fatalf("with an empty live list the history still answers: %v", ids(got))
	}
}
