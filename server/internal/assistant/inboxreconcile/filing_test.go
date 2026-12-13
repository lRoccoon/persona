package inboxreconcile_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/modapi"
)

// bulkItems is a bulk request's items array of n listed ids with their versions.
func bulkItems(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf(`{"id":"mail:acc1:%08d","version":"0123456789ab"}`, i)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// A section of thousands is one request (#31188): neither /done nor /bulk caps how many items it names; only a body
// over 8 MiB is refused, 413 with bulk_limit's words.
func TestDecodeBulkTakesThousandsAndBoundsTheBody(t *testing.T) {
	type decode func(http.ResponseWriter, *http.Request) (int, bool)
	done := func(w http.ResponseWriter, r *http.Request) (int, bool) {
		_, targets, ok := inboxreconcile.DecodeBulkDone(w, r)
		return len(targets), ok
	}
	bulk := func(w http.ResponseWriter, r *http.Request) (int, bool) {
		_, targets, _, _, ok := inboxreconcile.DecodeBulkRequest(w, r)
		return len(targets), ok
	}
	huge := bulkItems(160_000) // about 9 MiB
	for _, c := range []struct {
		name   string
		decode decode
		body   string
		want   int // targets decoded; -1 refused
		status int
	}{
		{"done 2500", done, `{"done":true,"items":` + bulkItems(2500) + `}`, 2500, 200},
		{"bulk 2500", bulk, `{"action":"dismiss","items":` + bulkItems(2500) + `}`, 2500, 200},
		{"undo 2500 ids", bulk, `{"action":"reopen","ids":["` + strings.Repeat(`a","`, 2499) + `a"]}`, 2500, 200},
		{"done over 8 MiB", done, `{"done":true,"items":` + huge + `}`, -1, 413},
		{"bulk over 8 MiB", bulk, `{"action":"done","items":` + huge + `}`, -1, 413},
		{"done not json", done, `{"done":`, -1, 400},
	} {
		rec := httptest.NewRecorder()
		n, ok := c.decode(rec, httptest.NewRequest("POST", "/api/v1/inbox/bulk", strings.NewReader(c.body)))
		if !ok {
			n = -1
		}
		if n != c.want || rec.Code != c.status {
			t.Errorf("%s: %d targets, status %d; want %d, %d (%s)", c.name, n, rec.Code, c.want, c.status, rec.Body)
		}
		if c.status == 413 && !strings.Contains(rec.Body.String(), "too many items in one request") {
			t.Errorf("%s: %s, want bulk_limit's words", c.name, rec.Body)
		}
	}
}

// Through the manager (#31188): 2500 open items, a section the size a user reported, are filed by /done, by a filter and
// by their items, each in one request; each undo (/done's: the same items, not done; /bulk's: the undo it hands back)
// brings every one back. Before #31188 /done and both undos were refused with 413.
func TestManagerFilesThousandsAndBringsThemBack(t *testing.T) {
	st := &failingReconcileStore{items: map[string][]byte{}}
	for i := range 2500 {
		it := assistant.InboxItem{ID: fmt.Sprintf("mail:acc1:%04d", i), Source: "mail", Kind: "mail", Account: "acc1",
			Title: "Order", Tier: assistant.TierFYI, Last: "1", UpdatedAt: time.Now().Add(-time.Hour),
			Mail: &assistant.InboxMail{AccountID: "acc1"}}
		st.items[it.ID], _ = json.Marshal(it)
	}
	svc := assistant.New(assistant.Options{Hub: &testHub{}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	call := func(path, body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		method := http.MethodPost
		if body == "" {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(assistant.RoleHeader, "full")
		svc.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	changed := func(out map[string]any) int {
		list, _ := out["changed"].([]any)
		return len(list)
	}
	code, list := call("/api/v1/inbox", "")
	listed, _ := list["items"].([]any)
	if code != 200 || len(listed) != 2500 {
		t.Fatalf("list: %d, %d items", code, len(listed))
	}
	targets := make([]string, len(listed))
	for i, x := range listed {
		it, _ := x.(map[string]any)
		targets[i] = fmt.Sprintf(`{"id":%q,"version":%q}`, it["id"], it["version"])
	}
	named := "[" + strings.Join(targets, ",") + "]"
	for _, c := range []struct{ path, body, undo string }{
		{"done", `{"done":true,"items":` + named + `}`, `{"done":false,"items":` + named + `}`},
		{"bulk", fmt.Sprintf(`{"action":"done","filter":{"tier":"fyi"},"as_of":%q}`, list["as_of"]), ""},
		{"bulk", `{"action":"dismiss","items":` + named + `}`, ""},
	} {
		code, out := call("/api/v1/inbox/"+c.path, c.body)
		if c.undo == "" {
			raw, _ := json.Marshal(out["undo"])
			c.undo = string(raw)
		}
		back, again := call("/api/v1/inbox/"+c.path, c.undo)
		if code != 200 || changed(out) != 2500 || back != 200 || changed(again) != 2500 {
			t.Errorf("%s %.48s…: %d, %d filed; undo %d, %d back (%v %v)", c.path, c.body, code, changed(out), back,
				changed(again), out["error"], again["error"])
		}
	}
}
