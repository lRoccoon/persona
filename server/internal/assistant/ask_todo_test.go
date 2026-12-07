//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// An ask_user nobody answers in time becomes a to-do that waits for the owner's call, and the call goes back to the
// conversation that asked (#1617, ask_todo.go). All ids are placeholders.

// An ask_user whose card expires unanswered becomes one to-do: the question its title, the options (descriptions and the
// recommended one as written), when and where it was asked in its notes, no Agent and no origin (it is no task of the
// asking conversation, #1852). The tool says it is that to-do now and that the answer comes as a new message.
func TestExpiredAskUserBecomesATodo(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	ix, text := e.expire()
	todo := e.onlyAskTodo()
	if todo.Title != "Merge the release PR now?" || len(todo.Agents) != 0 || todo.DoneAt != nil || todo.Origin != "" {
		t.Fatalf("to-do %+v", todo)
	}
	for _, want := range []string{"Merge (Recommended)", "CI is green", "Wait", "until the review is in", "Release chat",
		ix.CreatedAt.In(e.s.location(context.Background())).Format("01-02 15:04")} {
		if !strings.Contains(todo.Notes, want) {
			t.Errorf("notes lack %q:\n%s", want, todo.Notes)
		}
	}
	if !strings.Contains(text, todo.ID) || !strings.Contains(text, "new message") || strings.Contains(text, "did not answer") {
		t.Fatalf("tool result: %q", text)
	}
	if got := e.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("the conversation was told something already: %q", got)
	}
}

func TestExpiredAskUserKeepsBoundedBodyInNotes(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	const card = `{"fallback":"Before\u0000after"}`
	bodyJSON, err := json.Marshal("**Draft preview** [read more](https://example.com/hidden)\n\n" +
		"```persona-view\n" + card + "\n```\n\n" + strings.Repeat("\U0001F4DD", 300) + " hidden-tail")
	if err != nil {
		t.Fatal(err)
	}
	e.expireWith(`{"why_owner":"priority","questions":[{"question":"Approve the draft?","body_format":"markdown","body":` +
		string(bodyJSON) + `,"options":[{"label":"Approve"},{"label":"Wait"}]}]}`)
	todo := e.onlyAskTodo()
	if todo.Title != "Approve the draft?" {
		t.Fatalf("to-do title = %q", todo.Title)
	}
	_, rest, found := strings.Cut(todo.Notes, "\n\n")
	body, options, split := strings.Cut(rest, "\n\n")
	if !found || !split || !strings.HasPrefix(body, "Draft preview read more\n") || !strings.HasSuffix(body, "…") ||
		len(body) > 800 || !utf8.ValidString(body) || !strings.Contains(body, card) || strings.ContainsRune(body, 0) ||
		strings.Contains(todo.Notes, "hidden") || !strings.Contains(options, "Approve") {
		t.Fatalf("to-do notes did not place the bounded plain-text body before the options: %q", todo.Notes)
	}
}

// The same card's expiry handled again (handed over twice, or by an assistant started again on the same store) makes no
// second to-do.
func TestExpiredAskUserMakesOneTodoAcrossARestart(t *testing.T) {
	database := todoTestDB(t)
	e := newAskTodoEnv(t, database)
	ix, _ := e.expire()
	first := e.onlyAskTodo()
	if _, err := e.s.askExpired(context.Background(), ix); err != nil {
		t.Fatal(err)
	}
	again := newAskTodoEnv(t, database) // a new assistant on the same database
	got, err := again.s.askExpired(context.Background(), ix)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != first.ID {
		t.Fatalf("the restarted assistant made %s, want %s again", got.ID, first.ID)
	}
	if list := again.askTodos(); len(list) != 1 {
		t.Fatalf("%d to-dos after the restart: %+v", len(list), list)
	}
}

