//go:build !assistant_shard || assistant_todo

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs/briefstest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What an extension's token is shown of the to-dos (todo_scope.go, #10941): nothing of a to-do whose history may hold
// the health space's words, on any route of the to-dos, a write's answer, an event or the knowledge base it writes to;
// every row it is shown is a device's. The names, titles and words below are made up.

// scopeHistory writes what to-do id's run sid was told in the main conversation.
func scopeHistory(t *testing.T, e *todoEnv, id, sid string) {
	t.Helper()
	if _, err := e.s.appendFeedAt(context.Background(), "conv1", feedRouted, id, map[string]string{"text": scopeTold,
		"machine_id": "server", "session_id": sid}, time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
}

// The probes of #10941 and of its review: an extension's list and items carry nothing of a to-do whose run works in
// the health space (its run's question, title, directory, words and report to its supervisor, the decision line its
// supervisor's review stands on), of a task a health conversation handed out (its title, notes and the owner's
// message in its brief), nor of a step of the space rolled up onto its parent's row: those to-dos are not on its list,
// and their routes answer 404. Every row it does get is a device's, byte for byte, the list's counts too, and so are
// the answers of a to-do outside the space; a device reads every word, and its answers are the same bytes whatever an
// extension read meanwhile.
func TestTodoRowsToAnExtension(t *testing.T) {
	const works, eggs, form, did = "charting the resting heart rate", "How many eggs this week?", "Which form do you need?",
		"Compared the sleep diary with the new dose"
	const clinic, notes, asked = "Book the sleep clinic for the insomnia", "Bring the sleep diary and the new dose",
		"I can't sleep since the new dose, please book the clinic"
	health := identity.HealthDir("/home/owner")
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		ctx := context.Background()
		// Universal-main supervision requires the fixture's supervisor to be the actual main conversation (#5732).
		setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
		at := time.Now().UTC().Add(-time.Minute)
		run := func(id, title, cwd, state, text string) proto.Session {
			c := scopeSession(id, title, cwd)
			c.State, c.StateSince, c.UpdatedAt = state, at, at
			switch state {
			case proto.StateNeedsYou:
				c.Status, c.Asks = proto.StatusBlocked, text
			case proto.StateWorking:
				c.Status, c.Activity = proto.StatusWorking, text
			}
			return c
		}
		e.sessions("server", append(scopeListed()[:2:2],
			run("h1", "Sleep log", health, proto.StateNeedsYou, scopeAsk),
			run("h2", "Heart log", health, proto.StateWorking, works),
			run("h4", "Diet diary", health, proto.StateNeedsYou, eggs),
			run("h5", "Dose chart", health, proto.StateIdle, ""),
			run("h6", "Blood pressure", health, proto.StateIdle, ""),
			run("s1", "Paperwork", "/home/owner/forms", proto.StateNeedsYou, form))...)
		asking, working, plain := e.create("Log the week's sleep").ID, e.create("Chart the heart rate").ID, e.create("Renew the passport").ID
		parent, step := e.create("Plan the meals").ID, e.create("Count the eggs").ID
		e.must("PATCH", "/api/v1/todos/"+step, `{"part_of":"`+parent+`"}`)
		for id, sid := range map[string]string{asking: "h1", working: "h2", step: "h4", plain: "s1"} {
			e.must("PUT", "/api/v1/todos/"+id+"/agents/server/"+sid, "")
		}
		// A supervised task whose health run reports to its supervisor, and one that waits on the owner's decision,
		// whose ask stands on its health run's closeout.
		task := func(title, sid string) string {
			t.Helper()
			task, err := e.s.createTaskTodo(ctx, title, "", "conv1", "", "")
			if err != nil {
				t.Fatal(err)
			}
			e.must("PUT", "/api/v1/todos/"+task.ID+"/agents/server/"+sid, "")
			e.s.todos.mu.Lock()
			e.s.todos.todos[task.ID].Supervision = &Supervision{Supervisor: "conv1"}
			e.s.todos.mu.Unlock()
			return task.ID
		}
		reporting, deciding := task("Chart the readings", "h5"), task("Chart the doses", "h6")
		raw, _ := json.Marshal(map[string]any{"kind": "progress", "text": scopeReport})
		if _, err := e.s.reportToSupervisor(ctx, "server", "h5", raw, time.Now()); err != nil {
			t.Fatal(err)
		}
		e.s.putWork(ctx, db.SessionWork{MachineID: "server", SessionID: "h6", TurnAt: time.Now().UTC(),
			Work: proto.WorkState{Line: did, Closeout: &proto.Closeout{Status: "not_done", Did: []string{did}}}})
		if out, err := reviewErr(e.s, deciding, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "why_owner": "priority",
			"reason": "Which dose schedule to chart", "recommend": "Morning", "cost_of_waiting": "a day",
			"options": []map[string]string{{"label": "Morning", "leads_to": "a"}, {"label": "Night", "leads_to": "b"}}}); err != nil {
			t.Fatalf("review: %v %s", err, out)
		}
		// A task a health conversation handed out, from the owner's message there.
		handed, err := e.s.createTaskTodo(ctx, clinic, notes, "h0", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.tbriefs.Create(ctx, e.s, briefs.BriefRecord{Request: &briefs.BriefRequest{Text: asked, At: time.Now().UTC(), Conversation: "h0"},
			StartedBy: briefs.ByOwner, Conversation: "h0", Goal: clinic}, handed.ID); err != nil {
			t.Fatal(err)
		}
		if database != nil {
			for id, sid := range map[string]string{asking: "h1", step: "h4", plain: "s1"} {
				storeTodoViewState(t, database, id, db.TodoStateRecord{Lifecycle: "open", ExecutionState: "waiting_agent_input",
					AskID: "run:server/" + sid + "@" + at.Format(time.RFC3339Nano), WaitActor: "owner"})
			}
		}
		if database != nil { // the owner answers each asking run's card: a decision of its to-do
			for _, c := range []struct{ sid, q, a string }{{"h1", scopeAsk, scopeAnswer}, {"s1", form, "The blue one"}} {
				e.s.cardDecisions(ctx, proto.Interaction{ID: "ix_" + c.sid, MachineID: "server", SessionID: c.sid, Kind: proto.IxQuestion,
					TodoID:    wireids.TodoID(map[string]string{"h1": asking, "s1": plain}[c.sid]),
					Questions: []proto.Question{{Question: c.q, Options: []proto.QuestionOption{{Label: c.a}, {Label: "Not yet"}}}}},
					proto.Resolution{Answers: map[string]string{c.q: c.a}}, "resolved")
			}
		}
		hidden := map[string]bool{asking: true, working: true, step: true, parent: true, reporting: true, deciding: true, handed.ID: true}
		healthWords := []string{scopeAsk, works, eggs, scopeReport, did, clinic, notes, asked, "Sleep log", "Heart log",
			"Diet diary", "Count the eggs", "Plan the meals", health, `"h0"`}

		dev, before := rowsAs(t, e, "")
		for _, word := range slices.Concat(healthWords, []string{form, "Paperwork"}) {
			if !bytes.Contains(before, []byte(word)) {
				t.Errorf("a device's list has no %q: %s", word, before)
			}
		}
		ext, body := rowsAs(t, e, roleExtension)
		noneOf(t, "an extension's list", body, healthWords...)
		for id := range dev {
			if got, listed := ext[id]; listed == hidden[id] || listed && !reflect.DeepEqual(got, dev[id]) {
				t.Errorf("%s on an extension's list (hidden %v): %v\na device's: %v", dev[id]["title"], hidden[id], got, dev[id])
			}
		}
		var counts [2]json.RawMessage
		for i, b := range [][]byte{before, body} {
			var l struct{ Counts json.RawMessage }
			_ = json.Unmarshal(b, &l)
			counts[i] = l.Counts
		}
		if !bytes.Equal(counts[0], counts[1]) {
			t.Errorf("counts: a device's %s, an extension's %s", counts[0], counts[1])
		}
		if _, again := rowsAs(t, e, roleExtension); !bytes.Equal(again, body) {
			t.Errorf("an extension's list read again:\n%s\n%s", body, again)
		}

		for id := range dev {
			for _, path := range []string{"/api/v1/todos/" + id, "/api/v1/todos/" + id + "/timeline", "/api/v1/todos/" + id + "/decisions",
				"/api/v1/todos/" + id + "/repositories"} {
				if database == nil && !strings.HasSuffix(path, id) && !strings.HasSuffix(path, "/timeline") {
					continue // decisions and repositories need the hub's database
				}
				devBody := e.must("GET", path, "").Body.Bytes()
				w := e.doAs(roleExtension, "GET", path, "")
				switch {
				case hidden[id]:
					noneOf(t, "an extension at "+path, w.Body.Bytes(), slices.Concat(healthWords, []string{scopeAnswer, scopeTold})...)
					if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"todo_not_found"`) {
						t.Errorf("an extension at %s of a hidden to-do: %d %s", path, w.Code, w.Body)
					}
				case w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), devBody):
					t.Errorf("an extension at %s: %d %s\na device's: %s", path, w.Code, w.Body, devBody)
				}
				if again := e.must("GET", path, "").Body.Bytes(); !bytes.Equal(again, devBody) {
					t.Errorf("a device's answer at %s changed with an extension's read:\n%s\n%s", path, devBody, again)
				}
			}
		}
		if database != nil {
			if w := e.doAs(roleExtension, "GET", "/api/v1/todos/"+plain+"/decisions", ""); !strings.Contains(w.Body.String(), "The blue one") {
				t.Errorf("an extension's decisions of a to-do outside the space: %s", w.Body)
			}
		}
		if _, after := rowsAs(t, e, ""); !bytes.Equal(after, before) {
			t.Errorf("a device's list changed with an extension's reads:\n%s\n%s", before, after)
		}
	})
}

// An extension's token (todos.write) changes nothing of a to-do it is not shown and is answered nothing of it: every
// write to it answers 404 as for a to-do that does not exist, its runs stay on it (a run it would take off it, or one
// in the health space, is not taken onto a to-do of the extension's own, nor is the space a health run came through),
// and closing it, which would read its run's last reply as its outcome, is refused. Writes to a to-do outside the
// space answer as a device's.
func TestTodoWritesOfAnExtensionToAHiddenTodo(t *testing.T) {
	health := identity.HealthDir("/home/owner")
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		e.sessions("server", scopeListed()...)
		hidden := e.create("Log the week").ID
		e.must("PUT", "/api/v1/todos/"+hidden+"/agents/server/h1", "")
		scopeHistory(t, e, hidden, "h1")
		spaced := e.create("Write the journal").ID
		e.must("PUT", "/api/v1/todos/"+spaced+"/spaces/server/Journal", "")
		// A to-do hidden for the conversation that handed it out: its run is outside the space.
		handed, err := e.s.createTaskTodo(context.Background(), "Book the clinic", "", "h0", "", "")
		if err != nil {
			t.Fatal(err)
		}
		e.must("PUT", "/api/v1/todos/"+handed.ID+"/agents/server/s1", "")
		before := map[string][]byte{}
		for _, id := range []string{hidden, spaced, handed.ID} {
			raw, _ := json.Marshal(todoNow(e.s, id))
			before[id] = raw
		}
		words := []string{"Sleep log", "Journal notes", health, scopeTold, scopeReply, "Paperwork"}
		writes := []struct{ method, path, body string }{
			{"PATCH", "/api/v1/todos/" + hidden, `{}`},
			{"PATCH", "/api/v1/todos/" + hidden, `{"done":true}`},
			{"PATCH", "/api/v1/todos/" + hidden, `{"title":"Renamed"}`},
			{"DELETE", "/api/v1/todos/" + hidden + "/agents/server/h1", ""},
			{"PUT", "/api/v1/todos/" + hidden + "/agents/server/s1", ""},
			{"PUT", "/api/v1/todos/" + hidden + "/repositories", `{"bindings":[]}`},
			{"POST", "/api/v1/todos/" + hidden + "/decisions", `{"question":"Done?","choice":"Yes","source":"outcome"}`},
			{"DELETE", "/api/v1/todos/" + spaced + "/spaces/server/Journal", ""},
			{"PATCH", "/api/v1/todos/" + handed.ID, `{}`},
			{"DELETE", "/api/v1/todos/" + handed.ID + "/agents/server/s1", ""},
		}
		for _, wr := range writes {
			w := e.doAs(roleExtension, wr.method, wr.path, wr.body)
			noneOf(t, "an extension's "+wr.method+" "+wr.path, w.Body.Bytes(), words...)
			if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"todo_not_found"`) {
				t.Errorf("an extension's %s %s %s: %d %s", wr.method, wr.path, wr.body, w.Code, w.Body)
			}
		}
		// A to-do of its own: no run of the space, nor one off a to-do it is not shown, nor the space a health run came
		// through.
		var own struct{ Todo Todo }
		if err := json.Unmarshal(e.doAs(roleExtension, "POST", "/api/v1/todos", `{"title":"Sync"}`).Body.Bytes(), &own); err != nil || own.Todo.ID == "" {
			t.Fatalf("an extension's to-do: %v", err)
		}
		for _, path := range []string{"/agents/server/h1", "/agents/server/h3", "/agents/server/s1", "/spaces/server/Journal"} {
			w := e.doAs(roleExtension, "PUT", "/api/v1/todos/"+own.Todo.ID+path, "")
			noneOf(t, "an extension's PUT "+path, w.Body.Bytes(), words...)
			if w.Code != http.StatusNotFound {
				t.Errorf("an extension takes %s onto its own to-do: %d %s", path, w.Code, w.Body)
			}
		}
		// A run its computer does not list (yet: one just started is answered before it is listed): tried again later.
		if w := e.doAs(roleExtension, "PUT", "/api/v1/todos/"+own.Todo.ID+"/agents/server/gone", ""); w.Code != http.StatusConflict ||
			!strings.Contains(w.Body.String(), `"agent_not_listed"`) || w.Header().Get("Retry-After") == "" {
			t.Errorf("an extension takes a run its computer does not list: %d %s %v", w.Code, w.Body, w.Header())
		}
		for _, id := range []string{hidden, spaced, handed.ID} {
			if raw, _ := json.Marshal(todoNow(e.s, id)); !bytes.Equal(raw, before[id]) {
				t.Errorf("a hidden to-do after an extension's refused writes:\n%s\nwas\n%s", raw, before[id])
			}
		}
		if a := todoNow(e.s, own.Todo.ID).Agents; len(a) != 0 {
			t.Errorf("the extension's own to-do took %+v", a)
		}
		// A run outside the space no to-do it is not shown has: taken, and its to-do answers as a device's.
		e.sessions("server", append(scopeListed(), scopeSession("s2", "Letters", "/home/owner/letters"))...)
		if w := e.doAs(roleExtension, "PUT", "/api/v1/todos/"+own.Todo.ID+"/agents/server/s2", ""); w.Code != http.StatusOK {
			t.Errorf("an extension takes a run outside the space: %d %s", w.Code, w.Body)
		}
		if w := e.doAs(roleExtension, "PATCH", "/api/v1/todos/"+own.Todo.ID, `{}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Letters") {
			t.Errorf("an extension's PATCH of its own to-do: %d %s", w.Code, w.Body)
		}
		// Item 2 of #12216: after the owner releases a run off a hidden to-do, an extension still cannot take that run
		// (directly or through a space carrying it), while a run released from a shown to-do can still be taken.
		e.must("DELETE", "/api/v1/todos/"+handed.ID+"/agents/server/s1", "")
		if w := e.doAs(roleExtension, "PUT", "/api/v1/todos/"+own.Todo.ID+"/agents/server/s1", ""); w.Code != http.StatusNotFound {
			t.Errorf("an extension takes a run released from a hidden to-do: %d %s", w.Code, w.Body)
		}
		listedWithErrands := slices.Clone(scopeListed())
		for i := range listedWithErrands {
			if listedWithErrands[i].SessionID == "s1" {
				listedWithErrands[i].SpaceName = "Errands"
			}
		}
		e.sessions("server", append(listedWithErrands, scopeSession("s2", "Letters", "/home/owner/letters"))...)
		if w := e.doAs(roleExtension, "PUT", "/api/v1/todos/"+own.Todo.ID+"/spaces/server/Errands", ""); w.Code != http.StatusNotFound {
			t.Errorf("an extension takes a space containing a run released from a hidden to-do: %d %s", w.Code, w.Body)
		}
		if slices.ContainsFunc(todoNow(e.s, own.Todo.ID).Agents, func(a TodoAgent) bool { return a.SessionID == "s1" }) {
			t.Errorf("the extension's own to-do took released hidden run s1")
		}
		plain := e.create("Sort mail").ID
		e.sessions("server", append(scopeListed(),
			scopeSession("s2", "Letters", "/home/owner/letters"),
			scopeSession("s3", "Postcards", "/home/owner/postcards"),
		)...)
		e.must("PUT", "/api/v1/todos/"+plain+"/agents/server/s3", "")
		e.must("DELETE", "/api/v1/todos/"+plain+"/agents/server/s3", "")
		if w := e.doAs(roleExtension, "PUT", "/api/v1/todos/"+own.Todo.ID+"/agents/server/s3", ""); w.Code != http.StatusOK {
			t.Errorf("an extension takes a run released from a shown to-do: %d %s", w.Code, w.Body)
		}
	})
}

// todo.changed and todo.decision (todos.read) tell nothing of a to-do an extension is not shown: not its creation, a
// change, its deletion, a decision on its health run's card or the outcome read off that run's last reply; a to-do a
// health conversation handed out is not told either. A to-do outside the space is told as before, its deletion with
// the title it had.
func TestTodoEventsLeaveOutHiddenTodos(t *testing.T) {
	todoEventStores(t, func(t *testing.T, e *todoEventEnv, database *db.DB) {
		ctx := context.Background()
		e.sessions("server", scopeListed()...)
		hidden := e.create("Log the week").ID
		e.must("PUT", "/api/v1/todos/"+hidden+"/agents/server/h1", "")
		plain := e.create("Renew the passport").ID
		e.must("PUT", "/api/v1/todos/"+plain+"/agents/server/s1", "")
		if _, err := e.s.createTaskTodo(ctx, "Book the sleep clinic", "", "h0", "", ""); err != nil {
			t.Fatal(err)
		}
		words := []string{"Log the week", "Book the sleep clinic", "Renamed in the space", scopeAsk, scopeAnswer, scopeReply, hidden}
		told := func(what string, want int) []recordedKBEvent {
			t.Helper()
			got := e.settle()
			for _, ev := range got {
				noneOf(t, what+": "+ev.name, ev.raw, words...)
			}
			if len(got) != want {
				t.Errorf("%s: %d events, want %d: %+v", what, len(got), want, got)
			}
			return got
		}
		if got := told("created", 1); len(got) == 1 && changedOf(t, got[0]).ID.String() != plain {
			t.Errorf("created: %s", got[0].raw)
		}
		e.must("PATCH", "/api/v1/todos/"+hidden, `{"title":"Renamed in the space"}`)
		e.must("PATCH", "/api/v1/todos/"+plain, `{"title":"Renew it"}`)
		told("renamed", 1)
		if database != nil {
			for _, c := range []struct{ sid, q, a string }{{"h1", scopeAsk, scopeAnswer}, {"s1", "Which form?", "The blue one"}} {
				e.s.cardDecisions(ctx, proto.Interaction{ID: "ix_" + c.sid, MachineID: "server", SessionID: c.sid, Kind: proto.IxQuestion,
					TodoID:    wireids.TodoID(map[string]string{"h1": hidden, "s1": plain}[c.sid]),
					Questions: []proto.Question{{Question: c.q, Options: []proto.QuestionOption{{Label: c.a}, {Label: "Not yet"}}}}},
					proto.Resolution{Answers: map[string]string{c.q: c.a}}, "resolved")
			}
			got := e.told()
			for _, ev := range got {
				noneOf(t, "a card's decision: "+ev.name, ev.raw, words...)
			}
			if len(got) != 1 || !strings.Contains(string(got[0].raw), "The blue one") {
				t.Errorf("the cards' decisions: %+v", got)
			}
			// The owner closes a task of the health run: its outcome, read off the run's last reply, is a decision of
			// the to-do, which is not told.
			task, err := e.s.createTaskTodo(ctx, "Chart the readings", "", "conv1", "", "")
			if err != nil {
				t.Fatal(err)
			}
			e.must("PUT", "/api/v1/todos/"+task.ID+"/agents/server/h1", "")
			e.must("PATCH", "/api/v1/todos/"+task.ID, `{"done":true}`)
			e.s.tasks.outcomeRuns.Wait()
			if w := e.must("GET", "/api/v1/todos/"+task.ID+"/decisions", ""); !strings.Contains(w.Body.String(), "48") {
				t.Fatalf("no outcome written: %s", w.Body)
			}
			words = append(words, "Chart the readings", task.ID)
			for _, ev := range e.settle() {
				noneOf(t, "a hidden task's close: "+ev.name, ev.raw, words...)
			}
		}
		e.must("DELETE", "/api/v1/todos/"+hidden, "")
		e.must("DELETE", "/api/v1/todos/"+plain, "")
		if got := told("deleted", 1); len(got) == 1 {
			if c := changedOf(t, got[0]); c.ID.String() != plain || c.What != "deleted" || c.Title != "Renew it" {
				t.Errorf("deleted: %s", got[0].raw)
			}
		}
	})
}

// A task whose run works in the health space writes nothing of its outcome, read off that run's last reply, into a
// knowledge-base project's timeline, outside the space, where kb.read reads it; one outside the space still does.
func TestHiddenTaskOutcomeStaysOutOfProjects(t *testing.T) {
	e := projectEnv(t, todoTestDB(t))
	e.sessions("server", append(scopeListed(), func() proto.Session {
		c := scopeSession("s2", "Letters", "/home/owner/letters")
		c.LastText = "Sent the three letters to the council"
		return c
	}())...)
	for _, c := range []struct{ title, sid string }{{"Chart the readings", "h1"}, {"Send the letters", "s2"}} {
		task, err := e.s.createTaskTodo(context.Background(), c.title, "", "conv1", "", "")
		if err != nil {
			t.Fatal(err)
		}
		e.must("PUT", "/api/v1/todos/"+task.ID+"/agents/server/"+c.sid, "")
		e.must("PATCH", "/api/v1/todos/"+task.ID, `{"project":"诊断能力"}`)
		e.must("PATCH", "/api/v1/todos/"+task.ID, `{"done":true}`)
	}
	e.s.tasks.outcomeRuns.Wait()
	log := strings.Join(kbEng(t, e.s).Store.Log("诊断能力", 10), "\n")
	noneOf(t, "the project's timeline", []byte(log), scopeReply, "Chart the readings")
	if !strings.Contains(log, "Send the letters") {
		t.Errorf("the project's timeline has no outcome of the task outside the space: %q", log)
	}
}

// Item 1 of #12216: a health or untold link added after todoScoped and before GET/PATCH /api/v1/todos/{id} (or
// /timeline) copies the to-do is caught by the post-copy verdict and never served to an extension.
func TestTodoItemRoutesRejudgeAfterCopy(t *testing.T) {
	health := identity.HealthDir("/home/owner")
	words := []string{"Sleep log", health, scopeReply}
	for _, v2 := range []bool{false, true} {
		name := "v1"
		if v2 {
			name = "v2"
		}
		t.Run(name, func(t *testing.T) {
			todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
				v2Val := v2
				setSettings(t, e.s, func(v *Settings) { v.TodosV2 = &v2Val })
				e.sessions("server", scopeListed()...)

				// GET /api/v1/todos/{id}: health link added in the window -> 404 todo_not_found, no health words.
				plainGet := e.create("Renew the passport").ID
				fired := false
				e.s.todoItemCopyHook = func(id string) {
					if !fired && id == plainGet {
						fired = true
						e.must("PUT", "/api/v1/todos/"+id+"/agents/server/h1", "")
					}
				}
				w := e.doAs(roleExtension, "GET", "/api/v1/todos/"+plainGet, "")
				e.s.todoItemCopyHook = nil
				noneOf(t, "GET after racing health link", w.Body.Bytes(), words...)
				if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"todo_not_found"`) {
					t.Errorf("GET after racing health link: %d %s", w.Code, w.Body)
				}
				if dev := e.must("GET", "/api/v1/todos/"+plainGet, ""); !strings.Contains(dev.Body.String(), "Sleep log") {
					t.Errorf("device GET after link: %d %s", dev.Code, dev.Body)
				}

				// GET /api/v1/todos/{id}: unlisted run added in the window -> 503 todo_not_told_yet with Retry-After.
				plainUntold := e.create("Sort the letters").ID
				fired = false
				e.s.todoItemCopyHook = func(id string) {
					if !fired && id == plainUntold {
						fired = true
						e.linkUnlisted(id, "server", "s9")
					}
				}
				w = e.doAs(roleExtension, "GET", "/api/v1/todos/"+plainUntold, "")
				e.s.todoItemCopyHook = nil
				if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"todo_not_told_yet"`) || w.Header().Get("Retry-After") == "" {
					t.Errorf("GET after racing untold link: %d %s %v", w.Code, w.Body, w.Header())
				}

				// GET /api/v1/todos/{id}/timeline: health link added in the window -> 404 todo_not_found.
				plainTimeline := e.create("Draft the memo").ID
				fired = false
				e.s.todoItemCopyHook = func(id string) {
					if !fired && id == plainTimeline {
						fired = true
						e.must("PUT", "/api/v1/todos/"+id+"/agents/server/h1", "")
					}
				}
				w = e.doAs(roleExtension, "GET", "/api/v1/todos/"+plainTimeline+"/timeline", "")
				e.s.todoItemCopyHook = nil
				noneOf(t, "GET timeline after racing health link", w.Body.Bytes(), words...)
				if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"todo_not_found"`) {
					t.Errorf("GET timeline after racing health link: %d %s", w.Code, w.Body)
				}

				// PATCH /api/v1/todos/{id}: health link added before editTodo copies -> 404 todo_not_found, no health words.
				plainPatch := e.create("Book the train").ID
				fired = false
				e.s.editWriteHook = func(id string) {
					if !fired && id == plainPatch {
						fired = true
						e.must("PUT", "/api/v1/todos/"+id+"/agents/server/h1", "")
					}
				}
				w = e.doAs(roleExtension, "PATCH", "/api/v1/todos/"+plainPatch, `{"notes":"window seat"}`)
				e.s.editWriteHook = nil
				noneOf(t, "PATCH after racing health link", w.Body.Bytes(), words...)
				if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"todo_not_found"`) {
					t.Errorf("PATCH after racing health link: %d %s", w.Code, w.Body)
				}

				// PATCH /api/v1/todos/{id}: unlisted run added before editTodo copies -> 503 todo_not_told_yet.
				plainPatchUntold := e.create("Mail the parcel").ID
				fired = false
				e.s.editWriteHook = func(id string) {
					if !fired && id == plainPatchUntold {
						fired = true
						e.linkUnlisted(id, "server", "s9")
					}
				}
				w = e.doAs(roleExtension, "PATCH", "/api/v1/todos/"+plainPatchUntold, `{"notes":"express"}`)
				e.s.editWriteHook = nil
				if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"todo_not_told_yet"`) || w.Header().Get("Retry-After") == "" {
					t.Errorf("PATCH after racing untold link: %d %s %v", w.Code, w.Body, w.Header())
				}
			})
		})
	}
}

