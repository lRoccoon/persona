package collab

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// fakeTransport answers each member with a function of its prompt; a member listed in block holds its turn until the
// turn's context ends, then answers anyway (a reply that was already on its way).
type fakeTransport struct {
	mu        sync.Mutex
	answers   map[collabwire.ParticipantID]string
	block     map[collabwire.ParticipantID]bool
	started   chan collabwire.ParticipantID
	dispatch  []collabwire.ParticipantID
	prompts   map[collabwire.ParticipantID]string
	cancelled []collabwire.GroupTurnID
}

func newFakeTransport() *fakeTransport {
	return &fakeTransport{answers: map[collabwire.ParticipantID]string{}, block: map[collabwire.ParticipantID]bool{},
		started: make(chan collabwire.ParticipantID, 16), prompts: map[collabwire.ParticipantID]string{}}
}

func (f *fakeTransport) DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	id := req.Member.ParticipantID
	f.mu.Lock()
	f.dispatch = append(f.dispatch, id)
	f.prompts[id] = req.Prompt
	answer, block := f.answers[id], f.block[id]
	f.mu.Unlock()
	f.started <- id
	if block {
		<-ctx.Done()
		if answer == "" {
			return collabwire.TurnDispatchOutput{}, ctx.Err()
		}
	}
	return collabwire.TurnDispatchOutput{Text: answer}, nil
}

func (f *fakeTransport) CancelTurn(_ context.Context, _ collabwire.GroupMember, permit collabwire.TurnPermit) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, permit.TurnID)
	return nil
}

func (f *fakeTransport) dispatched() []collabwire.ParticipantID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]collabwire.ParticipantID(nil), f.dispatch...)
}