// Only an expiry makes a to-do: a dismissed card, one withdrawn because the user wrote in the chat, and an answered one
// do not.
func TestOnlyAnExpiredAskUserBecomesATodo(t *testing.T) {
	for _, c := range []struct{ name, answer, want string }{
		{"dismissed", `{"dismiss":true}`, "did not answer"},
		{"withdrawn: the user wrote", "user spoke", prompts.RenderQuestionUserSpoke()},
		{"answered", `{"answers":{"Merge the release PR now?":"Wait"}}`, "The user answered"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newAskTodoEnv(t, nil)
			_, text := e.ask(c.answer)
			if !strings.Contains(text, c.want) {
				t.Fatalf("tool result %q, want %q in it", text, c.want)
			}
			if list := e.askTodos(); len(list) != 0 {
				t.Fatalf("to-dos: %+v", list)
			}
		})
	}
}

// The to-do waits for the owner's call where they look: the next briefing's "Can wait" rows and the live snapshot.
func TestAskTodoWaitsInTheBriefingAndTheSnapshot(t *testing.T) {
	needsBriefingModule(t)
	e := newAskTodoEnv(t, nil)
	e.expire()
	todo := e.onlyAskTodo()
	f := e.s.briefFactsAt(context.Background(), time.Now(), "")
	if f.LaterTotal != 1 || len(f.Later) != 1 || f.Later[0].Summary != "Merge the release PR now?" {
		t.Fatalf("can wait: %d %+v", f.LaterTotal, f.Later)
	}
	snap := e.s.contextSnapshot(context.Background(), "", false, nil)
	if !strings.Contains(snap, "Merge the release PR now?") || !strings.Contains(snap, todo.ID) {
		t.Fatalf("the snapshot does not list it:\n%s", snap)
	}
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
	if f := e.s.briefFactsAt(context.Background(), time.Now(), ""); f.LaterTotal != 0 {
		t.Fatalf("a closed one still waits: %+v", f.Later)
	}
	e.s.ProfileChanged(context.Background()) // a fresh snapshot
	if snap := e.s.contextSnapshot(context.Background(), "", false, nil); strings.Contains(snap, todo.ID) {
		t.Fatalf("a closed one is still in the snapshot:\n%s", snap)
	}
}

type askRunOrderStore struct {
	*db.DB
	askMu    *sync.Mutex
	unlocked bool
}

func (s *askRunOrderStore) ReadTodoRun(ctx context.Context, id string) (db.TodoRun, error) {
	s.unlocked = s.askMu.TryLock()
	if s.unlocked {
		s.askMu.Unlock()
	}
	return s.DB.ReadTodoRun(ctx, id)
}

func TestInlineDefaultFailureLeavesNoEvidenceAndReadsRunBeforeClaimLock(t *testing.T) {
	database := todoTestDB(t)
	store := &askRunOrderStore{DB: database}
	e := newAskTodoEnv(t, store)
	store.askMu = &e.s.askTodos.mu
	e.expireWith(strings.Replace(strings.Replace(askDeadlineArgsJSON, "%s", "6h", 1), "%s", "true", 1))
	todo := e.onlyAskTodo()
	rejectExpiredAnswerWrite(t, database, "todos", `NEW.done_at IS NOT NULL AND OLD.done_at IS NULL`)
	if got := e.s.askTodoDue(context.Background(), todo.ID, true, time.Now().Add(7*time.Hour)); got != nil || !store.unlocked {
		t.Fatalf("inline failure: choices=%+v, run read under lock=%v", got, !store.unlocked)
	}
	if stored := e.get(todo.ID); stored.DoneAt != nil || len(decisionsOf(t, database, todo.ID)) != 0 {
		t.Fatalf("failed inline close left completion evidence: todo=%+v decisions=%+v", stored, decisionsOf(t, database, todo.ID))
	}
	a, _ := e.s.askTodoOf(context.Background(), todo.ID)
	if !a.AnsweredAt.IsZero() || !a.ClaimedAt.IsZero() || a.ClaimedRun != nil || a.ByDefault {
		t.Fatalf("failed inline close stayed settled: %+v", a)
	}
}

