package models

import (
	"testing"
	"time"
)

func TestAGYQuotaWarningRecordsModelResetAndCooldown(t *testing.T) {
	for _, line := range []string{
		"⚠ " + agyThirdPartyQuotaWords,
		"⚠️ RESOURCE_EXHAUSTED (code 429): " + agyThirdPartyQuotaWords,
		"⚠ Individual quota reached. Resets in 5h38m11s.",
	} {
		t.Run(line, func(t *testing.T) {
			host := newHealthCleanupHost(t)
			at := time.Now().UTC().Truncate(time.Second)
			const model = "claude-sonnet"
			New(host).RecordHealth(t.Context(), "worker", "agy", HealthResult{
				Agent: "agy", Model: model, Err: line, At: at, Source: HealthSourceCheck,
			})
			h, ok := New(host).LauncherHealth(t.Context(), "worker", "agy")
			if !ok || !h.AgyQuota() || h.RepairNow() {
				t.Fatalf("expected a recorded usage limit with no repair, got %+v", h)
			}
			wantReset := at.Add(5*time.Hour + 38*time.Minute + 11*time.Second)
			if reset, limited := h.AgyModelQuota(model); !limited || reset == nil || !reset.Equal(wantReset) {
				t.Fatalf("model quota = (%v, %v), want (%v, true)", reset, limited, wantReset)
			}
			if _, limited := h.AgyModelQuota("gemini"); limited {
				t.Fatal("quota warning disabled a sibling model")
			}
			cooldown := h.ModelCooldowns["model:"+model]
			if cooldown.Failures != 1 || !cooldown.CheckedAt.Equal(at) || cooldown.Delay() != AgyQuotaCooldownInitial {
				t.Fatalf("unexpected first cooldown: %+v", cooldown)
			}
		})
	}
}

func TestAGYQuotaCooldownChoosesDueModelWithoutUsingReset(t *testing.T) {
	now := time.Now()
	reset := now.Add(48 * time.Hour)
	h := LauncherHealth{Launcher: "agy", Kind: ErrKindUsageLimit, State: HealthFailing, CheckedAt: now, ResetsAt: &reset,
		LimitModels: []string{"model:carbon", "model:hydrogen"}, ModelCooldowns: map[string]modelQuotaCooldown{
			"model:carbon": {Failures: 4, CheckedAt: now}, "model:hydrogen": {Failures: 1, CheckedAt: now.Add(-16 * time.Minute)}}}
	if model, due := h.AgyQuotaProbe(now); !due || model != "hydrogen" {
		t.Fatalf("probe=%q due=%v", model, due)
	}
}
