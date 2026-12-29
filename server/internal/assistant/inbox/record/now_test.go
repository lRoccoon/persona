package record

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview/inboxviewtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The words of the item's states that only the root still names; the tests below are the root's, moved unchanged.
const (
	DoneByMuted     = "muted"
	NowCheckDue     = "check_due"
	NowConfirmAgent = "confirm_agent"
	NowConfirmReply = "confirm_reply"
	NowDecide       = "decide"
	NowDoneMuted    = "done_muted"
	NowDoneRead     = "done_read"
	NowDoneReplied  = "done_replied"
	NowDoneUser     = "done_user"
	NowFYI          = "fyi"
	NowFailed       = "failed"
	NowFollowUpAsk  = "follow_up_ask"
	NowLooking      = "looking"
	NowNeedsYou     = "needs_you"
	NowQueued       = "queued"
	NowWaiting      = "waiting"
	StatusAction    = "action"
	StatusFYI       = "fyi"
)

// The manager and the apps share this table: the manager computes the key and section, the apps put the key in words.
func TestInboxNowContract(t *testing.T) {
	for _, tc := range inboxviewtest.ReadNowContract[InboxItem](t) {
		t.Run(tc.Name, func(t *testing.T) {
			it := tc.Input.Item
			// The fixture's now is what an app receives, never an input to the manager's computation.
			it.Now, it.Status = "", ""
			if got := it.NowKey(); got != tc.Expected.Now {
				t.Fatalf("nowKey = %q, want %q", got, tc.Expected.Now)
			}
			if got := it.Section(); got != tc.Expected.Section {
				t.Fatalf("status = %q, want %q", got, tc.Expected.Section)
			}
			listed := it.Listed()
			if listed.Now != tc.Expected.Now {
				t.Fatalf("listed now = %q, want %q", listed.Now, tc.Expected.Now)
			}
			if listed.Status != tc.Expected.Section {
				t.Fatalf("listed status = %q, want %q", listed.Status, tc.Expected.Section)
			}
		})
	}
}

// Combinations the individual shared cases do not all cover: the first state in compose wins.
func TestInboxNowPrecedence(t *testing.T) {
	tests := []struct {
		name        string
		item        InboxItem
		wantNow     string
		wantSection string
	}{
		{
			name: "suggestion before failed",
			item: InboxItem{Tier: TierAction,
				Suggestion: &InboxSuggestion{Kind: SuggestReply},
				Handling:   &assistantwire.InboxHandling{State: HandlingFailed, Error: "timed out"}},
			wantNow: NowConfirmReply, wantSection: StatusAction,
		},
		{
			name: "folded before suggestion and handling",
			item: InboxItem{Tier: TierNoise,
				Suggestion: &InboxSuggestion{Kind: SuggestAgent},
				Handling:   &assistantwire.InboxHandling{State: HandlingLooking}},
			wantNow: NowFolded, wantSection: StatusNoise,
		},
		{
			name: "urgent looking keeps its words and changes section",
			item: InboxItem{Tier: TierAction, Urgent: true,
				Agent:    &InboxAgent{State: AgentRunning, SessionID: "s1"},
				Handling: &assistantwire.InboxHandling{State: HandlingLooking, SessionID: "s1"}},
			wantNow: NowLooking, wantSection: StatusAction,
		},
		{
			name: "follow up ask before check due",
			item: InboxItem{Tier: TierAction,
				Handling: &assistantwire.InboxHandling{State: HandlingDone},
				Follow:   &assistantwire.InboxFollow{Checks: FollowUpAskChecks, Due: true}},
			wantNow: NowFollowUpAsk, wantSection: StatusAction,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.item.NowKey(); got != tc.wantNow {
				t.Fatalf("nowKey = %q, want %q", got, tc.wantNow)
			}
			if got := tc.item.Section(); got != tc.wantSection {
				t.Fatalf("status = %q, want %q", got, tc.wantSection)
			}
		})
	}
}

