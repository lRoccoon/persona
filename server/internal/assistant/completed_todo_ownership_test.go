package assistant

import (
	"context"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCompletedTodoOwnershipDoesNotBecomeActiveWork(t *testing.T) {
	e := newTodoEnv(t, nil)
	now, older := time.Now(), time.Now().Add(-8*24*time.Hour)
	putTodo(e.s, Todo{ID: "old", Title: "Earlier task", DoneAt: &older,
		Agents: []TodoAgent{{MachineID: "box", SessionID: "history"}}})
	putTodo(e.s, Todo{ID: "done", Title: "Completed task", DoneAt: &now, Origin: "conv1", Quiet: true,
		Agents: []TodoAgent{
			{MachineID: "box", SessionID: "history", ReleasedAt: &now},
			{MachineID: "box", SessionID: "dismissed", DismissedAt: &now},
			{MachineID: "box", SessionID: "reused"},
		}})
	putTodo(e.s, Todo{ID: "open", Title: "Current task",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "reused"}}})
	putTodo(e.s, Todo{ID: "cancelled", Title: "Cancelled task", DoneAt: &now, DoneBy: db.DoneByCancelled,
		Agents: []TodoAgent{{MachineID: "box", SessionID: "cancelled-history"}}})
	report := e.s.todoReport(context.Background())
	if len(report.Links) != 1 || report.Links[0].TodoID != "open" {
		t.Fatalf("completed work entered active links: %+v", report.Links)
	}
	if len(report.Completed) != 2 ||
		report.Completed[0].TodoID != "cancelled" || report.Completed[0].SessionID != "cancelled-history" ||
		!report.Completed[0].Cancelled || report.Completed[0].Task ||
		report.Completed[1].TodoID != "done" || report.Completed[1].SessionID != "history" ||
		report.Completed[1].Cancelled || !report.Completed[1].Task { // a conversation opened it: hide_dispatched_agents asks (#40716)
		t.Fatalf("completed ownership: %+v", report.Completed)
	}
	if _, ok := e.s.openTodoOfAgent("box", "history"); ok {
		t.Fatal("display-only ownership became supervised work")
	}
	if len(report.Quiet) != 1 || report.Quiet[0].SessionID != "history" {
		t.Fatalf("the existing quiet grace period changed: %+v", report.Quiet)
	}
}

// Every writer of a to-do's links or lifecycle shows in the kept cutoffs, also for one closed long ago.
func TestCutoffsFollowWritersOfALongClosedTodo(t *testing.T) {
	s, ctx, old := newFleetTestNoStore(t).s, context.Background(), time.Now().Add(-30*24*time.Hour)
	agents := []TodoAgent{{MachineID: "mac", SessionID: "a"}, {MachineID: "mac", SessionID: "b"}, {MachineID: "mac", SessionID: "c"},
		{MachineID: "mac", SessionID: "d", Source: "space", Via: spaceKey("mac", "/sp")}}
	putTodo(s, Todo{ID: "open"})
	putTodo(s, Todo{ID: "old", DoneAt: &old, Spaces: []TodoSpace{{MachineID: "mac", Space: "/sp"}}, Agents: agents})
	before := s.supersededCutoffs()
	for i, write := range []func(){
		func() { _ = s.linkTodoAgent(ctx, "open", "mac", "a", "", "", "") },
		func() { _ = s.linkReviewer(ctx, "old", "mac", "r", "", "", "") },
		func() { _ = s.releaseRoleStageAgent(ctx, "old", agents[1]) },
		func() { s.rollbackResumeTodo(ctx, "old", "mac", "c") },
		func() { _, _ = s.linkTodoSpace(ctx, "open", "mac", "/sp") },
		func() { s.applyTodoRow(ctx, "old", db.TodoRow{ID: "old"}, nil) },
		func() { s.applyTodoRow(ctx, "old", db.TodoRow{ID: "old", DoneAt: &old}, nil) },
		func() { _ = s.removeTodo(ctx, "old") },
	} {
		write()
		kept := s.supersededCutoffs()
		s.todos.touched() // the next read walks the whole book
		if whole := s.supersededCutoffs(); maps.Equal(before, kept) || !maps.Equal(kept, whole) {
			t.Errorf("write %d: before %v, kept %v, whole book %v", i, before, kept, whole)
		}
		before = kept
	}
}

