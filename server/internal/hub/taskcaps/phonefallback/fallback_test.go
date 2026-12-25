package phonefallback

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestActiveIOSFallbackCredsFiltersNonIPhoneAndRevoked(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	revokedAt := now.Add(-time.Minute)
	expiredAt := now.Add(-time.Second)
	futureAt := now.Add(time.Hour)

	tokens := []db.DeviceToken{
		{ID: "dev_iphone_1", Role: "full", ExpiresAt: &futureAt},
		{ID: "dev_iphone_legacy", Role: "full"},
		{ID: "dev_ipad", Role: "full"},
		{ID: "dev_ipad_push", Role: "full"},
		{ID: "dev_android", Role: "full"},
		{ID: "dev_revoked_db", Role: "full", RevokedAt: &revokedAt},
		{ID: "dev_revoked_mem", Role: "full"},
		{ID: "dev_expired", Role: "full", ExpiresAt: &expiredAt},
		{ID: "dev_answer", Role: "answer"},
		{ID: "dev_readonly", Role: "readonly"},
		{ID: "dev_web", Role: "full"},
	}

	clientOS := map[string]string{
		"dev_iphone_1":    "iOS",
		"dev_ipad":        "iPadOS",
		"dev_android":     "Android",
		"dev_revoked_db":  "iOS",
		"dev_revoked_mem": "iOS",
		"dev_expired":     "iOS",
		"dev_answer":      "iOS",
		"dev_readonly":    "iOS",
		"dev_web":         "macOS",
	}
	pushPad := map[string]bool{"dev_ipad_push": true}
	regs := []db.PhoneToolRegistration{
		{CredentialID: "dev_iphone_legacy", Tools: []proto.Tool{{Name: "phone_health_summary"}}},
		{CredentialID: "dev_ipad_push", Tools: []proto.Tool{{Name: "phone_health_summary"}}},
	}

	records := CollectDeviceRecords(
		tokens, true, now,
		func(id string) bool { return id == "dev_revoked_mem" },
		clientOS, nil, pushPad, regs, nil,
	)
	got := ActiveIOSFallbackCreds(records)
	want := []string{"dev_iphone_1", "dev_iphone_legacy"}
	if !slices.Equal(got, want) {
		t.Fatalf("ActiveIOSFallbackCreds = %v, want %v", got, want)
	}
}

func TestFailureEnvelopesAndProtoToolResultIsolation(t *testing.T) {
	pResp := PrimaryOfflineResponse("primary away", "dev_primary", []string{"dev_primary"}, true)
	if pResp.Fallback == nil || pResp.Fallback.FailureKind != assistantwire.PhoneFallbackPrimaryOffline || pResp.Fallback.PrimaryCred != "dev_primary" {
		t.Fatalf("unexpected primary offline envelope: %+v", pResp.Fallback)
	}

	tResp := TimeoutResponse("phone_health_summary", nil, false, "dev_primary", []string{"dev_primary", "dev_backup"}, true)
	if tResp.Fallback == nil || tResp.Fallback.FailureKind != assistantwire.PhoneFallbackTimeout || tResp.Fallback.PrimaryCred != "dev_primary" {
		t.Fatalf("primary timeout must propagate PrimaryCred: %+v", tResp.Fallback)
	}

	// Verify proto.ToolResult carries zero fallback/internal diagnostic fields when marshaled for nodes/transcripts.
	raw, err := json.Marshal(pResp.Result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"fallback", "failure_kind", "primary_cred", "active_ios_fallback_creds"} {
		if _, exists := decoded[forbidden]; exists {
			t.Fatalf("proto.ToolResult leaked private field %q: %s", forbidden, string(raw))
		}
	}

	if d := DisabledResponse("off"); d.Fallback.FailureKind != assistantwire.PhoneFallbackDisabled {
		t.Fatalf("disabled kind = %q", d.Fallback.FailureKind)
	}
	if n := NotOfferedResponse("off"); n.Fallback.FailureKind != assistantwire.PhoneFallbackNotOffered {
		t.Fatalf("not_offered kind = %q", n.Fallback.FailureKind)
	}
	if i := NoIOSDeviceResponse("ipad"); i.Fallback.FailureKind != assistantwire.PhoneFallbackNoIOSDevice {
		t.Fatalf("no_ios_device kind = %q", i.Fallback.FailureKind)
	}
}
