//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The leaders' records and leader.changed (directions.go, #3484): each change is told once, a restart or a replay of
// the same state tells nothing, a leader that leaves assistant.leaders is ended. All ids are placeholders.

func TestLeaderChangedIsToldOncePerChange(t *testing.T) {
	st := &memStore{}
	e := directionEnv(t, st)
	e.title("conv_lead_a", "1110 | 功能 | Android parity")
	e.leaders("conv_lead_a")

	got := e.syncLeaders()
	if want := []assistantwire.LeaderChangedEvent{{ID: "conv_lead_a", Title: "1110 | 功能 | Android parity", Name: "Android parity"}}; !slices.Equal(got, want) {
		t.Fatalf("made: %+v", got)
	}
	if got = e.syncLeaders(); len(got) != 0 {
		t.Fatalf("the same state again: %+v", got)
	}

	// A restart on the same store: nothing to tell again.
	e2 := directionEnv(t, st)
	e2.title("conv_lead_a", "1110 | 功能 | Android parity")
	e2.leaders("conv_lead_a")
	if got = e2.syncLeaders(); len(got) != 0 {
		t.Fatalf("a restart told again: %+v", got)
	}

	// Retitled: told once.
	e2.title("conv_lead_a", "Android parity")
	if got = e2.syncLeaders(); len(got) != 1 || got[0].Title != "Android parity" || got[0].Ended {
		t.Fatalf("retitled: %+v", got)
	}
	if got = e2.syncLeaders(); len(got) != 0 {
		t.Fatalf("retitled, again: %+v", got)
	}

	// Ended: it left assistant.leaders. Told once, ended; the record stays, with when.
	e2.leaders()
	if got = e2.syncLeaders(); len(got) != 1 || !got[0].Ended || got[0].ID != "conv_lead_a" {
		t.Fatalf("ended: %+v", got)
	}
	if got = e2.syncLeaders(); len(got) != 0 {
		t.Fatalf("ended, again: %+v", got)
	}
	views, ok := e2.s.directions().Views(context.Background())
	if !ok || views["conv_lead_a"] == nil || views["conv_lead_a"].EndedAt == nil || views["conv_lead_a"].By != directionowner.ByAssistant {
		t.Fatalf("the ended record: %+v", views)
	}

	// A leader again: no longer ended, told once.
	e2.leaders("conv_lead_a")
	if got = e2.syncLeaders(); len(got) != 1 || got[0].Ended {
		t.Fatalf("a leader again: %+v", got)
	}
	if views, _ = e2.s.directions().Views(context.Background()); views["conv_lead_a"].EndedAt != nil {
		t.Fatalf("still ended: %+v", views["conv_lead_a"])
	}
}

// A direction the hub files itself starts under the project most of the leader's tasks are filed under; once filed it
// stays there (the owner moves it, H3).
func TestLeaderChangedTellsTheProjectOfItsTasks(t *testing.T) {
	e := directionEnv(t, &memStore{})
	e.title("conv_lead_a", "Infra")
	e.leaders("conv_lead_a")
	if got := e.syncLeaders(); len(got) != 1 || got[0].Project != "" {
		t.Fatalf("no tasks yet: %+v", got)
	}
	for _, p := range []string{"infra", "infra", "skills"} {
		id := e.create("task " + p).ID
		e.s.todos.mu.Lock()
		e.s.todos.todos[id].Project = p
		e.s.todos.mu.Unlock()
		e.s.superviseTodo(context.Background(), id, "conv_lead_a", nil, 0)
	}
	got := e.syncLeaders()
	if len(got) != 1 || got[0].Project != "infra" {
		t.Fatalf("filed: %+v", got)
	}
}

// A leader made and dropped before the leaders were compared is never told; the main conversation is never a
// direction.
func TestLeaderChangedSkipsWhatNobodyWasToldOf(t *testing.T) {
	e := directionEnv(t, &memStore{})
	main := e.s.settings(context.Background()).Main
	e.leaders("conv_lead_gone")
	e.leaders("conv_lead_a", main)
	got := e.syncLeaders()
	if len(got) != 1 || got[0].ID != "conv_lead_a" || got[0].Ended {
		t.Fatalf("got %+v", got)
	}
	views, _ := e.s.directions().Views(context.Background())
	if _, ok := views[main]; ok && main != "" {
		t.Fatal("the main conversation got a record")
	}
	if _, ok := views["conv_lead_gone"]; ok {
		t.Fatal("a leader nobody saw got a record")
	}
}