func TestAsyncAskAnswersCannotCloseAReopenedRound(t *testing.T) {
	for _, kind := range []string{"deadline", "lark"} {
		t.Run(kind, func(t *testing.T) {
			database := todoTestDB(t)
			e := newAskTodoEnv(t, database)
			var ix proto.Interaction
			if kind == "deadline" {
				ix, _ = e.expireWith(strings.Replace(strings.Replace(askDeadlineArgsJSON, "%s", "6h", 1), "%s", "true", 1))
			} else {
				needsLarkLayer(t)
				ix, _ = e.expire()
			}
			todo := e.onlyAskTodo()
			if kind == "lark" {
				e.must("PUT", "/api/v1/todos/"+todo.ID+"/thread", `{"channel":"feishu","chat_id":"`+testChat+`","thread_id":"`+testThread+`","title":"t"}`)
			}
			sending, release, deliveryDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			defer finish()
			e.f.mu.Lock()
			if kind == "deadline" {
				e.f.beforeAssistantSend = func() { close(sending); <-release }
			} else {
				blocked := false
				e.f.onSendOnce = func(_ *fakeHub, _ map[string]any) {
					if !blocked {
						blocked = true
						close(sending)
						<-release
					}
				}
			}
			e.f.mu.Unlock()
			go func() {
				defer close(deliveryDone)
				if kind == "deadline" {
					e.s.askTodoDue(context.Background(), todo.ID, false, time.Now().Add(7*time.Hour))
				} else {
					e.deliver(topicEvent("om_stale_round", "Merge it"))
				}
			}()
			select {
			case <-sending:
			case <-time.After(5 * time.Second):
				t.Fatal("the answer did not reach the blocked delivery")
			}
			done := true
			if _, err := database.EditTodo(context.Background(), todo.ID, db.TodoEdit{Done: &done}, time.Now()); err != nil {
				t.Fatal(err)
			}
			done = false
			if _, err := database.EditTodo(context.Background(), todo.ID, db.TodoEdit{Done: &done}, time.Now()); err != nil {
				t.Fatal(err)
			}
			if kind == "lark" {
				e.s.todos.mu.Lock()
				e.s.todos.todos[todo.ID].DoneAt = new(time.Time) // a stale reader can look done while the DB is reopened
				e.s.todos.mu.Unlock()
			}
			finish()
			waitFor(t, "the stale delivery to finish", func() bool {
				a, ok := e.s.askTodoOf(context.Background(), todo.ID)
				return ok && a.ClaimedAt.IsZero()
			})
			if kind == "lark" {
				<-deliveryDone
			}
			stored, err := database.GetTodo(context.Background(), todo.ID)
			if err != nil || stored.DoneAt != nil {
				t.Fatalf("the pre-reopen answer closed the reopened question: %+v, %v", stored, err)
			}
			a, _ := e.s.askTodoOf(context.Background(), todo.ID)
			if !a.AnsweredAt.IsZero() || kind == "deadline" && a.ByDefault {
				t.Fatalf("the stale answer stayed settled: %+v", a)
			}
			if kind == "deadline" {
				if rows := decisionsOf(t, database, todo.ID); len(rows) != 0 {
					t.Fatalf("the refused default entered the ledger: %+v", rows)
				}
			} else {
				e.s.setTodoRow(todo.ID, *stored, nil)
			}
			if kind == "deadline" {
				e.must("POST", "/api/v1/todos/"+todo.ID+"/decisions", `{"question":"Merge the release PR now?","choice":"Wait","reason":"CI is green"}`)
			} else {
				e.deliver(topicEvent("om_fresh_round", "Wait"))
			}
			waitFor(t, "a fresh answer to close", func() bool { cur := e.get(todo.ID); return cur != nil && cur.DoneAt != nil })
			if kind == "deadline" {
				got := e.told("c1x1x1")
				when := ix.CreatedAt.In(e.s.location(context.Background())).Format("01-02 15:04")
				if len(got) != 2 {
					t.Fatalf("the fresh decision did not return once: %q", got)
				}
				for _, want := range []string{when, "Merge the release PR now?", "Wait", "CI is green", todo.ID} {
					if !strings.Contains(got[1], want) {
						t.Errorf("fresh answer lacks %q: %s", want, got[1])
					}
				}
				e.must("POST", "/api/v1/todos/"+todo.ID+"/decisions", `{"question":"Merge the release PR now?","choice":"Merge"}`)
				time.Sleep(100 * time.Millisecond)
				if got := e.told("c1x1x1"); len(got) != 2 || len(e.told("m1")) != 0 {
					t.Fatalf("duplicate or wrong-conversation delivery: %q", got)
				}
			}
			if kind == "lark" {
				got, rows, relayed := handoffs(e.f), decisionsOf(t, database, todo.ID), e.told("c1x1x1")
				if len(got) != 2 || got[1].session != "c1x1x1" || !strings.Contains(got[1].text, "Merge the release PR now?") ||
					!strings.Contains(got[1].text, "Wait") || len(rows) != 2 || rows[1].Choice != "Wait" || len(relayed) != 0 {
					t.Fatalf("fresh topic delivery: handoffs=%+v decisions=%+v relay=%q", got, rows, relayed)
				}
			}
		})
	}
}

