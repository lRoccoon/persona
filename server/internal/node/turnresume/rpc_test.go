package turnresume

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

func TestHandleSendRPCMethodRoutingAndErrors(t *testing.T) {
	f, _ := writeTranscriptFile(t,
		makeUserLine("u1", "check logs"),
		makeAssistantLine("a1", "u1", "ok"),
	)
	validResumeRaw := func(hash []byte) json.RawMessage {
		m := map[string]any{
			"owner_client_msg_id": "o1",
			"answer_again_after":  "abort-1",
			"checkpoint_seq":      2,
			"claim_token":         "tok-1",
		}
		if hash != nil {
			m["owner_text_hash"] = hash
		}
		b, _ := json.Marshal(m)
		return b
	}
	validAnswerAgainRaw := json.RawMessage(`{"answer_again_after":"a1","once_id":"once-1"}`)

	t.Run("non-guarded methods pass through unchanged without parsing or deps", func(t *testing.T) {
		type markerKey struct{}
		parent := context.WithValue(context.Background(), markerKey{}, "keep")
		hostile := newConcurrentGateDeps(sessionState{cause: proto.StopUser, alive: true})

		for _, method := range []string{
			"assistant.send",
			"",
			"session.send",
			assistantwire.DeviceAssistantResumeCheck,
		} {
			outCtx, err := HandleSendRPC(parent, hostile, method, json.RawMessage(`{invalid`), "", "new-sess")
			if err != nil {
				t.Fatalf("method %q returned error %v, want nil", method, err)
			}
			if outCtx != parent || outCtx.Value(markerKey{}) != "keep" {
				t.Fatalf("method %q altered context", method)
			}
			if From(outCtx) != nil || AnswerAgainFrom(outCtx) != "" {
				t.Fatalf("method %q unexpectedly armed context", method)
			}
		}
		if hostile.totalCalls() != 0 {
			t.Fatalf("non-guarded methods called deps %d times, want 0", hostile.totalCalls())
		}

		// nil ctx is normalized to non-nil context.Background().
		outCtx, err := HandleSendRPC(nil, nil, "assistant.send", nil, "", "")
		if err != nil || outCtx == nil {
			t.Fatalf("HandleSendRPC(nil, assistant.send) = (%v, %v), want (non-nil, nil)", outCtx, err)
		}
	})

	t.Run("answer_again arms context without consulting deps", func(t *testing.T) {
		hostile := newConcurrentGateDeps(sessionState{cause: proto.StopUser, alive: false})
		outCtx, err := HandleSendRPC(nil, hostile, assistantwire.DeviceAssistantAnswerAgain, validAnswerAgainRaw, "sess-1", "")
		if err != nil {
			t.Fatalf("valid answer_again failed: %v", err)
		}
		if outCtx == nil || AnswerAgainFrom(outCtx) != "a1" || From(outCtx) != nil {
			t.Fatalf("unexpected context state: after=%q req=%v", AnswerAgainFrom(outCtx), From(outCtx))
		}
		if hostile.totalCalls() != 0 {
			t.Fatalf("answer_again HandleSendRPC called deps %d times, want 0", hostile.totalCalls())
		}

		// Invalid answer_again rejects and preserves original context (and normalizes nil ctx).
		badCases := []struct {
			name         string
			raw          json.RawMessage
			sessionID    string
			newSessionID string
		}{
			{"malformed json", json.RawMessage(`{`), "sess-1", ""},
			{"missing once_id", json.RawMessage(`{"answer_again_after":"a1"}`), "sess-1", ""},
			{"missing after", json.RawMessage(`{"once_id":"once-1"}`), "sess-1", ""},
			{"client_msg_id set", json.RawMessage(`{"answer_again_after":"a1","once_id":"once-1","client_msg_id":"cm"}`), "sess-1", ""},
			{"empty session", validAnswerAgainRaw, "", ""},
			{"new session set", validAnswerAgainRaw, "sess-1", "new-1"},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				outCtx, err := HandleSendRPC(nil, hostile, assistantwire.DeviceAssistantAnswerAgain, tc.raw, tc.sessionID, tc.newSessionID)
				if err == nil {
					t.Fatal("expected error")
				}
				if outCtx == nil {
					t.Fatal("returned context must be non-nil even on error")
				}
				if AnswerAgainFrom(outCtx) != "" {
					t.Fatalf("failed decode armed after=%q", AnswerAgainFrom(outCtx))
				}
			})
		}
	})

	t.Run("turn_resume decode failures reject without calling deps", func(t *testing.T) {
		d := newConcurrentGateDeps(sessionState{cause: proto.StopRestart, file: f})
		badPayloads := []struct {
			name         string
			raw          json.RawMessage
			sessionID    string
			newSessionID string
		}{
			{"malformed json", json.RawMessage(`{`), "sess-1", ""},
			{"missing owner", json.RawMessage(`{"answer_again_after":"a","checkpoint_seq":1,"claim_token":"t"}`), "sess-1", ""},
			{"missing after", json.RawMessage(`{"owner_client_msg_id":"o","checkpoint_seq":1,"claim_token":"t"}`), "sess-1", ""},
			{"missing claim token", json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":1}`), "sess-1", ""},
			{"zero checkpoint", json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":0,"claim_token":"t"}`), "sess-1", ""},
			{"negative checkpoint", json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":-5,"claim_token":"t"}`), "sess-1", ""},
			{"empty session", validResumeRaw(nil), "", ""},
			{"new session set", validResumeRaw(nil), "sess-1", "new-1"},
		}
		for _, tc := range badPayloads {
			t.Run(tc.name, func(t *testing.T) {
				outCtx, err := HandleSendRPC(nil, d, assistantwire.DeviceAssistantResumeTurn, tc.raw, tc.sessionID, tc.newSessionID)
				if err == nil {
					t.Fatal("expected decode error")
				}
				if outCtx == nil || From(outCtx) != nil {
					t.Fatalf("failed decode altered context: ctx=%v req=%v", outCtx, From(outCtx))
				}
			})
		}
		if d.totalCalls() != 0 {
			t.Fatalf("decode failures called deps %d times, want 0", d.totalCalls())
		}
	})

	t.Run("turn_resume Current failures leave context unarmed and propagate errors", func(t *testing.T) {
		raw := validResumeRaw(nil)

		// Live process refuses.
		dLive := newConcurrentGateDeps(sessionState{cause: proto.StopRestart, alive: true, file: f})
		outCtx, err := HandleSendRPC(context.Background(), dLive, assistantwire.DeviceAssistantResumeTurn, raw, "sess-1", "")
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("live proc err=%v, want refusal", err)
		}
		if From(outCtx) != nil {
			t.Fatal("failed Current armed context")
		}

		// Refresh error propagates directly.
		refreshBoom := errors.New("stat failed")
		dRefresh := newConcurrentGateDeps(sessionState{cause: proto.StopRestart, file: f, refreshErr: refreshBoom})
		outCtx, err = HandleSendRPC(context.Background(), dRefresh, assistantwire.DeviceAssistantResumeTurn, raw, "sess-1", "")
		if !errors.Is(err, refreshBoom) || From(outCtx) != nil {
			t.Fatalf("refresh error = (%v, %v), want (%v, nil req)", err, From(outCtx), refreshBoom)
		}

		// Canceled context while finished runner slot is retiring aborts immediately without arming.
		ctx, cancel := context.WithCancel(context.Background())
		dRetire := newConcurrentGateDeps(sessionState{
			cause:        proto.StopRestart,
			slotPresent:  true,
			slotFinished: true,
			slotDone:     make(chan struct{}),
			file:         f,
			echo:         makeInterruptedTurnItems("o1", "check logs", "abort-1"),
		})
		dRetire.onRunnerSlot = func(string) { cancel() }
		start := time.Now()
		outCtx, err = HandleSendRPC(ctx, dRetire, assistantwire.DeviceAssistantResumeTurn, raw, "sess-1", "")
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("canceled retiring runner stalled for %v", elapsed)
		}
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("canceled retiring runner err=%v, want refusal", err)
		}
		if From(outCtx) != nil {
			t.Fatal("canceled retiring runner armed context")
		}
	})

	t.Run("turn_resume success attaches decoded request and preserves unrelated values", func(t *testing.T) {
		sum := sha256.Sum256([]byte("check logs"))
		raw := validResumeRaw(sum[:])
		d := newConcurrentGateDeps(sessionState{
			cause: proto.StopRestart,
			alive: false,
			file:  f,
			echo:  makeInterruptedTurnItems("o1", "check logs", "abort-1"),
		})
		parent := WithAnswerAgain(context.Background(), "existing-after")
		outCtx, err := HandleSendRPC(parent, d, assistantwire.DeviceAssistantResumeTurn, raw, "sess-ok", "")
		if err != nil {
			t.Fatalf("valid turn_resume failed: %v", err)
		}
		req := From(outCtx)
		if req == nil || req.OwnerID() != "o1" || req.After() != "abort-1" || req.Checkpoint() != 2 || req.ClaimToken() != "tok-1" {
			t.Fatalf("unexpected armed request: %+v", req)
		}
		if !bytes.Equal(req.OwnerHash(), sum[:]) {
			t.Fatalf("OwnerHash mismatch")
		}
		if AnswerAgainFrom(outCtx) != "existing-after" {
			t.Fatalf("turn_resume disturbed AnswerAgainFrom: %q", AnswerAgainFrom(outCtx))
		}
	})
}