func TestCompletedTodoOwnershipDecoratesAndClearsWithoutTaskSignals(t *testing.T) {
	ft := newFleetTestNoStore(t)
	ft.d.setSessions("mac", []proto.Session{{SessionID: "history"}, {SessionID: "active"}})
	report := &TodoReport{
		Links: []TodoLink{{MachineID: "mac", SessionID: "active", TodoID: "current", Title: "Current task", Task: true}},
		Completed: []TodoLink{
			{MachineID: "mac", SessionID: "history", TodoID: "done", Title: "Completed task", Task: true},
			{MachineID: "mac", SessionID: "active", TodoID: "old", Title: "Older task"},
		},
	}
	before := len(ft.toldOf(assistantwire.EventFleetSessions))
	ft.s.fleetTakeSnapshot(Snapshot{Todos: report})
	closed, active := listed(t, ft.s, "mac", "history"), listed(t, ft.s, "mac", "active")
	if closed.Todo != nil || closed.CompletedTodo() == nil || closed.CompletedTodo().ID != "done" || closed.Quiet {
		t.Fatalf("completed ownership changed active/quiet state: %+v", closed)
	}
	if active.Todo == nil || active.Todo.ID != "current" || active.CompletedTodo() != nil {
		t.Fatalf("history displaced current work: %+v", active)
	}
	if got := ft.s.withTask(proto.Interaction{MachineID: "mac", SessionID: "history"}).TaskTitle; got != "" {
		t.Fatalf("completed ownership named a supervised task: %q", got)
	}
	ft.s.fleetTakeSnapshot(Snapshot{Todos: &TodoReport{}})
	if got := listed(t, ft.s, "mac", "history"); got.CompletedTodo() != nil {
		t.Fatalf("a withdrawn association remained on the session: %+v", got.CompletedTodo())
	}
	if len(ft.toldOf(assistantwire.EventFleetSessions)) < before+2 {
		t.Fatal("changing completed ownership did not refresh the session list")
	}
}

