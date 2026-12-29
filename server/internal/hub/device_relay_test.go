package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type relayTestReply struct {
	result wire.DeviceRelayCallResult
	err    error
}

type relayTestFataler interface{ Fatalf(string, ...any) }

func startTestRelayCall(ctx context.Context, h *Hub, manager, owner, request string) <-chan relayTestReply {
	reply := make(chan relayTestReply, 1)
	go func() {
		result, err := h.hubDeviceRelayCall(ctx, manager, owner, json.RawMessage(request))
		reply <- relayTestReply{result, err}
	}()
	return reply
}

func receiveTestRelay[T any](t relayTestFataler, ch <-chan T) T {
	select {
	case value := <-ch:
		return value
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for relay %T", ch)
		var zero T
		return zero
	}
}

func readTestRelayFrame[T any](t relayTestFataler, c *client) T {
	var frame T
	if err := json.Unmarshal(receiveTestRelay(t, c.out), &frame); err != nil {
		t.Fatalf("decode relay frame: %v", err)
	}
	return frame
}

func testRelaySuccess(frame deviceRelayCallFrame, result string) []byte {
	return fmt.Appendf(nil, `{"type":"device_relay_result","channel":%q,"call_id":%q,"ok":true,"result":%s}`, frame.Channel, frame.CallID, result)
}

func addTestRelayClient(t *testing.T, h *Hub, deviceID, role string, sim bool, since time.Time) (*client, chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	c := &client{hub: h, out: make(chan []byte, 64), done: done, device: deviceID, role: role, sim: sim, since: since, activeAt: since}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	t.Cleanup(func() { h.mu.Lock(); delete(h.clients, c); h.mu.Unlock() })
	return c, done
}

func relayRegisterFrame(channel, deviceID, name, platform, appVersion string, meta any) []byte {
	m := map[string]any{"type": "device_relay_register", "channel": channel, "protocol_version": 1, "device_id": deviceID, "device_name": name}
	if platform != "" {
		m["platform"] = platform
	}
	if appVersion != "" {
		m["app_version"] = appVersion
	}
	if meta != nil {
		m["meta"] = meta
	}
	b, _ := json.Marshal(m)
	return b
}

