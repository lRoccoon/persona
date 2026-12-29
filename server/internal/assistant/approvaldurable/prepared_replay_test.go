package approvaldurable

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestReplayJournalLegacyZeroCreatedAtUsesCutoff pins the old-record replay
// boundary: a zero CreatedAt and empty fingerprint select the update-time
// cutoff match even when WaitingUntil is set; the stored card's normal
// timestamp must not be compared against that zero value.
func TestReplayJournalLegacyZeroCreatedAtUsesCutoff(t *testing.T) {
	created := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	updated := created.Add(time.Minute)
	waitingUntil := created.Add(24 * time.Hour)
	storedCall := proto.Interaction{
		ID: "ix_legacy_replay", MachineID: "mac", SessionID: "s1", CreatedAt: created, Detachable: true,
	}
	// The reconnecting hook carries a fresh display timestamp, so the primary
	// occurrence lookup misses and the legacy cutoff fallback is used.
	ix := storedCall
	ix.CreatedAt = updated.Add(time.Second)
	legacy := JournalEntry{
		ID: ix.ID, MachineID: ix.MachineID, SessionID: ix.SessionID,
		UpdatedAt: updated, WaitingUntil: waitingUntil,
	}
	for _, tc := range []struct {
		name   string
		stored proto.Interaction
		want   bool
	}{
		{"stored call at the cutoff", storedCall, true},
		{"newer occurrence fails closed", func() proto.Interaction {
			newer := storedCall
			newer.CreatedAt = updated.Add(time.Second)
			return newer
		}(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := &JournalFlow{}
			flow.Journal.loaded = true
			flow.Journal.list = []JournalEntry{legacy}
			port := &legacyReplayPort{stored: tc.stored}
			entry, found, err := flow.ReplayJournal(port, context.Background(), ix)
			if err != nil {
				t.Fatal(err)
			}
			if found != tc.want {
				t.Fatalf("ReplayJournal found = %v, want %v (entry %+v)", found, tc.want, entry)
			}
			if found && entry.WaitingUntil.IsZero() {
				t.Fatal("the matched legacy entry lost its waiting deadline")
			}
		})
	}
}

type legacyReplayPort struct {
	DetachedReplayPort
	stored proto.Interaction
}

func (p *legacyReplayPort) ReplayStoredOccurrence(context.Context, proto.Interaction) (proto.Interaction, bool, bool, error) {
	return p.stored, true, true, nil
}
