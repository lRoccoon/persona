package phonetools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// AppCaller matches Service.appCall.
type AppCaller func(ctx context.Context, appID, method string, params, out any) error

// CallPhone invokes a phone tool on the Hub. For phone_health_summary it uses the private
// phone.call.v2 envelope so offline fallback metadata never touches proto.ToolResult, and
// safely falls back to phone.call (with nil fallback metadata, fail-closed) on older Hubs.
func CallPhone(ctx context.Context, call AppCaller, name string, params map[string]any) (proto.ToolResult, *assistantwire.PhoneFallbackMeta, error) {
	if name == "phone_health_summary" {
		var v2 assistantwire.PhoneCallResponse
		err := call(ctx, assistantwire.AppPhone, assistantwire.PhoneCallV2, params, &v2)
		if err == nil {
			return v2.Result, v2.Fallback, nil
		}
		if !isUnsupportedPhoneCallV2(err) {
			return proto.ToolResult{}, nil, err
		}
	}
	var res proto.ToolResult
	if err := call(ctx, assistantwire.AppPhone, assistantwire.PhoneCall, params, &res); err != nil {
		return proto.ToolResult{}, nil, err
	}
	return res, nil, nil
}

func isUnsupportedPhoneCallV2(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "has no method") ||
		strings.Contains(msg, "unknown method") ||
		strings.Contains(msg, "unsupported") ||
		strings.Contains(msg, "not found") ||
		strings.Contains(msg, "not implemented")
}

// ParsePhoneNotifyArgs decodes and validates phone_notify arguments before applying privacy and gate checks.
func ParsePhoneNotifyArgs(args json.RawMessage) (title, body, pushLevel, ownerQuote string, payload map[string]any, errMsg string) {
	if err := json.Unmarshal(args, &payload); err != nil {
		return "", "", "", "", nil, err.Error()
	}
	title, _ = payload["title"].(string)
	body, _ = payload["body"].(string)
	pushLevel, _ = payload["push_level"].(string)
	ownerQuote, _ = payload["owner_quote"].(string)
	switch pushLevel {
	case "", assistantwire.LevelP0, assistantwire.LevelP1:
		return title, body, pushLevel, ownerQuote, payload, ""
	default:
		return "", "", "", "", nil, "push_level must be P0 or P1"
	}
}

// StripPhoneNotifyGateFields removes server-owned notify gate fields and applies hush before forwarding phone_notify.
func StripPhoneNotifyGateFields(a map[string]any, hush, redacted bool, raw json.RawMessage) json.RawMessage {
	if a == nil {
		return raw
	}
	stripped := false
	for _, key := range []string{"push_level", "owner_quote", "related_key", "hush"} {
		if _, has := a[key]; has {
			delete(a, key)
			stripped = true
		}
	}
	if hush {
		a["hush"] = true
		stripped = true
	}
	if redacted || stripped {
		b, _ := json.Marshal(a)
		return b
	}
	return raw
}
