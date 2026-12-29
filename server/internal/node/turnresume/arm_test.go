package turnresume

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func TestArmFlagsPointerCombinationsAndIsolation(t *testing.T) {
	req := &Request{ownerID: "o1", after: "a1", checkpoint: 2, claimToken: "tok1"}

	unarmedContexts := []struct {
		name string
		ctx  context.Context
	}{
		{"nil ctx", nil},
		{"plain background", context.Background()},
		{"answer_again only", WithAnswerAgain(context.Background(), "a1")},
		{"explicit nil request", With(context.Background(), nil)},
		{"shadowed nil over resume request", With(With(context.Background(), req), nil)},
	}

	for _, tc := range unarmedContexts {
		t.Run("unarmed/"+tc.name, func(t *testing.T) {
			dis, org := false, false
			ArmFlags(tc.ctx, &dis, &org)
			if dis || org {
				t.Fatalf("unarmed context mutated false flags: dis=%v org=%v", dis, org)
			}
			// Existing true flags must remain untouched (monotonic, never reset to false).
			dis, org = true, true
			ArmFlags(tc.ctx, &dis, &org)
			if !dis || !org {
				t.Fatalf("unarmed context cleared true flags: dis=%v org=%v", dis, org)
			}
			// Partial and nil pointers must not panic.
			ArmFlags(tc.ctx, &dis, nil)
			ArmFlags(tc.ctx, nil, &org)
			ArmFlags(tc.ctx, nil, nil)
		})
	}

	t.Run("armed sets non-nil pointers and tolerates nil pointers", func(t *testing.T) {
		ctx := With(context.Background(), req)

		var dis, org bool
		ArmFlags(ctx, &dis, &org)
		if !dis || !org {
			t.Fatalf("both pointers: dis=%v org=%v, want true/true", dis, org)
		}

		dis, org = false, false
		ArmFlags(ctx, &dis, nil)
		if !dis || org {
			t.Fatalf("disabled only: dis=%v org=%v, want true/false", dis, org)
		}

		dis, org = false, false
		ArmFlags(ctx, nil, &org)
		if dis || !org {
			t.Fatalf("origin only: dis=%v org=%v, want false/true", dis, org)
		}

		// Both nil must not panic.
		ArmFlags(ctx, nil, nil)
	})
}

