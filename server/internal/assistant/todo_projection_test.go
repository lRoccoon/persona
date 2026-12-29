//go:build !assistant_shard || assistant_todo

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// The To-dos view's adapter (todo_projection.go, #10226): the facts it hands the projection are the list's row, so the
// shared cases (which decode rows of GET /api/v1/todos) say what the manager answers.

// projectionNotListedYet are the Facts fields GET /api/v1/todos does not carry yet; a field the row starts carrying is
// reported here, to be copied in projectionFacts and dropped from this set.
var projectionNotListedYet = map[string]bool{}

func TestProjectionLateReadCannotRestoreUnlinkedRun(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	e := &todoEnv{t: t, s: newServiceOn(t, f, nil), f: f}
	clock := todoViewClock(e)
	e.f.setSessions("box", workingRun("worker", clock.Now(), "preparing"))
	id := e.create("Prepare the release").ID
	path := "/api/v1/todos/" + id + "/agents/box/worker"
	e.must("PUT", path, "")
	clock.advance(time.Minute)
	if v := todoViewsNow(e)[id]; v.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("linked run: %+v", v)
	}
	gen := e.s.viewBook.Gen()
	var unlinked projection.Class
	e.f.mu.Lock()
	e.f.afterList = map[string]func(){"box": func() {
		e.must("DELETE", path, "")
		v := todoViewsNow(e)[id]
		if v.Section != assistantwire.TodoListSectionTodo {
			t.Fatalf("after unlink: %+v", v)
		}
		unlinked = projection.ClassOf(v)
	}}
	e.f.mu.Unlock()
	if _, err := e.s.readTodoList(listHooked(t.Context()), false); err != nil {
		t.Fatal(err)
	}
	var want projection.RevisionViews
	want.Add(id, unlinked)
	if got, _ := e.s.viewBook.Views(); gen != e.s.viewBook.Gen() || !reflect.DeepEqual(got, want) {
		t.Fatalf("an older projection restored the unlinked run: %+v, want %+v", got, want)
	}
}

// Every field of a listed row, filled, reads the same through the adapter as through the row's JSON, and every JSON
// field of projection.Facts is one the row writes: a field added to either side without the other fails here, field
// by field.
func TestProjectionFactsMatchTheList(t *testing.T) {
	var row listedTodo
	n := 0
	fillForTest(reflect.ValueOf(&row).Elem(), 0, &n)
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var decoded projection.Facts
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	got := projectionFacts(row, nil, nil)
	ft, gv, dv := reflect.TypeOf(decoded), reflect.ValueOf(got), reflect.ValueOf(decoded)
	for i := range ft.NumField() {
		name, tag := ft.Field(i).Name, ft.Field(i).Tag.Get("json")
		if tag == "-" {
			continue
		}
		listed := !dv.Field(i).IsZero()
		switch {
		case projectionNotListedYet[name] && listed:
			t.Errorf("GET /api/v1/todos carries %s now: copy it in projectionFacts and drop it from "+
				"projectionNotListedYet", name)
		case !projectionNotListedYet[name] && !listed:
			t.Errorf("projection.Facts.%s (%q) is not a field of the listed row", name, strings.Split(tag, ",")[0])
		case !reflect.DeepEqual(gv.Field(i).Interface(), dv.Field(i).Interface()):
			a, _ := json.Marshal(gv.Field(i).Interface())
			j, _ := json.Marshal(dv.Field(i).Interface())
			t.Errorf("projection.Facts.%s: the adapter gives %s, the row's JSON %s", name, a, j)
		}
	}
}

// fillForTest gives every JSON-serialized exported field v reaches a value that is not zero (one element for a slice
// or map), at most eight levels deep; n makes each time and number its own.
func fillForTest(v reflect.Value, depth int, n *int) {
	if depth > 8 {
		return
	}
	*n++
	switch {
	case v.Type() == reflect.TypeFor[time.Time]():
		v.Set(reflect.ValueOf(time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC).Add(time.Duration(*n) * time.Minute)))
		return
	case v.Type() == reflect.TypeFor[json.RawMessage]():
		v.SetBytes([]byte(`{}`))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("v" + strings.Repeat("x", *n%3+1))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(*n%100 + 1))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(*n%100 + 1))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(*n) + 0.5)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fillForTest(p.Elem(), depth+1, n)
		v.Set(p)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fillForTest(s.Index(0), depth+1, n)
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillForTest(k, depth+1, n)
		fillForTest(e, depth+1, n)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() && f.Tag.Get("json") != "-" {
				fillForTest(v.Field(i), depth+1, n)
			}
		}
	}
}

