//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The `brief` item of a routine's conversation (briefingadapt/feed.go): the apps' copy of the card, written whether or not the
// Lark bot is on.

// With the Lark bot's switches off the routine still writes its facts into its conversation: the same rows as the card has,
// no Lark card sent. (The task to verify is planted with a card; a card-less ask is in acceptance_cardless_test.go.)
func TestBriefItemIsWrittenWithoutLark(t *testing.T) {
	e := newBriefRunEnvWith(t, true, func(e *briefRunEnv) { e.features(FeishuFeatures{}) })
	e.mirror()
	if n := len(e.cards()); n != 0 {
		t.Fatalf("%d Lark posts with the bot's switches off", n)
	}
	items := e.briefItems()
	if len(items) != 1 || items[0].Ref != "morning" {
		t.Fatalf("brief items: %+v", items)
	}
	var b briefBody
	if err := json.Unmarshal(items[0].Body, &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Waiting) != 2 || b.Waiting[0].ID != "ix_old" || !strings.Contains(b.Waiting[0].Title, "旧的问题") || b.Waiting[0].WaitedS < 5400 {
		t.Errorf("waiting: %+v", b.Waiting)
	}
	if len(b.Accept) != 1 || b.Accept[0].ID != "todo_v1" || b.Accept[0].Title != "修登录崩溃" || b.Accept[0].Detail != "登录不再崩溃" || b.Accept[0].AskedAt.IsZero() {
		t.Errorf("accept: %+v", b.Accept)
	}
	if b.Title != "早报" || b.Hours != 12 || b.Done == nil || b.Failed == nil || b.WaitingUnknown {
		t.Errorf("body: %+v", b)
	}
	raw := string(items[0].Body)
	for _, key := range []string{`"done":[]`, `"failed":[]`} { // lists, never null: the apps read them as lists
		if !strings.Contains(raw, key) {
			t.Errorf("the body lacks %s: %s", key, raw)
		}
	}
}

// The waiting cards and the questions that can wait name the chat they came from, for the apps to open (#2320). A card from
// no chat names none, and the tasks to verify open their to-do instead: the fields are left out there, as a hub from before
// leaves them out everywhere.
func TestBriefRowsNameTheChatTheyCameFrom(t *testing.T) {
	e := newBriefRunEnvWith(t, true, func(e *briefRunEnv) {
		e.later("1", "todo_a", "新接口用 snake_case 还是 camelCase？", time.Hour)
		e.s.fleet.mu.Lock()
		pendCard(e.s, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_bare", Kind: proto.IxQuestion,
			Questions: []proto.Question{{Question: "不在哪个会话里的问题"}}, CreatedAt: time.Now().Add(-time.Minute)}})
		e.s.fleet.mu.Unlock()
	})
	items := e.briefItems()
	var b briefBody
	if len(items) != 1 || json.Unmarshal(items[0].Body, &b) != nil {
		t.Fatalf("items: %+v", items)
	}
	chats := map[string][2]string{}
	for _, r := range b.Waiting {
		chats[r.ID] = [2]string{r.MachineID, r.SessionID}
	}
	if len(chats) != 3 || chats["ix_old"] != [2]string{"server", "ag_ix_old"} || chats["ix_new"] != [2]string{"server", "ag_ix_new"} ||
		chats["ix_bare"] != [2]string{} {
		t.Errorf("waiting: %+v", b.Waiting)
	}
	if len(b.Later) != 1 || b.Later[0].MachineID != "server" || b.Later[0].SessionID != "ag_1" {
		t.Errorf("later: %+v", b.Later)
	}
	var raw struct{ Waiting, Accept []map[string]any }
	if err := json.Unmarshal(items[0].Body, &raw); err != nil {
		t.Fatal(err)
	}
	for _, r := range append(raw.Waiting, raw.Accept...) {
		if r["id"] != "ix_bare" && r["id"] != "todo_v1" {
			continue
		}
		for _, key := range []string{"machine_id", "session_id"} {
			if _, ok := r[key]; ok {
				t.Errorf("%v has %s: %v", r["id"], key, r)
			}
		}
	}
}

// A routine without facts writes no item.
func TestBriefItemIsNotWrittenWithoutFacts(t *testing.T) {
	e := newBriefRunEnv(t, false)
	if items := e.briefItems(); len(items) != 0 {
		t.Fatalf("brief items: %+v", items)
	}
}

