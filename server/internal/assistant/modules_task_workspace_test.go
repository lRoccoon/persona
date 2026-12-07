package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const taskWorkspaceID = "task-workspace"
const taskWorkspacePrefix = "/api/v1/modules/task-workspace"

func taskWorkspaceEnv(t *testing.T, st Store) *todoEnv {
	t.Helper()
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{
		Hub: f, Store: func() Store { return st }, Logf: testLogf(t),
		ModulesOff: ReadModuleSwitch(t.Context(), st, t.Logf),
	}))
	return &todoEnv{t: t, s: s, f: f}
}

func taskWorkspaceCompiled() bool {
	return slices.ContainsFunc(kernel.Builtin(), func(m modapi.Module) bool { return m.Info().ID == taskWorkspaceID })
}

func TestTaskWorkspaceModuleSwitch(t *testing.T) {
	st := &memStore{}
	compiled := taskWorkspaceCompiled()
	assert := func(e *todoEnv, enabled bool) {
		t.Helper()
		if got := slices.Contains(e.s.moduleFeatures(), "module."+taskWorkspaceID); got != enabled {
			t.Errorf("published module flag = %v, want %v", got, enabled)
		}
		for _, route := range []struct {
			path   string
			status int
		}{
			{taskWorkspacePrefix + "/health", http.StatusNoContent},
			{taskWorkspacePrefix + "/capabilities", http.StatusOK},
			{taskWorkspacePrefix + "/board", http.StatusOK},
		} {
			if got := slices.Contains(e.s.Routes(), "GET "+route.path); got != enabled {
				t.Errorf("%s registered = %v, want %v", route.path, got, enabled)
			}
			want := http.StatusNotFound
			if enabled {
				want = route.status
			}
			if w := e.do(http.MethodGet, route.path, ""); w.Code != want {
				t.Errorf("GET %s = %d %s, want %d", route.path, w.Code, w.Body, want)
			}
		}
		if w := e.do(http.MethodGet, taskWorkspacePrefix+"/unknown", ""); w.Code != http.StatusNotFound {
			t.Errorf("unknown module route = %d %s, want 404", w.Code, w.Body)
		}
	}
	put := func(key string, value any) {
		t.Helper()
		if err := st.PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	assert(taskWorkspaceEnv(t, st), false)
	put(modulesKey, ModuleSwitch{Enabled: []string{taskWorkspaceID}})
	put(settingsKey, map[string]bool{"tasks_kernel": false})
	off := taskWorkspaceEnv(t, st)
	assert(off, false)
	put(settingsKey, map[string]bool{"tasks_kernel": true})
	assert(off, false)
	on := taskWorkspaceEnv(t, st)
	if err := on.s.ensureTodosLoaded(t.Context()); err != nil {
		t.Fatal(err)
	}
	assert(on, compiled)
	st.FailKey(settingsKey, errors.New("cannot read settings"))
	assert(taskWorkspaceEnv(t, st), false)
	st.FailKey(settingsKey, nil)
	put(modulesKey, ModuleSwitch{Disabled: []string{taskWorkspaceID}})
	assert(on, compiled)
	assert(taskWorkspaceEnv(t, st), false)
}

func TestTaskWorkspaceBoardPostgres(t *testing.T) {
	if !taskWorkspaceCompiled() {
		t.Skip("Task Workspace is not compiled into this build")
	}
	ctx := t.Context()
	database := todoTestDB(t)
	st := repositorystore.New(database)
	mustDo(t, st.PutSetting(ctx, settingsKey, map[string]bool{"tasks_kernel": true}))
	mustDo(t, st.PutSetting(ctx, modulesKey, ModuleSwitch{Enabled: []string{taskWorkspaceID}}))
	const webRepo, apiRepo = "repo_web", "repo_api"
	catalog := repository.Catalog{Revision: 1}
	for id, raw := range map[string]string{webRepo: "https://github.com/example/web", apiRepo: "https://github.com/example/api"} {
		identity, err := repository.Parse(raw, "")
		if err != nil {
			t.Fatal(err)
		}
		catalog.Repositories = append(catalog.Repositories, repository.CatalogEntry{ID: id, Identity: identity})
	}
	mustDo(t, st.PutSetting(ctx, repository.CatalogKey, catalog))

	const root, child, recent, closed, personal = "todo_release", "todo_check", "todo_new", "todo_closed", "todo_errand"
	const direction = "dir_release"
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-96 * time.Hour)
	for _, seed := range []struct {
		row  db.TodoRow
		repo string
	}{
		{db.TodoRow{ID: root, Title: "Prepare release", Project: "release", DirectionID: direction, CreatedAt: old, ItemType: db.ItemTypeTask}, webRepo},
		{db.TodoRow{ID: child, Title: "Verify release", PartOf: root, CreatedAt: old, ItemType: db.ItemTypePersonal}, apiRepo},
		{db.TodoRow{ID: recent, Title: "Other work", DirectionID: "dir_docs", CreatedAt: now.Add(-12 * time.Hour), ItemType: db.ItemTypeTask}, ""},
		{db.TodoRow{ID: closed, Title: "Shipped change", DirectionID: direction, CreatedAt: old, DoneAt: &now, ItemType: db.ItemTypeTask}, webRepo},
		{db.TodoRow{ID: personal, Title: "Pick up supplies", DirectionID: direction, CreatedAt: old, DueAt: &now, ItemType: db.ItemTypePersonal}, ""},
	} {
		seed.row.UpdatedAt = now
		if seed.repo == "" {
			mustDo(t, st.CreateTodo(ctx, seed.row))
			continue
		}
		mustDo(t, st.CreateTodoWithRepositories(ctx, seed.row, repository.CreateBindings{
			CatalogRevision: &catalog.Revision, Repositories: []repository.TaskInput{{RepoID: seed.repo}},
		}))
	}
	// Pre-migration rows inherit direction through their parent.
	var migrated string
	mustDo(t, database.QueryRow(ctx, `UPDATE todos SET direction_stored = false WHERE id = $1 RETURNING id`, child).Scan(&migrated))
	activity := now.Add(-2 * time.Hour)
	_, err := database.LinkTodoAgent(ctx, child, "server", "agent-1", "Release Agent", "/code/app", "claude", "", old)
	mustDo(t, err)
	e := taskWorkspaceEnv(t, st)
	e.f.setSessions("server", proto.Session{
		MachineID: "server", SessionID: "agent-1", Status: proto.StatusWorking, Activity: "Running tests", ActivityAt: &activity, UpdatedAt: now,
	})
	e.s.tview.now = func() time.Time { return now }
	const boardPath = taskWorkspacePrefix + "/board"
	read := func(t *testing.T, params string) assistantwire.TodoBoardProjection {
		t.Helper()
		w := e.must(http.MethodGet, boardPath+params, "")
		var board assistantwire.TodoBoardProjection
		if err := json.Unmarshal(w.Body.Bytes(), &board); err != nil {
			t.Fatalf("decode board: %v", err)
		}
		return board
	}
	const legacyPath = "/api/v1/todos?closed_limit=1"
	legacy := e.must(http.MethodGet, legacyPath, "")
	var oldList todosList
	if err := json.Unmarshal(legacy.Body.Bytes(), &oldList); err != nil || oldList.Board == nil {
		t.Fatalf("legacy board: %s (%v)", legacy.Body, err)
	}
	board := read(t, "")
	if len(board.StatusGroups) != len(oldList.Board.StatusGroups) {
		t.Fatalf("buckets differ: %v vs %v", board.StatusGroups, oldList.Board.StatusGroups)
	}
	for i, group := range board.StatusGroups {
		oldGroup := oldList.Board.StatusGroups[i]
		oldEntries := slices.DeleteFunc(slices.Clone(oldGroup.Entries), func(entry assistantwire.TodoBoardEntry) bool {
			return entry.TodoID == personal
		})
		got, _ := json.Marshal(group.Entries)
		want, _ := json.Marshal(oldEntries)
		if group.Key != oldGroup.Key || !bytes.Equal(got, want) {
			t.Errorf("bucket %q = %s, legacy bucket %q = %s", group.Key, got, oldGroup.Key, want)
		}
	}
	if board.Counts.OpenTotal != 3 || board.Counts.Done != 1 {
		t.Fatalf("unfiltered board counts = %+v", board.Counts)
	}
	assertWorkspaceBoardBucketCounts(t, board)
	for _, test := range []struct {
		params string
		ids    []wireids.TodoID
		open   int
	}{
		{"?direction=dir_release", []wireids.TodoID{child, closed, root}, 2},
		{"?repository=repo_web", []wireids.TodoID{closed, root}, 1},
		{"?direction=dir_release&repository=repo_api", []wireids.TodoID{child}, 1},
		{"?stale=true", []wireids.TodoID{root}, 1},
		{"?stale_hours=1", []wireids.TodoID{child, recent, root}, 3},
		{"?stale_hours=96", nil, 0},
		{"?direction=dir_release&repository=repo_api&stale=true", nil, 0},
	} {
		t.Run(test.params, func(t *testing.T) {
			board := read(t, test.params)
			assertWorkspaceBoardBucketCounts(t, board)
			var ids []wireids.TodoID
			for _, group := range board.DirectionGroups {
				ids = append(ids, group.TodoIds...)
			}
			slices.Sort(ids)
			if !slices.Equal(ids, test.ids) || board.Counts.OpenTotal != test.open {
				t.Fatalf("matches = %v, open = %d, want %v, %d", ids, board.Counts.OpenTotal, test.ids, test.open)
			}
		})
	}
	if got := e.must(http.MethodGet, legacyPath, ""); !bytes.Equal(legacy.Body.Bytes(), got.Body.Bytes()) ||
		legacy.Header().Get(assistantwire.TodoRevisionHeader) != got.Header().Get(assistantwire.TodoRevisionHeader) {
		t.Fatal("board reads changed the legacy list or its revision")
	}
	stale := read(t, "?stale=true")
	setSettings(t, e.s, func(v *Settings) { v.TodosV2 = new(false) })
	if got := read(t, "?stale=true"); !reflect.DeepEqual(got, stale) {
		t.Fatalf("module board changed with the legacy v2 switch: got %+v, want %+v", got, stale)
	}
	legacyOff := e.must(http.MethodGet, "/api/v1/todos", "")
	if bytes.Contains(legacyOff.Body.Bytes(), []byte(`"board":`)) {
		t.Fatalf("module board enabled the legacy board: %s", legacyOff.Body)
	}
}