func TestEndToEndResumeAndAnswerAgainLifecycle(t *testing.T) {
	t.Run("full fenced turn_resume pipeline from RPC through PreToolDeny", func(t *testing.T) {
		f, _ := writeTranscriptFile(t, makeUserLine("u1", "check logs"))
		d := newConcurrentGateDeps(sessionState{
			cause: proto.StopRestart,
			alive: false,
			file:  f,
			echo:  makeInterruptedTurnItems("o1", "check logs", "abort-1"),
		})
		raw := json.RawMessage(`{"owner_client_msg_id":"o1","answer_again_after":"abort-1","checkpoint_seq":2,"claim_token":"tok-e2e"}`)

		// Step 1: RPC gate verifies and arms ctx.
		ctx, err := HandleSendRPC(context.Background(), d, assistantwire.DeviceAssistantResumeTurn, raw, "sess-e2e", "")
		if err != nil {
			t.Fatalf("HandleSendRPC failed: %v", err)
		}

		// Step 2: Typing-lock SendGate re-verifies.
		if err := SendGate(ctx, d, "sess-e2e"); err != nil {
			t.Fatalf("SendGate failed: %v", err)
		}

		// Step 3: ArmFlags enables both continuation flags.
		var toolsDisabled, originRequired bool
		ArmFlags(ctx, &toolsDisabled, &originRequired)
		if !toolsDisabled || !originRequired {
			t.Fatalf("ArmFlags = (%v, %v), want (true, true)", toolsDisabled, originRequired)
		}

		// Step 4: BeforeWriteHook executes one-shot manager check under concurrent race.
		peer := &recordingPeer{rawResp: []byte(`{"allowed":true}`)}
		wgDeps := &concurrentWriteGateDeps{cause: proto.StopRestart, peer: peer}
		hook := BeforeWriteHook(ctx, wgDeps, "sess-e2e")
		if hook == nil {
			t.Fatal("expected non-nil beforeWrite hook")
		}
		const n = 8
		start := make(chan struct{})
		var okCount, refCount atomic.Int32
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				err := hook()
				if err == nil {
					okCount.Add(1)
				} else if ref, ok := asRefusal(err); ok && ref.code == assistantwire.CodeAnswerAgainChanged {
					refCount.Add(1)
				} else {
					t.Errorf("unexpected hook error: %v", err)
				}
			}()
		}
		close(start)
		wg.Wait()
		if okCount.Load() != 1 || refCount.Load() != n-1 || peer.calls != 1 {
			t.Fatalf("hook race: ok=%d ref=%d peerCalls=%d, want 1/%d/1", okCount.Load(), refCount.Load(), peer.calls, n-1)
		}
		if peer.lastMethod != assistantwire.DeviceAssistantResumeCheck ||
			peer.lastParams["session_id"] != "sess-e2e" ||
			peer.lastParams["owner_client_msg_id"] != "o1" ||
			peer.lastParams["claim_token"] != "tok-e2e" {
			t.Fatalf("unexpected resume check RPC: method=%q params=%#v", peer.lastMethod, peer.lastParams)
		}

		// Step 5: Once continuation process runs with toolsDisabled, PreToolDeny blocks tools.
		d.setSession("sess-e2e", sessionState{alive: true, toolsDisabled: toolsDisabled, busy: true})
		if reason, deny := PreToolDeny(d, "sess-e2e"); !deny || reason != wantPreToolDenyReason {
			t.Fatalf("PreToolDeny = (%q, %v), want deny", reason, deny)
		}
	})

	t.Run("mid-flight state transitions fail closed between RPC, SendGate, and BeforeWrite", func(t *testing.T) {
		f, _ := writeTranscriptFile(t, makeUserLine("u1", "check logs"))
		d := newConcurrentGateDeps(sessionState{
			cause: proto.StopRestart,
			alive: false,
			file:  f,
			echo:  makeInterruptedTurnItems("o1", "check logs", "abort-1"),
		})
		raw := json.RawMessage(`{"owner_client_msg_id":"o1","answer_again_after":"abort-1","checkpoint_seq":2,"claim_token":"tok-mid"}`)

		ctx, err := HandleSendRPC(context.Background(), d, assistantwire.DeviceAssistantResumeTurn, raw, "sess-mid", "")
		if err != nil {
			t.Fatalf("HandleSendRPC failed: %v", err)
		}

		// Owner stops the turn before typing-lock SendGate runs.
		d.setSession("sess-mid", sessionState{
			cause: proto.StopUser,
			alive: false,
			file:  f,
			echo:  makeInterruptedTurnItems("o1", "check logs", "abort-1"),
		})
		err = SendGate(ctx, d, "sess-mid")
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("SendGate after StopUser: err=%v, want refusal", err)
		}

		// Even if SendGate passed earlier, StopExit before write gate fails closed and never retries.
		peer := &recordingPeer{rawResp: []byte(`{"allowed":true}`)}
		wgDeps := &concurrentWriteGateDeps{cause: proto.StopExit, peer: peer}
		hook := BeforeWriteHook(ctx, wgDeps, "sess-mid")
		if ref, ok := asRefusal(hook()); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatal("beforeWrite must refuse on StopExit")
		}
		if peer.calls != 0 {
			t.Fatalf("peer called %d times after StopExit, want 0", peer.calls)
		}
		// Clearing StopExit cannot revive a burned one-shot hook.
		wgDeps.cause = proto.StopRestart
		if ref, ok := asRefusal(hook()); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatal("burned hook must refuse even if stop cause later clears")
		}
		if peer.calls != 0 {
			t.Fatalf("burned hook must never call peer, got %d", peer.calls)
		}
	})

	t.Run("full answer_again pipeline leaves continuation flags and write hook unarmed", func(t *testing.T) {
		f, p := writeTranscriptFile(t,
			makeUserLine("u1", "hi"),
			makeAssistantLine("a1", "u1", "empty"),
		)
		items, _, _ := f.Page(0, 1)
		tailID := items[len(items)-1].ID
		raw, _ := json.Marshal(map[string]any{"answer_again_after": tailID, "once_id": "once-e2e"})

		d := newConcurrentGateDeps(sessionState{
			alive: true,
			busy:  false,
			file:  f,
			refreshHook: func(_ string, tf *transcript.File) error {
				_, err := tf.Refresh()
				return err
			},
		})
		ctx, err := HandleSendRPC(context.Background(), d, assistantwire.DeviceAssistantAnswerAgain, raw, "sess-aa", "")
		if err != nil {
			t.Fatalf("HandleSendRPC(answer_again) failed: %v", err)
		}
		if err := SendGate(ctx, d, "sess-aa"); err != nil {
			t.Fatalf("SendGate(answer_again) failed: %v", err)
		}
		var dis, org bool
		ArmFlags(ctx, &dis, &org)
		if dis || org {
			t.Fatalf("answer_again must not arm continuation flags: (%v,%v)", dis, org)
		}
		if hook := BeforeWriteHook(ctx, &concurrentWriteGateDeps{}, "sess-aa"); hook != nil {
			t.Fatal("answer_again must not install a BeforeWriteHook")
		}

		// Once a newer turn lands on disk, SendGate refuses the stale answer_again context.
		appendTranscriptLines(t, p, makeUserLine("u2", "newer"))
		if ref, ok := asRefusal(SendGate(ctx, d, "sess-aa")); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatal("SendGate(answer_again) must refuse after transcript advances")
		}
	})
}

