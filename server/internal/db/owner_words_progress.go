package db

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ---- the progress conversation (docs/assistant/owner-utterances.md "Progress", #22923) ----

// The kinds of a response (utterance_responses.kind): the progress run's model's word for where a line stands, used
// only to order what the owner is shown.
const (
	ResponseWaitingOnYou = "waiting_on_you"
	ResponseWorking      = "working"
	ResponseAnswered     = "answered"
	ResponseNoAnswer     = "no_answer"
	ResponseSettled      = "settled"
)

// The states of a task's progress (task_workspace_tasks.progress_state): the model's word for how far it got; "" for
// none written yet.
const (
	ProgressWorking       = "working"
	ProgressWaitingOnYou  = "waiting_on_you"
	ProgressDoneForReview = "done_for_review"
	ProgressStuck         = "stuck"
)

// ProgressTask is one of the owner's open tasks as a progress run lists it: the task, its Agents' sessions that are not
// released, the Task Workspace's row of it (Opened: the triage opened it; Seen: the owner has seen it since; its
// progress as the latest run wrote it, ProgressState "" for none), the newest of the owner's lines attached to it
// (LastAt zero for none), and whether the task is quiet (todos.quiet: its Needs you is not counted).
type ProgressTask struct {
	ID, Title, Notes, Project string
	UpdatedAt                 time.Time
	Sessions                  []TriageTaskSession
	Opened, Seen, Quiet       bool
	ProgressSummary           string
	ProgressState             string
	ProgressOn                string
	ProgressAt                time.Time
	LastAt                    time.Time
	LastID                    int64
}

// ProgressTasks are the owner's open tasks (todos not marked personal and not done: most to-dos have no item type,
// #25158, as db.TriageTasks), the most recently updated first, at most limit, as ProgressTask has them.
func (d *DB) ProgressTasks(ctx context.Context, limit int) ([]ProgressTask, error) {
	rows, err := d.pool.Query(ctx, `SELECT t.id, t.title, t.notes, t.project, t.updated_at,
			w.opened_by_words_at IS NOT NULL, w.seen_at IS NOT NULL, coalesce(w.progress_summary, ''),
			coalesce(w.progress_state, ''), coalesce(w.progress_on, ''), w.progress_at, l.at, coalesce(l.id, 0), t.quiet
		FROM todos t
		LEFT JOIN task_workspace_tasks w ON w.task_id = t.id
		LEFT JOIN LATERAL (SELECT u.at, u.id FROM task_workspace_utterances x JOIN owner_utterances u ON u.id = x.utterance_id
			WHERE x.task_id = t.id ORDER BY u.at DESC, u.id DESC LIMIT 1) l ON true
		WHERE t.item_type IS DISTINCT FROM 'personal' AND t.done_at IS NULL ORDER BY t.updated_at DESC, t.id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	var out []ProgressTask
	at := map[string]int{}
	for rows.Next() {
		var t ProgressTask
		var progressAt, lastAt *time.Time
		if err := rows.Scan(&t.ID, &t.Title, &t.Notes, &t.Project, &t.UpdatedAt, &t.Opened, &t.Seen, &t.ProgressSummary,
			&t.ProgressState, &t.ProgressOn, &progressAt, &lastAt, &t.LastID, &t.Quiet); err != nil {
			rows.Close()
			return nil, err
		}
		t.UpdatedAt = t.UpdatedAt.UTC()
		if progressAt != nil {
			t.ProgressAt = progressAt.UTC()
		}
		if lastAt != nil {
			t.LastAt = lastAt.UTC()
		}
		at[t.ID] = len(out)
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	ids := make([]string, len(out))
	for i, t := range out {
		ids[i] = t.ID
	}
	agents, err := d.pool.Query(ctx, `SELECT todo_id, machine_id, session_id, title, cwd FROM todo_agents
		WHERE todo_id = ANY($1) AND released_at IS NULL ORDER BY todo_id, linked_at DESC, session_id`, ids)
	if err != nil {
		return nil, err
	}
	defer agents.Close()
	for agents.Next() {
		var id string
		var s TriageTaskSession
		if err := agents.Scan(&id, &s.MachineID, &s.SessionID, &s.Title, &s.Dir); err != nil {
			return nil, err
		}
		out[at[id]].Sessions = append(out[at[id]].Sessions, s)
	}
	return out, agents.Err()
}

// UtteranceResponseRow is what a progress run wrote for one of the owner's lines: what an Agent did with it, its kind,
// what the run read for it (Basis, a JSON object), the run and its model, and when.
type UtteranceResponseRow struct {
	UtteranceID   int64
	Summary, Kind string
	Basis         json.RawMessage
	RunID, Model  string
	UpdatedAt     time.Time
}

// ProgressLine is one of the owner's lines attached to TaskID, with the response a run wrote for it (Response.Kind ""
// for none).
type ProgressLine struct {
	OwnerUtteranceRow
	TaskID   string
	Response UtteranceResponseRow
}

// ProgressLines are, for each of tasks, its lines attached that arrived at or after since, at most perTask of the newest,
// oldest first within a task (tasks in the order given), each with its response.
func (d *DB) ProgressLines(ctx context.Context, tasks []string, since time.Time, perTask int) ([]ProgressLine, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	links, err := d.pool.Query(ctx, `SELECT task_id, utterance_id FROM (
			SELECT l.task_id, l.utterance_id, row_number() OVER (PARTITION BY l.task_id ORDER BY o.at DESC, o.id DESC) AS n
			FROM task_workspace_utterances l JOIN owner_utterances o ON o.id = l.utterance_id
			WHERE l.task_id = ANY($1) AND o.at >= $2) x WHERE n <= $3`, tasks, since.UTC(), perTask)
	if err != nil {
		return nil, err
	}
	taskOf := map[int64]string{}
	var ids []int64
	for links.Next() {
		var task string
		var id int64
		if err := links.Scan(&task, &id); err != nil {
			links.Close()
			return nil, err
		}
		taskOf[id] = task
		ids = append(ids, id)
	}
	links.Close()
	if err := links.Err(); err != nil || len(ids) == 0 {
		return nil, err
	}
	lines, err := d.ownerUtteranceRows(ctx, `SELECT `+ownerUtteranceColumns+` FROM owner_utterances WHERE id = ANY($1)
		ORDER BY at, id`, ids)
	if err != nil {
		return nil, err
	}
	responses := map[int64]UtteranceResponseRow{}
	rows, err := d.pool.Query(ctx, `SELECT utterance_id, summary, kind, basis, run_id, model, updated_at
		FROM utterance_responses WHERE utterance_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r UtteranceResponseRow
		if err := rows.Scan(&r.UtteranceID, &r.Summary, &r.Kind, &r.Basis, &r.RunID, &r.Model, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.UpdatedAt = r.UpdatedAt.UTC()
		responses[r.UtteranceID] = r
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	order := make(map[string]int, len(tasks))
	for i, t := range tasks {
		if _, ok := order[t]; !ok {
			order[t] = i
		}
	}
	out := make([]ProgressLine, 0, len(lines))
	for _, l := range lines {
		out = append(out, ProgressLine{OwnerUtteranceRow: l, TaskID: taskOf[l.ID], Response: responses[l.ID]})
	}
	slices.SortStableFunc(out, func(a, b ProgressLine) int { return cmp.Compare(order[a.TaskID], order[b.TaskID]) })
	return out, nil
}

// UnsureOwnerUtterances are the lines the triage left unsure and the owner has not sorted themselves, that arrived at
// or after since, newest first, at most limit.
func (d *DB) UnsureOwnerUtterances(ctx context.Context, since time.Time, limit int) ([]OwnerUtteranceRow, error) {
	return d.ownerUtteranceRows(ctx, `SELECT `+ownerUtteranceColumns+` FROM owner_utterances
		WHERE triage = 'unsure' AND corrected = '' AND at >= $1 ORDER BY at DESC, id DESC LIMIT $2`, since.UTC(), limit)
}

// SuggestedOwnerUtterances are the lines the triage left as a suggestion the owner has not settled, from since on,
// oldest first, at most limit: a suggested new task (triage suggest:<title>) and the lines that join it (joins:<id>).
func (d *DB) SuggestedOwnerUtterances(ctx context.Context, since time.Time, limit int) ([]OwnerUtteranceRow, error) {
	return d.ownerUtteranceRows(ctx, `SELECT `+ownerUtteranceColumns+` FROM owner_utterances
		WHERE (triage LIKE 'suggest:%' OR triage LIKE 'joins:%') AND corrected = '' AND at >= $1 ORDER BY at, id LIMIT $2`,
		since.UTC(), limit)
}

// TaskProgressRow is a task's rolling progress as a run wrote it: its summary, state, what it is stuck on or waits for,
// the run and when.
type TaskProgressRow struct {
	Summary, State, On, RunID string
	At                        time.Time
}

// ProgressWrite is what a progress run wrote for the task TaskID: the responses to its lines (each replaces the line's
// earlier one) and, when Progress is set, its progress.
type ProgressWrite struct {
	TaskID    string
	Responses []UtteranceResponseRow
	Progress  *TaskProgressRow
}

// WriteProgress records w in one transaction. A line that is gone (the queue's retention, a deleted conversation) is
// ErrUtteranceMissing, and nothing is written.
func (d *DB) WriteProgress(ctx context.Context, w ProgressWrite) error {
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		for _, r := range w.Responses {
			basis := r.Basis
			if len(basis) == 0 {
				basis = json.RawMessage(`{}`)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO utterance_responses (utterance_id, summary, kind, basis, run_id, model, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
				ON CONFLICT (utterance_id) DO UPDATE SET summary = EXCLUDED.summary, kind = EXCLUDED.kind, basis = EXCLUDED.basis,
					run_id = EXCLUDED.run_id, model = EXCLUDED.model, updated_at = EXCLUDED.updated_at`,
				r.UtteranceID, r.Summary, r.Kind, basis, r.RunID, r.Model, r.UpdatedAt.UTC()); err != nil {
				return err
			}
		}
		if p := w.Progress; p != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO task_workspace_tasks (task_id, progress_summary, progress_state, progress_on,
					progress_at, progress_run) VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (task_id) DO UPDATE SET progress_summary = EXCLUDED.progress_summary,
					progress_state = EXCLUDED.progress_state, progress_on = EXCLUDED.progress_on,
					progress_at = EXCLUDED.progress_at, progress_run = EXCLUDED.progress_run`,
				w.TaskID, p.Summary, p.State, p.On, p.At.UTC(), p.RunID); err != nil {
				return err
			}
		}
		return nil
	})
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23503" { // foreign_key_violation: the line is gone
		return ErrUtteranceMissing
	}
	return err
}

// TaskWorkspaceProgressRow holds a task's latest rolling progress and lane session from task_workspace_tasks.
type TaskWorkspaceProgressRow struct {
	TaskID          string
	ProgressSummary string
	ProgressState   string
	ProgressOn      string
	ProgressAt      time.Time
	LaneMachineID   string
	LaneSessionID   string
}

// ListTaskWorkspaceProgress reads task_workspace_tasks rows for the listed task IDs in one batched query.
func (d *DB) ListTaskWorkspaceProgress(ctx context.Context, taskIDs []string) (map[string]TaskWorkspaceProgressRow, error) {
	if len(taskIDs) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(taskIDs))
	seen := make(map[string]struct{}, len(taskIDs))
	for _, id := range taskIDs {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT task_id, coalesce(progress_summary, ''), coalesce(progress_state, ''),
			coalesce(progress_on, ''), progress_at, coalesce(lane_machine_id, ''), coalesce(lane_session_id, '')
		FROM task_workspace_tasks WHERE task_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]TaskWorkspaceProgressRow, len(ids))
	for rows.Next() {
		var r TaskWorkspaceProgressRow
		var progressAt *time.Time
		if err := rows.Scan(&r.TaskID, &r.ProgressSummary, &r.ProgressState, &r.ProgressOn,
			&progressAt, &r.LaneMachineID, &r.LaneSessionID); err != nil {
			return nil, err
		}
		if progressAt != nil {
			r.ProgressAt = progressAt.UTC()
		}
		out[r.TaskID] = r
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
