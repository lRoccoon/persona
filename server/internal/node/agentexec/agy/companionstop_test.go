package agy

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
)

func TestCompanionStartActive(t *testing.T) {
	ended := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		ended   time.Time
		present bool
		want    bool
	}{
		{name: "no record", ended: time.Time{}, present: false, want: false},
		{name: "active start has zero ended", ended: time.Time{}, present: true, want: true},
		{name: "completed start has ended timestamp", ended: ended, present: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompanionStartActive(tc.ended, tc.present); got != tc.want {
				t.Fatalf("CompanionStartActive(%v, %t) = %t, want %t", tc.ended, tc.present, got, tc.want)
			}
		})
	}
}

func companionStartStateDeps(t *testing.T, ended time.Time, present bool) CompanionStopDeps {
	t.Helper()
	dir := t.TempDir()
	return CompanionStopDeps{
		Now:                time.Now,
		Look:               func(string) ([]CompanionAgentRow, []CompanionHookReport) { return nil, nil },
		RootFor:            func(string) string { return dir },
		ConversationID:     func(id string) (string, bool) { return id, true },
		IsAssistantSession: func(string) bool { return false },
		RuntimeAssistant:   func(string) bool { return false },
		ExternalCodex:      func(string) bool { return false },
		RuntimeBelongs:     func(string) bool { return false },
		Restarting:         func(string) bool { return false },
		StartEnded:         func(string) (time.Time, bool) { return ended, present },
		PresenceProbe:      func(string) panebind.LockState { return panebind.LockFree },
		CodeAgyInTerminal:  "agy_in_terminal",
		CodeNotFound:       "not_found",
		NoTerminal:         "no_terminal",
		NotRetirable:       "not_retirable",
	}
}

func TestCompanionStopResolveStartState(t *testing.T) {
	const id = "agy-11111111-2222-3333-4444-555555555555"

	t.Run("active start vetoes retirement as still starting", func(t *testing.T) {
		d := companionStartStateDeps(t, time.Time{}, true)
		got := CompanionStopResolve(d, id, false)
		if !got.Refuse || got.Code != d.NotRetirable || got.Message != "still starting" {
			t.Fatalf("active start verdict = %+v, want not-retirable still starting", got)
		}
	})

	t.Run("completed start falls through to authoritative not found", func(t *testing.T) {
		d := companionStartStateDeps(t, time.Now().Add(-time.Minute), true)
		got := CompanionStopResolve(d, id, false)
		if !got.Refuse || got.Code != d.CodeNotFound {
			t.Fatalf("completed start verdict = %+v, want not found", got)
		}
	})

	t.Run("missing start record falls through to authoritative not found", func(t *testing.T) {
		d := companionStartStateDeps(t, time.Time{}, false)
		got := CompanionStopResolve(d, id, false)
		if !got.Refuse || got.Code != d.CodeNotFound {
			t.Fatalf("missing start verdict = %+v, want not found", got)
		}
	})
}