func TestLeadersRouteListsEveryDirection(t *testing.T) {
	e := directionEnv(t, &memStore{})
	e.title("conv_lead_a", "Android parity")
	e.title("conv_lead_b", "Infra")
	e.leaders("conv_lead_a", "conv_lead_b")
	e.syncLeaders()
	e.leaders("conv_lead_a")
	e.syncLeaders()
	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/leaders", nil))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct {
		Leaders []leaderView `json:"leaders"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Leaders) != 2 || out.Leaders[0].ID != "conv_lead_a" || out.Leaders[0].Ended ||
		out.Leaders[1].ID != "conv_lead_b" || !out.Leaders[1].Ended || out.Leaders[1].EndedAt == nil || out.Leaders[1].Title != "Infra" {
		t.Fatalf("listed: %s", rec.Body)
	}
}

// todo.changed carries the supervisor, and a change of supervisor is told (a task moved to another leader).
func TestTodoChangedTellsTheSupervisor(t *testing.T) {
	e := newTodoEventEnv(t, nil)
	// The leaders, listed outside the health space: an extension is told of their tasks (todo_scope.go).
	e.sessions("server", proto.Session{SessionID: "conv_lead_a", Assistant: true}, proto.Session{SessionID: "conv_lead_b", Assistant: true})
	a := e.create("发版").ID
	e.settle()
	e.s.superviseTodo(context.Background(), a, "conv_lead_a", nil, 0)
	got := e.settle()
	if len(got) != 1 || changedOf(t, got[0]).Supervisor != "conv_lead_a" || changedOf(t, got[0]).What != "updated" {
		t.Fatalf("supervised: %+v", got)
	}
	if _, _, err := e.s.updateSupervision(context.Background(), a, func(v *Supervision) bool { v.Supervisor = "conv_lead_b"; return true }); err != nil {
		t.Fatal(err)
	}
	if got = e.settle(); len(got) != 1 || changedOf(t, got[0]).Supervisor != "conv_lead_b" {
		t.Fatalf("moved: %+v", got)
	}
	// The supervision changing otherwise (a review's state) is not a todo.changed.
	if _, _, err := e.s.updateSupervision(context.Background(), a, func(v *Supervision) bool { v.Round++; return true }); err != nil {
		t.Fatal(err)
	}
	if got = e.settle(); len(got) != 0 {
		t.Fatalf("a round is not a change: %+v", got)
	}
}

// The records reach the session lists through the snapshot.
func TestSnapshotCarriesTheDirection(t *testing.T) {
	e := directionEnv(t, &memStore{})
	e.title("conv_lead_a", "Android parity")
	e.leaders("conv_lead_a")
	e.syncLeaders()
	snap := e.s.snapshot(context.Background())
	i := slices.IndexFunc(snap.Sessions, func(v SessionView) bool { return v.SessionID == "conv_lead_a" })
	if i < 0 || snap.Sessions[i].Direction == nil || snap.Sessions[i].Direction.By != directionowner.ByAssistant {
		t.Fatalf("snapshot: %+v", snap.Sessions)
	}
}

// A leader's first record dates from before its computers were looked up. A direction the owner cleared during that
// lookup is newer than the record, so the restart's reconciliation leaves it cleared; one stranded from before is claimed.
func TestADirectionClearedDuringTheFirstSyncStaysCleared(t *testing.T) {
	const lead, none = "conv_lead_a", ""
	st, ctx, before := newHeldRestartStore(), t.Context(), time.Now().UTC().Add(-time.Hour)
	for id, dir := range map[string]string{"todo_cleared": lead, "todo_stranded": none} {
		st.todos[id] = db.TodoRow{ID: id, Title: id, Origin: lead, DirectionID: dir, DirectionStored: true, CreatedAt: before, UpdatedAt: before}
	}
	e := newTodoEventEnv(t, st)
	mustDo(t, e.s.ensureTodosLoaded(ctx))
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv_main" })
	e.leaders(lead)
	var clearing atomic.Bool // the edit looks the computers up as well
	e.f.beforeNodeCall(DeviceSessionGet, func(ctx context.Context, _ DeviceCall) (err error) {
		if clearing.CompareAndSwap(false, true) {
			_, err = e.s.editTodo(ctx, "todo_cleared", db.TodoEdit{DirectionID: new(none)})
		}
		return err
	})
	e.s.directionsSync(ctx)
	if d := e.s.directions().Of(lead); d == nil || !clearing.Load() || st.todos["todo_cleared"].DirectionID != none {
		t.Fatalf("record %+v, cleared during the lookup %v", d, clearing.Load())
	}
	mustDo(t, newTodoEventEnv(t, st).s.ensureTodosLoaded(ctx)) // the restart
	if got, stranded := st.todos["todo_cleared"].DirectionID, st.todos["todo_stranded"].DirectionID; got != none || stranded != lead {
		t.Fatalf("after the restart: cleared %q, stranded %q", got, stranded)
	}
}