// The Accept button of the item: the round named by asked_at verifies the task, an earlier round or a missing asked_at does
// not, and a task already verified answers "already handled".
func TestBriefAcceptRoute(t *testing.T) {
	e := newBriefRunEnv(t, true)
	var b briefBody
	if err := json.Unmarshal(e.briefItems()[0].Body, &b); err != nil {
		t.Fatal(err)
	}
	post := func(body string) int {
		rec := httptest.NewRecorder()
		e.s.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/todos/todo_v1/accept", strings.NewReader(body)))
		return rec.Code
	}
	if code := post(`{}`); code != http.StatusBadRequest {
		t.Fatalf("no asked_at: %d", code)
	}
	if code := post(`{"asked_at":"2020-01-01T00:00:00Z"}`); code != http.StatusConflict || !askOf(e.s, "todo_v1").AcceptedAt.IsZero() {
		t.Fatalf("an earlier round: %d", code)
	}
	// The task is asked again (another round, #4853): the item's button is an earlier round's now.
	acceptancetest.Edit(e.s.accept, "todo_v1", func(a *acceptance.Ask) { a.AskedAt = b.Accept[0].AskedAt.Add(time.Minute) })
	old, _ := json.Marshal(b.Accept[0].AskedAt)
	if code := post(`{"asked_at":` + string(old) + `}`); code != http.StatusConflict || !askOf(e.s, "todo_v1").AcceptedAt.IsZero() {
		t.Fatalf("the button of the round before: %d", code)
	}
	asked, _ := json.Marshal(b.Accept[0].AskedAt.Add(time.Minute))
	if code := post(`{"asked_at":` + string(asked) + `}`); code != http.StatusOK || askOf(e.s, "todo_v1").AcceptedAt.IsZero() {
		t.Fatalf("the round that waits: %d", code)
	}
	if code := post(`{"asked_at":` + string(asked) + `}`); code != http.StatusConflict {
		t.Fatalf("pressed again: %d", code)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/todos/todo_v1/accept", strings.NewReader(`{"asked_at":`+string(asked)+`}`))
	req.Header.Set(RoleHeader, "read")
	e.s.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a read-only device: %d", rec.Code)
	}
}

// The retry of a run that failed adds no second item; the next day's run adds its own.
func TestBriefRetryAddsNoSecondItem(t *testing.T) {
	e := newBriefRunEnv(t, true)
	task, _ := taskByID(e.s, "morning")
	if _, err := e.s.schedule().RunTask(task, time.Now(), time.Now(), false, true); err != nil {
		t.Fatal(err)
	}
	if n := len(e.briefItems()); n != 1 {
		t.Fatalf("%d items after the retry, want 1", n)
	}
	if _, err := e.s.schedule().RunTask(task, time.Now(), time.Now(), false, false); err != nil {
		t.Fatal(err)
	}
	if n := len(e.briefItems()); n != 2 {
		t.Fatalf("%d items after another run, want 2", n)
	}
}

// A hub that just restarted has not read the asks yet: the Accept button of an old item still finds the round it names.
func TestBriefAcceptAfterARestart(t *testing.T) {
	e := newBriefEnv(t)
	asked := time.Now().Add(-30 * time.Hour).UTC()
	e.s.todos.todos["todo_v1"] = &Todo{ID: "todo_v1", Title: "修登录崩溃", Origin: "conv1"}
	if err := e.st.PutSetting(context.Background(), acceptancetest.Key, map[string]*acceptance.Ask{"todo_v1": {MessageID: "om_v1", Messages: []string{"om_v1"}, AskedAt: asked}}); err != nil {
		t.Fatal(err)
	}
	rereadAsks(e.s)
	if ok, _ := e.s.acceptReviewRound(context.Background(), "todo_v1", asked.Format(timeKeyLayout)); !ok.taken {
		t.Fatal("the button of the round that waits was refused before the asks were read")
	}
}