// CheckAt is data for the apps, not a clock read here. Listed-only fields and urgency do not replace the item's key.
func TestInboxNowIgnoresClockAndListedFields(t *testing.T) {
	it := &InboxItem{Tier: TierAction, Handling: &assistantwire.InboxHandling{State: HandlingWaiting}}
	tests := []struct {
		name       string
		at         time.Time
		urgent     bool
		listedNow  string
		listedTier string
	}{
		{name: "past check time", at: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), listedNow: NowFailed, listedTier: StatusNoise},
		{name: "future check time and urgent", at: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), urgent: true, listedNow: NowDoneUser, listedTier: StatusFYI},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			at := tc.at
			it.StartedAt, it.UpdatedAt = at.Add(-time.Hour), at
			it.Follow = &assistantwire.InboxFollow{CheckAt: &at}
			it.Urgent, it.Now, it.Status = tc.urgent, tc.listedNow, tc.listedTier
			if got := it.NowKey(); got != NowWaiting {
				t.Fatalf("nowKey = %q, want %q", got, NowWaiting)
			}
		})
	}
}

func TestInboxNowLegacyDraft(t *testing.T) {
	it := &InboxItem{Tier: TierAction, Agent: &InboxAgent{State: AgentDrafted, Draft: "Friday works."}}
	if got := it.NowKey(); got != NowConfirmReply {
		t.Fatalf("nowKey = %q, want %q", got, NowConfirmReply)
	}
}

// A conclusion follows status(): it is not an action suggestion and does not show queued or processing work.
func TestInboxNowConclusionUsesLaterRules(t *testing.T) {
	tests := []struct {
		name        string
		item        InboxItem
		wantNow     string
		wantSection string
	}{
		{
			name: "handback conclusion is still a conclusion",
			item: InboxItem{Tier: TierAction,
				Suggestion: &InboxSuggestion{Kind: SuggestConclusion, Handback: true},
				Handling:   &assistantwire.InboxHandling{State: HandlingLooking}},
			wantNow: NowNeedsYou, wantSection: StatusAction,
		},
		{
			name: "conclusion on fyi does not surface failed handling",
			item: InboxItem{Tier: TierFYI,
				Suggestion: &InboxSuggestion{Kind: SuggestConclusion},
				Handling:   &assistantwire.InboxHandling{State: HandlingFailed}},
			wantNow: NowFYI, wantSection: StatusFYI,
		},
		{
			name: "follow up still applies",
			item: InboxItem{Tier: TierAction,
				Suggestion: &InboxSuggestion{Kind: SuggestConclusion},
				Handling:   &assistantwire.InboxHandling{State: HandlingLooking},
				Follow:     &assistantwire.InboxFollow{Checks: FollowUpAskChecks, Due: true}},
			wantNow: NowFollowUpAsk, wantSection: StatusAction,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.item.NowKey(); got != tc.wantNow {
				t.Fatalf("nowKey = %q, want %q", got, tc.wantNow)
			}
			if got := tc.item.Section(); got != tc.wantSection {
				t.Fatalf("status = %q, want %q", got, tc.wantSection)
			}
		})
	}
}

func TestInboxNowUnknownDoneByUsesAppFallback(t *testing.T) {
	doneAt := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	for _, doneBy := range []string{"", "from_a_newer_manager"} {
		it := &InboxItem{Tier: TierAction, DoneAt: &doneAt, DoneBy: doneBy}
		if got := it.NowKey(); got != "" {
			t.Fatalf("done_by %q: nowKey = %q, want an empty app-fallback key", doneBy, got)
		}
		if got := it.Section(); got != "" {
			t.Fatalf("done_by %q: status = %q, want done", doneBy, got)
		}
	}
}

// NowKey against the shared table (spec/fixtures/inbox/now.json, docs/assistant/inbox.md
// "Following up"): every case, the list's copy, combinations of several states, and that the key is from the item
// alone (no clock).

