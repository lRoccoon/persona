//go:build !assistant_shard || assistant_todo

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTodoListResponseCacheValidator(t *testing.T) {
	env := newTodoEnv(t, repositorystore.New(todoTestDB(t)))
	todoViewClock(env)
	row := env.create("Draft")
	const path = "/api/v1/todos?closed_limit=50&fields=list"
	read := func(role, path, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set(RoleHeader, role)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		env.s.ServeHTTP(w, r)
		return w
	}
	first := read(roleFull, path, "")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || !strings.HasPrefix(tag, `W/"tm1-`) || first.Header().Get(assistantwire.TodoRevisionHeader) == "" {
		t.Fatalf("initial list: status %d, headers %v", first.Code, first.Header())
	}
	for _, match := range []string{tag, "*", `"a", ` + tag} {
		w := read(roleFull, path, match)
		if w.Code != http.StatusNotModified || w.Body.Len() != 0 || !reflect.DeepEqual(w.Header(), first.Header()) {
			t.Errorf("conditional list for %q: status %d, body length %d, headers %v, want empty 304 with headers %v", match, w.Code, w.Body.Len(), w.Header(), first.Header())
		}
	}
	env.must(http.MethodPatch, "/api/v1/todos/"+row.ID, `{"title":"Final draft"}`)
	if w := read(roleFull, path, tag); w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("ETag"), `W/"tm1-`) ||
		w.Header().Get("ETag") == tag || !strings.Contains(w.Body.String(), "Final draft") {
		t.Fatalf("edited list: status %d, ETag %q, body %s", w.Code, w.Header().Get("ETag"), w.Body)
	}
	for _, tc := range []struct{ role, path string }{
		{roleFull, "/api/v1/todos?limit=1"}, {roleExtension, path}, {"readonly", path},
	} {
		if w := read(tc.role, tc.path, "*"); w.Code != http.StatusOK || w.Header().Get("ETag") != "" || w.Body.Len() == 0 {
			t.Errorf("%s %s: status %d, ETag %q, want untagged 200 with a body", tc.role, tc.path, w.Code, w.Header().Get("ETag"))
		}
	}
}

func TestTodoListNotesCacheValidator(t *testing.T) {
	env := newTodoEnv(t, repositorystore.New(todoTestDB(t)))
	todoViewClock(env)
	row := env.create("Draft")
	const path = "/api/v1/todos?closed_limit=50"
	read := func(fields, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path+fields, nil)
		r.Header.Set(RoleHeader, roleFull)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		env.s.ServeHTTP(w, r)
		return w
	}
	for _, fields := range []string{"", "&fields=list"} {
		other := read(fields, "")
		tag := other.Header().Get("ETag")
		if other.Code != http.StatusOK || tag == "" {
			t.Fatalf("read %q: status %d, tag %q", fields, other.Code, tag)
		}
		w := read("&fields=notes", tag)
		if notesTag := w.Header().Get("ETag"); w.Code != http.StatusOK || !strings.HasPrefix(notesTag, `W/"tm1-`) || notesTag == tag {
			t.Fatalf("notes read with %q validator: status %d, tag %q", fields, w.Code, notesTag)
		}
	}
	tag := read("&fields=notes", "").Header().Get("ETag")
	if same := read("&fields=notes", tag); same.Code != http.StatusNotModified || same.Body.Len() != 0 {
		t.Fatalf("same projection: status %d, body %s", same.Code, same.Body)
	}
	env.must(http.MethodPatch, "/api/v1/todos/"+row.ID, `{"notes":"Updated notes"}`)
	if edited := read("&fields=notes", tag); edited.Code != http.StatusOK || edited.Header().Get("ETag") == tag ||
		!strings.Contains(edited.Body.String(), `"notes":"Updated notes"`) {
		t.Fatalf("edited notes: status %d, ETag %q, body %s", edited.Code, edited.Header().Get("ETag"), edited.Body)
	}
}

