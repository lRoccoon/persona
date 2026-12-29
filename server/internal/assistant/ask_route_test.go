//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A worker's question goes to its leader, not the user: no push, the card shown as delegating, the main
// conversation not told.
func TestAskGoesToTheLeaderFirst(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	e.raise(askQuestion("ix1", "worker-1"))
	n := e.noticeWith("lead1", "interaction_id=ix1")
	for _, want := range []string{"signal=ask", "先交给你处理，用户还没收到", "用哪个分支？", "machine=Mac", "session_id=worker-1"} {
		if !strings.Contains(n, want) {
			t.Errorf("the leader's message lacks %q:\n%s", want, n)
		}
	}
	e.settle()
	if got := e.pushesOf("ix1"); got != 0 {
		t.Fatalf("the user was pushed %d times", got)
	}
	if !e.lastShown("ix1").Delegating {
		t.Fatal("the card is not shown as delegating")
	}
	e.s.chans.mu.Lock()
	carded := e.s.chans.mem.Announced("ix1")
	e.s.chans.mu.Unlock()
	if carded {
		t.Fatal("the Feishu bot and the channels were given the card")
	}
	if got := e.f.noticesTo("conv1"); len(got) != 0 {
		t.Fatalf("the main conversation was told: %q", got)
	}
}

// The leader's answer becomes the task decision and carries its own receipt.
func TestLeaderAnswersAnAsk(t *testing.T) {
	database := todoTestDB(t)
	e := newRouteEnv(t, database, true)
	got := e.raise(askQuestion("ix1", "worker-1"))
	e.noticeWith("lead1", "interaction_id=ix1")
	if _, err := runJSON(t, e.s, "conv2", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
		"interaction_id": "ix1", "answers": map[string]any{"用哪个分支？": "main"}}); err != nil {
		t.Fatalf("another conversation may still answer a question as before: %v", err)
	}
	if res := answerOf(t, got); res.Answers["用哪个分支？"] != "main" || res.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("the agent got %+v", res)
	}
	if list, _ := database.ListTodoDecisions(context.Background(), e.todo.ID, false); len(list) != 0 {
		t.Fatalf("an answer off the ladder became a decision: %+v", list)
	}
	question := askQuestion("ix2", "worker-1")
	question.CanAttachReceipt = true
	got = e.raise(question)
	e.noticeWith("lead1", "interaction_id=ix2")
	e.watchAttribution("ix2", nil, 0)
	res, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
		"interaction_id": "ix2", "answers": map[string]any{"用哪个分支？": "feat/x"}, "reason": "任务就在 feat/x 上"})
	if err != nil || !strings.Contains(res, "feat/x") || !strings.Contains(res, "attribution was sent to the Agent runtime") {
		t.Fatalf("the leader's answer: %s %v", res, err)
	}
	if r := answerOf(t, got); !r.AttachReceipt || r.Answers["用哪个分支？"] != "feat/x" || r.Reason != "任务就在 feat/x 上" || !strings.Contains(r.ReceiptMessage, "用户本人") {
		t.Fatalf("the agent got %+v", r)
	}
	var list []db.TodoDecisionRow
	waitFor(t, "the decision", func() bool {
		list, _ = database.ListTodoDecisions(context.Background(), e.todo.ID, false)
		return len(list) == 1
	})
	d := list[0]
	if d.Question != "用哪个分支？" || d.Choice != "feat/x" || d.Source != db.DecisionAgent || d.SourceSession != "lead1" ||
		d.SourceMessage != "ix2" || d.Reason != "任务就在 feat/x 上" {
		t.Fatalf("decision = %+v", d)
	}
	e.settle()
	e.s.askTick(time.Now().Add(24 * time.Hour)) // answered and claimed cards never ring on a later routing pass
	if n := e.pushesOf("ix1", "ix2"); n != 0 {
		t.Fatalf("the user was pushed %d times", n)
	}
}

func TestQueuedMainAskFreshness(t *testing.T) {
	for _, state := range []string{"pending", "answered", "closed", "owner-facing"} {
		t.Run(state, func(t *testing.T) {
			e := newRouteEnv(t, nil, false)
			e.s.stopSuperviseTimers()
			ix := askQuestion("queued-card", "worker-1")
			answer := e.raise(ix)
			waitFor(t, "card held by Main", func() bool { return len(e.s.heldAsks(e.todo.ID, "conv1")) == 1 })
			g := superviseSignal{Todo: e.todo.ID, Kind: sigAsk, Key: ix.ID + "@0", To: "conv1", Cards: e.s.heldAsks(e.todo.ID, "conv1")}
			if state == "owner-facing" {
				g.Kind, g.Key = sigEscalated, "ask@"+ix.ID
			}
			msg := digestRelayMsg([]superviseSignal{g}, time.Now())
			failSupervisionIf(t, e.s.queueRelay("conv1", msg) != 1, "ask did not enter the queue")
			switch state {
			case "answered":
				mustDo(t, e.s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "main"}}))
				answerOf(t, answer)
			case "closed":
				closeTodo(t, e.s, e.todo.ID)
			}
			drainQueuedDigest(t, e.s, e.f)
			got := e.f.noticesTo("conv1")
			if state == "pending" && (len(got) != 1 || !strings.Contains(got[0], "interaction_id="+ix.ID)) {
				t.Fatalf("pending ask delivery: %q", got)
			}
			failSupervisionIf(t, state != "pending" && len(got) != 0, "%s card woke Main: %q", state, got)
			failSupervisionIf(t, e.s.queuedFor("conv1") != 0, "completed relay still queued")
		})
	}
}

// The leader cannot allow a tool that acts in the user's name; it escalates: the user gets one push with its reason and
// recommendation, Main stays quiet, and the user's approval goes to the agent and is kept as
// the task's decision.
func TestLeaderEscalatesAnApproval(t *testing.T) {
	database := todoTestDB(t)
	e := newRouteEnv(t, database, true)
	ix := askPermission("ix1", "worker-1")
	ix.Kind, ix.ToolName, ix.ToolInput, ix.Plan = proto.IxPlan, "ExitPlanMode", nil, "Delete the old user records."
	got := e.raise(ix)
	n := e.noticeWith("lead1", "interaction_id=ix1")
	if !strings.Contains(n, "session_id=worker-1") || !strings.Contains(n, "Delete the old user records.") {
		t.Fatalf("the leader's message:\n%s", n)
	}
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
		"interaction_id": "ix1", "allow": true}); err == nil || !strings.Contains(err.Error(), "only the user") || !strings.Contains(err.Error(), "ask_escalate") {
		t.Fatalf("the leader allowed a comment in the user's name: %v", err)
	}
	if _, err := runJSON(t, e.s, "conv2", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "recommend": "proceed", "todo_id": e.todo.ID, "reason": "x"}); err == nil {
		t.Fatal("a conversation not supervising the task escalated its cards")
	}
	res, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": e.todo.ID,
		"reason": "要以你的名义在 PR 上评论", "recommend": "允许"})
	if err != nil || !strings.Contains(res, "1 card(s)") {
		t.Fatalf("escalate: %s %v", res, err)
	}
	waitFor(t, "the push", func() bool { return e.pushesOf("ix1") == 1 })
	shown := e.lastShown("ix1")
	if shown.Delegating || shown.Delegate == nil || shown.Delegate.Reason != "要以你的名义在 PR 上评论" || shown.Delegate.Recommend != "允许" {
		t.Fatalf("the user's card: %+v %+v", shown, shown.Delegate)
	}
	e.settle()
	failSupervisionIf(t, len(e.f.noticesTo("conv1")) != 0, "owner-facing card woke Main")
	if _, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "recommend": "proceed", "todo_id": e.todo.ID, "reason": "again"}); err == nil {
		t.Fatal("escalated again what the user was told of")
	}
	yes := true
	mustDo(t, e.s.resolve("ix1", proto.Resolution{Approve: &yes}))
	if r := answerOf(t, got); r.Approve == nil || !*r.Approve {
		t.Fatalf("the agent got %+v", r)
	}
	var list []db.TodoDecisionRow
	waitFor(t, "the decision", func() bool {
		list, _ = database.ListTodoDecisions(context.Background(), e.todo.ID, false)
		return len(list) == 1
	})
	if d := list[0]; d.Source != db.DecisionCard || d.SourceMessage != "ix1" || d.SourceSession != "worker-1" || d.Question == "" || d.Choice == "" {
		t.Fatalf("decision = %+v", d)
	}
	e.settle()
	if n := e.pushesOf("ix1"); n != 1 {
		t.Fatalf("pushed %d times", n)
	}
}

// Two cards of one task, from two of its agents, are one entry for the leader and one push for the user.
func TestAsksOfOneTaskRingAsOne(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	e.raise(askQuestion("ix1", "worker-1"))
	e.raise(askPermission("ix2", "worker-2"))
	n := e.noticeWith("lead1", "interaction_id=ix2")
	if !strings.Contains(n, "interaction_id=ix1") || strings.Count(n, "任务「修登录崩溃」") != 1 {
		t.Fatalf("not one entry with both cards:\n%s", n)
	}
	if _, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "recommend": "proceed", "todo_id": e.todo.ID, "reason": "两件事要你定"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the push", func() bool { return e.pushesOf("ix1", "ix2") == 1 })
	e.settle()
	if n := e.pushesOf("ix1", "ix2"); n != 1 {
		t.Fatalf("%d pushes for one escalation", n)
	}
	for _, id := range []string{"ix1", "ix2"} {
		if ix := e.lastShown(id); ix.Delegating || ix.Delegate == nil {
			t.Fatalf("%s not handed to the user: %+v", id, ix)
		}
	}
}

// statementWork is a closeout that only states its wait on the user: no question mark, only the canned options (#34975).
func statementWork() *proto.WorkState {
	return closeoutWork(proto.Closeout{Status: proto.CloseoutBlocked, Unblock: unblockUser, Waiting: "等你选一种方式提供数据：扫码登录或只读查询"}, nil, "zh-Hans")
}

// managerWorkCard is the manager's card for w on session's turn, as actOn opens it.
func managerWorkCard(w *proto.WorkState, id, session string) proto.Interaction {
	w.TurnAt = time.Now()
	return workCard("mac", proto.Session{SessionID: session}, *w, id)
}

