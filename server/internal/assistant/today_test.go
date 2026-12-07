//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// sameToday compares Today rows by id, title and time as an instant: JSON gives a time back in another location (#25119).
func sameToday(got, want []todayTask) bool {
	return slices.EqualFunc(got, want, func(a, b todayTask) bool { return a.ID == b.ID && a.Title == b.Title && a.At.Equal(b.At) })
}

func TestTodayCardListsPendingReviewBeforeAgentState(t *testing.T) {
	for _, tc := range []struct {
		name      string
		state     string
		turnError string
	}{
		{"followup", proto.StateIdle, ""},
		{"unread", proto.StateUnread, ""},
		{"working", proto.StateWorking, ""},
		{"needs_you", proto.StateNeedsYou, ""},
		{"interrupted", proto.StateIdle, "request failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newTaskService(t)
			todo := startedTask(t, s, f)
			ctx, entered := context.Background(), time.Now().Add(-time.Minute).Truncate(time.Second) // when it began to wait for review
			f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s1", State: tc.state, TurnError: tc.turnError})
			if _, _, err := s.updateSupervisionAt(ctx, todo.ID, entered, func(v *Supervision) bool {
				v.State = reviewPending
				return true
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.appendFeed(ctx, "conv1", feedReceipt, todo.ID, receiptBody{Title: todo.Title, State: "done"}); err != nil {
				t.Fatal(err)
			}
			it, made, err := s.ensureToday(ctx, "conv1")
			if err != nil || !made {
				t.Fatalf("today made=%v err=%v", made, err)
			}
			var body todayBody
			if err := json.Unmarshal(it.Body, &body); err != nil {
				t.Fatal(err)
			}
			if want := []todayTask{{ID: wireids.TodoID(todo.ID), Title: todo.Title, At: entered}}; !sameToday(body.PendingReview, want) {
				t.Fatalf("pending review = %+v, want %+v", body.PendingReview, want)
			}
			if len(body.Waiting) != 0 || body.Working != 0 || len(body.Done) != 0 {
				t.Fatalf("pending review also counted in another group: %+v", body)
			}
		})
	}
}

func TestTodayCardPendingReviewScopeAndOrder(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now()
	var sessions []proto.Session
	var wantReview, wantWaiting []todayTask
	for i, tc := range []struct {
		title       string
		origin      string
		review      string
		agentState  string
		closed      bool
		wantReview  bool
		wantWaiting bool
	}{
		{"Older review", "conv1", reviewPending, "", false, true, false},
		{"Newer review", "conv1", reviewPending, "", false, true, false},
		{"Other conversation", "conv2", reviewPending, "", false, false, false},
		{"Manually closed", "conv1", reviewPending, "", true, false, false},
		{"Accepted", "conv1", reviewAccepted, "", true, false, false},
		{"Not supervised", "conv1", "", proto.StateUnread, false, false, false},
		{"Ordinary question", "conv1", "", proto.StateNeedsYou, false, false, true},
		{"Ordinary work", "conv1", "", proto.StateWorking, false, false, false},
		{"Awaiting a decision", "conv1", reviewNeedsUser, proto.StateNeedsYou, false, false, true},
	} {
		at := now.Add(-48*time.Hour + time.Duration(i)*time.Minute).Truncate(time.Second) // created, began waiting for review or for the owner
		todo, err := s.createTodo(ctx, tc.title, "", tc.origin, "")
		if err != nil {
			t.Fatal(err)
		}
		if tc.review != "" {
			if _, _, err := s.updateSupervisionAt(ctx, todo.ID, at, func(v *Supervision) bool {
				v.Supervisor, v.State = tc.origin, tc.review
				return true
			}); err != nil {
				t.Fatal(err)
			}
		}
		// Review waits are not limited to the overnight window used for completed tasks.
		s.todos.mu.Lock()
		s.todos.todos[todo.ID].CreatedAt = at
		if tc.closed {
			s.todos.todos[todo.ID].DoneAt = &now
		}
		s.todos.mu.Unlock()
		if tc.agentState != "" {
			if err := s.linkTodoAgent(ctx, todo.ID, "box", todo.ID, tc.title, "/code/app", "claude"); err != nil {
				t.Fatal(err)
			}
			sessions = append(sessions, proto.Session{MachineID: "box", SessionID: todo.ID, State: tc.agentState, StateSince: at})
		}
		if tc.wantReview {
			wantReview = append(wantReview, todayTask{ID: wireids.TodoID(todo.ID), Title: tc.title, At: at})
		}
		if tc.wantWaiting {
			wantWaiting = append(wantWaiting, todayTask{ID: wireids.TodoID(todo.ID), Title: tc.title, At: at})
		}
	}
	f.setSessions("box", sessions...)
	it, _, err := s.ensureToday(ctx, "conv1")
	if err != nil {
		t.Fatal(err)
	}
	var body todayBody
	if err := json.Unmarshal(it.Body, &body); err != nil {
		t.Fatal(err)
	}
	if !sameToday(body.PendingReview, wantReview) {
		t.Fatalf("pending review = %+v, want open tasks of this conversation, oldest first: %+v", body.PendingReview, wantReview)
	}
	if !sameToday(body.Waiting, wantWaiting) || body.Working != 1 {
		t.Fatalf("ordinary waiting / working tasks changed: %+v", body)
	}
}

func TestTodayCardOmitsEmptyPendingReview(t *testing.T) {
	s, _ := newTaskService(t)
	it, _, err := s.ensureToday(context.Background(), "conv1")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(it.Body, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["pending_review"]; ok {
		t.Fatalf("empty pending_review must be omitted: %s", it.Body)
	}
}

func TestTodayCardAcrossMainReplacement(t *testing.T) {
	s, _ := newTaskService(t)
	ctx := t.Context()
	today := time.Date(2026, 11, 10, 23, 55, 0, 0, time.FixedZone("local", 8*60*60))
	setSettings(t, s, func(v *Settings) {
		v.Main, v.Former = "new", []FormerMain{{SessionID: "middle"}, {SessionID: "old"}}
	})
	old, err := s.appendFeedAt(ctx, "old", feedToday, "2026-11-10", todayBody{Date: "2026-11-10"}, dayStart(today))
	if err != nil {
		t.Fatal(err)
	}
	if item, made, err := s.ensureTodayAt(ctx, "new", today); err != nil || made || item.ID != old.ID || item.Conversation != "old" {
		t.Fatalf("same day: item=%+v made=%v err=%v", item, made, err)
	}
	if item, made, err := s.ensureTodayAt(ctx, "side", today); err != nil || !made || item.Conversation != "side" {
		t.Fatalf("side chat: item=%+v made=%v err=%v", item, made, err)
	}
	tomorrow := today.Add(10 * time.Minute)
	if item, made, err := s.ensureTodayAt(ctx, "new", tomorrow); err != nil || !made || item.Ref != "2026-11-11" || item.Conversation != "new" {
		t.Fatalf("next day: item=%+v made=%v err=%v", item, made, err)
	}
}

// POST .../today never loads the plans named by feed items when it assembles the daily overview.
func TestTodayCardReadsNoPlans(t *testing.T) {
	st := &countingPlans{DB: todoTestDB(t)}
	// planReads are the plan reads that reached the database, one plan at a time or in one batch.
	planReads := func() int64 { return st.one.Load() + st.batch.Load() }
	resetReads := func() {
		st.one.Store(0)
		st.batch.Store(0)
	}
	e := newTodoEnv(t, overrideDB(st.DB, st))
	ctx := context.Background()
	loc := e.s.location(ctx)
	now := time.Now().In(loc)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	conversation := "today_" + randomHex(6)
	planCard := func(i int, at time.Time) {
		t.Helper()
		p := &TaskPlan{ID: "plan_" + randomHex(6), Conversation: conversation, State: planOpen, CreatedAt: at, UpdatedAt: at,
			Tasks: []PlanTask{{Title: fmt.Sprintf("Task %d", i), Prompt: "Fix the crash and add a test", Machine: "box", Cwd: "/code/app"}}}
		if err := e.s.savePlan(ctx, p); err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.appendFeedAt(ctx, conversation, feedPlan, p.ID, map[string]any{"plan": p}, at); err != nil {
			t.Fatal(err)
		}
	}
	const todayPlans = 20
	planCard(0, day.Add(-4*time.Hour)) // yesterday 20:00: only the second read has it
	if _, err := e.s.appendFeedAt(ctx, conversation, feedReceipt, "todo_night",
		receiptBody{Title: "Overnight fix", State: "done"}, day.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= todayPlans; i++ {
		planCard(i, now)
	}

	post := func() (FeedItem, bool) {
		t.Helper()
		var res struct {
			Item FeedItem `json:"item"`
			New  bool     `json:"new"`
		}
		if err := json.Unmarshal(e.must("POST", "/api/v1/assistant/conversations/"+conversation+"/today", "").Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res.Item, res.New
	}
	resetReads()
	it, made := post()
	t.Logf("plan reads with %d plan cards today and 1 overnight: %d on the first POST", todayPlans, planReads())
	if n := planReads(); n != 0 {
		t.Fatalf("the first POST read %d plans, want none", n)
	}
	if !made || it.Kind != feedToday || it.Ref != day.Format("2006-01-02") || !it.At.Equal(day) {
		t.Fatalf("today = %+v new=%v", it, made)
	}
	var body todayBody
	if err := json.Unmarshal(it.Body, &body); err != nil {
		t.Fatal(err)
	}
	want := todayBody{Date: it.Ref, Done: body.Done} // the row itself, gone from the list, has its receipt's time (#25119)
	if !reflect.DeepEqual(body, want) || !sameToday(body.Done, []todayTask{{ID: "todo_night", Title: "Overnight fix", At: day.Add(-2 * time.Hour)}}) {
		t.Fatalf("body = %+v, want %+v", body, want)
	}

	resetReads()
	again, made := post()
	t.Logf("plan reads on the second POST: %d", planReads())
	if n := planReads(); n != 0 {
		t.Fatalf("the second POST read %d plans, want none", n)
	}
	var againBody, firstBody any
	if err := json.Unmarshal(again.Body, &againBody); err != nil || json.Unmarshal(it.Body, &firstBody) != nil || made || again.ID != it.ID || !reflect.DeepEqual(againBody, firstBody) {
		t.Fatalf("second POST: %+v new=%v, want the first card %+v", again, made, it)
	}
}

// Concurrent opens of a chat (two devices or tabs, the Lark workbench) make one "Today" card for the day: the first
// caller makes it and the others get that card, not one each.
func TestTodayCardConcurrentOpensMakeOne(t *testing.T) {
	s, f := newTaskService(t)
	// The connectors answer late, so each caller spends a while building the card after looking for one: without the
	// lock every caller would find none and append its own.
	f.slowSnapshots = 20 * time.Millisecond
	ctx := context.Background()
	const callers = 8
	type result struct {
		it   FeedItem
		made bool
		err  error
	}
	results := make([]result, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			it, made, err := s.ensureToday(ctx, "conv1")
			results[i] = result{it, made, err}
		}()
	}
	close(start)
	wg.Wait()

	made := 0
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("caller %d: %v", i, r.err)
		}
		if r.made {
			made++
		}
	}
	items, err := s.feedItems(ctx, "conv1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	cards := 0
	for _, it := range items {
		if it.Kind == feedToday {
			cards++
		}
	}
	if cards != 1 {
		t.Fatalf("%d Today cards for one day, want 1", cards)
	}
	if made != 1 {
		t.Fatalf("%d callers made the card, want 1", made)
	}
	for i, r := range results {
		if r.it.ID != results[0].it.ID {
			t.Fatalf("caller %d got card %s, caller 0 got %s", i, r.it.ID, results[0].it.ID)
		}
	}
	if n := s.tasks.todayLocks.len(); n != 0 {
		t.Fatalf("%d conversation locks kept after the opens, want none", n)
	}
}

// The "Today" card takes the meetings and the @-me chats from one ask of the connectors (#2885).
func TestTodayCardAsksTheConnectorsOnce(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now()
	f.liveStates = []any{connector.SnapshotData{
		Chats:    &connector.SnapshotChats{AtMe: []connector.SnapshotChat{{Name: "发布群", Unread: 2}}, Other: []connector.SnapshotChat{{Name: "闲聊", Unread: 5}}},
		Meetings: []connector.SnapshotMeeting{{Start: now.Add(time.Hour), End: now.Add(2 * time.Hour), Title: "周会"}},
	}}
	it, made, err := s.ensureToday(ctx, "conv1")
	if err != nil || !made {
		t.Fatalf("today = %+v made=%v err=%v", it, made, err)
	}
	f.mu.Lock()
	asks := f.snapshotAsks
	f.mu.Unlock()
	if asks != 1 {
		t.Fatalf("asked the connectors %d times for one card, want 1", asks)
	}
	var body todayBody
	_ = json.Unmarshal(it.Body, &body)
	if len(body.Meetings) != 1 || body.Meetings[0].Title != "周会" || len(body.AtMe) != 1 || body.AtMe[0].Name != "发布群" || body.Unread != 1 {
		t.Fatalf("body = %+v", body)
	}
}

func TestMissedRunsAcrossTodayBriefAndSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name string
		runs []schedule.ScheduleRun
		want int
	}{
		{"automatic retry succeeds", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {Status: schedule.RunOK}}, 0},
		{"manual retry succeeds", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {Status: schedule.RunOK, Manual: true}}, 0},
		{"scheduled skip recovers", []schedule.ScheduleRun{{Status: schedule.RunSkipped}, {Status: schedule.RunOK}}, 0},
		{"manual busy skip then success", []schedule.ScheduleRun{{Status: schedule.RunSkipped, Manual: true}, {Status: schedule.RunOK}}, 0},
		{"manual failure alone", []schedule.ScheduleRun{{Status: schedule.RunFailed, Manual: true}}, 0},
		{"manual skip alone", []schedule.ScheduleRun{{Status: schedule.RunSkipped, Manual: true}}, 0},
		{"owner skip alone", []schedule.ScheduleRun{{Status: schedule.RunSkipped, OwnerSkipped: true}}, 0},
		{"owner skip after failure", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {Status: schedule.RunSkipped, OwnerSkipped: true}}, 1},
		{"condition skip alone", []schedule.ScheduleRun{{Status: schedule.RunSkipped, ConditionSkipped: true}}, 0},
		{"condition skip after failure", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {Status: schedule.RunSkipped, ConditionSkipped: true}}, 1},
		{"retry still fails", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {Status: schedule.RunFailed}}, 2},
		{"success before new failure", []schedule.ScheduleRun{{Status: schedule.RunOK}, {Status: schedule.RunFailed}}, 1},
		{"other task succeeds", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {RefID: "other", Status: schedule.RunOK}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newBriefEnv(t)
			ctx := context.Background()
			now := e.clk.Now()
			loc := e.s.location(ctx)
			n := now.In(loc)
			since := time.Date(n.Year(), n.Month(), n.Day()-1, 18, 0, 0, 0, loc)
			sc := e.s.schedule().LoadSchedule(ctx)
			sc.Mu.Lock()
			for i, r := range tc.runs {
				if r.RefID == "" {
					r.RefID = "synthetic-task"
				}
				r.At = now.Add(-time.Hour + time.Duration(i)*3*time.Minute)
				sc.Runs = append(sc.Runs, r)
			}
			sc.Mu.Unlock()
			failed, total := e.s.todayFailures(ctx, "*", since, loc)
			if len(failed) != tc.want || total != tc.want {
				t.Fatalf("Today: %v, total %d, want %d", failed, total, tc.want)
			}
			_, _, _, _, misses, total := e.s.snapshotSchedule(ctx, loc, now)
			if len(misses) != tc.want || total != tc.want {
				t.Fatalf("snapshot: %v, total %d, want %d", misses, total, tc.want)
			}
			facts := e.s.briefFactsAt(ctx, now, "")
			if len(facts.Failed) != tc.want || facts.FailedTotal != tc.want {
				t.Fatalf("brief: %v, total %d, want %d", facts.Failed, facts.FailedTotal, tc.want)
			}
		})
	}
}
