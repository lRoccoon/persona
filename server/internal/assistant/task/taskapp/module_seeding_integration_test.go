package taskapp_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
)

const tasksKernelSeededKey = "modules.tasks_kernel_seeded"

func TestTaskModuleGrandfatheringPostgres(t *testing.T) {
	store := taskModulePostgresStore(t)
	const personal = "personal-todos"
	const workspace = "task-workspace"
	const personalTodo = `INSERT INTO todos (id, title, item_type) VALUES ('personal', 'Personal', 'personal')`
	const outsideDirection = `INSERT INTO assistant_outside_directions (direction_id) VALUES ('outside')`
	both := modapi.TasksExperimentModules()

	for _, tc := range []struct {
		name     string
		rows     string
		settings string
		notes    string
		want     []string
	}{
		{name: "explicit personal to-do", rows: personalTodo, want: []string{personal}},
		{name: "legacy due time", rows: `INSERT INTO todos (id, title, due_at) VALUES ('due', 'Due', now())`, want: []string{personal}},
		{name: "legacy due date", rows: `INSERT INTO todos (id, title, due_date) VALUES ('due', 'Due', current_date)`, want: []string{personal}},
		{name: "legacy reminder", rows: `INSERT INTO todos (id, title, remind_at) VALUES ('reminder', 'Reminder', now())`, want: []string{personal}},
		{name: "legacy someday", rows: `INSERT INTO todos (id, title, someday_until) VALUES ('someday', 'Someday', now())`, want: []string{personal}},
		{name: "captured personal item", rows: `INSERT INTO todos (id, title) VALUES ('captured', 'Captured');
			INSERT INTO pt_items (todo_id) VALUES ('captured')`, want: []string{personal}},
		{name: "Reminders import ledger", rows: `INSERT INTO todo_imports (source, external_id, fingerprint, created_at, updated_at)
			VALUES ('reminders', 'removed-item', 'fingerprint', now(), now())`, want: []string{personal}},
		{name: "leaders", settings: `,"leaders":["leader"]`, want: []string{workspace}},
		{name: "direction notes", notes: `{"former-leader":{"notes":"Keep the release checklist current"}}`, want: []string{workspace}},
		{name: "outside direction", rows: outsideDirection, want: []string{workspace}},
		{name: "child task", rows: `INSERT INTO todos (id, title, part_of) VALUES ('child', 'Child', 'parent')`, want: []string{workspace}},
		{name: "attention preference row", rows: `INSERT INTO tw_attention_prefs VALUES (true, 0)`, want: []string{workspace}},
		{name: "owner words triage", settings: `,"owner_words_triage_enabled":true`, want: []string{workspace}},
		{name: "pending review SLA", settings: `,"todos_v2_pending_review_sla_hours":0`, want: []string{workspace}},
		{name: "can wait SLA", settings: `,"todos_v2_can_wait_sla_hours":72`, want: []string{workspace}},
		{name: "digest window", settings: `,"todos_v2_digest_window_minutes":30`, want: []string{workspace}},
		{name: "quiet hours", settings: `,"todos_v2_quiet_hours":"22:00-08:00"`, want: []string{workspace}},
		{name: "default preferences and cleared notes", settings: `,"owner_words_triage_enabled":false,
			"todos_v2_pending_review_sla_hours":24,"todos_v2_can_wait_sla_hours":48,
			"todos_v2_digest_window_minutes":0,"todos_v2_quiet_hours":" "`,
			notes: `{"former-leader":{"notes":"  ","notes_in_effect":"Old notes"}}`},
		{name: "scheduled tasks, asks and concerns", rows: `INSERT INTO todos (id, title, item_type, kind, part_of, origin, plan_id, external_run, due_at) VALUES
			('flat', 'Flat task', 'task', '', '', '', '', NULL, now()),
			('ask:old', 'Old ask', 'personal', '', '', '', '', NULL, now()),
			('todo_ask_current', 'Ask', NULL, '', '', '', '', NULL, now()),
			('concern', 'Concern', 'personal', 'concern', 'parent', '', '', NULL, now()),
			('origin', 'Task from a conversation', NULL, '', '', 'conversation', '', NULL, now()),
			('planned', 'Planned task', NULL, '', '', '', 'plan', NULL, now()),
			('external', 'External run', NULL, '', '', '', '', '{"source":"workflow","run_id":"example"}', now()),
			('managed', 'Agent task', NULL, '', '', '', '', NULL, now());
			INSERT INTO todo_agents (todo_id, machine_id, session_id, linked_at) VALUES ('managed', 'machine', 'session', now())`},
		{name: "both modules", rows: personalTodo + "; " + outsideDirection, want: both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			mustSeedSetting(t, store.TruncateForTest(ctx))
			mustSeedSetting(t, store.PutSetting(ctx, "assistant", json.RawMessage(`{"tasks_kernel":true`+tc.settings+`}`)))
			if tc.notes != "" {
				mustSeedSetting(t, store.PutSetting(ctx, "assistant.directions", json.RawMessage(tc.notes)))
			}
			if tc.rows != "" {
				seedTaskModuleRows(t, store, tc.rows)
			}
			var stored *assistant.ModuleSwitch
			if len(tc.want) > 0 {
				stored = &assistant.ModuleSwitch{Disabled: []string{}, Enabled: tc.want}
			}
			checkTaskModuleBoot(t, store, tc.want, stored, true)
		})
	}

	t.Run("empty boot stays off when data arrives later", func(t *testing.T) {
		ctx := t.Context()
		mustSeedSetting(t, store.TruncateForTest(ctx))
		mustSeedSetting(t, store.PutSetting(ctx, "assistant", json.RawMessage(`{"tasks_kernel":true}`)))
		checkTaskModuleBoot(t, store, nil, nil, true)
		seedTaskModuleRows(t, store, personalTodo+"; "+outsideDirection)
		checkTaskModuleBoot(t, store, nil, nil, true)
	})

	t.Run("repository bindings and workspace naming stay in core", func(t *testing.T) {
		ctx := t.Context()
		mustSeedSetting(t, store.TruncateForTest(ctx))
		mustSeedSetting(t, store.PutSetting(ctx, "assistant", json.RawMessage(`{"tasks_kernel":true,"task_workspace_preference":"prefer-new"}`)))
		identity, err := repository.Parse("https://github.com/example/project", "")
		mustSeedSetting(t, err)
		catalog := repository.Catalog{Revision: 1, Repositories: []repository.CatalogEntry{{ID: "repo_example", Identity: identity}}}
		mustSeedSetting(t, store.PutSetting(ctx, repository.CatalogKey, catalog))
		mustSeedSetting(t, store.CreateTodoWithRepositories(ctx, db.TodoRow{ID: "flat", Title: "Flat task", ItemType: db.ItemTypeTask},
			repository.CreateBindings{CatalogRevision: &catalog.Revision, Repositories: []repository.TaskInput{{RepoID: "repo_example"}}}))
		_, err = store.SetTodoWorkspaceRules(ctx, "flat", 0, json.RawMessage(`{"branch_template":"review/{task-id}"}`))
		mustSeedSetting(t, err)
		checkTaskModuleBoot(t, store, nil, nil, true)
	})

	t.Run("explicit opt-out wins and inherited choice survives deletion", func(t *testing.T) {
		ctx := t.Context()
		mustSeedSetting(t, store.TruncateForTest(ctx))
		mustSeedSetting(t, store.PutSetting(ctx, "assistant", json.RawMessage(`{"tasks_kernel":true}`)))
		mustSeedSetting(t, store.PutSetting(ctx, "modules", assistant.ModuleSwitch{Disabled: []string{workspace}}))
		seedTaskModuleRows(t, store, personalTodo+"; "+outsideDirection)
		stored := &assistant.ModuleSwitch{Disabled: []string{workspace}, Enabled: []string{personal}}
		checkTaskModuleBoot(t, store, stored.Enabled, stored, true)
		seedTaskModuleRows(t, store, `DELETE FROM todos; DELETE FROM assistant_outside_directions`)
		checkTaskModuleBoot(t, store, stored.Enabled, stored, true)
	})

	t.Run("probe failure keeps modules on for one boot and retries", func(t *testing.T) {
		ctx := t.Context()
		mustSeedSetting(t, store.TruncateForTest(ctx))
		mustSeedSetting(t, store.PutSetting(ctx, "assistant", json.RawMessage(`{"tasks_kernel":true}`)))
		seedTaskModuleRows(t, store, personalTodo)
		seedTaskModuleRows(t, store, `ALTER TABLE pt_items RENAME TO pt_items_unavailable`)
		defer seedTaskModuleRows(t, store, `ALTER TABLE IF EXISTS pt_items_unavailable RENAME TO pt_items`)
		checkTaskModuleBoot(t, store, both, nil, false)
		seedTaskModuleRows(t, store, `ALTER TABLE pt_items_unavailable RENAME TO pt_items`)
		stored := &assistant.ModuleSwitch{Disabled: []string{}, Enabled: []string{personal}}
		checkTaskModuleBoot(t, store, stored.Enabled, stored, true)
	})

	t.Run("a rejected marker rolls back the saved switch", func(t *testing.T) {
		ctx := t.Context()
		mustSeedSetting(t, store.TruncateForTest(ctx))
		mustSeedSetting(t, store.PutSetting(ctx, "assistant", json.RawMessage(`{"tasks_kernel":true}`)))
		seedTaskModuleRows(t, store, personalTodo+"; "+outsideDirection)
		seedTaskModuleRows(t, store, `ALTER TABLE settings ADD CONSTRAINT delay_seed CHECK (key <> 'modules.tasks_kernel_seeded')`)
		defer seedTaskModuleRows(t, store, `ALTER TABLE settings DROP CONSTRAINT IF EXISTS delay_seed`)
		checkTaskModuleBoot(t, store, both, nil, false)
		seedTaskModuleRows(t, store, `ALTER TABLE settings DROP CONSTRAINT delay_seed`)
		checkTaskModuleBoot(t, store, both, &assistant.ModuleSwitch{Disabled: []string{}, Enabled: both}, true)
	})

	t.Run("Task Kernel off leaves existing usage unevaluated", func(t *testing.T) {
		ctx := t.Context()
		mustSeedSetting(t, store.TruncateForTest(ctx))
		seedTaskModuleRows(t, store, personalTodo+"; "+outsideDirection)
		checkTaskModuleBoot(t, store, nil, nil, false)
		mustSeedSetting(t, store.PutSetting(ctx, "assistant", json.RawMessage(`{"tasks_kernel":false,"leaders":["leader"]}`)))
		checkTaskModuleBoot(t, store, nil, nil, false)
		mustSeedSetting(t, store.PutSetting(ctx, "assistant", json.RawMessage(`{"tasks_kernel":true}`)))
		checkTaskModuleBoot(t, store, both, &assistant.ModuleSwitch{Disabled: []string{}, Enabled: both}, true)
	})
}