// The same statement again after its supervisor had it (and answered it) goes to the user as an escalation: pushed, or
// in a quiet task in the app only, and neither the card nor the needs-you watch tells the supervisor again.
func TestRepeatedStatementWorkCardGoesToTheUser(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		e := newRouteEnv(t, nil, true)
		session, to := "worker-1", "lead1"
		if quiet {
			session, to = "worker-3", "conv1"
			w := proto.Session{SessionID: session, MachineID: "mac", Title: "整理材料", Cwd: "/code/doc", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()}
			list := append(append([]proto.Session(nil), e.agents...), w)
			e.sessions("mac", list...)
			e.f.setSessions("mac", list...)
			q, err := e.s.createTodo(t.Context(), "整理材料", "", "conv1", "")
			if err != nil || !q.Quiet {
				t.Fatalf("not a quiet task: %+v %v", q, err)
			}
			e.s.superviseTodo(t.Context(), q.ID, "conv1", nil, 0)
			mustDo(t, e.s.linkTodoAgent(t.Context(), q.ID, "mac", session, w.Title, w.Cwd, "claude"))
		}
		e.raise(managerWorkCard(statementWork(), "work_1", session))
		e.noticeWith(to, "interaction_id=work_1")
		if _, err := runJSON(t, e.s, to, "interaction_answer", map[string]any{"machine": "mac", "session_id": session, "interaction_id": "work_1",
			"answers": map[string]any{statementWork().Questions[0].Question: answerLabel("zh-Hans", answerSkip)}, "reason": "not now"}); err != nil {
			t.Fatalf("quiet=%v: the supervisor's answer: %v", quiet, err)
		}
		e.settle()
		told := len(e.f.noticesTo(to))
		e.raise(managerWorkCard(statementWork(), "work_2", session))
		waitFor(t, "the repeat the user's", func() bool { ix, ok := e.shown("work_2"); return ok && !ix.Delegating })
		e.s.superviseWatch(t.Context(), time.Now().Add(time.Hour))
		e.settle()
		if want := map[bool]int{false: 1, true: 0}[quiet]; e.pushesOf("work_2") != want { // a quiet task's card is the app's, as any escalated one
			t.Fatalf("quiet=%v: the repeat was pushed %d times, want %d", quiet, e.pushesOf("work_2"), want)
		}
		for _, n := range e.f.noticesTo(to)[told:] {
			if strings.Contains(n, "session_id="+session) || strings.Contains(n, "work_2") {
				t.Fatalf("quiet=%v: the supervisor was told of the repeat:\n%s", quiet, n)
			}
		}
	}
}

// announceWorkCard puts card among s's own cards, as actOn opens one (with its session_work row unless kept is set),
// and publishes: the snapshot announces it (askOnPhone).
func announceWorkCard(t *testing.T, s *Service, card proto.Interaction, kept bool) {
	mustDo(t, s.ensureTodosLoaded(t.Context()))
	s.work.mu.Lock()
	s.work.init()
	s.work.cards[card.ID] = card
	s.work.mu.Unlock()
	if !kept {
		s.putWork(t.Context(), db.SessionWork{MachineID: card.MachineID, SessionID: card.SessionID, TurnAt: time.Now(), Work: *statementWork(), InteractionID: card.ID})
	}
	s.publish(t.Context())
}

// Work cards are not resumable: after a restart the manager's snapshot announces them again under their ids. A
// statement card its supervisor holds stays with it; a repeat already handed to the user stays the user's, shown on
// the app with no second push and nothing told to the supervisor.
func TestStatementWorkCardsAnnouncedAgainAfterRestart(t *testing.T) {
	for _, repeated := range []bool{false, true} {
		t.Run(map[bool]string{false: "first", true: "repeat"}[repeated], func(t *testing.T) {
			database := todoTestDB(t)
			e := newRouteEnv(t, database, true)
			card := managerWorkCard(statementWork(), "work_1", "worker-1")
			announceWorkCard(t, e.s, card, false)
			e.noticeWith("lead1", "interaction_id=work_1")
			if repeated { // its supervisor sets it aside, and the agent says the same again
				if _, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1", "interaction_id": "work_1",
					"answers": map[string]any{statementWork().Questions[0].Question: answerLabel("zh-Hans", answerSkip)}, "reason": "not now"}); err != nil {
					t.Fatalf("the supervisor's answer: %v", err)
				}
				card = managerWorkCard(statementWork(), "work_2", "worker-1")
				announceWorkCard(t, e.s, card, false)
				waitFor(t, "the repeat pushed", func() bool { return e.pushesOf("work_2") == 1 })
			}
			settleService(t, e.s)
			told := len(e.f.noticesTo("lead1"))
			s2 := newRestartedService(t, Options{Hub: e.f, Store: func() Store { return database }, Logf: t.Logf, Devices: e.d})
			shortSupervise(t, s2)
			noDirectionsTimers(s2)
			s2.FleetUp(t.Context())
			announceWorkCard(t, s2, card, true) // its row survived the restart
			waitFor(t, "the card announced again, routed or the owner's", func() bool {
				_, routed := s2.fleet.cards.AnswersFrom(card.ID, "lead1", false)
				return routed || s2.escalatedUserSessions()[[2]string{"mac", "worker-1"}]
			})
			s2.superviseWatch(t.Context(), time.Now().Add(time.Hour)) // nor does the needs-you watch tell the supervisor of it
			settleService(t, s2)
			e.s.waitWorkEvents()
			s2.waitWorkEvents()
			repeats, _ := database.WorkEventsBetween(t.Context(), time.Time{}, time.Now().Add(time.Hour), []string{"ask_repeat_to_owner"}) // the repeat's one, not again
			_, routed := s2.fleet.cards.AnswersFrom(card.ID, "lead1", false)
			got, _ := s2.pendingIx(card.ID)
			after, want := strings.Join(e.f.noticesTo("lead1")[told:], "\n"), map[bool]int{false: 0, true: 1}[repeated]
			if routed == repeated || got.Delegating == repeated || e.pushesOf(card.ID) != want || len(repeats) != want || repeated && (strings.Contains(after, "work_2") || strings.Contains(after, "session_id=worker-1")) {
				t.Fatalf("routed %v, delegating %v, pushed %d, repeat events %d, supervisor told %q", routed, got.Delegating, e.pushesOf(card.ID), len(repeats), after)
			}
		})
	}
}

// A task whose only held card is a statement work card: its supervisor's escalation hands that card to the user
// (waitingCards).
func TestSupervisorEscalatesAStatementWorkCard(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	e.raise(managerWorkCard(statementWork(), "work_1", "worker-1"))
	e.noticeWith("lead1", "interaction_id=work_1")
	if _, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"recommend": "proceed", "todo_id": e.todo.ID, "reason": "only the owner can sign in"}); err != nil {
		t.Fatalf("the escalation: %v", err)
	}
	waitFor(t, "the card pushed", func() bool { return e.pushesOf("work_1") == 1 })
	if e.lastShown("work_1").Delegating {
		t.Fatal("the escalated card is still shown as its supervisor's")
	}
	e.settle()
	failSupervisionIf(t, len(e.f.noticesTo("conv1")) != 0, "owner-facing card woke Main")
}

// A card nobody handles goes up a rung at a time, from the leader to the main conversation, then back to its leader,
// and never to the user on its own.
func TestUnhandledAskGoesUp(t *testing.T) {
	// A statement work card and a manager rule card (no question mark either) climb the same way (#34975).
	for _, ix := range []proto.Interaction{askQuestion("ix1", "worker-1"), managerWorkCard(statementWork(), "ix1", "worker-1"), managerWorkCard(limitWork(proto.Session{TurnError: "usage limit reached"}, time.Now(), time.UTC, "zh-Hans"), "ix1", "worker-1")} {
		e := newRouteEnv(t, nil, true)
		e.raise(ix)
		e.noticeWith("lead1", "interaction_id=ix1")
		e.s.askTick(time.Now().Add(2 * askHoldFor))
		m := e.noticeWith("conv1", "interaction_id=ix1")
		for _, want := range []string{"signal=ask", "interaction_id=ix1", "下一层没有及时处理，上交到你这里"} {
			if !strings.Contains(m, want) {
				t.Errorf("the main conversation's message lacks %q:\n%s", want, m)
			}
		}
		if strings.Contains(m, "你是这些任务的 leader 对话") {
			t.Fatalf("the main conversation is told it is the leader:\n%s", m)
		}
		e.s.askTick(time.Now().Add(4 * askHoldFor))
		if r := e.noticeWith("lead1", "再交给你处理"); !strings.Contains(r, "interaction_id=ix1") {
			t.Fatalf("the leader's reminder:\n%s", r)
		}
		e.s.askTick(time.Now().Add(6 * askHoldFor))
		e.settle()
		if todo, ok := e.s.fleet.cards.AnswersFrom("ix1", "lead1", false); e.pushesOf("ix1") != 0 || !e.lastShown("ix1").Delegating || !ok || todo != e.todo.ID {
			t.Fatalf("%s: pushed %d times on a timeout, or no longer parked with its leader", ix.ToolName, e.pushesOf("ix1"))
		}
	}
}

// A leader (and then the main conversation) on a long turn has not neglected the card: its hold does not count while
// the conversation works, so a card does not climb merely because the turn is long; its time starts when the turn
// ends. A conversation still on a turn askBusyMax after the card came is stuck instead, and the card moves on: past the
// last rung, back to the leader, never to the user.
func TestAskHoldWaitsForABusySupervisor(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ix := askQuestion("ix1", "worker-1")
	ix.ExpiresAt = ix.CreatedAt.Add(2 * askBusyMax)
	e.raise(ix)
	e.noticeWith("lead1", "interaction_id=ix1")
	start := time.Now()
	e.supervisorState(proto.StatusIdle, proto.StatusWorking) // the leader is on a long turn
	e.s.askTick(start.Add(2 * askHoldFor))
	e.s.askTick(start.Add(3 * askHoldFor))
	e.settle()
	if got := e.f.noticesTo("conv1"); len(got) != 0 {
		t.Fatalf("the card climbed while its leader worked: %q", got)
	}
	if _, ok := e.s.fleet.cards.AnswersFrom("ix1", "lead1", false); !ok {
		t.Fatal("the card left its leader")
	}
	e.supervisorState(proto.StatusIdle, proto.StatusIdle) // the turn ended: the hold starts now
	e.s.askTick(start.Add(4 * askHoldFor))
	e.noticeWith("conv1", "interaction_id=ix1")              // its time was up: the main conversation has it
	e.supervisorState(proto.StatusWorking, proto.StatusIdle) // and it is on a long turn too
	e.s.askTick(start.Add(5 * askHoldFor))
	e.settle()
	if got := e.pushesOf("ix1"); got != 0 {
		t.Fatalf("the card reached the user while the main conversation worked (%d)", got)
	}
	if _, ok := e.s.fleet.cards.AnswersFrom("ix1", "conv1", true); !ok {
		t.Fatal("the card left the main conversation")
	}
	e.s.askTick(start.Add(5*askHoldFor + askBusyMax)) // busy for longer than askBusyMax: stuck, not working: back to the leader
	e.noticeWith("lead1", "再交给你处理")
	e.settle()
	if got := e.pushesOf("ix1"); got != 0 {
		t.Fatalf("the card reached the user on a timeout (%d)", got)
	}
}