// The projection compares the manager's own words (review states, outcomes, kinds, delivery, who closed it): each row
// below is written with the manager's constants and reads as the reason they mean, so a renamed constant fails here
// rather than filing the to-do under rest.
func TestProjectionReadsTheManagersWords(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	ago := func(h int) *time.Time { at := now.Add(-time.Duration(h) * time.Hour); return &at }
	base := func(id string) Todo {
		return Todo{ID: id, Title: id, CreatedAt: *ago(30), UpdatedAt: *ago(30), Origin: "conv_main", Agents: []TodoAgent{}}
	}
	ledger := func(state string, r ...TaskReview) *Supervision {
		return &Supervision{State: state, Reviews: r, UpdatedAt: *ago(2)}
	}
	parked, accepted, needsUser, pending := base("parked"), base("accepted"), base("needs_user"), base("pending")
	parked.Supervision = ledger(reviewParked, TaskReview{
		At: *ago(2), Verdict: reviewParked, Reason: "The venue answers by mail", Until: now.Add(time.Hour), WaitingOn: parkSomeoneElse,
	})
	parked.Supervision.Parked = parked.Supervision.parked()
	accepted.Supervision = ledger(reviewAccepted, TaskReview{At: *ago(2), Verdict: reviewAccepted})
	needsUser.Supervision = ledger(reviewNeedsUser, TaskReview{At: *ago(2), Verdict: reviewNeedsUser, Reason: "Which one?"})
	pending.Supervision = ledger(reviewPending)
	cancelled, reported, concern, deployed := base("cancelled"), base("reported"), base("concern"), base("deployed")
	cancelled.DoneAt, cancelled.DoneBy = ago(1), db.DoneByCancelled
	cancelled.Supervision = ledger(reviewCancelled, TaskReview{At: *ago(1), Verdict: reviewCancelled, Note: "Not needed"})
	reported.DoneAt, reported.DoneBy, reported.Kind = ago(1), db.DoneByReported, db.KindConcern
	concern.Kind, concern.Delivery = db.KindConcern, &TodoDelivery{State: deliveryLive, At: *ago(2)}
	deployed.Delivery = &TodoDelivery{State: deliveryLive, At: *ago(2)}
	auto := base("auto")
	auto.DoneAt, auto.DoneBy = ago(1), db.DoneByAuto
	asked := func(id, outcome string, briefing bool) listedTodo {
		a := &todoAsk{TodoDecisionAsk: assistantwire.TodoDecisionAsk{Outcome: outcome, Verdict: "Needs your decision", AskedAt: *ago(2), Question: "Which one?"}}
		if briefing {
			a.ForBriefing, a.Deadline, a.Default = true, now.Add(time.Hour), defaultTaken
		}
		return listedTodo{Todo: base(id), Ask: a}
	}
	rows := []struct {
		row    listedTodo
		reason assistantwire.TodoReason
		line   string
	}{
		{listedTodo{Todo: formatTodo(parked)}, assistantwire.TodoReasonSomeoneElse, "parked"},
		{listedTodo{Todo: formatTodo(accepted)}, assistantwire.TodoReasonFinishedUnseen, "accepted"},
		{listedTodo{Todo: formatTodo(needsUser)}, assistantwire.TodoReasonOwnerDecides, "decision"},
		{listedTodo{Todo: formatTodo(pending)}, assistantwire.TodoReasonPersonaWorking, "persona_working"},
		{listedTodo{Todo: formatTodo(cancelled)}, assistantwire.TodoReasonClosedUnseen, "canceled"},
		{listedTodo{Todo: formatTodo(reported)}, assistantwire.TodoReasonClosedUnseen, "reported"},
		{listedTodo{Todo: formatTodo(auto)}, assistantwire.TodoReasonClosedUnseen, "completed"},
		{listedTodo{Todo: formatTodo(concern)}, assistantwire.TodoReasonRest, ""},
		{listedTodo{Todo: formatTodo(deployed)}, assistantwire.TodoReasonFinishedUnseen, "deployed"},
		{asked("decide", acceptance.OutcomeDecide, false), assistantwire.TodoReasonOwnerDecides, "decision"},
		{asked("cannot", acceptance.OutcomeCannot, false), assistantwire.TodoReasonOwnerDecides, "cannot"},
		{asked("done", acceptance.OutcomeDone, false), assistantwire.TodoReasonFinishedUnseen, "finished"},
		{asked("briefing", acceptance.OutcomeDecide, true), assistantwire.TodoReasonCanWait, "decision_default"},
	}
	for _, r := range rows {
		v := projection.View(projectionFacts(r.row, nil, nil), now)
		key := ""
		if v.Line != nil {
			key = v.Line.Key
		}
		if v.Reason != r.reason || key != r.line {
			t.Errorf("%s: %s with line %q, want %s with %q", r.row.ID, v.Reason, key, r.reason, r.line)
		}
	}
	if v := projection.View(projectionFacts(listedTodo{Todo: formatTodo(cancelled)}, nil, nil), now); v.Line == nil ||
		v.Line.Args["reason"] != "Not needed" {
		t.Errorf("a cancellation's line: %+v", v.Line)
	}

	// Priorities: high, normal, low, in that order within To do.
	high, normal, low := base("high"), base("normal"), base("low")
	high.Priority, low.Priority = db.PriorityHigh, db.PriorityLow
	var facts []projection.Facts
	for _, td := range []Todo{low, normal, high} {
		facts = append(facts, projectionFacts(listedTodo{Todo: formatTodo(td)}, nil, nil))
	}
	if views := projection.Views(facts, now); views[2].Rank != 0 || views[1].Rank != 1 || views[0].Rank != 2 {
		t.Errorf("ranks by priority: low %d, normal %d, high %d", views[0].Rank, views[1].Rank, views[2].Rank)
	}
}

