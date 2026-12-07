package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// What the progress conversation reads and writes (docs/assistant/owner-utterances.md "Progress"): the open tasks with
// their sessions, the Task Workspace's row, their newest line and whether they are quiet; each task's latest lines with
// their responses; the lines the triage left unsure; and a run's write of responses and a task's progress in one
// transaction, on a task the triage opened and on one it only attached lines to, never over what the triage keeps.
func TestOwnerWordsProgress(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	for _, todo := range []TodoRow{
		{ID: "todo_login", Title: "Fix the login page", ItemType: ItemTypeTask, CreatedAt: base, UpdatedAt: base, Quiet: true},
		{ID: "todo_docs", Title: "Write the docs", ItemType: ItemTypeTask, CreatedAt: base, UpdatedAt: base.Add(time.Minute)},
		{ID: "todo_personal", Title: "Buy milk", ItemType: ItemTypePersonal, CreatedAt: base, UpdatedAt: base},
		// a to-do from before item_type was kept (none): most of the owner's work (#25158)
		{ID: "todo_legacy", Title: "Renew the server", CreatedAt: base.Add(-time.Hour), UpdatedAt: base.Add(-time.Hour)},
	} {
		if err := d.CreateTodo(ctx, todo); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_agents (todo_id, machine_id, session_id, title, cwd) VALUES
		('todo_login', 'mac-1', 'agent-1', 'login fix', '/work/web')`); err != nil {
		t.Fatal(err)
	}
	put := func(item string, at time.Time) int64 {
		t.Helper()
		if _, err := d.PutOwnerUtterance(ctx, OwnerUtteranceRow{At: at, Channel: UtteranceChannelTerminal, MachineID: "mac-1",
			SessionID: "agent-1", ItemID: item, Text: "words " + item, Source: UtteranceSourceOwnerTyped,
			Evidence: json.RawMessage(`{"rule":"node"}`)}); err != nil {
			t.Fatal(err)
		}
		rows, err := d.OwnerUtterances(ctx, OwnerUtteranceQuery{Since: at, Until: at.Add(time.Second), Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("read back %s: %v %v", item, rows, err)
		}
		return rows[0].ID
	}
	a, b, c, u := put("a", base.Add(time.Minute)), put("b", base.Add(2*time.Minute)), put("c", base.Add(3*time.Minute)),
		put("u", base.Add(4*time.Minute))
	now := base.Add(time.Hour)
	sort := func(id int64, verdict string, link *TaskWordsLink, opened *TaskWordsOpened) {
		t.Helper()
		if err := d.SortOwnerUtteranceInto(ctx, OwnerUtteranceSorting{Triage: OwnerUtteranceTriage{ID: id, State: UtteranceStateSorted,
			Triage: verdict, Reason: "because", Model: "m", PromptVersion: 1, At: now}, Link: link, Opened: opened}); err != nil {
			t.Fatal(err)
		}
	}
	sort(a, "task:todo_login", &TaskWordsLink{UtteranceID: a, TaskID: "todo_login", By: TaskWordsByTriage, At: now}, nil)
	sort(b, "task:todo_login", &TaskWordsLink{UtteranceID: b, TaskID: "todo_login", By: TaskWordsByTriage, At: now}, nil)
	sort(c, "new:todo_docs", &TaskWordsLink{UtteranceID: c, TaskID: "todo_docs", By: TaskWordsByTriage, Opened: true, At: now},
		&TaskWordsOpened{TaskID: "todo_docs", At: now})
	sort(u, "unsure", nil, nil)

	tasks, err := d.ProgressTasks(ctx, 10)
	if err != nil || len(tasks) != 3 || tasks[0].ID != "todo_docs" || tasks[1].ID != "todo_login" || tasks[2].ID != "todo_legacy" {
		t.Fatalf("open tasks: %+v %v", tasks, err)
	}
	docs, login := tasks[0], tasks[1]
	if !docs.Opened || docs.Seen || docs.Quiet || docs.LastID != c || docs.ProgressState != "" || len(docs.Sessions) != 0 {
		t.Fatalf("the task the triage opened: %+v", docs)
	}
	if login.Opened || !login.Quiet || login.LastID != b || !login.LastAt.Equal(base.Add(2*time.Minute)) || len(login.Sessions) != 1 ||
		login.Sessions[0].SessionID != "agent-1" {
		t.Fatalf("the task with attached lines: %+v", login)
	}

	if unsure, err := d.UnsureOwnerUtterances(ctx, base, 10); err != nil || len(unsure) != 1 || unsure[0].ID != u {
		t.Fatalf("unsure lines: %+v %v", unsure, err)
	}

	write := ProgressWrite{TaskID: "todo_login", Responses: []UtteranceResponseRow{
		{UtteranceID: a, Summary: "The Agent fixed the redirect.", Kind: ResponseAnswered, Basis: json.RawMessage(`{"sessions":["mac-1/agent-1"]}`), RunID: "run-1", Model: "m", UpdatedAt: now},
		{UtteranceID: b, Summary: "Nothing came of it yet.", Kind: ResponseNoAnswer, RunID: "run-1", UpdatedAt: now},
	}, Progress: &TaskProgressRow{Summary: "The redirect is fixed; tests wait.", State: ProgressWorking, RunID: "run-1", At: now}}
	if err := d.WriteProgress(ctx, write); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteProgress(ctx, ProgressWrite{TaskID: "todo_docs", Progress: &TaskProgressRow{Summary: "Done; read it.",
		State: ProgressDoneForReview, RunID: "run-1", At: now}}); err != nil {
		t.Fatal(err)
	}
	tasks, _ = d.ProgressTasks(ctx, 10)
	if tasks[1].ProgressState != ProgressWorking || tasks[1].Opened || !tasks[1].ProgressAt.Equal(now) {
		t.Fatalf("the attached-only task's progress: %+v", tasks[1])
	}
	if tasks[0].ProgressState != ProgressDoneForReview || !tasks[0].Opened || tasks[0].Seen {
		t.Fatalf("the opened task keeps the triage's row: %+v", tasks[0])
	}
	// The triage's own insert for a task with a progress row first leaves that row alone.
	if err := d.SortOwnerUtteranceInto(ctx, OwnerUtteranceSorting{Triage: OwnerUtteranceTriage{ID: u, State: UtteranceStateSorted,
		Triage: "new:todo_login", Reason: "because", Model: "m", PromptVersion: 1, At: now},
		Link:   &TaskWordsLink{UtteranceID: u, TaskID: "todo_login", By: TaskWordsByTriage, At: now},
		Opened: &TaskWordsOpened{TaskID: "todo_login", At: now}}); err != nil {
		t.Fatal(err)
	}
	if tasks, _ = d.ProgressTasks(ctx, 10); tasks[1].Opened || tasks[1].ProgressState != ProgressWorking {
		t.Fatalf("a progress row the triage met: %+v", tasks[1])
	}

	lines, err := d.ProgressLines(ctx, []string{"todo_login", "todo_docs"}, base, 2)
	if err != nil || len(lines) != 3 {
		t.Fatalf("lines: %+v %v", lines, err)
	}
	if lines[0].ID != b || lines[1].ID != u || lines[2].ID != c || lines[0].TaskID != "todo_login" ||
		lines[0].Response.Kind != ResponseNoAnswer || lines[1].Response.Kind != "" || lines[2].TaskID != "todo_docs" {
		t.Fatalf("the two newest lines of each task, in the tasks' order, with their responses: %+v", lines)
	}
	if lines, _ := d.ProgressLines(ctx, []string{"todo_login"}, base.Add(90*time.Second), 10); len(lines) != 2 {
		t.Fatalf("lines since: %+v", lines)
	}

	// A response replaces the line's earlier one; a line that is gone writes nothing.
	write.Responses = write.Responses[:1]
	write.Responses[0].Kind, write.Responses[0].RunID = ResponseSettled, "run-2"
	write.Progress = nil
	if err := d.WriteProgress(ctx, write); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteProgress(ctx, ProgressWrite{TaskID: "todo_login", Responses: []UtteranceResponseRow{
		{UtteranceID: c, Summary: "x", Kind: ResponseAnswered, RunID: "run-3", UpdatedAt: now},
		{UtteranceID: 999999, Summary: "x", Kind: ResponseAnswered, RunID: "run-3", UpdatedAt: now},
	}}); !errors.Is(err, ErrUtteranceMissing) {
		t.Fatalf("a line that is gone: %v", err)
	}
	lines, _ = d.ProgressLines(ctx, []string{"todo_login", "todo_docs"}, base, 10)
	for _, l := range lines {
		switch {
		case l.ID == a && (l.Response.Kind != ResponseSettled || l.Response.RunID != "run-2"):
			t.Errorf("the replaced response: %+v", l.Response)
		case l.ID == c && l.Response.Kind != "":
			t.Errorf("a failed write kept part of itself: %+v", l.Response)
		}
	}

	// The table refuses what the code never writes.
	for name, q := range map[string]string{
		"an unknown kind":  `INSERT INTO utterance_responses (utterance_id, summary, kind, run_id, updated_at) VALUES ($1, 's', 'done', 'r', now())`,
		"an empty summary": `INSERT INTO utterance_responses (utterance_id, summary, kind, run_id, updated_at) VALUES ($1, '', 'answered', 'r', now())`,
	} {
		if _, err := d.pool.Exec(ctx, q, c); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	if _, err := d.pool.Exec(ctx, `UPDATE task_workspace_tasks SET progress_state = 'stuck', progress_at = NULL WHERE task_id = 'todo_docs'`); err == nil {
		t.Error("a state without its time was stored")
	}

	// A line's response goes with its line.
	if _, err := d.pool.Exec(ctx, `DELETE FROM owner_utterances WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM utterance_responses WHERE utterance_id = $1`, a).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the response outlived its line: %d %v", n, err)
	}
}

func TestListTaskWorkspaceProgressBatch(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	// Empty and blank-only input return nil without error.
	if rows, err := d.ListTaskWorkspaceProgress(ctx, nil); err != nil || rows != nil {
		t.Fatalf("empty input: rows=%+v err=%v", rows, err)
	}
	if rows, err := d.ListTaskWorkspaceProgress(ctx, []string{"", ""}); err != nil || rows != nil {
		t.Fatalf("blank input: rows=%+v err=%v", rows, err)
	}

	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	for _, todo := range []TodoRow{
		{ID: "todo_prog", Title: "Fix rollout", ItemType: ItemTypeTask, CreatedAt: base, UpdatedAt: base},
		{ID: "todo_lane_only", Title: "Draft RFC", ItemType: ItemTypeTask, CreatedAt: base, UpdatedAt: base},
		{ID: "todo_no_ws", Title: "Pure core task", ItemType: ItemTypeTask, CreatedAt: base, UpdatedAt: base},
	} {
		if err := d.CreateTodo(ctx, todo); err != nil {
			t.Fatal(err)
		}
	}

	// Row with lane session AND rolling progress.
	if _, err := d.pool.Exec(ctx, `INSERT INTO task_workspace_tasks (task_id, opened_by_words_at, lane_machine_id, lane_session_id)
		VALUES ('todo_prog', $1, 'mac-1', 'sess-1'), ('todo_lane_only', $1, 'mac-2', 'sess-2')`, base); err != nil {
		t.Fatal(err)
	}
	progAt := base.Add(30 * time.Minute)
	if err := d.WriteProgress(ctx, ProgressWrite{
		TaskID: "todo_prog",
		Progress: &TaskProgressRow{
			Summary: "Patch verified on staging",
			State:   ProgressWaitingOnYou,
			On:      "Approve canary cutover",
			RunID:   "run-1",
			At:      progAt,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Batch lookup with duplicates, empty string, and missing/no-workspace IDs.
	got, err := d.ListTaskWorkspaceProgress(ctx, []string{"todo_prog", "todo_prog", "", "todo_lane_only", "todo_no_ws", "todo_missing"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("batch rows = %d (%+v), want 2", len(got), got)
	}
	prog := got["todo_prog"]
	if prog.TaskID != "todo_prog" || prog.ProgressState != ProgressWaitingOnYou ||
		prog.ProgressSummary != "Patch verified on staging" || prog.ProgressOn != "Approve canary cutover" ||
		!prog.ProgressAt.Equal(progAt) || prog.LaneMachineID != "mac-1" || prog.LaneSessionID != "sess-1" {
		t.Fatalf("todo_prog mismatch: %+v", prog)
	}
	lane := got["todo_lane_only"]
	if lane.TaskID != "todo_lane_only" || lane.ProgressState != "" || lane.ProgressSummary != "" ||
		!lane.ProgressAt.IsZero() || lane.LaneMachineID != "mac-2" || lane.LaneSessionID != "sess-2" {
		t.Fatalf("todo_lane_only mismatch: %+v", lane)
	}
	if _, ok := got["todo_no_ws"]; ok {
		t.Fatalf("unexpected row for pure core task: %+v", got["todo_no_ws"])
	}
}
