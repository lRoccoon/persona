//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestLeaderOrderSetting(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv_main"
		v.Leaders = []string{"lead_a", "lead_b", "lead_c"}
	})
	// Attach an open task supervised by lead_a to prove reordering never triggers endDirection/handBack.
	todo, err := s.createTodo(ctx, "Keep supervisor", "", "lead_a", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, "lead_a", nil, 0)

	put := func(body string) (int, map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	eventsBefore := len(f.events)
	code, out := put(`{"leader_order":[" lead_c ","","lead_a","lead_c","unknown_id"]}`)
	if code != http.StatusOK {
		t.Fatalf("reorder status=%d body=%v", code, out)
	}
	want := []string{"lead_c", "lead_a", "lead_b"}
	if got := s.settings(ctx).Leaders; !slices.Equal(got, want) {
		t.Fatalf("saved leaders = %v, want %v", got, want)
	}
	if got := toStringSlice(out["leaders"]); !slices.Equal(got, want) {
		t.Fatalf("response leaders = %v, want %v", got, want)
	}
	if !slices.Contains(f.events[eventsBefore:], string(assistantwire.SettingsChangedEventType)) {
		t.Fatalf("expected %s broadcast after leader_order change, events=%v", assistantwire.SettingsChangedEventType, f.events[eventsBefore:])
	}

	// No-op reorder does not emit SettingsChangedEvent.
	eventsBefore = len(f.events)
	code, out = put(`{"leader_order":["lead_c","lead_a","lead_b"]}`)
	if code != http.StatusOK || !slices.Equal(toStringSlice(out["leaders"]), want) {
		t.Fatalf("no-op reorder: %d %v", code, out)
	}
	if slices.Contains(f.events[eventsBefore:], string(assistantwire.SettingsChangedEventType)) {
		t.Fatalf("unexpected %s broadcast on no-op reorder", assistantwire.SettingsChangedEventType)
	}

	// Concurrent leaders absent from leader_order stay in their original relative order at the end.
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead_a", "lead_b", "lead_c", "lead_d"}
	})
	code, _ = put(`{"leader_order":["lead_c","lead_a"]}`)
	if code != http.StatusOK {
		t.Fatalf("partial reorder status=%d", code)
	}
	if got, wantPartial := s.settings(ctx).Leaders, []string{"lead_c", "lead_a", "lead_b", "lead_d"}; !slices.Equal(got, wantPartial) {
		t.Fatalf("concurrent leaders preserved = %v, want %v", got, wantPartial)
	}

	// Empty leader_order never deletes any leaders and never transfers supervised tasks.
	code, _ = put(`{"leader_order":[]}`)
	if code != http.StatusOK {
		t.Fatalf("empty reorder status=%d", code)
	}
	if got, wantUnchanged := s.settings(ctx).Leaders, []string{"lead_c", "lead_a", "lead_b", "lead_d"}; !slices.Equal(got, wantUnchanged) {
		t.Fatalf("empty reorder changed leaders = %v, want %v", got, wantUnchanged)
	}
	s.todos.mu.RLock()
	sup := s.todos.todos[todo.ID].Supervision.Supervisor
	s.todos.mu.RUnlock()
	if sup != "lead_a" {
		t.Fatalf("supervised task moved to %q, want lead_a", sup)
	}

	// Invalid leader id fails with 400 and changes nothing.
	code, _ = put(`{"leader_order":["lead_a","bad id"]}`)
	if code != http.StatusBadRequest {
		t.Fatalf("invalid leader_order status=%d, want 400", code)
	}
	if got, wantUnchanged := s.settings(ctx).Leaders, []string{"lead_c", "lead_a", "lead_b", "lead_d"}; !slices.Equal(got, wantUnchanged) {
		t.Fatalf("invalid write mutated leaders = %v", got)
	}

	// Unrelated write leaves leaders intact.
	code, _ = put(`{"main_background_folded":true}`)
	if code != http.StatusOK {
		t.Fatalf("unrelated write status=%d", code)
	}
	if got, wantUnchanged := s.settings(ctx).Leaders, []string{"lead_c", "lead_a", "lead_b", "lead_d"}; !slices.Equal(got, wantUnchanged) {
		t.Fatalf("unrelated write mutated leaders = %v", got)
	}
}

