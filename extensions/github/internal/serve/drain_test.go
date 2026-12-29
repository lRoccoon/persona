package serve

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// An old host never advertises extension_drain: the gate is never enabled, so the Drain handler answers
// unknown_method and every call is admitted, exactly as before this feature existed.
func TestDrainUnknownOnOldHost(t *testing.T) {
	var gate ext.DrainGate
	s := &server{drain: &gate, c: &fake{}}

	_, err := gate.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
	var e *ext.Error
	if !errors.As(err, &e) || e.Code != wire.ErrorCodeUnknownMethod {
		t.Fatalf("drain on an old host: %v, want unknown_method", err)
	}
	if _, err := s.handle(t.Context(), MManifest, nil); err != nil {
		t.Fatalf("calls must keep working without the capability: %v", err)
	}
}

// Once the host advertises drain, draining rejects new connector calls and resumes them afterwards.
func TestDrainPausesConnectorCalls(t *testing.T) {
	var gate ext.DrainGate
	gate.Enable(true)
	s := &server{drain: &gate, c: &fake{}}

	if res, err := gate.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil ||
		!res.Drained || !res.SafeToCutover {
		t.Fatalf("idle drain: %+v, %v", res, err)
	}
	if _, err := s.handle(t.Context(), MManifest, nil); err == nil {
		t.Fatal("a new connector call was admitted while drained")
	}
	if res, err := gate.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionResume}); err != nil || !res.Resumed {
		t.Fatalf("resume: %+v, %v", res, err)
	}
	if _, err := s.handle(t.Context(), MManifest, nil); err != nil {
		t.Fatalf("connector call after resume: %v", err)
	}
}

// A write stuck against the fake GitHub holds an active unit: drain reports not safe until it finishes.
func TestDrainWaitsForRunningWrite(t *testing.T) {
	var gate ext.DrainGate
	gate.Enable(true)
	started, release := make(chan struct{}), make(chan struct{})
	f := &countingActionsFake{doFn: func(ctx context.Context, name string, _ json.RawMessage) (connector.WriteResult, error) {
		close(started)
		<-release
		return connector.WriteResult{Text: "ok"}, nil
	}}
	s := &server{drain: &gate, c: f}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.handle(context.Background(), MDo, []byte(`{"request_id":"req-1","name":"github_comment","args":{"repo":"o/r","number":1,"body":"hi"}}`))
	}()
	<-started

	if res, err := gate.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil ||
		res.SafeToCutover {
		t.Fatalf("drain while the write runs: %+v, %v", res, err)
	}
	if _, err := s.handle(context.Background(), MDo, []byte(`{"request_id":"req-2","name":"github_comment","args":{"repo":"o/r","number":1,"body":"hi"}}`)); err == nil {
		t.Fatal("a second write was admitted while drained")
	}
	close(release)
	<-done

	if res, err := gate.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil ||
		!res.SafeToCutover {
		t.Fatalf("status after the write finished: %+v, %v", res, err)
	}
}
