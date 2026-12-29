package ext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHubNodesCallEncodesParamsAndDecodesResult(t *testing.T) {
	type reqPayload struct {
		Vault string `json:"vault"`
		Quiet bool   `json:"quiet,omitempty"`
	}
	type respPayload struct {
		Count int    `json:"count"`
		Label string `json:"label"`
	}

	var gotMethod string
	var gotRaw json.RawMessage
	h := scriptedHub(t, func(method string, params json.RawMessage) (any, *Error) {
		gotMethod, gotRaw = method, append(json.RawMessage(nil), params...)
		return respPayload{Count: 3, Label: "ready"}, nil
	})

	var out respPayload
	if err := h.NodesCall(context.Background(), wire.HubMachineID("mac-1"), "op.items", reqPayload{Vault: "dev", Quiet: true}, &out); err != nil {
		t.Fatalf("NodesCall: %v", err)
	}
	if gotMethod != "nodes.call" {
		t.Fatalf("method = %q, want nodes.call", gotMethod)
	}
	if err := wire.ValidateParams("nodes.call", gotRaw); err != nil {
		t.Fatalf("wire.ValidateParams(%s): %v", gotRaw, err)
	}
	var sent wire.NodesCallParams
	if err := json.Unmarshal(gotRaw, &sent); err != nil {
		t.Fatalf("unmarshal sent params: %v", err)
	}
	if sent.Machine != "mac-1" || sent.Method != "op.items" {
		t.Fatalf("sent envelope = %+v", sent)
	}
	var inner reqPayload
	if err := json.Unmarshal(sent.Params, &inner); err != nil || inner.Vault != "dev" || !inner.Quiet {
		t.Fatalf("sent inner params = %s (%v)", sent.Params, err)
	}
	if out.Count != 3 || out.Label != "ready" {
		t.Fatalf("decoded result = %+v", out)
	}
}