func TestDeviceRelayRegistrationIsolationLimitsAndDiscovery(t *testing.T) {
	h := newTestHub(t)
	now := time.Now().UTC()

	// Answer-only, scoped, read-only, and transient pairing credentials cannot register relay channels.
	for _, denied := range []struct{ id, role string }{{"dev_watch", roleAnswer}, {"dev_scoped", roleScoped}, {"dev_readonly", roleReadOnly}, {"pair_transient", roleFull}} {
		c, _ := addTestRelayClient(t, h, denied.id, denied.role, false, now)
		h.onClientMessage(context.Background(), c, relayRegisterFrame("alpha", denied.id, denied.id, "web", "1.0", map[string]any{"k": 1}))
	}

	// Dropped/closed client cannot register channels after dropClient.
	droppedClient, droppedDone := addTestRelayClient(t, h, "dev_dropped_reg", roleFull, false, now)
	close(droppedDone)
	h.dropClient(droppedClient)
	h.onClientMessage(context.Background(), droppedClient, relayRegisterFrame("alpha", "dev_dropped_reg", "Dropped", "android", "1.0", nil))

	// Simulator, secondary real device (with client_hello fallback), and two overlapping connections for primary.
	simClient, _ := addTestRelayClient(t, h, "dev_sim", roleFull, true, now.Add(4*time.Second))
	secondReal, _ := addTestRelayClient(t, h, "dev_second", roleFull, false, now.Add(2*time.Second))
	secondReal.mu.Lock()
	secondReal.meta.Platform = "ios"
	secondReal.meta.Version = "2.1.0"
	secondReal.mu.Unlock()
	oldPrimary, _ := addTestRelayClient(t, h, "dev_primary", roleFull, false, now.Add(1*time.Second))
	newPrimary, _ := addTestRelayClient(t, h, "dev_primary", roleFull, false, now.Add(3*time.Second))

	h.mu.Lock()
	h.primaryPhone = phonePrimary{CredentialID: "dev_primary", Name: "Primary"}
	h.mu.Unlock()

	h.onClientMessage(context.Background(), simClient, relayRegisterFrame("alpha", "dev_sim", "Simulator", "android", "1.0", map[string]any{"sim": true}))
	h.onClientMessage(context.Background(), secondReal, relayRegisterFrame("alpha", "dev_second", "Second", "", "", map[string]any{"tier": "b"}))
	h.onClientMessage(context.Background(), secondReal, relayRegisterFrame("beta", "dev_second", "Second", "ios", "2.1.0", map[string]any{"secret": "beta_only"}))
	// Authenticated credential id overrides any spoofed msg.device_id in registration.
	h.onClientMessage(context.Background(), oldPrimary, relayRegisterFrame("alpha", "dev_spoofed", "Old Conn", "android", "1.0", map[string]any{"rev": 1}))
	h.onClientMessage(context.Background(), newPrimary, relayRegisterFrame("alpha", "dev_spoofed", "Primary New", "android", "1.4", map[string]any{"rev": 2}))

	// Invalid meta (non-object or > 16 KiB) and invalid channel names are ignored.
	h.onClientMessage(context.Background(), secondReal, relayRegisterFrame("gamma", "dev_second", "Second", "ios", "2.1.0", []int{1, 2, 3}))
	h.onClientMessage(context.Background(), secondReal, relayRegisterFrame("gamma", "dev_second", "Second", "ios", "2.1.0", map[string]any{"blob": strings.Repeat("x", deviceRelayMaxMetaBytes)}))
	h.onClientMessage(context.Background(), secondReal, relayRegisterFrame("BadUpper", "dev_second", "Second", "ios", "2.1.0", map[string]any{}))

	// Channel cap per client: 16 channels allowed, 17th ignored, updating existing channel still succeeds.
	capClient, _ := addTestRelayClient(t, h, "dev_cap", roleFull, false, now.Add(5*time.Second))
	for i := range deviceRelayMaxChannelsPerClient {
		ch := fmt.Sprintf("ch_%02d", i)
		h.onClientMessage(context.Background(), capClient, relayRegisterFrame(ch, "dev_cap", "Cap", "linux", "1.0", map[string]any{"i": i}))
	}
	h.onClientMessage(context.Background(), capClient, relayRegisterFrame("ch_overflow", "dev_cap", "Cap", "linux", "1.0", map[string]any{"i": 99}))
	h.onClientMessage(context.Background(), capClient, relayRegisterFrame("ch_00", "dev_cap", "Cap Updated", "linux", "1.1", map[string]any{"updated": true}))
	h.mu.Lock()
	if len(capClient.relayChannels) != deviceRelayMaxChannelsPerClient || capClient.relayChannels["ch_overflow"] != nil ||
		capClient.relayChannels["ch_00"].DeviceName != "Cap Updated" || len(droppedClient.relayChannels) != 0 {
		h.mu.Unlock()
		t.Fatalf("unexpected channel cap state: cap=%+v dropped=%+v", capClient.relayChannels, droppedClient.relayChannels)
	}
	h.mu.Unlock()

	// Structural isolation: relay registrations never contaminate h.phoneTools, phoneToolList, or phonePrimaryView.
	view := h.phonePrimaryView([]db.DeviceToken{{ID: "dev_primary"}})
	h.mu.Lock()
	phoneTools := len(h.phoneTools)
	h.mu.Unlock()
	if got := h.phoneToolList(); len(got) != 0 || phoneTools != 0 || len(view.Candidates) != 0 {
		t.Fatalf("device relay polluted phone tools: list=%+v tools=%d view=%+v", got, phoneTools, view.Candidates)
	}

	// Discover channel alpha via extAppCall: deduplicates dev_primary, preserves client_hello fallback, sorts primary -> real -> sim.
	raw, handled, err := h.extAppCall(context.Background(), "mgr-1", assistantwire.AppCall{AppID: extwire.AppHub, Method: extwire.HubDeviceRelayDevices, Params: json.RawMessage(`{"extension":"ext-a","request":{"channel":"alpha"}}`)})
	if !handled || err != nil {
		t.Fatalf("devices(alpha): handled=%v err=%v", handled, err)
	}
	var res wire.DeviceRelayDevicesResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Devices) != 3 || res.Devices[0].DeviceID != "dev_primary" || res.Devices[0].Name != "Primary New" || !res.Devices[0].Primary || string(res.Devices[0].Meta) != `{"rev":2}` ||
		res.Devices[1].DeviceID != "dev_second" || res.Devices[1].Platform != "ios" || res.Devices[1].AppVersion != "2.1.0" || res.Devices[2].DeviceID != "dev_sim" {
		t.Fatalf("devices(alpha) = %+v, want primary, second with hello fallback, and simulator last", res.Devices)
	}

	// Channel isolation: beta lists only dev_second with beta meta; gamma rejected meta so empty.
	betaRes, betaErr := h.hubDeviceRelayDevices(json.RawMessage(`{"channel":"beta"}`))
	gammaRes, gammaErr := h.hubDeviceRelayDevices(json.RawMessage(`{"channel":"gamma"}`))
	if betaErr != nil || len(betaRes.Devices) != 1 || betaRes.Devices[0].DeviceID != "dev_second" || string(betaRes.Devices[0].Meta) != `{"secret":"beta_only"}` || gammaErr != nil || len(gammaRes.Devices) != 0 {
		t.Fatalf("devices beta=%+v err=%v gamma=%+v err=%v", betaRes, betaErr, gammaRes, gammaErr)
	}
}

