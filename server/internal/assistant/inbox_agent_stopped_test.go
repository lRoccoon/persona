//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// newInboxAgentStoppedHub has one open item, its processing conversation s1, and a linked child Agent on box.
// Handoff passes are held so a test only observes the stop it drives, not an unrelated sweep.
func newInboxAgentStoppedHub(t *testing.T) (*inboxHub, *InboxItem, proto.Session) {
	t.Helper()
	h, _, it := handledHub(t)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)
	h.Service.inboxAgentStarted(context.Background(), "s1", "box", "s-sub", "check the example")
	waitNeedsYouIdle(t, h.Service)
	sess := proto.Session{MachineID: "box", SessionID: "s-sub", Status: proto.StatusIdle,
		LastText: "the example is fixed", UpdatedAt: time.Now().UTC()}
	h.f.setSessions("box", sess)
	return h, it, sess
}

func inboxAgentStoppedCount(it *InboxItem) int {
	n := 0
	for _, e := range it.Chain {
		if e.Kind == ChainAgentStopped {
			n++
		}
	}
	return n
}

func latestInboxAgentStop(t *testing.T, it *InboxItem) InboxChainEntry {
	t.Helper()
	for i := len(it.Chain) - 1; i >= 0; i-- {
		if it.Chain[i].Kind == ChainAgentStopped {
			return it.Chain[i]
		}
	}
	t.Fatal("no agent_stopped entry")
	return InboxChainEntry{}
}

func inboxAgentStoppedSnapshot(t *testing.T, h *inboxHub, it *InboxItem) InboxItem {
	t.Helper()
	h.Service.inbox.Hold()
	raw, err := json.Marshal(it)
	h.Service.inbox.Release()
	if err != nil {
		t.Fatal(err)
	}
	var snapshot InboxItem
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// inboxAgentStopFail is st rejecting only the next row carrying a new stop. A buggy timeout that follows gets a working
// store, so the rollback test can tell "no timeout was attempted" from "the timeout write failed too".
func inboxAgentStopFail(st *inboxMemStore) *inboxOver {
	var mu sync.Mutex
	failStop := true
	return &inboxOver{inboxMemStore: st, putInboxItem: func(ctx context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error {
		mu.Lock()
		fail := failStop && strings.Contains(string(data), `"kind":"agent_stopped"`)
		if fail {
			failStop = false
		}
		mu.Unlock()
		if fail {
			return errMuteStoreDown
		}
		return st.PutInboxItem(ctx, id, data, updatedAt, doneAt)
	}}
}

func TestInboxAgentStoppedRecordsAndWakesOnce(t *testing.T) {
	h, it, sess := newInboxAgentStoppedHub(t)
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")

	snapshot := inboxAgentStoppedSnapshot(t, h, it)
	e := latestInboxAgentStop(t, &snapshot)
	if e.Via != ViaAgent || e.Link == nil || e.Link.MachineID != "box" || e.Link.SessionID != "s-sub" ||
		e.Text != "Agent 停了" || e.Detail != sess.LastText || e.TurnAt == nil || !e.TurnAt.Equal(sess.UpdatedAt) {
		t.Fatalf("stop entry: %+v", e)
	}
	if snapshot.Handling.State != HandlingLooking || snapshot.Agent.StartedAt == nil {
		t.Fatalf("handling did not return to the conversation: %+v %+v", snapshot.Handling, snapshot.Agent)
	}
	for i, entry := range snapshot.Listed().Chain {
		if entry.TurnAt != nil {
			t.Fatalf("listed chain %d exposes node bookkeeping: %+v", i, entry)
		}
	}
	told := toldConv(t, h, "Agent 停了")
	for _, want := range []string{sess.LastText, "inbox_suggest", "s-sub"} {
		if !strings.Contains(told, want) {
			t.Errorf("notification lacks %q:\n%s", want, told)
		}
	}

	before := len(h.f.sentToAgents())
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	if got := inboxAgentStoppedCount(it); got != 1 || len(h.f.sentToAgents()) != before {
		t.Fatalf("the same stop was reported again: stops %d, sends %d → %d", got, before, len(h.f.sentToAgents()))
	}
}

func TestInboxAgentStoppedFailureIncludesError(t *testing.T) {
	h, it, sess := newInboxAgentStoppedHub(t)
	sess.TurnError = "API Error: example failed\nwith another line"
	sess.Background = []proto.BackgroundTask{{}} // failure is a stop even while background work remains
	h.f.setSessions("box", sess)
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")

	snapshot := inboxAgentStoppedSnapshot(t, h, it)
	e := latestInboxAgentStop(t, &snapshot)
	if e.Text != "Agent 失败了" || e.Detail != "API Error: example failed with another line" {
		t.Fatalf("failure entry: %+v", e)
	}
	told := toldConv(t, h, "Agent 失败了")
	if !strings.Contains(told, e.Detail) {
		t.Fatalf("failure notice lacks the error:\n%s", told)
	}
}

func TestInboxAgentStoppedWaitsForMoreWork(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*inboxHub, *proto.Session)
	}{
		{"working", func(_ *inboxHub, s *proto.Session) { s.Status = proto.StatusWorking }},
		{"starting", func(_ *inboxHub, s *proto.Session) { s.Starting = true }},
		{"needs you", func(_ *inboxHub, s *proto.Session) { s.State = proto.StateNeedsYou }},
		{"pending interaction", func(_ *inboxHub, s *proto.Session) { s.PendingInteractions = 1 }},
		{"blocked", func(_ *inboxHub, s *proto.Session) { s.Status = proto.StatusBlocked }},
		{"queued input", func(_ *inboxHub, s *proto.Session) { s.Queued = []string{"continue"} }},
		{"queued relay", func(h *inboxHub, _ *proto.Session) { h.Service.queueRelay("s-sub", relayMsg{From: "another"}) }},
		{"background", func(_ *inboxHub, s *proto.Session) { s.Background = []proto.BackgroundTask{{}} }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, it, sess := newInboxAgentStoppedHub(t)
			tc.setup(h, &sess)
			h.f.setSessions("box", sess)
			h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
			if got := inboxAgentStoppedCount(it); got != 0 {
				t.Fatalf("recorded %d stops while more work was pending", got)
			}
			if it.Handling.State != HandlingAgent || len(h.f.sentToAgents()) != 0 {
				t.Fatalf("unexpected wake: %+v, sent %v", it.Handling, h.f.sentToAgents())
			}
		})
	}
}

