package models

import (
	"testing"
	"time"
)

func TestUsageLimitResetTextStates(t *testing.T) {
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		text   string
		offset time.Duration // offset from at when a reset is expected
		ok     bool
	}{
		{name: "CLI quota line", text: "⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 2h30m.", offset: 2*time.Hour + 30*time.Minute, ok: true},
		{name: "bare third-party warning", text: "⚠ " + agyThirdPartyQuotaWords, offset: 5*time.Hour + 38*time.Minute + 11*time.Second, ok: true},
		{name: "status-prefixed third-party warning", text: "⚠ RESOURCE_EXHAUSTED (code 429): " + agyThirdPartyQuotaWords, offset: 5*time.Hour + 38*time.Minute + 11*time.Second, ok: true},
		{name: "CLI quota line without the word quota", text: "⚠ RESOURCE_EXHAUSTED (code 429): Account budget exhausted. Resets in 30m.", offset: 30 * time.Minute, ok: true},
		{name: "non-CLI individual quota line", text: "API Error: Individual quota reached. Resets in 72h.", offset: 72 * time.Hour, ok: true},
		{name: "ordinary text with resets in is not a limit", text: "The test environment resets in 15m while it restarts.", ok: false},
		{name: "non-quota CLI line with resets in is not a limit", text: "⚠ UNAVAILABLE (code 503): Slow down. Resets in 15m.", ok: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := UsageLimitResetText(tc.text, at)
			if ok != tc.ok {
				t.Fatalf("usageLimitResetText ok = %v, want %v (reset %s)", ok, tc.ok, got)
			}
			if !tc.ok {
				if !got.IsZero() {
					t.Fatalf("rejected text returned a reset %s", got)
				}
				return
			}
			if want := at.Add(tc.offset).UTC(); !got.Equal(want) {
				t.Fatalf("reset = %s, want %s anchored to the turn timestamp", got, want)
			}
			if reset := LimitResetOf(HealthResult{Err: tc.text}, at); reset == nil || !reset.Equal(got) {
				t.Fatalf("LimitResetOf = %v, want %s", reset, got)
			}
		})
	}
	if _, ok := UsageLimitResetText("API Error: Individual quota reached. Resets in 72h.", time.Time{}); ok {
		t.Fatal("a zero turn timestamp must not anchor a relative reset")
	}
}
