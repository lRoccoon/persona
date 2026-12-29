package extwire

import (
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// DeviceRelayCallFrame is the outbound frame that dispatches one call to a device relay channel.
type DeviceRelayCallFrame struct {
	Type          string                         `json:"type"`
	Channel       string                         `json:"channel"`
	CallID        wire.DeviceRelayCallID         `json:"call_id"`
	DeadlineMs    int                            `json:"deadline_ms"`
	OriginBinding *wire.DeviceRelayOriginBinding `json:"origin_binding,omitempty"`
	Payload       wire.DeviceRelayPayload        `json:"payload"`
}

// DeviceRelayCancelFrame is the outbound frame that cancels one in-flight call on a device relay channel.
type DeviceRelayCancelFrame struct {
	Type          string                         `json:"type"`
	Channel       string                         `json:"channel"`
	CallID        wire.DeviceRelayCallID         `json:"call_id"`
	Reason        string                         `json:"reason"`
	OriginBinding *wire.DeviceRelayOriginBinding `json:"origin_binding,omitempty"`
}

// DeviceRelayCallGate serializes one relay call's dispatch and cancel frames so the device outbound queue
// never receives a cancel frame before its call frame. The zero value is ready to dispatch.
type DeviceRelayCallGate struct {
	mu       sync.Mutex
	enqueued bool
	closed   bool
}

// DeviceRelayDispatchResult is the outcome of dispatching a relay call frame.
type DeviceRelayDispatchResult uint8

const (
	// DeviceRelayDispatched means the call frame was queued.
	DeviceRelayDispatched DeviceRelayDispatchResult = iota
	// DeviceRelayWithdrawn means a cancel arrived before dispatch and neither frame should be queued.
	DeviceRelayWithdrawn
	// DeviceRelayQueueFull means the call frame could not be queued.
	DeviceRelayQueueFull
)

// Dispatch queues the call frame unless a cancel already withdrew it. The send callback runs under the gate
// so a cancel arriving during dispatch queues strictly after the call frame.
func (g *DeviceRelayCallGate) Dispatch(send func() bool) DeviceRelayDispatchResult {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return DeviceRelayWithdrawn
	}
	if g.enqueued {
		return DeviceRelayDispatched
	}
	if !send() {
		g.closed = true
		return DeviceRelayQueueFull
	}
	g.enqueued = true
	return DeviceRelayDispatched
}

// Cancel queues the cancel frame only after a dispatched call frame and at most once. Before dispatch it
// withdraws the call so neither frame is queued. It reports whether the cancel frame was queued.
func (g *DeviceRelayCallGate) Cancel(send func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.enqueued || g.closed {
		g.closed = true
		return false
	}
	g.closed = true
	send()
	return true
}

// DeviceRelayAutoCancelOrigin returns the origin binding for a call cancelled automatically by timeout or
// caller context. It reissues the verified installation identity for a cancel frame only when the call was
// bound and the target channel negotiated origin binding; legacy calls and devices keep a nil binding.
func DeviceRelayAutoCancelOrigin(origin *wire.DeviceRelayOriginBinding, support *wire.DeviceRelayOriginSupport, ttl time.Duration) *wire.DeviceRelayOriginBinding {
	if origin == nil || !deviceRelayOriginSupported(support) {
		return nil
	}
	cancel := *origin
	cancel.Operation = HubDeviceRelayCancel
	return DeviceRelayFrameOriginWhen(&cancel, true, ttl)
}