func TestInboxAgentStoppedAfterWorkingAgain(t *testing.T) {
	h, it, sess := newInboxAgentStoppedHub(t)
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	snapshot := inboxAgentStoppedSnapshot(t, h, it)
	first := latestInboxAgentStop(t, &snapshot)

	sess.Status = proto.StatusWorking
	sess.UpdatedAt = first.TurnAt.Add(time.Second)
	h.f.setSessions("box", sess)
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	if got := inboxAgentStoppedCount(it); got != 1 {
		t.Fatalf("working again recorded a stop: %d", got)
	}
	sess.Status = proto.StatusIdle
	sess.LastText = "the second pass is fixed"
	h.f.setSessions("box", sess)
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	if got := inboxAgentStoppedCount(it); got != 2 || latestInboxAgentStop(t, it).Detail != sess.LastText {
		t.Fatalf("the second stop was not recorded: %d, %+v", got, it.Chain)
	}
	toldConv(t, h, sess.LastText)
}

func TestInboxAgentStopDedupUsesOnlyNodeTime(t *testing.T) {
	turn := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)
	it := &InboxItem{Chain: []InboxChainEntry{
		{Kind: ChainAgent, At: turn.Add(time.Hour), Link: &InboxChainLink{Type: LinkSession, MachineID: "box", SessionID: "s-sub"}},
		{Kind: ChainAgentStopped, At: turn.Add(2 * time.Hour), TurnAt: &turn, Link: &InboxChainLink{Type: LinkSession, MachineID: "box", SessionID: "s-sub"}},
	}}
	sess := proto.Session{MachineID: "box", SessionID: "s-sub", UpdatedAt: turn}
	if linked, duplicate := it.AgentStopKnown(sess); !linked || !duplicate {
		t.Fatalf("hub display time was mixed into the node-time comparison: linked %v, duplicate %v", linked, duplicate)
	}
	sess.UpdatedAt = turn.Add(time.Nanosecond)
	if _, duplicate := it.AgentStopKnown(sess); duplicate {
		t.Fatal("new node activity was swallowed by the hub-side display time")
	}
	var zero time.Time
	it.Chain[1].TurnAt = &zero
	sess.UpdatedAt = zero
	if _, duplicate := it.AgentStopKnown(sess); !duplicate {
		t.Fatal("a zero node timestamp did not deduplicate the same stop")
	}
	if got := it.AgentStopAt(sess, turn.Add(time.Hour)); !got.Equal(turn.Add(2 * time.Hour)) {
		t.Fatalf("display time went behind the existing chain or followed the zero node time: %s", got)
	}
}