func TestHubNodesCallNilParamsAndNilOut(t *testing.T) {
	var gotRaw json.RawMessage
	h := scriptedHub(t, func(_ string, params json.RawMessage) (any, *Error) {
		gotRaw = append(json.RawMessage(nil), params...)
		return map[string]any{"ok": true}, nil
	})

	if err := h.NodesCall(context.Background(), wire.HubMachineID("m1"), "node.ping", nil, nil); err != nil {
		t.Fatalf("NodesCall(nil params, nil out): %v", err)
	}
	if err := wire.ValidateParams("nodes.call", gotRaw); err != nil {
		t.Fatalf("wire.ValidateParams(%s): %v", gotRaw, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(gotRaw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, hasParams := fields["params"]; hasParams {
		t.Fatalf("nil params should be omitted on the wire, got %s", gotRaw)
	}
}

func TestHubNodesCallMarshalErrorDoesNotSendFrame(t *testing.T) {
	called := false
	h := scriptedHub(t, func(string, json.RawMessage) (any, *Error) {
		called = true
		return struct{}{}, nil
	})
	if err := h.NodesCall(context.Background(), wire.HubMachineID("m1"), "node.ping", func() {}, nil); err == nil {
		t.Fatal("expected marshal error for function params")
	}
	if called {
		t.Fatal("hub was called despite params marshal error")
	}
}

func TestHubNodesCallPropagatesErrorsAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		code        string
		wantOffline bool
	}{
		{"offline", wire.NodesErrorCodeOffline, true},
		{"not_running", wire.NodesErrorCodeNotRunning, false},
		{"permission_denied", wire.ErrorCodePermissionDenied, false},
		{"unsupported", wire.ErrorCodeUnsupported, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := scriptedHub(t, func(string, json.RawMessage) (any, *Error) {
				return nil, &Error{Code: tc.code, Message: "refused: " + tc.code}
			})
			err := h.NodesCall(context.Background(), wire.HubMachineID("m1"), "demo.op", map[string]any{}, nil)
			var wireErr *Error
			if !errors.As(err, &wireErr) || wireErr.Code != tc.code {
				t.Fatalf("err = %v, want *Error code %q", err, tc.code)
			}
			if got := IsNodeOffline(err); got != tc.wantOffline {
				t.Fatalf("IsNodeOffline(%v) = %v, want %v", err, got, tc.wantOffline)
			}
		})
	}

	h := scriptedHub(t, func(string, json.RawMessage) (any, *Error) {
		t.Error("hub should not be called with a canceled context")
		return struct{}{}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.NodesCall(ctx, wire.HubMachineID("m1"), "demo.op", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
}

func TestHubNodesCallConcurrentRace(t *testing.T) {
	h := scriptedHub(t, func(method string, raw json.RawMessage) (any, *Error) {
		if method != "nodes.call" {
			return nil, &Error{Code: wire.ErrorCodeUnknownMethod, Message: method}
		}
		var p wire.NodesCallParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &Error{Code: wire.ErrorCodeUnsupported, Message: err.Error()}
		}
		if p.Machine == "offline-node" {
			return nil, &Error{Code: wire.NodesErrorCodeOffline, Message: "machine offline"}
		}
		var in struct {
			Seq int `json:"seq"`
		}
		if err := json.Unmarshal(p.Params, &in); err != nil {
			return nil, &Error{Code: "invalid_params", Message: err.Error()}
		}
		return map[string]any{"machine": p.Machine, "method": p.Method, "seq": in.Seq}, nil
	})

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(seq int) {
			defer wg.Done()
			if seq%4 == 0 {
				err := h.NodesCall(context.Background(), wire.HubMachineID("offline-node"), "demo.echo", map[string]int{"seq": seq}, nil)
				if !IsNodeOffline(err) {
					errs <- fmt.Errorf("worker %d: expected offline error, got %v", seq, err)
				}
				return
			}
			machine := wire.HubMachineID(fmt.Sprintf("m-%d", seq))
			method := fmt.Sprintf("demo.op_%d", seq)
			var out struct {
				Machine wire.HubMachineID `json:"machine"`
				Method  string            `json:"method"`
				Seq     int               `json:"seq"`
			}
			if err := h.NodesCall(context.Background(), machine, method, map[string]int{"seq": seq}, &out); err != nil {
				errs <- fmt.Errorf("worker %d: %w", seq, err)
				return
			}
			if out.Machine != machine || out.Method != method || out.Seq != seq {
				errs <- fmt.Errorf("worker %d: mismatched reply %+v", seq, out)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

type stubCodedError struct {
	code string
	msg  string
}

func (e stubCodedError) Error() string                        { return e.msg }
func (e stubCodedError) WireError() (string, json.RawMessage) { return e.code, nil }

func TestIsNodeOffline(t *testing.T) {
	var nilExtErr *Error
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"typed nil ext.Error", nilExtErr, false},
		{"direct offline", &Error{Code: wire.NodesErrorCodeOffline, Message: "machine m1 is offline"}, true},
		{"wrapped offline", fmt.Errorf("call failed: %w", &Error{Code: wire.NodesErrorCodeOffline, Message: "offline"}), true},
		{"not_running", &Error{Code: wire.NodesErrorCodeNotRunning, Message: "not running"}, false},
		{"permission_denied", &Error{Code: wire.ErrorCodePermissionDenied, Message: "denied"}, false},
		{"unsupported", &Error{Code: wire.ErrorCodeUnsupported, Message: "bad"}, false},
		{"empty code", &Error{Message: "offline"}, false},
		{"coded offline", stubCodedError{code: wire.NodesErrorCodeOffline, msg: "away"}, true},
		{"wrapped coded offline", fmt.Errorf("rpc: %w", stubCodedError{code: wire.NodesErrorCodeOffline, msg: "away"}), true},
		{"coded other", stubCodedError{code: wire.NodesErrorCodeNotRunning, msg: "stopped"}, false},
		{"plain error", errors.New("offline"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNodeOffline(tc.err); got != tc.want {
				t.Fatalf("IsNodeOffline(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