func TestDeviceRelayTargetedRoutingSpoofAndPayloadLimits(t *testing.T) {
	h := newTestHub(t)
	now := time.Now().UTC()

	devA, _ := addTestRelayClient(t, h, "dev_a", roleFull, false, now)
	devB, _ := addTestRelayClient(t, h, "dev_b", roleFull, false, now.Add(time.Second))
	addTestRelayClient(t, h, "dev_nochan", roleFull, false, now.Add(2*time.Second))

	h.mu.Lock()
	h.primaryPhone = phonePrimary{CredentialID: "dev_a", Name: "Dev A"}
	h.mu.Unlock()

	h.onClientMessage(context.Background(), devA, relayRegisterFrame("alpha", "dev_a", "Dev A", "android", "1.0", map[string]any{}))
	h.onClientMessage(context.Background(), devB, relayRegisterFrame("alpha", "dev_b", "Dev B", "android", "1.0", map[string]any{}))

	var re *rpc.Error
	// Unknown device_id returns device_not_found without falling back to primary dev_a.
	_, err := h.hubDeviceRelayCall(context.Background(), "mgr", "ext-a", json.RawMessage(`{"device_id":"dev_missing","channel":"alpha"}`))
	if !errors.As(err, &re) || re.Code != "device_not_found" {
		t.Fatalf("missing device: got %v, want device_not_found", err)
	}

	// Connected device without the channel returns channel_unavailable.
	_, err = h.hubDeviceRelayCall(context.Background(), "mgr", "ext-a", json.RawMessage(`{"device_id":"dev_nochan","channel":"alpha"}`))
	if !errors.As(err, &re) || re.Code != "channel_unavailable" {
		t.Fatalf("no channel device: got %v, want channel_unavailable", err)
	}

	// Strict params, channel syntax, timeout bounds [1s, 60s], and payload <= 512 KiB.
	for _, bad := range []string{
		`{}`,
		`{"device_id":"dev_b","channel":"Bad"}`,
		`{"device_id":"dev_b","channel":"alpha","extra":true}`,
		`{"device_id":"dev_b","channel":"alpha","payload":[1,2,3]}`,
		`{"device_id":"","channel":"alpha"}`,
		`{"device_id":"dev_b","channel":"alpha","timeout_ms":999}`,
		`{"device_id":"dev_b","channel":"alpha","timeout_ms":60001}`,
		`{"device_id":"dev_b","channel":"alpha","timeout_ms":-1}`,
		`{"device_id":"dev_b","channel":"alpha","call_id":"` + strings.Repeat("c", 129) + `"}`,
		fmt.Sprintf(`{"device_id":"dev_b","channel":"alpha","payload":{"blob":"%s"}}`, strings.Repeat("a", deviceRelayMaxPayloadBytes)),
	} {
		_, err = h.hubDeviceRelayCall(context.Background(), "mgr", "ext-a", json.RawMessage(bad))
		if !errors.As(err, &re) || re.Code != "invalid_params" {
			t.Fatalf("bad call len=%d: got %v, want invalid_params", len(bad), err)
		}
	}

	// Targeted dispatch goes ONLY to devB, preserves opaque payload verbatim (even on non-canonical clients),
	// with derived deadline_ms, and ignores spoofs from wrong device or wrong channel.
	opaqueReq := `{"device_id":"dev_b","channel":"alpha","call_id":"dr_b1","timeout_ms":10000,"payload":{"step":1,"url":"persona://settings/connectors/phone"}}`
	reply := startTestRelayCall(t.Context(), h, "mgr", "ext-a", opaqueReq)

	dispatched := readTestRelayFrame[deviceRelayCallFrame](t, devB)
	select {
	case raw := <-devA.out:
		t.Fatalf("call routed to wrong client devA: %s", raw)
	default:
	}
	if dispatched.Type != deviceRelayFrameCall || dispatched.Channel != "alpha" || dispatched.CallID == "" || dispatched.CallID == "dr_b1" || dispatched.DeadlineMs != 8000 || string(dispatched.Payload) != `{"step":1,"url":"persona://settings/connectors/phone"}` {
		t.Fatalf("unexpected dispatched frame: %+v", dispatched)
	}

	// Duplicate in-flight call_id rejected with invalid_params.
	_, err = h.hubDeviceRelayCall(context.Background(), "mgr", "ext-a", json.RawMessage(`{"device_id":"dev_b","channel":"alpha","call_id":"dr_b1"}`))
	if !errors.As(err, &re) || re.Code != "invalid_params" {
		t.Fatalf("duplicate call_id: got %v, want invalid_params", err)
	}

	// Spoofed result from devA and wrong-channel result from devB are both ignored.
	h.onClientMessage(t.Context(), devA, testRelaySuccess(dispatched, `{"spoof":1}`))
	h.onClientMessage(t.Context(), devB, testRelaySuccess(deviceRelayCallFrame{Channel: "beta", CallID: dispatched.CallID}, `{"spoof":2}`))
	h.onClientMessage(t.Context(), devB, testRelaySuccess(dispatched, `{"value":42}`))
	got := receiveTestRelay(t, reply)
	if res := got.result; got.err != nil || !res.Ok || res.CallID != "dr_b1" || res.DeviceID != "dev_b" || res.Channel != "alpha" || string(res.Result) != `{"value":42}` {
		t.Fatalf("unexpected result: %+v, err=%v", res, got.err)
	}

	// Device-side structured error (ok: false) returns normally with bounded error fields.
	reply = startTestRelayCall(t.Context(), h, "mgr", "ext-a", `{"device_id":"dev_b","channel":"alpha","call_id":"dr_err","timeout_ms":5000}`)
	failedCall := readTestRelayFrame[deviceRelayCallFrame](t, devB)
	errResp := fmt.Appendf(nil, `{"type":"device_relay_result","channel":"alpha","call_id":%q,"ok":false,"error":{"code":"permission_needed","message":%q}}`, failedCall.CallID, strings.Repeat("m", deviceRelayMaxErrorMessageBytes+256))
	h.onClientMessage(t.Context(), devB, errResp)
	got = receiveTestRelay(t, reply)
	if res := got.result; got.err != nil || res.Ok || res.Error == nil || res.Error.Code != "permission_needed" || len(res.Error.Message) > deviceRelayMaxErrorMessageBytes {
		t.Fatalf("unexpected device error result: %+v, err=%v", res, got.err)
	}

	// Oversized result (> 4 MiB) settles call with response_too_large.
	reply = startTestRelayCall(t.Context(), h, "mgr", "ext-a", `{"device_id":"dev_b","channel":"alpha","call_id":"dr_big","timeout_ms":5000}`)
	bigCall := readTestRelayFrame[deviceRelayCallFrame](t, devB)
	h.onClientMessage(t.Context(), devB, testRelaySuccess(bigCall, fmt.Sprintf(`{"data":%q}`, strings.Repeat("z", deviceRelayMaxResultBytes))))
	if err := receiveTestRelay(t, reply).err; !errors.As(err, &re) || re.Code != "response_too_large" {
		t.Fatalf("oversized result err = %v, want response_too_large", err)
	}

	// Full outbound queue fails fast with device_disconnected and leaks zero concurrency counters.
	devFull, _ := addTestRelayClient(t, h, "dev_full", roleFull, false, now.Add(3*time.Second))
	devFull.out = make(chan []byte, 1)
	devFull.out <- []byte(`{"type":"occupy"}`)
	h.onClientMessage(context.Background(), devFull, relayRegisterFrame("alpha", "dev_full", "Full", "android", "1.0", nil))
	_, err = h.hubDeviceRelayCall(context.Background(), "mgr", "ext-a", json.RawMessage(`{"device_id":"dev_full","channel":"alpha","call_id":"dr_qfull","timeout_ms":10000}`))
	if !errors.As(err, &re) || re.Code != "device_disconnected" {
		t.Fatalf("full queue err = %v, want device_disconnected", err)
	}
	h.mu.Lock()
	leaked := len(h.deviceRelayCalls) + len(h.deviceRelayByExt) + len(h.deviceRelayByDevice)
	h.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("full queue leaked concurrency state: %d", leaked)
	}
}