// The adapter on the manager's own list: a plain to-do, one a run works on, one just closed and a failed start whose
// run is on a computer no open to-do uses, with the knowledge base's title on their project's place; and the same rows
// decoded from GET /api/v1/todos read the same views.
func TestProjectionOfTheManagersList(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newKBService(t, f)
	if _, err := kbEng(t, s).Apply(kb.KindProject, "Garden", kb.Update{Name: "Garden", Kind: "long"}); err != nil {
		t.Fatal(err)
	}
	e := &todoEnv{t: t, s: s, f: f}
	ctx := context.Background()
	began := time.Now().UTC().Add(-time.Minute)
	e.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Title: "Hedge trimming",
		Status: proto.StatusWorking, State: proto.StateWorking, StateSince: began, UpdatedAt: began,
		Activity: "measuring the hedge"})
	// The failed start's own failed run moved ten hours after the failure (its session's times are what dates it).
	moved := began.Add(10 * time.Hour)
	e.f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s2", Title: "Ferry booking",
		Status: proto.StatusIdle, State: proto.StateIdle, StateSince: moved, UpdatedAt: moved, StartError: "The computer is offline"})
	var created struct{ Todo Todo }
	_ = json.Unmarshal(e.must("POST", "/api/v1/todos", `{"title":"Water the roses","project":"Garden"}`).Body.Bytes(), &created)
	plain := created.Todo
	if plain.Project == "" {
		t.Fatal("the to-do got no project")
	}
	worked, closed, failed := e.create("Prune the hedge"), e.create("Order compost"), e.create("Book the ferry")
	e.must("PUT", "/api/v1/todos/"+worked.ID+"/agents/server/s1", "")
	e.must("PATCH", "/api/v1/todos/"+closed.ID, `{"done":true}`)
	e.must("PUT", "/api/v1/todos/"+failed.ID+"/agents/box/s2", "")
	if err := e.s.failTodo(ctx, failed.ID, "The computer is offline"); err != nil {
		t.Fatal(err)
	}

	body := e.must("GET", "/api/v1/todos", "").Body.Bytes()
	var listed struct{ Todos []listedTodo }
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	got := e.s.todoProjectionOf(ctx, listed.Todos, now)
	views := got.byID()

	type place struct {
		phase   assistantwire.TodoPhase
		section assistantwire.TodoListSection
		reason  assistantwire.TodoReason
	}
	want := map[string]place{
		plain.ID:  {assistantwire.TodoPhaseTodo, assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest},
		worked.ID: {assistantwire.TodoPhaseWorking, assistantwire.TodoListSectionWorking, assistantwire.TodoReasonAgentRunning},
		closed.ID: {assistantwire.TodoPhaseDone, assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonClosedUnseen},
		failed.ID: {assistantwire.TodoPhaseNeedsYou, assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonFailedStart},
	}
	for id, w := range want {
		v := views[id]
		if (place{v.Phase, v.Section, v.Reason}) != w {
			t.Errorf("%s: %s · %s · %s, want %v", id, v.Phase, v.Section, v.Reason, w)
		}
	}
	if l := views[worked.ID].Line; l == nil || l.Key != "working" || l.Args["run"] != "Hedge trimming" ||
		l.Args["text"] != "measuring the hedge" {
		t.Errorf("the working run's line: %+v", l)
	}
	if c := got.counts(); c.Open != 3 || c.InProgress != 1 || c.NeedsYou != 1 || c.Sections.Of(assistantwire.TodoListSectionJustFinished) != 1 {
		t.Errorf("counts %+v", c)
	}
	places := e.s.todoPlaces(ctx, got).Places
	if len(places) != 4 || places[3].ID != "project:"+plain.Project || places[3].Title != "Garden" {
		t.Errorf("places %+v", places)
	}

	// Two days on, the failed start is a To do; its run's session, fetched though no open to-do has a run on that
	// computer, holds the Inactive mark back.
	later := now.Add(50 * time.Hour)
	if v := e.s.todoProjectionOf(ctx, listed.Todos, later).byID()[failed.ID]; v.Reason != assistantwire.TodoReasonRest ||
		!v.Inactive.IsZero() || !v.NextChangeAt.Equal(moved.Add(48*time.Hour)) {
		t.Errorf("the failed start two days on: %+v (its run moved at %v)", v, moved)
	}

	// The rows decode straight into projection.Facts, as the shared cases do, and read the same views.
	var rows struct{ Todos []projection.Facts }
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatal(err)
	}
	machines := map[string][]proto.Session{}
	for _, m := range []string{"server", "box"} {
		machines[m], _ = e.s.sessions(ctx, m)
	}
	for i := range rows.Todos {
		for _, a := range rows.Todos[i].Agents {
			for _, c := range machines[a.MachineID] {
				if c.SessionID == a.SessionID {
					rows.Todos[i].Sessions = append(rows.Todos[i].Sessions, c)
				}
			}
		}
		rows.Todos[i].Loc = e.s.location(ctx)
	}
	for _, at := range []time.Time{now, later} {
		fromJSON, fromAdapter := projection.Views(rows.Todos, at), e.s.todoProjectionOf(ctx, listed.Todos, at).byID()
		for i, r := range rows.Todos {
			if !reflect.DeepEqual(fromJSON[i], fromAdapter[r.ID]) {
				t.Errorf("%s at %v from the JSON: %+v, from the adapter %+v", r.ID, at, fromJSON[i], fromAdapter[r.ID])
			}
		}
	}

	// A computer that does not answer lists nothing: the failed start's run reads as offline, and the to-do gets no
	// Inactive mark (nor a moment it would get one), since that run may be working on it.
	e.f.mu.Lock()
	e.f.sessionsFail["box"] = 1
	e.f.mu.Unlock()
	if v := e.s.todoProjectionOf(ctx, listed.Todos, later).byID()[failed.ID]; v.Reason != assistantwire.TodoReasonRest ||
		!v.Inactive.IsZero() || !v.NextChangeAt.IsZero() {
		t.Errorf("the failed start with its computer unreached: %+v", v)
	}
}

