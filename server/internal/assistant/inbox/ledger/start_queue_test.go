package ledger

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func queuedItem(id string, at time.Time) *item {
	return &item{ID: id, Source: "chat", Kind: "dm", Title: "Example " + id, Last: "1", Tier: record.TierAction, UpdatedAt: at,
		Connector: &assistantwire.InboxConnector{Thread: "t"}, Handling: &assistantwire.InboxHandling{State: record.HandlingLooking},
		Agent: &record.InboxAgent{Of: "1", State: record.AgentQueued, Attempts: 1}}
}

func noConversation(string) (assistantwire.SessionRef, bool) {
	return assistantwire.SessionRef{}, false
}

func reserve(t *testing.T, b *Book, places int) []*Reservation {
	t.Helper()
	starts, adopted := b.ReserveStarts(t.Context(), places, ReplyRules{}, noConversation, nil, time.Now())
	if len(adopted) != 0 {
		t.Fatalf("adopted %d items", len(adopted))
	}
	return starts
}

func beginStart(t *testing.T, it *item, others ...*item) (*Book, *Reservation, *rowStore) {
	t.Helper()
	b, _, st := loaded(t, append(others, it)...)
	starts := reserve(t, b, 1)
	if len(starts) != 1 || starts[0].Item() != it {
		t.Fatalf("reserved %d places", len(starts))
	}
	if m, hidden := starts[0].FirstMessage(t.Context(), ReplyRules{}, 0, true, time.Time{}); m == nil || hidden {
		t.Fatalf("no first message (hidden %v)", hidden)
	}
	return b, starts[0], st
}

func (b *Book) change(f func()) {
	b.Hold()
	defer b.Release()
	f()
}

// A place goes to the newest item, and the conversation started for it keeps the place.
func TestStartsTakeNoMoreThanThePlaces(t *testing.T) {
	now := time.Now()
	older, newer := queuedItem("older", now.Add(-time.Hour)), queuedItem("newer", now)
	b, _, _ := loaded(t, older, newer)
	starts := reserve(t, b, 1)
	if len(starts) != 1 || starts[0].Item() != newer {
		t.Fatalf("reserved %d places, not the newest item's alone", len(starts))
	}
	starts[0].Started(t.Context(), "m", "s", false, proto.ToneCardRef{})
	if starts := reserve(t, b, 1); len(starts) != 0 || older.Agent.State != record.AgentQueued {
		t.Fatalf("a later pass took %d places more", len(starts))
	}
}

// An item that has a conversation goes on in it instead of getting a second one, once that is stored.
func TestStartAdoptsTheConversationThereIs(t *testing.T) {
	it := queuedItem("a", time.Now())
	b, _, st := loaded(t, it)
	there := func(string) (assistantwire.SessionRef, bool) {
		return assistantwire.SessionRef{MachineID: "m", SessionID: "s"}, true
	}
	st.put = func(context.Context, string, []byte) error { return errDown }
	if starts, _ := b.ReserveStarts(t.Context(), 1, ReplyRules{}, there, nil, time.Now()); len(starts) != 0 || it.Agent.SessionID != "" || it.Agent.State != record.AgentQueued {
		t.Fatalf("started again, or kept an adoption that was not stored: %d, %+v", len(starts), it.Agent)
	}
	st.put = nil
	if starts, adopted := b.ReserveStarts(t.Context(), 1, ReplyRules{}, there, nil, time.Now()); len(starts) != 0 || len(adopted) != 1 || it.Agent.SessionID != "s" {
		t.Fatalf("not adopted: %d starts, %d adopted, %+v", len(starts), len(adopted), it.Agent)
	}
}

// A start that does not happen gives back its place and its attempt, and nothing that came meanwhile.
func TestRestoreGivesBackOnlyTheReservation(t *testing.T) {
	it := queuedItem("a", time.Now())
	b, r, st := beginStart(t, it)
	b.change(func() {
		it.Title = "Renamed"
		it.Agent.Pending = append(it.Agent.Pending, record.InstructedNote("meanwhile"))
	})
	r.Restore(t.Context())
	a := it.Agent
	if a.State != record.AgentQueued || a.Attempts != 1 || a.StartedAt != nil || a.ProcessingTurn != "" || it.Title != "Renamed" || len(a.Pending) != 1 || st.row(t, "a").Title != "Renamed" {
		t.Fatalf("restored %+v, title %q", a, it.Title)
	}
}

