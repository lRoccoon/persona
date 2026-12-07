package taskapp_test

import (
	"net/http"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestTaskWorkspaceHistoryPostgres(t *testing.T) {
	const module = "task-workspace"
	if !slices.ContainsFunc(kernel.Builtin(), func(m modapi.Module) bool { return m.Info().ID == module }) {
		t.Skip("Task Workspace is not compiled into this build")
	}
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(database.TruncateForTest(ctx))
	store := repositorystore.New(database)
	const release = "dir_release"
	const directionLabel = "Release Readiness"
	must(store.PutSetting(ctx, "assistant", map[string]any{"tasks_kernel": true, "todos_v2": false, "leaders": []string{release}}))
	must(store.PutSetting(ctx, "modules", assistant.ModuleSwitch{Enabled: []string{module}}))
	must(store.PutSetting(ctx, "assistant.directions", map[string]map[string]string{release: {"name": directionLabel}}))
	const web, api, docs = "repo_web", "repo_api", "repo_docs"
	catalog := repository.Catalog{Revision: 1}
	for id, path := range map[string]string{web: "web-ui", api: "api-tools", docs: "docs-site"} {
		identity, err := repository.Parse("https://github.com/example/"+path, "")
		must(err)
		catalog.Repositories = append(catalog.Repositories, repository.CatalogEntry{ID: id, Identity: identity})
	}
	must(store.PutSetting(ctx, repository.CatalogKey, catalog))

	const root, parentTitle = "todo_history_parent", "Coordinate rollout"
	const alpha, beta, gamma, fallback = "todo_history_alpha", "todo_history_beta", "todo_history_gamma", "todo_history_fallback"
	const cancelled, misc = "todo_history_cancelled", "todo_history_misc"
	completed := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	latest := completed.Add(3 * time.Hour)
	fallbackTime := completed.Add(2 * time.Hour)
	for _, seed := range []struct {
		row   db.TodoRow
		repos []repository.TaskInput
	}{
		{row: db.TodoRow{ID: root, Title: parentTitle, DirectionID: release, UpdatedAt: completed}},
		{row: db.TodoRow{ID: alpha, Title: "Build manifest", PartOf: root, UpdatedAt: latest, DoneAt: &completed}, repos: []repository.TaskInput{{RepoID: web}}},
		{row: db.TodoRow{ID: beta, Title: "Publish package", PartOf: root, UpdatedAt: latest, DoneAt: &completed}, repos: []repository.TaskInput{{RepoID: web}, {RepoID: api}}},
		{row: db.TodoRow{ID: gamma, Title: "Sign artifacts", PartOf: root, UpdatedAt: completed, DoneAt: &completed}},
		{row: db.TodoRow{ID: fallback, Title: "Archive notes", PartOf: root, CreatedAt: fallbackTime, DoneAt: &fallbackTime}, repos: []repository.TaskInput{{RepoID: docs}}},
		{row: db.TodoRow{ID: cancelled, Title: "Retire old build", PartOf: root, UpdatedAt: latest, DoneAt: &completed, DoneBy: db.DoneByCancelled}},
		{row: db.TodoRow{ID: misc, Title: "Tidy loose ends", UpdatedAt: completed, DoneAt: &completed}},
		{row: db.TodoRow{ID: "todo_history_personal", Title: "Buy milk", DirectionID: release, UpdatedAt: completed, DoneAt: &completed, ItemType: db.ItemTypePersonal}},
	} {
		row := seed.row
		if row.ItemType == "" {
			row.ItemType = db.ItemTypeTask
		}
		if row.CreatedAt.IsZero() {
			row.CreatedAt = completed.Add(-time.Hour)
		}
		if len(seed.repos) == 0 {
			must(store.CreateTodo(ctx, row))
		} else {
			must(store.CreateTodoWithRepositories(ctx, row, repository.CreateBindings{
				CatalogRevision: &catalog.Revision, Repositories: seed.repos,
			}))
		}
	}
	// A child created by a manager before explicit direction ownership inherits from its parent.
	var inherited int
	must(database.QueryRow(ctx, `WITH legacy AS (UPDATE todos SET direction_stored = false WHERE part_of = $1 RETURNING id)
		SELECT count(*) FROM legacy`, root).Scan(&inherited))
	if inherited != 5 {
		t.Fatalf("seeded %d inherited children, want 5", inherited)
	}
	svc := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store },
		ModulesOff: assistant.ReadModuleSwitch(ctx, store, t.Logf), Logf: t.Logf})
	const prefix = modapi.TaskWorkspacePath
	read := func(t *testing.T, query string) modapi.WorkspaceHistoryPage {
		t.Helper()
		return request[modapi.WorkspaceHistoryPage](t, svc, http.MethodGet, prefix+"/history?"+query, "full", nil, 200)
	}
	readBoard := func(query string) modapi.WorkspaceBoard {
		t.Helper()
		return request[modapi.WorkspaceBoard](t, svc, http.MethodGet, prefix+"/board?include_open_children=true&direction="+release+query, "full", nil, 200)
	}
	doneIDs := []modapi.WorkspaceTaskID{alpha, beta, fallback, gamma}
	board := readBoard("")
	if len(board.DirectionGroups) != 1 || board.DirectionGroups[0].DirectionID != release || board.DirectionGroups[0].Counts.Done != len(doneIDs) {
		t.Fatalf("board direction groups = %+v", board.DirectionGroups)
	}
	for _, group := range board.StatusGroups {
		if group.Key == w.TodoBoardSectionKeyDone && (group.TotalCount != len(doneIDs) || len(group.Entries) != 0) {
			t.Fatalf("board should count the folded children without entries: %+v", group)
		}
		for _, entry := range group.Entries {
			if entry.TodoID == root && (!slices.Contains(entry.FoldedChildIds, wireids.TodoID(alpha)) || entry.FoldedCount != len(doneIDs)+1) {
				t.Fatalf("board parent lacks folded history: %+v", entry)
			}
		}
	}

	direction := "direction=" + release
	for _, tc := range []struct {
		name, query string
		want        []modapi.WorkspaceTaskID
	}{
		{"all folded children", "status=done&" + direction, doneIDs},
		{"all directions by default", "", []modapi.WorkspaceTaskID{alpha, beta, fallback, gamma, misc}},
		{"uncategorized", "direction=__uncategorized__", []modapi.WorkspaceTaskID{misc}},
		{"cancelled child", "status=cancelled&" + direction, []modapi.WorkspaceTaskID{cancelled}},
		{"single repository", "repository=repo_api", []modapi.WorkspaceTaskID{beta}},
		{"repository union", direction + "&repository=repo_web,repo_api&repository=repo_docs&repository=repo_web", []modapi.WorkspaceTaskID{alpha, beta, fallback}},
		{"no matching repository", "repository=repo_missing", nil},
		{"title search", direction + "&q=+mAnIfEst+", []modapi.WorkspaceTaskID{alpha}},
		{"parent search outside repository filter", direction + "&repository=repo_api&q=ROLLout", []modapi.WorkspaceTaskID{beta}},
		{"direction search", "q=rEaDiNeSS", doneIDs},
		{"repository label search", direction + "&q=API-TOOLS", []modapi.WorkspaceTaskID{beta}},
		{"no matches", "direction=dir_missing", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := read(t, tc.query)
			var got []modapi.WorkspaceTaskID
			for _, item := range page.Items {
				got = append(got, item.ID)
			}
			if page.Items == nil || !slices.Equal(got, tc.want) || page.TotalCount != len(tc.want) || page.NextCursor != "" {
				t.Fatalf("history = %+v, want %v", page, tc.want)
			}
		})
	}
	repoBoard := readBoard("&repository=repo_web,repo_api&repository=repo_docs")
	if total := read(t, direction+"&repository=repo_web,repo_api&repository=repo_docs").TotalCount; total != repoBoard.DirectionGroups[0].Counts.Done {
		t.Fatalf("repository history count = %d, board = %+v", total, repoBoard.DirectionGroups)
	}
	var cursor string
	for i, id := range doneIDs {
		params := direction + "&limit=1"
		if cursor != "" {
			params += "&cursor=" + url.QueryEscape(cursor)
		}
		page := read(t, params)
		if len(page.Items) != 1 || page.Items[0].ID != id || page.TotalCount != len(doneIDs) || (page.NextCursor != "") != (i+1 < len(doneIDs)) {
			t.Fatalf("page %d = %+v, want task %s", i+1, page, id)
		}
		item := page.Items[0]
		if item.Phase != modapi.WorkspaceHistoryDone || item.DirectionID != release || item.DirectionLabel != directionLabel || item.PartOf != root || item.ParentTitle != parentTitle {
			t.Errorf("history item lost phase or context: %+v", item)
		}
		if id == fallback && !item.UpdatedAt.Equal(fallbackTime) {
			t.Errorf("fallback timestamp = %s, want %s", item.UpdatedAt, fallbackTime)
		}
		cursor = page.NextCursor
	}
	stopped := read(t, "status=cancelled&"+direction).Items
	if len(stopped) != 1 || stopped[0].Phase != modapi.WorkspaceHistoryCancelled || stopped[0].PartOf != root || stopped[0].ParentTitle != parentTitle {
		t.Fatalf("cancelled history = %+v", stopped)
	}
	request[struct{}](t, svc, http.MethodGet, prefix+"/history?cursor=bad", "full", nil, http.StatusBadRequest)
	request[struct{}](t, svc, http.MethodGet, prefix+"/history", "read", nil, http.StatusForbidden)
	off := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, ModulesOff: []string{module}})
	request[struct{}](t, off, http.MethodGet, prefix+"/history", "full", nil, http.StatusNotFound)
}
