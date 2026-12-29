package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func sensitiveDelegationEnv(t *testing.T) *routeEnv {
	t.Helper()
	e := newRouteEnv(t, nil, true)
	e.f.infoTagModel = true
	e.f.fakeModel(t)
	e.s.noInfoTag = false
	e.f.mu.Lock()
	e.f.infoTag = `{"categories":["legal_id"]}`
	e.f.mu.Unlock()
	rows := []proto.Session{
		{SessionID: "conv1", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "side-chat", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
	}
	e.sessions("server", rows...)
	e.f.setSessions("server", rows...)
	return e
}

func TestSensitiveOwnedAgentDelegationAsksOwnerOutsideCustody(t *testing.T) {
	e := sensitiveDelegationEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		ok, _, err := e.s.outboundGate().Confirm(ctx, "server", "side-chat", "agent_send", "synthetic sensitive identity text",
			"Delegate verification", json.RawMessage(`{"session_id":"owned-agent","text":"synthetic sensitive identity text"}`))
		done <- ok && err == nil
	}()
	var ix proto.Interaction
	waitFor(t, "sensitive outbound owner gate", func() bool {
		for _, q := range e.s.pendingQuestions() {
			if q.ToolName == "agent_send" {
				ix = q
				_, up := e.s.pendingIx(ix.ID)
				return up
			}
		}
		return false
	})
	if !ix.OwnerProposal {
		t.Fatalf("sensitive text crossing outside custody boundary must require OwnerProposal: %+v", ix)
	}
	select {
	case <-done:
		t.Fatal("sensitive delegation passed without owner approval")
	default:
	}
	allow := true
	if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	if !<-done {
		t.Fatal("explicit owner approval did not release the gate")
	}
}

func TestInternalOutboundCardReturnsToApp(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
	}{
		{"reviewer finishes without answering", proto.StatusIdle},
		{"reviewer never becomes available", proto.StatusWorking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRouteEnv(t, nil, false)
			e.f.mu.Lock()
			e.f.hello.Locale = "en"
			e.f.known["bg1"] = true
			e.f.mu.Unlock()
			setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor = "bg1" })
			rows := []proto.Session{
				{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
				{SessionID: "bg1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: tc.status},
			}
			e.sessions("server", rows...)
			e.f.setSessions("server", rows...)

			now := time.Now().UTC()
			ix := proto.Interaction{
				ID: "ix_internal_outbound", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission, ToolName: "agent_send",
				CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute), Summary: "synthetic sensitive summary",
				ToolInput: json.RawMessage(`{"machine":"mac","session_id":"worker-1","text":"synthetic sensitive identity text","task":{"done_when":["synthetic private criterion"]}}`),
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan proto.Resolution, 1)
			go func() {
				defer close(done)
				r, _ := e.s.ask(withCard(ctx, cardConfirmOutbound), ix)
				done <- r
			}()
			defer func() {
				cancel()
				<-done
			}()
			waitFor(t, "outbound card held by the independent reviewer", func() bool {
				shown, ok := e.shown(ix.ID)
				return ok && shown.Delegating
			})

			if tc.status == proto.StatusIdle {
				first := e.noticeIn("bg1", "interaction_id="+ix.ID)
				for _, want := range []string{
					"interaction_answer", `"interaction_id":"ix_internal_outbound"`, `"machine":"server"`, `"session_id":"conv1"`,
					`"allow":true`, `"reason":`, `machine="mac" session_id="worker-1"`, `todo_id="` + e.todo.ID + `"`,
					"caller_owns_or_supervises=true", "main_owns_or_supervises=true", "withheld for privacy", "plain-text reply",
				} {
					if !strings.Contains(first, want) {
						t.Errorf("reviewer notice is missing %q", want)
					}
				}
				if strings.Contains(first, "conversation_send") {
					t.Error("reviewer received unrelated instructions to reply to a conversation")
				}
				placeholder := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "I cannot decide."}
				e.f.setItems(cardWakeInput(first), placeholder)
				e.s.assistantTurnSettled(ctx, "server", "bg1")
				retry := e.noticeIn("bg1", "previous turn left this card unhandled")
				if id := prompts.RelayMessageID(first); id == "" || prompts.RelayMessageID(retry) != id+"-retry" {
					t.Fatal("retry must have a distinct delivery ID tied to the original card")
				}
				for _, notice := range []string{first, retry} {
					for _, private := range []string{"synthetic sensitive identity text", "synthetic private criterion", "synthetic sensitive summary"} {
						if strings.Contains(notice, private) {
							t.Fatal("reviewer notice leaked private proposal content")
						}
					}
				}
				e.f.setItems(cardWakeInput(first), placeholder, cardWakeInput(retry), placeholder)
				e.s.assistantTurnSettled(ctx, "server", "bg1")
				e.s.assistantTurnSettled(ctx, "server", "bg1")
				v, ok := e.s.fleet.cards.View(ix.ID)
				released := ok && !v.Routed() && v.Told() && !v.Ix().Delegating
				if !released || len(e.f.noticesTo("bg1")) != 2 {
					t.Fatal("the second unanswered turn must surface the card in the app after one retry")
				}
			} else {
				if cardbooktest.RungOf(&e.s.fleet.cards, ix.ID) != "bg1" {
					t.Fatal("the busy reviewer did not hold the card")
				}
				routedAt, _ := cardbooktest.RungHeld(t, &e.s.fleet.cards, ix.ID)
				releaseAt := routedAt.Add(min(askHoldFor, ix.ExpiresAt.Sub(routedAt)/2))
				e.s.askTick(releaseAt.Add(-time.Nanosecond))
				if !e.lastShown(ix.ID).Delegating {
					t.Fatal("the app took over before the review hold ended")
				}
				e.s.askTick(releaseAt)
			}
			if e.lastShown(ix.ID).Delegating || e.pushesOf(ix.ID) != 0 {
				t.Fatal("the card must become answerable in the app without an external push")
			}
			if _, held := e.s.fleet.cards.AnswersFrom(ix.ID, "bg1", false); held {
				t.Fatal("the reviewer still holds the card after the app took over")
			}
			select {
			case <-done:
				t.Fatal("the proposal resolved before the user answered")
			default:
			}
			allow := true
			if err := e.s.resolveApproved(ctx, ix.ID, proto.Resolution{Allow: &allow}, nil); err != nil {
				t.Fatalf("app could not answer the released card: %v", err)
			}
			if got := answerOf(t, done); !got.UserAllowed() {
				t.Fatalf("the pending proposal did not receive the owner's answer: %+v", got)
			}
		})
	}
}