// Every case in the shared table: the key, the section, and the list's copy of the item.
func TestNowKeySharedCases(t *testing.T) {
	cases := inboxviewtest.ReadNowContract[InboxItem](t)
	if len(cases) != 24 {
		t.Fatalf("the shared table has %d cases, want 24", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			it := c.Input.Item
			if got := it.NowKey(); got != c.Expected.Now {
				t.Fatalf("nowKey = %q, want %q", got, c.Expected.Now)
			}
			if got := it.Section(); got != c.Expected.Section {
				t.Fatalf("status = %q, want %q", got, c.Expected.Section)
			}
			if got := it.Listed().Now; got != c.Expected.Now {
				t.Fatalf("listed now = %q, want %q", got, c.Expected.Now)
			}
		})
	}
}

// nowItem is an open item with nothing prepared, for building combinations.
func nowItem() *InboxItem {
	at := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	return &InboxItem{ID: "i", Source: "chat", Kind: KindGroup, Title: "T", Tier: TierAction,
		StartedAt: at, UpdatedAt: at, Last: "1"}
}

// States that hold together: the earlier one in the table's order wins.
func TestNowKeyCombinations(t *testing.T) {
	past := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC) // long before any test run
	replied := &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "ok", At: past}
	agentAsk := &InboxSuggestion{Version: 1, Kind: SuggestAgent, Text: "do it", At: past}
	handback := &InboxSuggestion{Version: 1, Kind: SuggestAgent, Text: "do it", Handback: true, At: past}
	conclusion := &InboxSuggestion{Version: 1, Kind: SuggestConclusion, Text: "seen", At: past}
	doneAt := past.Add(time.Hour)

	tests := []struct {
		name string
		item func() *InboxItem
		want string
	}{
		{"suggestion over a failed handling", func() *InboxItem {
			it := nowItem()
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingFailed, Error: "boom"}
			it.Suggestion = replied
			return it
		}, NowConfirmReply},
		{"agent suggestion handed back", func() *InboxItem {
			it := nowItem()
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingDone}
			it.Suggestion = handback
			return it
		}, NowDecide},
		{"folded keeps folded over a suggestion", func() *InboxItem {
			it := nowItem()
			it.Tier = TierNoise
			it.Suggestion = replied
			return it
		}, NowFolded},
		{"folded keeps folded over an agent looking", func() *InboxItem {
			it := nowItem()
			it.Tier = TierNoise
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingLooking}
			return it
		}, NowFolded},
		{"done keeps done over everything", func() *InboxItem {
			it := nowItem()
			it.DoneAt, it.DoneBy = &doneAt, "user"
			it.Tier = TierNoise
			it.Suggestion = replied
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingLooking}
			return it
		}, NowDoneUser},
		{"a conclusion suggestion is not one of the suggestion keys", func() *InboxItem {
			it := nowItem()
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingDone}
			it.Suggestion = conclusion
			return it
		}, NowNeedsYou},
		{"a conclusion suggestion on an fyi item", func() *InboxItem {
			it := nowItem()
			it.Tier = TierFYI
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingDone}
			it.Suggestion = conclusion
			return it
		}, NowFYI},
		{"an agent suggestion on an fyi item waits for the user", func() *InboxItem {
			it := nowItem()
			it.Tier = TierFYI
			it.Suggestion = agentAsk
			return it
		}, NowConfirmAgent},
		{"queued without a session", func() *InboxItem {
			it := nowItem()
			it.Agent = &InboxAgent{State: AgentQueued}
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingLooking}
			return it
		}, NowQueued},
		{"queued with a session is the processing state", func() *InboxItem {
			it := nowItem()
			it.Agent = &InboxAgent{State: AgentQueued, SessionID: "s1"}
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingLooking}
			return it
		}, NowLooking},
		{"a running agent record is the processing state", func() *InboxItem {
			it := nowItem()
			it.Agent = &InboxAgent{State: AgentRunning, SessionID: "s1"}
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingLooking}
			return it
		}, NowLooking},
		{"three checks while it waits is still waiting", func() *InboxItem {
			it := nowItem()
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingWaiting}
			it.Follow = &assistantwire.InboxFollow{Who: "Alex", Checks: 3, Due: true}
			return it
		}, NowWaiting},
		{"three checks, nothing prepared", func() *InboxItem {
			it := nowItem()
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingDone}
			it.Follow = &assistantwire.InboxFollow{Checks: 3, Due: true}
			return it
		}, NowFollowUpAsk},
		{"two checks and due", func() *InboxItem {
			it := nowItem()
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingDone}
			it.Follow = &assistantwire.InboxFollow{Checks: 2, Due: true}
			return it
		}, NowCheckDue},
		{"nothing prepared, no tier", func() *InboxItem {
			it := nowItem()
			it.Tier = ""
			return it
		}, NowNeedsYou},
		{"urgent while waiting stays waiting", func() *InboxItem {
			it := nowItem()
			it.Urgent = true
			it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingWaiting}
			it.Follow = &assistantwire.InboxFollow{Who: "Alex"}
			return it
		}, NowWaiting},
		{"an old draft is a reply suggestion", func() *InboxItem {
			it := nowItem()
			it.Agent = &InboxAgent{State: AgentDrafted, Draft: "Friday works.", MachineID: "m1", SessionID: "s1"}
			return it
		}, NowConfirmReply},
		{"muted: the newest done entry says muted", func() *InboxItem {
			it := nowItem()
			it.DoneAt, it.DoneBy = &doneAt, "read"
			it.Chain = []InboxChainEntry{
				{ID: "c1", At: past, Kind: ChainDone, By: DoneByMuted},
				{ID: "c2", At: doneAt, Kind: ChainReceived, Text: "later news"},
			}
			return it
		}, NowDoneMuted},
		{"an older muted done entry under a newer one is read", func() *InboxItem {
			it := nowItem()
			it.DoneAt, it.DoneBy = &doneAt, "read"
			it.Chain = []InboxChainEntry{
				{ID: "c1", At: past, Kind: ChainDone, By: DoneByMuted},
				{ID: "c2", At: doneAt, Kind: ChainDone, By: "read"},
			}
			return it
		}, NowDoneRead},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.item().NowKey(); got != tc.want {
				t.Fatalf("nowKey = %q, want %q", got, tc.want)
			}
		})
	}
}

