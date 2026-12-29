//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const askLaterContext = `{"title":"Rollout comparison","fallback":"Canary covers one region.","sections":[{"items":[{"type":"text","text":"One region"}]}]}`

var askLaterWithContext = `{"context_view": ` + askLaterContext + `,` + askLaterArgs[1:]

const askLaterBody = "**Rollout draft**\n\nPilot one region."

var askLaterWithBody = strings.Replace(askLaterWithContext, `"header":`, `"body":"**Rollout draft**\n\nPilot one region.","body_format":"markdown","header":`, 1)

func checkAskMessages(t *testing.T, e *askTodoEnv, count int, want string) {
	t.Helper()
	got := e.told("c1x1x1")
	failSupervisionIf(t, len(got) != count || want != "" && !strings.Contains(got[0], want), "got %q, want %d messages containing %q", got, count, want)
}

// With wait false the card keeps its usual expiry and sends exactly one answer back to the conversation (#4928).
func TestAskUserNoWaitReturnsAtOnceAndTheAnswerComesAsAMessage(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	ix, text := e.askLater(askLaterArgs)
	mustContain(t, "tool result", text, ix.ID, "did not wait", "new message", "end this turn")
	if ix.ToolName != "ask_user" || ix.Kind != proto.IxQuestion || !ix.CanCancel || !ix.NoHandBack || !ix.Resumable || len(ix.Questions) != 1 ||
		ix.SessionID != "c1x1x1" || ix.SessionTitle != "Release chat" {
		t.Fatalf("card %+v", ix)
	}
	wait := ix.ExpiresAt.Sub(ix.CreatedAt)
	failSupervisionIf(t, wait != askUserWait, "the card waits %v, want %v as a waiting ask_user's", wait, askUserWait)
	checkAskMessages(t, e, 0, "")
	e.mustEnd(ix.ID, `{"answers":{"Merge the release PR now?":"Wait"}}`)
	got := e.told("c1x1x1")
	failSupervisionIf(t, len(got) != 1, "%d messages to the conversation, want 1: %q", len(got), got)
	src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: got[0]})
	failSupervisionIf(t, src == nil || src.Kind != proto.SourceNotice || !src.OwnerSubscribed || src.OwnerQuoted, "owner answer lost its provenance in the transcript: %+v", src)
	when := ix.CreatedAt.In(e.s.location(context.Background())).Format("01-02 15:04")
	mustContain(t, "answer", got[0], when, "Merge the release PR now? → Wait", "wait: false")
	failSupervisionIf(t, len(e.s.pendingQuestions()) != 0, "the question is still out")
	var re *rpc.Error
	if err := e.end(ix.ID, `{"answers":{"Merge the release PR now?":"Merge (Recommended)"}}`); !errors.As(err, &re) || re.Code != assistantwire.CodeGone {
		t.Fatalf("a second answer: %v, want gone", err)
	}
	checkAskMessages(t, e, 1, "")
	list := e.askTodos()
	failSupervisionIf(t, len(list) != 0, "an answered question made a to-do: %+v", list)
}

func TestAskUserWaitTrueStillHoldsTheTurn(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan string, 1)
	go func() {
		text, _ := e.s.toolAskUser(ctx, "server", "c1x1x1", json.RawMessage(strings.Replace(askLaterWithContext, `"wait":false`, `"wait":true`, 1)))
		done <- text
	}()
	var ix proto.Interaction
	waitFor(t, "the question out", func() bool {
		qs := e.s.pendingQuestions()
		if len(qs) == 1 {
			ix = qs[0]
		}
		return len(qs) == 1
	})
	select {
	case text := <-done:
		t.Fatalf("returned before the answer: %q", text)
	case <-time.After(50 * time.Millisecond):
	}
	if ix.Resumable || string(ix.ContextView) != askLaterContext || strings.Contains(string(ix.ToolInput), "context_view") {
		t.Errorf("waiting card is resumable or its evidence is missing or duplicated: %+v", ix)
	}
	e.mustEnd(ix.ID, `{"answers":{"Merge the release PR now?":"Wait"}}`)
	mustContain(t, "tool result", <-done, "The user answered")
	checkAskMessages(t, e, 0, "")
}

