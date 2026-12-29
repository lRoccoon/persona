package turnresume

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type fakePeer struct {
	allowed bool
	calls   int
	err     error
}

func (p *fakePeer) Call(_ context.Context, _ string, _ any, out any) error {
	p.calls++
	if p.err != nil {
		return p.err
	}
	if o, ok := out.(*struct {
		Allowed bool `json:"allowed"`
	}); ok {
		o.Allowed = p.allowed
	}
	return nil
}

type gateDeps struct {
	cause   proto.StopCause
	peer    *fakePeer
	refused bool
}

func (d *gateDeps) StopCause(string) proto.StopCause { return d.cause }
func (d *gateDeps) PeerCall() PeerCall               { return d.peer }
func (d *gateDeps) Refusal(string, string) error {
	d.refused = true
	return errors.New("refused")
}

func TestBeforeWriteChecksManagerOnce(t *testing.T) {
	req := &Request{ownerID: "o", claimToken: "tok"}
	d := &gateDeps{peer: &fakePeer{allowed: true}}
	gate := BeforeWrite(context.Background(), d, "s", req)
	if err := gate(); err != nil {
		t.Fatalf("allowed fence: %v", err)
	}
	if err := gate(); err == nil {
		t.Fatal("second write must be refused")
	}
	if d.peer.calls != 1 {
		t.Fatalf("manager check calls=%d, want exactly 1", d.peer.calls)
	}
}

func TestBeforeWriteRejectsStopAndDenied(t *testing.T) {
	req := &Request{ownerID: "o", claimToken: "tok"}
	d := &gateDeps{cause: proto.StopUser, peer: &fakePeer{allowed: true}}
	if err := BeforeWrite(context.Background(), d, "s", req)(); err == nil || !d.refused {
		t.Fatal("user stop must refuse")
	}
	d = &gateDeps{peer: &fakePeer{allowed: false}}
	if err := BeforeWrite(context.Background(), d, "s", req)(); err == nil {
		t.Fatal("manager denial must refuse")
	}
	d = &gateDeps{peer: &fakePeer{err: errors.New("unavailable")}}
	if err := BeforeWrite(context.Background(), d, "s", req)(); err == nil {
		t.Fatal("manager error must fail closed")
	}
}

func TestBeforeWriteNilAndIncompleteFence(t *testing.T) {
	if err := BeforeWrite(nil, nil, "s", nil)(); err == nil {
		t.Fatal("nil deps must refuse")
	}
	for _, tc := range []struct {
		name string
		req  *Request
	}{
		{"nil req", nil},
		{"empty owner", &Request{claimToken: "tok"}},
		{"empty token", &Request{ownerID: "o"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := &fakePeer{allowed: true}
			d := &gateDeps{peer: peer}
			if err := BeforeWrite(context.Background(), d, "s", tc.req)(); err == nil || !d.refused {
				t.Fatalf("incomplete fence must refuse, err=%v refused=%v", err, d.refused)
			}
			if peer.calls != 0 {
				t.Fatalf("peer.calls = %d, want 0 for incomplete fence", peer.calls)
			}
		})
	}
	// Nil ctx must not panic when fence and peer are valid.
	peer := &fakePeer{allowed: true}
	d := &gateDeps{peer: peer}
	if err := BeforeWrite(nil, d, "s", &Request{ownerID: "o", claimToken: "tok"})(); err != nil {
		t.Fatalf("BeforeWrite(nil ctx) failed: %v", err)
	}
}

func TestRapidBeforeWriteAndRequestInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		owner := rapid.SampledFrom([]string{"", "o1"}).Draw(rt, "owner")
		token := rapid.SampledFrom([]string{"", "tok1"}).Draw(rt, "token")
		stopped := rapid.Bool().Draw(rt, "stopped")
		allowed := rapid.Bool().Draw(rt, "allowed")
		nilReq := rapid.Bool().Draw(rt, "nilReq")
		nilCtx := rapid.Bool().Draw(rt, "nilCtx")

		var req *Request
		if !nilReq {
			hash := rapid.SliceOfN(rapid.Byte(), 0, 8).Draw(rt, "hash")
			req = &Request{ownerID: owner, claimToken: token, ownerHash: append([]byte(nil), hash...)}
			cloned := req.OwnerHash()
			if len(cloned) > 0 {
				cloned[0] ^= 0xff
			}
			if !bytes.Equal(req.OwnerHash(), hash) {
				rt.Fatal("OwnerHash mutation leaked into Request")
			}
		}
		peer := &fakePeer{allowed: allowed}
		cause := proto.StopRestart
		if stopped {
			cause = proto.StopUser
		}
		d := &gateDeps{cause: cause, peer: peer}
		var ctx context.Context
		if !nilCtx {
			ctx = context.Background()
		}
		gate := BeforeWrite(ctx, d, "s", req)
		err1 := gate()
		err2 := gate()
		if err2 == nil {
			rt.Fatal("second write must always be refused")
		}
		wantAllow := !nilReq && owner != "" && token != "" && !stopped && allowed
		if (err1 == nil) != wantAllow {
			rt.Fatalf("first err=%v wantAllow=%v (nilReq=%v owner=%q token=%q stopped=%v allowed=%v)",
				err1, wantAllow, nilReq, owner, token, stopped, allowed)
		}
		if peer.calls > 1 {
			rt.Fatalf("peer called %d times, want <= 1", peer.calls)
		}
		if (nilReq || owner == "" || token == "" || stopped) && peer.calls != 0 {
			rt.Fatalf("peer called %d times when fence/stop should have rejected early", peer.calls)
		}
	})
}

func TestBeforeWriteStopExitAndNonUserStopCauses(t *testing.T) {
	req := &Request{ownerID: "o1", claimToken: "tok1"}

	// Both StopUser and StopExit refuse early without calling PeerCall.
	for _, cause := range []proto.StopCause{proto.StopUser, proto.StopExit} {
		t.Run("refuse/"+string(cause), func(t *testing.T) {
			peer := &recordingPeer{rawResp: []byte(`{"allowed":true}`)}
			d := &concurrentWriteGateDeps{cause: cause, peer: peer}
			err := BeforeWrite(context.Background(), d, "sess-stop", req)()
			if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
				t.Fatalf("cause=%q err=%v, want refusal", cause, err)
			}
			if peer.calls != 0 || d.peerCallCalls != 0 {
				t.Fatalf("cause=%q contacted peer: peer.calls=%d peerCallCalls=%d", cause, peer.calls, d.peerCallCalls)
			}
		})
	}

	// Non-user stop causes proceed to PeerCall and succeed when allowed.
	nonUserCauses := []proto.StopCause{
		proto.StopUnknown,
		proto.StopIdle,
		proto.StopTaskCompleted,
		proto.StopRestart,
		proto.StopResumeFailed,
		proto.StopCompactFailed,
		proto.StopUsageLimit,
		proto.StopTransientError,
		proto.StopTimeout,
	}
	for _, cause := range nonUserCauses {
		t.Run("allow/"+cause.String(), func(t *testing.T) {
			peer := &recordingPeer{rawResp: []byte(`{"allowed":true}`)}
			d := &concurrentWriteGateDeps{cause: cause, peer: peer}
			if err := BeforeWrite(context.Background(), d, "sess-ok", req)(); err != nil {
				t.Fatalf("cause=%q err=%v, want nil", cause, err)
			}
			if peer.calls != 1 {
				t.Fatalf("cause=%q peer.calls=%d, want 1", cause, peer.calls)
			}
		})
	}
}

