package progress_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/ownerwordstest"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/progress"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/progress/progresstest"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/triage"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

// demoEnv names the directory the end-to-end demo writes its record to; without it (and a test database) it is skipped.
const demoEnv = "PERSONA_PROGRESS_DEMO_DIR"

// demoHost is the progress's host over a real database: the fake host's main chat, conversations and cards, with the
// Task Kernel's create and close paths on the database's todos.
type demoHost struct {
	*progresstest.Host
	d *db.DB
}

func (h demoHost) Store() platform.Store { return h.d }

func (h demoHost) CreateTask(ctx context.Context, id, title, notes, project string) error {
	now := time.Now().UTC()
	return h.d.CreateTodo(ctx, db.TodoRow{ID: id, Title: title, Notes: notes, Project: project, ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now})
}

func (h demoHost) CloseTask(ctx context.Context, id string) error {
	done := true
	_, err := h.d.EditTodo(ctx, id, db.TodoEdit{Done: &done}, time.Now().UTC())
	return err
}

// recorder keeps the demo's record: its log lines with their times, and each drawing of the card.
type recorder struct {
	t     *testing.T
	dir   string
	mu    sync.Mutex
	log   []string
	cards int
}

func (r *recorder) logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	line := time.Now().UTC().Format("15:04:05.000") + " " + fmt.Sprintf(format, args...)
	r.log = append(r.log, line)
	r.t.Log(line)
}

func (r *recorder) card(id string, version int64, v wire.View) {
	r.mu.Lock()
	r.cards++
	n := r.cards
	r.mu.Unlock()
	raw, _ := json.MarshalIndent(wire.AssistantView{ID: id, Conversation: "main-1", Version: version, View: v,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}, "", "  ")
	r.write(fmt.Sprintf("card-%02d-v%d.json", n, version), raw)
	r.logf("demo: card %s drawn, version %d (card-%02d-v%d.json)", id, version, n, version)
}