func TestDeviceRelayConcurrencyGates(t *testing.T) {
	h := newTestHub(t)
	now := time.Now().UTC()

	// Create 18 devices so we can exercise per-device (8), per-extension (16), and global (128) limits cleanly.
	clients := make([]*client, 18)
	for i := range clients {
		devID := fmt.Sprintf("dev_%02d", i)
		c, _ := addTestRelayClient(t, h, devID, roleFull, false, now.Add(time.Duration(i)*time.Millisecond))
		h.onClientMessage(context.Background(), c, relayRegisterFrame("alpha", devID, devID, "android", "1.0", nil))
		clients[i] = c
	}

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	wireIDs := make(map[wire.DeviceRelayCallID]bool)
	startCall := func(extID, devID, callID string, target *client) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = h.hubDeviceRelayCall(ctx, "mgr", extID, json.RawMessage(fmt.Sprintf(`{"device_id":%q,"channel":"alpha","call_id":%q,"timeout_ms":20000}`, devID, callID)))
		}()
		frame := readTestRelayFrame[deviceRelayCallFrame](t, target)
		if frame.Type != deviceRelayFrameCall || frame.CallID == "" || string(frame.CallID) == callID || wireIDs[frame.CallID] {
			t.Fatalf("expected a fresh wire ID for %s on %s, got %+v", callID, devID, frame)
		}
		wireIDs[frame.CallID] = true
	}

	// 1. Single-device limit = 8: 9th call on dev_00 returns busy.
	for i := range deviceRelayMaxInFlightPerDevice {
		startCall("ext_dev", "dev_00", fmt.Sprintf("d0_%d", i), clients[0])
	}
	var re *rpc.Error
	_, err := h.hubDeviceRelayCall(ctx, "mgr", "ext_other", json.RawMessage(`{"device_id":"dev_00","channel":"alpha","call_id":"d0_over"}`))
	if !errors.As(err, &re) || re.Code != "busy" {
		t.Fatalf("per-device overflow: got %v, want busy", err)
	}

	// 2. Single-extension limit = 16: ext_dev already has 8 on dev_00; add 8 on dev_01 -> 17th on dev_02 returns busy,
	// while another extension can still call dev_02.
	for i := range deviceRelayMaxInFlightPerDevice {
		startCall("ext_dev", "dev_01", fmt.Sprintf("d1_%d", i), clients[1])
	}
	_, err = h.hubDeviceRelayCall(ctx, "mgr", "ext_dev", json.RawMessage(`{"device_id":"dev_02","channel":"alpha","call_id":"ext_over"}`))
	if !errors.As(err, &re) || re.Code != "busy" {
		t.Fatalf("per-extension overflow: got %v, want busy", err)
	}

	// 3. Global limit = 128: fill remaining 112 slots across devices 2..15 (14 devices x 8 each) using distinct extensions.
	for d := 2; d < 16; d++ {
		extID := fmt.Sprintf("ext_pool_%02d", d/2)
		devID := fmt.Sprintf("dev_%02d", d)
		for j := range deviceRelayMaxInFlightPerDevice {
			startCall(extID, devID, fmt.Sprintf("g_%d_%d", d, j), clients[d])
		}
	}
	_, err = h.hubDeviceRelayCall(ctx, "mgr", "ext_fresh", json.RawMessage(`{"device_id":"dev_16","channel":"alpha","call_id":"global_over"}`))
	if !errors.As(err, &re) || re.Code != "busy" {
		t.Fatalf("global overflow: got %v, want busy", err)
	}

	// Cancel all and confirm every concurrency map drains cleanly back to zero.
	cancel()
	wg.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.deviceRelayCalls) != 0 || len(h.deviceRelayByExt) != 0 || len(h.deviceRelayByDevice) != 0 {
		t.Fatalf("leaked concurrency tracking: calls=%d ext=%v dev=%v", len(h.deviceRelayCalls), h.deviceRelayByExt, h.deviceRelayByDevice)
	}
}

