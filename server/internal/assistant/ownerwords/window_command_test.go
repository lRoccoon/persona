package ownerwords_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
)

// fakeHub is the hub on this machine as the window and correct commands call it: it records each call and answers
// from answers in turn (the last one again once they run out).
type fakeHub struct {
	calls   []hubCall
	answers []hubAnswer
}

type hubCall struct {
	method, path string
	body         map[string]any
}

type hubAnswer struct {
	status int
	body   string
}

func (h *fakeHub) call(_ context.Context, method, path string, body []byte) (int, []byte, error) {
	c := hubCall{method: method, path: path}
	if body != nil {
		if err := json.Unmarshal(body, &c.body); err != nil {
			return 0, nil, err
		}
	}
	h.calls = append(h.calls, c)
	a := h.answers[min(len(h.calls), len(h.answers))-1]
	return a.status, []byte(a.body), nil
}

// runJSON is a window run as the route answers it, with state, batches and the extra JSON fields given.
func runJSON(state string, batches int, extra string) string {
	return `{"since":"2026-11-20T00:00:00Z","until":"2026-12-04T00:00:00Z","max_new":30,"state":"` + state +
		`","started":"2026-12-05T20:00:00Z","batches":` + itoa(batches) + extra + `}`
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

var windowArgs = []string{"triage", "--since", "2026-11-20T00:00:00Z", "--until", "2026-12-04T00:00:00Z"}

func runWindow(t *testing.T, hub *fakeHub, extra ...string) (string, error) {
	t.Helper()
	ownerwords.SetWindowPolls(t.Cleanup, time.Millisecond, 50*time.Millisecond, time.Millisecond)
	var out, errs bytes.Buffer
	open := func(context.Context, bool) (ownerwords.BackfillStore, func(), error) {
		t.Fatal("the command opened the database")
		return nil, nil, nil
	}
	err := ownerwords.Command(t.Context(), append(append([]string{}, windowArgs...), extra...), &out, &errs, open, hub.call)
	return out.String(), err
}

// Without --dry-run, triage asks the running manager to sort the window: it starts the run on the manager it names
// (the built-in one unless --manager), follows it batch by batch, and prints the counts, the tasks it opened, the
// model calls and tokens, and with --rows each row; it never opens the database itself.
func TestTheTriageCommandSortsAWindowThroughTheManager(t *testing.T) {
	done := runJSON("done", 2, `,"attached":30,"opened":2,"not_task":7,"unsure":1,"invalid":1,"left":0,`+
		`"opened_tasks":[{"task":"todo_a","title":"Plan the trip"},{"task":"todo_b","title":"Fix the login"}],`+
		`"calls":2,"input_tokens":9000,"cache_read_tokens":1000,"output_tokens":800`)
	row := `{"line":"7","at":"2026-11-20T02:00:00Z","channel":"persona","rule":"chat_search_index","text":"Plan a <trip>.","verdict":"new_task","task":"todo_a","title":"Plan the trip","reason":"New."}`
	hub := &fakeHub{answers: []hubAnswer{
		{http.StatusAccepted, runJSON("running", 0, "")},
		{http.StatusOK, runJSON("running", 1, `,"attached":20`)},
		{http.StatusOK, done},
		{http.StatusOK, strings.TrimSuffix(done, "}") + `,"rows":[` + row + `]}`},
	}}
	out, err := runWindow(t, hub, "--max-new", "30", "--rows")
	if err != nil {
		t.Fatal(err)
	}
	if len(hub.calls) != 4 || hub.calls[0].method != http.MethodPost || hub.calls[0].path != "/api/v1/modules/task-workspace/triage/window?manager=assistant" ||
		hub.calls[0].body["since"] != "2026-11-20T00:00:00Z" || hub.calls[0].body["until"] != "2026-12-04T00:00:00Z" || hub.calls[0].body["max_new"] != 30.0 {
		t.Fatalf("calls = %+v", hub.calls)
	}
	if hub.calls[1].method != http.MethodGet || strings.Contains(hub.calls[2].path, "rows") || !strings.HasSuffix(hub.calls[3].path, "&rows=1") {
		t.Errorf("the follow-up calls: %+v", hub.calls[1:])
	}
	for _, want := range []string{"window triage started on manager assistant", "batch 1: attached 20", "batch 2: attached 30, suggested 2",
		": done", "todo_a  Plan the trip", "todo_b  Fix the login",
		"model calls: 2, input tokens 9000 (cache read 1000), output tokens 800", `"text":"Plan a <trip>."`, `"line":"7"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if !slices.ContainsFunc(strings.Split(out, "\n"), func(l string) bool { return slices.Equal(strings.Fields(l), []string{"30", "2", "7", "1", "1", "0"}) }) {
		t.Errorf("no counts line 30 2 7 1 1 0:\n%s", out)
	}

	hub = &fakeHub{answers: []hubAnswer{{http.StatusAccepted, runJSON("running", 0, "")}, {http.StatusOK, done}}}
	out, err = runWindow(t, hub, "--manager", "mgr-2")
	if err != nil || strings.Contains(out, "rows:") || !strings.Contains(hub.calls[0].path, "manager=mgr-2") || hub.calls[0].body["max_new"] != 30.0 {
		t.Errorf("without --rows, on another manager: %v, %+v\n%s", err, hub.calls, out)
	}
}

// A run stopped by its limit says what to do next and is no failure; a failed one, one that lost the lease and one
// the manager stopped are; a run of the same window that runs already is followed, one of another window refused; a
// round holding the lease is waited for; what the hub refuses is said with its status.
func TestHowTheTriageCommandEnds(t *testing.T) {
	for state, want := range map[string]string{"max_new": "stopped before suggesting task 31", "failed": "failed (the model is down)",
		"lease_lost": "lost the triage's lease", "stopped": "the manager stopped"} {
		hub := &fakeHub{answers: []hubAnswer{{http.StatusAccepted, runJSON("running", 0, "")},
			{http.StatusOK, runJSON(state, 1, `,"detail":"the model is down","left":12`)}}}
		out, err := runWindow(t, hub)
		text := out
		if err != nil {
			text += err.Error()
		}
		if (err != nil) == (state == "max_new") || !strings.Contains(text, want) {
			t.Errorf("%s: err %v, output:\n%s", state, err, out)
		}
	}

	running := `{"code":"window_running","error":"running","run":` + runJSON("running", 1, "") + `}`
	hub := &fakeHub{answers: []hubAnswer{{http.StatusConflict, running}, {http.StatusOK, runJSON("done", 1, "")}}}
	if out, err := runWindow(t, hub); err != nil || !strings.Contains(out, "already running") || len(hub.calls) != 2 {
		t.Errorf("the same window running: %v\n%s", err, out)
	}
	hub = &fakeHub{answers: []hubAnswer{{http.StatusConflict, running}}}
	if _, err := runWindow(t, hub, "--max-new", "5"); err == nil || !strings.Contains(err.Error(), "another window triage is running") || len(hub.calls) != 1 {
		t.Errorf("another window running: %v", err)
	}

	busy := hubAnswer{http.StatusConflict, `{"code":"triage_busy","error":"busy"}`}
	hub = &fakeHub{answers: []hubAnswer{busy, busy, {http.StatusAccepted, runJSON("running", 0, "")}, {http.StatusOK, runJSON("done", 1, "")}}}
	if out, err := runWindow(t, hub); err != nil || strings.Count(out, "holds the triage's lease") != 1 || len(hub.calls) != 4 {
		t.Errorf("a busy lease: %v, %d calls\n%s", err, len(hub.calls), out)
	}
	hub = &fakeHub{answers: []hubAnswer{busy}}
	if _, err := runWindow(t, hub); err == nil || !strings.Contains(err.Error(), "HTTP 409: busy") {
		t.Errorf("a lease busy for too long: %v", err)
	}
	gone := hubAnswer{http.StatusBadGateway, `{"error":"the manager is reconnecting"}`}
	hub = &fakeHub{answers: []hubAnswer{{http.StatusAccepted, runJSON("running", 0, "")}, gone, gone, {http.StatusOK, runJSON("done", 1, "")}}}
	if out, err := runWindow(t, hub); err != nil || !strings.Contains(out, ": done") {
		t.Errorf("two failed asks while following: %v\n%s", err, out)
	}
	hub = &fakeHub{answers: []hubAnswer{{http.StatusAccepted, runJSON("running", 0, "")}, gone}}
	if out, err := runWindow(t, hub); err == nil || !strings.Contains(out, "run the same command again") || len(hub.calls) != 7 {
		t.Errorf("the manager gone for good: %v, %d calls\n%s", err, len(hub.calls), out)
	}
	hub = &fakeHub{answers: []hubAnswer{{http.StatusNotFound, `404 page not found`}}}
	if _, err := runWindow(t, hub); err == nil || !strings.Contains(err.Error(), "task-workspace module on") {
		t.Errorf("no route: %v", err)
	}
	hub = &fakeHub{answers: []hubAnswer{{http.StatusServiceUnavailable, `{"error":"the Task Kernel experiment (tasks_kernel) is off"}`}}}
	if _, err := runWindow(t, hub); err == nil || !strings.Contains(err.Error(), "tasks_kernel") {
		t.Errorf("unavailable: %v", err)
	}
}

// The running manager's triage takes neither the dry run's model nor its options, and the dry run none of the
// manager's; a limit out of range is refused before the hub is called.
func TestTheTriageCommandsOptions(t *testing.T) {
	for _, extra := range [][]string{{"--model-file", "m.json"}, {"--allow-other-model"}, {"--lang", "en"}, {"--concurrency", "2"},
		{"--max-new", "0"}, {"--max-new", "501"}, {"--dry-run", "--max-new", "5"}, {"--dry-run", "--manager", "x"}} {
		hub := &fakeHub{answers: []hubAnswer{{http.StatusAccepted, runJSON("done", 0, "")}}}
		if _, err := runWindow(t, hub, extra...); err == nil || len(hub.calls) != 0 {
			t.Errorf("%v: err %v, %d calls", extra, err, len(hub.calls))
		}
	}
}

// correct records the owner's correction of a line through the running manager: to a task, or not a task, exactly one.
func TestTheCorrectCommand(t *testing.T) {
	run := func(hub *fakeHub, args ...string) (string, error) {
		var out, errs bytes.Buffer
		err := ownerwords.Command(t.Context(), append([]string{"correct"}, args...), &out, &errs, nil, hub.call)
		return out.String(), err
	}
	hub := &fakeHub{answers: []hubAnswer{{http.StatusOK, `{"line":"7","verdict":"task","task":"todo_a","title":"Plan the trip"}`}}}
	out, err := run(hub, "--line", "7", "--task", "todo_a")
	if err != nil || !strings.Contains(out, "line 7: corrected to task todo_a (Plan the trip)") {
		t.Fatalf("correct to a task: %v\n%s", err, out)
	}
	if c := hub.calls[0]; c.method != http.MethodPost || c.path != "/api/v1/modules/task-workspace/triage/corrections?manager=assistant" ||
		c.body["line"] != "7" || c.body["verdict"] != "task" || c.body["task"] != "todo_a" {
		t.Errorf("the call: %+v", c)
	}
	hub = &fakeHub{answers: []hubAnswer{{http.StatusOK, `{"line":"7","verdict":"not_task"}`}}}
	if out, err := run(hub, "--line", "7", "--not-task"); err != nil || !strings.Contains(out, "not a task") ||
		hub.calls[0].body["verdict"] != "not_task" || hub.calls[0].body["task"] != "" {
		t.Errorf("not a task: %v, %+v", err, hub.calls)
	}
	for _, args := range [][]string{{"--line", "7"}, {"--line", "7", "--task", "a", "--not-task"}, {"--task", "a"}, {"--line", "7", "--unsure"}} {
		hub := &fakeHub{answers: []hubAnswer{{http.StatusOK, `{}`}}}
		if _, err := run(hub, args...); err == nil || len(hub.calls) != 0 {
			t.Errorf("%v: err %v, %d calls", args, err, len(hub.calls))
		}
	}
	hub = &fakeHub{answers: []hubAnswer{{http.StatusNotFound, `{"code":"no_line","error":"no such line of the owner's words"}`}}}
	if _, err := run(hub, "--line", "9", "--not-task"); err == nil || !strings.Contains(err.Error(), "no such line") {
		t.Errorf("an unknown line: %v", err)
	}
	if err := ownerwords.Command(t.Context(), []string{"correct", "--line", "7", "--not-task"}, &bytes.Buffer{}, &bytes.Buffer{}, nil, nil); err == nil {
		t.Error("ran without a way to the hub")
	}
}