// On a manager that carries the fleet, as in production, the adapter reads only the sessions of the open to-dos'
// active runs, never a computer's whole list or its archive's records, and the archive's row of a run the computer no
// longer lists, which reads as offline as in the computer's whole list: the views are those the whole list gives.
func TestProjectionReadsOnlyTheLinkedRunsOnTheFleet(t *testing.T) {
	d := newFleetDevs()
	d.add("box", "Computer")
	st := newFleetMem()
	s := New(Options{Hub: newFakeHub(), Devices: d, Store: func() Store { return st }, Logf: func(string, ...any) {}})
	ctx := context.Background()
	gone := time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)
	archive := map[string]agentArchive{}
	for _, sid := range []string{"gone", "old1", "old2"} {
		archive[runtimeListID("box", sid)] = agentArchive{Session: archiveSnapshot(proto.Session{MachineID: "box", SessionID: sid,
			Title: "Ferry booking", UpdatedAt: gone}), Archived: true, ChangedAt: gone}
	}
	if err := st.PutSetting(ctx, agentArchivesKey, archive); err != nil {
		t.Fatal(err)
	}
	began := time.Now().UTC().Add(-time.Minute)
	d.setSessions("box", []proto.Session{
		{SessionID: "s1", Title: "Hedge trimming", Status: proto.StatusWorking, StateSince: began, UpdatedAt: began,
			Activity: "measuring the hedge"},
		{SessionID: "s2", Title: "Something else", Status: proto.StatusIdle, UpdatedAt: began},
	})
	s.publishList("box")
	created := began.Add(-time.Hour)
	todo := func(id, machine, sid string) listedTodo {
		return listedTodo{Todo: formatTodo(Todo{ID: id, Title: id, CreatedAt: created, UpdatedAt: created,
			Agents: []TodoAgent{{MachineID: machine, SessionID: sid, LinkedAt: created}}})}
	}
	list := []listedTodo{todo("todo_worked", "box", "s1"), todo("todo_archived", "box", "gone"),
		todo("todo_elsewhere", "nowhere", "s9")}
	now := time.Now()

	d.mu.Lock()
	lists := d.machines["box"].lists
	d.mu.Unlock()
	got := s.todoProjectionOf(ctx, list, now)
	d.mu.Lock()
	if d.machines["box"].lists != lists {
		t.Error("the computer's whole list was read")
	}
	d.mu.Unlock()
	if n := len(got.facts[0].Sessions); n != 1 || got.facts[0].Sessions[0].SessionID != "s1" {
		t.Errorf("the working run's sessions: %+v", got.facts[0].Sessions)
	}
	if ss := got.facts[1].Sessions; len(ss) != 1 || ss[0].SessionID != "gone" || ss[0].State != proto.StateOffline {
		t.Errorf("the archived run's sessions: %+v", ss)
	}
	if !got.facts[2].Unreached || got.facts[0].Unreached || got.facts[1].Unreached {
		t.Errorf("unreached: %v %v %v", got.facts[0].Unreached, got.facts[1].Unreached, got.facts[2].Unreached)
	}

	whole, err := s.sessions(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	all := map[[2]string]proto.Session{}
	for _, c := range whole {
		c.MachineID = "box"
		all[[2]string{"box", c.SessionID}] = c
	}
	facts := make([]projection.Facts, len(list))
	for i := range list {
		facts[i] = projectionFacts(list[i], all, s.location(ctx))
	}
	facts[2].Unreached = true
	if want := projection.Views(facts, now); !reflect.DeepEqual(got.views, want) {
		t.Fatalf("from the linked runs:\n%+v\nfrom the whole list:\n%+v", got.views, want)
	}
	if v := got.views[0]; v.Reason != assistantwire.TodoReasonAgentRunning {
		t.Errorf("the working run's to-do: %+v", v)
	}
}

// The adapter hands the projection the pending cards of the open to-dos' active runs: a run that asks is asked by its
// card, whose id rides on the ask and whose kind says what it asks, and a card of a session no run of the to-do is on
// is no ask of its. Of two cards of one instant the same one is named on every read, so the same state read again is
// the same bytes and the list's ETag holds. A health conversation's question is open, as its push offers nothing to
// answer it with; once the cards are answered the run's ask is a question again until the session moves on.
func TestProjectionAsksByTheRunsCard(t *testing.T) {
	e := newTodoEnv(t, nil)
	began := time.Now().UTC().Add(-time.Minute)
	e.sessions("server", proto.Session{SessionID: "s1", Title: "Visa form", Status: proto.StatusBlocked,
		State: proto.StateNeedsYou, StateSince: began, UpdatedAt: began, PendingInteractions: 1,
		AttentionReason: "Wants to run a command"})
	todo := e.create("Fill in the visa form")
	e.must("PUT", "/api/v1/todos/"+todo.ID+"/agents/server/s1", "")
	cards := []proto.Interaction{
		{ID: "ix_other", MachineID: "server", SessionID: "s2", Kind: proto.IxQuestion, CreatedAt: began.Add(-time.Hour),
			ExpiresAt: began.Add(time.Hour), Questions: []proto.Question{{Question: "Which folder?",
				Options: []proto.QuestionOption{{Label: "Documents"}}}}},
		{ID: "ix_visa", MachineID: "server", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: began,
			ExpiresAt: began.Add(time.Hour)},
		{ID: "ix_visa_q", MachineID: "server", SessionID: "s1", Kind: proto.IxQuestion, CreatedAt: began,
			ExpiresAt: began.Add(time.Hour), Cwd: "/home/user/.persona/health", Questions: []proto.Question{{
				Question: "Which clinic?", Options: []proto.QuestionOption{{Label: "The one by the station"}}}}},
	}
	for _, c := range cards {
		pendCard(e.s, cardbooktest.Card{Ix: c})
	}

	runAsk := func(body []byte) assistantwire.OwnerAsk {
		t.Helper()
		var got struct{ Todos []listedTodo }
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		for _, r := range got.Todos {
			if r.ID == todo.ID && r.View != nil && len(r.View.Asks) == 1 {
				return r.View.Asks[0]
			}
		}
		t.Fatalf("no one ask on %s: %s", todo.ID, body)
		return assistantwire.OwnerAsk{}
	}
	body := e.must("GET", "/api/v1/todos", "").Body.Bytes()
	if a := runAsk(body); a.Kind != assistantwire.OwnerAskKindTool || a.Interaction != "ix_visa" ||
		a.Home != assistantwire.OwnerAskHomeRun || a.Risk != assistantwire.OwnerAskRiskOpen ||
		a.Lockscreen != assistantwire.OwnerAskLockscreenOpenOnly || a.Text != "Wants to run a command" {
		t.Fatalf("the run's ask %+v", a)
	}
	for range 8 { // the fleet's cards are a map: each read ranges over them in another order
		if again := e.must("GET", "/api/v1/todos", "").Body.Bytes(); !bytes.Equal(again, body) {
			t.Fatalf("unchanged state read again:\n%s\n%s", body, again)
		}
	}

	e.s.fleet.cards.TakeID("ix_visa")
	if a := runAsk(e.must("GET", "/api/v1/todos", "").Body.Bytes()); a.Kind != assistantwire.OwnerAskKindQuestion ||
		a.Interaction != "ix_visa_q" || a.Risk != assistantwire.OwnerAskRiskOpen ||
		a.Lockscreen != assistantwire.OwnerAskLockscreenOpenOnly {
		t.Fatalf("the run's ask by a health conversation's question %+v", a)
	}
	e.s.fleet.cards.TakeID("ix_visa_q")
	if a := runAsk(e.must("GET", "/api/v1/todos", "").Body.Bytes()); a.Kind != assistantwire.OwnerAskKindQuestion ||
		a.Interaction != "" || a.Risk != assistantwire.OwnerAskRiskOpen {
		t.Fatalf("the run's ask with its cards answered %+v", a)
	}
}