// The conversation is started only for what its first message was made from.
func TestStartIsRefusedOnceTheItemMoved(t *testing.T) {
	cfg := assistantwire.InboxAgentConfig{Enabled: true}
	hide := &assistantwire.InboxVisibilityConfig{Sources: []string{"chat"}, Chats: []string{"t"}}
	for name, tc := range map[string]struct {
		move       func(*item)
		now        assistantwire.InboxAgentConfig
		rules      ReplyRules
		ok, hidden bool
	}{
		"unchanged":            {ok: true},
		"filed":                {move: func(it *item) { it.Done(time.Now(), "user") }},
		"new content":          {move: func(it *item) { it.Last, it.Context = "2", "More" }},
		"another turn":         {move: func(it *item) { it.Agent.ProcessingTurn = "other" }},
		"another conversation": {move: func(it *item) { it.Agent.SessionID = "other" }},
		"another computer":     {now: assistantwire.InboxAgentConfig{Machine: "other"}},
		"another read profile": {now: assistantwire.InboxAgentConfig{ReadProfile: "source_only"}},
		"hidden":               {rules: NewReplyRules(nil, hide), hidden: true},
	} {
		t.Run(name, func(t *testing.T) {
			it := queuedItem("a", time.Now())
			b, r, _ := beginStart(t, it)
			if tc.move != nil {
				b.change(func() { tc.move(it) })
			}
			if ok, hidden := r.Allowed(cfg, tc.now, tc.rules); ok != tc.ok || hidden != tc.hidden {
				t.Fatalf("allowed %v, hidden %v", ok, hidden)
			}
		})
	}
}

// A failed start is tried again or given up as the caller says; one of an item filed meanwhile never comes back queued.
func TestFailedStart(t *testing.T) {
	later := time.Now().Add(time.Minute)
	again := func(int) (*time.Time, string) { return &later, "" }
	for name, tc := range map[string]struct {
		next  func(int) (*time.Time, string)
		filed bool
		state string
	}{
		"again":    {again, false, record.AgentQueued},
		"given up": {func(int) (*time.Time, string) { return nil, "It could not start" }, false, record.AgentFailed},
		"filed":    {again, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			it := queuedItem("a", time.Now())
			b, r, _ := beginStart(t, it)
			if tc.filed {
				b.change(func() { it.Done(time.Now(), "user") })
			}
			r.Failed(t.Context(), tc.next)
			a := it.Agent
			if tc.filed {
				if a != nil && (a.State == record.AgentQueued || a.RetryAfter != nil) {
					t.Fatalf("a filed item waits for a conversation: %+v", a)
				}
				return
			}
			if a.State != tc.state || a.Attempts != 2 || (a.RetryAfter != nil) != (tc.state == record.AgentQueued) || a.SessionID != "" {
				t.Fatalf("agent %+v", a)
			}
			if failed := it.Handling != nil && it.Handling.State == record.HandlingFailed; failed != (tc.state == record.AgentFailed) {
				t.Fatalf("handling %+v", it.Handling)
			}
		})
	}
}

// A started conversation is kept even when that cannot be stored, and is owed what came during the start.
func TestStartedConversationStays(t *testing.T) {
	it := queuedItem("a", time.Now())
	b, r, st := beginStart(t, it)
	b.change(func() { it.Tell(record.InstructedNote("meanwhile"), true, time.Now()) })
	st.put = func(context.Context, string, []byte) error { return errDown }
	end := r.Started(t.Context(), "m", "s", false, proto.ToneCardRef{})
	if a := it.Agent; !end.Recorded() || !end.Tell() || end.Stop() != nil || a.State != record.AgentRunning || a.SessionID != "s" || len(a.Pending) != 1 || !handledBy(it, "s") {
		t.Fatalf("started %+v: %+v", end, a)
	}
	st.put = nil
	if starts := reserve(t, b, 5); len(starts) != 0 {
		t.Fatal("a second conversation is started")
	}
}

