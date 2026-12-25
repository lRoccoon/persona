package phonetools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCallPhoneUsesV2EnvelopeAndFallsBackOnOlderHub(t *testing.T) {
	t.Run("phone_health_summary unwraps private PhoneCallV2 envelope", func(t *testing.T) {
		var seenMethod string
		res, meta, err := CallPhone(t.Context(), func(_ context.Context, appID, method string, _ any, out any) error {
			seenMethod = appID + " " + method
			raw, _ := json.Marshal(assistantwire.PhoneCallResponse{
				Result: proto.TextResult("offline", true),
				Fallback: &assistantwire.PhoneFallbackMeta{
					FailureKind:            assistantwire.PhoneFallbackOffline,
					ActiveIOSFallbackCreds: []string{"dev_1"},
				},
			})
			return json.Unmarshal(raw, out)
		}, "phone_health_summary", map[string]any{"name": "phone_health_summary"})
		if err != nil || seenMethod != "phone phone.call.v2" || !res.IsError || meta == nil || meta.FailureKind != assistantwire.PhoneFallbackOffline {
			t.Fatalf("got (%+v, %+v, %v) method=%q", res, meta, err, seenMethod)
		}
	})

	t.Run("older hub without phone.call.v2 falls back to phone.call with nil fallback metadata", func(t *testing.T) {
		var methods []string
		res, meta, err := CallPhone(t.Context(), func(_ context.Context, _, method string, _ any, out any) error {
			methods = append(methods, method)
			if method == assistantwire.PhoneCallV2 {
				return errors.New("app phone has no method phone.call.v2")
			}
			raw, _ := json.Marshal(proto.TextResult("legacy offline", true))
			return json.Unmarshal(raw, out)
		}, "phone_health_summary", map[string]any{"name": "phone_health_summary"})
		if err != nil || len(methods) != 2 || methods[0] != assistantwire.PhoneCallV2 || methods[1] != assistantwire.PhoneCall {
			t.Fatalf("methods=%v err=%v", methods, err)
		}
		if !res.IsError || meta != nil {
			t.Fatalf("older hub fallback must be fail-closed (meta==nil): res=%+v meta=%+v", res, meta)
		}
	})

	t.Run("non-health phone tools keep calling phone.call directly", func(t *testing.T) {
		var called string
		res, meta, err := CallPhone(t.Context(), func(_ context.Context, _, method string, _ any, out any) error {
			called = method
			raw, _ := json.Marshal(proto.TextResult("ok", false))
			return json.Unmarshal(raw, out)
		}, "phone_device_info", map[string]any{"name": "phone_device_info"})
		if err != nil || called != assistantwire.PhoneCall || res.IsError || meta != nil {
			t.Fatalf("got method=%q res=%+v meta=%+v err=%v", called, res, meta, err)
		}
	})
}