func TestDeliveryApprovalProjectsToNeedsYou(t *testing.T) {
	now := time.Now().UTC()
	task := listedTodo{Todo: Todo{
		ID: "todo_release", Title: "Release sample page", Origin: "main", PRURL: "https://github.com/example/app/pull/12",
		Delivery: &TodoDelivery{State: deliveryPR, Unblock: unblockUser, Gate: "Approve the release", At: now.Add(-time.Hour)},
		PRStatus: &TodoPRStatus{URL: "https://github.com/example/app/pull/12", State: "open", CheckedAt: now},
	}}
	project := func() assistantwire.TodoSummary { return projection.View(projectionFacts(task, nil, time.UTC), now) }
	if view := project(); view.Section != assistantwire.TodoListSectionNeedsYou || view.Line == nil ||
		view.Line.Args["text"] != "Approve the release" || len(view.Asks) != 0 {
		t.Fatalf("delivery approval view: %+v", view)
	}
	if old := triageTodo(task, nil, now, time.Time{}, time.UTC, false); old.Section != triageWaiting {
		t.Fatalf("legacy placement: %+v", old)
	}
	task.Delivery.Unblock = unblockOther
	if view := project(); view.Section == assistantwire.TodoListSectionNeedsYou {
		t.Fatalf("reviewer or CI wait needs the owner: %+v", view)
	}
	task.Delivery.Unblock, task.Todo.DoneAt = unblockUser, &now
	if view := project(); view.Phase != assistantwire.TodoPhaseDone {
		t.Fatalf("closed task returned to the owner: %+v", view)
	}
}

func TestProjectionWatchUsesCurrentParkAndLatestReview(t *testing.T) {
	at := time.Date(2026, 12, 2, 10, 0, 0, 123, time.UTC)
	current := &parkWatchObservation{CheckedAt: at.Add(time.Minute), Result: proto.RoutineCheckResult{ExitCode: 1, Summary: "Current check", Matched: true}, Failure: &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed, Message: "offline"}, Failures: 2}
	row := listedTodo{Todo: Todo{Supervision: &Supervision{State: reviewParked,
		Parked:  &Parked{WatchStopped: true, Until: at.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Wake: "Build completes", Watch: &parkWatch{Machine: "computer", Command: "check-build", Interval: 300, Timeout: 30, Trigger: "exit_code", Risk: "low"}}, WatchObservation: current},
		Reviews: []TaskReview{{At: at.Add(-time.Hour), Verdict: reviewParked, WatchObservation: &parkWatchObservation{Failure: &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed, Message: "stale"}}}, {At: at, Verdict: reviewParked}},
	}}}
	facts := projectionFacts(row, nil, time.UTC)
	wait := projection.Wait(facts, at.Add(time.Minute))
	if wait == nil {
		t.Fatal("missing parked wait")
	}
	watch := wait.Watch
	if watch == nil || !watch.Stopped || !watch.ParkAt.Equal(at) || watch.ExitCode != 0 || watch.IntervalS != 300 || watch.TimeoutS != 30 {
		t.Fatalf("watch identity/config lost: %+v", watch)
	}
	if watch.Observation == nil || watch.Observation.Failure == nil || watch.Observation.Failure.Message != "offline" || watch.Observation.Result.Summary != "Current check" || !watch.Observation.Result.Matched {
		t.Fatalf("current observation lost: %+v", watch.Observation)
	}
	current.Result.Summary = "Changed later"
	if watch.Observation.Result.Summary != "Current check" {
		t.Fatal("adapter retained mutable observation")
	}
}

// Compatibility contract between the server-side projection (todo/projection) and legacy consumers:
//   - Direction tree five-state placement (needs_you / review / stuck / working / planned) on shared facts
//   - Backward-compatible GET /api/v1/todos & GET /api/v1/todos/{id} JSON wire contract for unmodified iOS/Android clients
//
// See issue #14541.