// TestAgentsListNeedsYouSupersessionWiring guards the root wiring of the
// fleetstate supersession rule through the real Service: the visible cards, the
// decorated row and the agents_needs_you count must agree. It is the committed
// counterpart of the independent acceptance counterexamples.
func TestAgentsListNeedsYouSupersessionWiring(t *testing.T) {
	now := time.Now().UTC()
	oldCard := now.Add(-time.Hour)
	freshCard := now.Add(-time.Minute)
	closedAt := now.Add(-2 * time.Hour)
	type setup struct {
		id       string
		status   string
		updated  time.Time
		cardAt   time.Time
		cardKind string
		todo     Todo
	}
	cases := []struct {
		name string
		set  setup
		want bool // true: the wait stays; false: it is superseded
	}{
		{"closed", setup{"s", proto.StatusDone, oldCard, oldCard, proto.IxPermission,
			Todo{ID: "t", DoneAt: &now, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}}, false},
		{"cancelled", setup{"s", proto.StatusDone, oldCard, oldCard, proto.IxQuestion,
			Todo{ID: "t", DoneAt: &now, DoneBy: db.DoneByCancelled, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}}, false},
		{"reassigned", setup{"old", proto.StatusDone, oldCard, oldCard, proto.IxPermission,
			Todo{ID: "t", Agents: []TodoAgent{{MachineID: "mac", SessionID: "old", ReleasedAt: &now}, {MachineID: "mac", SessionID: "new"}}}}, false},
		{"still working", setup{"s", proto.StatusWorking, freshCard, freshCard, proto.IxPermission,
			Todo{ID: "t", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}}, true},
		{"fresh wait after close", setup{"s", proto.StatusWorking, freshCard, freshCard, proto.IxPermission,
			Todo{ID: "t", DoneAt: &closedAt, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s", LinkedAt: closedAt.Add(-time.Hour)}}}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			s := tc.set
			ft.d.setSessions("mac", []proto.Session{{SessionID: s.id, Cwd: "/home/u/project", Status: s.status, UpdatedAt: s.updated}})
			pendCard(ft.s, cardbooktest.Card{Told: true, Ix: proto.Interaction{ID: "ix-" + s.id, MachineID: "mac", SessionID: s.id,
				Kind: s.cardKind, ToolName: "Bash", Summary: "npm test", CreatedAt: s.cardAt}})
			putTodo(ft.s, s.todo)

			cards, _ := ft.s.visiblePendingCards()
			cardVisible := false
			for _, ix := range cards {
				if ix.SessionID == s.id {
					cardVisible = true
				}
			}
			row := listed(t, ft.s, "mac", s.id)
			var round fleetlive.FleetRound
			agents, ixs, told := ft.s.fleetLive().FleetInputsForRound(nil, nil)
			_, view := round.LinkAndCounts(i18n.Default, agents, ixs, told, nil, opt.None[assistantwire.TodoCounts]())
			n := 0
			if view.Counts.AgentsNeedsYou != nil {
				n = view.Counts.AgentsNeedsYou.N
			}
			if tc.want {
				if !cardVisible || row.PendingInteractions < 1 || row.State != proto.StateNeedsYou || n < 1 {
					t.Fatalf("live wait hidden: card=%v pending=%d state=%q count=%d", cardVisible, row.PendingInteractions, row.State, n)
				}
				return
			}
			if cardVisible || row.PendingInteractions != 0 || row.State == proto.StateNeedsYou || n != 0 {
				t.Fatalf("stale wait stayed: card=%v pending=%d state=%q count=%d", cardVisible, row.PendingInteractions, row.State, n)
			}
		})
	}
}

// waitWorld decorates mac/s on a done todo with sess, triage work, cards and a settled close turn.
func waitWorld(t *testing.T, todo Todo, sess proto.Session, settled time.Time, work *proto.WorkState, cards ...cardbooktest.Card) (*fleetTest, proto.Session, []proto.Interaction) {
	t.Helper()
	ft := newFleetTestNoStore(t)
	ft.s.fleet.rep.mu.Lock()
	ft.s.fleet.rep.workOn = true
	if work != nil {
		ft.s.fleet.rep.work = map[[2]string]proto.WorkState{{"mac", "s"}: *work}
	}
	ft.s.fleet.rep.mu.Unlock()
	ft.d.setSessions("mac", []proto.Session{sess})
	putTodo(ft.s, todo)
	if todo.DoneAt != nil && !settled.IsZero() {
		ft.s.putWork(context.Background(), db.SessionWork{MachineID: "mac", SessionID: "s", SettledTurnAt: settled})
	}
	for _, c := range cards {
		pendCard(ft.s, c)
	}
	r := listed(t, ft.s, "mac", "s")
	visible, _ := ft.s.visiblePendingCards()
	return ft, r, visible
}

func waitCard(kind string, at time.Time) cardbooktest.Card {
	return cardbooktest.Card{Told: true, ReceivedAt: at, Ix: proto.Interaction{ID: kind, MachineID: "mac", SessionID: "s", Kind: kind, CreatedAt: at}}
}

// TestAgentsListStaleTurnAsksAndReminder: a superseded turn drops old Asks/Work/cards/reminders; fresh turns, open tasks and orphans stay; reassigned/dismissed hide only the old card.
func TestAgentsListStaleTurnAsksAndReminder(t *testing.T) {
	now := time.Now().UTC()
	cut, old, fresh := now.Add(-2*time.Hour), now.Add(-3*time.Hour), now.Add(-time.Minute)
	closed := Todo{ID: "t", DoneAt: &cut, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}
	asks := proto.Session{SessionID: "s", Cwd: "/c", Status: proto.StatusIdle, UpdatedAt: old, AsksRead: true, Asks: "?", LastText: "?"}
	fsess := func(at time.Time) proto.Session { x := asks; x.UpdatedAt = at; return x }
	plain := func(at time.Time) proto.Session { x := fsess(at); x.Asks, x.LastText = "", ""; return x }
	blocked := func(at time.Time) proto.Session { x := plain(at); x.Status = proto.StatusBlocked; return x }
	work := func(at time.Time) *proto.WorkState {
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, TurnAt: at}
	}
	qOld, qFresh := []cardbooktest.Card{waitCard(proto.IxQuestion, old)}, []cardbooktest.Card{waitCard(proto.IxQuestion, fresh)}
	pOld, pFresh := []cardbooktest.Card{waitCard(proto.IxPermission, old)}, []cardbooktest.Card{waitCard(proto.IxPermission, fresh)}
	both := []cardbooktest.Card{waitCard(proto.IxPermission, old), waitCard(proto.IxQuestion, fresh)}
	for _, c := range []struct {
		name, vis  string
		todo       Todo
		sess       proto.Session
		work       *proto.WorkState
		cards      []cardbooktest.Card
		keep, wait bool
	}{
		{"asks", "", closed, asks, nil, nil, false, false},
		{"card+asks", "", closed, asks, nil, qOld, false, false},
		{"stale question", "", closed, plain(old), nil, qOld, false, false},
		{"stale permission", "", closed, plain(old), nil, pOld, false, false},
		{"stale blocked terminal", "", closed, blocked(old), nil, nil, false, false},
		{"stale work", "", closed, asks, work(old), nil, false, false},
		{"fresh card", "question ", closed, fsess(fresh), nil, qFresh, true, false},
		{"fresh question", "question ", closed, plain(fresh), nil, qFresh, true, false},
		{"fresh permission", "permission ", closed, plain(fresh), nil, pFresh, true, false},
		{"fresh blocked terminal", "", closed, blocked(fresh), nil, nil, true, false},
		{"fresh work", "", closed, fsess(fresh), work(fresh), nil, true, false},
		{"open", "", Todo{ID: "o", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}, asks, nil, nil, true, false},
		{"orphan", "", Todo{ID: "r", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s", ReleasedAt: &cut}}}, asks, nil, nil, true, false},
		{"reassigned", "question ", Todo{ID: "t", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s", ReleasedAt: &cut}, {MachineID: "mac", SessionID: "new", LinkedAt: cut}}}, plain(fresh), nil, both, true, true},
		{"dismissed", "question ", Todo{ID: "t", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s", DismissedAt: &cut}, {MachineID: "mac", SessionID: "new", LinkedAt: cut}}}, plain(fresh), nil, both, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ft, r, visible := waitWorld(t, c.todo, c.sess, old, c.work, c.cards...)
			ids := ""
			for _, ix := range visible {
				if ix.SessionID == "s" {
					ids += ix.ID + " "
				}
			}
			got := r.State == proto.StateNeedsYou || r.AwaitsReply || r.Work != nil && r.Work.On == proto.WaitUser
			if got != c.keep || c.keep && (ids != c.vis || c.vis != "" && (r.State != proto.StateNeedsYou || r.PendingInteractions != 1) || c.wait && (r.Work == nil || r.Work.On != proto.WaitUser || r.State != proto.StateNeedsYou)) ||
				!c.keep && (r.AwaitsReply || r.Work != nil || r.PendingInteractions != 0 || ids != "" || len(fleetstate.AwaitingReplyRows([]proto.Session{r})) != 0 || ft.s.replyWaits("mac", r, now)) {
				t.Fatalf("keep=%v got=%v state=%q pending=%d visible=%q awaits=%v work=%+v", c.keep, got, r.State, r.PendingInteractions, ids, r.AwaitsReply, r.Work)
			}
		})
	}
	// Primed replyTick: warm with a recent look, age it and tick again; old settled question -> 0, a real post-close question -> 1.
	for _, name := range []string{"stale", "fresh"} {
		t.Run("replyTick/"+name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ft := newFleetTest(t)
				endFleetQueue(t, ft.s)
				sess, want := asks, 0
				if name == "fresh" {
					sess, want = plain(now.Add(-45*time.Minute)), 1
					sess.Asks, sess.LastText = "新问题", "新问题"
				} else {
					putTodo(ft.s, closed)
					ft.s.putWork(context.Background(), db.SessionWork{MachineID: "mac", SessionID: "s", SettledTurnAt: old})
					pendCard(ft.s, waitCard(proto.IxQuestion, old))
				}
				ft.sessions("mac", sess)
				ft.s.markSeen(context.Background(), "mac", "s")
				setSeen := func(ago time.Duration) {
					ft.s.fleet.mu.Lock()
					ft.s.fleet.seen[[2]string{"mac", "s"}] = now.Add(-ago)
					ft.s.fleet.mu.Unlock()
				}
				setSeen(time.Minute)
				ft.s.replyTick(now, replyAfter)
				_ = ft.pushesOf(assistantwire.NotifyReply, 1, 50*time.Millisecond)
				setSeen(40 * time.Minute)
				ft.s.replyTick(now, replyAfter)
				if got := ft.pushesOf(assistantwire.NotifyReply, 1, time.Second); len(got) != want {
					t.Fatalf("%s push=%d want %d", name, len(got), want)
				}
			})
		})
	}
}

// TestAgentsListSettledTurnUserStoppedKeepsIdentity: real close, then real UserStopped on a new turn keeps identity and the new wait.
func TestAgentsListSettledTurnUserStoppedKeepsIdentity(t *testing.T) {
	now := time.Now().UTC()
	closeAt, oldTurn, newTurn := now.Add(-time.Minute), now.Add(-time.Hour), now.Add(-10*time.Second)
	ft := newFleetTestNoStore(t)
	set := func(at time.Time, ask string) {
		ft.d.setSessions("mac", []proto.Session{{SessionID: "s", Cwd: "/c", Status: proto.StatusIdle, UpdatedAt: at, AsksRead: true, Asks: ask, LastText: ask}})
	}
	set(oldTurn, "旧问题")
	putTodo(ft.s, Todo{ID: "t", Title: "T", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}})
	if _, ok := ft.s.applyTodoRow(context.Background(), "t", db.TodoRow{ID: "t", Title: "T", DoneAt: &closeAt, UpdatedAt: closeAt}, nil); !ok {
		t.Fatal("close refused")
	}
	if e, _ := ft.s.workEntry([2]string{"mac", "s"}); !e.SettledTurnAt.Equal(oldTurn.UTC()) || listed(t, ft.s, "mac", "s").AwaitsReply {
		t.Fatalf("close identity %v want %v or old waits stayed", e.SettledTurnAt, oldTurn)
	}
	set(newTurn, "新问题")
	ft.s.UserStopped(context.Background(), SessionRef{MachineID: "mac", SessionID: "s"})
	if e, _ := ft.s.workEntry([2]string{"mac", "s"}); !e.SettledTurnAt.Equal(oldTurn.UTC()) || !listed(t, ft.s, "mac", "s").AwaitsReply {
		t.Fatalf("UserStopped rewrote identity %v or dropped new wait", e.SettledTurnAt)
	}
}