func TestBeforeWriteNilPeerAndRPCContract(t *testing.T) {
	req := &Request{ownerID: "owner-42", claimToken: "claim-99"}

	t.Run("nil PeerCall refuses cleanly", func(t *testing.T) {
		d := &concurrentWriteGateDeps{cause: proto.StopRestart, peer: nil}
		err := BeforeWrite(context.Background(), d, "sess-nil-peer", req)()
		ref, ok := asRefusal(err)
		if !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("nil peer err=%v, want refusal", err)
		}
		if ref.reason != "the manager fence is unavailable" {
			t.Fatalf("nil peer reason=%q, want manager fence unavailable", ref.reason)
		}
	})

	t.Run("exact RPC method, params, JSON decoding, and error-plus-allowed fail-closed", func(t *testing.T) {
		peer := &recordingPeer{rawResp: []byte(`{"allowed":true}`)}
		d := &concurrentWriteGateDeps{cause: proto.StopRestart, peer: peer}
		if err := BeforeWrite(context.Background(), d, "sess-rpc", req)(); err != nil {
			t.Fatalf("allowed check failed: %v", err)
		}
		if peer.lastMethod != assistantwire.DeviceAssistantResumeCheck {
			t.Fatalf("method = %q, want %q", peer.lastMethod, assistantwire.DeviceAssistantResumeCheck)
		}
		if len(peer.lastParams) != 3 ||
			peer.lastParams["session_id"] != "sess-rpc" ||
			peer.lastParams["owner_client_msg_id"] != "owner-42" ||
			peer.lastParams["claim_token"] != "claim-99" {
			t.Fatalf("params = %#v, want exact 3 resume-check keys", peer.lastParams)
		}

		// If peer.Call returns an error even after setting allowed=true, BeforeWrite must fail closed.
		errPeer := &recordingPeer{
			rawResp: []byte(`{"allowed":true}`),
			err:     errors.New("transport reset"),
		}
		dErr := &concurrentWriteGateDeps{cause: proto.StopRestart, peer: errPeer}
		err := BeforeWrite(context.Background(), dErr, "sess-rpc", req)()
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("error+allowed err=%v, want refusal", err)
		}

		// Empty JSON object leaves Allowed=false and must fail closed.
		emptyPeer := &recordingPeer{rawResp: []byte(`{}`)}
		dEmpty := &concurrentWriteGateDeps{cause: proto.StopRestart, peer: emptyPeer}
		err = BeforeWrite(context.Background(), dEmpty, "sess-rpc", req)()
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("empty json response err=%v, want refusal", err)
		}
	})
}

func TestBeforeWriteContextDeadlineAndCancellation(t *testing.T) {
	req := &Request{ownerID: "o1", claimToken: "tok1"}

	t.Run("bounds checkCtx to 5s and cancels on return", func(t *testing.T) {
		peer := &recordingPeer{rawResp: []byte(`{"allowed":true}`)}
		d := &concurrentWriteGateDeps{peer: peer}
		before := time.Now()
		if err := BeforeWrite(context.Background(), d, "s1", req)(); err != nil {
			t.Fatalf("BeforeWrite failed: %v", err)
		}
		if !peer.lastHasDeadline {
			t.Fatal("checkCtx had no deadline")
		}
		remaining := peer.lastDeadline.Sub(before)
		if remaining <= 0 || remaining > 6*time.Second {
			t.Fatalf("checkCtx deadline offset = %v, want within (0, 6s]", remaining)
		}
		// defer cancel() must cancel checkCtx before BeforeWrite returns.
		if peer.lastCtx.Err() == nil {
			t.Fatal("checkCtx was not canceled when BeforeWrite returned")
		}
	})

	t.Run("respects tighter parent deadline", func(t *testing.T) {
		tightParent, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		parentDL, _ := tightParent.Deadline()

		peer := &recordingPeer{rawResp: []byte(`{"allowed":true}`)}
		d := &concurrentWriteGateDeps{peer: peer}
		if err := BeforeWrite(tightParent, d, "s1", req)(); err != nil {
			t.Fatalf("BeforeWrite with tight parent failed: %v", err)
		}
		if peer.lastDeadline.After(parentDL) {
			t.Fatalf("checkCtx deadline %v exceeded tighter parent deadline %v", peer.lastDeadline, parentDL)
		}
	})

	t.Run("concurrent parent cancellation unblocks peer.Call and fails closed", func(t *testing.T) {
		parent, cancel := context.WithCancel(context.Background())
		entered := make(chan struct{})
		peer := &recordingPeer{
			onCall: func(callCtx context.Context, _ string, _ map[string]any, _ any) error {
				close(entered)
				<-callCtx.Done()
				return callCtx.Err()
			},
		}
		d := &concurrentWriteGateDeps{peer: peer}
		gate := BeforeWrite(parent, d, "s-cancel", req)

		errCh := make(chan error, 1)
		go func() { errCh <- gate() }()
		<-entered
		cancel()

		err := <-errCh
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("canceled gate err=%v, want refusal", err)
		}
		// Subsequent attempt after cancellation must still fail closed without calling peer.
		err2 := gate()
		if ref, ok := asRefusal(err2); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("second attempt err=%v, want refusal", err2)
		}
		if peer.calls != 1 {
			t.Fatalf("peer.calls=%d, want 1", peer.calls)
		}
	})
}