func TestTaskWorkspaceBoardRepositoryUnionPostgres(t *testing.T) {
	if !taskWorkspaceCompiled() {
		t.Skip("Task Workspace is not compiled into this build")
	}
	ctx := t.Context()
	st := repositorystore.New(todoTestDB(t))
	enableTaskWorkspaceConfig(t, st)

	const webRepo, apiRepo, outsideRepo = "repo_web", "repo_api", "repo_outside"
	catalog := repository.Catalog{Revision: 1}
	for _, id := range []string{webRepo, apiRepo, outsideRepo} {
		identity, err := repository.Parse("https://github.com/example/"+id, "")
		mustDo(t, err)
		catalog.Repositories = append(catalog.Repositories, repository.CatalogEntry{ID: id, Identity: identity})
	}
	mustDo(t, st.PutSetting(ctx, repository.CatalogKey, catalog))

	const api, outside, recent, shared, unbound, web = "todo_api", "todo_outside", "todo_recent", "todo_shared", "todo_unbound", "todo_web"
	const release, docs = "dir_release", "dir_docs"
	now := time.Now().UTC().Truncate(time.Second)
	old, fresh := now.Add(-96*time.Hour), now.Add(-time.Hour)
	asks := make(map[string]acceptAsk)
	for _, seed := range []struct {
		id, direction string
		createdAt     time.Time
		repos         []repository.TaskInput
		needsDecision bool
	}{
		{api, release, old, []repository.TaskInput{{RepoID: apiRepo}}, true},
		{outside, release, old, []repository.TaskInput{{RepoID: outsideRepo}}, true},
		{recent, release, fresh, []repository.TaskInput{{RepoID: apiRepo}}, false},
		{shared, docs, old, []repository.TaskInput{{RepoID: apiRepo}, {RepoID: webRepo}}, false},
		{unbound, release, old, nil, false},
		{web, release, old, []repository.TaskInput{{RepoID: webRepo}}, true},
	} {
		row := db.TodoRow{ID: seed.id, Title: seed.id, DirectionID: seed.direction, ItemType: db.ItemTypeTask,
			CreatedAt: seed.createdAt, UpdatedAt: now}
		if len(seed.repos) == 0 {
			mustDo(t, st.CreateTodo(ctx, row))
		} else {
			mustDo(t, st.CreateTodoWithRepositories(ctx, row, repository.CreateBindings{
				CatalogRevision: &catalog.Revision, Repositories: seed.repos,
			}))
		}
		if seed.needsDecision {
			asks[seed.id] = acceptAsk{AskedAt: now, Conclusion: true, Outcome: outcomeDecide,
				Reason: "When should we ship?", Options: []DecisionOption{{Label: "Friday"}, {Label: "Monday"}}}
			mustDo(t, st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
				TodoID: seed.id, State: reviewNeedsUser, UpdatedAt: now,
			}))
			storeTodoViewState(t, st.DB, seed.id, db.TodoStateRecord{
				Lifecycle: "open", ExecutionState: "waiting_owner", AskID: projection.DecisionAskID(now), CanWait: new(bool),
			})
		}
	}
	mustDo(t, st.PutSetting(ctx, acceptanceKey, asks))
	e := taskWorkspaceEnv(t, st)
	e.s.tview.now = func() time.Time { return now }

	for _, tc := range []struct {
		name, params string
		query        *modapi.WorkspaceBoardQuery
		ids, pending []wireids.TodoID
	}{
		{name: "unfiltered", ids: []wireids.TodoID{api, outside, recent, shared, unbound, web},
			pending: []wireids.TodoID{api, outside, web}},
		{name: "single repository", params: "?repository=repo_web", ids: []wireids.TodoID{shared, web},
			pending: []wireids.TodoID{web}},
		{name: "union", params: "?repository=repo_web&repository=repo_api", ids: []wireids.TodoID{api, recent, shared, web},
			pending: []wireids.TodoID{api, web}},
		{name: "no matches", params: "?repository=repo_missing&repository=repo_unknown"},
		{name: "direction and stale", params: "?direction=dir_release&stale=true&repository=repo_web,repo_api",
			ids: []wireids.TodoID{api, web}, pending: []wireids.TodoID{api, web}},
		{name: "legacy Go field", query: &modapi.WorkspaceBoardQuery{Repository: webRepo},
			ids: []wireids.TodoID{shared, web}, pending: []wireids.TodoID{web}},
		{name: "both Go fields", query: &modapi.WorkspaceBoardQuery{
			Repository: webRepo, Repositories: []modapi.WorkspaceRepositoryID{"", apiRepo, apiRepo},
		}, ids: []wireids.TodoID{api, recent, shared, web}, pending: []wireids.TodoID{api, web}},
		{name: "empty Go selections", query: &modapi.WorkspaceBoardQuery{Repositories: []modapi.WorkspaceRepositoryID{""}},
			ids: []wireids.TodoID{api, outside, recent, shared, unbound, web}, pending: []wireids.TodoID{api, outside, web}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var board modapi.WorkspaceBoard
			if tc.query != nil {
				got, err := (briefTodoPort{s: e.s}).WorkspaceBoard(t.Context(), *tc.query)
				mustDo(t, err)
				board = *got
			} else {
				board = workspaceConfigJSON[modapi.WorkspaceBoard](t, e, http.MethodGet, taskWorkspacePrefix+"/board"+tc.params, "")
			}
			assertWorkspaceBoardBucketCounts(t, board)

			var statusIDs, directionIDs, pendingIDs []wireids.TodoID
			for _, group := range board.StatusGroups {
				for _, entry := range group.Entries {
					statusIDs = append(statusIDs, entry.TodoID)
				}
			}
			for _, group := range board.DirectionGroups {
				if group.Counts.Total != len(group.TodoIds) {
					t.Errorf("direction %q total = %d, want %d", group.DirectionID, group.Counts.Total, len(group.TodoIds))
				}
				directionIDs = append(directionIDs, group.TodoIds...)
			}
			for _, decision := range board.PendingDecisions {
				pendingIDs = append(pendingIDs, decision.TodoID)
			}
			for _, ids := range []struct {
				projection string
				got, want  []wireids.TodoID
			}{
				{"status_groups", statusIDs, tc.ids},
				{"direction_groups", directionIDs, tc.ids},
				{"pending_decisions", pendingIDs, tc.pending},
			} {
				slices.Sort(ids.got)
				if !slices.Equal(ids.got, ids.want) {
					t.Errorf("%s task IDs = %v, want %v", ids.projection, ids.got, ids.want)
				}
			}
			wantCounts := assistantwire.TodoBoardCounts{
				OpenTotal: len(tc.ids), NeedsYou: len(tc.pending), Todo: len(tc.ids) - len(tc.pending),
			}
			if board.Counts != wantCounts {
				t.Errorf("counts = %+v, want %+v", board.Counts, wantCounts)
			}
		})
	}
}