func TestGoldenRoutedCardRelay(t *testing.T) {
	outbound := proto.Interaction{
		ID: "ix_outbound", MachineID: "server", SessionID: "side-chat", Kind: proto.IxPermission, ToolName: "agent_send",
	}
	permission := proto.Interaction{
		ID: "ix_permission", MachineID: "server", Kind: proto.IxPermission, ToolName: "enkeep_rerun", Summary: "Rerun extraction",
	}
	question := proto.Interaction{
		ID: "ix_question", MachineID: "server", SessionID: "worker", Kind: proto.IxQuestion, ToolName: "ask_user",
		Questions: []proto.Question{{Question: "Which branch?", Options: []proto.QuestionOption{{Label: "main"}}}},
	}
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		data := prompts.RoutedCard{Language: language}
		outboundData := data
		outboundData.Target = prompts.OutboundCardTarget{
			Machine: "node", SessionID: "owned-agent", TodoID: "todo_example", MainOwnsOrSupervises: true,
		}
		golden(t, "routed_card_"+language, strings.Join([]string{
			routedCardRelay(outbound, cardConfirmOutbound, time.Time{}, outboundData).Text,
			routedCardRelay(permission, cardExtensionApproval, time.Time{}, data).Text,
			routedCardRelay(question, cardAskUser, time.Time{}, data).Text,
			routedCardRelay(permission, cardAgentPermission, time.Time{}, prompts.RoutedCard{Language: language, A2A: true}).Text,
		}, "\n\n---\n\n"))
	}
}

