package triage_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/ownerwordstest"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/triage"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
)

// fakeModel is the triage model as a Messages API that answers each call with what answer makes of the batch it was
// shown (no real model in tests), or fails while failing is set. It keeps what each call was shown.
type fakeModel struct {
	mu      sync.Mutex
	answer  func(in prompts.OwnerWordsTriageInput) string
	failing bool
	// failNext: the next failNext calls fail as failing does.
	failNext int
	shown    []shown
}

// shown is one call: its system prompt, and the batch as the model read it (raw: the user message as sent).
type shown struct {
	system string
	raw    string
	in     prompts.OwnerWordsTriageInput
}

func newModel(t *testing.T, answer func(prompts.OwnerWordsTriageInput) string) (*fakeModel, *ai.Client) {
	t.Helper()
	m := &fakeModel{answer: answer}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			http.NotFound(w, r) // not the triage's call (a local port scan reaches test servers too)
			return
		}
		var req struct {
			System   string `json:"system"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 1 {
			t.Errorf("a call the fake cannot read: %v", err)
			http.Error(w, "unreadable", http.StatusBadRequest)
			return
		}
		var in prompts.OwnerWordsTriageInput
		if err := json.Unmarshal([]byte(req.Messages[0].Content), &in); err != nil {
			t.Errorf("the batch is not JSON: %v", err)
		}
		m.mu.Lock()
		m.shown = append(m.shown, shown{system: req.System, raw: req.Messages[0].Content, in: in})
		failing := m.failing || m.failNext > 0
		if m.failNext > 0 {
			m.failNext--
		}
		m.mu.Unlock()
		if failing {
			http.Error(w, `{"error":{"message":"overloaded"}}`, http.StatusInternalServerError)
			return
		}
		text, _ := json.Marshal(m.answer(in))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"model":"fake-model","stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":100},"content":[{"type":"text","text":%s}]}`, text)
	}))
	t.Cleanup(srv.Close)
	return m, ai.New(ai.Config{BaseURL: srv.URL, APIKey: "example-key", Model: "fake-model"})
}

func (m *fakeModel) calls() []shown {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]shown(nil), m.shown...)
}

// taskShown is the id the batch shows the model for its open task titled title ("" for none): a short one of the
// batch's own, not the task's (#24292).
func taskShown(in prompts.OwnerWordsTriageInput, title string) string {
	for _, t := range in.Tasks {
		if t.Title == title {
			return t.ID
		}
	}
	return ""
}

// rows is an answer of the given rows: {"lines":[…]}.
func rows(lines ...string) string { return `{"lines":[` + strings.Join(lines, ",") + `]}` }

// world is a manager with a queue and its triage, its loop running (as the Task Workspace's job runs it).
type world struct {
	st    *ownerwordstest.Store
	host  *ownerwordstest.TriageHost
	model *fakeModel
	t     *triage.Triage
}

func newWorld(t *testing.T, answer func(prompts.OwnerWordsTriageInput) string) *world {
	t.Helper()
	st := &ownerwordstest.Store{}
	model, client := newModel(t, answer)
	host := &ownerwordstest.TriageHost{FakeBase: platformtest.NewBase(t), Database: st, Model: client}
	host.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	host.SetTriageSetting("true")
	return &world{st: st, host: host, model: model, t: triage.New(host)}
}

// run starts the triage's loop until the test ends, and returns once the loop has looked at the (empty) queue and
// waits for its next tick: a test's own rounds (Now) then never meet one of the loop's.
func (w *world) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	before := w.st.Counts()
	go func() { done <- w.t.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	for w.st.Counts() == before {
		runtime.Gosched()
	}
}

// put stores a pending line written ago before now, with its evidence rule; its id.
func (w *world) put(ago time.Duration, session, text, rule string) int64 {
	return w.st.Put(db.OwnerUtteranceRow{At: time.Now().Add(-ago).UTC(), Channel: db.UtteranceChannelPersona,
		MachineID: "mac-1", SessionID: session, ItemID: fmt.Sprintf("item-%d", ago), Text: text,
		Source: db.UtteranceSourceOwnerApp, Evidence: []byte(`{"rule":"` + rule + `"}`), TabTitle: "tab " + session,
		Directory: "/work/" + session})
}

