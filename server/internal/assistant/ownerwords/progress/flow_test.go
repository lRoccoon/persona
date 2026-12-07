package progress_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/progress"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// brief is the data a run's brief carries.
func brief(t *testing.T, text string) prompts.OwnerWordsProgressData {
	t.Helper()
	_, data, ok := strings.Cut(text, "(it may be in any language):\n\n")
	if !ok {
		t.Fatalf("no data in the brief:\n%s", text)
	}
	var d prompts.OwnerWordsProgressData
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		t.Fatalf("the brief's data: %v\n%s", err, data)
	}
	return d
}

func taskIDs(d prompts.OwnerWordsProgressData) []string {
	var out []string
	for _, t := range d.Tasks {
		out = append(out, t.ID)
	}
	return out
}

// A run lists by cursors only: a task whose session has turns no run read, or a line of the owner's with no response
// yet; never one with every line answered and nothing new in its sessions. The first twelve by newest activity are
// read now, the rest wait, named in the brief.
func TestARunListsByCursorsOnly(t *testing.T) {
	w := newWorld(t)
	answered := w.task("todo_quiet", "Quiet task", nil, "done already?")
	if err := w.st.WriteProgress(t.Context(), db.ProgressWrite{TaskID: "todo_quiet", Responses: []db.UtteranceResponseRow{
		{UtteranceID: answered[0], Summary: "It answered.", Kind: db.ResponseAnswered, RunID: "run_0", UpdatedAt: time.Now()}}}); err != nil {
		t.Fatal(err)
	}
	w.task("todo_moved", "Session moved", []string{"agent-1"})
	w.task("todo_still", "Session stale", []string{"agent-2"})
	var many []string
	for i := range 12 {
		id := "todo_many_" + string(rune('a'+i))
		many = append(many, id)
		w.task(id, "Many "+id, nil, "line of "+id)
	}
	list := []proto.Session{
		{MachineID: "mac-1", SessionID: "agent-1", Rev: 7, UpdatedAt: time.Now().UTC()},
		{MachineID: "mac-1", SessionID: "agent-2", Rev: 3, UpdatedAt: time.Now().Add(-48 * time.Hour).UTC()},
	}
	w.base.SetSessions("mac-1", list...)
	w.run(2 * time.Hour)
	if _, err := w.p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	d := brief(t, w.started().Text)
	ids := taskIDs(d)
	if len(ids) != 12 || len(d.NotReadYet) != 1 {
		t.Fatalf("listed %v, waiting %v: want 12 and 1", ids, d.NotReadYet)
	}
	if slices.Contains(ids, "todo_quiet") || slices.Contains(ids, "todo_still") {
		t.Errorf("a task with nothing new was listed: %v", ids)
	}
	if ids[0] != "todo_moved" {
		t.Errorf("the session that moved just now is the newest activity: %v", ids)
	}
	if d.Tasks[0].Sessions[0].Moved != true || d.Tasks[0].Sessions[0].Machine != "mac-1" {
		t.Errorf("the moved session: %+v", d.Tasks[0].Sessions)
	}
	if d.NotReadYet[0].ID != many[0] {
		t.Errorf("the oldest activity waits: %v", d.NotReadYet)
	}
}

