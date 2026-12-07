package larkmeetingwire

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestDecodeInviteWrappedEnvelope(t *testing.T) {
	raw := []byte(`{
		"schema": "2.0",
		"header": { "event_id": "evt-1", "event_type": "vc.bot.meeting_invited_v1" },
		"event": {
			"call_id": "call-123",
			"bot": { "id": { "open_id": "ou_bot" }, "user_name": "Meeting Bot" },
			"inviter": { "id": { "open_id": "ou_inviter" }, "user_name": "Alice" },
			"meeting": { "id": "7000000000000000000", "meeting_no": "123456789", "topic": "Weekly Sync" }
		}
	}`)
	inv, ok := DecodeInvite(raw)
	if !ok {
		t.Fatal("DecodeInvite returned ok=false")
	}
	if inv.EventID != "evt-1" || inv.MeetingNo != "123456789" || inv.MeetingID != "7000000000000000000" ||
		inv.Topic != "Weekly Sync" || inv.CallID != "call-123" || inv.InviterOpenID != "ou_inviter" ||
		inv.InviterName != "Alice" || inv.BotOpenID != "ou_bot" {
		t.Fatalf("unexpected invite: %+v", inv)
	}
}

func TestDecodeInviteUnwrappedAndFlatShapes(t *testing.T) {
	raw := []byte(`{
		"event_id": "e2",
		"call_id": "c2",
		"meeting": { "meeting_no": "999", "topic": "Ad hoc" },
		"operator_id": "ou_op"
	}`)
	inv, ok := DecodeInvite(raw)
	if !ok {
		t.Fatal("DecodeInvite returned ok=false")
	}
	if inv.EventID != "e2" || inv.MeetingNo != "999" || inv.Topic != "Ad hoc" || inv.CallID != "c2" || inv.InviterOpenID != "ou_op" {
		t.Fatalf("unexpected invite: %+v", inv)
	}

	flat := []byte(`{
		"meeting_no": "555666777",
		"inviter": { "open_id": "ou_flat", "user_name": "Bob" },
		"bot": { "open_id": "ou_bot2" }
	}`)
	inv2, ok := DecodeInvite(flat)
	if !ok {
		t.Fatal("DecodeInvite(flat) returned ok=false")
	}
	if inv2.MeetingNo != "555666777" || inv2.InviterOpenID != "ou_flat" || inv2.InviterName != "Bob" || inv2.BotOpenID != "ou_bot2" {
		t.Fatalf("unexpected flat invite: %+v", inv2)
	}
}

func TestDecodeInviteRejectsMissingMeeting(t *testing.T) {
	for _, raw := range []string{`{"header":{"event_id":"x"}}`, `"nope"`, `{}`} {
		if _, ok := DecodeInvite([]byte(raw)); ok {
			t.Fatalf("DecodeInvite(%s) = ok, want false", raw)
		}
	}
}

func TestDecodeEndedShapes(t *testing.T) {
	wrapped := []byte(`{
		"schema": "2.0",
		"header": { "event_id": "evt-end-1", "event_type": "vc.bot.meeting_ended_v1" },
		"event": {
			"bot": { "id": { "open_id": "ou_bot" } },
			"meeting": { "id": "7000000000000000001", "meeting_no": "111222333", "topic": "Retro" }
		}
	}`)
	e, ok := DecodeEnded(wrapped)
	if !ok {
		t.Fatal("DecodeEnded(wrapped) returned ok=false")
	}
	if e.EventID != "evt-end-1" || e.MeetingID != "7000000000000000001" || e.MeetingNo != "111222333" || e.Topic != "Retro" || e.BotOpenID != "ou_bot" {
		t.Fatalf("unexpected ended: %+v", e)
	}

	unwrapped := []byte(`{"event_id":"evt-end-2","meeting_id":"7000000000000000002"}`)
	e2, ok := DecodeEnded(unwrapped)
	if !ok || e2.EventID != "evt-end-2" || e2.MeetingID != "7000000000000000002" {
		t.Fatalf("unexpected unwrapped ended: ok=%v %+v", ok, e2)
	}

	if _, ok := DecodeEnded([]byte(`{"header":{"event_id":"x"}}`)); ok {
		t.Fatal("DecodeEnded without meeting id/no should fail")
	}
}