func assertWorkspaceBoardBucketCounts(t *testing.T, board assistantwire.TodoBoardProjection) {
	t.Helper()
	totals := map[assistantwire.TodoBoardSectionKey]int{}
	for _, group := range board.StatusGroups {
		totals[group.Key] = group.TotalCount
		if group.VisibleCount != len(group.Entries) || group.VisibleCount > group.TotalCount {
			t.Errorf("bucket %s: visible=%d, entries=%d, total=%d", group.Key, group.VisibleCount, len(group.Entries), group.TotalCount)
		}
	}
	c := board.Counts
	want := assistantwire.TodoBoardCounts{
		NeedsYou: totals[boardSectionNeedsYou], CanWait: totals[boardSectionCanWait],
		InProgress: totals[boardSectionInProgress], PendingReview: totals[boardSectionPendingReview],
		Waiting: totals[boardSectionWaiting], Todo: totals[boardSectionTodo], Someday: totals[boardSectionSomeday],
		Done: totals[boardSectionDone], Cancelled: totals[boardSectionCancelled],
		OpenTotal: totals[boardSectionNeedsYou] + totals[boardSectionCanWait] + totals[boardSectionInProgress] +
			totals[boardSectionPendingReview] + totals[boardSectionWaiting] + totals[boardSectionTodo],
	}
	if c != want {
		t.Errorf("counts = %+v, want status bucket totals %+v", c, want)
	}
}