func TestRapidHandleSendRPCContract(t *testing.T) {
	f, _ := writeTranscriptFile(t, makeUserLine("u1", "check logs"))
	nonEmpty := rapid.StringMatching(`[a-z0-9_-]{1,16}`)

	rapid.Check(t, func(rt *rapid.T) {
		methodKind := rapid.SampledFrom([]string{"resume", "answer_again", "other"}).Draw(rt, "methodKind")
		validPayload := rapid.Bool().Draw(rt, "validPayload")
		depsEligible := rapid.Bool().Draw(rt, "depsEligible")
		nilParent := rapid.Bool().Draw(rt, "nilParent")

		var method string
		switch methodKind {
		case "resume":
			method = assistantwire.DeviceAssistantResumeTurn
		case "answer_again":
			method = assistantwire.DeviceAssistantAnswerAgain
		default:
			method = "custom." + nonEmpty.Draw(rt, "otherMethod")
		}

		ownerID := nonEmpty.Draw(rt, "ownerID")
		afterID := nonEmpty.Draw(rt, "afterID")
		token := nonEmpty.Draw(rt, "token")
		sessID := nonEmpty.Draw(rt, "sessID")

		var raw json.RawMessage
		var callSess, callNew string
		callSess = sessID
		if validPayload {
			if methodKind == "resume" {
				raw, _ = json.Marshal(map[string]any{
					"owner_client_msg_id": ownerID,
					"answer_again_after":  afterID,
					"checkpoint_seq":      2,
					"claim_token":         token,
				})
			} else {
				raw, _ = json.Marshal(map[string]any{
					"answer_again_after": afterID,
					"once_id":            token,
				})
			}
		} else {
			raw = json.RawMessage(`{"broken":`)
			if rapid.Bool().Draw(rt, "emptySess") {
				callSess = ""
			} else {
				callNew = "new-" + sessID
			}
		}

		st := sessionState{
			cause: proto.StopRestart,
			alive: !depsEligible,
			file:  f,
			echo:  makeInterruptedTurnItems(ownerID, "check logs", afterID),
		}
		d := newConcurrentGateDeps(st)

		var parent context.Context
		if !nilParent {
			parent = context.Background()
		}

		outCtx, err := HandleSendRPC(parent, d, method, raw, callSess, callNew)
		if outCtx == nil {
			rt.Fatal("HandleSendRPC returned nil context")
		}

		switch methodKind {
		case "other":
			if err != nil || d.totalCalls() != 0 || From(outCtx) != nil || AnswerAgainFrom(outCtx) != "" {
				rt.Fatalf("other method violated passthrough: err=%v calls=%d req=%v after=%q",
					err, d.totalCalls(), From(outCtx), AnswerAgainFrom(outCtx))
			}
		case "answer_again":
			if d.totalCalls() != 0 {
				rt.Fatalf("answer_again must not call deps during HandleSendRPC, got %d", d.totalCalls())
			}
			if validPayload {
				if err != nil || AnswerAgainFrom(outCtx) != afterID || From(outCtx) != nil {
					rt.Fatalf("valid answer_again: err=%v after=%q req=%v", err, AnswerAgainFrom(outCtx), From(outCtx))
				}
			} else if err == nil || AnswerAgainFrom(outCtx) != "" {
				rt.Fatalf("invalid answer_again: err=%v after=%q", err, AnswerAgainFrom(outCtx))
			}
		case "resume":
			if !validPayload {
				if err == nil || d.totalCalls() != 0 || From(outCtx) != nil {
					rt.Fatalf("invalid resume: err=%v calls=%d req=%v", err, d.totalCalls(), From(outCtx))
				}
			} else if !depsEligible {
				if err == nil || From(outCtx) != nil {
					rt.Fatalf("ineligible resume: err=%v req=%v", err, From(outCtx))
				}
			} else {
				req := From(outCtx)
				if err != nil || req == nil || req.OwnerID() != ownerID || req.After() != afterID || req.ClaimToken() != token {
					rt.Fatalf("eligible resume: err=%v req=%+v", err, req)
				}
			}
		}
	})
}