// Item 5 of #12216: leader.report events carry a task's todo and text and must follow the same extension verdict as
// todo.changed / todo.decision: hidden-space tasks and leaders are dropped, untold ones wait and retry in order, and
// ordinary ones are delivered.
func TestLeaderReportEventsRespectHealthSpaceVerdict(t *testing.T) {
	health := identity.HealthDir("/home/owner")
	e := directionEnv(t, &memStore{})
	lead := proto.Session{SessionID: "conv_lead_a", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	e.sessions("server", append(scopeListed(), lead)...)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1"; v.Leaders = []string{"conv_lead_a", "h0"} })
	e.s.leaderReportsSync(context.Background(), time.Now(), false)

	// Hidden task supervised by an ordinary leader, ordinary task supervised by the same leader, and two untold tasks.
	hiddenTask := e.leaderTask("Log the clinic dose", "conv_lead_a")
	e.must("PUT", "/api/v1/todos/"+hiddenTask+"/agents/server/h1", "")
	plainTask := e.leaderTask("Renew the passport", "conv_lead_a")
	e.must("PUT", "/api/v1/todos/"+plainTask+"/agents/server/s1", "")
	untoldPlain := e.leaderTask("Sort the invoices", "conv_lead_a")
	e.linkUnlisted(untoldPlain, "server", "u1")
	untoldHealth := e.leaderTask("Check blood panel", "conv_lead_a")
	e.linkUnlisted(untoldHealth, "server", "h9")

	e.review(hiddenTask, reviewNeedsUser, scopeAsk)
	e.review(plainTask, reviewAccepted, "All paperwork verified")
	e.review(untoldPlain, reviewAccepted, "Invoices sorted")
	e.review(untoldHealth, reviewNeedsUser, "Repeat the lab test?")

	// Health-space leader progress report must also be dropped.
	if _, err := e.s.leaderProgressReport(context.Background(), "h0", assistantwire.LeaderProgressSnapshot{Reached: scopeTold, At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}

	got := e.reports(time.Now(), false)
	rawGot, _ := json.Marshal(got)
	noneOf(t, "leader.report initial batch", rawGot, hiddenTask, "Log the clinic dose", scopeAsk, untoldHealth, "Check blood panel", "Repeat the lab test?", scopeTold)
	if len(got) != 1 || got[0].Todo != plainTask || got[0].Kind != assistantwire.LeaderReached {
		t.Fatalf("leader.report initial batch = %+v, want only plainTask %s", got, plainTask)
	}

	// Reveal u1 outside health and h9 inside health, then advance the retry clock: only untoldPlain is delivered.
	e.sessions("server", append(scopeListed(), lead,
		scopeSession("u1", "Invoices", "/home/owner/invoices"),
		scopeSession("h9", "Lab results", health))...)
	e.clock.advance(todoRetryAfter)
	var retried []assistantwire.LeaderReportEvent
	for _, ev := range e.told() {
		if ev.name != assistantwire.EventLeaderReport {
			continue
		}
		var r assistantwire.LeaderReportEvent
		if err := json.Unmarshal(ev.raw, &r); err != nil {
			t.Fatal(err)
		}
		retried = append(retried, r)
	}
	rawRetried, _ := json.Marshal(retried)
	noneOf(t, "leader.report after retry", rawRetried, hiddenTask, untoldHealth, "Check blood panel", "Repeat the lab test?", scopeTold)
	if len(retried) != 1 || retried[0].Todo != untoldPlain || retried[0].Kind != assistantwire.LeaderReached {
		t.Fatalf("leader.report after retry = %+v, want only untoldPlain %s", retried, untoldPlain)
	}
}

// Item 6 of #12216: part_of and after validation errors for an extension treat hidden to-do ids as unknown ("no to-do …",
// indistinguishable from missing ids) and never name hidden parents or waiters, while untold targets answer 503.
func TestTodoPiecesErrorsHideHiddenTodosFromExtensions(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		e.sessions("server", scopeListed()...)
		visibleRoot := e.create("Move house").ID
		visibleA := e.create("Book the van").ID
		e.must("PATCH", "/api/v1/todos/"+visibleA, `{"part_of":"`+visibleRoot+`"}`)
		visibleOwn := e.create("Pack the books").ID

		hiddenRoot := e.create("Sleep study").ID
		e.must("PUT", "/api/v1/todos/"+hiddenRoot+"/agents/server/h1", "")
		hiddenPiece := e.create("Log the week").ID
		e.must("PUT", "/api/v1/todos/"+hiddenPiece+"/agents/server/h1", "")
		e.must("PATCH", "/api/v1/todos/"+hiddenPiece, `{"part_of":"`+hiddenRoot+`"}`)

		untoldTarget := e.create("Pending run").ID
		e.linkUnlisted(untoldTarget, "server", "s9")

		errMsg := func(w *httptest.ResponseRecorder) string {
			var res struct{ Error string }
			_ = json.Unmarshal(w.Body.Bytes(), &res)
			return res.Error
		}
		// part_of naming a hidden root or a hidden piece produces the same "no to-do" error as a missing id.
		for _, target := range []string{"todo_missing", hiddenRoot, hiddenPiece} {
			w := e.doAs(roleExtension, "PATCH", "/api/v1/todos/"+visibleOwn, `{"part_of":"`+target+`"}`)
			want := fmt.Sprintf("part_of: no to-do %q (todo_list has their ids)", target)
			if w.Code != http.StatusBadRequest || errMsg(w) != want {
				t.Errorf("extension PATCH part_of=%s: %d %s (want %q)", target, w.Code, w.Body, want)
			}
			if target != hiddenRoot {
				noneOf(t, "extension PATCH part_of="+target, w.Body.Bytes(), hiddenRoot, "is itself a piece")
			}
		}
		if got := todoNow(e.s, visibleOwn).PartOf; got != "" {
			t.Errorf("visibleOwn linked to hidden root: %q", got)
		}

		// after naming a hidden root or hidden piece produces "after: no to-do …", not "not a piece of the same request".
		for _, target := range []string{"todo_missing", hiddenRoot, hiddenPiece} {
			w := e.doAs(roleExtension, "PATCH", "/api/v1/todos/"+visibleOwn, `{"part_of":"`+visibleRoot+`","after":["`+target+`"]}`)
			want := fmt.Sprintf("after: no to-do %q (todo_list has their ids)", target)
			if w.Code != http.StatusBadRequest || errMsg(w) != want {
				t.Errorf("extension PATCH after=%s: %d %s (want %q)", target, w.Code, w.Body, want)
			}
			noneOf(t, "extension PATCH after="+target, w.Body.Bytes(), "not a piece of the same request")
		}

		// Untold part_of / after targets answer 503 todo_not_told_yet with Retry-After.
		for _, body := range []string{`{"part_of":"` + untoldTarget + `"}`, `{"part_of":"` + visibleRoot + `","after":["` + untoldTarget + `"]}`} {
			w := e.doAs(roleExtension, "PATCH", "/api/v1/todos/"+visibleOwn, body)
			if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"todo_not_told_yet"`) || w.Header().Get("Retry-After") == "" {
				t.Errorf("extension PATCH untold %s: %d %s %v", body, w.Code, w.Body, w.Header())
			}
		}

		// A visible to-do a hidden one waits for leaves its request freely (#26743): the hidden one keeps waiting, unnamed.
		mixedRoot := e.create("Mixed request").ID
		visibleSib := e.create("Visible sibling").ID
		hiddenWaiter := e.create("Hidden waiter").ID
		e.must("PATCH", "/api/v1/todos/"+visibleSib, `{"part_of":"`+mixedRoot+`"}`)
		e.must("PATCH", "/api/v1/todos/"+hiddenWaiter, `{"part_of":"`+mixedRoot+`","after":["`+visibleSib+`"]}`)
		e.must("PUT", "/api/v1/todos/"+hiddenWaiter+"/agents/server/h1", "")
		w := e.doAs(roleExtension, "PATCH", "/api/v1/todos/"+visibleSib, `{"part_of":""}`)
		if w.Code != http.StatusOK || todoNow(e.s, visibleSib).PartOf != "" || len(todoNow(e.s, hiddenWaiter).After) != 1 {
			t.Errorf("extension moving waited-on sibling: %d %s", w.Code, w.Body)
		}
		noneOf(t, "extension moving waited-on sibling", w.Body.Bytes(), hiddenWaiter)

		// Positive control: extension links visible to-dos, and device still gets full piece error details.
		if w := e.doAs(roleExtension, "PATCH", "/api/v1/todos/"+visibleOwn, `{"part_of":"`+visibleRoot+`","after":["`+visibleA+`"]}`); w.Code != http.StatusOK {
			t.Errorf("extension PATCH visible pieces: %d %s", w.Code, w.Body)
		}
		if w := e.do("PATCH", "/api/v1/todos/"+visibleOwn, `{"part_of":"`+hiddenPiece+`"}`); w.Code != http.StatusBadRequest ||
			!strings.Contains(w.Body.String(), "is itself a piece of") {
			t.Errorf("device PATCH hiddenPiece: %d %s", w.Code, w.Body)
		}
	})
}

// Item 7 of #12216: a hand-made to-do with no feed item and no agent link whose brief references a health-space
// conversation (record, request, or scope log) is hidden from extensions; one with an ordinary brief stays visible.
func TestTodoBriefFromHealthChatHidesHandmadeTodo(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		ctx := context.Background()
		e.sessions("server", scopeListed()...)

		byConv := e.create("Refill prescription").ID
		if _, err := e.s.tbriefs.Create(ctx, e.s, briefs.BriefRecord{StartedBy: briefs.ByOwner, Conversation: "h0", Goal: "Refill sleep prescription"}, byConv); err != nil {
			t.Fatal(err)
		}
		byReq := e.create("Bring chart").ID
		if _, err := e.s.tbriefs.Create(ctx, e.s, briefs.BriefRecord{StartedBy: briefs.ByOwner, Request: &briefs.BriefRequest{Text: scopeTold, At: time.Now().UTC(), Conversation: "h0"}, Goal: "Bring health chart"}, byReq); err != nil {
			t.Fatal(err)
		}
		byLog := e.create("Follow up lab").ID
		briefLog, err := e.s.tbriefs.Create(ctx, e.s, briefs.BriefRecord{StartedBy: briefs.ByOwner, Conversation: "conv1", Goal: "Follow up results"}, byLog)
		if err != nil {
			t.Fatal(err)
		}
		briefstest.AppendEvent(t, &e.s.tbriefs, e.s, briefLog.ID, briefs.BriefEvent{
			At: time.Now().UTC(), Kind: briefs.EventScope, Todo: byLog, By: "h0", Change: "Include resting heart rate",
		})

		plain := e.create("Renew passport").ID
		if _, err := e.s.tbriefs.Create(ctx, e.s, briefs.BriefRecord{StartedBy: briefs.ByOwner, Conversation: "conv1", Goal: "Renew passport"}, plain); err != nil {
			t.Fatal(err)
		}

		ids, partial, body := extList(t, e)
		noneOf(t, "extension list with health-brief handmade todos", []byte(body),
			"Refill prescription", "Refill sleep prescription", "Bring chart", "Bring health chart", scopeTold,
			"Follow up lab", "Include resting heart rate", `"h0"`)
		if partial || !ids[plain] || ids[byConv] || ids[byReq] || ids[byLog] {
			t.Fatalf("extension list = %v partial=%v, want only %s", ids, partial, plain)
		}
		for _, hiddenID := range []string{byConv, byReq, byLog} {
			w := e.doAs(roleExtension, "GET", "/api/v1/todos/"+hiddenID, "")
			if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"todo_not_found"`) {
				t.Errorf("extension GET %s: %d %s", hiddenID, w.Code, w.Body)
			}
		}
		if w := e.doAs(roleExtension, "GET", "/api/v1/todos/"+plain, ""); w.Code != http.StatusOK {
			t.Errorf("extension GET plain brief todo: %d %s", w.Code, w.Body)
		}
		// Device still sees all four.
		devBody := e.must("GET", "/api/v1/todos", "").Body.String()
		for _, want := range []string{"Refill prescription", "Bring chart", "Follow up lab", "Renew passport"} {
			if !strings.Contains(devBody, want) {
				t.Errorf("device list missing %q", want)
			}
		}
	})
}