// Permission and plan cards are their supervisor's to decide: no deadline hands them to the owner. Past the last rung
// they go back to the leader and stay there, and the leader's allow reaches the agent marked as the assistant's answer
// (never the user's), kept as the task's decision made by the leader. A conversation the card was not handed to cannot
// answer it, and an answer must say allow.
func TestSupervisorDecidesAnApprovalWithoutADeadline(t *testing.T) {
	for _, kind := range []string{proto.IxPermission, proto.IxPlan} {
		t.Run(kind, func(t *testing.T) {
			database := todoTestDB(t)
			e := newRouteEnv(t, database, true)
			ix := askPermission("ix1", "worker-1")
			ix.CanAttachReceipt = true
			if kind == proto.IxPlan {
				ix.Kind, ix.ToolName, ix.ToolInput, ix.Plan = proto.IxPlan, "ExitPlanMode", nil, "Merge the branch, then run tests."
			}
			answered := e.raise(ix)
			e.noticeWith("lead1", "interaction_id=ix1")
			routedAt, _, waits := e.s.fleet.cards.RungOf(ix.ID, "lead1") // still at the first rung: since its way began
			if !waits {
				t.Fatal("the card does not wait with its leader")
			}
			e.s.askTick(routedAt.Add(6 * time.Minute)) // the leader's hold: up to the main conversation
			e.noticeWith("conv1", "interaction_id=ix1")
			e.s.askTick(routedAt.Add(12 * time.Minute)) // past the last rung: back to the leader, not the owner
			e.noticeWith("lead1", "再交给你处理")
			for _, at := range []time.Duration{15 * time.Minute, 30 * time.Minute, 2 * time.Hour} {
				e.s.askTick(routedAt.Add(at)) // the old 15-minute deadline, and long after it
			}
			e.settle()
			if got := e.pushesOf(ix.ID); got != 0 {
				t.Fatalf("the owner was pushed %d times on a timeout", got)
			}
			if !e.lastShown(ix.ID).Delegating {
				t.Fatal("the card is no longer shown as its supervisors'")
			}
			if _, ok := e.s.fleet.cards.AnswersFrom(ix.ID, "lead1", false); !ok {
				t.Fatal("the card is not parked with its leader")
			}
			if _, err := runJSON(t, e.s, "conv2", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
				"interaction_id": "ix1", "allow": true}); err == nil || !strings.Contains(err.Error(), "only the user") {
				t.Fatalf("a conversation the card was not handed to allowed it: %v", err)
			}
			if _, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
				"interaction_id": "ix1"}); err == nil || !strings.Contains(err.Error(), "allow is required") {
				t.Fatalf("an answer without allow: %v", err)
			}
			e.watchAttribution("ix1", nil, 0)
			res, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
				"interaction_id": "ix1", "allow": true, "reason": "推任务分支在任务范围内"})
			if err != nil || !strings.Contains(res, "not the user's") || !strings.Contains(res, "attribution was sent to the Agent runtime") {
				t.Fatalf("the leader's allow: %s %v", res, err)
			}
			got := answerOf(t, answered)
			if !got.AttachReceipt || !strings.Contains(got.ReceiptMessage, ix.ToolName) || got.AnsweredBy == "" || got.Reason != "推任务分支在任务范围内" || got.UserAllowed() ||
				!strings.Contains(got.ReceiptMessage, "用户本人") {
				t.Fatalf("the agent got the leader's answer as the user's: %+v", got)
			}
			if kind == proto.IxPermission && (got.Allow == nil || !*got.Allow) {
				t.Fatalf("the agent was not allowed: %+v", got)
			}
			if kind == proto.IxPlan && (got.Approve == nil || !*got.Approve || !strings.Contains(res, "separate permission")) {
				t.Fatalf("the plan was not approved: %+v", got)
			}
			e.settle()
			list, err := database.ListTodoDecisions(context.Background(), e.todo.ID, false)
			if err != nil {
				t.Fatalf("ListTodoDecisions: %v", err)
			}
			if kind == proto.IxPermission {
				if len(list) != 0 {
					t.Fatalf("IxPermission approval polluted todo_decisions: %+v", list)
				}
			} else {
				waitFor(t, "the decision", func() bool {
					list, _ = database.ListTodoDecisions(context.Background(), e.todo.ID, false)
					return len(list) == 1
				})
				if d := list[0]; d.Source != db.DecisionAgent || d.SourceSession != "lead1" || d.SourceMessage != "ix1" ||
					d.Reason != "推任务分支在任务范围内" || d.Choice == "" {
					t.Fatalf("decision = %+v", d)
				}
			}
			e.settle()
			if n := e.pushesOf(ix.ID); n != 0 {
				t.Fatalf("the answered card rang %d times", n)
			}
		})
	}
}