func TestInternalOutboundApprovalIsScopedToCurrentBoundary(t *testing.T) {
	for _, mode := range []string{"target", "track_after", "track_waiting", "source_lost"} {
		t.Run(mode, func(t *testing.T) {
			e := sensitiveDelegationEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			type gateResult struct {
				Allowed bool
				Outcome string
				Failure error
			}
			start := func(callCtx context.Context, target string) <-chan gateResult {
				done := make(chan gateResult, 1)
				input, err := json.Marshal(map[string]string{"session_id": target, "text": "synthetic sensitive identity text"})
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					ok, outcome, err := e.s.outboundGate().Confirm(callCtx, "server", "side-chat", "agent_send",
						"synthetic sensitive identity text", "Same display label", input)
					done <- gateResult{ok, outcome, err}
				}()
				return done
			}
			card := func() proto.Interaction {
				var ix proto.Interaction
				waitFor(t, "fresh outbound approval", func() bool {
					for _, q := range e.s.pendingQuestions() {
						if _, up := e.s.pendingIx(q.ID); up && q.ToolName == "agent_send" {
							ix = q
							return true
						}
					}
					return false
				})
				return ix
			}
			changeSource := func(space string, present bool) {
				rows := []proto.Session{
					{SessionID: "conv1", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
					{SessionID: "lead1", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
				}
				if present {
					rows = append(rows, proto.Session{SessionID: "side-chat", Cwd: assistantHome, Space: space, Assistant: true, Status: proto.StatusIdle})
				}
				e.sessions("server", rows...)
				e.f.setSessions("server", rows...)
			}
			callCtx := ctx
			if mode == "track_waiting" || mode == "source_lost" {
				callCtx = context.WithValue(ctx, callerSpaceSnapshotKey{}, callerSpaceSnapshot{
					machine: "server", session: "side-chat", row: proto.Session{SessionID: "side-chat", Cwd: assistantHome}, known: true,
				})
			}
			done := start(callCtx, "owned-agent-one")
			ix := card()
			if !ix.OwnerProposal {
				t.Fatalf("expected OwnerProposal card: %+v", ix)
			}
			if mode == "track_waiting" || mode == "source_lost" {
				changeSource(SpaceHealth, mode != "source_lost")
			}
			allow := true
			if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
				t.Fatal(err)
			}
			first := <-done
			changed := mode == "track_waiting" || mode == "source_lost"
			if first.Failure != nil || first.Allowed == changed || changed && first.Outcome != proto.OutcomeUnanswered {
				t.Fatalf("first approval after boundary change=%t: %+v", changed, first)
			}
			if mode == "track_after" {
				changeSource(SpaceHealth, true)
			}
			target := "owned-agent-one"
			if mode == "target" {
				target = "owned-agent-two" // identical label and words, a different actual target
			}
			done = start(ctx, target)
			next := card()
			if next.ID == ix.ID {
				t.Fatal("old approval occurrence was reused")
			}
			if !next.OwnerProposal || e.s.internalCard(next) || e.s.inputCardSource(next, false) != cardSecretForm {
				t.Fatal("outbound privacy approval must stay an owner secret-form proposal")
			}
			deny := false
			if err := e.s.resolve(next.ID, proto.Resolution{Allow: &deny}); err != nil {
				t.Fatal(err)
			}
			if second := <-done; second.Allowed || second.Failure != nil {
				t.Fatalf("refused second proposal was authorized: %+v", second)
			}
		})
	}
}

func TestSensitiveAgentTargetBoundaryIsRecheckedAfterApproval(t *testing.T) {
	e := sensitiveDelegationEnv(t)
	rows := []proto.Session{{SessionID: "worker-1", Cwd: "/code/app", Status: proto.StatusBlocked}}
	e.sessions("mac", rows...)
	e.f.setSessions("mac", rows...)
	done := make(chan error, 1)
	go func() {
		_, err := runJSON(t, e.s, "side-chat", "agent_send", map[string]any{
			"machine": "Mac", "session_id": "worker-", "text": "synthetic sensitive identity text",
		})
		done <- err
	}()
	var ix proto.Interaction
	waitFor(t, "outbound send waits on owner approval", func() bool {
		for _, q := range e.s.pendingQuestions() {
			if _, up := e.s.pendingIx(q.ID); up && q.ToolName == "agent_send" {
				ix = q
				return true
			}
		}
		return false
	})
	if !ix.OwnerProposal {
		t.Fatalf("expected OwnerProposal card: %+v", ix)
	}
	if !strings.Contains(string(ix.ToolInput), `"machine":"mac"`) || !strings.Contains(string(ix.ToolInput), `"session_id":"worker-1"`) {
		t.Fatal("approval did not bind the resolved target address")
	}
	rows[0].Space = SpaceHealth
	e.sessions("mac", rows...)
	e.f.setSessions("mac", rows...)
	allow := true
	if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("target moved across a privacy boundary while approval waited, but send succeeded")
	}
	if len(e.f.agentSent) != 0 {
		t.Fatal("changed target received sensitive content")
	}
}