func TestInboxAgentStoppedDeduplicatesAfterItemReload(t *testing.T) {
	h, it, sess := newInboxAgentStoppedHub(t)
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	toldConv(t, h, sess.LastText)
	restored := inboxAgentStoppedSnapshot(t, h, it)
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[restored.ID] = &restored
	h.Service.inbox.Release()
	before := len(h.f.sentToAgents())
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	if got := inboxAgentStoppedCount(&restored); got != 1 || len(h.f.sentToAgents()) != before {
		t.Fatalf("reload lost the stop marker: stops %d, sends %d → %d", got, before, len(h.f.sentToAgents()))
	}
}

func TestInboxAgentStoppedIsDeduplicatedPerItem(t *testing.T) {
	h, first, sess := newInboxAgentStoppedHub(t)
	second := actionItem("second-item", time.Now())
	second.Chain = []InboxChainEntry{{Kind: ChainAgent, At: time.Now(),
		Link: &InboxChainLink{Type: LinkSession, MachineID: "box", SessionID: "s-sub"}}}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[second.ID] = second
	h.Service.inbox.Release()
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	if inboxAgentStoppedCount(first) != 1 || inboxAgentStoppedCount(second) != 1 {
		t.Fatalf("linked items did not each record the stop: first %+v, second %+v", first.Chain, second.Chain)
	}
	toldConv(t, h, sess.LastText)
	before := len(h.f.sentToAgents())
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	if inboxAgentStoppedCount(first) != 1 || inboxAgentStoppedCount(second) != 1 || len(h.f.sentToAgents()) != before {
		t.Fatal("a repeated stop was not deduplicated independently on both items")
	}
}

func TestInboxAgentStoppedSkipsClosedItems(t *testing.T) {
	h, it, _ := newInboxAgentStoppedHub(t)
	it.Done(time.Now(), "user")
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	if got := inboxAgentStoppedCount(it); got != 0 || len(h.f.sentToAgents()) != 0 {
		t.Fatalf("closed item: stops %d, sent %v", got, h.f.sentToAgents())
	}
}

func TestInboxAgentStoppedWithoutAConversationOnlyRecords(t *testing.T) {
	h, it, _ := newInboxAgentStoppedHub(t)
	it.Agent, it.Handling = nil, nil
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	if got := inboxAgentStoppedCount(it); got != 1 || it.Agent != nil || len(h.f.sentToAgents()) != 0 {
		t.Fatalf("no-conversation item: stops %d, agent %+v, sent %v", got, it.Agent, h.f.sentToAgents())
	}
}

func TestInboxAgentStoppedWithTwinOffOnlyRecords(t *testing.T) {
	h, it, _ := newInboxAgentStoppedHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	h.Service.inboxAgentTurnSettled(context.Background(), "box", "s-sub")
	if got := inboxAgentStoppedCount(it); got != 1 || it.Handling.State != HandlingAgent || len(h.f.sentToAgents()) != 0 {
		t.Fatalf("disabled twin: stops %d, handling %+v, sent %v", got, it.Handling, h.f.sentToAgents())
	}
}

func TestInboxAgentSweepSessionStates(t *testing.T) {
	for _, tc := range []struct {
		name      string
		missing   bool
		reachable bool
		wantFail  bool
	}{
		{"working waits past the old deadline", false, true, false},
		{"unreachable uses the bounded timeout", true, false, true},
		{"definitively missing uses the bounded timeout", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, it, sess := newInboxAgentStoppedHub(t)
			started := time.Now().Add(-2 * time.Hour)
			it.Agent.StartedAt = &started
			sess.Status = proto.StatusWorking
			if tc.missing {
				if tc.reachable {
					h.f.setSessions("box")
				} else {
					h.f.mu.Lock()
					delete(h.f.sessions, "box")
					h.f.mu.Unlock()
				}
			} else {
				h.f.setSessions("box", sess)
			}
			h.Service.sweepInboxAgents(context.Background(), InboxAgentConfig{Enabled: true}, time.Now())
			if tc.wantFail {
				if it.Handling.State != HandlingFailed || it.Agent.State != AgentFailed || inboxAgentStoppedCount(it) != 0 {
					t.Fatalf("missing session did not get the bounded timeout: handling %+v, agent %+v, chain %+v", it.Handling, it.Agent, it.Chain)
				}
			} else if it.Handling.State != HandlingAgent || it.Agent.State == AgentFailed || inboxAgentStoppedCount(it) != 0 {
				t.Fatalf("sweep settled a working session: handling %+v, agent %+v, chain %+v", it.Handling, it.Agent, it.Chain)
			}
		})
	}
}

