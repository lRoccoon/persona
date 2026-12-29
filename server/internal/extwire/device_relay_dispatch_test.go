package extwire

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestDeviceRelayCallGateWithdrawsBeforeDispatch(t *testing.T) {
	var gate DeviceRelayCallGate
	var calls, cancels int
	if gate.Cancel(func() { cancels++ }) {
		t.Fatal("cancel before dispatch reported a queued cancel frame")
	}
	if got := gate.Dispatch(func() bool { calls++; return true }); got != DeviceRelayWithdrawn {
		t.Fatalf("dispatch result = %v, want withdrawn", got)
	}
	if calls != 0 || cancels != 0 {
		t.Fatalf("withdrawn call queued frames: calls=%d cancels=%d", calls, cancels)
	}
}

func TestDeviceRelayCallGateOrdersCancelAfterDispatch(t *testing.T) {
	var gate DeviceRelayCallGate
	var order []string
	if got := gate.Dispatch(func() bool { order = append(order, "call"); return true }); got != DeviceRelayDispatched {
		t.Fatalf("dispatch result = %v, want dispatched", got)
	}
	if !gate.Cancel(func() { order = append(order, "cancel") }) {
		t.Fatal("cancel after dispatch did not queue a cancel frame")
	}
	if gate.Cancel(func() { order = append(order, "duplicate") }) {
		t.Fatal("second cancel queued a duplicate frame")
	}
	if len(order) != 2 || order[0] != "call" || order[1] != "cancel" {
		t.Fatalf("frame order = %v, want [call cancel]", order)
	}
}

func TestDeviceRelayCallGateQueueFullSkipsCancel(t *testing.T) {
	var gate DeviceRelayCallGate
	if got := gate.Dispatch(func() bool { return false }); got != DeviceRelayQueueFull {
		t.Fatalf("dispatch result = %v, want queue full", got)
	}
	if gate.Cancel(func() { t.Fatal("cancel queued for an undispatched call") }) {
		t.Fatal("failed dispatch still reported a cancel frame")
	}
}

func TestDeviceRelayCallGateHoldsCancelDuringDispatch(t *testing.T) {
	var gate DeviceRelayCallGate
	started, release := make(chan struct{}), make(chan struct{})
	dispatched, cancelled := make(chan DeviceRelayDispatchResult, 1), make(chan bool, 1)
	var mu sync.Mutex
	var order []string
	record := func(name string) { mu.Lock(); order = append(order, name); mu.Unlock() }
	go func() {
		dispatched <- gate.Dispatch(func() bool {
			record("call")
			close(started)
			select {
			case <-release:
				return true
			case <-time.After(3 * time.Second):
				return false
			}
		})
	}()
	receiveGateResult(t, started)
	cancelStarted := make(chan struct{})
	go func() { close(cancelStarted); cancelled <- gate.Cancel(func() { record("cancel") }) }()
	receiveGateResult(t, cancelStarted)
	select {
	case result := <-dispatched:
		t.Fatalf("dispatch completed before release: %v", result)
	case got := <-cancelled:
		t.Fatalf("cancel completed during dispatch: %v", got)
	default:
	}
	close(release)
	if got := receiveGateResult(t, dispatched); got != DeviceRelayDispatched {
		t.Fatalf("dispatch result = %v, want dispatched", got)
	}
	if !receiveGateResult(t, cancelled) {
		t.Fatal("cancel after dispatch did not queue")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "call" || order[1] != "cancel" {
		t.Fatalf("frame order = %v, want [call cancel]", order)
	}
}

func receiveGateResult[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for relay gate")
		var zero T
		return zero
	}
}

func TestDeviceRelayCallGateProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var gate DeviceRelayCallGate
		var queuedCalls, queuedCancels int
		enqueued, closed := false, false
		for step := range rapid.IntRange(1, 16).Draw(rt, "steps") {
			switch rapid.IntRange(0, 3).Draw(rt, "operation") {
			case 0, 1:
				fail := rapid.Bool().Draw(rt, "queue full")
				got := gate.Dispatch(func() bool {
					if fail {
						return false
					}
					queuedCalls++
					return true
				})
				if closed {
					if got != DeviceRelayWithdrawn {
						rt.Fatalf("step %d dispatch after close = %v, want withdrawn", step, got)
					}
					continue
				}
				if enqueued {
					if got != DeviceRelayDispatched {
						rt.Fatalf("step %d repeated dispatch = %v, want dispatched", step, got)
					}
					continue
				}
				if fail {
					if got != DeviceRelayQueueFull {
						rt.Fatalf("step %d full queue dispatch = %v, want queue full", step, got)
					}
					closed = true
					continue
				}
				if got != DeviceRelayDispatched {
					rt.Fatalf("step %d dispatch = %v, want dispatched", step, got)
				}
				enqueued = true
			case 2, 3:
				got := gate.Cancel(func() { queuedCancels++ })
				want := enqueued && !closed
				if got != want {
					rt.Fatalf("step %d cancel = %v, want %v (enqueued=%v closed=%v)", step, got, want, enqueued, closed)
				}
				closed = true
			}
		}
		if queuedCalls > 1 || queuedCancels > 1 {
			rt.Fatalf("gate queued too many frames: calls=%d cancels=%d", queuedCalls, queuedCancels)
		}
		if queuedCancels > 0 && queuedCalls != 1 {
			rt.Fatalf("cancel queued without a call frame: calls=%d cancels=%d", queuedCalls, queuedCancels)
		}
	})
}