func TestDeviceRelayFastFailDisconnectAndUnregister(t *testing.T) {
	h := newTestHub(t)
	now := time.Now().UTC()
	var re *rpc.Error

	// 1. Mid-call disconnect fails immediately with device_disconnected, then subsequent call returns device_offline.
	devDrop, doneDrop := addTestRelayClient(t, h, "dev_drop", roleFull, false, now)
	h.onClientMessage(context.Background(), devDrop, relayRegisterFrame("alpha", "dev_drop", "Drop", "android", "1.0", nil))

	reply := startTestRelayCall(t.Context(), h, "mgr", "ext-a", `{"device_id":"dev_drop","channel":"alpha","call_id":"dr_drop","timeout_ms":20000}`)
	receiveTestRelay(t, devDrop.out)
	start := time.Now()
	close(doneDrop)
	h.dropClient(devDrop)
	if err := receiveTestRelay(t, reply).err; !errors.As(err, &re) || re.Code != "device_disconnected" {
		t.Fatalf("disconnect err = %v, want device_disconnected", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("disconnect took too long: %v", time.Since(start))
	}
	_, err := h.hubDeviceRelayCall(context.Background(), "mgr", "ext-a", json.RawMessage(`{"device_id":"dev_drop","channel":"alpha"}`))
	if !errors.As(err, &re) || re.Code != "device_offline" {
		t.Fatalf("after disconnect: got %v, want device_offline", err)
	}

	// 2. Unregistering channel alpha fails alpha's call with channel_unavailable while channel beta on the same client keeps running.
	devMulti, _ := addTestRelayClient(t, h, "dev_multi", roleFull, false, now.Add(time.Second))
	h.onClientMessage(context.Background(), devMulti, relayRegisterFrame("alpha", "dev_multi", "Multi", "android", "1.0", nil))
	h.onClientMessage(context.Background(), devMulti, relayRegisterFrame("beta", "dev_multi", "Multi", "android", "1.0", nil))

	alpha := startTestRelayCall(t.Context(), h, "mgr", "ext-a", `{"device_id":"dev_multi","channel":"alpha","call_id":"dr_m_alpha","timeout_ms":15000}`)
	beta := startTestRelayCall(t.Context(), h, "mgr", "ext-b", `{"device_id":"dev_multi","channel":"beta","call_id":"dr_m_beta","timeout_ms":15000}`)
	var betaFrame deviceRelayCallFrame
	for range 2 {
		if frame := readTestRelayFrame[deviceRelayCallFrame](t, devMulti); frame.Channel == "beta" {
			betaFrame = frame
		}
	}
	h.onClientMessage(t.Context(), devMulti, []byte(`{"type":"device_relay_unregister","channel":"alpha"}`))
	if err := receiveTestRelay(t, alpha).err; !errors.As(err, &re) || re.Code != "channel_unavailable" {
		t.Fatalf("unregister alpha err = %v, want channel_unavailable", err)
	}
	h.onClientMessage(t.Context(), devMulti, testRelaySuccess(betaFrame, `{"beta":true}`))
	if got := receiveTestRelay(t, beta); got.err != nil || !got.result.Ok || got.result.Channel != "beta" || got.result.CallID != "dr_m_beta" {
		t.Fatalf("unexpected beta reply: %+v", got)
	}
}

func TestDeviceRelayCancelAndReusePublicID(t *testing.T) {
	h := newTestHub(t)
	device, _ := addTestRelayClient(t, h, "dev_cancel", roleFull, false, time.Now())
	h.onClientMessage(t.Context(), device, relayRegisterFrame("alpha", "dev_cancel", "Cancel", "android", "1.0", nil))
	const publicID = "dr_owned"
	const request = `{"device_id":"dev_cancel","channel":"alpha","call_id":"` + publicID + `"`
	cancelRequest := json.RawMessage(request + `,"reason":"user_stop"}`)
	var re *rpc.Error
	seen := make(map[wire.DeviceRelayCallID]bool)
	pendingCall := func() *deviceRelayPending { h.mu.Lock(); defer h.mu.Unlock(); return h.deviceRelayCalls[publicID] }
	startCall := func(ctx context.Context, owner, params string) (<-chan relayTestReply, deviceRelayCallFrame) {
		t.Helper()
		reply := startTestRelayCall(ctx, h, "mgr-1", owner, request+params+`}`)
		frame := readTestRelayFrame[deviceRelayCallFrame](t, device)
		pending := pendingCall()
		if pending == nil || pending.wireID != frame.CallID || frame.Type != deviceRelayFrameCall ||
			frame.Channel != "alpha" || frame.CallID == "" || frame.CallID == publicID || seen[frame.CallID] {
			t.Fatalf("expected a fresh wire ID for %s, got %+v", owner, frame)
		}
		seen[frame.CallID] = true
		return reply, frame
	}
	checkCancel := func(reply <-chan relayTestReply, call deviceRelayCallFrame, reason, code string) {
		t.Helper()
		if err := receiveTestRelay(t, reply).err; !errors.As(err, &re) || re.Code != code {
			t.Fatalf("cancelled call err = %v, want %s", err, code)
		}
		frame := readTestRelayFrame[deviceRelayCancelFrame](t, device)
		if frame.Type != deviceRelayFrameCancel || frame.Channel != call.Channel || frame.CallID != call.CallID || frame.Reason != reason {
			t.Fatalf("unexpected cancel frame: %+v, want %s for %s", frame, reason, call.CallID)
		}
		if pendingCall() != nil {
			t.Fatalf("call %s still pending after %s", call.CallID, reason)
		}
	}
	denyCancel := func(manager, owner string) {
		t.Helper()
		res, err := h.hubDeviceRelayCancel(manager, owner, cancelRequest)
		if res.Cancelled || !errors.As(err, &re) || re.Code != "permission_denied" {
			t.Fatalf("cross-owner cancel (%s, %s): res=%+v err=%v, want permission_denied", manager, owner, res, err)
		}
		select {
		case stray := <-device.out:
			t.Fatalf("denied cancel emitted a frame: %s", stray)
		default:
		}
	}

	reply, frame := startCall(t.Context(), "ext-owner", "")
	denyCancel("mgr-1", "ext-other")
	denyCancel("mgr-2", "ext-owner")
	if res, err := h.hubDeviceRelayCancel("mgr-1", "ext-owner", cancelRequest); err != nil || !res.Cancelled {
		t.Fatalf("owner cancel: res=%+v err=%v", res, err)
	}
	checkCancel(reply, frame, "user_stop", "cancelled")
	if res, err := h.hubDeviceRelayCancel("mgr-1", "ext-owner", cancelRequest); err != nil || res.Cancelled {
		t.Fatalf("repeat cancel = %+v, err=%v, want cancelled=false", res, err)
	}

	checkReuse := func(owner string, retired deviceRelayCallFrame) {
		t.Helper()
		reply, frame := startCall(t.Context(), owner, "")
		active := pendingCall()
		h.onDeviceRelayResult(device, testRelaySuccess(retired, `{"value":0}`))
		if active == nil || pendingCall() != active || len(active.ch) != 0 || len(reply) != 0 {
			t.Fatalf("late result changed the pending call for %s", owner)
		}
		if owner != "ext-owner" {
			denyCancel("mgr-1", "ext-owner")
		}
		h.onClientMessage(t.Context(), device, testRelaySuccess(frame, `{"value":42}`))
		if got := receiveTestRelay(t, reply); got.err != nil || !got.result.Ok || got.result.CallID != publicID || string(got.result.Result) != `{"value":42}` {
			t.Fatalf("unexpected reply after public ID reuse by %s: %+v", owner, got)
		}
	}
	for _, owner := range []string{"ext-owner", "ext-other"} {
		callCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		reply, frame = startCall(callCtx, "ext-owner", "")
		cancel()
		checkCancel(reply, frame, "caller_cancelled", "cancelled")
		checkReuse(owner, frame)
		reply, frame = startCall(t.Context(), "ext-owner", `,"timeout_ms":1000`)
		checkCancel(reply, frame, "timeout", "timeout")
		checkReuse(owner, frame)
	}
}

func TestDeviceRelayMatchesPendingResults(t *testing.T) {
	check := func(t relayTestFataler, order []int) {
		device := &client{role: roleFull}
		h := Hub{deviceRelayCalls: make(map[string]*deviceRelayPending, len(order))}
		calls := make([]*deviceRelayPending, len(order))
		for i := range calls {
			calls[i] = &deviceRelayPending{
				wireID: wire.DeviceRelayCallID(fmt.Sprintf("wire-%d", i)),
				client: device, channel: "alpha", ch: make(chan deviceRelayWireResult, 1),
			}
			h.deviceRelayCalls[fmt.Sprintf("public-%d", i)] = calls[i]
		}
		send := func(call *deviceRelayPending, payload string) {
			frame := deviceRelayCallFrame{Channel: call.channel, CallID: call.wireID}
			h.onDeviceRelayResult(device, testRelaySuccess(frame, payload))
		}
		checkWaiting := func(remaining int) {
			if got := len(h.deviceRelayCalls); got != remaining {
				t.Fatalf("pending calls = %d, want %d", got, remaining)
			}
			for _, call := range calls {
				if len(call.ch) != 0 {
					t.Fatalf("unexpected delivery to %s", call.wireID)
				}
			}
		}
		for i, slot := range order {
			if i > 0 {
				send(calls[order[i-1]], `{"duplicate":true}`)
				checkWaiting(len(calls) - i)
			}
			call := calls[slot]
			want := fmt.Sprintf(`{"slot":%d}`, slot)
			send(call, want)
			if got := receiveTestRelay(t, call.ch); !got.OK || string(got.Result) != want || got.internalErr != nil {
				t.Fatalf("result for %s = %+v, want %s", call.wireID, got, want)
			}
			checkWaiting(len(calls) - i - 1)
		}
	}
	t.Run("completed ID", func(t *testing.T) { check(t, []int{0, 1}) })
	t.Run("rapid", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			slots := []int{0, 1, 2, 3, 4, 5}
			n := rapid.IntRange(2, len(slots)).Draw(rt, "pending count")
			check(rt, rapid.Permutation(slots[:n]).Draw(rt, "completion order"))
		})
	})
}

