package taskapp

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A task waiting for its review has waited since it entered pending_review; a ledger without that stamp falls back to
// its last update (#25119).
func TestReviewSinceIsWhenTheReviewWaitBegan(t *testing.T) {
	entered, updated := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if got := ReviewSince(&entered, updated); !got.Equal(entered) {
		t.Fatalf("with pending_since: %v, want %v", got, entered)
	}
	if got := ReviewSince(nil, updated); !got.Equal(updated) {
		t.Fatalf("without pending_since: %v, want %v", got, updated)
	}
}

// A task its agents hold for the owner has waited since the earliest of the agents that need the owner entered that
// state; with none needing the owner, since the earliest of those a turn error stopped. An agent at work, one waiting
// out a usage limit and one whose hub never saw a state change (updated_at stands in) are told apart (#25119).
func TestWaitingSinceIsWhenTheAgentsBeganToWait(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return now.Add(time.Duration(-h) * time.Hour) }
	resets := now.Add(time.Hour)
	needs := func(since, updated time.Time) proto.Session {
		return proto.Session{State: proto.StateNeedsYou, StateSince: since, UpdatedAt: updated}
	}
	stopped := proto.Session{State: proto.StateIdle, TurnError: "request failed", StateSince: at(5)}
	limited := proto.Session{State: proto.StateIdle, TurnError: "usage limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &resets, StateSince: at(9)}
	working := proto.Session{State: proto.StateWorking, StateSince: at(8)}
	for _, c := range []struct {
		name   string
		agents []proto.Session
		want   time.Time
	}{
		{"the earliest that needs the owner", []proto.Session{needs(at(2), at(1)), needs(at(3), at(1)), working}, at(3)},
		{"needing the owner comes before a turn error", []proto.Session{stopped, needs(at(2), at(1))}, at(2)},
		{"updated_at where the hub saw no state change", []proto.Session{needs(time.Time{}, at(4))}, at(4)},
		{"stopped by a turn error", []proto.Session{working, stopped}, at(5)},
		{"a usage limit is no wait for the owner", []proto.Session{limited, stopped}, at(5)},
		{"none waits", []proto.Session{working, limited}, time.Time{}},
		{"no agents", nil, time.Time{}},
	} {
		if got := WaitingSince(c.agents, now); !got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
