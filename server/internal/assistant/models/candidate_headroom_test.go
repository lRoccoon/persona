package models

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUsageWindowMinutes(t *testing.T) {
	for _, c := range []struct {
		w    proto.UsageWindow
		want int
	}{
		{proto.UsageWindow{Label: "5h"}, 300},
		{proto.UsageWindow{Label: "7d", WindowMinutes: 1}, 10080},
		{proto.UsageWindow{Label: "45m"}, 45},
		{proto.UsageWindow{Label: "weekly", WindowMinutes: 10080}, 10080},
		{proto.UsageWindow{}, 0},
	} {
		if got := usageWindowMinutes(c.w); got != c.want {
			t.Errorf("%+v: %d, want %d", c.w, got, c.want)
		}
	}
	if paceFor(300) != paceShort || paceFor(10080) != paceLong || paceFor(60) != paceShort {
		t.Fatal("pace parameters by window length")
	}
}

func TestAntigravityWindowBuckets(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	account := proto.UsageAccount{Provider: "antigravity", Windows: []proto.UsageWindow{
		{WindowMinutes: 300, UsedPercent: 100, ResetsAt: &reset, Model: "Third party"},
		{WindowMinutes: 300, Model: "Gemini models"},
	}}
	for _, tc := range []struct {
		model        string
		known, ready bool
	}{
		{"claude-opus", true, false}, {"gpt-5", true, false}, {"gemini-pro", true, true}, {"", false, false},
	} {
		h := headroomOfFor([]proto.UsageAccount{account}, "agy", tc.model, now, CandidatePolicyOrdered)
		if h.Known != tc.known || (h.H > 0) != tc.ready {
			t.Errorf("model %q: got %+v, want known=%v ready=%v", tc.model, h, tc.known, tc.ready)
		}
	}
}

func TestExhaustionRecoveryAcrossWindowsAndAccounts(t *testing.T) {
	now := time.Now()
	after := func(d time.Duration) *time.Time { at := now.Add(d); return &at }
	account := func(id string, windows ...proto.UsageWindow) proto.UsageAccount {
		return proto.UsageAccount{ID: id, Provider: "codex", Windows: windows}
	}
	first := account("first", proto.UsageWindow{WindowMinutes: 300, UsedPercent: 100, ResetsAt: after(time.Hour)},
		proto.UsageWindow{WindowMinutes: 10080, UsedPercent: 100, ResetsAt: after(24 * time.Hour)})
	second := account("second", proto.UsageWindow{WindowMinutes: 300, UsedPercent: 100, ResetsAt: after(2 * time.Hour)},
		proto.UsageWindow{WindowMinutes: 10080, UsedPercent: 99, ResetsAt: after(48 * time.Hour)})
	for _, policy := range []string{CandidatePolicyPace, CandidatePolicyOrdered} {
		h := headroomOfFor([]proto.UsageAccount{first, second}, "codex", "", now, policy)
		if !h.exhaustedUntil.Equal(*after(2 * time.Hour)) {
			t.Fatalf("%s: hard recovery = %v, want the first account that regains quota", policy, h)
		}
		for _, unknown := range []proto.UsageAccount{
			{ID: "stale", Provider: "codex", StaleAt: &now, Windows: second.Windows},
			account("unknown", proto.UsageWindow{WindowMinutes: 300, UsedPercent: 100}),
			account("healthy", proto.UsageWindow{WindowMinutes: 300}),
		} {
			h := headroomOfFor([]proto.UsageAccount{first, unknown}, "codex", "", now, policy)
			if !h.exhaustedUntil.IsZero() {
				t.Errorf("%s: %s pooled sibling was blocked: %+v", policy, unknown.ID, h)
			}
		}
	}
}

func TestReportedUsageAbove100IsExhausted(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	account := proto.UsageAccount{Provider: "codex", Windows: []proto.UsageWindow{
		{WindowMinutes: 300, UsedPercent: 100.1, ResetsAt: &reset},
	}}
	h := headroomOfFor([]proto.UsageAccount{account}, "codex", "", now, CandidatePolicyPace)
	if !h.exhaustedUntil.Equal(reset) {
		t.Fatalf("over-limit window recovers at %v, want %v", h.exhaustedUntil, reset)
	}
}

func TestLocalQuotaSources(t *testing.T) {
	for _, tc := range []struct {
		provider string
		launcher proto.Launcher
		want     string
	}{
		{"claude", proto.Launcher{Name: "renamed", QuotaScope: "claude:profile"}, "claude-cli:profile"},
		{"codex", proto.Launcher{Name: "work", QuotaScope: "codex:home"}, "home"},
		{"antigravity", proto.Launcher{Name: "agy", QuotaScope: proto.RuntimeQuotaScope("agy", "agy")}, "runtime:agy"},
		{"antigravity", proto.Launcher{Name: "work"}, proto.AgyLauncherUsageSource("work")},
		{"antigravity", proto.Launcher{Name: "work", Source: "companion", Assistant: true, QuotaScope: proto.RuntimeQuotaScope("companion", "work")}, "runtime:companion"},
		{"antigravity", proto.Launcher{Name: "work", Source: "companion", QuotaScope: proto.RuntimeQuotaScope("companion", "work")}, ""},
		{"antigravity", proto.Launcher{Name: "agy", QuotaScope: "unrelated"}, ""},
	} {
		if got := localQuotaSource(tc.provider, tc.launcher); got != tc.want {
			t.Errorf("%s %s: got %q, want %q", tc.provider, tc.launcher.Name, got, tc.want)
		}
	}
}

func TestPoolExhaustionRequiresAllInventorySeats(t *testing.T) {
	pool := GatewayQuotaPool{Source: "pool", Provider: "codex"}
	accounts := []proto.UsageAccount{{Provider: "codex", Ref: "pool:a"}}
	inventory := proto.GatewayAccounts{Sources: []proto.GatewaySource{{ID: "pool", Complete: true}},
		Accounts: []proto.GatewayAccount{{Source: "pool", AccountID: "a", Provider: "codex"}}}
	if !poolWindowsCoverInventory(accounts, inventory, pool) {
		t.Fatal("all seats are covered")
	}
	inventory.Accounts = append(inventory.Accounts, proto.GatewayAccount{Source: "pool", AccountID: "b", Provider: "codex", Schedulable: true})
	if poolWindowsCoverInventory(accounts, inventory, pool) {
		t.Fatal("a schedulable seat has no window")
	}
}