// How an extension's token is told what it cannot be told yet (#12216, items 12 and 13): an answer it can try again,
// never one that reads as "does not exist", which an extension that mirrors the to-dos would take as a deletion. What
// is told to be of the health space stays as unknown as before (todo_scope_test.go).

// extList is an extension's GET /api/v1/todos: the ids it lists and whether the list says it is partial.
func extList(t *testing.T, e *todoEnv) (ids map[string]bool, partial bool, body string) {
	t.Helper()
	w := e.doAs(roleExtension, "GET", "/api/v1/todos", "")
	if w.Code != http.StatusOK {
		t.Fatalf("an extension's list: %d %s", w.Code, w.Body)
	}
	var l struct {
		Todos   []struct{ ID string }
		Partial bool
	}
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	ids = map[string]bool{}
	for _, td := range l.Todos {
		ids[td.ID] = true
	}
	return ids, l.Partial, w.Body.String()
}

// A to-do whose run its computer does not list and whose link keeps no directory cannot be told yet: an extension's
// routes of it answer 503 todo_not_told_yet with Retry-After (a write as a read), not 404 todo_not_found, and the list
// leaves it out marked partial, not as if it were deleted. Once its run is listed outside the space it is shown as a
// device's; once one is listed in the space it is hidden as before: 404 and off the list, no longer partial. A to-do
// of the space stays 404 and off the list throughout, and nothing of the space is in any answer.
func TestTodoUntoldToAnExtensionIsRetryable(t *testing.T) {
	health := identity.HealthDir("/home/owner")
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		e.sessions("server", scopeListed()...)
		plain := e.create("Renew the passport").ID
		e.must("PUT", "/api/v1/todos/"+plain+"/agents/server/s1", "")
		hidden := e.create("Log the week").ID
		e.must("PUT", "/api/v1/todos/"+hidden+"/agents/server/h1", "")
		// Two runs the computer does not list (linked while it was off, or dropped from its list since): neither link
		// keeps a directory.
		letters := e.create("Sort the letters").ID
		e.linkUnlisted(letters, "server", "s9")
		diary := e.create("Write it down").ID
		e.linkUnlisted(diary, "server", "h9")
		for _, id := range []string{letters, diary} {
			if v := e.s.todoVerdicts(context.Background(), []string{id}, nil, nil)[id]; v != todoUntold {
				t.Fatalf("the verdict of a to-do whose run is not listed: %d, want untold", v)
			}
		}
		words := []string{"Sleep log", health, scopeReply, "Diary"}

		ids, partial, body := extList(t, e)
		noneOf(t, "an extension's list", []byte(body), words...)
		if !ids[plain] || ids[hidden] || ids[letters] || ids[diary] || !partial {
			t.Errorf("an extension's list while two to-dos cannot be told: %v partial %v", ids, partial)
		}
		if dev := e.must("GET", "/api/v1/todos", "").Body.String(); strings.Contains(dev, `"partial"`) {
			t.Errorf("a device's list says partial: %s", dev)
		}
		for _, id := range []string{letters, diary} {
			for _, req := range []struct{ method, path, body string }{
				{"GET", "/api/v1/todos/" + id, ""},
				{"GET", "/api/v1/todos/" + id + "/timeline", ""},
				{"PATCH", "/api/v1/todos/" + id, `{"title":"Renamed"}`},
			} {
				w := e.doAs(roleExtension, req.method, req.path, req.body)
				noneOf(t, "an extension at "+req.path, w.Body.Bytes(), words...)
				if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"todo_not_told_yet"`) ||
					w.Header().Get("Retry-After") == "" {
					t.Errorf("an extension's %s %s of a to-do it cannot be told about yet: %d %s %v", req.method, req.path, w.Code, w.Body, w.Header())
				}
			}
			if got := todoNow(e.s, id).Title; got == "Renamed" {
				t.Errorf("an extension's refused PATCH renamed the to-do")
			}
		}
		if w := e.doAs(roleExtension, "GET", "/api/v1/todos/"+hidden, ""); w.Code != http.StatusNotFound ||
			!strings.Contains(w.Body.String(), `"todo_not_found"`) || w.Header().Get("Retry-After") != "" {
			t.Errorf("an extension's read of a to-do of the space: %d %s", w.Code, w.Body)
		}

		// Its computer lists the runs: s9 outside the space, h9 in it.
		e.sessions("server", append(scopeListed(), scopeSession("s9", "Letters", "/home/owner/letters"),
			scopeSession("h9", "Diary", health))...)
		waitFor(t, "s9 agent title backfilled", func() bool {
			agents := todoNow(e.s, letters).Agents
			return len(agents) == 1 && agents[0].Title == "Letters"
		})
		ids, partial, body = extList(t, e)
		noneOf(t, "an extension's list", []byte(body), words...)
		if !ids[plain] || !ids[letters] || ids[hidden] || ids[diary] || partial {
			t.Errorf("an extension's list once both are told: %v partial %v", ids, partial)
		}
		if w, dev := e.doAs(roleExtension, "GET", "/api/v1/todos/"+letters, ""), e.must("GET", "/api/v1/todos/"+letters, ""); w.Code != http.StatusOK ||
			w.Body.String() != dev.Body.String() {
			t.Errorf("an extension's read of a to-do told outside the space: %d %s\na device's: %s", w.Code, w.Body, dev.Body)
		}
		for _, id := range []string{hidden, diary} {
			w := e.doAs(roleExtension, "GET", "/api/v1/todos/"+id, "")
			noneOf(t, "an extension's read of a to-do of the space", w.Body.Bytes(), words...)
			if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"todo_not_found"`) {
				t.Errorf("an extension's read of a to-do of the space: %d %s", w.Code, w.Body)
			}
		}
	})
}