func taskModulePostgresStore(t *testing.T) *repositorystore.Store {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	database, err := db.Open(t.Context(), dsn, db.ManagerSet)
	mustSeedSetting(t, err)
	t.Cleanup(database.Close)
	return repositorystore.New(database)
}

func seedTaskModuleRows(t *testing.T, store *repositorystore.Store, sql string) {
	t.Helper()
	ctx := t.Context()
	mustSeedSetting(t, store.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql)
		return err
	}))
}

func checkTaskModuleBoot(t *testing.T, store *repositorystore.Store, active []string, stored *assistant.ModuleSwitch, seeded bool) {
	t.Helper()
	ctx := t.Context()
	off := assistant.ReadModuleSwitch(ctx, store, t.Logf)
	for _, id := range modapi.TasksExperimentModules() {
		if on := !slices.Contains(off, id); on != slices.Contains(active, id) {
			t.Errorf("%s active on startup = %v, want active modules %v", id, on, active)
		}
	}
	var raw json.RawMessage
	found, err := store.Setting(ctx, "modules", &raw)
	mustSeedSetting(t, err)
	if found != (stored != nil) {
		t.Errorf("stored modules = %s (found %v), want %+v", raw, found, stored)
	} else if found {
		var got assistant.ModuleSwitch
		mustSeedSetting(t, json.Unmarshal(raw, &got))
		var fields map[string]json.RawMessage
		mustSeedSetting(t, json.Unmarshal(raw, &fields))
		if !slices.Equal(got.Disabled, stored.Disabled) || !slices.Equal(got.Enabled, stored.Enabled) ||
			len(fields) != 2 || got.Disabled == nil {
			t.Errorf("stored modules = %s, want disabled and enabled arrays %+v", raw, stored)
		}
	}
	var done bool
	found, err = store.Setting(ctx, tasksKernelSeededKey, &done)
	mustSeedSetting(t, err)
	if found != seeded || done != seeded {
		t.Errorf("completion setting = %v (found %v), want %v", done, found, seeded)
	}
}

func mustSeedSetting(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