func TestDeviceRelayAutoCancelOrigin(t *testing.T) {
	now := time.Now().UTC()
	origin := relayPolicyTestOrigin("mgr-a", "health", "dev_phone", HubDeviceRelayCall, 42, now)
	support := &wire.DeviceRelayOriginSupport{Version: 1, Required: true}
	before := time.Now().UTC()
	got := DeviceRelayAutoCancelOrigin(&origin, support, DeviceRelayCancelOriginTTL)
	after := time.Now().UTC()
	if got == nil {
		t.Fatal("protected bound call lost its cancel origin binding")
	}
	if got == &origin || origin.Operation != HubDeviceRelayCall {
		t.Fatalf("cancel origin mutated the call origin: got=%+v origin=%+v", got, origin)
	}
	if got.Operation != HubDeviceRelayCancel || got.Version != origin.Version || got.ManagerID != origin.ManagerID ||
		got.InstallationID != origin.InstallationID || got.InstallationGeneration != origin.InstallationGeneration ||
		got.Channel != origin.Channel || got.DeviceID != origin.DeviceID || got.Scope != origin.Scope {
		t.Fatalf("cancel origin identity = %+v, want cancel copy of %+v", got, origin)
	}
	if got.IssuedAt.Before(before) || got.IssuedAt.After(after) || got.ExpiresAt.Sub(got.IssuedAt) != DeviceRelayCancelOriginTTL {
		t.Fatalf("cancel origin window = %v..%v, want ttl %v", got.IssuedAt, got.ExpiresAt, DeviceRelayCancelOriginTTL)
	}
	if DeviceRelayAutoCancelOrigin(&origin, nil, DeviceRelayCancelOriginTTL) != nil {
		t.Fatal("legacy device without origin support received a cancel binding")
	}
	if DeviceRelayAutoCancelOrigin(nil, support, DeviceRelayCancelOriginTTL) != nil {
		t.Fatal("unbound call received a cancel binding")
	}
	if DeviceRelayAutoCancelOrigin(&origin, &wire.DeviceRelayOriginSupport{Version: 2}, DeviceRelayCancelOriginTTL) != nil {
		t.Fatal("unsupported origin version received a cancel binding")
	}
}

func TestDeviceRelayAutoCancelOriginProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		channel := rapid.SampledFrom([]string{"alpha", "health", "device-relay"}).Draw(rt, "channel")
		originPresent := rapid.Bool().Draw(rt, "origin present")
		var origin *wire.DeviceRelayOriginBinding
		if originPresent {
			value := relayPolicyTestOrigin("mgr-"+fmt.Sprint(rapid.IntRange(1, 9).Draw(rt, "manager")), channel, "dev_phone", HubDeviceRelayCall, int64(rapid.IntRange(1, 1000).Draw(rt, "generation")), time.Now().UTC())
			origin = &value
		}
		support := rapid.SampledFrom([]*wire.DeviceRelayOriginSupport{nil, {Version: 1}, {Version: 1, Required: true}, {Version: 2}}).Draw(rt, "support")
		ttl := time.Duration(rapid.IntRange(1, 60).Draw(rt, "ttl")) * time.Second
		before := time.Now().UTC()
		got := DeviceRelayAutoCancelOrigin(origin, support, ttl)
		after := time.Now().UTC()
		want := origin != nil && support != nil && support.Version == DeviceRelayOriginVersion
		if (got != nil) != want {
			rt.Fatalf("origin=%v support=%+v got=%+v, want bound=%v", origin, support, got, want)
		}
		if !want {
			return
		}
		if got.Operation != HubDeviceRelayCancel || got.ManagerID != origin.ManagerID || got.InstallationID != origin.InstallationID ||
			got.InstallationGeneration != origin.InstallationGeneration || got.Channel != origin.Channel || got.DeviceID != origin.DeviceID || got.Scope != origin.Scope {
			rt.Fatalf("cancel origin = %+v, want identity from %+v with cancel operation", got, origin)
		}
		if got.IssuedAt.Before(before) || got.IssuedAt.After(after) || got.ExpiresAt.Sub(got.IssuedAt) != ttl {
			rt.Fatalf("cancel origin window = %v..%v, want ttl %v", got.IssuedAt, got.ExpiresAt, ttl)
		}
	})
}