func TestTodoListResponseCacheReusesProjection(t *testing.T) {
	for _, concurrent := range []bool{false, true} {
		name := "refresh"
		if concurrent {
			name = "concurrent"
		}
		t.Run(name, func(t *testing.T) {
			store := &todoReadScopeStore{Store: repositorystore.New(todoTestDB(t))}
			env := newTodoEnv(t, store)
			todoViewClock(env)
			setTodosV2Enabled(t, env.s, true)
			row := env.create("List cache fixture")
			const readers = 5
			read := func() []byte {
				response := env.doAs(roleFull, http.MethodGet, "/api/v1/todos?closed_limit=50", "")
				if response.Code != http.StatusOK || !bytes.Contains(response.Body.Bytes(), []byte(row.ID)) {
					t.Errorf("list = %d %s, want the seeded row", response.Code, response.Body)
				}
				return response.Body.Bytes()
			}
			var bodies [readers][]byte
			var wait sync.WaitGroup
			start := make(chan struct{})
			for index := range bodies {
				if concurrent {
					wait.Go(func() { <-start; bodies[index] = read() })
				} else {
					bodies[index] = read()
				}
			}
			close(start)
			wait.Wait()
			for _, body := range bodies[1:] {
				if !bytes.Equal(body, bodies[0]) {
					t.Error("unchanged list responses differ")
				}
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			if got := len(store.displays); got != 1 {
				t.Fatalf("%d unchanged GETs built %d list projections (ListTodoStates calls), want 1", readers, got)
			}
		})
	}
}

func TestTodoListResponseCacheRefreshesChangedInputs(t *testing.T) {
	database := todoTestDB(t)
	env := newTodoEnv(t, repositorystore.New(database))
	todoViewClock(env)
	row := env.create("Prepare the release")
	target := env.create("Sign off the release")
	rowPath := "/api/v1/todos/" + row.ID
	listPath := "/api/v1/todos?closed_limit=50"
	read := func() *listedTodo {
		t.Helper()
		var list todosList
		if err := json.Unmarshal(env.must(http.MethodGet, listPath, "").Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		for _, found := range list.Todos {
			if found.ID == row.ID {
				return &found
			}
		}
		t.Fatalf("list lost %s", row.ID)
		return nil
	}
	if original := read(); original.Notes != "" || original.Supervision != nil || len(original.ActiveBlockers) != 0 {
		t.Fatalf("unexpected initial row: %+v", original)
	}
	env.must(http.MethodPatch, rowPath, `{"notes":"Verify the release notes"}`)
	if got := read(); got.Notes != "Verify the release notes" {
		t.Fatalf("row edit not visible: %q", got.Notes)
	}
	if err := env.s.superviseTodo(t.Context(), row.ID, "conv1", []string{"Verify the notes"}, 15); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Supervision == nil || got.Supervision.State != "" || got.Supervision.Progress != nil {
		t.Fatalf("supervision was not assigned as expected: %+v", got.Supervision)
	}
	if _, _, err := env.s.updateSupervision(t.Context(), row.ID, func(supervision *Supervision) bool {
		supervision.State = reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Supervision == nil || got.Supervision.State != reviewPending {
		t.Fatalf("supervision state not visible: %+v", got.Supervision)
	}
	if !env.s.noteProgress(t.Context(), row.ID, TaskProgress{Kind: "progress", Text: "Reading the notes", At: time.Now()}) {
		t.Fatal("could not record in-memory supervisor progress")
	}
	if got := read(); got.Supervision == nil || got.Supervision.Progress == nil || got.Supervision.Progress.Text != "Reading the notes" {
		t.Fatalf("in-memory progress not visible: %+v", got.Supervision)
	}
	decision := raiseOutside(t, env, "release-tool", outsideFixture())
	decisionID := string(decision.AskTodoID)
	if ask := listedAsk(t, env.s, decisionID); ask == nil || ask["question"] != outsideFixture().Title {
		t.Fatalf("decision not visible: %+v", ask)
	}
	if response := answerAsk(env.s, decisionID, map[string]string{}); response.Code != http.StatusOK {
		t.Fatalf("answer decision: %d %s", response.Code, response.Body)
	}
	if ask := listedAsk(t, env.s, decisionID); ask != nil {
		t.Fatalf("answered decision still pending: %+v", ask)
	}

	before := env.s.trevision.listRevision()
	blocker, err := env.s.AddTodoBlocker(t.Context(), row.ID, todoBlockerKindTodoDone, target.ID, "")
	if err != nil || blocker == nil {
		t.Fatalf("write blocker without issuing a list push: %+v %v", blocker, err)
	}
	if before != env.s.trevision.listRevision() {
		t.Fatal("blocker fixture unexpectedly advanced the in-process revision")
	}
	if got := read(); len(got.ActiveBlockers) != 1 || string(got.ActiveBlockers[0].ID) != blocker.ID {
		t.Fatalf("independently written blocker not visible: %+v", got.ActiveBlockers)
	}
	before = env.s.trevision.listRevision()
	storeTodoViewState(t, database, target.ID, db.TodoStateRecord{
		Lifecycle: "open", ExecutionState: "waiting_external", WaitSource: "todo_done", WaitReference: row.ID, Wake: "on_event",
	})
	if before != env.s.trevision.listRevision() {
		t.Fatal("canonical-state fixture unexpectedly advanced the in-process revision")
	}
	var current todosList
	if err := json.Unmarshal(env.must(http.MethodGet, listPath, "").Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	for _, found := range current.Todos {
		if found.ID == target.ID && found.Wait != nil && found.Wait.HandoffTodoID.String() == row.ID {
			return
		}
	}
	t.Fatal("independently written canonical wait not visible")
}

func TestTodoListResponseCacheRefreshesProjectRename(t *testing.T) {
	store := &todoReadScopeStore{Store: repositorystore.New(todoTestDB(t))}
	hub := newFakeHub().withMachine()
	env := &todoEnv{t: t, f: hub, s: newKBServiceOn(t, hub, store)}
	todoViewClock(env)
	setTodosV2Enabled(t, env.s, true)
	engine := kbEng(t, env.s)
	project, err := engine.Apply(kb.KindProject, "release", kb.Update{Name: "Release", Kind: "long"})
	if err != nil {
		t.Fatal(err)
	}
	env.must(http.MethodPost, "/api/v1/todos", `{"title":"Prepare the release","project":"release"}`)
	read := func(wantLabel string, wantBuilds int) {
		t.Helper()
		var list todosList
		if err := json.Unmarshal(env.must(http.MethodGet, "/api/v1/todos?closed_limit=50", "").Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		if list.Board == nil || len(list.Board.ProjectGroups) != 1 || list.Board.ProjectGroups[0].Label != wantLabel {
			t.Fatalf("board = %+v, want one group labeled %q", list.Board, wantLabel)
		}
		store.mu.Lock()
		defer store.mu.Unlock()
		if got := len(store.displays); got != wantBuilds {
			t.Fatalf("list built %d projections, want %d", got, wantBuilds)
		}
	}
	read("Release", 1)
	read("Release", 1)
	before := env.s.trevision.listRevision()
	if _, err := engine.Apply(kb.KindProject, project, kb.Update{Name: "Release planning"}); err != nil {
		t.Fatal(err)
	}
	if env.s.trevision.listRevision() != before {
		t.Fatal("project rename unexpectedly advanced the to-do revision")
	}
	read("Release planning", 2)
	read("Release planning", 2)
}

func TestTodoListResponseCacheRefreshesMainHandover(t *testing.T) {
	store := &todoReadScopeStore{Store: repositorystore.New(todoTestDB(t))}
	env := newTodoEnv(t, store)
	todoViewClock(env)
	setTodosV2Enabled(t, env.s, true)
	row, err := env.s.newTodo(t.Context(), "Prepare the release", "", "conv1", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.s.superviseTodo(t.Context(), row.ID, "conv1", nil, 15); err != nil {
		t.Fatal(err)
	}
	read := func(wantOwner string, wantBuilds int) {
		t.Helper()
		list := env.list()
		if len(list) != 1 || list[0].Origin != wantOwner || list[0].Supervision == nil || list[0].Supervision.Supervisor != wantOwner {
			t.Fatalf("list = %+v, want origin and supervisor %q", list, wantOwner)
		}
		store.mu.Lock()
		defer store.mu.Unlock()
		if got := len(store.displays); got != wantBuilds {
			t.Fatalf("list built %d projections, want %d", got, wantBuilds)
		}
	}
	read("conv1", 1)
	read("conv1", 1)
	if moved := env.s.handOverMainTasks(t.Context(), "conv1", "conv2"); moved != 1 {
		t.Fatalf("handover moved %d tasks, want 1", moved)
	}
	read("conv2", 2)
	read("conv2", 2)
}

func TestTodoListResponseCacheSeparatesQueriesAndVisibility(t *testing.T) {
	store := &todoReadScopeStore{Store: repositorystore.New(todoTestDB(t))}
	env := newTodoEnv(t, store)
	todoViewClock(env)
	setSettings(t, env.s, func(settings *Settings) { settings.Main = "conv1" })
	env.sessions("server", scopeListed()...)
	visible := env.create("Visible work")
	env.must(http.MethodPatch, "/api/v1/todos/"+visible.ID, `{"conversation_id":"conv1","waiting_kind":"external","waiting_on":"A delivery"}`)
	private := env.create("Private fixture")
	env.must(http.MethodPut, "/api/v1/todos/"+private.ID+"/agents/server/h1", "")
	closed := env.create("Closed earlier")
	env.must(http.MethodPatch, "/api/v1/todos/"+closed.ID, `{"done":true}`)
	newest := env.create("Closed later")
	env.must(http.MethodPatch, "/api/v1/todos/"+newest.ID, `{"done":true}`)
	read := func(role, query string) []byte {
		t.Helper()
		response := env.doAs(role, http.MethodGet, "/api/v1/todos"+query, "")
		if response.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", role, query, response.Code, response.Body)
		}
		return response.Body.Bytes()
	}
	for range 2 {
		full := read(roleFull, "?closed_limit=2")
		bounded := read(roleFull, "?closed_limit=1")
		extension := read(roleExtension, "?closed_limit=2")
		if !bytes.Contains(full, []byte(private.Title)) || !bytes.Contains(full, []byte(closed.Title)) || !bytes.Contains(full, []byte(newest.Title)) ||
			!bytes.Contains(bounded, []byte(newest.Title)) || bytes.Contains(bounded, []byte(closed.Title)) ||
			!bytes.Contains(extension, []byte(visible.Title)) || bytes.Contains(extension, []byte(private.Title)) {
			t.Fatal("response crossed a closed window or visibility boundary")
		}
		for _, query := range []string{"?conversation_id=conv1", "?waiting_kind=external"} {
			filtered := read(roleFull, query)
			if !bytes.Contains(filtered, []byte(visible.Title)) || bytes.Contains(filtered, []byte(private.Title)) || bytes.Contains(filtered, []byte(closed.Title)) {
				t.Fatalf("response crossed filter %s", query)
			}
		}
		var first todoPage
		if err := json.Unmarshal(read(roleFull, "?limit=1"), &first); err != nil || len(first.Todos) != 1 || first.NextCursor == "" {
			t.Fatalf("first page is invalid: %+v %v", first, err)
		}
		var next todoPage
		if err := json.Unmarshal(read(roleFull, "?limit=1&cursor="+url.QueryEscape(first.NextCursor)), &next); err != nil ||
			len(next.Todos) != 1 || bytes.Equal(first.Todos[0], next.Todos[0]) {
			t.Fatalf("cursor was ignored: %+v %v", next, err)
		}
	}
}

func TestTodoListResponseCacheSeparatesSelectedFields(t *testing.T) {
	store := &todoReadScopeStore{Store: repositorystore.New(todoTestDB(t))}
	env := newTodoEnv(t, store)
	todoViewClock(env)
	setTodosV2Enabled(t, env.s, true)
	env.must(http.MethodPost, "/api/v1/todos", `{"title":"Release checklist","notes":"Draft notes\nDetailed checks"}`)
	for _, query := range []string{"closed_limit=50", "limit=5"} {
		for range 2 {
			full := env.must(http.MethodGet, "/api/v1/todos?"+query, "").Body.Bytes()
			if !bytes.Contains(full, []byte(`"notes":"Draft notes\nDetailed checks"`)) || bytes.Contains(full, []byte(`"notes_preview"`)) {
				t.Fatalf("full response lost its notes for %s", query)
			}
			compact := env.must(http.MethodGet, "/api/v1/todos?"+query+"&fields=list", "").Body.Bytes()
			if !bytes.Contains(compact, []byte(`"notes_preview":"Draft notes"`)) || bytes.Contains(compact, []byte(`"notes"`)) {
				t.Fatalf("fields=list reused the full response for %s", query)
			}
		}
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if got := len(store.displays); got != 4 {
		t.Fatalf("eight reads built %d projections, want one for each of four variants", got)
	}
}

func TestTodoListResponseCacheExpiresAtProjectionBoundary(t *testing.T) {
	env := newTodoEnv(t, repositorystore.New(todoTestDB(t)))
	fixed := time.Now().UTC().Truncate(time.Second)
	clock := todoViewClock(env)
	clock.mu.Lock()
	clock.now = fixed
	clock.mu.Unlock()
	row := env.create("Revisit the draft")
	due := fixed.Add(time.Hour)
	body, _ := json.Marshal(map[string]time.Time{"until": due})
	env.must(http.MethodPut, "/api/v1/todos/"+row.ID+"/someday", string(body))
	section := func() assistantwire.TodoListSection {
		t.Helper()
		var list todosList
		response := env.must(http.MethodGet, "/api/v1/todos", "")
		if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil || len(list.Todos) != 1 || list.Todos[0].View == nil {
			t.Fatalf("invalid projection: %s %v", strings.TrimSpace(response.Body.String()), err)
		}
		return list.Todos[0].View.Section
	}
	if before := section(); before != assistantwire.TodoListSectionSomeday {
		t.Fatalf("before expiry = %s, want someday", before)
	}
	clock.mu.Lock()
	clock.now = due
	clock.mu.Unlock()
	if after := section(); after == assistantwire.TodoListSectionSomeday {
		t.Fatal("cached Someday view survived its deadline")
	}
}

func TestTodoListResponseCacheChecksLiveSessions(t *testing.T) {
	store := &todoReadScopeStore{Store: repositorystore.New(todoTestDB(t))}
	env := newTodoEnv(t, store)
	clock := todoViewClock(env)
	setTodosV2Enabled(t, env.s, false)
	row := env.create("Review the draft")
	session := proto.Session{SessionID: "draft", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: clock.Now()}
	env.sessions("server", session)
	env.must(http.MethodPut, "/api/v1/todos/"+row.ID+"/agents/server/draft", "")
	read := func() assistantwire.TodoListSection {
		t.Helper()
		return todoViewsNow(env)[row.ID].Section
	}
	if before := read(); before != assistantwire.TodoListSectionWorking {
		t.Fatalf("working run projected as %s", before)
	}
	key := todoListQuery{limit: todoPageLimitDefault}
	entry := env.s.todoListResponses.entries[key]
	if read() != assistantwire.TodoListSectionWorking || entry == nil || env.s.todoListResponses.entries[key] != entry {
		t.Fatal("unchanged live run did not reuse the cached response")
	}
	version := env.s.trevision.listRevision()
	session.State, session.Status, session.Asks = proto.StateNeedsYou, proto.StatusBlocked, "Which draft is current?"
	env.f.setSessions("server", session)
	if version != env.s.trevision.listRevision() {
		t.Fatal("session fixture advanced the todo revision")
	}
	if after := read(); after != assistantwire.TodoListSectionNeedsYou {
		t.Fatalf("changed run projected as %s, want needs you", after)
	}
}

type todoListBlockerFailure struct {
	*todoReadScopeStore
	unavailable atomic.Bool
}

func (store *todoListBlockerFailure) ListTodoReadinessBlockers(ctx context.Context, ids []string) ([]db.TodoBlockerRow, error) {
	if store.unavailable.Load() {
		return nil, errors.New("blockers unavailable")
	}
	return store.todoReadScopeStore.ListTodoReadinessBlockers(ctx, ids)
}

func TestTodoListResponseCacheDoesNotKeepDegradedProjection(t *testing.T) {
	store := &todoListBlockerFailure{todoReadScopeStore: &todoReadScopeStore{Store: repositorystore.New(todoTestDB(t))}}
	env := newTodoEnv(t, store)
	todoViewClock(env)
	setTodosV2Enabled(t, env.s, true)
	row := env.create("Prepare the release")
	store.unavailable.Store(true)
	if view := todoViewsNow(env)[row.ID]; view.Section != assistantwire.TodoListSectionWaiting {
		t.Fatalf("unavailable blockers projected as %s", view.Section)
	}
	store.unavailable.Store(false)
	for range 2 {
		if view := todoViewsNow(env)[row.ID]; view.Section == assistantwire.TodoListSectionWaiting {
			t.Fatal("degraded projection survived store recovery")
		}
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if got := len(store.displays); got != 2 {
		t.Fatalf("built %d projections, want one degraded read and one shared healthy read", got)
	}
}