func TestProjectionDirectionTreeFiveStateCompat(t *testing.T) {
	e := newTodoEventEnv(t, newMemBlockerQueueStore())
	mustDo(t, e.s.ensureTodosLoaded(context.Background()))
	setSettings(t, e.s, func(v *Settings) { v.Main = treeMain })
	e.title("conv_lead_a", "Example direction")
	e.leaders("conv_lead_a")
	e.syncLeaders()
	setTodosV2Enabled(t, e.s, false)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	old := ago(30 * time.Hour)
	recent := ago(10 * time.Minute)
	expired := ago(3 * time.Hour)

	e.f.setSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "s-ask", Title: "Ask run", Status: proto.StatusBlocked, State: proto.StateNeedsYou, StateSince: recent, UpdatedAt: recent, PendingInteractions: 1, Asks: "Which option?"},
		proto.Session{MachineID: "mac", SessionID: "s-held", Title: "Held run", Status: proto.StatusBlocked, State: proto.StateNeedsYou, StateSince: recent, UpdatedAt: recent, PendingInteractions: 1, Asks: "Need supervisor"},
		proto.Session{MachineID: "mac", SessionID: "s-run", Title: "Work run", Status: proto.StatusWorking, State: proto.StateWorking, StateSince: recent, UpdatedAt: recent, Activity: "writing tests"},
		proto.Session{MachineID: "mac", SessionID: "s-idle-recent", Title: "Idle recent", Status: proto.StatusIdle, State: proto.StateIdle, StateSince: recent, UpdatedAt: recent},
		proto.Session{MachineID: "mac", SessionID: "s-idle-old", Title: "Idle old", Status: proto.StatusIdle, State: proto.StateIdle, StateSince: old, UpdatedAt: old},
	)

	// Mark s-held's pending card as delegating (held by supervisor).
	pendCard(e.s, cardbooktest.Card{Ix: proto.Interaction{
		ID: "ix_compat_held", MachineID: "mac", SessionID: "s-held", Kind: proto.IxQuestion, ToolName: "AskUserQuestion", Delegating: true,
		CreatedAt: recent, ExpiresAt: now.Add(time.Hour),
	}})

	lead := func(fns ...func(*Todo)) func(*Todo) {
		return func(td *Todo) {
			td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
			td.DirectionID = "conv_lead_a"
			for _, fn := range fns {
				fn(td)
			}
		}
	}
	withAgent := func(machine, sid string) func(*Todo) {
		return func(td *Todo) {
			td.Agents = []TodoAgent{{MachineID: machine, SessionID: sid, Title: sid, LinkedAt: old}}
		}
	}

	idAgentAsk := e.task("Agent asks", lead(withAgent("mac", "s-ask")))
	idOwnerDecide := e.task("Owner decides", lead(withAgent("mac", "s-idle-recent"), func(td *Todo) {
		td.Supervision.State = reviewNeedsUser
		td.Supervision.Reviews = []TaskReview{{At: recent, Verdict: reviewNeedsUser, Reason: "Choose A or B"}}
	}))
	// The same choice needs the owner in To-dos throughout. Only a live briefing hold hides it in the tree.
	deadline := now.Add(24 * time.Hour)
	reversible := true
	options := []DecisionOption{{Label: "Option A", LeadsTo: "Fast"}, {Label: "Option B", LeadsTo: "Slow"}}
	decisions := map[string]*acceptance.Ask{}
	decision := func(title string, at time.Time, forBriefing bool) string {
		id := e.task(title, lead(withAgent("mac", "s-idle-recent"), func(td *Todo) {
			td.Supervision.State = reviewNeedsUser
			td.Supervision.Reviews = []TaskReview{{
				At: at, Verdict: reviewNeedsUser, Reason: "Pick later", Recommend: "Option A",
				Options: options, Deadline: &deadline, Reversible: &reversible,
			}}
		}))
		decisions[id] = &acceptance.Ask{
			Conclusion: true, Outcome: acceptance.OutcomeDecide, Reason: "Pick later", Recommend: "Option A", Options: options,
			AskedAt: at, Deadline: deadline, Reversible: true, ForBriefing: forBriefing,
		}
		return id
	}
	idOrdinary := decision("Ordinary decision", recent, false)
	idCanWait := decision("Held for briefing", recent, true)
	idAtSLA := decision("At the default SLA", ago(48*time.Hour), true)
	idSupHeld := e.task("Supervisor held ask", lead(withAgent("mac", "s-held")))
	idReview := e.task("Pending review", lead(withAgent("mac", "s-idle-recent"), func(td *Todo) {
		td.Supervision.State = reviewPending
		td.Supervision.PendingSince = &recent
	}))
	idReviewRunning := e.task("Pending review still working", lead(withAgent("mac", "s-run"), func(td *Todo) {
		td.Supervision.State = reviewPending
	}))
	idWorking := e.task("Working run", lead(withAgent("mac", "s-run")))
	idParkedActive := e.task("Parked recent", lead(withAgent("mac", "s-idle-recent"), func(td *Todo) {
		td.Supervision.State = reviewParked
		td.Supervision.Parked = &Parked{Reason: "Waiting on vendor", Until: now.Add(2 * time.Hour), WaitingOn: parkExternalEvent}
		td.Supervision.Reviews = []TaskReview{{At: recent, Verdict: reviewParked}}
	}))
	// Parked (expired until, idle > 2h) -> projection waiting/parked <-> tree stuck
	idParkedExpired := e.task("Parked expired stale", lead(withAgent("mac", "s-idle-old"), func(td *Todo) {
		td.CreatedAt, td.UpdatedAt = old, old
		td.Supervision.UpdatedAt = old
		td.Supervision.State = reviewParked
		td.Supervision.Parked = &Parked{Reason: "Waiting on vendor", Until: expired, WaitingOn: parkExternalEvent}
		td.Supervision.Reviews = []TaskReview{{At: old, Verdict: reviewParked}}
	}))
	idParkedWake := e.task("Parked real wake", lead(withAgent("mac", "s-run"), func(td *Todo) {
		td.Supervision.State = reviewParked
		td.Supervision.Parked = &Parked{Reason: "Waiting on vendor", Until: expired, WaitingOn: parkExternalEvent}
		td.Supervision.Reviews = []TaskReview{{At: old, Verdict: reviewParked}}
	}))
	// Delivery merged (not live, idle > 2h) -> projection todo/rest <-> tree stuck
	idMergedStale := e.task("Delivery merged stale", lead(withAgent("mac", "s-idle-old"), func(td *Todo) {
		td.CreatedAt, td.UpdatedAt = old, old
		td.Supervision.UpdatedAt = old
		td.Delivery = &TodoDelivery{State: deliveryMerged, At: expired}
	}))
	idLive := e.task("Delivery live", lead(withAgent("mac", "s-idle-recent"), func(td *Todo) {
		td.Delivery = &TodoDelivery{State: deliveryLive, At: recent}
	}))
	idPlanned := e.task("Planned not started", lead())
	idQueued := e.task("Queued for an execution slot", lead(func(td *Todo) { td.Origin = treeMain }))
	if err := e.s.savePlan(ctx, &TaskPlan{ID: "plan_queued", State: planStarted, Tasks: []PlanTask{{TodoID: idQueued, Queue: &TaskQueue{QueuedAt: recent}}}}); err != nil {
		t.Fatal(err)
	}
	idStalePR := e.task("Stale open PR", lead(withAgent("mac", "s-idle-old"), func(td *Todo) {
		td.CreatedAt, td.UpdatedAt = old, old
		td.Supervision.UpdatedAt = old
		td.PRURL = "https://github.com/example/app/pull/99"
		td.PRStatus = &TodoPRStatus{URL: td.PRURL, State: "open", CheckedAt: now}
	}))
	// Unreached machine with stale task -> projection todo/rest (no inactive mark) <-> tree working (not stuck)
	idUnreached := e.task("Unreached machine", lead(withAgent("gone", "s-x"), func(td *Todo) {
		td.CreatedAt, td.UpdatedAt = old, old
		td.Supervision.UpdatedAt = old
		td.PRURL = "https://github.com/example/app/pull/100"
	}))

	acceptancetest.PutAll(e.s.accept, decisions)

	listed, err := e.s.listedTodos(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	proj := e.s.todoProjectionOf(ctx, listed, now).byID()
	tree := e.s.directionTree(ctx, now)
	treeTasks := map[string]treeTask{}
	for _, tk := range tree.Directions[0].Tasks {
		treeTasks[tk.ID] = tk
	}

	cases := []struct {
		name        string
		id          string
		wantSection assistantwire.TodoListSection
		wantReason  assistantwire.TodoReason
		wantTree    string
	}{
		{"agent_ask", idAgentAsk, assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonAgentAsks, treeNeedsYou},
		{"owner_decide", idOwnerDecide, assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonOwnerDecides, treeNeedsYou},
		{"can_wait_ordinary", idOrdinary, assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonOwnerDecides, treeNeedsYou},
		{"can_wait", idCanWait, assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonCanWait, ""},
		{"can_wait_at_sla", idAtSLA, assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonOwnerDecides, treeNeedsYou},
		{"supervisor_held", idSupHeld, assistantwire.TodoListSectionWorking, assistantwire.TodoReasonPersonaWorking, treeWorking},
		{"pending_review", idReview, assistantwire.TodoListSectionWorking, assistantwire.TodoReasonPersonaWorking, treeReview},
		{"pending_review_running", idReviewRunning, assistantwire.TodoListSectionWorking, assistantwire.TodoReasonAgentRunning, treeWorking},
		{"working", idWorking, assistantwire.TodoListSectionWorking, assistantwire.TodoReasonAgentRunning, treeWorking},
		{"parked_active", idParkedActive, assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonParked, treeWaiting},
		{"parked_expired", idParkedExpired, assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonParked, treeWaiting},
		{"parked_real_wake", idParkedWake, assistantwire.TodoListSectionWorking, assistantwire.TodoReasonAgentRunning, treeWorking},
		{"delivery_merged_stale", idMergedStale, assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest, treeStuck},
		{"delivery_live", idLive, assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonFinishedUnseen, treeWorking},
		{"planned", idPlanned, assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest, treePlanned},
		{"queued", idQueued, assistantwire.TodoListSectionTodo, assistantwire.TodoReasonQueued, treePlanned},
		{"stale_pr_open", idStalePR, assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonPrOpen, treeStuck},
		{"unreached_machine", idUnreached, assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest, treeWorking},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, ok := proj[tc.id]
			if !ok {
				t.Fatalf("missing projection view for %s", tc.id)
			}
			if v.Section != tc.wantSection || v.Reason != tc.wantReason {
				t.Errorf("projection: got %s/%s, want %s/%s", v.Section, v.Reason, tc.wantSection, tc.wantReason)
			}
			got, present := treeTasks[tc.id]
			if present != (tc.wantTree != "") || got.State != tc.wantTree || (got.Reason == assistantwire.TodoReasonQueued) != (tc.wantReason == assistantwire.TodoReasonQueued) {
				t.Errorf("direction tree: got %q/%q, want %q with projection reason %q", got.State, got.Reason, tc.wantTree, tc.wantReason)
			}
		})
	}
	if !proj[idUnreached].Inactive.IsZero() {
		t.Errorf("unreached machine should not get inactive mark: %+v", proj[idUnreached])
	}
}