// A store that cannot tell the to-dos' history answers an extension 503 on the list and on a to-do's routes, not a
// list without them nor 404; a to-do its run's link tells of the space is 404 still, a device's list as before.
func TestTodoStoreErrorToAnExtensionIs503(t *testing.T) {
	var fail atomic.Bool // the store's read of the to-dos' history conversations fails while it is set: a store-wide error
	st := &memOver{memStore: &memStore{}}
	st.feedConversations = func(ctx context.Context, refs, kinds []string) (map[string][]string, error) {
		if fail.Load() {
			return nil, errors.New("the store is not answering")
		}
		return st.memStore.FeedConversations(ctx, refs, kinds)
	}
	e := newTodoEnv(t, st)
	e.sessions("server", scopeListed()...)
	plain := e.create("Renew the passport").ID
	e.must("PUT", "/api/v1/todos/"+plain+"/agents/server/s1", "")
	hidden := e.create("Log the week").ID
	e.must("PUT", "/api/v1/todos/"+hidden+"/agents/server/h1", "")
	if ids, partial, _ := extList(t, e); !ids[plain] || ids[hidden] || partial {
		t.Fatalf("an extension's list while the store answers: %v partial %v", ids, partial)
	}

	fail.Store(true)
	if w := e.doAs(roleExtension, "GET", "/api/v1/todos", ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("an extension's list while the store cannot tell: %d %s", w.Code, w.Body)
	}
	for _, method := range []string{"GET", "PATCH"} {
		w := e.doAs(roleExtension, method, "/api/v1/todos/"+plain, `{}`)
		if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "todo_not_found") {
			t.Errorf("an extension's %s of a to-do while the store cannot tell: %d %s", method, w.Code, w.Body)
		}
	}
	if w := e.doAs(roleExtension, "GET", "/api/v1/todos/"+hidden, ""); w.Code != http.StatusNotFound ||
		strings.Contains(w.Body.String(), "Sleep log") {
		t.Errorf("an extension's read of a to-do of the space while the store cannot tell: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/v1/todos", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Log the week") {
		t.Errorf("a device's list while the store cannot tell: %d %s", w.Code, w.Body)
	}

	fail.Store(false)
	if ids, partial, _ := extList(t, e); !ids[plain] || ids[hidden] || partial {
		t.Errorf("an extension's list once the store answers again: %v partial %v", ids, partial)
	}
}

