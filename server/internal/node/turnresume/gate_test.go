package turnresume

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSendGateDispatchAndPrecedence(t *testing.T) {
	f, _ := writeTranscriptFile(t,
		makeUserLine("u1", "question"),
		makeAssistantLine("a1", "u1", "answer"),
	)
	items, _, _ := f.Page(0, 1)
	tailID := items[len(items)-1].ID

	t.Run("unarmed contexts return nil without touching deps", func(t *testing.T) {
		hostile := newConcurrentGateDeps(sessionState{cause: proto.StopUser, alive: true, busy: true})
		for _, tc := range []struct {
			name string
			ctx  context.Context
			deps GateDeps
		}{
			{"nil ctx nil deps", nil, nil},
			{"nil ctx hostile deps", nil, hostile},
			{"plain ctx hostile deps", context.Background(), hostile},
			{"empty answer_again hostile deps", WithAnswerAgain(context.Background(), ""), hostile},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := SendGate(tc.ctx, tc.deps, "s1"); err != nil {
					t.Fatalf("SendGate = %v, want nil", err)
				}
			})
		}
		if hostile.totalCalls() != 0 {
			t.Fatalf("hostile deps called %d times for unarmed contexts, want 0", hostile.totalCalls())
		}
	})

	t.Run("answer_again context routes only to AnswerAgainCurrent", func(t *testing.T) {
		ctx := WithAnswerAgain(context.Background(), tailID)
		d := newConcurrentGateDeps(sessionState{alive: true, busy: false, file: f})
		if err := SendGate(ctx, d, "sess-aa"); err != nil {
			t.Fatalf("SendGate(answer_again) = %v, want nil", err)
		}
		if d.runnerSlotCalls != 0 || d.echoTagCalls != 0 {
			t.Fatalf("answer_again path must not invoke resume-only deps: runnerSlot=%d echoTag=%d",
				d.runnerSlotCalls, d.echoTagCalls)
		}
		if d.seenIDs["ProcState"][0] != "sess-aa" {
			t.Fatalf("forwarded id = %v, want sess-aa", d.seenIDs["ProcState"])
		}

		// Dead process produces operational error (not refusal), proving AnswerAgainCurrent ran.
		dDead := newConcurrentGateDeps(sessionState{alive: false, file: f})
		err := SendGate(ctx, dDead, "sess-aa")
		if err == nil {
			t.Fatal("expected dead process error")
		}
		if _, ok := asRefusal(err); ok {
			t.Fatalf("answer_again dead process returned refusal %v, want non-refusal error", err)
		}
	})

	t.Run("resume request takes precedence over answer_again on same context", func(t *testing.T) {
		req := &Request{ownerID: "o1", after: "abort-1", checkpoint: 2, claimToken: "tok1"}
		bothCtx := WithAnswerAgain(With(context.Background(), req), tailID)

		// Case 1: alive=true is valid for AnswerAgainCurrent but forbidden for Current.
		// Because resume request has precedence, SendGate MUST refuse via Current.
		dLive := newConcurrentGateDeps(sessionState{alive: true, busy: false, file: f})
		err := SendGate(bothCtx, dLive, "sess-both")
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("bothCtx with live proc: err=%v, want Current refusal", err)
		}
		if dLive.transcriptCalls != 0 {
			t.Fatalf("Current should have refused on live proc before Transcript, transcriptCalls=%d", dLive.transcriptCalls)
		}

		// Case 2: alive=false with valid restart checkpoint is forbidden for AnswerAgainCurrent
		// but accepted by Current. SendGate MUST accept via Current.
		dDeadRestart := newConcurrentGateDeps(sessionState{
			cause: proto.StopRestart,
			alive: false,
			file:  f,
			echo:  makeInterruptedTurnItems("o1", "check logs", "abort-1"),
		})
		if err := SendGate(bothCtx, dDeadRestart, "sess-both"); err != nil {
			t.Fatalf("bothCtx with dead restart proc: err=%v, want nil via Current", err)
		}
		if dDeadRestart.echoTagCalls != 1 {
			t.Fatalf("expected Current path to invoke EchoTag once, got %d", dDeadRestart.echoTagCalls)
		}

		// Case 3: shadowing Request to nil falls back to AnswerAgainCurrent.
		shadowed := With(bothCtx, nil)
		dFallback := newConcurrentGateDeps(sessionState{alive: true, busy: false, file: f})
		if err := SendGate(shadowed, dFallback, "sess-fb"); err != nil {
			t.Fatalf("shadowed nil request fallback failed: %v", err)
		}
		if dFallback.echoTagCalls != 0 || dFallback.runnerSlotCalls != 0 {
			t.Fatalf("fallback must use AnswerAgainCurrent, got echo=%d runner=%d",
				dFallback.echoTagCalls, dFallback.runnerSlotCalls)
		}
	})

	t.Run("nil GateDeps fails closed for armed contexts", func(t *testing.T) {
		req := &Request{ownerID: "o1", after: "a1", checkpoint: 1, claimToken: "tok1"}
		if err := SendGate(With(context.Background(), req), nil, "s1"); err == nil {
			t.Fatal("SendGate with resume ctx and nil deps must error")
		}
		if err := SendGate(WithAnswerAgain(context.Background(), "a1"), nil, "s1"); err == nil {
			t.Fatal("SendGate with answer_again ctx and nil deps must error")
		}
	})
}

func TestSendGateConcurrentMixedModes(t *testing.T) {
	f, _ := writeTranscriptFile(t,
		makeUserLine("u1", "hi"),
		makeAssistantLine("a1", "u1", "ok"),
	)
	items, _, _ := f.Page(0, 1)
	tailID := items[len(items)-1].ID
	req := &Request{ownerID: "o1", after: "abort-1", checkpoint: 2, claimToken: "tok1"}

	d := newConcurrentGateDeps(sessionState{})
	d.setSession("sess-resume-ok", sessionState{
		cause: proto.StopRestart,
		alive: false,
		file:  f,
		echo:  makeInterruptedTurnItems("o1", "check", "abort-1"),
	})
	d.setSession("sess-resume-live", sessionState{
		cause: proto.StopRestart,
		alive: true,
		file:  f,
		echo:  makeInterruptedTurnItems("o1", "check", "abort-1"),
	})
	d.setSession("sess-aa-ok", sessionState{alive: true, busy: false, file: f})
	d.setSession("sess-aa-busy", sessionState{alive: true, busy: true, file: f})

	type task struct {
		id         string
		ctx        context.Context
		wantAccept bool
	}
	tasks := []task{
		{"sess-resume-ok", With(context.Background(), req), true},
		{"sess-resume-live", With(context.Background(), req), false},
		{"sess-aa-ok", WithAnswerAgain(context.Background(), tailID), true},
		{"sess-aa-busy", WithAnswerAgain(context.Background(), tailID), false},
		{"sess-aa-busy", context.Background(), true},
	}

	const perTask = 8
	start := make(chan struct{})
	errCh := make(chan string, len(tasks)*perTask)
	var wg sync.WaitGroup
	for _, tk := range tasks {
		for range perTask {
			wg.Add(1)
			go func(tk task) {
				defer wg.Done()
				<-start
				err := SendGate(tk.ctx, d, tk.id)
				if tk.wantAccept && err != nil {
					errCh <- fmt.Sprintf("session %s: got %v, want nil", tk.id, err)
				}
				if !tk.wantAccept {
					if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
						errCh <- fmt.Sprintf("session %s: got %v, want refusal", tk.id, err)
					}
				}
			}(tk)
		}
	}

	close(start)
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
}