// TestTodosWireBackwardCompatibilityContract pins the exact JSON keys and types returned by GET /api/v1/todos and
// GET /api/v1/todos/{id} so unmodified iOS/Android clients continue to decode every legacy field alongside `view` and `counts`.
func TestTodosWireBackwardCompatibilityContract(t *testing.T) {
	e := newTodoEnv(t, nil)
	now := time.Now().UTC().Truncate(time.Second)
	seen := now.Add(-20 * time.Minute)
	restored := now.Add(-15 * time.Minute)
	asked := now.Add(-10 * time.Minute)
	doneAt := now.Add(-5 * time.Minute)

	e.sessions("server", proto.Session{
		SessionID: "s-wire", Title: "Wire run", Status: proto.StatusIdle, State: proto.StateIdle, StateSince: asked, UpdatedAt: asked,
	})

	openRow := e.create("Rich open task")
	e.must("PUT", "/api/v1/todos/"+openRow.ID+"/agents/server/s-wire", "")
	e.s.todos.mu.Lock()
	td := e.s.todos.todos[openRow.ID]
	td.Stage = "review"
	td.Delivery = &TodoDelivery{State: deliveryMerged, At: asked}
	td.SeenAt = &seen
	td.RestoredAt = &restored
	td.Supervision = &Supervision{
		Supervisor: "conv_main", State: reviewNeedsUser,
		Reviews: []TaskReview{{
			At: asked, Verdict: reviewNeedsUser, Reason: "Ship now?", Recommend: "Yes",
		}},
		UpdatedAt: asked,
	}
	e.s.todos.mu.Unlock()
	acceptancetest.Put(e.s.accept, openRow.ID, acceptance.Ask{
		Conclusion: true, Outcome: acceptance.OutcomeDecide, Reason: "Ship now?", Recommend: "Yes", AskedAt: asked,
	})

	doneRow := e.create("Completed task")
	e.s.todos.mu.Lock()
	e.s.todos.todos[doneRow.ID].DoneAt = &doneAt
	e.s.todos.todos[doneRow.ID].DoneBy = db.DoneByAuto
	e.s.todos.mu.Unlock()

	cancelRow := e.create("Cancelled task")
	e.s.todos.mu.Lock()
	e.s.todos.todos[cancelRow.ID].DoneAt = &doneAt
	e.s.todos.todos[cancelRow.ID].DoneBy = db.DoneByCancelled
	e.s.todos.todos[cancelRow.ID].CancelledAt = &doneAt
	e.s.todos.todos[cancelRow.ID].CancelledReason = "No longer needed"
	e.s.todos.mu.Unlock()

	rawBody := e.must("GET", "/api/v1/todos", "").Body.Bytes()
	var listPayload map[string]any
	if err := json.Unmarshal(rawBody, &listPayload); err != nil {
		t.Fatalf("decode GET /api/v1/todos: %v", err)
	}

	// Top-level counts contract
	counts, ok := listPayload["counts"].(map[string]any)
	if !ok {
		t.Fatalf("missing or non-object top-level counts: %T", listPayload["counts"])
	}
	for _, k := range []string{"open", "needs_you", "in_progress"} {
		if _, ok := counts[k].(float64); !ok {
			t.Errorf("counts.%s: got %T, want number", k, counts[k])
		}
	}
	if _, ok := counts["sections"].(map[string]any); !ok {
		t.Errorf("counts.sections: got %T, want object", counts["sections"])
	}

	todosRaw, ok := listPayload["todos"].([]any)
	if !ok || len(todosRaw) != 3 {
		t.Fatalf("todos array: len=%d, ok=%v", len(todosRaw), ok)
	}
	byID := map[string]map[string]any{}
	for _, item := range todosRaw {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("todo row is %T, want object", item)
		}
		id, _ := m["id"].(string)
		byID[id] = m
	}

	assertString := func(t *testing.T, obj map[string]any, key string) {
		t.Helper()
		v, ok := obj[key].(string)
		if !ok || v == "" {
			t.Errorf("key %q: got %#v, want non-empty string", key, obj[key])
		}
	}
	assertRFC3339 := func(t *testing.T, obj map[string]any, key string) {
		t.Helper()
		v, ok := obj[key].(string)
		if !ok {
			t.Errorf("key %q: got %T, want RFC3339 string", key, obj[key])
			return
		}
		if _, err := time.Parse(time.RFC3339Nano, v); err != nil {
			t.Errorf("key %q=%q: invalid RFC3339: %v", key, v, err)
		}
	}

	// Open rich row: done_at=null, stage, delivery, supervision, agents, ask/asked_at, seen_at, restored_at, view
	openObj := byID[openRow.ID]
	if v, exists := openObj["done_at"]; !exists || v != nil {
		t.Errorf("open row done_at: exists=%v val=%#v, want explicit null", exists, v)
	}
	assertString(t, openObj, "stage")
	assertRFC3339(t, openObj, "seen_at")
	assertRFC3339(t, openObj, "restored_at")

	delivery, ok := openObj["delivery"].(map[string]any)
	if !ok {
		t.Fatalf("open row delivery: got %T, want object", openObj["delivery"])
	}
	assertString(t, delivery, "state")
	assertRFC3339(t, delivery, "at")

	supervision, ok := openObj["supervision"].(map[string]any)
	if !ok {
		t.Fatalf("open row supervision: got %T, want object", openObj["supervision"])
	}
	assertString(t, supervision, "supervisor")
	assertString(t, supervision, "state")
	if _, ok := supervision["reviews"].([]any); !ok {
		t.Errorf("supervision.reviews: got %T, want array", supervision["reviews"])
	}

	agents, ok := openObj["agents"].([]any)
	if !ok || len(agents) != 1 {
		t.Fatalf("open row agents: got %#v, want 1-element array", openObj["agents"])
	}
	agent0, _ := agents[0].(map[string]any)
	assertString(t, agent0, "machine_id")
	assertString(t, agent0, "session_id")

	ask, ok := openObj["ask"].(map[string]any)
	if !ok {
		t.Fatalf("open row ask: got %T, want object", openObj["ask"])
	}
	assertString(t, ask, "outcome")
	assertString(t, ask, "verdict")
	assertRFC3339(t, ask, "asked_at")
	assertString(t, ask, "risk")

	viewObj, ok := openObj["view"].(map[string]any)
	if !ok {
		t.Fatalf("open row view: got %T, want object", openObj["view"])
	}
	assertString(t, viewObj, "phase")
	assertString(t, viewObj, "section")
	assertString(t, viewObj, "reason")
	if _, ok := viewObj["rank"].(float64); !ok {
		t.Errorf("view.rank: got %T, want number", viewObj["rank"])
	}

	// Done row: done_at + done_by
	doneObj := byID[doneRow.ID]
	assertRFC3339(t, doneObj, "done_at")
	assertString(t, doneObj, "done_by")

	// Cancelled row: done_at + done_by + cancelled_at + cancelled_reason
	cancelObj := byID[cancelRow.ID]
	assertRFC3339(t, cancelObj, "done_at")
	assertString(t, cancelObj, "done_by")
	assertRFC3339(t, cancelObj, "cancelled_at")
	assertString(t, cancelObj, "cancelled_reason")

	// Single-item endpoint carries the exact same wire keys
	var singlePayload map[string]any
	if err := json.Unmarshal(e.must("GET", "/api/v1/todos/"+openRow.ID, "").Body.Bytes(), &singlePayload); err != nil {
		t.Fatalf("decode GET /api/v1/todos/{id}: %v", err)
	}
	singleTodo, ok := singlePayload["todo"].(map[string]any)
	if !ok {
		t.Fatalf("GET /api/v1/todos/{id} missing todo object: %T", singlePayload["todo"])
	}
	for _, key := range []string{"done_at", "stage", "delivery", "supervision", "agents", "ask", "seen_at", "restored_at", "view"} {
		if _, exists := singleTodo[key]; !exists {
			t.Errorf("GET /api/v1/todos/{id} missing backward-compat key %q", key)
		}
	}
}