// An answer claimed but never sent (the assistant restarted right then) does not hold the to-do for good: once the
// claim has lapsed, the next decision goes back.
func TestAskTodoAnswerLostInARestartLetsTheNextOneGo(t *testing.T) {
	old := askClaimHold
	askClaimHold = 50 * time.Millisecond
	t.Cleanup(func() { askClaimHold = old })
	database := todoTestDB(t)
	e := newAskTodoEnv(t, database)
	e.expire()
	todo := e.onlyAskTodo()
	if _, ok := e.s.claimAskTodo(context.Background(), todo.ID, true); !ok { // claimed, then the process went away
		t.Fatal("no claim")
	}
	again := newAskTodoEnv(t, database)
	time.Sleep(100 * time.Millisecond)
	again.must("POST", "/api/v1/todos/"+todo.ID+"/decisions", `{"question":"Merge the release PR now?","choice":"Wait"}`)
	waitFor(t, "the to-do closed", func() bool { cur := again.get(todo.ID); return cur != nil && cur.DoneAt != nil })
	if got := again.told("c1x1x1"); len(got) != 1 || !strings.Contains(got[0], "Wait") {
		t.Fatalf("told %q", got)
	}
}

// A question's to-do is no task (#1852, #1909): no origin, so no app counts it among the asking conversation's tasks, and
// an agent handed it works on it as on a to-do of the owner's own. Its turn ending posts no receipt and no judgment
// closes it: the question still waits for the owner's call, who closing it tells the conversation once.
func TestAskTodoHandedToAnAgentIsNoTask(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	e.f.judge = `{"verdict":"done","reason":"the options are compared"}`
	e.expire()
	todo := e.onlyAskTodo()
	ctx := context.Background()
	e.must("PUT", "/api/v1/todos/"+todo.ID+"/agents/server/a1", "")
	agent := func(status, state, text string) {
		e.sessions("server", proto.Session{SessionID: "m1", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "c1x1x1", Title: "Release chat", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "a1", Agent: "claude", Cwd: "/code/app", Status: status, State: state, LastText: text, UpdatedAt: time.Now()})
	}
	agent(proto.StatusWorking, proto.StateWorking, "")
	e.s.taskWorking(ctx, "server", "a1", startRow{})
	if got, ok := e.s.taskOf(ctx, "server", "a1"); ok {
		t.Fatalf("the agent counts as working on task %+v", got)
	}
	agent(proto.StatusDone, proto.StateUnread, "Merging is safe: CI is green and the review is in.")
	e.s.taskTurnEnded(ctx, "server", "a1") // a receipt and a judgment would be done when it returns
	if cur := e.get(todo.ID); cur == nil || cur.DoneAt != nil || len(cur.Agents) != 1 {
		t.Fatalf("the to-do after the agent's turn: %+v", cur)
	}
	if kinds := feedKinds(e.s, "c1x1x1"); strings.Contains(kinds, "receipt") {
		t.Fatalf("a task receipt in the asking conversation: %s", kinds)
	}
	if snap := e.s.contextSnapshot(ctx, "", false, nil); !strings.Contains(snap, todo.ID) {
		t.Fatalf("the question no longer waits in the snapshot:\n%s", snap)
	}
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
	waitFor(t, "the dropped notice", func() bool { return len(e.told("c1x1x1")) > 0 })
	if got := e.told("c1x1x1"); len(got) != 1 || !strings.Contains(got[0], "没有在待办里给答案") {
		t.Fatalf("told %q, want one dropped notice", got)
	}
}

