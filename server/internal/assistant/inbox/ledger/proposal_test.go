package ledger

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func processedItem() *item {
	return &item{ID: "a", Source: "chat", Kind: "dm", Title: "Example", Last: "1", Tier: record.TierAction,
		Connector: &assistantwire.InboxConnector{Thread: "t"}, Handling: &assistantwire.InboxHandling{State: record.HandlingLooking},
		Agent: &record.InboxAgent{MachineID: "m", SessionID: "s", Of: "1", State: record.AgentRunning, ProcessingTurn: "turn"}}
}

func view(t *testing.T, b *Book, id, session string) *Viewed {
	t.Helper()
	v, _, err := b.ViewFor(id, session, false)
	if err != nil || v == nil {
		t.Fatalf("conversation %q finds no item: %v", session, err)
	}
	return v
}

func reply(text string) Proposal {
	return NewProposal("turn", "What happened", "", "", nil).WithSuggestion(&record.InboxSuggestion{Kind: record.SuggestReply, Text: text}, "", "Suggested", ReplyRules{}, nil)
}

// A reply becomes the item's suggestion, and its turn ends; the same one handed in again keeps its card.
func TestTakeSuggestion(t *testing.T) {
	it := processedItem()
	b, _, st := loaded(t, it)
	done, err := view(t, b, "", "s").Take(t.Context(), reply("Yes"), time.Now())
	if err != nil || done.Offered() == nil || done.Version() != 1 {
		t.Fatalf("not taken: %+v, %v", done, err)
	}
	if row := st.row(t, "a"); row.Suggestion == nil || row.Suggestion.Text != "Yes" || row.Handling.State != record.HandlingDone || row.Recap != "What happened" {
		t.Fatalf("stored %+v", row)
	}
	done, err = view(t, b, "", "s").Take(t.Context(), reply("Yes"), time.Now())
	if err != nil || done.Offered() != nil || done.Version() != 1 {
		t.Fatalf("the same reply is a new card: %+v, %v", done, err)
	}
}

// What was judged against an item that changed since is not taken.
func TestTakeNeedsTheItemThatWasJudged(t *testing.T) {
	for name, move := range map[string]func(*Book, *item){
		"new message":    func(_ *Book, it *item) { it.Last, it.Context = "2", "More" },
		"another turn":   func(_ *Book, it *item) { it.Agent.ProcessingTurn = "other" },
		"filed":          func(_ *Book, it *item) { it.Done(time.Now(), "user") },
		"gone":           func(b *Book, it *item) { delete(b.items, it.ID) },
		"outside review": func(_ *Book, it *item) { it.ExternalReview = &assistantwire.InboxExternalReview{SessionID: "r"} },
	} {
		t.Run(name, func(t *testing.T) {
			it := processedItem()
			b, _, st := loaded(t, it)
			v := view(t, b, "", "s")
			b.change(func() { move(b, it) })
			if _, err := v.Take(t.Context(), reply("Yes"), time.Now()); !errors.Is(err, ErrViewMoved) || it.Suggestion != nil || st.has("a") {
				t.Fatalf("taken: %v, %+v", err, it.Suggestion)
			}
		})
	}
}

// A suggestion that cannot be stored is not on the item, and can be handed in again.
func TestTakeIsUndoneWithoutItsSave(t *testing.T) {
	it := processedItem()
	b, _, st := loaded(t, it)
	st.put = func(context.Context, string, []byte) error { return errDown }
	if _, err := view(t, b, "", "s").Take(t.Context(), reply("Yes"), time.Now()); !errors.Is(err, ErrNotPersisted) || it.Suggestion != nil || it.Handling.State != record.HandlingLooking {
		t.Fatalf("kept: %v, %+v", err, it.Suggestion)
	}
	st.put = nil
	if done, err := view(t, b, "", "s").Take(t.Context(), reply("Yes"), time.Now()); err != nil || done.Version() != 1 {
		t.Fatalf("not taken again: %v", err)
	}
}