// A return after longer away than the setting starts a run; a shorter one, a threshold of 0, an app online all along
// and the very first presence do not. A run nobody asked for with nothing to tell shows nothing.
func TestTheOwnerComingBackStartsARun(t *testing.T) {
	w := newWorld(t)
	w.task("todo_login", "Fix the login page", []string{"agent-1"}, "fix the redirect")
	w.sessions("agent-1")
	w.run(2 * time.Hour)
	now := time.Now().UTC()
	w.p.Presence(now.Add(-5*time.Hour), modapi.OwnerPresenceSpoke) // first seen: no return to tell
	w.p.Presence(now.Add(-4*time.Hour), modapi.OwnerPresenceSpoke) // an hour later: not away long enough
	progress.Settle(w.p)
	if got := w.host.Conversations(); len(got) != 0 {
		t.Fatalf("a run started without a return: %+v", got)
	}
	w.p.Presence(now.Add(-4*time.Hour+time.Minute), modapi.OwnerPresenceOnline)
	w.p.Presence(now.Add(-time.Hour), modapi.OwnerPresenceSpoke) // online all along: present
	progress.Settle(w.p)
	if got := w.host.Conversations(); len(got) != 0 {
		t.Fatalf("a run started while an app was online: %+v", got)
	}
	w.p.Presence(now.Add(-50*time.Minute), modapi.OwnerPresenceOffline)
	w.p.Presence(now, modapi.OwnerPresenceOnline) // back after 50 minutes: not away
	progress.Settle(w.p)
	if got := w.host.Conversations(); len(got) != 0 {
		t.Fatalf("a run started after 50 minutes: %+v", got)
	}
	w.p.Presence(now.Add(time.Minute), modapi.OwnerPresenceOffline)
	w.p.Presence(now.Add(3*time.Hour), modapi.OwnerPresenceOnline) // back after three hours
	s := w.started()
	if !strings.Contains(s.Text, "has just come back after about 3 hours away") {
		t.Errorf("the brief says nothing of the return:\n%s", s.Text)
	}
	if !strings.HasPrefix(w.card().Title, "While you were away") {
		t.Errorf("the card's title: %q", w.card().Title)
	}

	quiet := newWorld(t)
	quiet.run(2 * time.Hour)
	quiet.p.Presence(now, modapi.OwnerPresenceOffline)
	quiet.p.Presence(now.Add(3*time.Hour), modapi.OwnerPresenceOnline)
	progress.Settle(quiet.p)
	if len(quiet.host.Conversations()) != 0 || len(quiet.host.Cards()) != 0 {
		t.Errorf("a return with nothing to tell showed something: %v %v", quiet.host.Conversations(), quiet.host.Cards())
	}

	off := newWorld(t)
	off.task("todo_login", "Fix the login page", nil, "fix it")
	off.run(0)
	off.p.Presence(now, modapi.OwnerPresenceOffline)
	off.p.Presence(now.Add(30*time.Hour), modapi.OwnerPresenceOnline)
	progress.Settle(off.p)
	if len(off.host.Conversations()) != 0 {
		t.Error("the return trigger ran with the setting at 0")
	}
}

func TestProgressWithTriageOff(t *testing.T) {
	for _, trigger := range []string{"manual", "on return"} {
		t.Run(trigger, func(t *testing.T) {
			w := newWorld(t)
			w.host.SetTriageSetting("true")
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- w.triage.Run(ctx) }()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			w.waitFor("triage checked the empty queue", func() bool { return w.st.Counts() != 0 })
			w.host.SetTriageSetting("false")
			w.task("todo_login", "Fix the login page", nil, "fix the redirect")
			id := w.st.Put(db.OwnerUtteranceRow{At: time.Now().UTC(), Channel: db.UtteranceChannelPersona,
				MachineID: "mac-hub", SessionID: "main-1", ItemID: "pending", Text: "Plan the trip.", Source: db.UtteranceSourceOwnerApp})
			w.run(2 * time.Hour)
			if trigger == "manual" {
				if got, err := w.p.Start(ctx); err != nil || !got.Started {
					t.Fatalf("Start = %+v, %v", got, err)
				}
			} else {
				now := time.Now().UTC()
				w.p.Presence(now.Add(-3*time.Hour), modapi.OwnerPresenceOffline)
				w.p.Presence(now, modapi.OwnerPresenceOnline)
			}
			if started := w.started(); !strings.Contains(started.Text, "todo_login") {
				t.Errorf("the progress summary omitted the existing task: %s", started.Text)
			}
			if got := w.st.LeaseRequests(); got != 1 || len(w.host.Created()) != 0 {
				t.Errorf("lease requests = %d, tasks created = %d, want one progress lease and no new tasks", got, len(w.host.Created()))
			}
			pending, err := w.st.PendingOwnerUtterances(ctx, time.Now().Add(-time.Hour), 10)
			if err != nil || len(pending) != 1 || pending[0].ID != id {
				t.Errorf("the unsorted message was not kept pending: %+v, %v", pending, err)
			}
		})
	}
}