func (w *world) row(id int64) db.OwnerUtteranceRow {
	for _, r := range w.st.Rows() {
		if r.ID == id {
			return r
		}
	}
	return db.OwnerUtteranceRow{}
}

const (
	chat  = "chat_search_index"
	input = "owner_input"
)

// A round sorts each line as the model says when its answer holds: attached to an open task, a new task suggested (for
// the owner to confirm), a line joining that suggestion, not a task;
// each with the model's reason, the model's name and the prompt's version; and the Task Workspace's links.
func TestARoundSortsEachLineIntoTheWorkspace(t *testing.T) {
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		return rows(
			`{"id":"`+in.Lines[0].ID+`","outcome":"attach","task":"`+taskShown(in, "Fix the login page")+`","reason":"The login fix again."}`,
			`{"id":"`+in.Lines[1].ID+`","outcome":"new","title":"Write the release notes","project":"web","lane":"`+in.Lines[1].Lane+`","reason":"New work."}`,
			`{"id":"`+in.Lines[2].ID+`","outcome":"attach","task":"new:`+in.Lines[1].ID+`","reason":"More of the notes."}`,
			`{"id":"`+in.Lines[3].ID+`","outcome":"not_task","reason":"Thanks only."}`)
	})
	w.st.Tasks = []db.TriageTask{{ID: "todo_login", Title: "Fix the login page", Project: "web", UpdatedAt: time.Now()}}
	w.run(t)
	a := w.put(4*time.Minute, "chat-1", "Is the login page fixed yet?", chat)
	b := w.put(3*time.Minute, "agent-1", "Please write the release notes for 2.4.", input)
	c := w.put(2*time.Minute, "agent-1", "Include the new export button too.", input)
	d := w.put(time.Minute, "chat-1", "Thanks!", chat)
	report, err := w.t.Now(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := (modapi.OwnerUtteranceTriageReport{Attached: 2, Opened: 1, NotTask: 1}); report != want {
		t.Errorf("report = %+v, want %+v", report, want)
	}
	// The new task is a suggestion the owner confirms on the progress card (#25296): nothing is created, the line keeps
	// its title and the line about the same matter joins it; neither is on any task yet.
	if created := w.host.Created(); len(created) != 0 {
		t.Fatalf("a round created tasks: %+v", created)
	}
	for id, want := range map[int64]string{a: "task:todo_login", b: "suggest:Write the release notes", c: "joins:" + strconv.FormatInt(b, 10), d: "not_task"} {
		r := w.row(id)
		if r.TriageState != db.UtteranceStateSorted || r.Triage != want || r.TriageModel != "fake-model" ||
			r.TriagePromptVersion != triage.PromptVersion || r.TriageReason == "" {
			t.Errorf("line %d: %s %q model %q prompt %d reason %q, want sorted %q", id, r.TriageState, r.Triage, r.TriageModel,
				r.TriagePromptVersion, r.TriageReason, want)
		}
	}
	if links := w.st.Links(); links[a].TaskID != "todo_login" || len(links) != 1 {
		t.Errorf("links = %+v, want only the line on the login task", links)
	}
	if opened := w.st.Opened(); len(opened) != 0 {
		t.Errorf("the triage opened tasks: %v", opened)
	}
}