// The conversation of an item that was filed during the start is stopped.
func TestStartOfAFiledItemIsStopped(t *testing.T) {
	it := queuedItem("a", time.Now())
	b, r, _ := beginStart(t, it)
	b.change(func() { it.Done(time.Now(), "user") })
	if end := r.Started(t.Context(), "m", "s", false, proto.ToneCardRef{}); end.Recorded() || end.Tell() || end.Stop() == nil {
		t.Fatalf("started %+v", end)
	}
}

// The first message shows a chat's filed items from the given time on, and none that may not be read.
func TestFirstMessageShowsTheChatsFiledItems(t *testing.T) {
	now := time.Now()
	chat := func(id, thread string, filed time.Time) *item {
		it := queuedItem(id, now)
		it.Connector.Thread = thread
		if !filed.IsZero() {
			it.Agent = nil
			it.Done(filed, "user")
		}
		return it
	}
	secret := chat("secret", "t", now.Add(-time.Minute))
	secret.VisibilityExcluded = true
	it := chat("a", "t", time.Time{})
	b, _, _ := loaded(t, it, chat("recent", "t", now.Add(-time.Minute)), chat("old", "t", now.Add(-3*time.Hour)), chat("other", "u", now.Add(-time.Minute)), secret)
	m, _ := reserve(t, b, 1)[0].FirstMessage(t.Context(), ReplyRules{}, 0, true, now.Add(-time.Hour))
	if m == nil || len(m.Filed()) != 1 || m.Filed()[0].ID != "recent" {
		t.Fatalf("filed items %+v", m)
	}
}

// A conversation moves to the next item of its chat, never while another open item has it, and is let go when it could
// not be told.
func TestTakeOver(t *testing.T) {
	now := time.Now()
	filed := func() *item {
		it := queuedItem("before", now.Add(-time.Hour))
		it.Agent.State, it.Agent.MachineID, it.Agent.SessionID = record.AgentRunning, "m", "s"
		it.DoneAt, it.DoneBy = &now, "user"
		return it
	}
	next := func() *item { return queuedItem("next", now) }
	same := func(a, b string) bool { return a == b }
	cfg := assistantwire.InboxAgentConfig{Enabled: true}

	it, before := next(), filed()
	b, r, _ := beginStart(t, it, before)
	var uses inboxautoagent.ChatSessionReuseTracker
	c, ok := r.Reusable(&uses, "m", same, nil, time.Hour, time.Now())
	if !ok || c.SessionID() != "s" {
		t.Fatalf("nothing to reuse: %+v", c)
	}
	if to := r.TakeOver(c, cfg, assistantwire.InboxAgentConfig{Enabled: true, Machine: "other"}, ReplyRules{}); !to.Refused() || to.From() != nil {
		t.Fatalf("taken over under other settings: %+v", to)
	}
	if to := r.TakeOver(c, cfg, cfg, ReplyRules{}); to.Refused() || to.From() != before || it.Agent.SessionID != "s" || before.Agent.SessionID != "" {
		t.Fatalf("not taken over: %+v", to)
	}
	if r.UndoTakeOver("s") || it.Agent.SessionID != "" || !it.Agent.FoundGone("s") {
		t.Fatalf("not let go: %+v", it.Agent)
	}

	it, before = next(), filed()
	b, r, _ = beginStart(t, it, before)
	c, ok = r.Reusable(&inboxautoagent.ChatSessionReuseTracker{}, "m", same, nil, time.Hour, time.Now())
	if !ok {
		t.Fatal("nothing to reuse")
	}
	other := queuedItem("other", now)
	other.Agent.State, other.Agent.MachineID, other.Agent.SessionID = record.AgentRunning, "m", "s"
	b.change(func() { b.Publish(other.ID, other) })
	if to := r.TakeOver(c, cfg, cfg, ReplyRules{}); to.Refused() || to.From() != nil || before.Agent.SessionID != "s" {
		t.Fatalf("took a conversation another open item has: %+v", to)
	}
}

func handledBy(it *item, session string) bool {
	return slices.ContainsFunc(it.Chain, func(e record.InboxChainEntry) bool {
		return e.Kind == record.ChainHandling && e.LinksTo("m", session)
	})
}