// Only the item's own conversation and those it was handed to can answer it; a refusal is not final while the item's
// Agent is being started.
func TestViewForItsConversations(t *testing.T) {
	it := processedItem()
	it.Handoffs = []assistantwire.InboxHandoff{{MachineID: "m2", SessionID: "h", PendingSuggestion: true}}
	b, _, _ := loaded(t, it)
	if v := view(t, b, "a", "s"); v.From() != nil {
		t.Fatalf("its own conversation is %+v", v.From())
	}
	if v := view(t, b, "a", "h"); v.From() == nil || v.From().MachineID != "m2" {
		t.Fatalf("handed to %+v", v.From())
	}
	if v, waiting, err := b.ViewFor("a", "stranger", false); v != nil || waiting || err == nil {
		t.Fatalf("a stranger may answer: %v, %v", waiting, err)
	}
	if v, waiting, err := b.ViewFor("", "stranger", false); v != nil || waiting || err != nil {
		t.Fatalf("a stranger processes an item: %v, %v", waiting, err)
	}
	b.change(func() { it.Agent.SessionID = "" })
	for _, id := range []string{"a", ""} {
		if _, waiting, _ := b.ViewFor(id, "stranger", false); !waiting {
			t.Fatalf("refused for good while the conversation starts (item %q)", id)
		}
	}
	if _, waiting, _ := b.ViewFor("a", "h", false); !waiting {
		t.Fatal("the hand-off is final while the conversation starts")
	}
}

// A conclusion that nothing is left files the item; from a conversation it was handed to, its own one is told to stop.
func TestTakeConclusionFiles(t *testing.T) {
	for _, session := range []string{"s", "h"} {
		it := processedItem()
		it.Handoffs = []assistantwire.InboxHandoff{{MachineID: "m2", SessionID: "h"}}
		b, _, _ := loaded(t, it)
		p := NewProposal("turn", "", "", "", nil).WithSuggestion(&record.InboxSuggestion{Kind: record.SuggestConclusion, Text: "Settled"}, "done", "", ReplyRules{}, nil)
		done, err := view(t, b, "a", session).Take(t.Context(), p, time.Now())
		if err != nil || it.Open() || it.DoneBy != record.DoneByManager || it.Suggestion != nil || done.Stops() != (session == "h") {
			t.Fatalf("%s: err %v, open %v, by %q, stops %v", session, err, it.Open(), it.DoneBy, done.Stops())
		}
	}
}

// A conversation that drafts a reply is recorded only on an item that still needs one.
func TestDraftAgentStarted(t *testing.T) {
	h := assistantwire.InboxHandoff{MachineID: "m2", SessionID: "d", PendingSuggestion: true}
	e := record.InboxChainEntry{Kind: record.ChainHandling, Text: "Drafting"}
	for name, tc := range map[string]struct {
		move func(*item)
		want error
	}{
		"open":   {func(*item) {}, nil},
		"filed":  {func(it *item) { it.Done(time.Now(), "user") }, record.ErrItemDone},
		"hidden": {func(it *item) { it.VisibilityExcluded = true }, record.ErrCannotReply},
	} {
		t.Run(name, func(t *testing.T) {
			it := processedItem()
			b, _, _ := loaded(t, it)
			b.change(func() { tc.move(it) })
			_, err := b.DraftAgentStarted(t.Context(), "a", nil, true, h, e)
			if recorded := slices.ContainsFunc(it.Handoffs, func(h assistantwire.InboxHandoff) bool { return h.SessionID == "d" }); !errors.Is(err, tc.want) || recorded != (tc.want == nil) {
				t.Fatalf("recorded %v, %v", recorded, err)
			}
		})
	}
	b, _, _ := loaded(t)
	if _, err := b.DraftAgentStarted(t.Context(), "a", nil, true, h, e); !errors.Is(err, ErrNoItem) {
		t.Fatalf("no item: %v", err)
	}
}
