package clientoptest

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CheckOrdinaryChannelSendUncertain verifies that an ordinary channel send that reached the manager keeps its
// uncertain outcome: a caller's cancellation or deadline is never evidence that the node skipped it.
func CheckOrdinaryChannelSendUncertain(t *testing.T, connect func(*testing.T, rpc.Handler) func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error)) {
	t.Helper()
	t.Run("plan continuation retains its mode and is delivered once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var writes atomic.Int32
			call := connect(t, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				if method != devicewire.MethodCall {
					return map[string]any{}, nil
				}
				var forwarded devicewire.NodeCall
				var input map[string]any
				if json.Unmarshal(params, &forwarded) != nil || forwarded.Method != "session.send" ||
					json.Unmarshal(forwarded.Params, &input) != nil || input["permission_mode"] != "plan" ||
					input["client_msg_id"] != "turn-resume:read-only" || input["session_id"] != "plan-locked" {
					return nil, errors.New("lost the plan continuation or its delivery identity")
				}
				writes.Add(1)
				return map[string]any{"ok": true}, nil
			})
			req := assistantwire.DeviceCall{Device: "m1", Method: assistantwire.DeviceSessionSendOnce,
				Params: json.RawMessage(`{"client_msg_id":"turn-resume:read-only","session_id":"plan-locked","text":"Resume","permission_mode":"plan"}`)}
			for range 2 {
				if _, err := call(t.Context(), req); err != nil {
					t.Fatal(err)
				}
			}
			if writes.Load() != 1 {
				t.Fatalf("plan continuation sends = %d, want 1", writes.Load())
			}
		})
	})
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started, ended := make(chan struct{}), make(chan string, 1)
				var writes atomic.Int32
				call := connect(t, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
					if method != devicewire.MethodCall {
						return map[string]any{}, nil
					}
					var call devicewire.NodeCall
					if err := json.Unmarshal(params, &call); err != nil || call.Method != "session.send" {
						t.Fatalf("unexpected manager write: %s", params)
					}
					if writes.Add(1) == 1 {
						close(started)
					}
					select {
					case <-ctx.Done():
						ended <- "cancelled"
					case <-time.After(300 * time.Millisecond):
						ended <- "ran on"
					}
					return map[string]any{"ok": true}, nil
				})
				req := assistantwire.DeviceCall{Device: "m1", Method: assistantwire.DeviceSessionSendOnce,
					Params: json.RawMessage(`{"client_msg_id":"in-flight","session_id":"worker","text":"continue"}`)}
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				defer cancel()
				done := make(chan error, 1)
				go func() { _, err := call(ctx, req); done <- err }()
				receiveWithin(t, started, time.Second, "manager did not receive session.send")
				if cause == context.Canceled {
					cancel()
				}
				err := receiveWithin(t, done, time.Second, "channel send")
				if !errors.Is(err, cause) || errors.Is(err, rpc.ErrNotSent) || buswire.NotDispatched(err) {
					t.Fatalf("post-dispatch failure = %v, want %v without not-sent evidence", err, cause)
				}
				select {
				case got := <-ended:
					if got != "ran on" {
						t.Fatalf("ordinary channel send was %q; the manager must run on", got)
					}
				case <-time.After(time.Second):
					t.Fatal("manager's ordinary send did not finish")
				}
				_, err = call(t.Context(), req)
				var re *rpc.Error
				if !errors.As(err, &re) || re.Code != assistantwire.CodeChannelSendInDoubt || errors.Is(err, rpc.ErrNotSent) || writes.Load() != 1 {
					t.Fatalf("uncertain write retried or marked unsent: %v, writes=%d", err, writes.Load())
				}
			})
		})
	}
}
