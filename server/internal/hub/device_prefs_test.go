package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDevicePrefThroughHub(t *testing.T) {
	h := newTestHub(t)
	h.store = newMeshStore()
	h.bus.idents = &memIdents{}
	srv := newHubServer(t, h)
	a := dialAssistant(t, h, srv.URL, false)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	read := func(conn *websocket.Conn, kind string, out any) {
		t.Helper()
		for {
			_, raw, err := conn.Read(ctx)
			requireNoError(t, err)
			var env struct{ Type string }
			requireNoError(t, json.Unmarshal(raw, &env))
			if env.Type == kind {
				requireNoError(t, json.Unmarshal(raw, out))
				return
			}
			if env.Type == string(devicewire.DevicePrefFrameDevicePrefRequest) {
				t.Fatalf("unexpected preference dispatch on this socket: %s", raw)
			}
		}
	}
	open := func(platform string, kind devicewire.DevicePrefClientKind) *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.Dial(ctx, srv.URL+"/api/v1/ws", &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer " + h.cfg.Token}},
		})
		requireNoError(t, err)
		t.Cleanup(func() { _ = conn.CloseNow() })
		var hello wsHello
		read(conn, "hello", &hello)
		requireThat(t, slices.Contains(hello.Features, featureDevicePrefs), "full socket did not receive capability")
		requireNoError(t, wsjson.Write(ctx, conn, map[string]string{"type": "client_hello", "platform": platform}))
		if kind != "" {
			requireNoError(t, wsjson.Write(ctx, conn, devicewire.DevicePrefReady{Type: devicewire.DevicePrefFrameDevicePrefReady, Kind: kind}))
		}
		requireNoError(t, wsjson.Write(ctx, conn, map[string]string{"type": "ping", "id": "ready"}))
		read(conn, "pong", new(struct{}))
		return conn
	}
	tool := func(args string) proto.ToolResult {
		return a.svc.Tool(ctx, assistantwire.ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args)})
	}
	decode := func(res proto.ToolResult) devicewire.DevicePrefResult {
		t.Helper()
		var got devicewire.DevicePrefResult
		requireNoError(t, json.Unmarshal([]byte(textOf(res)), &got))
		return got
	}
	const list = `{"action":"list","scope":"device"}`
	browser := open("web", devicewire.DevicePrefClientKindBrowser)
	other := open("web", devicewire.DevicePrefClientKindDesktop)
	phone := open("ios", devicewire.DevicePrefClientKindBrowser) // A phone cannot register for this transport.
	var catalog assistantwire.DevicePrefTargets
	requireNoError(t, json.Unmarshal([]byte(textOf(tool(list))), &catalog))
	if len(catalog.Targets) != 2 {
		t.Fatalf("fresh profile should list two eligible sockets: %+v", catalog)
	}
	var target devicewire.DevicePrefTargetID
	for _, candidate := range catalog.Targets {
		if candidate.Kind == devicewire.DevicePrefClientKindBrowser {
			target = candidate.ID
		}
	}
	result := make(chan proto.ToolResult, 1)
	go func() {
		result <- tool(fmt.Sprintf(`{"action":"reset","scope":"device","key":"device.theme","target":%q}`, target))
	}()
	var req devicewire.DevicePrefRequest
	read(browser, string(devicewire.DevicePrefFrameDevicePrefRequest), &req)
	if req.Query.Key != devicewire.DevicePrefKeyDeviceTheme || req.Query.Change != nil {
		t.Fatalf("expected read before approval: %+v", req)
	}
	reply := func(conn *websocket.Conn, value, def devicewire.DevicePrefValue) {
		t.Helper()
		requireNoError(t, wsjson.Write(ctx, conn, devicewire.DevicePrefReceipt{Type: devicewire.DevicePrefFrameDevicePrefReceipt,
			CallID: req.CallID, Result: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: value, Default: def}}))
	}
	reply(browser, devicewire.DevicePrefValueDark, devicewire.DevicePrefValueSystem)

	var card proto.InteractionEvent
	read(phone, "interaction", &card)
	if compat.MCPToolIdentity(card.Interaction.ToolName) != "persona_settings" || !card.Interaction.Private || len(card.Interaction.ToolInput) == 0 {
		t.Fatalf("missing owner preview card: %+v", card.Interaction)
	}
	if code, body := call(t, srv.Config.Handler, http.MethodPost, "/api/v1/interactions/"+card.Interaction.ID+"/resolve",
		h.cfg.Token, `{"allow":true}`); code != 200 {
		t.Fatalf("approve on owner's device: %d %s", code, body)
	}
	read(browser, string(devicewire.DevicePrefFrameDevicePrefRequest), &req)
	if req.Query.Change == nil || *req.Query.Change != (devicewire.DevicePrefChange{
		Before: devicewire.DevicePrefValueDark, After: devicewire.DevicePrefValueSystem,
	}) {
		t.Fatalf("wrong approved write: %+v", req.Query.Change)
	}
	// The other signed-in socket must neither receive the change nor settle it using a copied call ID.
	reply(other, devicewire.DevicePrefValueLight, "")
	requireNoError(t, wsjson.Write(ctx, other, map[string]string{"type": "ping", "id": "after_wrong_receipt"}))
	read(other, "pong", new(struct{}))
	reply(browser, devicewire.DevicePrefValueSystem, "")
	select {
	case raw := <-result:
		if got := decode(raw); raw.IsError || got.Status != devicewire.DevicePrefStatusOk || got.Value != devicewire.DevicePrefValueSystem {
			t.Fatalf("expected the changed value read from the target, got %+v", raw)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	requireNoError(t, browser.Close(websocket.StatusNormalClosure, "closed"))
	eventually(t, time.Second, "browser is no longer an available target", func() bool {
		return len(h.devicePrefTargets().Targets) == 1
	})
	got := decode(tool(fmt.Sprintf(`{"action":"get","key":"device.theme","target":%q}`, target)))
	if got.Status != devicewire.DevicePrefStatusOffline {
		t.Fatalf("a disconnected target returned %+v", got)
	}
	if code, body := call(t, srv.Config.Handler, http.MethodPut, "/api/v1/assistant?manager="+assistantwire.AssistantID, h.cfg.Token, `{"settings_v2":false}`); code != 200 {
		t.Fatalf("disable settings v2: %d %s", code, body)
	}
	if got := decode(tool(list)); got.Status != devicewire.DevicePrefStatusDisabled {
		t.Fatalf("device preferences after opting out: %+v", got)
	}
}
