package db

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- the triage of the owner's words into the Task Workspace (docs/assistant/owner-utterances.md "Triage") ----

// Who attached a line to its task (task_workspace_utterances.attached_by).
const (
	TaskWordsByTriage = "triage"
	TaskWordsByOwner  = "owner"
)

// TaskWordsLink attaches the line UtteranceID to the task TaskID: by the triage or the owner, Opened when the line opened
// the task, At when it was attached.
type TaskWordsLink struct {
	UtteranceID int64
	TaskID      string
	By          string
	Opened      bool
	At          time.Time
}

// TaskWordsOpened is a task the triage opened for a line: when, and the lane (an Agent's session) it was opened in,
// both empty for none.
type TaskWordsOpened struct {
	TaskID                   string
	At                       time.Time
	LaneMachine, LaneSession string
}

// OwnerUtteranceSorting is one line's triage result with what it attaches in the Task Workspace: Link for a line that
// belongs to a task (nil for not_task and unsure: a link the triage made before goes), Opened for a task it opened.
type OwnerUtteranceSorting struct {
	Triage OwnerUtteranceTriage
	Link   *TaskWordsLink
	Opened *TaskWordsOpened
}

// SortOwnerUtteranceInto records s in one transaction: the line's triage (as SortOwnerUtterance), its link, and the task
// it opened. ErrUtteranceMissing and ErrUtteranceCorrected as SortOwnerUtterance, with nothing written; a link the owner
// made is never replaced.
func (d *DB) SortOwnerUtteranceInto(ctx context.Context, s OwnerUtteranceSorting) error {
	t := s.Triage
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var corrected bool
		err := tx.QueryRow(ctx, `SELECT corrected <> '' FROM owner_utterances WHERE id = $1 FOR UPDATE`, t.ID).Scan(&corrected)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrUtteranceMissing
		case err != nil:
			return err
		case corrected:
			return ErrUtteranceCorrected
		}
		if _, err := tx.Exec(ctx, `UPDATE owner_utterances SET triage_state = $2, triage = $3, triage_reason = $4,
				triage_model = $5, triage_prompt_version = $6, triaged_at = $7 WHERE id = $1`,
			t.ID, t.State, t.Triage, t.Reason, t.Model, t.PromptVersion, t.At.UTC()); err != nil {
			return err
		}
		if s.Link == nil {
			_, err := tx.Exec(ctx, `DELETE FROM task_workspace_utterances WHERE utterance_id = $1 AND attached_by <> $2`,
				t.ID, TaskWordsByOwner)
			return err
		}
		if err := putTaskWordsLink(ctx, tx, *s.Link, false); err != nil {
			return err
		}
		if o := s.Opened; o != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO task_workspace_tasks (task_id, opened_by_words_at, lane_machine_id, lane_session_id)
				VALUES ($1, $2, $3, $4) ON CONFLICT (task_id) DO NOTHING`, o.TaskID, o.At.UTC(), o.LaneMachine, o.LaneSession); err != nil {
				return err
			}
		}
		return nil
	})
}

// putTaskWordsLink attaches l's line to its task, over a link before it unless that one is the owner's (owner: the
// owner's correction, which replaces any).
func putTaskWordsLink(ctx context.Context, tx pgx.Tx, l TaskWordsLink, owner bool) error {
	_, err := tx.Exec(ctx, `INSERT INTO task_workspace_utterances (utterance_id, task_id, attached_by, opened, at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (utterance_id) DO UPDATE SET task_id = EXCLUDED.task_id, attached_by = EXCLUDED.attached_by,
			opened = EXCLUDED.opened, at = EXCLUDED.at
		WHERE $6 OR task_workspace_utterances.attached_by <> 'owner'`, l.UtteranceID, l.TaskID, l.By, l.Opened, l.At.UTC(), owner)
	return err
}

// OwnerUtteranceCorrection is the owner's own sorting of the line ID: Corrected in the triage's form (task:<id>,
// new:<id> or not_task), and TaskID the task it names ("" for not_task), at At.
type OwnerUtteranceCorrection struct {
	ID        int64
	Corrected string
	TaskID    string
	At        time.Time
}

// CorrectOwnerUtterance records the owner's correction c and attaches the line to the task it names (or takes it off
// any task for not_task), in one transaction: ErrUtteranceMissing when there is no such line. A later triage never
// overwrites it.
func (d *DB) CorrectOwnerUtterance(ctx context.Context, c OwnerUtteranceCorrection) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `UPDATE owner_utterances SET corrected = $2, corrected_at = $3 WHERE id = $1 RETURNING id`,
			c.ID, c.Corrected, c.At.UTC()).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUtteranceMissing
		}
		if err != nil {
			return err
		}
		if c.TaskID == "" {
			_, err := tx.Exec(ctx, `DELETE FROM task_workspace_utterances WHERE utterance_id = $1`, c.ID)
			return err
		}
		return putTaskWordsLink(ctx, tx, TaskWordsLink{UtteranceID: c.ID, TaskID: c.TaskID, By: TaskWordsByOwner, At: c.At}, true)
	})
}

// PendingOwnerUtterances are the lines still waiting for a triage that arrived at or after since and that the owner has
// not sorted themselves, newest first, at most limit.
func (d *DB) PendingOwnerUtterances(ctx context.Context, since time.Time, limit int) ([]OwnerUtteranceRow, error) {
	return d.ownerUtteranceRows(ctx, `SELECT `+ownerUtteranceColumns+` FROM owner_utterances
		WHERE triage_state = 'pending' AND corrected = '' AND at >= $1 ORDER BY at DESC, id DESC LIMIT $2`, since.UTC(), limit)
}

// PendingOwnerUtteranceCount is how many lines PendingOwnerUtterances would read without a limit.
func (d *DB) PendingOwnerUtteranceCount(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := d.pool.QueryRow(ctx, `SELECT count(*) FROM owner_utterances
		WHERE triage_state = 'pending' AND corrected = '' AND at >= $1`, since.UTC()).Scan(&n)
	return n, err
}

// OwnerUtteranceCorrections are the owner's latest corrections, newest first, at most limit.
func (d *DB) OwnerUtteranceCorrections(ctx context.Context, limit int) ([]OwnerUtteranceRow, error) {
	return d.ownerUtteranceRows(ctx, `SELECT `+ownerUtteranceColumns+` FROM owner_utterances
		WHERE corrected <> '' ORDER BY corrected_at DESC, id DESC LIMIT $1`, limit)
}

// TaskOwnerUtterances are the lines attached to the task, oldest first.
func (d *DB) TaskOwnerUtterances(ctx context.Context, task string) ([]OwnerUtteranceRow, error) {
	return d.ownerUtteranceRows(ctx, `SELECT `+ownerUtteranceColumns+` FROM owner_utterances
		WHERE id IN (SELECT utterance_id FROM task_workspace_utterances WHERE task_id = $1) ORDER BY at, id`, task)
}

func (d *DB) ownerUtteranceRows(ctx context.Context, query string, args ...any) ([]OwnerUtteranceRow, error) {
	rows, err := d.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OwnerUtteranceRow
	for rows.Next() {
		r, err := scanOwnerUtterance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TaskWordsLine is one line attached to a task, as the triage shows a task's latest words.
type TaskWordsLine struct {
	TaskID string
	At     time.Time
	Text   string
}

// LatestTaskWords are, for each of tasks, its perTask latest attached lines, newest first within a task.
func (d *DB) LatestTaskWords(ctx context.Context, tasks []string, perTask int) ([]TaskWordsLine, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT task_id, at, text FROM (
			SELECT l.task_id, u.at, u.text, row_number() OVER (PARTITION BY l.task_id ORDER BY u.at DESC, u.id DESC) AS n
			FROM task_workspace_utterances l JOIN owner_utterances u ON u.id = l.utterance_id WHERE l.task_id = ANY($1)) x
		WHERE n <= $2 ORDER BY task_id, at DESC`, tasks, perTask)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskWordsLine
	for rows.Next() {
		var l TaskWordsLine
		if err := rows.Scan(&l.TaskID, &l.At, &l.Text); err != nil {
			return nil, err
		}
		l.At = l.At.UTC()
		out = append(out, l)
	}
	return out, rows.Err()
}