func TestRealtimeEndpointRedactsCredentials(t *testing.T) {
	secret := "wss://realtime.example.com/ws?ticket=super_secret_token_999"
	ep := NewRealtimeEndpoint(secret)
	if ep.Empty() {
		t.Fatal("expected non-empty endpoint")
	}
	if ep.WebSocketURL() != secret {
		t.Fatalf("WebSocketURL() = %q, want %q", ep.WebSocketURL(), secret)
	}
	for _, formatted := range []string{
		ep.String(),
		fmt.Sprint(ep),
		fmt.Sprintf("%v", ep),
		fmt.Sprintf("%+v", ep),
		fmt.Sprintf("%#v", ep),
	} {
		if strings.Contains(formatted, "super_secret_token_999") || strings.Contains(formatted, "realtime.example.com") {
			t.Fatalf("formatted endpoint leaked credentials: %q", formatted)
		}
	}
	txt, err := ep.MarshalText()
	if err != nil || strings.Contains(string(txt), "super_secret_token_999") {
		t.Fatalf("MarshalText leaked credentials: %q err=%v", txt, err)
	}
	js, err := json.Marshal(ep)
	if err != nil || strings.Contains(string(js), "super_secret_token_999") {
		t.Fatalf("MarshalJSON leaked credentials: %q err=%v", js, err)
	}
}

func TestApplyURL(t *testing.T) {
	got := ApplyURL("https://open.feishu.cn/app", "cli_abc123")
	want := "https://open.feishu.cn/app/cli_abc123/auth?q=vc:meeting.bot.join:write,vc:meeting.meetingevent:read,vc:meeting:readonly,vc:meeting.bot.realtime:write"
	if got != want {
		t.Fatalf("ApplyURL = %q, want %q", got, want)
	}
	if got := ApplyURL("", "cli_abc123"); got != "" {
		t.Fatalf("ApplyURL(empty console) = %q, want empty", got)
	}
	if got := ApplyURL("https://open.feishu.cn/app", ""); got != "" {
		t.Fatalf("ApplyURL(empty app) = %q, want empty", got)
	}
}

func TestMaterialApplyURL(t *testing.T) {
	got := MaterialApplyURL("https://open.feishu.cn/app", "cli_abc123")
	for _, scope := range OptionalMaterialScopes {
		if !strings.Contains(got, scope) {
			t.Fatalf("MaterialApplyURL = %q, missing scope %q", got, scope)
		}
	}
	if !strings.HasPrefix(got, "https://open.feishu.cn/app/cli_abc123/auth?q=") {
		t.Fatalf("MaterialApplyURL = %q, unexpected prefix", got)
	}
	if MaterialApplyURL("", "cli_abc123") != "" || MaterialApplyURL("https://open.feishu.cn/app", "") != "" {
		t.Fatal("MaterialApplyURL should return empty when consoleBase or appID is empty")
	}
}

func TestIsEndedStatus(t *testing.T) {
	for _, live := range []string{"", "ongoing", "MEETING_STATUS_ONGOING", "in_meeting", "started", "active", "weird_unknown"} {
		if IsEndedStatus(live) {
			t.Errorf("IsEndedStatus(%q) = true, want false", live)
		}
	}
	for _, ended := range []string{"ended", "finished", "MEETING_STATUS_ENDED", "over", "closed", "3"} {
		if !IsEndedStatus(ended) {
			t.Errorf("IsEndedStatus(%q) = false, want true", ended)
		}
	}
}

func TestIsMeetingEndedMessage(t *testing.T) {
	if !IsMeetingEndedMessage("meeting has ended") || !IsMeetingEndedMessage("Meeting Has Ended") {
		t.Fatal("expected English ended message to match")
	}
	if !IsMeetingEndedMessage("会议已结束") { // i18n-ignore: third-party Feishu error text
		t.Fatal("expected Chinese ended message to match")
	}
	if IsMeetingEndedMessage("ok") {
		t.Fatal("ok must not match ended")
	}
}

func TestPayloadShapeOmitsValues(t *testing.T) {
	raw := []byte(`{"header":{"event_type":"vc.bot.meeting_invited_v1"},"event":{"inviter":{"open_id":"ou_secret"}}}`)
	shape := PayloadShape(raw)
	if strings.Contains(shape, "ou_secret") {
		t.Fatalf("PayloadShape leaked value: %q", shape)
	}
	if !strings.Contains(shape, "event,header") || !strings.Contains(shape, "vc.bot.meeting_invited_v1") {
		t.Fatalf("unexpected PayloadShape: %q", shape)
	}
}