func newRelayGroup(t *testing.T, eng *Engine) collabwire.GroupID {
	t.Helper()
	ctx := context.Background()
	g, err := eng.CreateGroup(ctx, collabwire.CreateGroupRequest{Name: "Relay", Topic: "Ship it"})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []collabwire.AddMemberRequest{
		{ParticipantID: "owner", DisplayName: "Owner", Kind: collabwire.ParticipantKindHuman, Role: collabwire.GroupMemberRoleOwner,
			Binding: collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindHumanDevice}},
		{ParticipantID: "codex", DisplayName: "Codex", Kind: collabwire.ParticipantKindCodingAgent, Role: collabwire.GroupMemberRoleMember,
			Binding: collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindCodingA2a,
				AgentRef: &wireids.AgentRef{Machine: "mac-1", Session: "sess-codex"}}},
		{ParticipantID: "verifier", DisplayName: "Verifier", Kind: collabwire.ParticipantKindPersonaAgent, Role: collabwire.GroupMemberRoleReviewer,
			Binding: collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindPersonaConversation, ConversationID: "conv-verifier"}},
		{ParticipantID: "pal", DisplayName: "Pal", Kind: collabwire.ParticipantKindPersonalAgent, Role: collabwire.GroupMemberRoleMember,
			Binding: collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindEnsembleRelay, ConversationID: "pal-1"}},
	} {
		m.GroupID = g.ID
		if _, err := eng.AddMember(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	return g.ID
}

func startExecutor(t *testing.T, eng *Engine, tr TurnTransport) *Executor {
	t.Helper()
	x := NewExecutor(eng, tr, t.Logf)
	x.Start()
	t.Cleanup(x.Close)
	return x
}

func waitStarted(t *testing.T, f *fakeTransport, want collabwire.ParticipantID) {
	t.Helper()
	select {
	case got := <-f.started:
		if got != want {
			t.Fatalf("dispatched %s, want %s", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s's turn", want)
	}
}

func TestExecutorRelaysExplicitMentionsOneAnswerEach(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(NewMemoryStore())
	groupID := newRelayGroup(t, eng)
	f := newFakeTransport()
	f.answers["codex"] = "Patch ready. @verifier please run the tests."
	f.answers["verifier"] = "All green."
	x := startExecutor(t, eng, f)

	if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@codex implement the fix"}); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, f, "codex")
	waitStarted(t, f, "verifier")
	x.Wait()

	if got := f.dispatched(); len(got) != 2 {
		t.Fatalf("dispatched %v, want codex then verifier once each", got)
	}
	f.mu.Lock()
	prompt := f.prompts["verifier"]
	f.mu.Unlock()
	if !strings.Contains(prompt, "Patch ready.") || !strings.Contains(prompt, "@codex") && !strings.Contains(prompt, "Codex") {
		t.Fatalf("verifier's prompt lacks the group's context:\n%s", prompt)
	}
	msgs, _, _, _ := eng.ListGroupMessages(ctx, groupID, 0, 0, 50)
	var fromCodex, fromVerifier *collabwire.GroupMessage
	for i := range msgs {
		switch msgs[i].SenderID {
		case "codex":
			fromCodex = &msgs[i]
		case "verifier":
			fromVerifier = &msgs[i]
		}
	}
	if fromCodex == nil || fromVerifier == nil || fromCodex.RunID == "" || fromCodex.TurnID == "" || fromVerifier.RunID != fromCodex.RunID {
		t.Fatalf("answers not filed under their run and turn: %+v / %+v", fromCodex, fromVerifier)
	}
	g, _ := eng.GetGroup(ctx, groupID)
	if g.ActiveRunID != "" {
		t.Fatalf("run still active after the last answer: %s", g.ActiveRunID)
	}

	// Reactions and reads wake nobody.
	if _, err := eng.ToggleReaction(ctx, collabwire.ToggleReactionRequest{GroupID: groupID, MessageID: fromVerifier.ID, ActorID: "owner", Key: "thumbsup"}); err != nil {
		t.Fatal(err)
	}
	if err := eng.MarkGroupRead(ctx, groupID, "owner", fromVerifier.Position); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "thanks all"}); err != nil {
		t.Fatal(err)
	}
	x.Wait()
	if got := f.dispatched(); len(got) != 2 {
		t.Fatalf("a reaction, a read or a plain message dispatched a turn: %v", got)
	}
}

func TestExecutorPauseQuarantinesLateReplyWithoutWakingNext(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(NewMemoryStore())
	groupID := newRelayGroup(t, eng)
	f := newFakeTransport()
	f.answers["codex"] = "@verifier late Codex patch ready"
	f.block["codex"] = true
	f.answers["verifier"] = "should never run"
	x := startExecutor(t, eng, f)

	res, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@codex implement, then @verifier test"})
	if err != nil || res.Run == nil {
		t.Fatalf("post: %+v %v", res, err)
	}
	waitStarted(t, f, "codex")
	before, _ := eng.GetGroup(ctx, groupID)
	if _, _, err := eng.PauseRun(ctx, groupID, res.Run.ID, "owner", "hold on"); err != nil {
		t.Fatal(err)
	}
	x.Wait()

	after, _ := eng.GetGroup(ctx, groupID)
	if after.Epoch != before.Epoch+1 {
		t.Fatalf("epoch %d → %d, want +1", before.Epoch, after.Epoch)
	}
	f.mu.Lock()
	cancelled := len(f.cancelled)
	f.mu.Unlock()
	if cancelled != 1 {
		t.Fatalf("CancelTurn called %d times, want 1", cancelled)
	}
	if got := f.dispatched(); len(got) != 1 {
		t.Fatalf("the late reply woke the next member: %v", got)
	}
	msgs, _, _, _ := eng.ListGroupMessages(ctx, groupID, 0, 0, 50)
	found := false
	for _, m := range msgs {
		if m.SenderID == "codex" {
			if !m.ReturnedAfterTakeover {
				t.Fatalf("codex's late answer was not quarantined: %+v", m)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("codex's late answer was dropped instead of filed")
	}
	run, _ := eng.GetRun(ctx, res.Run.ID)
	if run.Status != collabwire.GroupRunStatusPaused || run.ActiveTurn != nil || len(run.PendingQueue) != 0 {
		t.Fatalf("run after pause = %+v", run)
	}
}

func TestExecutorEndRunStopsForGood(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(NewMemoryStore())
	groupID := newRelayGroup(t, eng)
	f := newFakeTransport()
	f.block["codex"] = true // no answer at all
	x := startExecutor(t, eng, f)
	res, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@codex go"})
	if err != nil {
		t.Fatal(err)
	}
	waitStarted(t, f, "codex")
	if _, _, err := eng.EndRun(ctx, groupID, res.Run.ID, "owner", ""); err != nil {
		t.Fatal(err)
	}
	x.Wait()
	run, _ := eng.GetRun(ctx, res.Run.ID)
	if run.Status != collabwire.GroupRunStatusStopped || run.StopReason != collabwire.RunStopReasonOwnerTakeover {
		t.Fatalf("run after end = %+v", run)
	}
	// Ending a run that is not the active one is refused.
	if _, _, err := eng.EndRun(ctx, groupID, res.Run.ID, "owner", ""); err == nil {
		t.Fatal("ending an inactive run succeeded")
	}
	// Only the owner pauses or ends.
	res2, _ := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@codex again"})
	waitStarted(t, f, "codex")
	if _, _, err := eng.PauseRun(ctx, groupID, res2.Run.ID, "verifier", ""); err == nil {
		t.Fatal("a member paused the run")
	}
	_, _, _ = eng.EndRun(ctx, groupID, res2.Run.ID, "owner", "")
	x.Wait()
}

func TestExecutorStopsAtTheGroupBudgetAndTurnTimeLimit(t *testing.T) {
	ctx := context.Background()

	t.Run("run tokens", func(t *testing.T) {
		eng := NewEngine(NewMemoryStore(), WithGroupBudget(collabwire.GroupBudget{MaxRunTokens: 10}))
		groupID := newRelayGroup(t, eng)
		f := newFakeTransport()
		f.answers["codex"] = strings.Repeat("a long answer ", 20) + "@verifier"
		f.answers["verifier"] = "never"
		x := startExecutor(t, eng, f)
		res, _ := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@codex go"})
		waitStarted(t, f, "codex")
		x.Wait()
		if got := f.dispatched(); len(got) != 1 {
			t.Fatalf("dispatched past the run budget: %v", got)
		}
		run, _ := eng.GetRun(ctx, res.Run.ID)
		if run.StopReason != collabwire.RunStopReasonCausalBudgetExhausted {
			t.Fatalf("stop reason = %q, want causal_budget_exhausted", run.StopReason)
		}
		view, err := eng.Budget(ctx, groupID)
		if err != nil || view.UsedGroupHops != 1 || view.UsedGroupTokens == 0 {
			t.Fatalf("budget view = %+v, %v", view, err)
		}
	})

	t.Run("group hops", func(t *testing.T) {
		eng := NewEngine(NewMemoryStore(), WithGroupBudget(collabwire.GroupBudget{MaxGroupHops: 1}))
		groupID := newRelayGroup(t, eng)
		f := newFakeTransport()
		f.answers["codex"] = "done"
		x := startExecutor(t, eng, f)
		_, _ = eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@codex one"})
		waitStarted(t, f, "codex")
		x.Wait()
		res, _ := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@codex two"})
		x.Wait()
		if got := f.dispatched(); len(got) != 1 {
			t.Fatalf("dispatched past the group's hops: %v", got)
		}
		run, _ := eng.GetRun(ctx, res.Run.ID)
		if run.StopReason != collabwire.RunStopReasonCausalBudgetExhausted {
			t.Fatalf("stop reason = %q", run.StopReason)
		}
	})

	t.Run("turn time limit", func(t *testing.T) {
		eng := NewEngine(NewMemoryStore(), WithGroupBudget(collabwire.GroupBudget{MaxTurnDuration: 50 * time.Millisecond}))
		groupID := newRelayGroup(t, eng)
		f := newFakeTransport()
		f.block["codex"] = true
		x := startExecutor(t, eng, f)
		res, _ := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@codex slow"})
		waitStarted(t, f, "codex")
		x.Wait()
		run, _ := eng.GetRun(ctx, res.Run.ID)
		if run.StopReason != collabwire.RunStopReasonTimeoutGuardrail {
			t.Fatalf("stop reason = %q, want timeout_guardrail", run.StopReason)
		}
	})
}

func TestExecutorLeavesDraftRelayMembersToTheOwner(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(NewMemoryStore())
	groupID := newRelayGroup(t, eng)
	f := newFakeTransport()
	x := startExecutor(t, eng, f)
	res, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@pal what do you think?"})
	if err != nil {
		t.Fatal(err)
	}
	x.Wait()
	if len(res.RelayDrafts) != 1 || res.RelayDrafts[0].Kind != collabwire.GroupMessageKindRelayDraft {
		t.Fatalf("relay drafts = %+v", res.RelayDrafts)
	}
	if got := f.dispatched(); len(got) != 0 {
		t.Fatalf("a personal Agent without safe send was dispatched directly: %v", got)
	}
}