func TestDeviceRelayWireIDs(t *testing.T) {
	h := newTestHub(t)
	device, _ := addTestRelayClient(t, h, "dev_ids", roleFull, false, time.Now())
	h.onDeviceRelayRegister(device, relayRegisterFrame("alpha", "dev_ids", "Device", "android", "1.0", nil))
	rapid.Check(t, func(rt *rapid.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		publicID := wire.DeviceRelayCallID(rapid.StringMatching(`[a-z0-9]{1,20}`).Draw(rt, "public ID"))
		request := fmt.Sprintf(`{"device_id":"dev_ids","channel":"alpha","call_id":%q}`, publicID)
		var retired []wire.DeviceRelayCallID
		for i := range rapid.IntRange(2, 6).Draw(rt, "attempts") {
			owner := fmt.Sprintf("extension-%d", rapid.IntRange(0, 2).Draw(rt, "owner"))
			reply := startTestRelayCall(ctx, h, "mgr", owner, request)
			frame := readTestRelayFrame[deviceRelayCallFrame](rt, device)
			if frame.Type != deviceRelayFrameCall || frame.Channel != "alpha" || frame.CallID == "" || frame.CallID == publicID || slices.Contains(retired, frame.CallID) {
				rt.Fatalf("attempt %d did not get a fresh wire ID", i)
			}
			for range rapid.IntRange(min(1, i), i).Draw(rt, "late result count") {
				old := deviceRelayCallFrame{Channel: frame.Channel, CallID: retired[rapid.IntRange(0, i-1).Draw(rt, "retired attempt")]}
				h.onDeviceRelayResult(device, testRelaySuccess(old, `{"retired":true}`))
			}
			result := fmt.Sprintf(`{"attempt":%d}`, i)
			h.onDeviceRelayResult(device, testRelaySuccess(frame, result))
			if got := receiveTestRelay(rt, reply); got.err != nil || !got.result.Ok || got.result.CallID != publicID || string(got.result.Result) != result {
				rt.Fatalf("attempt %d returned %+v", i, got)
			}
			retired = append(retired, frame.CallID)
		}
	})
}