func TestTaskWorkspaceTerminalSectionUsesCorePhase(t *testing.T) {
	for _, tc := range []struct {
		phase        assistantwire.CoreTaskPhase
		before, want assistantwire.TodoBoardSectionKey
	}{
		{assistantwire.CoreTaskPhaseDone, boardSectionNeedsYou, boardSectionDone},
		{assistantwire.CoreTaskPhaseDone, boardSectionCanWait, boardSectionDone},
		{assistantwire.CoreTaskPhaseCancelled, boardSectionNeedsYou, boardSectionCancelled},
		{assistantwire.CoreTaskPhaseNeedsYou, boardSectionNeedsYou, boardSectionNeedsYou},
	} {
		row := listedTodo{stateSection: string(tc.before)}
		applyWorkspaceTerminalSection(&row, tc.phase)
		if section, _ := classifyBoardSection(row); section != tc.want {
			t.Errorf("Core %s and v2 %s: workspace section = %s, want %s", tc.phase, tc.before, section, tc.want)
		}
	}
}

func TestTaskWorkspaceBoardKeepsOpenChildrenPostgres(t *testing.T) {
	e, st := workspaceOrchestrationPostgres(t)
	ctx := t.Context()
	const (
		release = "dir_release"
		other   = "dir_other"
		root    = "todo_release"
		active  = "todo_active"
		ask     = "todo_ask"
		done    = "todo_delivered"
		cancel  = "todo_cancelled"
		survive = "todo_followup"
		cross   = "todo_other_delivery"
	)
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-96 * time.Hour)
	for _, row := range []db.TodoRow{
		{ID: root, Title: "Ship the release", DirectionID: release},
		{ID: active, Title: "Prepare the package", DirectionID: release, PartOf: root},
		{ID: ask, Title: "Pick a release date", DirectionID: release, PartOf: active, Quiet: true},
		{ID: done, Title: "Publish the notes", DirectionID: release, PartOf: active, DoneAt: &now, DoneBy: db.DoneByReview},
		{ID: cancel, Title: "Replace the old notes", DirectionID: release, PartOf: done, DoneAt: &now, DoneBy: db.DoneByCancelled},
		{ID: survive, Title: "Confirm the links", DirectionID: release, PartOf: cancel},
		{ID: cross, Title: "Deliver the other project", DirectionID: other, PartOf: root, DoneAt: &now, DoneBy: db.DoneByReview},
	} {
		row.ItemType, row.CreatedAt, row.UpdatedAt = db.ItemTypeTask, old, now
		mustDo(t, st.CreateTodo(ctx, row))
	}
	canWait := false
	for id, state := range map[string]db.TodoStateRecord{
		root:    {Lifecycle: "open", ExecutionState: "idle"},
		active:  {Lifecycle: "open", ExecutionState: "running"},
		ask:     {Lifecycle: "open", ExecutionState: "waiting_owner", AskID: projection.DecisionAskID(now), CanWait: &canWait},
		done:    {Lifecycle: "delivered", ExecutionState: "idle"},
		cancel:  {Lifecycle: "cancelled", ExecutionState: "idle"},
		survive: {Lifecycle: "open", ExecutionState: "idle"},
		cross:   {Lifecycle: "delivered", ExecutionState: "idle"},
	} {
		storeTodoViewState(t, st.DB, id, state)
	}
	setSettings(t, e.s, func(v *Settings) { v.TodosV2FoldChildren = new(true) })
	e.s.tview.now = func() time.Time { return now }
	const legacyPath = "/api/v1/todos"
	legacy := e.must(http.MethodGet, legacyPath, "")
	before := pureCoreJSON[todosList](t, legacy.Body.Bytes())
	i := slices.IndexFunc(before.Todos, func(row listedTodo) bool { return row.ID == done })
	if i == -1 || before.Todos[i].SeenAt != nil || before.Todos[i].View.Section != assistantwire.TodoListSectionJustFinished {
		t.Fatal("the delivered task must still appear unread in the legacy to-do list")
	}

	read := func(query string) assistantwire.TodoBoardProjection {
		t.Helper()
		board := workspaceConfigJSON[assistantwire.TodoBoardProjection](t, e, http.MethodGet, taskWorkspacePrefix+"/board"+query, "")
		assertWorkspaceBoardBucketCounts(t, board)
		return board
	}
	entry := func(board assistantwire.TodoBoardProjection, section assistantwire.TodoBoardSectionKey, id wireids.TodoID) assistantwire.TodoBoardEntry {
		t.Helper()
		for _, group := range board.StatusGroups {
			if group.Key != section {
				continue
			}
			for _, item := range group.Entries {
				if item.TodoID == id {
					return item
				}
			}
		}
		t.Fatalf("missing %s row %s", section, id)
		return assistantwire.TodoBoardEntry{}
	}
	def := read("")
	if item := entry(def, boardSectionInProgress, root); !slices.Contains(item.FoldedChildIds, active) || item.PartOf != "" {
		t.Fatalf("default fold changed: %+v", item)
	}
	withTree := read("?include_open_children=true")
	if c := withTree.Counts; c.OpenTotal != 4 || c.NeedsYou != 1 || c.CanWait != 0 || c.Done != 2 || c.Cancelled != 1 || c != def.Counts {
		t.Fatalf("tree counts = %+v, default counts = %+v", c, def.Counts)
	}
	if got := entry(withTree, boardSectionInProgress, active); got.PartOf != root || got.FoldedCount != 2 ||
		!slices.Equal(got.FoldedChildIds, []wireids.TodoID{done, cancel}) ||
		got.ChildSummary == nil || *got.ChildSummary != (assistantwire.TodoChildSummary{Total: 2, Open: 1, NeedsYou: 1, Done: 1}) {
		t.Errorf("active child = %+v (summary %+v)", got, got.ChildSummary)
	}
	if got := entry(withTree, boardSectionNeedsYou, ask); got.PartOf != active {
		t.Errorf("nested open task = %+v", got)
	}
	if got := entry(withTree, boardSectionTodo, survive); got.PartOf != "" {
		t.Errorf("open task under a closed parent = %+v", got)
	}
	entry(withTree, boardSectionDone, cross)
	if len(withTree.DirectionGroups) != 2 {
		t.Fatalf("directions = %+v", withTree.DirectionGroups)
	}
	for _, group := range withTree.DirectionGroups {
		if group.Counts.Done != 1 {
			t.Errorf("direction %s counts = %+v", group.DirectionID, group.Counts)
		}
	}
	if got := read("?include_open_children=true&direction=dir_release"); got.Counts.Done != 1 || got.Counts.Cancelled != 1 || got.Counts.OpenTotal != 4 {
		t.Errorf("release direction counts = %+v", got.Counts)
	}
	if got := read("?include_open_children=true&direction=dir_release&stale=true"); got.Counts.Done != 0 || got.Counts.Cancelled != 0 || got.Counts.OpenTotal != 4 {
		t.Errorf("stale direction counts = %+v", got.Counts)
	}
	setSettings(t, e.s, func(v *Settings) { v.TodosV2FoldChildren = new(false) })
	unfolded := read("?include_open_children=true")
	if got := entry(unfolded, boardSectionInProgress, active); got.PartOf != root || got.FoldedCount != 0 || unfolded.Counts != withTree.Counts {
		t.Errorf("unfolded active child = %+v, counts = %+v", got, unfolded.Counts)
	}
	entry(unfolded, boardSectionDone, done)
	setSettings(t, e.s, func(v *Settings) { v.TodosV2FoldChildren = new(true) })
	if after := e.must(http.MethodGet, legacyPath, ""); !bytes.Equal(legacy.Body.Bytes(), after.Body.Bytes()) ||
		legacy.Header().Get(assistantwire.TodoRevisionHeader) != after.Header().Get(assistantwire.TodoRevisionHeader) {
		t.Fatal("workspace board changed the legacy list or its revision")
	}
}

func TestTaskWorkspaceOffPreservesLegacyTodos(t *testing.T) {
	st := repositorystore.New(todoTestDB(t))
	if err := st.PutSetting(t.Context(), settingsKey, map[string]bool{"tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	e := taskWorkspaceEnv(t, st)
	item := e.create("A legacy to-do")
	path := "/api/v1/todos/" + item.ID
	e.must(http.MethodPatch, path, `{"notes":"From a legacy client"}`)
	restarted := taskWorkspaceEnv(t, st)
	if got := restarted.get(item.ID); got == nil || got.Notes != "From a legacy client" {
		t.Fatalf("legacy to-do after restart = %+v", got)
	}
	restarted.must(http.MethodDelete, path, "")
	if w := restarted.do(http.MethodGet, path, ""); w.Code != http.StatusNotFound {
		t.Fatalf("legacy to-do after deletion = %d %s, want 404", w.Code, w.Body)
	}
}