// SessionTaskWords is where a session's recent lines went: the task its latest attached line (since a time) is on, and
// how many of its lines since then are on that task.
type SessionTaskWords struct {
	MachineID, SessionID, TaskID string
	Lines                        int
	Last                         time.Time
}

// SessionTaskHints are, for each session with lines attached to a task since since, the task its latest such line went
// to and how many of its lines went there: a hint for the triage, never a rule.
func (d *DB) SessionTaskHints(ctx context.Context, since time.Time) ([]SessionTaskWords, error) {
	rows, err := d.pool.Query(ctx, `SELECT DISTINCT ON (u.machine_id, u.session_id) u.machine_id, u.session_id, l.task_id,
			count(*) OVER (PARTITION BY u.machine_id, u.session_id, l.task_id), u.at
		FROM task_workspace_utterances l JOIN owner_utterances u ON u.id = l.utterance_id
		WHERE u.at >= $1 ORDER BY u.machine_id, u.session_id, u.at DESC, u.id DESC`, since.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionTaskWords
	for rows.Next() {
		var h SessionTaskWords
		if err := rows.Scan(&h.MachineID, &h.SessionID, &h.TaskID, &h.Lines, &h.Last); err != nil {
			return nil, err
		}
		h.Last = h.Last.UTC()
		out = append(out, h)
	}
	return out, rows.Err()
}

// SeeTaskWordsTask records that the owner has seen the task the triage opened, at at: it is no longer new. A task the
// triage did not open, or one seen already, is left as it is.
func (d *DB) SeeTaskWordsTask(ctx context.Context, task string, at time.Time) error {
	_, err := d.pool.Exec(ctx, `UPDATE task_workspace_tasks SET seen_at = $2 WHERE task_id = $1 AND seen_at IS NULL`, task, at.UTC())
	return err
}

// PruneTaskWords deletes the Task Workspace's links and opened rows of tasks that are gone from todos.
func (d *DB) PruneTaskWords(ctx context.Context) error {
	_, err := d.pool.Exec(ctx, `WITH gone AS (
			DELETE FROM task_workspace_utterances l WHERE NOT EXISTS (SELECT 1 FROM todos t WHERE t.id = l.task_id))
		DELETE FROM task_workspace_tasks w WHERE NOT EXISTS (SELECT 1 FROM todos t WHERE t.id = w.task_id)`)
	return err
}

// TriageTask is one of the owner's tasks as the triage offers it: a todo that is not a personal one, open while the
// lines it sorts were written, with the Agents' sessions it has now.
type TriageTask struct {
	ID, Title, Notes, Project string
	UpdatedAt                 time.Time
	CreatedAt                 time.Time
	Finished                  time.Time // when it was done; zero while it is open
	Sessions                  []TriageTaskSession
}

// TriageTaskSession is one Agent's session a task has (todo_agents, not released): where it is, its title and its
// working directory.
type TriageTaskSession struct {
	MachineID, SessionID, Title, Dir string
}

// TriageTaskSpan is when the lines a batch sorts were written, for the tasks it offers (TriageTasks): From is the
// earliest line, To the latest (a little after it, for the task a line made then and there), and OpenedSince, when
// set, when the run began: a window run offers the tasks its earlier batches opened, made after To.
type TriageTaskSpan struct {
	From, To, OpenedSince time.Time
}

// TriageTasks are the owner's tasks open during span, the most recently updated first, at most limit, each with its
// Agents' sessions that are not released, the latest linked first. A task is any todo the owner or a client did not
// mark personal: the to-dos from before item_type was kept have none (#24292), and they are most of the owner's work.
// It was open during span when it was made by span.To (or since span.OpenedSince) and not done before span.From, so a
// window in the past is offered the tasks of its time, those done since included.
func (d *DB) TriageTasks(ctx context.Context, span TriageTaskSpan, limit int) ([]TriageTask, error) {
	var since *time.Time
	if !span.OpenedSince.IsZero() {
		since = &span.OpenedSince
	}
	rows, err := d.pool.Query(ctx, `SELECT id, title, notes, project, updated_at, created_at, done_at FROM todos
		WHERE item_type IS DISTINCT FROM 'personal' AND (created_at <= $2 OR created_at >= $3)
			AND (done_at IS NULL OR done_at > $1)
		ORDER BY updated_at DESC, id LIMIT $4`, span.From, span.To, since, limit)
	if err != nil {
		return nil, err
	}
	var out []TriageTask
	at := map[string]int{}
	for rows.Next() {
		var t TriageTask
		var done *time.Time
		if err := rows.Scan(&t.ID, &t.Title, &t.Notes, &t.Project, &t.UpdatedAt, &t.CreatedAt, &done); err != nil {
			rows.Close()
			return nil, err
		}
		t.UpdatedAt, t.CreatedAt = t.UpdatedAt.UTC(), t.CreatedAt.UTC()
		if done != nil {
			t.Finished = done.UTC()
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

// TriageOpenedTaskIDs are the tasks the triage of the owner's words opened itself (task_workspace_tasks), open or
// not: what a dry run leaves out to measure a window again after a real run, as if that run had opened none (#24292).
func (d *DB) TriageOpenedTaskIDs(ctx context.Context) ([]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT task_id FROM task_workspace_tasks ORDER BY task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SearchTurnReply is a line's place in the conversation machine/session as the chat search index keeps it: the
// turns just before item (at most before of them, in order), and its reply: the last replies of the assistant's items
// after it and before the owner's next message, in order, followed by that next message when there is one (#24292).
// The item right after a line is often a short "let me look" while the answer comes last. None when the index does
// not have item.
func (d *DB) SearchTurnReply(ctx context.Context, machine, session, item string, before, replies int) ([]SearchItemRow, []SearchItemRow, error) {
	var seq int
	err := d.pool.QueryRow(ctx, `SELECT seq FROM assistant_search_items WHERE machine_id = $1 AND session_id = $2 AND item_id = $3
		ORDER BY seq LIMIT 1`, machine, session, item).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	prev, err := d.searchTurns(ctx, `SELECT seq, item_id, role, ts, body FROM assistant_search_items
		WHERE machine_id = $1 AND session_id = $2 AND seq < $3 ORDER BY seq DESC LIMIT $4`, machine, session, seq, before)
	if err != nil {
		return nil, nil, err
	}
	slices.Reverse(prev)
	next, err := d.searchTurns(ctx, `SELECT seq, item_id, role, ts, body FROM assistant_search_items
		WHERE machine_id = $1 AND session_id = $2 AND seq > $3 AND role = 'user' ORDER BY seq LIMIT 1`, machine, session, seq)
	if err != nil {
		return nil, nil, err
	}
	upTo := math.MaxInt32
	if len(next) > 0 {
		upTo = next[0].Seq
	}
	reply, err := d.searchTurns(ctx, `SELECT seq, item_id, role, ts, body FROM assistant_search_items
		WHERE machine_id = $1 AND session_id = $2 AND seq > $3 AND seq < $4 AND role = 'assistant' ORDER BY seq DESC LIMIT $5`,
		machine, session, seq, upTo, replies)
	if err != nil {
		return nil, nil, err
	}
	slices.Reverse(reply)
	return prev, append(reply, next...), nil
}

// laterRowsRead is the most rows SearchLaterTurns reads after a line's next message.
const laterRowsRead = 400

// SearchLaterTurns is how the conversation machine/session went on after item's reply (#25154): after the owner's
// next message, the assistant's reply to it (its last item before the owner's message after), then up to exchanges
// more messages of the owner, each followed by the assistant's last reply to it, in order. None when the owner wrote
// nothing after item, or the index does not have it.
func (d *DB) SearchLaterTurns(ctx context.Context, machine, session, item string, exchanges int) ([]SearchItemRow, error) {
	rows, err := d.searchTurns(ctx, `WITH line AS (SELECT min(seq) AS seq FROM assistant_search_items
			WHERE machine_id = $1 AND session_id = $2 AND item_id = $3),
		next AS (SELECT min(x.seq) AS seq FROM assistant_search_items x, line
			WHERE x.machine_id = $1 AND x.session_id = $2 AND x.seq > line.seq AND x.role = 'user')
		SELECT x.seq, x.item_id, x.role, x.ts, x.body FROM assistant_search_items x, next
		WHERE x.machine_id = $1 AND x.session_id = $2 AND x.seq > next.seq ORDER BY x.seq, x.item_id LIMIT $4`,
		machine, session, item, laterRowsRead)
	if err != nil {
		return nil, err
	}
	var out []SearchItemRow
	asked := 0
	for _, r := range rows {
		if r.Role == "user" {
			if asked == exchanges {
				break
			}
			asked++
			out = append(out, r)
			continue
		}
		if n := len(out); n > 0 && out[n-1].Role == "assistant" {
			out[n-1] = r // only the last item of a reply
		} else {
			out = append(out, r)
		}
	}
	return out, nil
}

func (d *DB) searchTurns(ctx context.Context, query string, args ...any) ([]SearchItemRow, error) {
	rows, err := d.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchItemRow
	for rows.Next() {
		var r SearchItemRow
		var ts *time.Time
		if err := rows.Scan(&r.Seq, &r.ItemID, &r.Role, &ts, &r.Body); err != nil {
			return nil, err
		}
		if ts != nil {
			r.TS = ts.UTC()
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