func TestBriefFeedReadsCurrentAcceptanceRounds(t *testing.T) {
	s, _ := newTaskService(t)
	ctx := t.Context()
	old := time.Now().UTC().Add(-7 * 24 * time.Hour)
	closed := old.Add(24 * time.Hour)
	fresh := closed.Add(time.Nanosecond)
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	s.todos.todos = map[string]*Todo{
		"closed":    {ID: "closed", DoneAt: &closed},
		"again":     {ID: "again", ReopenedAt: &closed},
		"reopened":  {ID: "reopened", ReopenedAt: &closed},
		"accepted":  {ID: "accepted"},
		"automatic": {ID: "automatic", DoneAt: &closed, DoneBy: db.DoneByAuto},
		"retry":     {ID: "retry", Supervision: &Supervision{State: reviewUserCheck, Reviews: []TaskReview{{At: old, Verdict: reviewAccepted, UserCheck: true}}}},
	}
	// An old closed task, including one that still has a verification ask, can fall
	// outside the actual list the web reads when the page opens.
	for i := range 50 {
		id := "recent-" + strconv.Itoa(i)
		s.todos.todos[id] = &Todo{ID: id, CreatedAt: fresh, DoneAt: &fresh}
	}
	s.todos.mu.Unlock()
	acceptancetest.PutAll(s.accept, map[string]*acceptance.Ask{
		"closed": {AskedAt: old}, "again": {AskedAt: fresh}, "reopened": {AskedAt: old},
		"accepted": {AskedAt: old, AcceptedAt: closed}, "automatic": {AskedAt: old},
		"retry": {AskedAt: old, AcceptedAt: closed},
	})
	page, _ := todoPageGet(t, s, "?closed_limit=50")
	if len(page.Todos) < 50 {
		t.Fatalf("bounded list has only %d rows", len(page.Todos))
	}
	for _, todo := range page.Todos {
		if todo.ID == "closed" || todo.ID == "automatic" {
			t.Fatalf("unexpected historical row %s in bounded list", todo.ID)
		}
	}
	type round struct {
		ID    string    `json:"id"`
		At    time.Time `json:"asked_at"`
		Extra string    `json:"extra"`
	}
	rows := []round{{"closed", old, "kept"}, {"again", old, "kept"}, {"again", fresh, "kept"},
		{"reopened", old, "kept"}, {"accepted", old, "kept"}, {"automatic", old, "kept"},
		{"retry", old, "kept"}, {"deleted", old, "kept"}}
	saved, err := s.appendFeedAt(ctx, "brief-chat", feedBrief, "routine", map[string]any{"accept": rows, "future": true}, closed)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "?paginate=1"} {
		code, response := inboxCall(t, s, "GET", "/api/v1/assistant/conversations/brief-chat/feed"+query, "")
		items := pageItems(t, response)
		if code != http.StatusOK || len(items) != 1 {
			t.Fatalf("feed%s: %d, %v", query, code, items)
		}
		var got struct {
			Accept []struct {
				round
				Handled bool `json:"handled"`
			}
			Future bool
		}
		if err := json.Unmarshal(items[0].Body, &got); err != nil {
			t.Fatal(err)
		}
		if !got.Future || len(got.Accept) != len(rows) {
			t.Fatalf("incomplete brief: %s", items[0].Body)
		}
		for i, handled := range []bool{true, true, false, true, true, false, false, true} {
			if got.Accept[i].Handled != handled || got.Accept[i].round != rows[i] {
				t.Errorf("feed%s row %d: %+v, want %+v handled=%t", query, i, got.Accept[i], rows[i], handled)
			}
		}
	}
	raw, err := s.rawFeed(ctx, "brief-chat", time.Time{})
	if err != nil || len(raw) != 1 || string(raw[0].Body) != string(saved.Body) || strings.Contains(string(raw[0].Body), `"handled"`) {
		t.Fatalf("stored brief changed: %+v, %v", raw, err)
	}
}

func TestBriefFeedUnreadableAcceptanceIsRetryable(t *testing.T) {
	s, _, st := modelService(t)
	st.failing(true)
	item := FeedItem{Kind: feedBrief, Body: json.RawMessage(`{"accept":[{"id":"example","asked_at":"2026-01-01T08:00:00Z"}]}`)}
	if got := s.presentFeedItem(t.Context(), item, nil); string(got.Body) != string(item.Body) {
		t.Fatalf("unreadable book settled a row: %s", got.Body)
	}
	st.failing(false)
	if got := s.presentFeedItem(t.Context(), item, nil); !strings.Contains(string(got.Body), `"handled":true`) {
		t.Fatalf("readable book without this round: %s", got.Body)
	}
}