func TestInboxAgentSweepEvictedLinkUsesTheBoundedTimeout(t *testing.T) {
	h, it, _ := newInboxAgentStoppedHub(t)
	started := time.Now().Add(-2 * time.Hour)
	it.Agent.StartedAt = &started
	it.Chain = nil // the old Agent link was evicted by the chain cap
	h.Service.sweepInboxAgents(context.Background(), InboxAgentConfig{Enabled: true}, time.Now())
	if it.Handling.State != HandlingFailed || it.Agent.State != AgentFailed {
		t.Fatalf("an evicted link left the item stuck: handling %+v, agent %+v", it.Handling, it.Agent)
	}
}

func TestInboxAgentSweepRepairsAMissedStop(t *testing.T) {
	h, it, sess := newInboxAgentStoppedHub(t)
	started := time.Now().Add(-2 * time.Hour)
	it.Agent.StartedAt = &started
	h.Service.sweepInboxAgents(context.Background(), InboxAgentConfig{Enabled: true}, time.Now())
	snapshot := inboxAgentStoppedSnapshot(t, h, it)
	if got := inboxAgentStoppedCount(&snapshot); got != 1 || snapshot.Handling.State != HandlingLooking {
		t.Fatalf("sweep did not repair the stop: stops %d, handling %+v", got, snapshot.Handling)
	}
	toldConv(t, h, sess.LastText)
}

func TestInboxAgentSweepRetriesAnUndoneStop(t *testing.T) {
	h, it, sess := newInboxAgentStoppedHub(t)
	started := time.Now().Add(-2 * time.Hour)
	it.Agent.StartedAt = &started
	store := inboxAgentStopFail(h.st)
	previousStore := h.Service.storeAccessor()
	h.Service.setStore(func() Store { return store })
	t.Cleanup(func() {
		h.Service.deliverNotes(context.Background(), it) // finish tellSoon's save before restoring the store it reads
		h.Service.setStore(previousStore)
	})
	h.Service.sweepInboxAgents(context.Background(), InboxAgentConfig{Enabled: true}, time.Now())
	if it.Handling.State != HandlingAgent || it.Agent.State == AgentFailed || inboxAgentStoppedCount(it) != 0 || len(h.f.sentToAgents()) != 0 {
		t.Fatalf("an undone stop became a timeout: handling %+v, agent %+v, chain %+v", it.Handling, it.Agent, it.Chain)
	}
	h.Service.sweepInboxAgents(context.Background(), InboxAgentConfig{Enabled: true}, time.Now())
	snapshot := inboxAgentStoppedSnapshot(t, h, it)
	if got := inboxAgentStoppedCount(&snapshot); got != 1 || snapshot.Handling.State != HandlingLooking {
		t.Fatalf("the next sweep did not retry the stop: stops %d, handling %+v", got, snapshot.Handling)
	}
	toldConv(t, h, sess.LastText)
}

func TestGoldenInboxAgentStoppedNotes(t *testing.T) {
	n := inboxNote{Name: prompts.NoteAgentStopped, Machine: "box", Session: "s-sub", Text: "the example is fixed"}
	golden(t, "inbox_handling.agent_stopped", renderNote(n, "Example user"))
	n.Failed, n.Text = true, "API Error: example failed"
	golden(t, "inbox_handling.agent_stopped_failed", renderNote(n, "Example user"))
}