func TestNormalizeLeaderOrderBounds(t *testing.T) {
	if got, err := normalizeLeaderOrder([]string{"", " lead_a ", "lead_a", "dir_abc123"}); err != nil || !slices.Equal(got, []string{"lead_a", "dir_abc123"}) {
		t.Fatalf("normalizeLeaderOrder: got=%v err=%v", got, err)
	}
	if _, err := normalizeLeaderOrder(make([]string, leaderOrderMax+1)); err == nil {
		t.Fatal("oversized leader order accepted")
	}
}

func TestDirectionTreeAndLeadersFollowLeaderOrder(t *testing.T) {
	e := treeEnv(t)
	e.s.dtree.after = e.clock.After
	ctx := context.Background()

	e.title("conv_lead_c", "1112 | 功能 | Search")
	e.title("conv_lead_old_1", "1108 | 功能 | Archive one")
	e.title("conv_lead_old_2", "1109 | 功能 | Archive two")
	e.leaders("conv_lead_a", "conv_lead_b", "conv_lead_c", "conv_lead_old_1", "conv_lead_old_2")
	e.syncLeaders()

	// Set distinct historical timestamps so ended directions verify (At, ID) ordering while active follow Settings.Leaders.
	base := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	e.s.directions.mu.Lock()
	e.s.directions.m["conv_lead_a"].At = base.Add(1 * time.Hour)
	e.s.directions.m["conv_lead_b"].At = base.Add(2 * time.Hour)
	e.s.directions.m["conv_lead_c"].At = base.Add(3 * time.Hour)
	e.s.directions.m["conv_lead_old_1"].At = base.Add(5 * time.Hour)
	e.s.directions.m["conv_lead_old_2"].At = base.Add(4 * time.Hour)
	e.s.directions.mu.Unlock()

	// End historical directions, leaving a, b, c active.
	e.leaders("conv_lead_a", "conv_lead_b", "conv_lead_c")
	e.syncLeaders()
	e.s.directionTreeSync(ctx)
	eventsBefore := e.directionsEvents()

	// Reorder active directions to c, a, b via PUT /api/v1/assistant leader_order.
	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"leader_order":["conv_lead_c","conv_lead_a","conv_lead_b"]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT leader_order: %d %s", rec.Code, rec.Body)
	}
	e.clock.advance(directionTreeSettle)
	if got := e.directionsEvents(); got != eventsBefore+1 {
		t.Fatalf("directions events = %d, want %d", got, eventsBefore+1)
	}

	// GET /api/v1/assistant/directions/tree lists active directions in Settings.Leaders order, then secretary.
	treeRec := httptest.NewRecorder()
	e.s.ServeHTTP(treeRec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/tree", nil))
	if treeRec.Code != http.StatusOK {
		t.Fatalf("GET directions/tree: %d %s", treeRec.Code, treeRec.Body)
	}
	var tree directionTree
	if err := json.Unmarshal(treeRec.Body.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	var treeIDs []string
	for _, d := range tree.Directions {
		if !d.Secretary {
			treeIDs = append(treeIDs, d.ID)
		}
	}
	if want := []string{"conv_lead_c", "conv_lead_a", "conv_lead_b"}; !slices.Equal(treeIDs, want) {
		t.Fatalf("direction tree order = %v, want %v", treeIDs, want)
	}
	if len(tree.Directions) == 0 || !tree.Directions[len(tree.Directions)-1].Secretary {
		t.Fatalf("expected secretary last, got %+v", tree.Directions)
	}

	// GET /api/v1/assistant/leaders lists active directions in Settings.Leaders order, then ended by (At, ID).
	leadRec := httptest.NewRecorder()
	e.s.ServeHTTP(leadRec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/leaders", nil))
	if leadRec.Code != http.StatusOK {
		t.Fatalf("GET leaders: %d %s", leadRec.Code, leadRec.Body)
	}
	var listed struct {
		Leaders []leaderView `json:"leaders"`
	}
	if err := json.Unmarshal(leadRec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	var listedIDs []string
	for _, l := range listed.Leaders {
		listedIDs = append(listedIDs, l.ID)
	}
	if want := []string{"conv_lead_c", "conv_lead_a", "conv_lead_b", "conv_lead_old_2", "conv_lead_old_1"}; !slices.Equal(listedIDs, want) {
		t.Fatalf("leaders route order = %v, want %v", listedIDs, want)
	}
}

func toStringSlice(raw any) []string {
	arr, _ := raw.([]any)
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