func (r *recorder) write(name string, raw []byte) {
	if err := os.WriteFile(filepath.Join(r.dir, name), raw, 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// The end-to-end demo (#22923): the owner is present, leaves for three hours while their Agents work and three more of
// their lines arrive, and comes back; the triage sorts the new lines, a run lists, reads (the reading model is a fake
// Messages API), writes and finishes, its card appears and fills in, and the owner settles the card's confirm page.
// A scripted driver plays the run's model, through the component's tool handlers. It writes its record (the log, the
// card's JSON at every drawing, the brief, what the reading model read, the rows written) to $PERSONA_PROGRESS_DEMO_DIR.
func TestEndToEndDemo(t *testing.T) {
	dir, dsn := os.Getenv(demoEnv), os.Getenv(dbtest.Env)
	if dir == "" || dsn == "" {
		t.Skip("the end-to-end demo needs " + demoEnv + " and " + dbtest.Env)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	d, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.UseTodoState(statestore.Machine{}) // the manager's transition policy, as the root binds it
	rec := &recorder{t: t, dir: dir}

	// The owner's tasks, their Agents, and what they said before they left.
	start := time.Now().UTC().Add(-4 * time.Hour).Truncate(time.Second)
	tasks := []struct{ id, title, session, line string }{
		{"todo_login", "Fix the login redirect", "agent-login", "the login page sends people back to the start: fix the redirect"},
		{"todo_ci", "Make CI green again", "agent-ci", "CI is red again on main, have a look"},
		{"todo_docs", "Write the API docs", "agent-docs", "write docs for the new export endpoints"},
	}
	for i, x := range tasks {
		at := start.Add(time.Duration(i) * time.Minute)
		if err := d.CreateTodo(ctx, db.TodoRow{ID: x.id, Title: x.title, ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.LinkTodoAgent(ctx, x.id, "mac-1", x.session, x.title, "/work/"+x.session, "claude", "", at); err != nil {
			t.Fatal(err)
		}
	}
	put := func(at time.Time, session, item, text string) int64 {
		t.Helper()
		if _, err := d.PutOwnerUtterance(ctx, db.OwnerUtteranceRow{At: at, Channel: db.UtteranceChannelTerminal, MachineID: "mac-1",
			SessionID: session, ItemID: item, TabTitle: session, Directory: "/work/" + session, Text: text, Source: db.UtteranceSourceOwnerTyped,
			Evidence: json.RawMessage(`{"rule":"node"}`)}); err != nil {
			t.Fatal(err)
		}
		rows, err := d.OwnerUtterances(ctx, db.OwnerUtteranceQuery{Since: at, Until: at.Add(time.Second), Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("read back %s: %v %v", item, rows, err)
		}
		return rows[0].ID
	}
	before := map[string]int64{}
	for i, x := range tasks {
		at := start.Add(10*time.Minute + time.Duration(i)*time.Minute)
		id := put(at, x.session, x.session+"-1", x.line)
		before[x.id] = id
		if err := d.SortOwnerUtteranceInto(ctx, db.OwnerUtteranceSorting{Triage: db.OwnerUtteranceTriage{ID: id, State: db.UtteranceStateSorted,
			Triage: "task:" + x.id, Reason: "the same matter", Model: "demo", PromptVersion: 1, At: at},
			Link: &db.TaskWordsLink{UtteranceID: id, TaskID: x.id, By: db.TaskWordsByTriage, At: at}}); err != nil {
			t.Fatal(err)
		}
	}
	// What the Agents did meanwhile.
	transcripts := map[string][]proto.Item{
		"agent-login": {
			{ID: "agent-login-1", Seq: 10, Role: "user", Kind: proto.KindText, Text: tasks[0].line},
			{ID: "l1", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Found it: the redirect read a stale return URL. Fixed in web/src/auth/redirect.ts and pushed branch fix/login-redirect; PR #1234 is open."},
			{ID: "l2", Seq: 12, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"npm test -- auth"}`)},
			{ID: "agent-login-2", Seq: 13, Role: "user", Kind: proto.KindText, Text: "and add a test for the redirect"},
			{ID: "agent-login-3", Seq: 14, Role: "user", Kind: proto.KindText, Text: "the logout too?"},
			{ID: "l3", Seq: 15, Role: "assistant", Kind: proto.KindText, Text: "The fix is ready. Should I merge PR #1234 now, or wait for a review?"},
		},
		"agent-ci": {
			{ID: "agent-ci-1", Seq: 4, Role: "user", Kind: proto.KindText, Text: tasks[1].line},
			{ID: "c1", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Two failures: a lint error (fixed) and TestExportRetry, which fails one run in five on the runner. It is a timing flake in the test itself."},
			{ID: "c2", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "I can quarantine TestExportRetry or rewrite its wait; rewriting takes a few hours. Stopping here until someone decides."},
		},
		"agent-docs": {
			{ID: "agent-docs-1", Seq: 20, Role: "user", Kind: proto.KindText, Text: tasks[2].line},
			{ID: "d1", Seq: 21, Role: "assistant", Kind: proto.KindText, Text: "The docs for the export endpoints are written in docs/api/export.md, with examples. Done; please read them."},
			{ID: "agent-docs-2", Seq: 22, Role: "user", Kind: proto.KindText, Text: "also write the release notes for 2.3"},
		},
	}

	base := platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{Locale: cmp.Or(os.Getenv("PERSONA_PROGRESS_DEMO_LANG"), "en")})
	fake := progresstest.New(base, &ownerwordstest.Store{})
	fake.OnCard = rec.card
	host := demoHost{Host: fake, d: d}
	// The tasks' to-do views as the To-dos list has them (#23246): the login fix waits on the owner, CI waits on a decision,
	// the docs are finished; the release-notes task the triage opens has no Agent yet, so the card counts it nowhere.
	fake.SetView("todo_login", assistantwire.TodoPhaseNeedsYou, assistantwire.TodoListSectionNeedsYou)
	fake.SetView("todo_ci", assistantwire.TodoPhaseWaiting, assistantwire.TodoListSectionWaiting)
	fake.SetView("todo_docs", assistantwire.TodoPhaseReady, assistantwire.TodoListSectionJustFinished)
	var list []proto.Session
	for _, x := range tasks {
		list = append(list, proto.Session{MachineID: "mac-1", SessionID: x.session, Title: x.title, Cwd: "/work/" + x.session,
			Rev: 100, UpdatedAt: time.Now().UTC(), Status: proto.StatusIdle})
	}
	base.SetSessions("mac-1", list...)
	base.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		rec.logf("demo: computer mac-1 answers %s %s", method, raw)
		return map[string]any{"items": transcripts[fmt.Sprint(p["session_id"])]}, nil
	})

	var pending map[string]int64
	// The triage model: the test line goes to the login task, the release notes open a task, the logout is unsure.
	fake.SetTriageSetting("true")
	fake.Model = fakeModel(t, rec, "triage", func(user string) string {
		var in prompts.OwnerWordsTriageInput
		_ = json.Unmarshal([]byte(user), &in)
		login := "" // the batch's short id of the login task (t1…, #24292)
		for _, task := range in.Tasks {
			if task.Title == "Fix the login redirect" {
				login = task.ID
			}
		}
		var rows []string
		for _, l := range in.Lines {
			switch {
			case strings.Contains(l.Text, "test for the redirect"):
				rows = append(rows, fmt.Sprintf(`{"id":%q,"outcome":"attach","task":%q,"reason":"A test for the login fix."}`, l.ID, login))
			case strings.Contains(l.Text, "release notes"):
				rows = append(rows, fmt.Sprintf(`{"id":%q,"outcome":"new","title":"Write the release notes for 2.3","reason":"New work none of the tasks covers."}`, l.ID))
			default:
				rows = append(rows, fmt.Sprintf(`{"id":%q,"outcome":"unsure","reason":"Too short to tell whether it is about the login task."}`, l.ID))
			}
		}
		return `{"lines":[` + strings.Join(rows, ",") + `]}`
	})
	// The reading model: what a mid-tier model reads of each task.
	var shown []string
	fake.ReadModel = fakeModel(t, rec, "reading", func(user string) string {
		shown = append(shown, user)
		var in prompts.OwnerWordsProgressReadInput
		_ = json.Unmarshal([]byte(user), &in)
		switch in.Task.ID {
		case "todo_login":
			return `{"lines":[{"id":"` + itoa(before["todo_login"]) + `","what_happened":"fixed the redirect, PR open","quote":"Fixed in web/src/auth/redirect.ts","suggested_kind":"answered"},{"id":"` + itoa(pending["test"]) + `","what_happened":"no word on a test","suggested_kind":"no_answer"}],"task":{"digest":"fixed; asks whether to merge PR #1234","suggested_state":"waiting_on_you","on":"merge now or wait for review"},"open_questions":[{"question":"Merge PR #1234 now, or wait for a review?","options":["Merge now","Wait for review"],"session":"agent-login"}]}`
		case "todo_ci":
			return `{"lines":[{"id":"` + itoa(before["todo_ci"]) + `","what_happened":"lint fixed, one flaky test left","quote":"TestExportRetry fails one run in five","suggested_kind":"waiting_on_you"}],"task":{"digest":"one flaky test; stopped for a decision","suggested_state":"stuck","on":"quarantine TestExportRetry or rewrite it"},"stalled":[{"session":"agent-ci","why":"stopped until someone decides"}]}`
		case "todo_docs":
			return `{"lines":[{"id":"` + itoa(before["todo_docs"]) + `","what_happened":"docs written","quote":"written in docs/api/export.md","suggested_kind":"answered"}],"task":{"digest":"done; asks to read them","suggested_state":"done_for_review"}}`
		}
		return `{"lines":[],"task":{"digest":"no Agent has picked it up","suggested_state":"working"}}`
	})

	hours := 2 * time.Hour
	tr := triage.New(host)
	p := progress.New(host, tr)
	loops, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = tr.Run(loops) }()
	go func() { defer wg.Done(); _ = p.Run(loops, func(json.RawMessage) time.Duration { return hours }) }()
	t.Cleanup(func() { stop(); wg.Wait() })
	w := &world{t: t, host: fake, p: p}
	w.waitFor("the loops", func() bool { return progress.Running(p) })

	// Three more lines arrive while they are away (typed at a computer before they left, reported late): pending, for
	// the run's own triage round to sort.
	away := start.Add(30 * time.Minute)
	pending = map[string]int64{
		"test":   put(away.Add(time.Minute), "agent-login", "agent-login-2", "and add a test for the redirect"),
		"notes":  put(away.Add(2*time.Minute), "agent-docs", "agent-docs-2", "also write the release notes for 2.3"),
		"logout": put(away.Add(3*time.Minute), "agent-login", "agent-login-3", "the logout too?"),
	}
	rec.logf("demo: three lines of the owner's wait for the triage: %v", pending)

	// Present, then away for three hours, then back.
	rec.logf("demo: the owner is present (app online), then their last app goes offline")
	leftAt := time.Now().UTC().Add(-3 * time.Hour)
	p.Presence(leftAt.Add(-time.Minute), modapi.OwnerPresenceOnline)
	p.Presence(leftAt, modapi.OwnerPresenceOffline)
	progress.Settle(p)
	rec.logf("demo: three hours later the owner's phone comes online")
	p.Presence(time.Now().UTC(), modapi.OwnerPresenceOnline)
	w.waitFor("the run's conversation", func() bool { return len(fake.Conversations()) == 1 })
	s := fake.Conversations()[0]
	rec.write("brief.txt", []byte("source: "+s.Source.Kind+"\ntitle: "+s.Title+"\n\n"+s.Text))
	rec.logf("demo: the run's conversation %s started; its brief (%d bytes) carries the source %s", s.Conversation, len(s.Text), s.Source.Kind)

	// The run's model, scripted: read each listed task, write what it judged, finish.
	data := brief(t, s.Text)
	rec.logf("demo: the brief lists %v", taskIDs(data))
	c := modapi.ToolCall{Machine: wireids.MachineID(s.Machine), Session: wireids.SessionID(s.Conversation)}
	token := func(read string) string { return strings.Fields(strings.TrimPrefix(read, "Read token: "))[0] }
	read := func(task string) string {
		text, err := p.Read(ctx, c, modapi.OwnerWordsProgressRead{Task: assistantwire.TaskID(task)})
		if err != nil {
			t.Fatal(err)
		}
		rec.logf("demo: model -> workspace_progress_read %s: %d bytes back", task, len(text))
		return token(text)
	}
	write := func(w modapi.OwnerWordsProgressWrite) {
		text, err := p.Write(ctx, c, w)
		if err != nil {
			t.Fatalf("write %s: %v", w.Task, err)
		}
		rec.logf("demo: model -> workspace_progress_write %s: %s", w.Task, text)
	}
	newTask := ""
	for _, x := range data.Tasks {
		if strings.HasPrefix(x.Title, "Write the release notes") {
			newTask = x.ID
		}
	}
	id := func(n int64) modapi.OwnerUtteranceID { return modapi.OwnerUtteranceID(itoa(n)) }
	write(modapi.OwnerWordsProgressWrite{Task: "todo_login", Read: read("todo_login"),
		Responses: []modapi.OwnerWordsResponse{
			{Utterance: id(before["todo_login"]), Summary: "Fixed the redirect (a stale return URL) and opened PR #1234.", Kind: "answered"},
			{Utterance: id(pending["test"]), Summary: "No test added yet; the Agent did not take it up.", Kind: "no_answer"}},
		Progress:  &modapi.OwnerWordsTaskProgress{Summary: "Fix ready in PR #1234; waits for you to say merge or wait.", State: "waiting_on_you", On: "merge now or wait for review"},
		Decisions: []modapi.OwnerWordsDecision{{Question: "Merge the login fix (PR #1234) now?", Options: []string{"Merge now", "Wait for review"}}}})
	write(modapi.OwnerWordsProgressWrite{Task: "todo_ci", Read: read("todo_ci"),
		Responses: []modapi.OwnerWordsResponse{{Utterance: id(before["todo_ci"]), Summary: "Lint fixed; TestExportRetry still fails one run in five.", Kind: "working"}},
		Progress:  &modapi.OwnerWordsTaskProgress{Summary: "One flaky test left; the Agent stopped for a decision.", State: "stuck", On: "quarantine TestExportRetry or rewrite it"}})
	write(modapi.OwnerWordsProgressWrite{Task: "todo_docs", Read: read("todo_docs"),
		Responses: []modapi.OwnerWordsResponse{{Utterance: id(before["todo_docs"]), Summary: "Docs written in docs/api/export.md, with examples.", Kind: "answered"}},
		Progress:  &modapi.OwnerWordsTaskProgress{Summary: "Done; waits for you to read docs/api/export.md.", State: "done_for_review"}})
	if newTask != "" {
		write(modapi.OwnerWordsProgressWrite{Task: assistantwire.TaskID(newTask), Read: read(newTask),
			Responses: []modapi.OwnerWordsResponse{{Utterance: id(pending["notes"]), Summary: "Sorted as a new task; no Agent has it yet.", Kind: "working"}},
			Progress:  &modapi.OwnerWordsTaskProgress{Summary: "New; no Agent has started it.", State: "working"}})
	}
	text, err := p.Finish(ctx, c, "Told the owner: login fix waits for merge, CI stuck on a flaky test, docs done, release notes new.")
	if err != nil {
		t.Fatal(err)
	}
	rec.logf("demo: model -> workspace_progress_done: %s", text)
	w.waitFor("the run's end", func() bool { return len(fake.Archived()) == 1 })

	// The owner settles the card's confirm page: keep the new task, put "the logout too?" on the login task.
	key := fake.Cards()[0]
	values := map[string]string{"line:" + itoa(pending["logout"]): "task:todo_login"}
	if newTask != "" {
		values["task:"+newTask] = "keep"
	}
	serve, ours := p.Apply("main-1", key, wire.ViewActionInput{Action: "apply", Page: "confirm", Values: values, ClientMsgID: "demo-1"})
	if !ours {
		t.Fatal("the card is not the progress's")
	}
	resp := httptest.NewRecorder()
	serve(resp, httptest.NewRequest(http.MethodPost, "/", nil))
	rec.logf("demo: the owner taps Apply on the confirm page %v: %d %s", values, resp.Code, strings.TrimSpace(resp.Body.String()))
	if resp.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", resp.Code, resp.Body)
	}

	// The record: the rows written, what the reading model read, the log.
	rows, err := d.ProgressTasks(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	lines, err := d.ProgressLines(ctx, ids, start, 50)
	if err != nil {
		t.Fatal(err)
	}
	type lineOut struct {
		ID      int64  `json:"id"`
		Task    string `json:"task"`
		Text    string `json:"text"`
		Triage  string `json:"triage"`
		Kind    string `json:"response_kind"`
		Summary string `json:"response_summary"`
		Basis   string `json:"response_basis"`
		RunID   string `json:"run"`
	}
	type taskOut struct {
		ID, Title, State, Summary, On string
		Opened, Seen                  bool
	}
	var out struct {
		Tasks []taskOut `json:"task_workspace_tasks"`
		Lines []lineOut `json:"utterance_responses"`
	}
	for _, r := range rows {
		out.Tasks = append(out.Tasks, taskOut{ID: r.ID, Title: r.Title, State: r.ProgressState, Summary: r.ProgressSummary, On: r.ProgressOn, Opened: r.Opened, Seen: r.Seen})
	}
	for _, l := range lines {
		out.Lines = append(out.Lines, lineOut{ID: l.ID, Task: l.TaskID, Text: l.Text, Triage: cmp.Or(l.Corrected, l.Triage), Kind: l.Response.Kind,
			Summary: l.Response.Summary, Basis: string(l.Response.Basis), RunID: l.Response.RunID})
	}
	raw, _ := json.MarshalIndent(out, "", "  ")
	rec.write("rows.json", raw)
	rec.write("reading-inputs.json", []byte("["+strings.Join(shown, ",\n")+"]"))
	var note struct{ Note string }
	_, _ = d.Setting(ctx, "assistant.owner_words_progress", &note)
	rec.logf("demo: the state note keeps the run's note: %q", note.Note)
	rec.mu.Lock()
	all := slices.Clone(rec.log)
	rec.mu.Unlock()
	rec.write("demo.log", []byte(strings.Join(all, "\n")+"\n"))
	rec.write("component.log", []byte(strings.Join(base.Logs(), "\n")+"\n"))

	for _, x := range out.Tasks {
		if x.ID == "todo_login" && x.State != db.ProgressWaitingOnYou || x.ID == "todo_docs" && x.State != db.ProgressDoneForReview {
			t.Errorf("a task's progress: %+v", x)
		}
	}
	if ids := fake.Cards(); len(ids) != 1 {
		t.Errorf("cards: %v", ids)
	}
	last, _ := fake.Card(fake.Cards()[0])
	if v := last.Views[len(last.Views)-1]; len(v.Sections) < 2 || v.Sections[1].Key != "decide" || !strings.Contains(v.Sections[1].Items[0].Title, "PR #1234") {
		t.Errorf("the final card lost the run's decision: %+v", v.Sections)
	}
}

// fakeModel is a Messages API that answers each call with answer(user message), logging the call.
func fakeModel(t *testing.T, rec *recorder, name string, answer func(user string) string) *ai.Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		user := ""
		if len(req.Messages) > 0 {
			user = req.Messages[0].Content
		}
		text, _ := json.Marshal(answer(user))
		rec.logf("demo: the %s model is called (%d bytes in)", name, len(user))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"model":"demo-%s-model","stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1},"content":[{"type":"text","text":%s}]}`, name, text)
	}))
	t.Cleanup(srv.Close)
	return ai.New(ai.Config{BaseURL: srv.URL, APIKey: "example-key", Model: "demo-" + name + "-model"})
}