// wakeSlotsAgentTestBusy adds a persisted conversation that already occupies the only looking slot. Its content has
// already been escalated, so a handoff pass cannot turn it into a second, new-message wake.
func wakeSlotsAgentTestBusy(t *testing.T, h *inboxHub) *InboxItem {
	t.Helper()
	now := time.Now().UTC()
	busy := actionItem("wake-slots-busy", now)
	busy.Agent = &InboxAgent{State: AgentRunning, MachineID: "server", SessionID: "wake-slots-busy-session", Of: busy.Last, StartedAt: &now}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[busy.ID] = busy
	busy.SetHandling(HandlingLooking, "", now)
	h.Service.inbox.Release()
	if failed := h.Service.saveInbox(context.Background(), []*InboxItem{busy}); failed[busy.ID] {
		t.Fatal("the busy conversation was not persisted")
	}
	return busy
}

func wakeSlotsAgentTestStoredItem(t *testing.T, h *inboxHub, id string) InboxItem {
	t.Helper()
	var found *InboxItem
	err := h.st.InboxItems(context.Background(), time.Now().Add(-ledger.ForgetAfter), func(raw []byte) error {
		var it InboxItem
		if json.Unmarshal(raw, &it) == nil && it.ID == id {
			copy := it
			found = &copy
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == nil {
		t.Fatalf("item %s was not persisted", id)
	}
	return *found
}

func wakeSlotsAgentTestStopEntries(it *InboxItem) []InboxChainEntry {
	var out []InboxChainEntry
	for _, entry := range it.Chain {
		if entry.Kind == ChainAgentStopped {
			out = append(out, entry)
		}
	}
	return out
}

func wakeSlotsAgentTestStopNotes(it *InboxItem) []inboxNote {
	var out []inboxNote
	if it.Agent == nil {
		return nil
	}
	for _, note := range it.Agent.Pending {
		if note.Name == prompts.NoteAgentStopped {
			out = append(out, note)
		}
	}
	return out
}

func wakeSlotsAgentTestDeliveries(h *inboxHub, detail string) int {
	n := 0
	for _, sent := range h.f.sentToAgents() {
		if strings.Contains(sent, detail) {
			n++
		}
	}
	return n
}

// wakeSlotsAgentTestAssertDeferred checks the durable record, not merely the in-memory callback result. At full
// capacity the stop and its complete notification wait for another pass; the item must not join the looking count yet.
func wakeSlotsAgentTestAssertDeferred(t *testing.T, h *inboxHub, it *InboxItem, sess proto.Session) {
	t.Helper()
	if got := wakeSlotsAgentTestDeliveries(h, sess.LastText); got != 0 {
		t.Fatalf("Agent-stop wake was delivered %d times at full capacity", got)
	}
	stored := wakeSlotsAgentTestStoredItem(t, h, it.ID)
	stops := wakeSlotsAgentTestStopEntries(&stored)
	if len(stops) != 1 {
		t.Fatalf("persisted Agent-stop entries = %d, want exactly one: %+v", len(stops), stored.Chain)
	}
	stop := stops[0]
	if stop.Detail != sess.LastText || stop.Link == nil || stop.Link.MachineID != sess.MachineID || stop.Link.SessionID != sess.SessionID {
		t.Fatalf("persisted Agent-stop entry lost its result or link: %+v", stop)
	}
	notes := wakeSlotsAgentTestStopNotes(&stored)
	if len(notes) != 1 {
		t.Fatalf("persisted Agent-stop notifications = %d, want exactly one: %+v", len(notes), stored.Agent)
	}
	note := notes[0]
	if note.Text != sess.LastText || note.Machine != sess.MachineID || note.Session != sess.SessionID {
		t.Fatalf("persisted Agent-stop notification lost its content: %+v", note)
	}
	if stored.Handling == nil || stored.Handling.State == HandlingLooking {
		t.Fatalf("deferred Agent-stop wake joined the looking conversations at full capacity: %+v", stored.Handling)
	}
}

func wakeSlotsAgentTestRelease(t *testing.T, h *inboxHub, busy *InboxItem) {
	t.Helper()
	h.Service.inbox.Hold()
	busy.SetHandling(HandlingWaiting, "", time.Now().UTC())
	h.Service.inbox.Release()
	if failed := h.Service.saveInbox(context.Background(), []*InboxItem{busy}); failed[busy.ID] {
		t.Fatal("the released conversation was not persisted")
	}
}

func wakeSlotsAgentTestAssertAdmitted(t *testing.T, h *inboxHub, it *InboxItem, sess proto.Session) {
	t.Helper()
	toldConv(t, h, sess.LastText)
	if got := wakeSlotsAgentTestDeliveries(h, sess.LastText); got != 1 {
		t.Fatalf("deferred Agent-stop notification was delivered %d times after admission, want once", got)
	}
	stored := wakeSlotsAgentTestStoredItem(t, h, it.ID)
	if stored.Handling == nil || stored.Handling.State != HandlingLooking {
		t.Fatalf("admitted Agent-stop wake did not return the item to looking: %+v", stored.Handling)
	}
	if got := len(wakeSlotsAgentTestStopEntries(&stored)); got != 1 {
		t.Fatalf("admission duplicated the persisted Agent-stop entry: %d entries", got)
	}
}

func TestWakeSlotsAgentTestAgentStopDefersAtCapacityAndNextPassAdmits(t *testing.T) {
	ctx := context.Background()
	h, it, sess := newInboxAgentStoppedHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Concurrency = 1 })
	busy := wakeSlotsAgentTestBusy(t, h)

	if !h.Service.recordInboxAgentStops(ctx, sess) {
		t.Fatal("the Agent stop was not saved")
	}
	h.Service.handPass(ctx) // the same capacity-full pass must leave the wake deferred
	wakeSlotsAgentTestAssertDeferred(t, h, it, sess)

	// A repeated observation of the same stopped turn is idempotent even while its wake is waiting for capacity.
	if !h.Service.recordInboxAgentStops(ctx, sess) {
		t.Fatal("the duplicate Agent stop was not handled")
	}
	h.Service.handPass(ctx)
	wakeSlotsAgentTestAssertDeferred(t, h, it, sess)

	wakeSlotsAgentTestRelease(t, h, busy)
	h.Service.handPass(ctx)
	wakeSlotsAgentTestAssertAdmitted(t, h, it, sess)

	before := wakeSlotsAgentTestDeliveries(h, sess.LastText)
	if !h.Service.recordInboxAgentStops(ctx, sess) {
		t.Fatal("the post-admission duplicate Agent stop was not handled")
	}
	h.Service.deliverPending(ctx)
	if got := wakeSlotsAgentTestDeliveries(h, sess.LastText); got != before {
		t.Fatalf("the admitted stop was delivered again by a duplicate observation: %d sends, want %d", got, before)
	}
}

func TestWakeSlotsAgentTestAgentStopDeferredSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	h, it, sess := newInboxAgentStoppedHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Concurrency = 1 })
	busy := wakeSlotsAgentTestBusy(t, h)

	if !h.Service.recordInboxAgentStops(ctx, sess) {
		t.Fatal("the Agent stop was not saved")
	}
	h.Service.handPass(ctx)
	wakeSlotsAgentTestAssertDeferred(t, h, it, sess)

	// Restart with the same hub and durable inbox rows, but no in-memory inbox state or capacity counter.
	restartedService := New(Options{Hub: h.f, Store: func() Store { return h.st }, Logf: testLogf(t)})
	restarted := &inboxHub{Service: restartedService, f: h.f, in: h.in, st: h.st}
	h.in.svc = restartedService
	if err := restarted.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	restarted.Service.inbox.Hold()
	reloadedItem := restarted.Service.inbox.look().Items()[it.ID]
	reloadedBusy := restarted.Service.inbox.look().Items()[busy.ID]
	restarted.Service.inbox.Release()
	if reloadedItem == nil || reloadedBusy == nil {
		t.Fatalf("restart lost the deferred item or the busy conversation: item %p, busy %p", reloadedItem, reloadedBusy)
	}
	if reloadedBusy.Handling == nil || reloadedBusy.Handling.State != HandlingLooking {
		t.Fatalf("restart lost the busy conversation's looking state: %+v", reloadedBusy.Handling)
	}
	wakeSlotsAgentTestAssertDeferred(t, restarted, reloadedItem, sess)

	// The reloaded busy conversation still consumes the persisted slot, so another pass cannot admit the stop yet.
	restarted.Service.handPass(ctx)
	wakeSlotsAgentTestAssertDeferred(t, restarted, reloadedItem, sess)

	wakeSlotsAgentTestRelease(t, restarted, reloadedBusy)
	restarted.Service.handPass(ctx)
	wakeSlotsAgentTestAssertAdmitted(t, restarted, reloadedItem, sess)
}
