package db

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

// The Task Workspace's side of the triage (docs/assistant/owner-utterances.md "Triage"): a triage's verdict is written
// with the line's link and the task it opened in one transaction, never over the owner's correction or link; the
// triage reads the pending lines newest first, the open tasks with their sessions, each task's latest lines, where a
// session's lines went, the owner's corrections and the turns around a line; a link goes with its line and with its
// task.
func TestTaskWorkspaceWords(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	for _, todo := range []TodoRow{
		{ID: "todo_login", Title: "Fix the login page", Notes: "Users are sent back.", Project: "web", ItemType: ItemTypeTask, CreatedAt: base, UpdatedAt: base},
		{ID: "todo_docs", Title: "Write the docs", ItemType: ItemTypeTask, CreatedAt: base, UpdatedAt: base.Add(time.Minute)},
		{ID: "todo_personal", Title: "Buy milk", ItemType: ItemTypePersonal, CreatedAt: base, UpdatedAt: base},
	} {
		if err := d.CreateTodo(ctx, todo); err != nil {
			t.Fatal(err)
		}
	}
	// Tasks of other times, for the span a batch is offered: a to-do from before item_type was kept (none), one done
	// before the span, one done during it, and one made after it.
	doneBefore, doneDuring := base.Add(-3*time.Hour), base.Add(-90*time.Minute)
	for _, todo := range []TodoRow{
		{ID: "todo_legacy", Title: "Renew the server", CreatedAt: base.Add(-24 * time.Hour), UpdatedAt: base.Add(-24 * time.Hour)},
		{ID: "todo_done_before", Title: "Old", ItemType: ItemTypeTask, CreatedAt: base.Add(-24 * time.Hour), UpdatedAt: doneBefore, DoneAt: &doneBefore},
		{ID: "todo_done_during", Title: "Publish the release", CreatedAt: base.Add(-24 * time.Hour), UpdatedAt: doneDuring, DoneAt: &doneDuring},
		{ID: "todo_later", Title: "Later", ItemType: ItemTypeTask, CreatedAt: base.Add(30 * time.Minute), UpdatedAt: base.Add(30 * time.Minute)},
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
		if _, err := d.PutOwnerUtterance(ctx, OwnerUtteranceRow{At: at, Channel: UtteranceChannelPersona, MachineID: "mac-1",
			SessionID: "agent-1", ItemID: item, Text: "words " + item, Source: UtteranceSourceOwnerApp,
			Evidence: json.RawMessage(`{"rule":"owner_input"}`)}); err != nil {
			t.Fatal(err)
		}
		rows, err := d.OwnerUtterances(ctx, OwnerUtteranceQuery{Since: at, Until: at.Add(time.Second), Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("read back %s: %v %v", item, rows, err)
		}
		return rows[0].ID
	}
	old := put("old", base.Add(-72*time.Hour))
	a, b, c := put("a", base.Add(time.Minute)), put("b", base.Add(2*time.Minute)), put("c", base.Add(3*time.Minute))

	pending, err := d.PendingOwnerUtterances(ctx, base.Add(-48*time.Hour), 2)
	if err != nil || len(pending) != 2 || pending[0].ItemID != "c" || pending[1].ItemID != "b" {
		t.Fatalf("pending, newest first: %+v %v", pending, err)
	}
	if n, err := d.PendingOwnerUtteranceCount(ctx, base.Add(-48*time.Hour)); err != nil || n != 3 {
		t.Fatalf("pending count %d %v, want 3 (the old line is past the window)", n, err)
	}

	ids := func(tasks []TriageTask) []string {
		var out []string
		for _, t := range tasks {
			out = append(out, t.ID)
		}
		return out
	}
	span := TriageTaskSpan{From: base.Add(-2 * time.Hour), To: base.Add(time.Minute)}
	tasks, err := d.TriageTasks(ctx, span, 10)
	if want := []string{"todo_docs", "todo_login", "todo_done_during", "todo_legacy"}; err != nil || !slices.Equal(ids(tasks), want) ||
		len(tasks[1].Sessions) != 1 || tasks[1].Sessions[0].Dir != "/work/web" || tasks[1].Project != "web" {
		t.Fatalf("tasks of the span: %v %+v %v, want %v (no personal one, none done before it or made after it)", ids(tasks), tasks, err, want)
	}
	span.OpenedSince = base.Add(20 * time.Minute)
	if tasks[2].ID != "todo_done_during" || !tasks[2].Finished.Equal(doneDuring) || !tasks[2].CreatedAt.Equal(base.Add(-24*time.Hour)) ||
		!tasks[0].Finished.IsZero() {
		t.Fatalf("a task's dates: %+v (the model reads when it was made and finished, #25154)", tasks)
	}
	if tasks, err := d.TriageTasks(ctx, span, 10); err != nil || !slices.Contains(ids(tasks), "todo_later") {
		t.Fatalf("a window run is offered the tasks it opened since it began: %v %v", ids(tasks), err)
	}
	if tasks, err := d.TriageTasks(ctx, span, 2); err != nil || !slices.Equal(ids(tasks), []string{"todo_later", "todo_docs"}) {
		t.Fatalf("at most limit, the most recently updated first: %v %v", ids(tasks), err)
	}

	now := base.Add(time.Hour)
	sorted := func(id int64, verdict string, link *TaskWordsLink, opened *TaskWordsOpened) error {
		return d.SortOwnerUtteranceInto(ctx, OwnerUtteranceSorting{Triage: OwnerUtteranceTriage{ID: id, State: UtteranceStateSorted,
			Triage: verdict, Reason: "because", Model: "m", PromptVersion: 1, At: now}, Link: link, Opened: opened})
	}
	if err := sorted(a, "task:todo_login", &TaskWordsLink{UtteranceID: a, TaskID: "todo_login", By: TaskWordsByTriage, At: now}, nil); err != nil {
		t.Fatal(err)
	}
	if err := sorted(b, "new:todo_docs", &TaskWordsLink{UtteranceID: b, TaskID: "todo_docs", By: TaskWordsByTriage, Opened: true, At: now},
		&TaskWordsOpened{TaskID: "todo_docs", At: now, LaneMachine: "mac-1", LaneSession: "agent-1"}); err != nil {
		t.Fatal(err)
	}
	if ids, err := d.TriageOpenedTaskIDs(ctx); err != nil || !slices.Equal(ids, []string{"todo_docs"}) {
		t.Fatalf("the tasks the triage opened: %v %v (want only the one it opened, not the one a line was attached to)", ids, err)
	}
	words, err := d.TaskOwnerUtterances(ctx, "todo_login")
	if err != nil || len(words) != 1 || words[0].ID != a || words[0].Triage != "task:todo_login" {
		t.Fatalf("the login task's lines: %+v %v", words, err)
	}
	latest, err := d.LatestTaskWords(ctx, []string{"todo_login", "todo_docs"}, 3)
	if err != nil || len(latest) != 2 {
		t.Fatalf("latest words: %+v %v", latest, err)
	}
	hints, err := d.SessionTaskHints(ctx, base.Add(-24*time.Hour))
	if err != nil || len(hints) != 1 || hints[0].TaskID != "todo_docs" || hints[0].Lines != 1 {
		t.Fatalf("hints: %+v %v (want the session's latest line's task)", hints, err)
	}

	// Sorting a line again as not a task takes its triage link away; the owner's correction and link stand.
	if err := sorted(a, "not_task", nil, nil); err != nil {
		t.Fatal(err)
	}
	if words, _ := d.TaskOwnerUtterances(ctx, "todo_login"); len(words) != 0 {
		t.Fatalf("a line sorted as not a task is still on its task: %+v", words)
	}
	if err := d.CorrectOwnerUtterance(ctx, OwnerUtteranceCorrection{ID: c, Corrected: "task:todo_login", TaskID: "todo_login", At: now}); err != nil {
		t.Fatal(err)
	}
	if err := sorted(c, "task:todo_docs", &TaskWordsLink{UtteranceID: c, TaskID: "todo_docs", By: TaskWordsByTriage, At: now}, nil); !errors.Is(err, ErrUtteranceCorrected) {
		t.Fatalf("a triage over the owner's correction: %v", err)
	}
	if words, _ := d.TaskOwnerUtterances(ctx, "todo_login"); len(words) != 1 || words[0].ID != c || words[0].Corrected != "task:todo_login" {
		t.Fatalf("the corrected line: %+v", words)
	}
	if err := d.CorrectOwnerUtterance(ctx, OwnerUtteranceCorrection{ID: 999999, Corrected: "not_task", At: now}); !errors.Is(err, ErrUtteranceMissing) {
		t.Fatalf("correcting an unknown line: %v", err)
	}
	if pending, _ := d.PendingOwnerUtterances(ctx, base.Add(-48*time.Hour), 10); len(pending) != 0 {
		t.Fatalf("a corrected line is still pending for the triage: %+v", pending)
	}
	corrections, err := d.OwnerUtteranceCorrections(ctx, 10)
	if err != nil || len(corrections) != 1 || corrections[0].ID != c {
		t.Fatalf("corrections: %+v %v", corrections, err)
	}

	// The task the triage opened is new until seen.
	var seen *time.Time
	if err := d.SeeTaskWordsTask(ctx, "todo_docs", now); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT seen_at FROM task_workspace_tasks WHERE task_id = 'todo_docs'`).Scan(&seen); err != nil || seen == nil {
		t.Fatalf("seen: %v %v", seen, err)
	}

	// A link goes with its line and with its task.
	if err := d.PruneOwnerUtterances(ctx, base.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := d.SortOwnerUtteranceInto(ctx, OwnerUtteranceSorting{Triage: OwnerUtteranceTriage{ID: old, State: UtteranceStateSorted,
		Triage: "not_task", Reason: "x", Model: "m", PromptVersion: 1, At: now}}); !errors.Is(err, ErrUtteranceMissing) {
		t.Fatalf("the pruned line: %v", err)
	}
	if err := d.DeleteTodo(ctx, "todo_docs"); err != nil {
		t.Fatal(err)
	}
	if err := d.PruneTaskWords(ctx); err != nil {
		t.Fatal(err)
	}
	var links, openedRows int
	if err := d.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM task_workspace_utterances), (SELECT count(*) FROM task_workspace_tasks)`).
		Scan(&links, &openedRows); err != nil || links != 1 || openedRows != 0 {
		t.Fatalf("after pruning: %d links, %d opened rows (%v), want the login link only", links, openedRows, err)
	}
	if _, err := d.pool.Exec(ctx, `DELETE FROM owner_utterances WHERE id = $1`, c); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM task_workspace_utterances`).Scan(&links); err != nil || links != 0 {
		t.Fatalf("a deleted line left %d links (%v)", links, err)
	}
}

// A line's place is the chat search index's items just before it, and its reply: the assistant's last items before
// the owner's next message, then that message (#24292).
func TestSearchTurnReply(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var items []SearchItemRow
	for i, turn := range [][2]string{{"user", "one"}, {"assistant", "two"}, {"user", "the line"}, {"assistant", "let me look"},
		{"assistant", "found three"}, {"assistant", "the answer"}, {"user", "thanks"}, {"assistant", "later"}, {"user", "last"}} {
		items = append(items, SearchItemRow{Seq: i + 1, ItemID: "item-" + turn[1], Role: turn[0], TS: at.Add(time.Duration(i) * time.Minute),
			Body: turn[1], Folded: turn[1]})
	}
	if err := d.PutSearchItems(ctx, "mac-1", "chat-1", "h1", 0, items, true); err != nil {
		t.Fatal(err)
	}
	bodies := func(rows []SearchItemRow) (out []string) {
		for _, r := range rows {
			out = append(out, r.Role+":"+r.Body)
		}
		return out
	}
	before, after, err := d.SearchTurnReply(ctx, "mac-1", "chat-1", "item-the line", 1, 2)
	if err != nil || !slices.Equal(bodies(before), []string{"assistant:two"}) ||
		!slices.Equal(bodies(after), []string{"assistant:found three", "assistant:the answer", "user:thanks"}) {
		t.Fatalf("before %v after %v (%v)", bodies(before), bodies(after), err)
	}
	// How it went on after the reply's next message (#25154): the reply to "thanks", then the owner's next message
	// with the assistant's last item after it, at most exchanges of the owner's messages.
	if later, err := d.SearchLaterTurns(ctx, "mac-1", "chat-1", "item-the line", 2); err != nil ||
		!slices.Equal(bodies(later), []string{"assistant:later", "user:last"}) {
		t.Fatalf("later turns: %v (%v)", bodies(later), err)
	}
	if later, err := d.SearchLaterTurns(ctx, "mac-1", "chat-1", "item-the line", 0); err != nil ||
		!slices.Equal(bodies(later), []string{"assistant:later"}) {
		t.Fatalf("later turns with no more exchanges: %v (%v)", bodies(later), err)
	}
	if later, err := d.SearchLaterTurns(ctx, "mac-1", "chat-1", "item-thanks", 2); err != nil || len(later) != 0 {
		t.Fatalf("nothing after the next message: %v (%v)", bodies(later), err)
	}
	if _, after, err := d.SearchTurnReply(ctx, "mac-1", "chat-1", "item-last", 1, 2); err != nil || len(after) != 0 {
		t.Fatalf("the conversation's last line: %v (%v)", bodies(after), err)
	}
	if _, after, err := d.SearchTurnReply(ctx, "mac-1", "chat-1", "item-thanks", 1, 2); err != nil ||
		!slices.Equal(bodies(after), []string{"assistant:later", "user:last"}) {
		t.Fatalf("a line with one reply: %v (%v)", bodies(after), err)
	}
	if before, after, err := d.SearchTurnReply(ctx, "mac-1", "chat-1", "item-gone", 1, 2); err != nil || before != nil || after != nil {
		t.Fatalf("an item the index lacks: %v %v %v", before, after, err)
	}
}