// The key is from the item alone: a check time long past, due false and fewer than three checks is not a due look, and
// the same item gives the same key whenever it is asked.
func TestNowKeyNeedsNoClock(t *testing.T) {
	it := nowItem()
	it.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingDone}
	it.Follow = &assistantwire.InboxFollow{Who: "Alex", Next: "ask", CheckAt: ptrTime(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)), Checks: 2}
	first := it.NowKey()
	if first != NowNeedsYou {
		t.Fatalf("a past check_at without due gave %q, want %q", first, NowNeedsYou)
	}
	if second := it.NowKey(); second != first {
		t.Fatalf("nowKey changed from %q to %q", first, second)
	}
	// Asking does not change the item.
	before, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	_ = it.NowKey()
	_ = it.Listed()
	after, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("nowKey changed the item: %s / %s", before, after)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

// A muted filing is an earlier filing once the item was undone and filed again: a reply and a superseded filing
// write no done chain entry, so the newest done entry is still the mute's and must not name this filing.
func TestNowKeyStaleMutedEntryDoesNotNameALaterFiling(t *testing.T) {
	past := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	doneAt := past.Add(2 * time.Hour)
	muted := InboxChainEntry{ID: "c1", At: past, Kind: ChainDone, Text: "Muted, done", By: DoneByMuted}
	for _, doneBy := range []string{"replied", "superseded"} {
		t.Run(doneBy, func(t *testing.T) {
			it := nowItem()
			it.DoneAt, it.DoneBy = &doneAt, doneBy
			it.Chain = []InboxChainEntry{muted, {ID: "c2", At: doneAt, Kind: ChainSelfReplied, Text: "replied at the source"}}
			want := map[string]string{"replied": NowDoneReplied, "superseded": NowDoneSuperseded}[doneBy]
			if got := it.NowKey(); got != want {
				t.Fatalf("done_by %q: nowKey = %q, want %q", doneBy, got, want)
			}
		})
	}
}