// Whatever of the model's answer does not hold makes its line not sure, with a reason in the owner's language, never
// dropped: a row with a field it should not have, an unknown outcome, a task not offered, a line the answer forgets;
// and an answer that is not the expected object at all makes every line of the batch not sure.
func TestAnAnswerThatDoesNotHoldMakesItsLinesNotSure(t *testing.T) {
	doubt := func(key string) string { return i18n.T(i18n.En, "assistant-owner_words.doubt_"+key) }
	for _, tc := range []struct {
		name   string
		answer func(in prompts.OwnerWordsTriageInput) string
		want   []string
	}{
		{"rows that do not hold", func(in prompts.OwnerWordsTriageInput) string {
			return rows(
				`{"id":"`+in.Lines[0].ID+`","outcome":"not_task","reason":"x","confidence":0.9}`,
				`{"id":"`+in.Lines[1].ID+`","outcome":"maybe","reason":"x"}`,
				`{"id":"`+in.Lines[2].ID+`","outcome":"attach","task":"todo_gone","reason":"x"}`)
		}, []string{doubt("invalid"), doubt("invalid"), doubt("task_not_offered"), doubt("missing")}},
		{"no JSON", func(prompts.OwnerWordsTriageInput) string { return "I would put these into a few tasks." },
			[]string{doubt("invalid"), doubt("invalid"), doubt("invalid"), doubt("invalid")}},
		{"another object", func(prompts.OwnerWordsTriageInput) string { return `{"answers":[]}` },
			[]string{doubt("invalid"), doubt("invalid"), doubt("invalid"), doubt("invalid")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, tc.answer)
			w.run(t)
			ids := []int64{w.put(4*time.Minute, "s", "one", chat), w.put(3*time.Minute, "s", "two", chat),
				w.put(2*time.Minute, "s", "three", chat), w.put(time.Minute, "s", "four", chat)}
			report, err := w.t.Now(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if report.Unsure != 4 || report.Invalid != 4 || report.Attached+report.Opened+report.NotTask != 0 {
				t.Errorf("report = %+v, want 4 not sure, all invalid", report)
			}
			for i, id := range ids {
				if r := w.row(id); r.Triage != "unsure" || r.TriageReason != tc.want[i] {
					t.Errorf("line %d: %q %q, want unsure: %q", i, r.Triage, r.TriageReason, tc.want[i])
				}
			}
		})
	}
}

// A failed model call (no answer) leaves every line pending, for the next round.
func TestAFailedCallLeavesTheLinesPending(t *testing.T) {
	w := newWorld(t, func(prompts.OwnerWordsTriageInput) string { return rows() })
	w.model.failing = true
	w.run(t)
	id := w.put(time.Minute, "s", "Ship it.", chat)
	report, err := w.t.Now(t.Context())
	if err == nil || report.Left != 1 {
		t.Fatalf("report %+v, err %v: want the call's error and the line left", report, err)
	}
	if r := w.row(id); r.TriageState != db.UtteranceStatePending {
		t.Errorf("the line is %s, want pending", r.TriageState)
	}
}

