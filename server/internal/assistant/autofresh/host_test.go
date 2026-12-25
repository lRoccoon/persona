package autofresh

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

type fakeHost struct {
	store                                                        *recoveryStore
	switches                                                     *convswitch.Component
	models                                                       *models.Component
	policy                                                       segmentrotate.Policy
	disabled, stopping, guest, meeting, question, busy, prepared bool
	attempts                                                     []convswitch.LogicalSwitchRequest
	beforeDispatch                                               func()
	*platformtest.FakeBase
	history  *logicalhistory.Component
	roles    Roles
	machines map[string]string // TargetMachine's answers; a conversation not here answers ""
	rotates  map[string]bool   // Rotates' answers by machine+"/"+sid; a conversation not here answers false
}

func (*fakeHost) HistoryTimeout() time.Duration { return time.Second }

func (h *fakeHost) LogicalHistory() *logicalhistory.Component { return h.history }

func (*fakeHost) MainAutoCompact() *maincompact.Book { return &maincompact.Book{} }

func (h *fakeHost) Policy() segmentrotate.Policy { return h.policy }

func (*fakeHost) QueuedFor(string) int { return 0 }

func (h *fakeHost) Roles(context.Context) Roles { return h.roles }

func (h *fakeHost) Rotates(_ context.Context, machine string, sid string) bool {
	return h.rotates[machine+"/"+sid]
}

func (h *fakeHost) TargetMachine(_ context.Context, sid string) string { return h.machines[sid] }

// Without a logical switch store the component cannot run a sweep or read a receipt.
func TestNewTakesNoService(t *testing.T) {
	c := New(&fakeHost{FakeBase: platformtest.NewBase(t)})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	if c.Ready(t.Context()) {
		t.Fatal("a store that switches no logical conversation must leave the sweep not ready")
	}
	if got, ok := c.LastSegment(t.Context(), &db.LogicalConversation{}); ok {
		t.Fatalf("a store without the switch receipts must show no last rotation, got %+v", got)
	}
}

// receiptStore is the fake's store with the switch receipts: the ordinal or error it answers, and what each read
// asked.
type receiptStore struct {
	*platformtest.MemStore
	ordinal int
	err     error
	asked   []string
}

func (r *receiptStore) LastAutoFreshSegment(_ context.Context, machine, sid string, floor, active int, operations []string) (int, error) {
	r.asked = append(r.asked, fmt.Sprintf("%s/%s floor %d active %d operations %v", machine, sid, floor, active, operations))
	return r.ordinal, r.err
}

func segment(ordinal int, state string) logwire.Segment {
	return logwire.Segment{Ordinal: ordinal, Offset: ordinal * 100, State: state}
}

// The last rotation's receipt (the logical switch view's last_auto_fresh_segment) is read from the switch receipts
// only for a conversation the settings rotate whose active segment lies past its clear floor and past the first; the
// read gets the conversation, its floor and its active ordinal, and a read that fails shows no rotation without
// falling back to the batches the switch book saved.
func TestLastSegmentReadsTheReceiptsOfARotatedConversation(t *testing.T) {
	conversation := func(floor, active int) *db.LogicalConversation {
		return &db.LogicalConversation{MachineID: "mac", SessionID: "main", ClearFloorOrdinal: floor,
			Segments: []logwire.Segment{segment(active-1, "retired"), segment(active, "active")}}
	}
	for _, tc := range []struct {
		name    string
		rotates bool
		c       *db.LogicalConversation
		err     error
		want    int
		asked   []string
	}{
		{name: "confirmed rotation followed by a manual switch", rotates: true, c: conversation(1, 4), want: 3,
			asked: []string{"mac/main floor 1 active 4 operations []"}},
		{name: "rotation is the active segment", rotates: true, c: conversation(1, 3), want: 3,
			asked: []string{"mac/main floor 1 active 3 operations []"}},
		{name: "not rotated by the settings", c: conversation(1, 4)},
		{name: "first segment", rotates: true, c: conversation(0, 1)},
		{name: "at the clear floor", rotates: true, c: conversation(4, 4)},
		{name: "no active segment", rotates: true, c: &db.LogicalConversation{MachineID: "mac", SessionID: "main",
			Segments: []logwire.Segment{segment(3, "retired")}}},
		{name: "receipts unreadable", rotates: true, c: conversation(1, 4), err: errors.New("receipts down"),
			asked: []string{"mac/main floor 1 active 4 operations []"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := platformtest.NewBase(t)
			store := &receiptStore{MemStore: base.MemStore(), ordinal: 3, err: tc.err}
			if tc.err != nil {
				store.ordinal = 0
			}
			base.SetStore(store)
			c := New(&fakeHost{FakeBase: base, rotates: map[string]bool{"mac/main": tc.rotates}})
			if got, ok := c.LastSegment(t.Context(), tc.c); ok != (tc.want > 0) || got.Ordinal != tc.want || got.Offset != tc.want*100 {
				t.Fatalf("last segment %d at %d (found %v), want %d at %d", got.Ordinal, got.Offset, ok, tc.want, tc.want*100)
			}
			if !slices.Equal(store.asked, tc.asked) {
				t.Fatalf("receipt reads %q, want %q", store.asked, tc.asked)
			}
		})
	}
}

