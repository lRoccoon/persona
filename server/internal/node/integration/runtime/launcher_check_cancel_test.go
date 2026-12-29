package runtime

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestLauncherCheckCancelTargetsOnlyItsOwnRequest(t *testing.T) {
	n := startDynamicNode(t)
	const method = "launchers.check"
	n.hub.Cancels[method] = true
	conn := dialRuntimeSocket(t, n.socket)
	defer conn.Close()
	rt := rpc.New("health", conn)
	started, cancelled, release := make(chan string, 2), make(chan string, 2), make(chan struct{})
	rt.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != "launchers.check" {
			return map[string]any{}, nil
		}
		var request struct{ Model string }
		if err := json.Unmarshal(params, &request); err != nil {
			return nil, err
		}
		started <- request.Model
		select {
		case <-ctx.Done():
			cancelled <- request.Model
			return nil, ctx.Err()
		case <-release:
			return proto.LauncherCheck{OK: true, Model: request.Model, Answer: "OK"}, nil
		}
	}
	go func() { _ = rt.Serve(n.ctx, conn) }()
	ctx, stop := context.WithTimeout(n.ctx, 10*time.Second)
	defer stop()
	const name = "fixture-check"
	if err := rt.Call(ctx, "runtime.hello", map[string]any{"runtime": name, "agent": "reviewer", "launcher": name, "caps": map[string]bool{"start": true, "check": true}}, nil); err != nil {
		t.Fatal(err)
	}
	run := func(callCtx context.Context, model string) <-chan proto.LauncherCheck {
		done := make(chan proto.LauncherCheck, 1)
		go func() {
			var result proto.LauncherCheck
			if err := n.hub.Call(callCtx, method, map[string]string{"name": name, "model": model}, &result); err != nil {
				result.Error = err.Error()
			}
			done <- result
		}()
		select {
		case got := <-started:
			if got != model {
				t.Fatalf("started %q, want %q", got, model)
			}
		case got := <-done:
			t.Fatalf("probe returned before reaching the runtime: %+v", got)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return done
	}
	firstCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	first := run(firstCtx, "first")
	second := run(ctx, "second")
	cancel()
	select {
	case got := <-cancelled:
		if got != "first" {
			t.Fatalf("wrong probe cancelled: %s", got)
		}
	case <-ctx.Done():
		t.Fatal("runtime did not receive cancellation")
	}
	close(release)
	if got := <-first; got.OK || got.Error == "" {
		t.Fatalf("cancelled check: %+v", got)
	}
	if got := <-second; !got.OK || got.Model != "second" || got.Answer != "OK" {
		t.Fatalf("other check: %+v", got)
	}
}