// A call that fails as the same call may not (a dropped stream, an upstream's 5xx) is made again, three times at most
// (#24292): one such failure no longer leaves a round's lines, or a window run, unsorted.
func TestACallThatMaySucceedIsTriedAgain(t *testing.T) {
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		return rows(`{"id":"` + in.Lines[0].ID + `","outcome":"not_task","reason":"Thanks."}`)
	})
	w.run(t)
	w.model.mu.Lock()
	w.model.failNext = 2
	w.model.mu.Unlock()
	id := w.put(time.Minute, "s", "Thanks.", chat)
	if report, err := w.t.Now(t.Context()); err != nil || report.NotTask != 1 {
		t.Fatalf("report %+v, err %v: want the line sorted on the third call", report, err)
	}
	if n := len(w.model.calls()); n != 3 {
		t.Errorf("%d calls, want 3", n)
	}
	w.model.mu.Lock()
	w.model.failNext = 5
	w.model.mu.Unlock()
	other := w.put(30*time.Second, "s", "Thanks again.", chat)
	if _, err := w.t.Now(t.Context()); err == nil {
		t.Fatal("a call that kept failing sorted the line")
	}
	if n := len(w.model.calls()); n != 6 {
		t.Errorf("%d calls after a call that kept failing, want 6 (three more)", n)
	}
	if r := w.row(other); r.TriageState != db.UtteranceStatePending || w.row(id).TriageState != db.UtteranceStateSorted {
		t.Errorf("states %s and %s", w.row(id).TriageState, r.TriageState)
	}
	for _, c := range []struct {
		err  error
		want bool
	}{
		{fmt.Errorf("ai: read stream: %w", io.ErrUnexpectedEOF), true},
		{fmt.Errorf("ai: %w", context.DeadlineExceeded), false},
		{errors.New("ai: the reply does not decode"), false},
	} {
		if got := triage.Retryable(c.err); got != c.want {
			t.Errorf("Retryable(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// Nothing is read, sent or written while no module runs the triage, while the Task Kernel experiment is off, or while
// another round holds the lease; a second loop is refused.
func TestNothingRunsWithoutTheModuleOrTheExperiment(t *testing.T) {
	w := newWorld(t, func(prompts.OwnerWordsTriageInput) string { return rows() })
	if _, err := w.t.Now(t.Context()); !errors.Is(err, modapi.ErrOwnerUtteranceTriageUnavailable) {
		t.Errorf("Now without the loop: %v, want unavailable", err)
	}
	w.run(t)
	id := w.put(time.Minute, "s", "Ship it.", chat)
	w.host.SetKernelOff(true)
	if report, err := w.t.Now(t.Context()); err != nil || report != (modapi.OwnerUtteranceTriageReport{}) {
		t.Errorf("Now with the experiment off: %+v, %v", report, err)
	}
	w.host.SetKernelOff(false)
	w.st.SetBusy(true)
	if report, err := w.t.Now(t.Context()); err != nil || report != (modapi.OwnerUtteranceTriageReport{}) {
		t.Errorf("Now while another holds the lease: %+v, %v", report, err)
	}
	if err := w.t.Run(t.Context()); !errors.Is(err, modapi.ErrOwnerUtteranceTriageRunning) {
		t.Errorf("a second Run: %v, want running", err)
	}
	if calls := w.model.calls(); len(calls) != 0 || w.row(id).TriageState != db.UtteranceStatePending {
		t.Errorf("%d model calls, line %s: want none, pending", len(calls), w.row(id).TriageState)
	}
}

func TestTriageRequiresOptIn(t *testing.T) {
	for name, saved := range map[string]string{"unset": "", "false": "false", "null": "null", "invalid": `"true"`} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
				return rows(fmt.Sprintf(`{"id":%q,"outcome":"new","title":"Plan the trip","reason":"New request."}`, in.Lines[0].ID))
			})
			w.run(t)
			w.host.SetTriageSetting(saved)
			id := w.put(time.Minute, "s", "Plan the trip.", chat)
			ctx := t.Context()
			counts := w.st.Counts()
			if triage.Due(w.t, ctx, time.Time{}) {
				t.Error("a round is due while triage is off")
			}
			if got, err := triage.Sort(w.t, ctx); err != nil || got != (modapi.OwnerUtteranceTriageReport{}) {
				t.Errorf("sort while off = %+v, %v", got, err)
			}
			if got, err := w.t.Now(ctx); err != nil || got != (modapi.OwnerUtteranceTriageReport{}) {
				t.Errorf("Now while off = %+v, %v", got, err)
			}
			if w.st.Counts() != counts || w.st.LeaseRequests() != 0 || len(w.model.calls()) != 0 || len(w.host.Created()) != 0 ||
				w.row(id).TriageState != db.UtteranceStatePending {
				t.Fatal("disabled triage touched the queue, leased a round, called the model, or created a task")
			}
			w.host.SetTriageSetting("true")
			if !triage.Due(w.t, ctx, time.Time{}) {
				t.Fatal("the pending line is not due after enabling triage")
			}
			if got, err := w.t.Now(ctx); err != nil || got.Opened != 1 || len(w.model.calls()) != 1 ||
				len(w.host.Created()) != 0 || w.row(id).TriageState != db.UtteranceStateSorted {
				t.Fatalf("Now after enabling triage = %+v, %v", got, err)
			}
		})
	}
}

