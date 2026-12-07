package logicalrow

import (
	"sort"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestApplyIdentityAndSeenFallback(t *testing.T) {
	persisted := time.Date(2026, 12, 4, 18, 30, 0, 0, time.UTC)
	liveTime := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

	t.Run("offline placeholder inherits persisted UpdatedAt and canonical execution machine", func(t *testing.T) {
		var row proto.Session
		conv := &db.LogicalConversation{
			MachineID: "origin-mac",
			SessionID: "chat-persisted",
			Epoch:     2,
			Revision:  77,
			UpdatedAt: persisted,
		}
		ApplyIdentity(&row, false, conv, "target-alias", "target-box", false)
		if !row.LogicalPlaceholder || row.Status != proto.StatusOffline || !row.Assistant {
			t.Fatalf("unexpected placeholder flags: %+v", row)
		}
		if row.MachineID != "origin-mac" || row.SessionID != "chat-persisted" {
			t.Fatalf("logical identity = %s/%s, want origin-mac/chat-persisted", row.MachineID, row.SessionID)
		}
		if !row.UpdatedAt.Equal(persisted) {
			t.Fatalf("UpdatedAt = %v, want %v", row.UpdatedAt, persisted)
		}
		if row.ExecutionMachineID() != wireids.MachineID("target-box") {
			t.Fatalf("execution_machine_id = %q, want target-box", row.ExecutionMachineID())
		}
		if row.Rev != 77 {
			t.Fatalf("Rev = %d, want 77", row.Rev)
		}
	})

	t.Run("live row with zero UpdatedAt inherits persisted time; non-zero is kept", func(t *testing.T) {
		conv := &db.LogicalConversation{
			MachineID: "origin-mac",
			SessionID: "chat-live",
			Epoch:     1,
			UpdatedAt: persisted,
		}
		zeroRow := proto.Session{Status: proto.StatusIdle, Assistant: true}
		ApplyIdentity(&zeroRow, true, conv, "origin-mac", "origin-mac", true)
		if !zeroRow.UpdatedAt.Equal(persisted) {
			t.Fatalf("live zero UpdatedAt = %v, want %v", zeroRow.UpdatedAt, persisted)
		}
		if zeroRow.ExecutionMachineID() != "" {
			t.Fatalf("same-machine execution_machine_id = %q, want empty", zeroRow.ExecutionMachineID())
		}

		freshRow := proto.Session{Status: proto.StatusWorking, Assistant: true, UpdatedAt: liveTime}
		ApplyIdentity(&freshRow, true, conv, "target-box", "", false)
		if !freshRow.UpdatedAt.Equal(liveTime) {
			t.Fatalf("live UpdatedAt overwritten: %v, want %v", freshRow.UpdatedAt, liveTime)
		}
		if freshRow.ExecutionMachineID() != wireids.MachineID("target-box") {
			t.Fatalf("execution_machine_id = %q, want target-box", freshRow.ExecutionMachineID())
		}
	})

	t.Run("ApplySeenFallback fills missing placeholder UpdatedAt from valid SeenAt only", func(t *testing.T) {
		seen := time.Date(2026, 12, 5, 11, 20, 0, 0, time.UTC)
		row := proto.Session{LogicalPlaceholder: true, Status: proto.StatusOffline, SeenAt: seen}
		ApplySeenFallback(&row)
		if !row.UpdatedAt.Equal(seen) {
			t.Fatalf("UpdatedAt = %v, want %v", row.UpdatedAt, seen)
		}
		if row.Status != proto.StatusOffline {
			t.Fatalf("status mutated: %s", row.Status)
		}

		// Pre-2000 sentinel SeenAt is ignored.
		sentinel := proto.Session{LogicalPlaceholder: true, Status: proto.StatusOffline, SeenAt: time.Unix(0, 0).UTC()}
		ApplySeenFallback(&sentinel)
		if !sentinel.UpdatedAt.IsZero() {
			t.Fatalf("epoch sentinel should be ignored, got %v", sentinel.UpdatedAt)
		}

		// Non-placeholder rows and placeholders that already carry UpdatedAt stay unchanged.
		existing := proto.Session{LogicalPlaceholder: true, UpdatedAt: persisted, SeenAt: seen}
		ApplySeenFallback(&existing)
		if !existing.UpdatedAt.Equal(persisted) {
			t.Fatalf("existing UpdatedAt overwritten: %v", existing.UpdatedAt)
		}
		regular := proto.Session{LogicalPlaceholder: false, SeenAt: seen}
		ApplySeenFallback(&regular)
		if !regular.UpdatedAt.IsZero() {
			t.Fatalf("non-placeholder UpdatedAt should stay zero, got %v", regular.UpdatedAt)
		}
	})
}

// TestApplyIdentityActivityTimeFloor covers the 2001-01-01 regression: an old node or a 0-step
// prepared Antigravity segment can report a native Go zero time that V8's legacy Date.parse turns
// into 2001-01-01T00:00:00Z (or another time older than the persisted logical history). The
// projection must keep the logical conversation's real last-activity time instead of rewinding it.
func TestApplyIdentityActivityTimeFloor(t *testing.T) {
	// The affected conversation really was active on 2026-12-07 (the Feishu-originated Claude root
	// segment keeps its items and history); the bad report comes from the empty agy active segment.
	persisted := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	incident2001 := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name     string
		live     time.Time
		persist  time.Time
		want     time.Time
		wantKeep bool // when false, the projected time must equal the persisted floor
	}{
		{name: "v8 mis-parsed space zero time 2001 clamps to persisted history", live: incident2001, persist: persisted, want: persisted},
		{name: "exact incident report 2001-01-01T00:00:00Z", live: time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC), persist: persisted, want: persisted},
		{name: "Go year-zero time is zero and inherits persisted", live: time.Time{}, persist: persisted, want: persisted},
		{name: "RFC3339 year 0001 decodes to the Go zero time", live: time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), persist: persisted, want: persisted},
		{name: "pre-2000 sentinel clamps to persisted", live: time.Date(1999, 12, 31, 23, 59, 59, 0, time.UTC), persist: persisted, want: persisted},
		{name: "genuinely older real activity never rewinds persisted history", live: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), persist: persisted, want: persisted},
		{name: "equal times stay equal", live: persisted, persist: persisted, want: persisted},
		{name: "newer live activity wins over persisted", live: time.Date(2026, 12, 8, 8, 30, 0, 0, time.UTC), persist: persisted, want: time.Date(2026, 12, 8, 8, 30, 0, 0, time.UTC)},
		{name: "zero persisted keeps a sane live time", live: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC), persist: time.Time{}, want: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)},
		{name: "both zero stay zero", live: time.Time{}, persist: time.Time{}, want: time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := proto.Session{Status: proto.StatusIdle, Assistant: true, UpdatedAt: tc.live}
			conv := &db.LogicalConversation{
				MachineID: "mac-book",
				SessionID: "10000000-0000-4000-8000-000000000001",
				Epoch:     2,
				Revision:  12,
				UpdatedAt: tc.persist,
			}
			ApplyIdentity(&row, true, conv, "mac-book", "mac-book", true)
			if !row.UpdatedAt.Equal(tc.want) {
				t.Fatalf("ApplyIdentity UpdatedAt = %v, want %v (live=%v persisted=%v)", row.UpdatedAt, tc.want, tc.live, tc.persist)
			}
			if row.MachineID != conv.MachineID || row.SessionID != conv.SessionID {
				t.Fatalf("identity overwritten: %s/%s", row.MachineID, row.SessionID)
			}
		})
	}
}

// TestApplyIdentity2001DoesNotReorderList mirrors the conversations_list ordering input: the
// projected row for the affected conversation must sort at its real 2026 position, not at 2001.
func TestApplyIdentity2001DoesNotReorderList(t *testing.T) {
	real := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	affected := proto.Session{SessionID: "affected", Assistant: true, UpdatedAt: time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)}
	older := proto.Session{SessionID: "older-real", Assistant: true, UpdatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	conv := &db.LogicalConversation{MachineID: "mac", SessionID: "affected", Epoch: 2, UpdatedAt: real}
	ApplyIdentity(&affected, true, conv, "mac", "mac", true)

	rows := []proto.Session{affected, older}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].UpdatedAt.After(rows[j].UpdatedAt) })
	if rows[0].SessionID != "affected" {
		t.Fatalf("affected conversation sorted to position %d after clamp; order=%s,%s", 0, rows[0].SessionID, rows[1].SessionID)
	}
	if got := affected.UpdatedAt.Format("2006-01-02"); got != "2026-12-07" {
		t.Fatalf("projected date = %s, want 2026-12-07", got)
	}
}