// An answer that comes while the conversation is on a turn waits in its queue and goes when the turn ends.
func TestAskUserNoWaitAnswerQueuesBehindARunningTurn(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	ix, _ := e.askLater(askLaterArgs)
	e.sessions("server", proto.Session{SessionID: "m1", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c1x1x1", Title: "Release chat", Assistant: true, Status: proto.StatusWorking})
	e.mustEnd(ix.ID, `{"answers":{"Merge the release PR now?":"Wait"}}`)
	checkAskMessages(t, e, 0, "")
	if n := e.s.queuedFor("c1x1x1"); n != 1 {
		t.Fatalf("%d queued, want 1", n)
	}
	failSupervisionIf(t, len(e.s.pendingQuestions()) != 0, "the question is still out while its answer waits in the queue")
	e.sessions("server", proto.Session{SessionID: "m1", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c1x1x1", Title: "Release chat", Assistant: true, Status: proto.StatusIdle})
	waitFor(t, "the answer delivered", func() bool { return len(e.told("c1x1x1")) == 1 })
	checkAskMessages(t, e, 1, "→ Wait")
}

// A card closed without an answer (dismissed, or cancelled with its close button) is told once, as closed, and makes
// no to-do.
func TestAskUserNoWaitClosedCardIsToldOnce(t *testing.T) {
	for _, c := range []struct{ name, answer string }{
		{"dismissed", `{"dismiss":true}`},
		{"cancelled", `{"cancel":true}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newAskTodoEnv(t, nil)
			ix, _ := e.askLater(askLaterArgs)
			e.mustEnd(ix.ID, c.answer)
			_ = e.end(ix.ID, c.answer) // handed over again: gone
			got := e.told("c1x1x1")
			failSupervisionIf(t, len(got) != 1, "%d messages, want 1: %q", len(got), got)
			failSupervisionIf(t, !strings.Contains(got[0], "Merge the release PR now?") || !strings.Contains(got[0], "没有得到回答") || strings.Contains(got[0], "→"), "message:\n%s", got[0])
			if src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: got[0]}); src != nil && src.OwnerSubscribed {
				t.Fatalf("unanswered close marked as owner-visible: %+v", src)
			}
			if list := e.askTodos(); len(list) != 0 {
				t.Fatalf("to-dos: %+v", list)
			}
		})
	}
}

func TestAskUserNoWaitExpiredCardBecomesATodoAndSaysSo(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	ix, _ := e.askLater(askLaterWithContext)
	e.mustEnd(ix.ID, `{"dismiss":true,"reason":"`+proto.DismissedExpired+`"}`)
	todo := e.onlyAskTodo()
	failSupervisionIf(t, todo.ID != askTodoID(ix) || todo.Title != "Merge the release PR now?" || !strings.Contains(todo.Notes, "Canary covers one region."), "to-do %+v", todo)
	got := e.told("c1x1x1")
	failSupervisionIf(t, len(got) != 1 || !strings.Contains(got[0], todo.ID) || !strings.Contains(got[0], "Merge the release PR now?"), "told %q", got)
	if src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: got[0]}); src != nil && src.OwnerSubscribed {
		t.Fatalf("expiry marked as owner-visible: %+v", src)
	}
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
	waitFor(t, "told the to-do was closed", func() bool { return len(e.told("c1x1x1")) == 2 })
}

// Writing in the conversation leaves a no-wait question available for one answer.
func TestAskUserNoWaitCardStaysWhenTheUserWritesInTheChat(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	ix, _ := e.askLater(askLaterArgs)
	e.s.UserSpoke(context.Background(), SessionRef{MachineID: "server", SessionID: "c1x1x1"})
	qs := e.s.pendingQuestions()
	failSupervisionIf(t, len(qs) != 1 || qs[0].ID != ix.ID, "the question was taken back: %+v", qs)
	checkAskMessages(t, e, 0, "")
	e.mustEnd(ix.ID, `{"answers":{"Merge the release PR now?":"Wait"}}`)
	checkAskMessages(t, e, 1, "→ Wait")
}

// With several questions, the message lists each answer given and says the others got none.
func TestAskUserNoWaitSaysWhichQuestionsGotNoAnswer(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	ix, _ := e.askLater(`{"why_owner":"priority","prior_decision":"none","new_context":"new case","wait":false,"questions":[{"question":"Merge?","recommend":"Yes","options":[{"label":"Yes"},{"label":"No"}]},` +
		`{"question":"Tag it?","recommend":"Yes","options":[{"label":"Yes"},{"label":"No"}]}]}`)
	e.mustEnd(ix.ID, `{"answers":{"Tag it?":"No"}}`)
	got := e.told("c1x1x1")
	failSupervisionIf(t, len(got) != 1 || !strings.Contains(got[0], "Tag it? → No") || strings.Contains(got[0], "Merge? →") || !strings.Contains(got[0], "没有答"), "told %q", got)
}

// A manager restart does not lose a no-wait question: the next manager reads it back from the assistant's settings,
// reports the same card (same id, so the queue claims it again instead of asking anew), and takes its answer. Once
// told, the record is gone.
func TestAskUserNoWaitSurvivesAManagerRestart(t *testing.T) {
	check := func(t *testing.T, st Store) {
		e := newAskTodoEnv(t, st)
		ix, _ := e.askLater(askLaterWithBody)
		var savedArgs struct {
			Questions []map[string]json.RawMessage `json:"questions"`
		}
		if err := json.Unmarshal(ix.ToolInput, &savedArgs); err != nil || len(savedArgs.Questions) != 1 ||
			savedArgs.Questions[0]["body"] != nil || savedArgs.Questions[0]["body_format"] != nil {
			t.Fatalf("saved arguments should keep the question without a duplicate body: %s, %v", ix.ToolInput, err)
		}
		again := newAskTodoEnv(t, st)
		qs := again.s.pendingQuestions()
		failSupervisionIf(t, len(qs) != 1 || qs[0].ID != ix.ID || !qs[0].Resumable || !qs[0].ExpiresAt.Equal(ix.ExpiresAt) || len(qs[0].Questions) != 1, "the restarted manager reports %+v, want card %s back", qs, ix.ID)
		q := qs[0].Questions[0]
		failSupervisionIf(t, q.Question != "Merge the release PR now?" || !strings.HasPrefix(q.Body, askLaterBody) || q.BodyFormat != "markdown", "restored question = %+v", q)
		view, _, err := wire.ParseContextView(qs[0].ContextView)
		failSupervisionIf(t, err != nil || view.Fallback != "Canary covers one region.", "restored context_view = %s, %v", qs[0].ContextView, err)
		again.mustEnd(ix.ID, `{"answers":{"Merge the release PR now?":"Wait"}}`)
		checkAskMessages(t, again, 1, "Merge the release PR now? → Wait")
		if qs := newAskTodoEnv(t, st).s.pendingQuestions(); len(qs) != 0 {
			t.Fatalf("an answered question is back after another restart: %+v", qs)
		}
	}
	t.Run("memory", func(t *testing.T) { check(t, &memStore{}) })
	t.Run("postgres", func(t *testing.T) { check(t, todoTestDB(t)) })
}

// A card whose time ran out while no manager was there is ended by the next one with a bare dismiss (the history says
// cancelled): it is an expiry all the same, so the question becomes a to-do and the conversation is told, instead of
// waiting for an answer that cannot come.
func TestAskUserNoWaitExpiredAcrossARestartIsResolved(t *testing.T) {
	st := &memStore{}
	e := newAskTodoEnv(t, st)
	old := askUserWait
	askUserWait = -time.Minute // its time is up by the time the next manager starts
	ix, _ := e.askLater(askLaterArgs)
	askUserWait = old
	again := newAskTodoEnv(t, st)
	if qs := again.s.pendingQuestions(); len(qs) != 1 {
		t.Fatalf("the restarted manager reports %+v", qs)
	}
	again.mustEnd(ix.ID, `{"dismiss":true}`)
	todo := again.onlyAskTodo()
	checkAskMessages(t, again, 1, todo.ID)
}

// An end that cannot be told (the conversation is gone and there is no main one) is not lost: the question stays out,
// the hand-over fails so it is tried again, and the retry says what was kept the first time, once.
func TestAskUserNoWaitEndIsToldAgainAfterAFailedSend(t *testing.T) {
	st := &memStore{}
	e := newAskTodoEnv(t, st)
	ix, _ := e.askLater(askLaterArgs)
	e.sessions("server", proto.Session{SessionID: "m1", Assistant: true, Status: proto.StatusIdle}) // the asker is gone
	setSettings(t, e.s, func(v *Settings) { v.Main = "" })
	if err := e.end(ix.ID, `{"answers":{"Merge the release PR now?":"Wait"}}`); err == nil {
		t.Fatal("an answer that went nowhere was taken")
	}
	if qs := e.s.pendingQuestions(); len(qs) != 1 {
		t.Fatalf("the question is gone though nobody was told: %+v", qs)
	}
	var kept []askLater
	if ok, err := st.Setting(context.Background(), askLaterKey, &kept); err != nil || !ok || len(kept) != 1 || !strings.Contains(kept[0].Message, "→ Wait") {
		t.Fatalf("record %+v, %v", kept, err)
	}
	setSettings(t, e.s, func(v *Settings) { v.Main = "m1" })
	// Handed over again (keepAnswer), whatever the hand-over says now: what was kept goes.
	e.mustEnd(ix.ID, `{"dismiss":true}`)
	if got := e.told("m1"); len(got) != 1 || !strings.Contains(got[0], "→ Wait") {
		t.Fatalf("the main conversation was told %q", got)
	}
	if ok, _ := st.Setting(context.Background(), askLaterKey, &kept); !ok || len(kept) != 0 {
		t.Fatalf("record after it was told: %+v", kept)
	}
}

// No more than askLaterMax questions asked without waiting are out at once.
func TestAskUserNoWaitIsBounded(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	for i := 0; i < askLaterMax; i++ {
		e.askLater(strings.Replace(askLaterArgs, "release PR", "release PR "+time.Duration(i).String(), 1))
	}
	if _, err := e.s.toolAskUser(context.Background(), "server", "c1x1x1", json.RawMessage(askLaterArgs)); err == nil ||
		!strings.Contains(err.Error(), "not asked") {
		t.Fatalf("one more: %v", err)
	}
	if qs := e.s.pendingQuestions(); len(qs) != askLaterMax {
		t.Fatalf("%d questions out", len(qs))
	}
}

// On the manager's own interaction queue the no-wait card is a card like any other (recorded, on the phone), it
// outlives its node's connection (no call waits on it there), and an answer given on the queue (an app, the watch, a
// Lark or channel card: they all resolve it) reaches the conversation as the message.
func TestAskUserNoWaitCardOnTheQueueIsAnsweredFromAnywhere(t *testing.T) {
	a := newAskRig(t)
	// The rig's hub reaches no node, so the message waits in the conversation's queue: queued is what waits there.
	queued := func(s *Service) string {
		var out []string
		for _, m := range queuedRelays(s, "s1") {
			if m.Tool == askAnswerTool {
				out = append(out, m.Text)
			}
		}
		return strings.Join(out, "\n----\n")
	}
	ix := a.askLater(t, a.s, askUserArgs)
	if status, _, _ := a.mem.InteractionOutcome(context.Background(), ix.ID); status != "pending" {
		t.Fatalf("history status %q, want pending", status)
	}
	a.s.NodeDetached("mac")
	_, up := a.s.pendingIx(ix.ID)
	failSupervisionIf(t, !up, "the node's connection ending took the card down")
	requireSupervisionOK(t, a.s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{"Push it to beta?": "Yes"}}))
	waitFor(t, "the answer on its way to the conversation", func() bool { return strings.Contains(queued(a.s), "Push it to beta? → Yes") })
	waitFor(t, "the question gone", func() bool { return len(a.s.pendingQuestions()) == 0 })
	if n := strings.Count(queued(a.s), "Push it to beta? → Yes"); n != 1 {
		t.Fatalf("the answer waits %d times:\n%s", n, queued(a.s))
	}

	// A manager started on the same history and settings while a card waits puts the same card back on its queue and
	// takes the answer.
	ix = a.askLater(t, a.s, strings.Replace(askUserArgs, "new fixture context", "A second beta build is ready", 1))
	next := withSettings(t, a.f, New(Options{Hub: a.f, Store: func() Store { return a.mem }, Logf: testLogf(t), Devices: hookDevs(a.d, a.nudgeRig)}))
	next.publish(context.Background())
	waitFor(t, "the card back on the new manager's queue", func() bool { _, up := next.pendingIx(ix.ID); return up })
	requireSupervisionOK(t, next.resolve(ix.ID, proto.Resolution{Answers: map[string]string{"Push it to beta?": "No"}}))
	waitFor(t, "the second answer on its way", func() bool { return strings.Contains(queued(next), "Push it to beta? → No") })
}

// A manager that starts over a store which kept the card pending takes it back with a grace period, as any resumable
// card (restoreInteractions): the record's question claims it, which calls the period off (its timer is stopped), so
// the card is not cancelled under the owner, and its answer still goes.
func TestAskUserNoWaitCardIsClaimedBackAfterARestart(t *testing.T) {
	a := newAskRig(t)
	ix := a.askLater(t, a.s, askUserArgs)
	next := withSettings(t, a.f, New(Options{Hub: a.f, Store: func() Store { return a.mem }, Logf: testLogf(t), Devices: hookDevs(a.d, a.nudgeRig)}))
	const grace = 2 * time.Second
	taken, lapsed := time.Now(), cardbooktest.PendAgain(&next.fleet.cards, ix, grace) // as restoreInteractions takes a resumable card back
	next.publish(context.Background())
	waitFor(t, "the grace period over", func() bool { return time.Since(taken) > grace+100*time.Millisecond })
	if lapsed.Load() {
		t.Fatal("the grace period ended the card: its question did not claim it")
	}
	_, up := next.pendingIx(ix.ID)
	failSupervisionIf(t, !up, "the card is gone though its question claimed it")
	requireSupervisionOK(t, next.resolve(ix.ID, proto.Resolution{Answers: map[string]string{"Push it to beta?": "Yes"}}))
	waitFor(t, "the question gone once its answer went", func() bool { return len(next.pendingQuestions()) == 0 })
}

func TestGoldenAskLater(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	setSettings(t, e.s, func(v *Settings) { v.Timezone = "UTC" })
	ix := proto.Interaction{ID: "ix_0a1b2c", ToolName: "ask_user", ToolInput: json.RawMessage(`{"why_owner":"priority"}`), CreatedAt: time.Date(2026, 11, 8, 15, 4, 0, 0, time.UTC),
		ExpiresAt: time.Now().Add(time.Hour), Questions: []proto.Question{{Question: "Merge the release PR now?"}, {Question: "Tag it?"}}}
	ctx := context.Background()
	golden(t, "ask_later.answered", e.s.renderAskLater(ctx, ix, proto.Resolution{Answers: map[string]string{"Merge the release PR now?": "Merge", "Tag it?": "No"}}))
	golden(t, "ask_later.answered_in_part", e.s.renderAskLater(ctx, ix, proto.Resolution{Answers: map[string]string{"Tag it?": "No"}}))
	golden(t, "ask_later.closed", e.s.renderAskLater(ctx, ix, proto.Resolution{Dismiss: true}))
}

func refuseAssistantAnswer(context.Context, DeviceCall) error {
	return &rpc.Error{Code: assistantwire.CodeAssistantStartFailed, Data: json.RawMessage(`{"reason":"origin_attestation_unavailable","delivered":"none"}`)}
}

func TestAskAnswerAgentDelivery(t *testing.T) {
	e := &askTodoEnv{&threadEnv{todoEnv: newTodoEnv(t, nil)}}
	c := proto.Session{SessionID: "c1x1x1", Agent: "codex", Cwd: "/code/app", Status: proto.StatusIdle}
	e.sessions("server", c)
	e.f.beforeNodeCall(DeviceAssistantSend, refuseAssistantAnswer)
	ix, _ := e.askLater(askLaterArgs)
	e.mustEnd(ix.ID, `{"answers":{"Merge the release PR now?":"Wait"}}`)
	got := sendOnces(e.f)
	failSupervisionIf(t, len(got) != 1 || e.s.queuedFor(c.SessionID) != 0, "session sends = %d, queued = %d", len(got), e.s.queuedFor(c.SessionID))
	p := got[0]
	text, _ := p["text"].(string)
	src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: text})
	failSupervisionIf(t, p["session_id"] != c.SessionID || p["client_msg_id"] == nil || p["origin_known"] == true || !strings.Contains(text, "→ Wait") || src == nil || !src.OwnerSubscribed, "wrong answer envelope: %v", p)
}

func TestAskAnswerAgentRestart(t *testing.T) {
	t.Run("delivered", func(t *testing.T) { checkAgentAnswer(t, "", false, 1) })
	t.Run("unconfirmed", func(t *testing.T) { checkAgentAnswer(t, assistantwire.CodeChannelSendInDoubt, false, 2) })
	t.Run("stopped", func(t *testing.T) { checkAgentAnswer(t, proto.CodeAgentStopped, false, 1) })
	t.Run("stopped approval", func(t *testing.T) { checkAgentAnswer(t, proto.CodeAgentStopped, true, 1) })
}

func checkAgentAnswer(t *testing.T, code string, approval bool, want int) {
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	c := reviewWorker(proto.StatusIdle)
	msg := relayMsg{Tool: askAnswerTool, From: "question", Text: "answer", Owner: true, OnceID: "saved-answer", At: time.Now().UTC().Add(-48 * time.Hour)}
	if approval {
		msg.From, msg.Owner = approvalResultFrom+"watch", false
		msg.ApprovalResultMarker = prompts.ApprovalResultMarker("watch", "approved", "approval", "park_watch")
	}
	requireSupervisionOK(t, st.PutSetting(t.Context(), relayKey, relayState{Queue: map[string][]relayMsg{c.SessionID: {msg}}}))
	s, f, todo := newSupervisedServiceOn(t, st)
	f.setSessions(c.MachineID, c)
	f.beforeNodeCall(DeviceAssistantSend, refuseAssistantAnswer)
	if code != "" {
		f.answerNode(DeviceSessionSendOnce, func(string, json.RawMessage) (any, error) { return nil, &rpc.Error{Code: code} })
	}
	park := func() error { _, err := reviewErr(s, todo.ID, waitingPark()); return err }
	settled := func() bool {
		return s.taskAgentSettledIn(todo, []proto.Session{c}, c) && !sessionBlocksResumed(t.Context(), s, c, time.Now())
	}
	failSupervisionIf(t, s.queuedFor(c.SessionID) != 1 || settled() || park() == nil, "pending answer did not block settlement and parking")
	drainRelayTest(t, s, c)
	for look := 1; code == assistantwire.CodeChannelSendInDoubt && look < relayLookLimit; look++ {
		advanceRelayLook(t, s, c.SessionID, look)
		drainRelayTest(t, s, c)
	}
	got := sendOnces(f)
	failSupervisionIf(t, len(got) != want || got[0]["client_msg_id"] != msg.OnceID || got[want-1]["client_msg_id"] != msg.OnceID, "unexpected delivery attempts: %v", got)
	ready, parked := settled(), park()
	failSupervisionIf(t, s.queuedFor(c.SessionID) != 0 || !ready || parked != nil, "queued=%d, settled=%t, park=%v", s.queuedFor(c.SessionID), ready, parked)
	var saved relayState
	_, err := st.Setting(t.Context(), relayKey, &saved)
	requireSupervisionOK(t, err)
	failSupervisionIf(t, len(saved.Queue[c.SessionID]) != 0, "answer survived retirement")
}