// The loop sorts at once when lines are waiting as it starts, and the round reads the backlog newest first, at most
// three batches of twenty, and leaves lines older than two days pending.
func TestTheLoopSortsTheBacklogNewestFirstWithinItsBound(t *testing.T) {
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		var out []string
		for _, l := range in.Lines {
			out = append(out, `{"id":"`+l.ID+`","outcome":"not_task","reason":"Chat."}`)
		}
		return rows(out...)
	})
	old := w.put(49*time.Hour, "s", "an old line", chat)
	var recent []int64
	for i := range 70 {
		recent = append(recent, w.put(time.Duration(70-i)*time.Minute, "s", fmt.Sprintf("line %d", i), chat))
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.t.Run(ctx) }()
	for len(w.model.calls()) < 3 || w.pending() > 11 {
		runtime.Gosched()
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for i, id := range recent {
		if want := i >= 10; (w.row(id).TriageState == db.UtteranceStateSorted) != want {
			t.Errorf("line %d (newest %d): %s", i, 70-i, w.row(id).TriageState)
		}
	}
	if w.row(old).TriageState != db.UtteranceStatePending {
		t.Error("a line older than the backlog was sorted")
	}
	if n := len(w.model.calls()); n != 3 {
		t.Errorf("%d model calls, want 3 in one round", n)
	}
	for _, c := range w.model.calls() {
		if len(c.in.Lines) != 20 {
			t.Errorf("a batch of %d lines, want 20", len(c.in.Lines))
		}
	}
}

func (w *world) pending() int {
	n := 0
	for _, r := range w.st.Rows() {
		if r.TriageState == db.UtteranceStatePending {
			n++
		}
	}
	return n
}