// Handled on its "Can wait" row (the button of the web app's brief item, and of the Lark briefing card) ends the question as
// closing its to-do does (#1854): the to-do closes, the snapshot stops holding the question, and the conversation that
// asked is told once that it was dropped. Pressed again, it is "already handled" and tells nothing more.
func TestAskTodoHandledInTheBriefingClosesIt(t *testing.T) {
	needsBriefingModule(t)
	e := newAskTodoEnv(t, nil)
	e.expire()
	todo := e.onlyAskTodo()
	ctx := context.Background()
	f := e.s.briefFactsAt(ctx, time.Now(), "")
	if len(f.Later) != 1 {
		t.Fatalf("can wait: %+v", f.Later)
	}
	row := f.Later[0].ID
	e.must("POST", "/api/v1/later/"+row+"/handled", "")
	if cur := e.get(todo.ID); cur == nil || cur.DoneAt == nil {
		t.Fatalf("the to-do is still open: %+v", cur)
	}
	waitFor(t, "the dropped notice", func() bool { return len(e.told("c1x1x1")) > 0 })
	if got := e.told("c1x1x1"); len(got) != 1 || !strings.Contains(got[0], "没有在待办里给答案") {
		t.Fatalf("told %q, want one dropped notice", got)
	}
	e.s.ProfileChanged(ctx) // a fresh snapshot
	if snap := e.s.contextSnapshot(ctx, "", false, nil); strings.Contains(snap, todo.ID) {
		t.Fatalf("the question still waits in the snapshot:\n%s", snap)
	}
	if w := e.do("POST", "/api/v1/later/"+row+"/handled", ""); w.Code != http.StatusConflict {
		t.Fatalf("pressed again: %d %s", w.Code, w.Body)
	}
	if _, again := e.s.claimAskTodo(ctx, todo.ID, false); again { // the drop was told: nothing tells it twice
		t.Fatal("the drop could be told again")
	}
}

// Closing it without a decision tells the conversation once that the question was dropped; closing it again after a
// reopen, or deleting it then, says nothing more.
func TestAskTodoClosedWithoutADecisionTellsOnce(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	e.expire()
	todo := e.onlyAskTodo()
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
	waitFor(t, "the dropped notice", func() bool { return len(e.told("c1x1x1")) > 0 })
	got := e.told("c1x1x1")
	if len(got) != 1 || !strings.Contains(got[0], "Merge the release PR now?") || !strings.Contains(got[0], "没有在待办里给答案") {
		t.Fatalf("told %q, want one dropped notice", got)
	}
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":false}`)
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
	e.must("DELETE", "/api/v1/todos/"+todo.ID, "")
	time.Sleep(100 * time.Millisecond) // a second notice would have gone by now
	if got := e.told("c1x1x1"); len(got) != 1 {
		t.Fatalf("told again: %q", got)
	}
}

// Deleting it unanswered is closing it without a decision.
func TestAskTodoDeletedTellsTheConversation(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	e.expire()
	todo := e.onlyAskTodo()
	e.must("DELETE", "/api/v1/todos/"+todo.ID, "")
	waitFor(t, "the dropped notice", func() bool { return len(e.told("c1x1x1")) > 0 })
	if got := e.told("c1x1x1"); len(got) != 1 || !strings.Contains(got[0], "没有在待办里给答案") {
		t.Fatalf("told %q, want one dropped notice", got)
	}
}