// An extension's take of a run its computer does not list answers by the computer: 404 machine_not_found for one that
// is not one of the hub's, 503 machine_offline with Retry-After for one that is off (or does not answer the read),
// and 409 agent_not_listed with Retry-After only on one that is on. Nothing is linked.
func TestTodoTakeOfAnExtensionByComputer(t *testing.T) {
	e := newTodoEnv(t, nil)
	e.sessions("server", scopeListed()...)
	e.f.mu.Lock()
	e.f.sessions["laptop"], e.f.sessions["desk"], e.f.sessions["slow"] = nil, nil, nil
	e.f.down = map[string]bool{"laptop": true}
	// desk's read fails as the hub answers a computer that is not connected; every other is read as the fake does.
	e.f.nodes = map[string]nodeAnswer{DeviceSessionGet: func(machine string, params json.RawMessage) (any, error) {
		if machine == "slow" {
			return nil, context.DeadlineExceeded
		}
		if machine == "desk" {
			return nil, apierr.ErrOffline
		}
		var a struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &a)
		for _, c := range e.f.sessions[machine] {
			if c.SessionID == a.SessionID {
				return map[string]any{"session": c, "ok": true}, nil
			}
		}
		return map[string]any{"ok": false}, nil
	}}
	e.f.mu.Unlock()

	var own struct{ Todo Todo }
	if err := json.Unmarshal(e.doAs(roleExtension, "POST", "/api/v1/todos", `{"title":"Sync"}`).Body.Bytes(), &own); err != nil || own.Todo.ID == "" {
		t.Fatalf("an extension's to-do: %v", err)
	}
	for _, c := range []struct {
		machine, code string
		status        int
		retry         bool
	}{
		{"nowhere", "machine_not_found", http.StatusNotFound, false},
		{"laptop", "machine_offline", http.StatusServiceUnavailable, true},
		{"desk", "machine_offline", http.StatusServiceUnavailable, true},
		{"slow", "status_unavailable", http.StatusServiceUnavailable, true},
		{"server", "agent_not_listed", http.StatusConflict, true},
	} {
		w := e.doAs(roleExtension, "PUT", "/api/v1/todos/"+own.Todo.ID+"/agents/"+c.machine+"/gone", "")
		if w.Code != c.status || !strings.Contains(w.Body.String(), `"`+c.code+`"`) || (w.Header().Get("Retry-After") != "") != c.retry {
			t.Errorf("an extension takes a run %s does not list: %d %s %v, want %d %s", c.machine, w.Code, w.Body, w.Header(), c.status, c.code)
		}
	}
	if a := todoNow(e.s, own.Todo.ID).Agents; len(a) != 0 {
		t.Errorf("the extension's own to-do took %+v", a)
	}
	// A run the computer lists outside the space is taken as before.
	if w := e.doAs(roleExtension, "PUT", "/api/v1/todos/"+own.Todo.ID+"/agents/server/s1", ""); w.Code != http.StatusOK {
		t.Errorf("an extension takes a listed run: %d %s", w.Code, w.Body)
	}
}