// The model reads the batch as data: the lines oldest first with their place, the turns around a conversation's line,
// the lane of a line sent to an Agent, where the session's recent lines went; the open tasks with their latest lines
// and sessions; the projects; the owner's latest corrections as examples, which a triage never overwrites.
func TestTheModelReadsTheBatchAsData(t *testing.T) {
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		var out []string
		for _, l := range in.Lines {
			out = append(out, `{"id":"`+l.ID+`","outcome":"attach","task":"`+taskShown(in, "Fix the login page")+`","reason":"Same matter."}`)
		}
		return rows(out...)
	})
	w.st.Tasks = []db.TriageTask{{ID: "todo_login", Title: "Fix the login page", Notes: "Users are sent back to the start.",
		Project: "web", UpdatedAt: time.Now(), Sessions: []db.TriageTaskSession{{MachineID: "mac-1", SessionID: "agent-1", Title: "login fix", Dir: "/work/web"}}}}
	w.run(t)
	w.put(30*time.Minute, "agent-1", "Look at the login redirect.", input)
	corrected := w.put(20*time.Minute, "chat-1", "Lunch at noon?", chat)
	w.st.Correct(corrected, "not_task")
	if _, err := w.t.Now(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.row(corrected).Triage != "" {
		t.Error("a line the owner sorted was sorted again")
	}
	later := w.put(2*time.Minute, "agent-1", "Does it work now?", input)
	chatLine := w.put(time.Minute, "chat-1", "And the signup page?", chat)
	// Its reply as the index keeps it: the assistant's items before the owner's next message (its answer last), then
	// that message (#24292). The answer is shown whole up to 800 characters, the owner's next message up to 300.
	answer := "Signup works: " + strings.Repeat("checked ", 70)
	next := "Then " + strings.Repeat("more ", 80)
	w.st.Turns = map[string][2][]db.SearchItemRow{w.row(chatLine).ItemID: {
		{{Role: "assistant", Body: "The login page is fixed."}},
		{{Role: "assistant", Body: "I will check signup."}, {Role: "assistant", Body: answer}, {Role: "user", Body: next}}}}
	if _, err := w.t.Now(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := w.model.calls()
	if len(calls) != 2 {
		t.Fatalf("%d calls, want 2", len(calls))
	}
	if !strings.Contains(calls[0].system, "Write each \"reason\" and \"title\" in English") {
		t.Errorf("the system prompt does not ask for the owner's language:\n%s", calls[0].system)
	}
	in := calls[1].in
	if len(in.Lines) != 2 || in.Lines[0].ID != fmt.Sprintf("m%d", later) || in.Lines[1].ID != fmt.Sprintf("m%d", chatLine) {
		t.Fatalf("lines %+v, want the two new ones, oldest first", in.Lines)
	}
	agentLine, convLine := in.Lines[0], in.Lines[1]
	if agentLine.Lane == "" || len(in.Lanes) != 1 || in.Lanes[0].ID != agentLine.Lane || in.Lanes[0].Directory != "/work/agent-1" {
		t.Errorf("the Agent's line and lanes: %+v %+v", agentLine, in.Lanes)
	}
	if agentLine.SessionHint == nil || agentLine.SessionHint.Task != taskShown(in, "Fix the login page") || agentLine.SessionHint.Lines != 1 {
		t.Errorf("the hint = %+v, want todo_login after one line", agentLine.SessionHint)
	}
	if convLine.Lane != "" || len(convLine.Before) != 1 || convLine.Before[0].Text != "The login page is fixed." ||
		len(convLine.After) != 3 || convLine.After[0].Text != "I will check signup." || convLine.After[1].Text != strings.TrimSpace(answer) ||
		convLine.After[2].Role != "user" || len([]rune(convLine.After[2].Text)) > 301 {
		t.Errorf("the conversation's line = %+v", convLine)
	}
	if len(in.Tasks) != 1 || in.Tasks[0].ID != "t1" || in.Tasks[0].Project != "web" || len(in.Tasks[0].Latest) != 1 ||
		in.Tasks[0].Latest[0] != "Look at the login redirect." || in.Tasks[0].Sessions[0].Directory != "/work/web" {
		t.Errorf("tasks = %+v", in.Tasks)
	}
	if len(in.Projects) != 1 || in.Projects[0] != "web" {
		t.Errorf("projects = %v", in.Projects)
	}
	if len(in.Corrections) != 1 || in.Corrections[0].Text != "Lunch at noon?" || in.Corrections[0].Now != "not_task" ||
		in.Corrections[0].Was != "pending" {
		t.Errorf("corrections = %+v", in.Corrections)
	}
}

// A round renews its lease while it runs, so a round of slow batches never outlives it and lets another holder in.
func TestARoundRenewsItsLeaseWhileItRuns(t *testing.T) {
	renewed := make(chan struct{}, 1)
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		select { // the model is slow: the lease is renewed before it answers
		case <-renewed:
		case <-time.After(10 * time.Second):
			t.Error("the lease was not renewed during the round")
		}
		return rows(`{"id":"` + in.Lines[0].ID + `","outcome":"not_task","reason":"Thanks only."}`)
	})
	w.st.OnRenew = func() error {
		select {
		case renewed <- struct{}{}:
		default:
		}
		return nil
	}
	triage.RenewEvery(w.t, time.Millisecond)
	w.run(t)
	id := w.put(time.Minute, "chat-1", "Thanks!", chat)
	if _, err := w.t.Now(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := w.row(id); r.Triage != "not_task" || w.st.Renewals() == 0 {
		t.Fatalf("line %q after %d renewals, want not_task after at least one", r.Triage, w.st.Renewals())
	}
}

// A round whose lease another holder took over stops at once: the lines it had not written stay pending for that
// holder, and no task is created twice.
func TestARoundEndsWhenItsLeaseIsLost(t *testing.T) {
	answered := make(chan struct{})
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		<-answered // the model has not answered when the lease is lost
		return rows(`{"id":"` + in.Lines[0].ID + `","outcome":"new","title":"Never opened","reason":"New work."}`)
	})
	t.Cleanup(func() { close(answered) })
	w.st.OnRenew = func() error { return db.ErrConversationLeaseLost }
	triage.RenewEvery(w.t, time.Millisecond)
	w.run(t)
	id := w.put(time.Minute, "chat-1", "Please write the release notes.", chat)
	if _, err := w.t.Now(t.Context()); !errors.Is(err, triage.ErrLeaseLost) {
		t.Fatalf("Now = %v, want the lease lost", err)
	}
	if r := w.row(id); r.TriageState != db.UtteranceStatePending || len(w.host.Created()) != 0 {
		t.Fatalf("line %s, %d tasks created, want it pending and none", r.TriageState, len(w.host.Created()))
	}
}