// Through the real queue: the card expires on its own, the tool gets the to-do, and its Lark card says it moved to the
// to-dos instead of "Ended".
func TestAskUserExpiringOnTheQueueMovesToTodos(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	old := askUserWait
	askUserWait = 300 * time.Millisecond
	t.Cleanup(func() { askUserWait = old })
	a := newAskRig(t)
	_, done := a.ask(t)
	text := a.result(t, done)
	if !strings.Contains(text, "todo_") || !strings.Contains(text, "new message") {
		t.Fatalf("tool result %q", text)
	}
	want := i18n.T(a.s.botLang(context.Background()), "assistant-feishu_cards.moved_to_todos")
	waitFor(t, "the Lark card closed", func() bool { return strings.Contains(a.closed(), want) })
	if strings.Contains(a.closed(), i18n.T(a.s.botLang(context.Background()), "assistant-channels.ended")) {
		t.Errorf("the card says ended: %q", a.closed())
	}
}

// TestClaimAskTodoCheckedMissingRunAfterInterleavedDelete covers #24072: the drop that wins the inline-answer
// race is issued as DELETE /todos/{id} between the answer request's history read and the claim. The pre-lock
// readTodoRun then returns db.ErrTodoNotFound; claimAskTodoChecked must treat that as "no run identity" and let
// the locked book guard report the already-dropped ask as not claimed (the route maps claimed=false to 409),
// instead of returning the not-found error that gets wrapped as errAcceptStore -> HTTP 503.
func TestClaimAskTodoCheckedMissingRunAfterInterleavedDelete(t *testing.T) {
	database := todoTestDB(t)
	e := newAskTodoEnv(t, database)
	e.expireWith(strings.Replace(strings.Replace(askDeadlineArgsJSON, "%s", "6h", 1), "%s", "true", 1))
	todo := e.onlyAskTodo()
	ctx := context.Background()

	// Mark the question dropped first in the live book (the winning terminal outcome), as the interleaving
	// close/delete does; the claim path reads the already-loaded in-memory list.
	e.s.askTodos.mu.Lock()
	idx := slices.IndexFunc(e.s.askTodos.list, func(a askTodo) bool { return a.TodoID == todo.ID })
	if idx < 0 {
		e.s.askTodos.mu.Unlock()
		t.Fatal("ask todo missing from live book")
	}
	e.s.askTodos.list[idx].DroppedAt = time.Now().UTC()
	if err := e.s.saveAskTodosLocked(ctx); err != nil {
		e.s.askTodos.mu.Unlock()
		t.Fatal(err)
	}
	e.s.askTodos.mu.Unlock()
	// The interleaving DELETE removes the todo row, so ReadTodoRun returns db.ErrTodoNotFound.
	if err := database.DeleteTodo(ctx, todo.ID); err != nil {
		t.Fatal(err)
	}

	got, claimed, err := e.s.claimAskTodoChecked(ctx, todo.ID, true, true)
	if err != nil {
		t.Fatalf("missing run after interleaved delete must not fail the claim: %v", err)
	}
	if claimed {
		t.Fatalf("the already-dropped ask must not be claimed again: %+v", got)
	}
}

// TestClaimAskTodoCheckedOtherRunReadErrorStillFailsClosed ensures only ErrTodoNotFound is tolerated; a genuine
// store error from the run read still surfaces instead of being swallowed.
func TestClaimAskTodoCheckedOtherRunReadErrorStillFailsClosed(t *testing.T) {
	database := todoTestDB(t)
	store := &failingRunStore{DB: database, err: context.DeadlineExceeded}
	e := newAskTodoEnv(t, store)
	e.expireWith(strings.Replace(strings.Replace(askDeadlineArgsJSON, "%s", "6h", 1), "%s", "true", 1))
	todo := e.onlyAskTodo()
	ctx := context.Background()

	if _, _, err := e.s.claimAskTodoChecked(ctx, todo.ID, true, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("non-not-found run read error must propagate, got %v", err)
	}
}

type failingRunStore struct {
	*db.DB
	err error
}

func (s *failingRunStore) ReadTodoRun(context.Context, string) (db.TodoRun, error) {
	return db.TodoRun{}, s.err
}