// Targets are the conversations the policy names (the main conversation and the leaders, once each), each on the
// machine the Host answers, and a conversation whose machine is "" (an outside or ended direction) is left out.
func TestTargetsAreThePolicysConversationsOnTheirMachines(t *testing.T) {
	c := New(&fakeHost{
		FakeBase: platformtest.NewBase(t),
		roles:    NewRoles("main", "mac", []string{"lead-a", "lead-ended", "lead-b", "lead-a"}),
		machines: map[string]string{"main": "mac", "lead-a": "box", "lead-b": "box"},
	})
	policy := segmentrotate.NewPolicy(true, segmentrotate.DefaultIdleMinutes, segmentrotate.DefaultMinCompactions,
		segmentrotate.DefaultMaxItems, segmentrotate.DefaultCooldownMinutes, segmentrotate.DefaultFailureCooldownMinutes, true, true)
	want := []segmentrotate.Ref{segmentrotate.NewRef("mac", "main"), segmentrotate.NewRef("box", "lead-a"), segmentrotate.NewRef("box", "lead-b")}
	if got := c.Targets(t.Context(), policy); !slices.Equal(got, want) {
		t.Fatalf("targets %v, want %v", got, want)
	}
	leadersOnly := segmentrotate.NewPolicy(true, segmentrotate.DefaultIdleMinutes, segmentrotate.DefaultMinCompactions,
		segmentrotate.DefaultMaxItems, segmentrotate.DefaultCooldownMinutes, segmentrotate.DefaultFailureCooldownMinutes, false, true)
	if got := c.Targets(t.Context(), leadersOnly); !slices.Equal(got, want[1:]) {
		t.Fatalf("targets without the main conversation %v, want %v", got, want[1:])
	}
}

// The main conversation is the owner's only on the machine its route runs on, as the root's isMainSession says.
func TestRolesIsMainNeedsTheRouteMachine(t *testing.T) {
	r := NewRoles("main", "mac", []string{"lead-a"})
	for _, tc := range []struct {
		machine, sid string
		want         bool
	}{
		{"mac", "main", true},
		{"box", "main", false},
		{"mac", "lead-a", false},
		{"", "main", false},
	} {
		if got := r.isMain(tc.machine, tc.sid); got != tc.want {
			t.Errorf("isMain(%q, %q) = %v, want %v", tc.machine, tc.sid, got, tc.want)
		}
	}
	if NewRoles("", "mac", nil).isMain("mac", "") {
		t.Error("no main conversation is no conversation's")
	}
}

func TestPersistedCooldownReadsSettledAutomaticBatches(t *testing.T) {
	now := time.Now()
	batch := convswitch.ConversationSwitchBatch{CreatedAt: now.Add(-10 * time.Minute), AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true},
		Items: []convswitch.ConversationSwitchItem{{Machine: "mac", ConversationID: "main", Outcome: convswitch.Switched}}}
	state := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{batch}}
	cooling := func(id string, at time.Time) bool {
		return autoFreshPersistedCoolingDown(state, "mac", id, at, segmentrotate.Policy{}, nil)
	}
	if !cooling("main", now) || cooling("main", now.Add(2*time.Hour)) || cooling("other", now) {
		t.Fatal("incorrect legacy cooldown")
	}
	batch.AutoFresh.Settled = false
	if cooling("main", now) {
		t.Fatal("unsettled rotation armed cooldown")
	}
}

// Pruning drops only the automatic batches that settled, with every item settled, longer ago than the batches are
// kept; the owner's own batches stay.
func TestPruneDropsOnlyOldSettledAutomaticBatches(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-segmentrotate.BatchKeep - time.Hour)
	switched := []convswitch.ConversationSwitchItem{{Outcome: convswitch.Switched}}
	state := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{
		{ID: "old-settled", CreatedAt: old, Items: switched, AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true}},
		{ID: "old-unsettled", CreatedAt: old, Items: switched, AutoFresh: &convswitch.ConversationSwitchAutoFresh{}},
		{ID: "old-running", CreatedAt: old, Items: []convswitch.ConversationSwitchItem{{Outcome: convswitch.Switching}},
			AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true}},
		{ID: "recent-settled", CreatedAt: now, Items: switched, AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true}},
		{ID: "old-owners", CreatedAt: old, Items: switched},
	}}
	if !pruneAutoFreshSegments(&state, now) {
		t.Fatal("pruning an old settled batch must report a change")
	}
	var ids []string
	for _, b := range state.Batches {
		ids = append(ids, b.ID)
	}
	if want := []string{"old-unsettled", "old-running", "recent-settled", "old-owners"}; !slices.Equal(ids, want) {
		t.Fatalf("batches left %v, want %v", ids, want)
	}
	if pruneAutoFreshSegments(&state, now) {
		t.Fatal("nothing left to prune must report no change")
	}
}