func TestDeviceRelayConcurrentCloseAndChurnRace(t *testing.T) {
	h := newTestHub(t)
	now := time.Now().UTC()

	for round := range 12 {
		devID := fmt.Sprintf("dev_race_%02d", round)
		c, done := addTestRelayClient(t, h, devID, roleFull, false, now.Add(time.Duration(round)*time.Millisecond))
		h.onClientMessage(context.Background(), c, relayRegisterFrame("alpha", devID, "Race", "android", "1.0", map[string]any{"r": round}))

		var wg sync.WaitGroup
		callCtx, callCancel := context.WithCancel(context.Background())

		// Concurrent responder draining c.out and replying to some calls.
		responderStop := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case raw := <-c.out:
					var frame deviceRelayCallFrame
					if json.Unmarshal(raw, &frame) == nil && frame.Type == deviceRelayFrameCall {
						h.onClientMessage(context.Background(), c, testRelaySuccess(frame, `{"echo":true}`))
					}
				case <-responderStop:
					return
				}
			}
		}()

		// Concurrent callers, discovery, cancel, and client disconnect.
		for i := range 6 {
			callID := fmt.Sprintf("race_%d_%d", round, i)
			wg.Add(1)
			go func(cid string) {
				defer wg.Done()
				_, _ = h.hubDeviceRelayCall(callCtx, "mgr", "ext-race", json.RawMessage(
					fmt.Sprintf(`{"device_id":%q,"channel":"alpha","call_id":%q,"timeout_ms":5000}`, devID, cid),
				))
			}(callID)
		}
		wg.Add(3)
		go func() {
			defer wg.Done()
			_, _ = h.hubDeviceRelayDevices(json.RawMessage(`{"channel":"alpha"}`))
		}()
		go func() {
			defer wg.Done()
			_, _ = h.hubDeviceRelayCancel("mgr", "ext-race", json.RawMessage(
				fmt.Sprintf(`{"device_id":%q,"channel":"alpha","call_id":"race_%d_0"}`, devID, round),
			))
		}()
		go func() {
			defer wg.Done()
			close(done)
			h.dropClient(c)
		}()

		callCancel()
		close(responderStop)
		wg.Wait()
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.deviceRelayCalls) != 0 || len(h.deviceRelayByExt) != 0 || len(h.deviceRelayByDevice) != 0 {
		t.Fatalf("concurrent churn leaked tracking: calls=%d ext=%v dev=%v", len(h.deviceRelayCalls), h.deviceRelayByExt, h.deviceRelayByDevice)
	}
}