func TestBeforeWriteFailedFirstAttemptNeverRetries(t *testing.T) {
	cases := []struct {
		name string
		req  *Request
		deps func() *concurrentWriteGateDeps
	}{
		{
			name: "incomplete request",
			req:  &Request{ownerID: "o1"},
			deps: func() *concurrentWriteGateDeps {
				return &concurrentWriteGateDeps{peer: &recordingPeer{rawResp: []byte(`{"allowed":true}`)}}
			},
		},
		{
			name: "user stop",
			req:  &Request{ownerID: "o1", claimToken: "tok"},
			deps: func() *concurrentWriteGateDeps {
				return &concurrentWriteGateDeps{cause: proto.StopUser, peer: &recordingPeer{rawResp: []byte(`{"allowed":true}`)}}
			},
		},
		{
			name: "nil peer",
			req:  &Request{ownerID: "o1", claimToken: "tok"},
			deps: func() *concurrentWriteGateDeps {
				return &concurrentWriteGateDeps{peer: nil}
			},
		},
		{
			name: "manager denied",
			req:  &Request{ownerID: "o1", claimToken: "tok"},
			deps: func() *concurrentWriteGateDeps {
				return &concurrentWriteGateDeps{peer: &recordingPeer{rawResp: []byte(`{"allowed":false}`)}}
			},
		},
		{
			name: "manager error",
			req:  &Request{ownerID: "o1", claimToken: "tok"},
			deps: func() *concurrentWriteGateDeps {
				return &concurrentWriteGateDeps{peer: &recordingPeer{err: errors.New("offline")}}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := tc.deps()
			gate := BeforeWrite(context.Background(), d, "s1", tc.req)
			if err := gate(); err == nil {
				t.Fatal("first attempt must refuse")
			}
			// Mutate deps to a healthy state; second attempt must still refuse via atomic.Bool.
			d.mu.Lock()
			d.cause = proto.StopRestart
			d.peer = &recordingPeer{rawResp: []byte(`{"allowed":true}`)}
			stopBefore := d.stopCauseCalls
			peerBefore := d.peerCallCalls
			d.mu.Unlock()

			err2 := gate()
			ref, ok := asRefusal(err2)
			if !ok || ref.code != assistantwire.CodeAnswerAgainChanged || ref.reason != "this continuation was already attempted" {
				t.Fatalf("second attempt = %v, want already-attempted refusal", err2)
			}
			if d.stopCauseCalls != stopBefore || d.peerCallCalls != peerBefore {
				t.Fatal("second attempt must not re-check StopCause or PeerCall")
			}
		})
	}
}

func TestBeforeWriteConcurrentRaceSingleWinner(t *testing.T) {
	req := &Request{ownerID: "o-race", claimToken: "tok-race"}

	for _, managerAllows := range []bool{true, false} {
		name := "denied"
		if managerAllows {
			name = "allowed"
		}
		t.Run(name, func(t *testing.T) {
			const racers = 32
			entered := make(chan struct{})
			release := make(chan struct{})
			peer := &recordingPeer{
				onCall: func(_ context.Context, _ string, _ map[string]any, out any) error {
					close(entered)
					<-release
					if o, ok := out.(*struct {
						Allowed bool `json:"allowed"`
					}); ok {
						o.Allowed = managerAllows
					}
					return nil
				},
			}
			d := &concurrentWriteGateDeps{cause: proto.StopRestart, peer: peer}
			gate := BeforeWrite(context.Background(), d, "sess-race", req)

			start := make(chan struct{})
			var okCount, refCount atomic.Int32
			var wg sync.WaitGroup
			for range racers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					err := gate()
					if err == nil {
						okCount.Add(1)
						return
					}
					if ref, ok := asRefusal(err); ok && ref.code == assistantwire.CodeAnswerAgainChanged {
						refCount.Add(1)
						return
					}
					t.Errorf("unexpected error: %v", err)
				}()
			}

			close(start)
			<-entered
			close(release)
			wg.Wait()

			wantOK := int32(0)
			if managerAllows {
				wantOK = 1
			}
			wantRef := int32(racers) - wantOK
			if okCount.Load() != wantOK || refCount.Load() != wantRef {
				t.Fatalf("outcomes: ok=%d refused=%d, want %d/%d", okCount.Load(), refCount.Load(), wantOK, wantRef)
			}
			if peer.calls != 1 || d.stopCauseCalls != 1 {
				t.Fatalf("side effects: peer.calls=%d stopCauseCalls=%d, want 1/1", peer.calls, d.stopCauseCalls)
			}
		})
	}
}
