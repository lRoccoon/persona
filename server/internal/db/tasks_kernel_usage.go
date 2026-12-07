package db

import "context"

// TasksKernelModuleUsage reports saved usage that can seed the two optional Tasks Kernel modules.
type TasksKernelModuleUsage struct {
	HasPersonalTodos bool
	HasTaskWorkspace bool
}

// TasksKernelModuleUsage checks for historical usage in a single query without loading to-do rows.
func (d *DB) TasksKernelModuleUsage(ctx context.Context) (TasksKernelModuleUsage, error) {
	var usage TasksKernelModuleUsage
	err := d.pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM pt_items)
		OR EXISTS (SELECT 1 FROM todo_imports)
		OR EXISTS (
			SELECT 1 FROM todos t
			WHERE t.kind <> 'concern' AND t.id NOT LIKE 'ask:%' AND NOT starts_with(t.id, 'todo_ask_')
			AND (t.item_type = 'personal' OR (
				t.item_type IS DISTINCT FROM 'task'
				AND t.origin = '' AND t.plan_id = '' AND t.external_run IS NULL
				AND (t.due_at IS NOT NULL OR t.due_date IS NOT NULL OR t.remind_at IS NOT NULL OR t.someday_until IS NOT NULL)
				AND NOT EXISTS (SELECT 1 FROM todo_agents a WHERE a.todo_id = t.id)
			))
		),
		EXISTS (SELECT 1 FROM assistant_outside_directions)
		OR EXISTS (SELECT 1 FROM tw_attention_prefs)
		OR EXISTS (SELECT 1 FROM todos WHERE kind <> 'concern' AND part_of <> '')`).
		Scan(&usage.HasPersonalTodos, &usage.HasTaskWorkspace)
	return usage, err
}