// Without the loop (the module off) nothing runs: Start answers unavailable and presence is ignored.
func TestNothingRunsWithoutTheLoop(t *testing.T) {
	w := newWorld(t)
	w.task("todo_login", "Fix the login page", nil, "fix it")
	if _, err := w.p.Start(t.Context()); !errors.Is(err, modapi.ErrOwnerWordsProgressUnavailable) {
		t.Fatalf("start without the loop: %v", err)
	}
	w.p.Presence(time.Now(), modapi.OwnerPresenceOnline)
	if len(w.host.Conversations())+len(w.host.Cards()) != 0 {
		t.Fatal("something ran without the loop")
	}
	w.run(2 * time.Hour)
	if err := w.p.Run(context.Background(), nil); !errors.Is(err, modapi.ErrOwnerWordsProgressRunning) {
		t.Fatalf("a second loop: %v", err)
	}
}

// A whole run: the card is there at once when asked for, the run's conversation reads a task (its sessions after the
// owner's line, the reading model's findings and a token), writes what it judged (refused whole when it does not hold),
// and finishes; the card fills in, in its fixed order, each task where its to-do view puts it; the next run reads only
// after the cursors this one left.
func TestAWholeRun(t *testing.T) {
	w := newWorld(t)
	lines := w.task("todo_login", "Fix the login page", []string{"agent-1"}, "fix the redirect", "and add a test")
	w.task("todo_docs", "Write the docs", []string{"agent-2"})
	w.view("todo_login", assistantwire.TodoListSectionNeedsYou)
	w.view("todo_docs", assistantwire.TodoListSectionWorking)
	w.sessions("agent-1", "agent-2")
	w.transcript("agent-1",
		proto.Item{ID: "todo_login-0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "fix the redirect"},
		proto.Item{ID: "a1", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Fixed the redirect in login.ts; pushed."},
		proto.Item{ID: "t1", Seq: 12, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"go test ./..."}`)},
		proto.Item{ID: "a2", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "Should I merge it, or wait for review?"})
	w.transcript("agent-2", proto.Item{ID: "d1", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "The docs are written."})
	w.readingModel(`{"lines":[{"id":"1","what_happened":"fixed","quote":"Fixed the redirect","suggested_kind":"answered"}],"task":{"digest":"fixed, asks to merge","suggested_state":"waiting_on_you"}}`)
	w.run(2 * time.Hour)
	if out, err := w.p.Start(t.Context()); err != nil || !out.Started {
		t.Fatalf("start: %+v %v", out, err)
	}
	w.waitFor("the card", func() bool { return len(w.host.Cards()) > 0 })
	if title := w.card().Title; title != "How your matters stand" {
		t.Errorf("an asked-for card: %q", title)
	}
	s := w.started()
	if !strings.Contains(s.Text, "has asked how their matters are going") || s.Title != "Progress summary" {
		t.Errorf("the brief: %q\n%s", s.Title, s.Text)
	}
	if out, _ := w.p.Start(t.Context()); out.Started || out.Tasks != 2 {
		t.Errorf("a second ask while it runs: %+v", out)
	}
	ctx := t.Context()
	if _, err := w.p.Read(ctx, modapi.ToolCall{Machine: "mac-1", Session: "main-1"}, modapi.OwnerWordsProgressRead{Task: "todo_login"}); !errors.Is(err, modapi.ErrOwnerWordsProgressNotRun) {
		t.Fatalf("a read from another conversation: %v", err)
	}
	if _, err := w.p.Read(ctx, call(s), modapi.OwnerWordsProgressRead{Task: "todo_other"}); err == nil || !strings.Contains(err.Error(), "todo_login") {
		t.Fatalf("a read of a task not listed: %v", err)
	}
	read, err := w.p.Read(ctx, call(s), modapi.OwnerWordsProgressRead{Task: "todo_login"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read, "Findings of the reading model (reader-model)") || !strings.Contains(read, `"suggested_state":"waiting_on_you"`) {
		t.Fatalf("the read:\n%s", read)
	}
	token := strings.Fields(strings.TrimPrefix(read, "Read token: "))[0]
	w.mu.Lock()
	shown := w.shown[0]
	asked := w.reads[0]
	w.mu.Unlock()
	if asked["turns"] == nil || asked["after_seq"] != nil {
		t.Errorf("a session no run read is read by its last turns: %v", asked)
	}
	if len(shown.Lines) != 2 || shown.Lines[0].Text != "fix the redirect" || !strings.Contains(shown.Sessions[0].Turns, "Owner: fix the redirect") ||
		!strings.Contains(shown.Sessions[0].Turns, "→ Bash go test ./...") {
		t.Errorf("what the reading model read: %+v", shown)
	}

	bad := modapi.OwnerWordsProgressWrite{Task: "todo_login", Read: token, Responses: []modapi.OwnerWordsResponse{
		{Utterance: modapi.OwnerUtteranceID(itoa(lines[0])), Summary: "Fixed and pushed.", Kind: "answered"},
		{Utterance: "999", Summary: "x", Kind: "answered"}}}
	if _, err := w.p.Write(ctx, call(s), bad); err == nil || !strings.Contains(err.Error(), "report.response.not_listed") {
		t.Fatalf("a write naming a line not listed: %v", err)
	}
	if len(w.st.Responses()) != 0 {
		t.Fatal("a refused write kept something")
	}
	good := modapi.OwnerWordsProgressWrite{Task: "todo_login", Read: token,
		Responses: []modapi.OwnerWordsResponse{
			{Utterance: modapi.OwnerUtteranceID(itoa(lines[0])), Summary: "Fixed the redirect and pushed.", Kind: "answered"},
			{Utterance: modapi.OwnerUtteranceID(itoa(lines[1])), Summary: "No test yet.", Kind: "no_answer"}},
		Progress:  &modapi.OwnerWordsTaskProgress{Summary: "Fixed; asks whether to merge.", State: "waiting_on_you", On: "merge or wait"},
		Decisions: []modapi.OwnerWordsDecision{{Question: "Merge the login fix now?", Options: []string{"Merge", "Wait for review"}}}}
	if text, err := w.p.Write(ctx, call(s), good); err != nil || !strings.Contains(text, "Not written yet: todo_docs") {
		t.Fatalf("write: %q %v", text, err)
	}
	if r := w.st.Responses()[lines[0]]; r.Kind != db.ResponseAnswered || !strings.Contains(string(r.Basis), `"to_seq":13`) {
		t.Errorf("the response: %+v", r)
	}
	if p, ok := w.st.Progress("todo_login"); !ok || p.State != db.ProgressWaitingOnYou || p.On != "merge or wait" {
		t.Errorf("the progress: %+v", p)
	}
	v := w.card()
	if keys := sectionKeys(v); !slices.Equal(keys, []string{"status", "decide", "unanswered", "working"}) {
		t.Errorf("the card's sections: %v", keys)
	}
	decide := v.Sections[1].Items
	if len(decide) != 1 || !strings.Contains(decide[0].Title, "Merge the login fix now?") || decide[0].Action.Open != "persona://session/mac-hub/"+s.Conversation {
		t.Errorf("the decision row: %+v", decide)
	}
	if u := v.Sections[2].Items; len(u) != 1 || !strings.Contains(u[0].Title, "and add a test") || u[0].Action.Open != "persona://session/mac-1/agent-1" {
		t.Errorf("the unanswered row: %+v", u)
	}

	docs, err := w.p.Read(ctx, call(s), modapi.OwnerWordsProgressRead{Task: "todo_docs"})
	if err != nil {
		t.Fatal(err)
	}
	w.view("todo_docs", assistantwire.TodoListSectionJustFinished) // its Agent finished
	if _, err := w.p.Write(ctx, call(s), modapi.OwnerWordsProgressWrite{Task: "todo_docs", Read: strings.Fields(strings.TrimPrefix(docs, "Read token: "))[0],
		Progress: &modapi.OwnerWordsTaskProgress{Summary: "Written; read them.", State: "done_for_review"}}); err != nil {
		t.Fatal(err)
	}
	if keys := sectionKeys(w.card()); !slices.Equal(keys, []string{"status", "decide", "unanswered", "done_for_review"}) {
		t.Errorf("the card's sections after the second task: %v", keys)
	}
	if text, err := w.p.Finish(ctx, call(s), "Told them about the merge."); err != nil || !strings.Contains(text, "up to date") {
		t.Fatalf("finish: %q %v", text, err)
	}
	w.waitFor("the run's end", func() bool { return len(w.host.Archived()) == 1 })
	if status := w.card().Sections[0].Items[0].Text; !strings.HasPrefix(status, "Updated ") {
		t.Errorf("the finished card's status: %q", status)
	}
	if decide := w.card().Sections[1]; decide.Key != "decide" || !strings.Contains(decide.Items[0].Title, "Merge the login fix now?") {
		t.Errorf("the run's decision left the card when the run ended: %+v", decide)
	}
	if _, err := w.p.Write(ctx, call(s), good); !errors.Is(err, modapi.ErrOwnerWordsProgressNotRun) {
		t.Errorf("a write after the run: %v", err)
	}

	// The next run starts after the cursors: the login session is read after seq 13, and its brief carries the note.
	w.mu.Lock()
	w.items["agent-1"] = append(w.items["agent-1"], proto.Item{ID: "a3", Seq: 14, Role: "assistant", Kind: proto.KindText, Text: "Merged."})
	w.mu.Unlock()
	w.base.SetSessions("mac-1", proto.Session{MachineID: "mac-1", SessionID: "agent-1", Rev: 200, UpdatedAt: time.Now().UTC()},
		proto.Session{MachineID: "mac-1", SessionID: "agent-2", Rev: 101, UpdatedAt: time.Now().UTC()})
	if _, err := w.p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.waitFor("the second run", func() bool { return len(w.host.Conversations()) == 2 })
	s2 := w.started()
	d := brief(t, s2.Text)
	if !slices.Equal(taskIDs(d), []string{"todo_login"}) || d.LastRun == nil || d.LastRun.Note != "Told them about the merge." {
		t.Fatalf("the second run's list: %v, last run %+v", taskIDs(d), d.LastRun)
	}
	if _, err := w.p.Read(ctx, call(s2), modapi.OwnerWordsProgressRead{Task: "todo_login"}); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	last := w.reads[len(w.reads)-1]
	w.mu.Unlock()
	if last["after_seq"] != float64(13) {
		t.Errorf("the second run read %v, want after seq 13", last)
	}
	ids := w.host.Cards()
	if len(ids) != 2 {
		t.Fatalf("cards: %v", ids)
	}
	if old, _ := w.host.Card(ids[0]); firstText(old.Views[len(old.Views)-1]) != "A newer summary replaced this one." {
		t.Errorf("the first card was not retired: %q", firstText(old.Views[len(old.Views)-1]))
	}
	// The newer card takes the pin before the old one's last drawing, so that drawing reaches the apps unpinned.
	if got := w.host.Pinned("main-1"); got != ids[1] {
		t.Errorf("pinned %q, want the newer card %q", got, ids[1])
	}
	steps := w.host.Steps()
	retired := -1
	for k, step := range steps {
		if step == "draw "+ids[0] {
			retired = k
		}
	}
	if i := slices.Index(steps, "show "+ids[1]); i < 0 || retired < i {
		t.Errorf("the old card was retired before the new one took the pin: %v", steps)
	}
}

func firstText(v wire.View) string {
	if len(v.Sections) == 0 || len(v.Sections[0].Items) == 0 {
		return ""
	}
	return v.Sections[0].Items[0].Text
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// The read budget: past a run's, a read says to leave the task for the next run; a task over its share keeps its start
// and its end, marked.
func TestTheReadBudget(t *testing.T) {
	w := newWorld(t)
	var sessions []string
	for i := range 12 {
		id := "agent-" + itoa(int64(i))
		sessions = append(sessions, id)
		w.task("todo_"+id, "Task "+id, []string{id}, "go on "+id)
		var items []proto.Item
		for j := range 40 {
			items = append(items, proto.Item{ID: id + "-" + itoa(int64(j)), Seq: j + 1, Role: "assistant", Kind: proto.KindText,
				Text: strings.Repeat("work ", 400)})
		}
		w.transcript(id, items...)
	}
	w.sessions(sessions...)
	w.run(2 * time.Hour)
	if _, err := w.p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := w.started()
	var spent bool
	for i := range 12 {
		text, err := w.p.Read(t.Context(), call(s), modapi.OwnerWordsProgressRead{Task: assistantwire.TaskID("todo_agent-" + itoa(int64(i)))})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, "read budget is spent") {
			spent = true
			break
		}
		if !strings.Contains(text, "characters in the middle not read") || !strings.Contains(text, "Not read yet in agent-") {
			t.Fatalf("a task over its share was not cut:\n%.400s", text)
		}
	}
	if !spent {
		t.Error("twelve tasks of 80 KB each never spent the run's 400 KB")
	}
}

// The card's confirm page applies the owner's choices at once: a new task kept, a new task that is none (its lines
// corrected, the task closed), an unsure line put on a task; a value the card does not offer is refused, a row it no
// longer offers means the card changed; the card is drawn again with the settled rows.
func TestTheCardsConfirmPage(t *testing.T) {
	w := newWorld(t)
	w.task("todo_login", "Fix the login page", nil, "fix the redirect")
	opened := w.task("todo_new", "Rename the repo", nil, "rename the repo to persona")
	w.st.Link(opened[0], "todo_new", true, time.Now())
	junk := w.task("todo_junk", "Lunch", nil, "lunch at noon")
	w.st.Link(junk[0], "todo_junk", true, time.Now())
	unsure := w.st.Put(db.OwnerUtteranceRow{At: time.Now().UTC(), Channel: db.UtteranceChannelPersona, MachineID: "mac-hub", SessionID: "main-1",
		ItemID: "u1", Text: "and the logout too", Source: db.UtteranceSourceOwnerApp})
	w.st.SetTriage(unsure, "unsure")
	w.run(2 * time.Hour)
	if _, err := w.p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.started()
	key := w.host.Cards()[0]
	v := w.card()
	page, ok := v.Pages["confirm"]
	if !ok {
		t.Fatalf("no confirm page: %+v", v)
	}
	var fields []string
	for _, c := range page.Sections[0].Items {
		if c.Type == "field" {
			fields = append(fields, c.Name)
		}
	}
	want := []string{"task:todo_junk", "task:todo_new", "line:" + itoa(unsure)}
	slices.Sort(fields)
	slices.Sort(want)
	if !slices.Equal(fields, want) {
		t.Fatalf("the form's fields %v, want %v", fields, want)
	}
	apply := func(values map[string]string) int {
		serve, ours := w.p.Apply("main-1", key, wire.ViewActionInput{Action: "apply", Page: "confirm", Values: values, ClientMsgID: "c1"})
		if !ours {
			t.Fatal("the progress card was not the progress's")
		}
		rec := httptest.NewRecorder()
		serve(rec, httptest.NewRequest(http.MethodPost, "/", nil))
		return rec.Code
	}
	if serve, ours := w.p.Apply("other-conversation", key, wire.ViewActionInput{Action: "apply", Page: "confirm"}); ours {
		rec := httptest.NewRecorder()
		serve(rec, httptest.NewRequest(http.MethodPost, "/", nil))
		if rec.Code != http.StatusConflict {
			t.Errorf("the card's key in another conversation: %d", rec.Code)
		}
	}
	if _, ours := w.p.Apply("main-1", "view_other", wire.ViewActionInput{}); ours {
		t.Error("another card was taken for the progress card")
	}
	if code := apply(map[string]string{"task:todo_new": "delete"}); code != 400 {
		t.Errorf("a value not offered: %d", code)
	}
	if code := apply(map[string]string{"task:todo_elsewhere": "keep"}); code != 409 {
		t.Errorf("a row not offered: %d", code)
	}
	if code := apply(map[string]string{"task:todo_new": "keep", "task:todo_junk": "not_task", "line:" + itoa(unsure): "task:todo_login"}); code != 200 {
		t.Fatalf("apply: %d", code)
	}
	if seen := w.st.Opened(); !seen["todo_new"] || !seen["todo_junk"] {
		t.Errorf("seen: %v", seen)
	}
	if closed := w.host.Closed(); !slices.Equal(closed, []string{"todo_junk"}) {
		t.Errorf("closed: %v", closed)
	}
	if l := w.st.Links(); l[junk[0]].TaskID != "" || l[unsure].TaskID != "todo_login" || l[unsure].By != db.TaskWordsByOwner {
		t.Errorf("links: %+v", l)
	}
	after := w.card()
	if _, still := after.Pages["confirm"]; still {
		t.Errorf("the settled form is still offered: %+v", after.Pages["confirm"])
	}
	var settled []string
	for _, sec := range after.Sections {
		if sec.Key == "confirm" {
			for _, it := range sec.Items {
				settled = append(settled, it.Subtitle)
			}
		}
	}
	for _, want := range []string{"Kept", "Not a task", "Put on the task you chose"} {
		if !slices.Contains(settled, want) {
			t.Errorf("settled rows %q lack %q", settled, want)
		}
	}
	if code := apply(map[string]string{"task:todo_new": "keep"}); code != 409 {
		t.Errorf("a row settled already: %d", code)
	}
}

// A task the triage suggested is created only when the owner adds it on the confirm page (#25296): added, it is made
// with the suggestion's title and every line about it goes onto it; called not a task, those lines are corrected so
// and nothing is created; left, nothing changes.
func TestASuggestedTaskIsCreatedOnlyWhenTheOwnerAddsIt(t *testing.T) {
	w := newWorld(t)
	w.task("todo_login", "Fix the login page", nil, "fix the redirect")
	put := func(item, text, triage string) int64 {
		id := w.st.Put(db.OwnerUtteranceRow{At: time.Now().UTC(), Channel: db.UtteranceChannelPersona, MachineID: "mac-hub",
			SessionID: "main-1", ItemID: item, Text: text, Source: db.UtteranceSourceOwnerApp})
		w.st.SetTriage(id, triage)
		return id
	}
	dentist := put("s1", "book a dentist for next week", "suggest:Book a dentist appointment")
	slot := put("s2", "a morning slot", "joins:"+itoa(dentist))
	lunch := put("s3", "lunch at noon", "suggest:Lunch")
	later := put("s4", "look at flights in March", "suggest:Book March flights")
	w.run(2 * time.Hour)
	if _, err := w.p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.started()
	if len(w.host.Created()) != 0 {
		t.Fatalf("tasks were created before the owner added any: %v", w.host.Created())
	}
	key := w.host.Cards()[0]
	serve, _ := w.p.Apply("main-1", key, wire.ViewActionInput{Action: "apply", Page: "confirm", ClientMsgID: "c1",
		Values: map[string]string{"suggest:" + itoa(dentist): "add", "suggest:" + itoa(lunch): "not_task", "suggest:" + itoa(later): "skip"}})
	rec := httptest.NewRecorder()
	serve(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != 200 {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body)
	}
	created := w.host.Created()
	if len(created) != 1 || created[0].Title != "Book a dentist appointment" {
		t.Fatalf("created %+v, want only the dentist task", created)
	}
	l := w.st.Links()
	if l[dentist].TaskID != created[0].ID || l[slot].TaskID != created[0].ID || l[dentist].By != db.TaskWordsByOwner {
		t.Errorf("the suggestion's lines are not on its task: %+v", l)
	}
	for _, r := range w.st.Rows() {
		switch r.ID {
		case lunch:
			if r.Corrected != "not_task" {
				t.Errorf("the lunch line: %q", r.Corrected)
			}
		case later:
			if r.Corrected != "" {
				t.Errorf("a suggestion left as it is was settled: %q", r.Corrected)
			}
		}
	}
}