func TestDeviceRelayCancelDispatchOrder(t *testing.T) {
	h := newTestHub(t)
	now := time.Now().UTC()
	device, _ := addTestRelayClient(t, h, "dev_order", roleFull, false, now)
	h.onClientMessage(t.Context(), device, relayRegisterFrame("alpha", "dev_order", "Order", "android", "1.0", nil))

	// A cancel arriving before dispatch withdraws the call without sending either frame.
	pending := &deviceRelayPending{wireID: "dr_wire", owner: extwire.BoundDeviceRelayOwner("mgr", "ext", nil), channel: "alpha", deviceID: "dev_order", client: device, ch: make(chan deviceRelayWireResult, 1)}
	h.deviceRelayCalls = map[string]*deviceRelayPending{"dr_public": pending}
	if res, err := h.hubDeviceRelayCancel("mgr", "ext", json.RawMessage(`{"device_id":"dev_order","channel":"alpha","call_id":"dr_public"}`)); err != nil || !res.Cancelled {
		t.Fatalf("withdraw cancel = %+v, err=%v", res, err)
	}
	if got := receiveTestRelay(t, pending.ch); got.internalErr == nil || got.internalErr.Code != "cancelled" {
		t.Fatalf("withdrawn call result = %+v, want cancelled", got)
	}
	select {
	case stray := <-device.out:
		t.Fatalf("withdrawn call sent frame: %s", stray)
	default:
	}
	if got := pending.gate.Dispatch(func() bool { t.Fatal("withdrawn call dispatched"); return true }); got != extwire.DeviceRelayWithdrawn {
		t.Fatalf("withdrawn dispatch = %v, want withdrawn", got)
	}

	// A cancel after dispatch queues strictly after the call frame.
	reply := startTestRelayCall(t.Context(), h, "mgr", "ext", `{"device_id":"dev_order","channel":"alpha","call_id":"dr_after","timeout_ms":15000}`)
	call := readTestRelayFrame[deviceRelayCallFrame](t, device)
	if _, err := h.hubDeviceRelayCancel("mgr", "ext", json.RawMessage(`{"device_id":"dev_order","channel":"alpha","call_id":"dr_after"}`)); err != nil {
		t.Fatalf("cancel after dispatch: %v", err)
	}
	cancelFrame := readTestRelayFrame[deviceRelayCancelFrame](t, device)
	if cancelFrame.Type != deviceRelayFrameCancel || cancelFrame.CallID != call.CallID {
		t.Fatalf("cancel frame = %+v, want after call %+v", cancelFrame, call)
	}
	var re *rpc.Error
	if err := receiveTestRelay(t, reply).err; !errors.As(err, &re) || re.Code != "cancelled" {
		t.Fatalf("cancelled call err = %v, want cancelled", err)
	}
}

func TestDeviceRelayAutoCancelOriginBinding(t *testing.T) {
	h := newTestHub(t)
	now := time.Now().UTC()
	device, _ := addTestRelayClient(t, h, "dev_origin", roleFull, false, now)
	legacy, _ := addTestRelayClient(t, h, "dev_legacy", roleFull, false, now.Add(time.Second))
	h.onClientMessage(t.Context(), device, []byte(`{"type":"device_relay_register","channel":"alpha","protocol_version":1,"device_id":"dev_origin","device_name":"Origin","origin_binding":{"version":1,"required":true}}`))
	h.onClientMessage(t.Context(), legacy, relayRegisterFrame("alpha", "dev_legacy", "Legacy", "android", "1.0", nil))
	origin := &wire.DeviceRelayOriginBinding{Version: 1, ManagerID: "mgr", InstallationID: wire.DeviceRelayInstallationID(strings.Repeat("a", 64)), InstallationGeneration: 7, Channel: "alpha", DeviceID: "dev_origin", Operation: extwire.HubDeviceRelayCall, Scope: extwire.ScopeDeviceRelayPrefix + "alpha", IssuedAt: now, ExpiresAt: now.Add(extwire.DeviceRelayOriginTTL)}
	check := func(target *client, deviceID string, callOrigin *wire.DeviceRelayOriginBinding, cancelCtx, bound bool) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		timeout, reason, code := `"timeout_ms":1000`, "timeout", "timeout"
		if cancelCtx {
			timeout, reason, code = `"timeout_ms":15000`, "caller_cancelled", "cancelled"
		}
		reply := make(chan relayTestReply, 1)
		go func() {
			res, err := h.hubDeviceRelayCallOrigin(ctx, "mgr", "ext-origin", json.RawMessage(`{"device_id":"`+deviceID+`","channel":"alpha",`+timeout+`}`), callOrigin)
			reply <- relayTestReply{res, err}
		}()
		call := readTestRelayFrame[deviceRelayCallFrame](t, target)
		if (call.OriginBinding != nil) != bound {
			t.Fatalf("call binding = %v, want bound=%v", call.OriginBinding, bound)
		}
		if cancelCtx {
			cancel()
		}
		var re *rpc.Error
		if err := receiveTestRelay(t, reply).err; !errors.As(err, &re) || re.Code != code {
			t.Fatalf("cancel err = %v, want %s", err, code)
		}
		frame := readTestRelayFrame[deviceRelayCancelFrame](t, target)
		if frame.Type != deviceRelayFrameCancel || frame.CallID != call.CallID || frame.Reason != reason || (frame.OriginBinding != nil) != bound {
			t.Fatalf("cancel frame = %+v, want reason=%s bound=%v", frame, reason, bound)
		}
		if bound && (frame.OriginBinding.Operation != extwire.HubDeviceRelayCancel || frame.OriginBinding.InstallationID != origin.InstallationID || frame.OriginBinding.InstallationGeneration != origin.InstallationGeneration || frame.OriginBinding.ExpiresAt.Sub(frame.OriginBinding.IssuedAt) != extwire.DeviceRelayCancelOriginTTL) {
			t.Fatalf("auto cancel origin = %+v", frame.OriginBinding)
		}
		cancel()
	}
	for _, cancelCtx := range []bool{true, false} {
		check(device, "dev_origin", origin, cancelCtx, true)
		check(legacy, "dev_legacy", nil, cancelCtx, false)
	}
}