// Hard owner-only cards go straight to the owner with task context and P0 classification; supervisors cannot allow them,
// while ordinary permissions still route to the supervisor.
func TestSupervisorCannotAnswerTheUsersApprovals(t *testing.T) {
	e, no := newRouteEnv(t, nil, true), false
	cases := []proto.Interaction{
		{ID: "ix1", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"gh pr comment 12 --body fixed"}`)}, {ID: "ix2", MachineID: "mac", SessionID: "worker-2", Kind: proto.IxPermission, ToolName: "Bash", Fields: []proto.Field{{Key: "password", Label: "Password", Secret: true}}},
		{ID: "ix3", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool}, {ID: "ix4", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission, ToolName: proto.SecretRunTool}, {ID: "ix5", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission, ToolName: "Bash", OwnerProposal: true}, {ID: "ix6", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission, ToolName: "Bash", DecisionClass: proto.DecisionMoney}, {ID: "ix7", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission, ToolName: "Bash", Reversible: &no},
	}
	for _, ix := range cases {
		e.raise(ix)
		waitFor(t, "direct "+ix.ID, func() bool { return e.pushesOf(ix.ID) == 1 })
		_, pending := e.s.pendingIx(ix.ID)
		if shown := e.lastShown(ix.ID); !pending || shown.Delegating || shown.TaskTitle != e.todo.Title || !shown.DecisionClass.Valid() || e.s.restoreRoute(t.Context(), ix) {
			t.Fatalf("%s direct card = %+v pending=%v", ix.ID, shown, pending)
		}
		if _, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{"machine": "mac", "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true}); err == nil || !strings.Contains(err.Error(), "only the user") {
			t.Fatalf("lead1 allowed %s: %v", ix.ID, err)
		}
	}
	e.raise(askPermission("ix_ord", "worker-1"))
	e.noticeWith("lead1", "interaction_id=ix_ord")
	legacy := proto.Interaction{ID: "ix_legacy", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission, ToolName: "Bash", ToolInput: cases[0].ToolInput}
	pendCard(e.s, cardbooktest.Card{Ix: legacy, Route: cardbooktest.HeldBy(e.todo.ID, "server", []string{"server"}, []string{"conv1"}, time.Now().Add(-2*askHoldFor))}) // aged at its last rung: the hard-owner fallback
	e.s.askTick(time.Now())
	waitFor(t, "legacy fallback", func() bool { return e.pushesOf(legacy.ID) == 1 && len(workEventsOf(e.s, "ask_owner_fallback")) == 1 })
	e.settle()
	if got := e.lastShown(legacy.ID); got.Delegating || got.DecisionClass != proto.DecisionOutward || e.pushesOf("ix_ord") != 0 || len(workEventsOf(e.s, "ask_direct_owner")) != len(cases) {
		t.Fatalf("fallback=%+v ord=%d events=%d", got, e.pushesOf("ix_ord"), len(workEventsOf(e.s, "ask_direct_owner")))
	}
}

// Denying an owner-only approval executes nothing, so the supervisor answers it directly. Only an affirmative answer
// remains the owner's; the denial and its reason go to the agent as the assistant's decision, never the user's.
func TestSupervisorDeniesOwnerOnlyApproval(t *testing.T) {
	for _, kind := range []string{proto.IxPermission, proto.IxPlan} {
		t.Run(kind, func(t *testing.T) {
			e := newRouteEnv(t, nil, true)
			ix := askPermission("ix1", "worker-1")
			ix.ToolName = "mcp__mail__send"
			ix.ToolInput = []byte(`{"body":"A plain project update."}`)
			if kind == proto.IxPlan {
				ix.Kind, ix.ToolName, ix.ToolInput, ix.Plan = proto.IxPlan, "ExitPlanMode", nil, "Delete the old user records."
			}
			answered, wantPushes := e.raise(ix), map[string]int{proto.IxPlan: 0, proto.IxPermission: 1}[kind]
			if kind == proto.IxPlan {
				e.noticeWith("lead1", "interaction_id=ix1")
			} else {
				waitFor(t, "direct owner push", func() bool { return e.pushesOf(ix.ID) == 1 })
			}
			if _, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
				"interaction_id": "ix1", "allow": true}); err == nil || !strings.Contains(err.Error(), "only the user") || (kind == proto.IxPlan && !strings.Contains(err.Error(), "ask_escalate")) {
				t.Fatalf("the supervisor allowed an owner-only %s: %v", kind, err)
			}
			reason := "Do not perform this action."
			res, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
				"interaction_id": "ix1", "allow": false, "reason": reason})
			verb := "Denied"
			if kind == proto.IxPlan {
				verb = "Rejected the plan"
			}
			if err != nil || !strings.Contains(res, verb) || !strings.Contains(res, "not the user's") {
				t.Fatalf("the supervisor denied an owner-only %s: %s %v", kind, res, err)
			}
			got := answerOf(t, answered)
			if got.AnsweredBy != proto.AnsweredByAssistant || got.Reason != reason {
				t.Fatalf("the agent got the supervisor's denial as %+v", got)
			}
			if kind == proto.IxPermission && (got.Allow == nil || *got.Allow || got.Message != reason) {
				t.Fatalf("the permission denial = %+v", got)
			}
			if kind == proto.IxPlan && (got.Approve == nil || *got.Approve || got.Feedback != reason) {
				t.Fatalf("the plan denial = %+v", got)
			}
			if _, pending := e.s.pendingIx(ix.ID); pending {
				t.Fatal("the denied card is still pending")
			}
			e.settle()
			if n := e.pushesOf(ix.ID); n != wantPushes {
				t.Fatalf("the denied card rang the owner %d times, want %d", n, wantPushes)
			}
		})
	}
}

// A supervisor that needs the owner itself immediately gives an owner-only card to the next rung; the main
// conversation needing the owner does not hand it to them: neither a timeout nor a release reaches the owner.
func TestOwnerOnlyAskReleasesWhenSupervisorNeedsYou(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	e.raise(askPermission("ix1", "worker-1"))
	plan := askPermission("ix2", "worker-2")
	plan.Kind, plan.ToolName, plan.ToolInput, plan.Plan = proto.IxPlan, "ExitPlanMode", nil, "Merge the branch, then run tests."
	e.raise(plan)
	e.noticeWith("lead1", "interaction_id=ix2")
	e.supervisorState(proto.StatusIdle, proto.StatusBlocked)
	e.s.askTick(time.Now())
	e.noticeWith("conv1", "interaction_id=ix2")
	if got := e.pushesOf("ix1", "ix2"); got != 0 {
		t.Fatalf("the owner was pushed before the main chat needed them too: %d", got)
	}
	for _, id := range []string{"ix1", "ix2"} {
		if _, ok := e.s.fleet.cards.AnswersFrom(id, "lead1", false); ok {
			t.Fatalf("the leader kept owner-only card %s while needing the owner", id)
		}
	}
	e.supervisorState(proto.StatusBlocked, proto.StatusIdle)
	e.s.askTick(time.Now().Add(time.Second))
	e.s.askTick(time.Now().Add(2 * time.Second))
	e.settle()
	if got := e.pushesOf("ix1", "ix2"); got != 0 {
		t.Fatalf("the owner was pushed %d times because the main conversation needs them", got)
	}
	for _, id := range []string{"ix1", "ix2"} {
		if _, ok := e.s.fleet.cards.AnswersFrom(id, "conv1", false); !ok {
			t.Fatalf("owner-only card %s left the main conversation", id)
		}
	}
}

func TestQuestionKeepsItsHoldWhenSupervisorNeedsYou(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	e.raise(askQuestion("ix1", "worker-1"))
	e.noticeWith("lead1", "interaction_id=ix1")
	e.supervisorState(proto.StatusIdle, proto.StatusBlocked)
	e.s.askTick(time.Now())
	if _, ok := e.s.fleet.cards.AnswersFrom("ix1", "lead1", false); !ok {
		t.Fatal("a question left its supervisor before its ordinary hold")
	}
	for _, n := range e.f.noticesTo("conv1") {
		if strings.Contains(n, "interaction_id=ix1") {
			t.Fatalf("the main chat was given the question early:\n%s", n)
		}
	}
	if got := e.pushesOf("ix1"); got != 0 {
		t.Fatalf("the owner was pushed %d times", got)
	}
	e.settle()
}

// A manager that restarts finds the cards it left pending on their way to the task's supervisor again: the leader can
// still answer one and escalate another.
func TestRestoredAskFindsItsSupervisorAgain(t *testing.T) {
	database := todoTestDB(t)
	e := newRouteEnv(t, database, true)
	ask := askQuestion("ix1", "worker-1")
	ask.Resumable, ask.ExpiresAt = true, time.Now().Add(time.Hour).UTC()
	approve := askPermission("ix2", "worker-2")
	approve.Resumable, approve.ExpiresAt = true, time.Now().Add(time.Hour).UTC()
	ctx, gone := context.WithCancel(context.Background())
	waits := make(chan proto.Resolution, 2)
	for _, ix := range []proto.Interaction{ask, approve} {
		go func() { r, _ := e.s.waitInteraction(ctx, ix); waits <- r }()
		e.waitPendingID(ix.ID)
	}
	e.noticeWith("lead1", "interaction_id=ix2")
	gone() // the manager went: its hooks' waits end and their cards stay pending for the next one
	for range 2 {
		<-waits
	}
	e.f.mu.Lock()
	e.f.sends, e.f.told, e.f.pushes = nil, nil, nil // what the first manager told and pushed
	e.f.mu.Unlock()
	s2 := newRestartedService(t, Options{Hub: e.f, Store: func() Store { return database }, Logf: t.Logf, Devices: e.d})
	shortSupervise(t, s2)
	noDirectionsTimers(s2)

	// A node may claim a card before the hub's handshake restores the others: it finds its route then too.
	answer := make(chan proto.Resolution, 1)
	go func() { r, _ := s2.waitInteraction(context.Background(), ask); answer <- r }()
	waitFor(t, "the hook waiting again", func() bool {
		v, _ := s2.fleet.cards.View(ask.ID)
		return v.Routed() // its route is found last before the wait
	})
	if got, ok := s2.fleet.cards.AnswersFrom("ix1", "lead1", false); !ok || got != e.todo.ID {
		t.Fatalf("the card its node claimed before the handshake: route to its leader = %q, %v", got, ok)
	}
	s2.FleetUp(context.Background())
	for _, id := range []string{"ix1", "ix2"} {
		if got, ok := s2.fleet.cards.AnswersFrom(id, "lead1", false); !ok || got != e.todo.ID {
			t.Fatalf("restored card %s: route to its leader = %q, %v", id, got, ok)
		}
		if ix, ok := s2.pendingIx(id); !ok || !ix.Delegating {
			t.Fatalf("restored card %s: %+v %v, want it shown delegating", id, ix, ok)
		}
	}
	// The hooks reconnect through the next node; the leader answers the question...
	if _, err := runJSON(t, s2, "lead1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
		"interaction_id": "ix1", "answers": map[string]any{"用哪个分支？": "main"}, "reason": "任务就在 main 上"}); err != nil {
		t.Fatalf("the leader could not answer the restored card: %v", err)
	}
	if r := answerOf(t, answer); r.Answers["用哪个分支？"] != "main" || r.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("the agent got %+v", r)
	}
	var list []db.TodoDecisionRow
	waitFor(t, "the decision", func() bool {
		list, _ = database.ListTodoDecisions(context.Background(), e.todo.ID, false)
		return len(list) == 1
	})
	if d := list[0]; d.Source != db.DecisionAgent || d.SourceSession != "lead1" || d.SourceMessage != "ix1" {
		t.Fatalf("decision = %+v", d)
	}
	// ...and escalates the approval it cannot give.
	if _, err := runJSON(t, s2, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": e.todo.ID, "reason": "要推到远端", "recommend": "允许"}); err != nil {
		t.Fatalf("the leader could not escalate the restored card: %v", err)
	}
	waitFor(t, "the push", func() bool { return e.pushesOf("ix2") == 1 })
	if ix := e.lastShown("ix2"); ix.Delegating || ix.Delegate == nil || ix.Delegate.Reason != "要推到远端" {
		t.Fatalf("the user's card: %+v %+v", ix, ix.Delegate)
	}
	if n := e.pushesOf("ix1"); n != 0 {
		t.Fatalf("the answered card was pushed %d times", n)
	}
	settleService(t, s2)
}

// An approval restored after a restart goes to its task's supervisor again and, as any card, never reaches the owner
// on a timeout; the supervisor can still allow it, as its own call.
func TestRestoredApprovalStaysWithItsSupervisor(t *testing.T) {
	database := todoTestDB(t)
	e := newRouteEnv(t, database, true)
	ix := askPermission("ix1", "worker-1")
	ix.Resumable, ix.ExpiresAt = true, time.Now().Add(2*time.Hour).UTC()
	ix.CreatedAt = time.Now().Add(-time.Hour).UTC()
	ctx, gone := context.WithCancel(context.Background())
	wait := make(chan proto.Resolution, 1)
	go func() { r, _ := e.s.waitInteraction(ctx, ix); wait <- r }()
	e.waitPendingID(ix.ID)
	gone()
	<-wait
	s2 := newRestartedService(t, Options{Hub: e.f, Store: func() Store { return database }, Logf: t.Logf, Devices: e.d})
	shortSupervise(t, s2)
	noDirectionsTimers(s2)
	answer := make(chan proto.Resolution, 1)
	go func() { r, _ := s2.waitInteraction(context.Background(), ix); answer <- r }()
	waitFor(t, "the hook waiting again", func() bool {
		v, _ := s2.fleet.cards.View(ix.ID)
		return v.Routed() // its route is found last before the wait
	})
	s2.FleetUp(context.Background())
	if _, ok := s2.fleet.cards.AnswersFrom("ix1", "lead1", false); !ok {
		t.Fatal("the restored card has no route to its leader")
	}
	for i := 2; i <= 8; i += 2 {
		s2.askTick(time.Now().Add(time.Duration(i) * askHoldFor))
	}
	settleService(t, s2)
	if n := e.pushesOf("ix1"); n != 0 {
		t.Fatalf("the restored approval rang %d times on a timeout", n)
	}
	if _, ok := s2.fleet.cards.AnswersFrom("ix1", "lead1", false); !ok {
		t.Fatal("the restored approval left its leader")
	}
	if list, _ := database.ListTodoDecisions(context.Background(), e.todo.ID, false); len(list) != 0 {
		t.Fatalf("the timeout became a decision: %+v", list)
	}
	if _, err := runJSON(t, s2, "lead1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
		"interaction_id": "ix1", "allow": true, "reason": "在任务范围内"}); err != nil {
		t.Fatalf("the leader could not allow the restored approval: %v", err)
	}
	if r := answerOf(t, answer); r.Allow == nil || !*r.Allow || r.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("the agent got %+v", r)
	}
	settleService(t, s2)
}

// A question restored after a restart stays with its supervisors when its time is up: never pushed, still pending.
func TestRestoredQuestionStaysWithItsSupervisor(t *testing.T) {
	database := todoTestDB(t)
	e := newRouteEnv(t, database, true)
	ix := askQuestion("ix1", "worker-1")
	ix.Resumable, ix.ExpiresAt = true, time.Now().Add(time.Hour).UTC()
	ctx, gone := context.WithCancel(context.Background())
	wait := make(chan proto.Resolution, 1)
	go func() { r, _ := e.s.waitInteraction(ctx, ix); wait <- r }()
	e.waitPendingID(ix.ID)
	gone()
	<-wait
	s2 := newRestartedService(t, Options{Hub: e.f, Store: func() Store { return database }, Logf: t.Logf, Devices: e.d})
	shortSupervise(t, s2)
	noDirectionsTimers(s2)
	s2.FleetUp(context.Background())
	if _, ok := s2.fleet.cards.AnswersFrom("ix1", "lead1", false); !ok {
		t.Fatal("the restored card has no route to its leader")
	}
	s2.askTick(time.Now().Add(2 * askHoldFor)) // its leader has had its time
	s2.askTick(time.Now().Add(3 * askHoldFor)) // the main conversation too: back to the leader
	settleService(t, s2)
	if n := e.pushesOf("ix1"); n != 0 {
		t.Fatalf("a restored question was pushed %d times", n)
	}
	if got, pending := s2.pendingIx("ix1"); !pending || !got.Delegating {
		t.Fatalf("the restored question left its supervisors: %+v %v", got, pending)
	}
	if _, ok := s2.fleet.cards.AnswersFrom("ix1", "lead1", false); !ok {
		t.Fatal("the restored question is not parked with its leader")
	}
}

// Without leaders, non-six-class permission and question cards on an open supervised task still take askLadder ->
// routeAsk -> active sigAsk wake-up and askTick reminders on the main conversation instead of deadlocking in
// handNonOwnerCard's passive keepRelayLater queue (#16291). The main conversation can answer or escalate them, while
// six-class owner cards, supervising conversations' own cards, closed/needs-user tasks, and agent-supervised workers
// retain their existing guards.
func TestAskWithoutLeadersRoutesSupervisedAsksToMain(t *testing.T) {
	for _, withBackground := range []bool{false, true} {
		name := "main_only"
		if withBackground {
			name = "with_background_supervisor"
		}
		t.Run(name, func(t *testing.T) {
			e := newRouteEnv(t, nil, false)
			ctx := context.Background()
			if withBackground {
				e.s.noBackground = false
				e.f.known["bg1"] = true
				convs := []proto.Session{
					{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
					{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
					{SessionID: "bg1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
				}
				e.sessions("server", convs...)
				e.f.setSessions("server", convs...)
				setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
			}

			// Non-six-class IxPermission actively wakes main via sigAsk (never parked in keepRelayLater or routed to bg1),
			// enters askTick reminders, and can be answered by main.
			perm := askPermission("ix_perm_nolead", "worker-1")
			permDone := e.raise(perm)
			pn := e.noticeWith("conv1", "interaction_id="+perm.ID)
			if !strings.Contains(pn, "signal=ask") || !strings.Contains(pn, "先交给你处理") {
				t.Fatalf("main's permission supervision notice lacks sigAsk:\n%s", pn)
			}
			if !e.lastShown(perm.ID).Delegating {
				t.Fatal("routed permission is not shown as delegating")
			}
			if hasRelayFrom(e.s, "conv1", cardAgentPermission, "interaction_id="+perm.ID) {
				t.Fatal("supervised permission fell into handNonOwnerCard keepRelayLater queue")
			}
			if withBackground && len(e.f.noticesTo("bg1")) != 0 {
				t.Fatalf("background supervisor was woken for main-supervised permission: %q", e.f.noticesTo("bg1"))
			}
			e.s.askTick(time.Now().Add(2 * askHoldFor))
			if r := e.noticeWith("conv1", "再交给你处理"); !strings.Contains(r, "interaction_id="+perm.ID) {
				t.Fatalf("main did not receive askTick reminder for permission:\n%s", r)
			}
			if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{
				"machine": "mac", "session_id": "worker-1", "interaction_id": perm.ID,
				"allow": true, "reason": "Routine git push within task scope",
			}); err != nil {
				t.Fatalf("main could not answer routed permission: %v", err)
			}
			if r := answerOf(t, permDone); r.Allow == nil || !*r.Allow || r.AnsweredBy != proto.AnsweredByAssistant {
				t.Fatalf("permission resolution = %+v, want assistant allow", r)
			}

			// Non-six-class IxQuestion actively wakes main via sigAsk (never parked in keepRelayLater), enters askTick
			// reminders, and can be escalated to the user via ask_escalate.
			q := askQuestion("ix_q_nolead", "worker-2")
			qDone := e.raise(q)
			qn := e.noticeWith("conv1", "interaction_id="+q.ID)
			if !strings.Contains(qn, "signal=ask") || !strings.Contains(qn, "用哪个分支？") {
				t.Fatalf("main's question supervision notice lacks sigAsk:\n%s", qn)
			}
			if !e.lastShown(q.ID).Delegating {
				t.Fatal("routed question is not shown as delegating")
			}
			if hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+q.ID) {
				t.Fatal("supervised question fell into handNonOwnerCard keepRelayLater queue")
			}
			if withBackground && len(e.f.noticesTo("bg1")) != 0 {
				t.Fatalf("background supervisor was woken for main-supervised question: %q", e.f.noticesTo("bg1"))
			}
			e.s.askTick(time.Now().Add(2 * askHoldFor))
			waitFor(t, "main received askTick reminder for question", func() bool {
				for _, n := range e.f.noticesTo("conv1") {
					if strings.Contains(n, "interaction_id="+q.ID) && strings.Contains(n, "再交给你处理") {
						return true
					}
				}
				return false
			})
			if _, err := runJSON(t, e.s, "conv1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
				"todo_id": e.todo.ID, "reason": "Need owner choice on branch", "recommend": "feat/x",
			}); err != nil {
				t.Fatalf("main could not escalate routed question without leaders: %v", err)
			}
			waitFor(t, "escalated question pushed to owner", func() bool { return e.pushesOf(q.ID) == 1 })
			if ix := e.lastShown(q.ID); ix.Delegating || ix.Delegate == nil || ix.Delegate.Reason != "Need owner choice on branch" {
				t.Fatalf("escalated question card = %+v %+v", ix, ix.Delegate)
			}
			mustDo(t, e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{"用哪个分支？": "feat/x"}}))
			answerOf(t, qDone)
			e.settle()
			if n := e.pushesOf(perm.ID); n != 0 {
				t.Fatalf("answered supervised permission pushed %d times", n)
			}
			if n := e.pushesOf(q.ID); n != 1 {
				t.Fatalf("escalated supervised question pushed %d times, want 1", n)
			}
			if got := e.f.noticesTo("lead1"); len(got) != 0 {
				t.Fatalf("unconfigured leader received notices: %q", got)
			}

			// Six-class owner cards and supervising conversations' own cards still go directly to the user.
			now := time.Now().UTC()
			e.s.fleet.mu.Lock()
			e.s.fleet.clients.Elicitation = true
			e.s.fleet.mu.Unlock()
			confirmOut := proto.Interaction{
				ID: "ix_confirm_outbound", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission,
				ToolName: "agent_send", OwnerProposal: true, Summary: "Hand off sensitive details", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			e.s.cardAsks.Store(confirmOut.ID, cardConfirmOutbound)
			t.Cleanup(func() { e.s.cardAsks.Delete(confirmOut.ID) })
			allow := true
			ownerCards := []struct {
				name string
				ix   proto.Interaction
				res  proto.Resolution
			}{
				{
					name: "secret_permission",
					ix: proto.Interaction{
						ID: "ix_owner_secret", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission,
						ToolName: "Bash", Summary: "enter password", Secret: true, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
					},
					res: proto.Resolution{Allow: &allow},
				},
				{
					name: "form_permission",
					ix: proto.Interaction{
						ID: "ix_owner_form", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission,
						ToolName: "Bash", Fields: []proto.Field{{Key: "otp", Label: "OTP"}},
						CreatedAt: now, ExpiresAt: now.Add(time.Hour),
					},
					res: proto.Resolution{Allow: &allow, Values: map[string]string{"otp": "123456"}},
				},
				{
					name: "user_approval_delete",
					ix: proto.Interaction{
						ID: "ix_owner_delete", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission,
						ToolName: "Bash", Summary: "delete user records permanently",
						CreatedAt: now, ExpiresAt: now.Add(time.Hour),
					},
					res: proto.Resolution{Allow: &allow},
				},
				{
					name: "outward_write_gate",
					ix: proto.Interaction{
						ID: "ix_owner_outward", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission,
						ToolName: "Feishu", Summary: "Send external message", OutwardWrite: true,
						CreatedAt: now, ExpiresAt: now.Add(time.Hour),
					},
					res: proto.Resolution{Allow: &allow},
				},
				{
					name: "confirm_outbound",
					ix:   confirmOut,
					res:  proto.Resolution{Allow: &allow},
				},
				{
					name: "secret_question",
					ix: proto.Interaction{
						ID: "ix_owner_secret_q", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxQuestion,
						Secret: true, Questions: []proto.Question{{Question: "API token?"}},
						CreatedAt: now, ExpiresAt: now.Add(time.Hour),
					},
					res: proto.Resolution{Answers: map[string]string{"API token?": "ok"}},
				},
				{
					name: "elicitation",
					ix: proto.Interaction{
						ID: "ix_owner_elicit", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxElicitation,
						Summary: "Sign in form", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
					},
					res: proto.Resolution{Action: "decline"},
				},
				{
					name: "main_owner_only_permission",
					ix: proto.Interaction{
						ID: "ix_main_own", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission, OwnerProposal: true,
						ToolName: "Bash", Summary: "go test ./...", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
					},
					res: proto.Resolution{Allow: &allow},
				},
			}
			if withBackground {
				ownerCards = append(ownerCards, struct {
					name string
					ix   proto.Interaction
					res  proto.Resolution
				}{
					name: "background_owner_only_permission",
					ix: proto.Interaction{
						ID: "ix_bg_own", MachineID: "server", SessionID: "bg1", Kind: proto.IxPermission, OwnerProposal: true,
						ToolName: "Bash", Summary: "go test ./...", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
					},
					res: proto.Resolution{Allow: &allow},
				})
			}
			for _, tc := range ownerCards {
				done := e.raise(tc.ix)
				waitFor(t, tc.name+" pushed to owner", func() bool { return e.pushesOf(tc.ix.ID) == 1 })
				if e.lastShown(tc.ix.ID).Delegating {
					t.Errorf("%s was marked delegating", tc.name)
				}
				mustDo(t, e.s.resolve(tc.ix.ID, tc.res))
				answerOf(t, done)
			}

			// Existing supervision state guards stay intact when leaders is empty.
			if _, _, err := e.s.updateSupervision(ctx, e.todo.ID, func(v *Supervision) bool { v.State = reviewNeedsUser; return true }); err != nil {
				t.Fatal(err)
			}
			if _, _, _, ok := e.s.askLadder(ctx, askPermission("ix_guard_needs_user", "worker-1")); ok {
				t.Error("askLadder routed permission in supervision state needs_user")
			}
			if _, _, _, ok := e.s.askLadder(ctx, askQuestion("ix_guard_q_needs_user", "worker-1")); ok {
				t.Error("askLadder routed question in supervision state needs_user")
			}
			for _, state := range []string{reviewAccepted, reviewCancelled} {
				closedAt := time.Now().UTC()
				e.s.todos.mu.Lock()
				if cur := e.s.todos.todos[e.todo.ID]; cur != nil {
					cur.DoneAt = &closedAt
					cur.Supervision.State = state
				}
				e.s.todos.mu.Unlock()
				if _, _, _, ok := e.s.askLadder(ctx, askPermission("ix_guard_"+state, "worker-1")); ok {
					t.Errorf("askLadder routed permission in supervision state %q", state)
				}
				if _, _, _, ok := e.s.askLadder(ctx, askQuestion("ix_guard_q_"+state, "worker-1")); ok {
					t.Errorf("askLadder routed question in supervision state %q", state)
				}
			}

			// agentSupervised workers remain unrouted for non-screen cards when leaders is empty.
			leaderTodo, err := e.s.createTodo(ctx, "Leader task", "", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			mustDo(t, e.s.superviseTodo(ctx, leaderTodo.ID, "conv1", nil, 0))
			mustDo(t, e.s.linkTodoAgentWithSource(ctx, leaderTodo.ID, "mac", "task-leader-1", "Leader", "/code/app", "claude", "", sourceLeader, ""))
			workerTodo, err := e.s.createTodo(ctx, "Worker task", "", leaderRef("mac", "task-leader-1"), "")
			if err != nil {
				t.Fatal(err)
			}
			mustDo(t, e.s.superviseTodo(ctx, workerTodo.ID, leaderRef("mac", "task-leader-1"), nil, 0))
			mustDo(t, e.s.linkTodoAgent(ctx, workerTodo.ID, "mac", "sub-worker-1", "Worker", "/code/app", "claude"))
			if _, _, _, ok := e.s.askLadder(ctx, askPermission("ix_guard_agent_sup_p", "sub-worker-1")); ok {
				t.Error("askLadder routed permission for agent-supervised worker")
			}
			if _, _, _, ok := e.s.askLadder(ctx, askQuestion("ix_guard_agent_sup_q", "sub-worker-1")); ok {
				t.Error("askLadder routed question for agent-supervised worker")
			}
			e.settle()
		})
	}
}

func unroutedAgentPlan(id, session string) proto.Interaction {
	now := time.Now().UTC()
	return proto.Interaction{
		ID: id, MachineID: "mac", SessionID: session, Kind: proto.IxPlan,
		ToolName: "ExitPlanMode", Plan: "Run the routine checks and report the result.",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
}

// A task that itself waits for the user cannot put an unrouted non-six-class Agent plan back through an owner push.
// The card stays visible in the app and records that no internal route could hold it.
func TestNeedsUserTaskKeepsUnroutedAgentPlanInApp(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ctx := context.Background()
	if _, _, err := e.s.updateSupervision(ctx, e.todo.ID, func(v *Supervision) bool {
		v.State = reviewNeedsUser
		return true
	}); err != nil {
		t.Fatal(err)
	}
	ix := unroutedAgentPlan("ix_needs_user_plan", "worker-1")
	if _, _, _, ok := e.s.askLadder(ctx, ix); ok {
		t.Fatal("askLadder routed a plan on a task waiting for the user")
	}
	done := e.raise(ix)
	waitFor(t, "route-unavailable work event", func() bool {
		return len(workEventsOf(e.s, "ask_internal_unavailable")) == 1
	})
	if e.pushesOf(ix.ID) != 0 {
		t.Fatal("an unrouted Agent plan pushed to the owner")
	}
	if got := e.lastShown(ix.ID); got.Delegating {
		t.Fatal("the unrouted plan still looks held by a supervisor")
	}
	if _, pending := e.s.pendingIx(ix.ID); !pending {
		t.Fatal("the unrouted plan disappeared from the app")
	}
	mustDo(t, e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}))
	answerOf(t, done)
}

// An Agent-supervised worker has no screen-card supervisor ladder for other card kinds. Its non-six-class plan also
// must not reach the owner when the ladder is unavailable.
func TestAgentSupervisedPlanStaysInAppWithoutOwnerPush(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ctx := context.Background()
	leaderTodo, err := e.s.createTodo(ctx, "Leader task", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	mustDo(t, e.s.superviseTodo(ctx, leaderTodo.ID, "conv1", nil, 0))
	mustDo(t, e.s.linkTodoAgentWithSource(ctx, leaderTodo.ID, "mac", "task-leader-1", "Leader", "/code/app", "claude", "", sourceLeader, ""))
	workerTodo, err := e.s.createTodo(ctx, "Worker task", "", leaderRef("mac", "task-leader-1"), "")
	if err != nil {
		t.Fatal(err)
	}
	mustDo(t, e.s.superviseTodo(ctx, workerTodo.ID, leaderRef("mac", "task-leader-1"), nil, 0))
	mustDo(t, e.s.linkTodoAgent(ctx, workerTodo.ID, "mac", "sub-worker-1", "Worker", "/code/app", "claude"))
	ix := unroutedAgentPlan("ix_agent_supervised_plan", "sub-worker-1")
	if _, _, _, ok := e.s.askLadder(ctx, ix); ok {
		t.Fatal("askLadder routed a non-screen card for an Agent-supervised worker")
	}
	done := e.raise(ix)
	waitFor(t, "route-unavailable work event", func() bool {
		return len(workEventsOf(e.s, "ask_internal_unavailable")) == 1
	})
	if e.pushesOf(ix.ID) != 0 {
		t.Fatal("an Agent-supervised worker's unrouted plan pushed to the owner")
	}
	if got := e.lastShown(ix.ID); got.Delegating {
		t.Fatal("the unrouted plan still looks held by a supervisor")
	}
	if _, pending := e.s.pendingIx(ix.ID); !pending {
		t.Fatal("the unrouted plan disappeared from the app")
	}
	mustDo(t, e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}))
	answerOf(t, done)
}

// With leaders configured, a quiet task of the main conversation's still has its card go to the main conversation
// first; past its time the card stays there, reminded: a quiet task's card is never pushed unless the main
// conversation escalates it.
func TestQuietTaskAskIsNotPushedOnTimeout(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ctx := context.Background()
	w := proto.Session{SessionID: "worker-3", MachineID: "mac", Title: "整理材料", Cwd: "/code/doc", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()}
	list := append(append([]proto.Session(nil), e.agents...), w)
	e.sessions("mac", list...)
	e.f.setSessions("mac", list...)
	quiet, err := e.s.createTodo(ctx, "整理材料", "", "conv1", "")
	if err != nil || !quiet.Quiet {
		t.Fatalf("not a quiet task: %+v %v", quiet, err)
	}
	e.s.superviseTodo(ctx, quiet.ID, "conv1", nil, 0)
	mustDo(t, e.s.linkTodoAgent(ctx, quiet.ID, "mac", w.SessionID, w.Title, w.Cwd, "claude"))
	e.raise(askQuestion("ix1", "worker-3"))
	n := e.noticeWith("conv1", "interaction_id=ix1")
	if !strings.Contains(n, "signal=ask") {
		t.Fatalf("the main conversation's message:\n%s", n)
	}
	e.s.askTick(time.Now().Add(2 * askHoldFor))
	e.noticeWith("conv1", "再交给你处理")
	e.settle()
	if n := e.pushesOf("ix1"); n != 0 {
		t.Fatalf("a quiet task's card was pushed %d times", n)
	}
	if ix, ok := e.s.pendingIx("ix1"); !ok || !ix.Delegating {
		t.Fatalf("a quiet task's card left its supervisor: %+v %v", ix, ok)
	}
}

// A card the assistant is deciding on for the user (agents.delegate) is not the supervisor's to escalate: the
// delegation tells the user itself, once.
func TestEscalateLeavesADelegatedCard(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	on := true
	e.f.mu.Lock()
	e.f.hello.Agents.Delegate.Enabled = &on
	e.f.mu.Unlock()
	release := make(chan struct{})
	e.s.delegateHook = func(context.Context, DelegateParams) (DelegateResult, error) {
		<-release
		return DelegateResult{Ask: &proto.Delegate{Reason: "要你定"}}, nil
	}
	// Waiting for the user's decision already: its cards are not routed.
	if _, _, err := e.s.updateSupervision(context.Background(), e.todo.ID, func(v *Supervision) bool { v.State = reviewNeedsUser; return true }); err != nil {
		t.Fatal(err)
	}
	e.raise(askQuestion("ix1", "worker-1"))
	waitFor(t, "the delegation", func() bool { ix, ok := e.shown("ix1"); return ok && ix.Delegating })
	if _, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "recommend": "proceed", "todo_id": e.todo.ID, "reason": "x"}); err == nil {
		t.Fatal("escalated a card the assistant is deciding on")
	}
	close(release)
	waitFor(t, "the push", func() bool { return e.pushesOf("ix1") == 1 })
	e.settle()
	if n := e.pushesOf("ix1"); n != 1 {
		t.Fatalf("pushed %d times", n)
	}
}

func TestAskEscalatePreservesLongMultiParagraphReason(t *testing.T) {
	database := todoTestDB(t)
	e := newRouteEnv(t, database, true)
	ix := askPermission("ix_long", "worker-1")
	_ = e.raise(ix)
	_ = e.noticeWith("lead1", "interaction_id=ix_long")
	para1 := "Context: " + strings.Repeat("a", 150)
	para2 := "Decision needed: " + strings.Repeat("b", 150)
	rawReason := "  " + para1 + "\r\n\r\n\r\n  " + para2 + "  \n"
	wantReason := para1 + "\n\n" + para2
	if _, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"todo_id":   e.todo.ID,
		"reason":    rawReason,
		"recommend": "Allow",
	}); err != nil {
		t.Fatalf("ask_escalate failed: %v", err)
	}
	waitFor(t, "the push", func() bool { return e.pushesOf("ix_long") == 1 })
	shown := e.lastShown("ix_long")
	if shown.Delegate == nil || shown.Delegate.Reason != wantReason {
		t.Fatalf("escalated reason = %q, want %q", shown.Delegate, wantReason)
	}
}

// newSideRouteEnv sets up a cross-machine environment where the assistant home
// machine ("server") hosts main ("conv1"), optional leader ("lead1"), and a
// live side conversation ("side1"), while workers run on a separate execution
// machine ("worker-box").
func newSideRouteEnv(t *testing.T, leaders bool, source string, sideSession *proto.Session) (*routeEnv, Todo) {
	t.Helper()
	e := newRouteEnv(t, nil, leaders)
	ctx := context.Background()
	e.f.known["side1"] = true
	convs := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
	}
	if sideSession != nil {
		convs = append(convs, *sideSession)
	}
	e.sessions("server", convs...)
	e.f.setSessions("server", convs...)
	e.d.add("worker-box", "WorkerBox")
	worker := proto.Session{
		SessionID: "remote-worker-1", MachineID: "worker-box",
		Title: "Remote worker", Cwd: "/code/remote", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC(),
	}
	e.sessions("worker-box", worker)
	e.f.setSessions("worker-box", worker)
	todo, err := e.s.createTodo(ctx, "Side conversation task", "Dispatched from side1 to worker-box", "side1", "")
	mustDo(t, err)
	mustDo(t, e.s.superviseTodo(ctx, todo.ID, "side1", []string{"tests pass"}, 30))
	if source != "" {
		_, _, err := e.s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
			v.Supervisor = "side1"
			v.SupervisorSource = source
			return true
		})
		mustDo(t, err)
	}
	mustDo(t, e.s.linkTodoAgent(ctx, todo.ID, "worker-box", worker.SessionID, worker.Title, worker.Cwd, "claude"))
	return e, todoNow(e.s, todo.ID)
}

func remoteAskPermission(id, session string) proto.Interaction {
	ix := askPermission(id, session)
	ix.MachineID = "worker-box"
	return ix
}

func remoteAskQuestion(id, session string) proto.Interaction {
	ix := askQuestion(id, session)
	ix.MachineID = "worker-box"
	return ix
}

func remoteAskPlan(id, session string) proto.Interaction {
	return proto.Interaction{
		ID: id, MachineID: "worker-box", SessionID: session, Kind: proto.IxPlan,
		ToolName: "ExitPlanMode", Plan: "1. Update route logic\n2. Run tests",
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(),
	}
}

func TestAskRoutesNonScreenCardsToLiveSideConversation(t *testing.T) {
	liveSide := func() *proto.Session {
		return &proto.Session{SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}
	}
	t.Run("offline_space_supervisor", func(t *testing.T) {
		e, _ := newSideRouteEnv(t, false, "plan", nil)
		spaceSupervised(e.s, "trip", "side1")
		ctx := t.Context()
		if space, known := e.s.conversationSpace(ctx, "side1"); space != "" || known {
			t.Fatalf("unexpected registration %q %v", space, known)
		}
		if space, _, known := e.s.contextSpace(ctx, ContextParams{SessionID: "side1"}, false); !known || space != "trip" {
			t.Fatal(space, known)
		}
		if got, _, _, ok := e.s.askLadder(ctx, remoteAskPermission("ix_offline", "remote-worker-1")); !ok || !slices.Equal(got, []string{"side1", "conv1"}) {
			t.Fatal(got)
		}
	})
	t.Run("USM01SpaceLadder", func(t *testing.T) {
		side := liveSide()
		side.Space = "trip"
		e, _ := newSideRouteEnv(t, false, "plan", side)
		spaceSupervised(e.s, "trip", "lead1")
		if got, _, _, ok := e.s.askLadder(t.Context(), remoteAskPermission("ix_trip", "remote-worker-1")); !ok || !slices.Equal(got, []string{"side1", "lead1", "conv1"}) {
			t.Fatal(got)
		}
	})
	t.Run("without_leaders_assigned_cross_machine", func(t *testing.T) {
		e, todo := newSideRouteEnv(t, false, "plan", liveSide())
		ctx := context.Background()

		// Cross-machine permission card routes to side1 with home=server.
		perm := remoteAskPermission("ix_side_perm", "remote-worker-1")
		ladder, todoID, home, ok := e.s.askLadder(ctx, perm)
		if !ok || !slices.Equal(ladder, []string{"side1"}) || todoID != todo.ID || home != "server" {
			t.Fatalf("askLadder(permission) = (%v, %q, %q, %v), want ([side1], %q, server, true)", ladder, todoID, home, ok, todo.ID)
		}
		permDone := e.raise(perm)
		pn := e.noticeWith("side1", "interaction_id="+perm.ID)
		if !strings.Contains(pn, "signal=ask") {
			t.Fatalf("side1 permission notice lacks signal=ask:\n%s", pn)
		}
		e.settle()
		if len(e.f.noticesTo("conv1")) != 0 {
			t.Fatalf("main conversation received side1 permission notice: %q", e.f.noticesTo("conv1"))
		}
		if e.pushesOf(perm.ID) != 0 || !e.lastShown(perm.ID).Delegating {
			t.Fatalf("routed permission pushed=%d delegating=%v", e.pushesOf(perm.ID), e.lastShown(perm.ID).Delegating)
		}
		// Assigned side task parks reminders on side1 rather than escalating to main.
		e.s.askTick(time.Now().Add(2 * askHoldFor))
		if r := e.noticeWith("side1", "再交给你处理"); !strings.Contains(r, "interaction_id="+perm.ID) {
			t.Fatalf("side1 did not receive quiet reminder:\n%s", r)
		}
		e.settle()
		if len(e.f.noticesTo("conv1")) != 0 {
			t.Fatalf("assigned side task permission escalated to main on hold timeout: %q", e.f.noticesTo("conv1"))
		}
		if _, err := runJSON(t, e.s, "side1", "interaction_answer", map[string]any{
			"machine": "worker-box", "session_id": "remote-worker-1", "interaction_id": perm.ID,
			"allow": true, "reason": "Within task scope",
		}); err != nil {
			t.Fatalf("side1 could not answer routed permission: %v", err)
		}
		if r := answerOf(t, permDone); r.Allow == nil || !*r.Allow || r.AnsweredBy != proto.AnsweredByAssistant {
			t.Fatalf("permission resolution = %+v, want assistant allow", r)
		}

		// Cross-machine question card routes to side1 and can be answered by side1.
		q := remoteAskQuestion("ix_side_q", "remote-worker-1")
		ladder, todoID, home, ok = e.s.askLadder(ctx, q)
		if !ok || !slices.Equal(ladder, []string{"side1"}) || todoID != todo.ID || home != "server" {
			t.Fatalf("askLadder(question) = (%v, %q, %q, %v), want ([side1], %q, server, true)", ladder, todoID, home, ok, todo.ID)
		}
		qDone := e.raise(q)
		qn := e.noticeWith("side1", "interaction_id="+q.ID)
		if !strings.Contains(qn, "signal=ask") {
			t.Fatalf("side1 question notice lacks signal=ask:\n%s", qn)
		}
		if _, err := runJSON(t, e.s, "side1", "interaction_answer", map[string]any{
			"machine": "worker-box", "session_id": "remote-worker-1", "interaction_id": q.ID,
			"answers": map[string]any{"用哪个分支？": "feat/x"}, "reason": "Feature branch",
		}); err != nil {
			t.Fatalf("side1 could not answer routed question: %v", err)
		}
		if r := answerOf(t, qDone); r.Answers["用哪个分支？"] != "feat/x" {
			t.Fatalf("question resolution = %+v", r)
		}
		e.settle()
		if len(e.f.noticesTo("conv1")) != 0 {
			t.Fatalf("main conversation received side1 question notice: %q", e.f.noticesTo("conv1"))
		}

		// side1 can escalate a routed card to the owner, without waking Main.
		escPerm := remoteAskPermission("ix_side_esc", "remote-worker-1")
		escDone := e.raise(escPerm)
		e.noticeWith("side1", "interaction_id="+escPerm.ID)
		if _, err := runJSON(t, e.s, "side1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
			"todo_id": todo.ID, "reason": "Owner sign-off required", "recommend": "Allow",
		}); err != nil {
			t.Fatalf("side1 could not escalate card: %v", err)
		}
		waitFor(t, "escalated card pushed to owner", func() bool { return e.pushesOf(escPerm.ID) == 1 })
		e.settle()
		failSupervisionIf(t, len(e.f.noticesTo("conv1")) != 0, "owner-facing card woke Main")
		allow := true
		mustDo(t, e.s.resolve(escPerm.ID, proto.Resolution{Allow: &allow}))
		answerOf(t, escDone)

		// Without leaders configured, an agent's plan still goes to its supervisor; six-class owner cards stay out.
		plan := remoteAskPlan("ix_side_plan_nolead", "remote-worker-1")
		if ladder, _, _, ok := e.s.askLadder(ctx, plan); !ok || !slices.Equal(ladder, []string{"side1"}) {
			t.Fatalf("askLadder(plan) without leaders = %v %v, want [side1]", ladder, ok)
		}
		delPerm := remoteAskPermission("ix_side_delete_nolead", "remote-worker-1")
		delPerm.ToolInput = nil // Use the deletion summary, not the fixture's unrelated git push command.
		delPerm.Summary = "delete production data"
		if _, _, _, ok := e.s.askLadder(ctx, delPerm); ok {
			t.Fatal("askLadder routed six-class delete permission when assistant.leaders is empty")
		}
	})
	t.Run("with_leaders_assigned_permission_question_and_plan", func(t *testing.T) {
		e, todo := newSideRouteEnv(t, true, "plan", liveSide())
		ctx := context.Background()
		for _, ix := range []proto.Interaction{
			remoteAskPermission("ix_side_l_perm", "remote-worker-1"),
			remoteAskQuestion("ix_side_l_q", "remote-worker-1"),
			remoteAskPlan("ix_side_l_plan", "remote-worker-1"),
		} {
			ladder, todoID, home, ok := e.s.askLadder(ctx, ix)
			if !ok || !slices.Equal(ladder, []string{"side1"}) || todoID != todo.ID || home != "server" {
				t.Fatalf("askLadder(%s) = (%v, %q, %q, %v), want ([side1], %q, server, true)", ix.Kind, ladder, todoID, home, ok, todo.ID)
			}
		}

		// End-to-end plan approval handled by side1 without waking main or lead1.
		plan := remoteAskPlan("ix_side_plan_live", "remote-worker-1")
		planDone := e.raise(plan)
		pn := e.noticeWith("side1", "interaction_id="+plan.ID)
		if !strings.Contains(pn, "signal=ask") {
			t.Fatalf("side1 plan notice lacks signal=ask:\n%s", pn)
		}
		e.settle()
		if len(e.f.noticesTo("conv1")) != 0 || len(e.f.noticesTo("lead1")) != 0 {
			t.Fatalf("plan card leaked to main=%q or lead1=%q", e.f.noticesTo("conv1"), e.f.noticesTo("lead1"))
		}
		if _, err := runJSON(t, e.s, "side1", "interaction_answer", map[string]any{
			"machine": "worker-box", "session_id": "remote-worker-1", "interaction_id": plan.ID,
			"allow": true, "reason": "Plan looks solid",
		}); err != nil {
			t.Fatalf("side1 could not approve routed plan: %v", err)
		}
		if r := answerOf(t, planDone); r.Approve == nil || !*r.Approve || r.AnsweredBy != proto.AnsweredByAssistant {
			t.Fatalf("plan resolution = %+v, want assistant approval", r)
		}

		// Existing leader-supervised task still routes to lead1 (unassigned in newRouteEnv -> [lead1, conv1]).
		if ladder, _, _, ok := e.s.askLadder(ctx, askPermission("ix_existing_lead", "worker-1")); !ok || !slices.Equal(ladder, []string{"lead1", "conv1"}) {
			t.Fatalf("leader task ladder = (%v, %v), want [lead1 conv1]", ladder, ok)
		}
	})
}

func TestAskSideConversationFallbacksAndEdgeCases(t *testing.T) {
	now := time.Now().UTC()
	deletedSide := proto.Session{SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}
	deletedSide.SetDeleted(true)
	markArchived := func(e *routeEnv, id string) {
		mustDo(t, e.s.archive().SaveBeside(context.Background(), archive.NewEntry("server", id, now, titleByUser), nil, func(map[string]any) error { return nil }))
	}

	fallbackCases := []struct {
		name    string
		session *proto.Session
		setup   func(t *testing.T, e *routeEnv)
		want    []string
	}{
		{
			name:    "archived_in_store",
			session: &proto.Session{SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
			setup:   func(_ *testing.T, e *routeEnv) { markArchived(e, "side1") },
			want:    []string{"conv1"},
		},
		{
			name:    "archived_on_node",
			session: &proto.Session{SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true, Archived: true, Status: proto.StatusIdle},
			want:    []string{"conv1"},
		},
		{
			name:    "deleted_on_node",
			session: &deletedSide,
			want:    []string{"conv1"},
		},
		{
			name:    "non_assistant_session",
			session: &proto.Session{SessionID: "side1", MachineID: "server", Cwd: "/code/app", Assistant: false, Status: proto.StatusIdle},
			want:    []string{"conv1"},
		},
		{
			name:    "missing_from_complete_inventory",
			session: nil,
			want:    []string{"conv1"},
		},
		{
			// Custody: a conversation in a space supervises the tasks it dispatched.
			name:    "space_conversation_supervises",
			session: &proto.Session{SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true, Space: "health", Status: proto.StatusIdle},
			want:    []string{"side1", "conv1"},
		},
		{
			name: "runtime_without_supervision_policy",
			session: &proto.Session{
				SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true,
				SourceKind: proto.SourceRuntime, Status: proto.StatusIdle,
			},
			want: []string{"conv1"},
		},
		{
			name: "runtime_with_supervision_policy",
			session: &proto.Session{
				SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true,
				SourceKind: proto.SourceRuntime, Capabilities: &proto.SessionCapabilities{SupervisionPolicy: true}, Status: proto.StatusIdle,
			},
			want: []string{"side1"},
		},
		{
			name:    "former_main_conversation",
			session: &proto.Session{SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
			setup: func(t *testing.T, e *routeEnv) {
				setSettings(t, e.s, func(v *Settings) {
					v.Former = []FormerMain{{MachineID: "server", SessionID: "side1", Until: now}}
				})
			},
			want: []string{"conv1"},
		},
	}

	for _, tc := range fallbackCases {
		t.Run(tc.name, func(t *testing.T) {
			e, todo := newSideRouteEnv(t, true, "plan", tc.session)
			if tc.setup != nil {
				tc.setup(t, e)
			}
			ctx := context.Background()
			for _, ix := range []proto.Interaction{
				remoteAskPermission("ix_fb_perm_"+tc.name, "remote-worker-1"),
				remoteAskQuestion("ix_fb_q_"+tc.name, "remote-worker-1"),
				remoteAskPlan("ix_fb_plan_"+tc.name, "remote-worker-1"),
			} {
				ladder, todoID, home, ok := e.s.askLadder(ctx, ix)
				if !ok || !slices.Equal(ladder, tc.want) || todoID != todo.ID || home != "server" {
					t.Fatalf("askLadder(%s) = (%v, %q, %q, %v), want (%v, %q, server, true)", ix.Kind, ladder, todoID, home, ok, tc.want, todo.ID)
				}
			}
		})
	}

	t.Run("transient_home_machine_disconnect", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			source string
			want   []string
		}{
			{name: "assigned_preserves_side", source: "plan", want: []string{"side1"}},
			{name: "unassigned_falls_back_to_main", source: "", want: []string{"conv1"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				side := &proto.Session{SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}
				e, todo := newSideRouteEnv(t, false, tc.source, side)
				// Clear cached home-machine sessions and mark the home machine down to simulate
				// a transient home-machine disconnect (so s.session misses and s.device reports offline).
				e.sessions("server")
				e.f.setSessions("server")
				e.f.mu.Lock()
				if e.f.down == nil {
					e.f.down = map[string]bool{}
				}
				e.f.down["server"] = true
				e.f.mu.Unlock()
				e.f.answerNode(DeviceSessionGet, func(machine string, _ json.RawMessage) (any, error) {
					if machine == "server" {
						return nil, errors.New("node temporarily disconnected")
					}
					return map[string]any{"ok": false}, nil
				})
				ctx := context.Background()
				for _, ix := range []proto.Interaction{
					remoteAskPermission("ix_disc_perm_"+tc.name, "remote-worker-1"),
					remoteAskQuestion("ix_disc_q_"+tc.name, "remote-worker-1"),
				} {
					ladder, todoID, home, ok := e.s.askLadder(ctx, ix)
					if !ok || !slices.Equal(ladder, tc.want) || todoID != todo.ID || home != "server" {
						t.Fatalf("askLadder(%s) = (%v, %q, %q, %v), want (%v, %q, server, true)", ix.Kind, ladder, todoID, home, ok, tc.want, todo.ID)
					}
				}
			})
		}
	})

	t.Run("unassigned_side_escalates_to_main_on_timeout", func(t *testing.T) {
		side := &proto.Session{SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}
		e, todo := newSideRouteEnv(t, false, "", side)
		ctx := context.Background()
		perm := remoteAskPermission("ix_side_unassigned", "remote-worker-1")
		ladder, todoID, home, ok := e.s.askLadder(ctx, perm)
		if !ok || !slices.Equal(ladder, []string{"side1", "conv1"}) || todoID != todo.ID || home != "server" {
			t.Fatalf("askLadder = (%v, %q, %q, %v), want ([side1 conv1], %q, server, true)", ladder, todoID, home, ok, todo.ID)
		}
		e.raise(perm)
		e.noticeWith("side1", "interaction_id="+perm.ID)
		e.settle()
		if len(e.f.noticesTo("conv1")) != 0 {
			t.Fatalf("main was told before askHoldFor expired: %q", e.f.noticesTo("conv1"))
		}
		e.s.askTick(time.Now().Add(2 * askHoldFor))
		mn := e.noticeWith("conv1", "interaction_id="+perm.ID)
		if !strings.Contains(mn, "signal=ask") {
			t.Fatalf("main did not receive escalated ask notice:\n%s", mn)
		}
	})

	t.Run("self_ask_guard_never_waits_on_side_conversation", func(t *testing.T) {
		side := &proto.Session{SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}
		e, todo := newSideRouteEnv(t, true, "plan", side)
		ctx := context.Background()
		mustDo(t, e.s.linkTodoAgent(ctx, todo.ID, "server", "side1", "Side self", assistantHome, "claude"))
		for _, ix := range []proto.Interaction{
			selfPermission("ix_side_self_perm", "side1"),
			{
				ID: "ix_side_self_q", MachineID: "server", SessionID: "side1", Kind: proto.IxQuestion,
				Questions: []proto.Question{{Question: "Proceed?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
				CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			},
		} {
			if ladder, _, _, ok := e.s.askLadder(ctx, ix); ok {
				if slices.Contains(ladder, "side1") {
					t.Fatalf("askLadder(%s) returned self in ladder: %v", ix.Kind, ladder)
				}
				t.Fatalf("assigned side self-ask should not route, got ladder=%v", ladder)
			}
		}
	})

	t.Run("archive_handover_transfers_pending_side_ask_to_main", func(t *testing.T) {
		side := &proto.Session{SessionID: "side1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}
		e, _ := newSideRouteEnv(t, false, "plan", side)
		ctx := context.Background()
		perm := remoteAskPermission("ix_side_handover", "remote-worker-1")
		e.raise(perm)
		e.noticeWith("side1", "interaction_id="+perm.ID)
		e.settle()
		if len(e.f.noticesTo("conv1")) != 0 {
			t.Fatalf("main received notice before archive handover: %q", e.f.noticesTo("conv1"))
		}
		markArchived(e, "side1")
		e.s.handOverArchivedSide(ctx, "side1")
		mn := e.noticeWith("conv1", "interaction_id="+perm.ID)
		if !strings.Contains(mn, "signal=ask") {
			t.Fatalf("main did not receive handed-over ask after side archive:\n%s", mn)
		}
	})
}

// ask_escalate names the task as the model wrote it when no open supervised task has that id: the id is looked up
// trimmed, and the error keeps its spaces (the same words as before the arguments were parsed on their own).
func TestAskEscalateUnknownTaskEchoesTheRawID(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	_, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "recommend": "proceed", "todo_id": " missing ", "reason": "x"})
	if err == nil || err.Error() != "no open supervised task  missing " {
		t.Fatalf("got %v", err)
	}
	if _, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "recommend": "proceed", "todo_id": "a", "interaction_id": "b", "reason": "x"}); err == nil ||
		err.Error() != "provide exactly one of todo_id and interaction_id" {
		t.Fatalf("got %v", err)
	}
}

func TestPermissionApprovalDoesNotPolluteTodoDecisionsWhileAskUserQuestionDoes(t *testing.T) {
	database := newHeldRestartStore()
	e := newRouteEnv(t, database, true)
	ctx := context.Background()

	perm := askPermission("ix-perm-1", "worker-1")
	perm.CanAttachReceipt = true
	ansPerm := e.raise(perm)
	e.watchAttribution(perm.ID, nil, 0)
	sent, err := e.s.answeredApproval(ctx, e.todo.ID, "lead1", perm, true, "safe read command")
	if err != nil {
		t.Fatalf("answeredApproval: %v", err)
	}
	if !sent {
		t.Fatal("expected attribution receipt for IxPermission")
	}
	_ = answerOf(t, ansPerm)

	screenPerm := proto.Interaction{
		ID:        "ix-screen-perm",
		MachineID: "mac",
		SessionID: "worker-1",
		Kind:      proto.IxScreen,
		CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: "Allow Bash command?",
			Command:  "git status",
			Options: []screen.Option{
				{Key: "1", Label: "Yes"},
				{Key: "2", Label: "No"},
			},
		},
	}
	ansScreenPerm := e.raise(screenPerm)
	if err := e.s.answeredScreen(ctx, e.todo.ID, "lead1", screenPerm, screenPerm.Dialog.Options[0], "routine read"); err != nil {
		t.Fatalf("answeredScreen permission: %v", err)
	}
	_ = answerOf(t, ansScreenPerm)

	list, err := database.ListTodoDecisions(ctx, e.todo.ID, false)
	if err != nil {
		t.Fatalf("ListTodoDecisions after approvals: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("permission approvals should not pollute todo_decisions, got %+v", list)
	}

	screenQ := proto.Interaction{
		ID:        "ix-screen-q",
		MachineID: "mac",
		SessionID: "worker-1",
		Kind:      proto.IxScreen,
		CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: "Which schema layout should we keep?",
			Options: []screen.Option{
				{Key: "1", Label: "Normalized"},
				{Key: "2", Label: "Denormalized"},
			},
		},
	}
	ansScreenQ := e.raise(screenQ)
	if err := e.s.answeredScreen(ctx, e.todo.ID, "lead1", screenQ, screenQ.Dialog.Options[0], "fits existing queries"); err != nil {
		t.Fatalf("answeredScreen question: %v", err)
	}
	_ = answerOf(t, ansScreenQ)

	qIx := askQuestion("ix-askuser-1", "worker-1")
	qIx.ToolName = "AskUserQuestion"
	qIx.TodoID = wireids.TodoID(e.todo.ID)
	e.s.cardDecisions(ctx, qIx, proto.Resolution{Answers: map[string]string{"用哪个分支？": "main"}}, "resolved")

	list, err = database.ListTodoDecisions(ctx, e.todo.ID, false)
	if err != nil {
		t.Fatalf("ListTodoDecisions after questions: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 question decisions (IxScreen option + AskUserQuestion), got %d: %+v", len(list), list)
	}
	if list[0].SourceMessage != "ix-screen-q" && list[1].SourceMessage != "ix-screen-q" {
		t.Fatalf("missing IxScreen option decision in %+v", list)
	}
	if list[0].SourceMessage != "ix-askuser-1" && list[1].SourceMessage != "ix-askuser-1" {
		t.Fatalf("missing AskUserQuestion decision in %+v", list)
	}
}