func TestBeforeWriteHookWiringAndConcurrency(t *testing.T) {
	req := &Request{ownerID: "o1", after: "a1", checkpoint: 2, claimToken: "tok1"}
	d := &concurrentWriteGateDeps{peer: &recordingPeer{rawResp: []byte(`{"allowed":true}`)}}

	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"nil ctx", nil},
		{"plain ctx", context.Background()},
		{"answer_again only", WithAnswerAgain(context.Background(), "a1")},
		{"explicit nil request", With(context.Background(), nil)},
		{"shadowed nil request", With(With(context.Background(), req), nil)},
	} {
		t.Run("nil_hook/"+tc.name, func(t *testing.T) {
			if hook := BeforeWriteHook(tc.ctx, d, "sess-1"); hook != nil {
				t.Fatal("expected nil hook when context has no resume request")
			}
		})
	}

	t.Run("armed hook forwards rpc params and cancels with ctx", func(t *testing.T) {
		peer := &recordingPeer{rawResp: []byte(`{"allowed":true}`)}
		deps := &concurrentWriteGateDeps{peer: peer}
		ctx, cancel := context.WithCancel(With(context.Background(), req))
		defer cancel()

		hook := BeforeWriteHook(ctx, deps, "sess-arm")
		if hook == nil {
			t.Fatal("expected non-nil hook for armed context")
		}
		if err := hook(); err != nil {
			t.Fatalf("first hook call failed: %v", err)
		}
		if peer.calls != 1 || peer.lastMethod != assistantwire.DeviceAssistantResumeCheck {
			t.Fatalf("peer calls=%d method=%q", peer.calls, peer.lastMethod)
		}
		if peer.lastParams["session_id"] != "sess-arm" ||
			peer.lastParams["owner_client_msg_id"] != "o1" ||
			peer.lastParams["claim_token"] != "tok1" {
			t.Fatalf("unexpected RPC params: %#v", peer.lastParams)
		}
		// Second invocation on same hook must refuse without contacting peer.
		err := hook()
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("second hook call err=%v, want refusal", err)
		}
		if peer.calls != 1 {
			t.Fatalf("peer.calls=%d after second hook call, want 1", peer.calls)
		}

		// A fresh hook created from the same ctx is an independent one-shot gate,
		// and respects ctx cancellation when invoked.
		cancel()
		cancelPeer := &recordingPeer{
			onCall: func(callCtx context.Context, _ string, _ map[string]any, _ any) error {
				return callCtx.Err()
			},
		}
		cancelDeps := &concurrentWriteGateDeps{peer: cancelPeer}
		hook2 := BeforeWriteHook(ctx, cancelDeps, "sess-arm")
		if hook2 == nil {
			t.Fatal("expected non-nil second hook")
		}
		err = hook2()
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("canceled hook2 err=%v, want refusal", err)
		}
		if cancelPeer.calls != 1 {
			t.Fatalf("cancelPeer.calls=%d, want 1", cancelPeer.calls)
		}
	})

	t.Run("concurrent race on single hook allows strictly one winner", func(t *testing.T) {
		const racers = 16
		entered := make(chan struct{})
		release := make(chan struct{})
		peer := &recordingPeer{
			onCall: func(_ context.Context, _ string, _ map[string]any, out any) error {
				close(entered)
				<-release
				if o, ok := out.(*struct {
					Allowed bool `json:"allowed"`
				}); ok {
					o.Allowed = true
				}
				return nil
			},
		}
		deps := &concurrentWriteGateDeps{peer: peer}
		hook := BeforeWriteHook(With(context.Background(), req), deps, "sess-race")
		if hook == nil {
			t.Fatal("expected non-nil hook")
		}

		start := make(chan struct{})
		var allowed, refused atomic.Int32
		var wg sync.WaitGroup
		for range racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				err := hook()
				if err == nil {
					allowed.Add(1)
					return
				}
				if ref, ok := asRefusal(err); ok && ref.code == assistantwire.CodeAnswerAgainChanged {
					refused.Add(1)
					return
				}
				t.Errorf("unexpected error from concurrent hook: %v", err)
			}()
		}

		close(start)
		<-entered
		close(release)
		wg.Wait()

		if allowed.Load() != 1 || refused.Load() != racers-1 {
			t.Fatalf("outcomes: allowed=%d refused=%d, want 1/%d", allowed.Load(), refused.Load(), racers-1)
		}
		if peer.calls != 1 {
			t.Fatalf("peer.calls=%d, want exactly 1", peer.calls)
		}
	})
}

func TestRapidArmFlagsAndBeforeWriteHook(t *testing.T) {
	req := &Request{ownerID: "o1", after: "a1", checkpoint: 1, claimToken: "tok1"}
	d := &concurrentWriteGateDeps{peer: &recordingPeer{rawResp: []byte(`{"allowed":true}`)}}

	rapid.Check(t, func(rt *rapid.T) {
		ctxKind := rapid.SampledFrom([]string{"nil", "plain", "answer_again", "resume", "both", "shadowed_nil"}).Draw(rt, "ctxKind")
		initDis := rapid.Bool().Draw(rt, "initDis")
		initOrg := rapid.Bool().Draw(rt, "initOrg")
		passDis := rapid.Bool().Draw(rt, "passDis")
		passOrg := rapid.Bool().Draw(rt, "passOrg")

		var ctx context.Context
		switch ctxKind {
		case "nil":
			ctx = nil
		case "plain":
			ctx = context.Background()
		case "answer_again":
			ctx = WithAnswerAgain(context.Background(), "a1")
		case "resume":
			ctx = With(context.Background(), req)
		case "both":
			ctx = WithAnswerAgain(With(context.Background(), req), "a1")
		case "shadowed_nil":
			ctx = With(With(context.Background(), req), nil)
		}

		armed := From(ctx) != nil
		dis, org := initDis, initOrg
		var disPtr, orgPtr *bool
		if passDis {
			disPtr = &dis
		}
		if passOrg {
			orgPtr = &org
		}
		ArmFlags(ctx, disPtr, orgPtr)

		wantDis := initDis || (armed && passDis)
		wantOrg := initOrg || (armed && passOrg)
		if dis != wantDis || org != wantOrg {
			rt.Fatalf("ctxKind=%s flags=(%v,%v), want (%v,%v)", ctxKind, dis, org, wantDis, wantOrg)
		}
		hook := BeforeWriteHook(ctx, d, "sess")
		if (hook != nil) != armed {
			rt.Fatalf("ctxKind=%s BeforeWriteHook non-nil=%v, want %v", ctxKind, hook != nil, armed)
		}
	})
}
