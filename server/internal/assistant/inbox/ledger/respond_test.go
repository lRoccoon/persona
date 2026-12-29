package ledger

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A confirmed conclusion is done with: with the handling switched off it files the item all the same, and a failed save
// does not bring the card back.
func TestConfirmedConclusionStaysFiledWithHandlingOff(t *testing.T) {
	it := &item{ID: "a", Source: "chat", Title: "Example", Last: "1", Tier: record.TierAction, SuggestSeq: 1,
		Suggestion: &record.InboxSuggestion{Version: 1, Kind: record.SuggestConclusion, Text: "Nothing to do"},
		Agent:      &record.InboxAgent{MachineID: "m", SessionID: "s"}, Handling: &assistantwire.InboxHandling{State: record.HandlingLooking}}
	b, _, st := loaded(t, it)
	st.put = func(context.Context, string, []byte) error { return errDown }
	a, out, err := b.Respond(t.Context(), "a", RespondConfirm, NewResponse(1, nil, ReplyRules{}), false, nil)
	if err != nil || !a.Archived() {
		t.Fatalf("archived=%v err=%v", a != nil && a.Archived(), err)
	}
	if out.DoneAt == nil || out.DoneBy != "user" || out.Suggestion != nil || out.Handling.State != record.HandlingDone {
		t.Fatalf("the conclusion did not stay: done by %q, suggestion %v, handling %+v", out.DoneBy, out.Suggestion, out.Handling)
	}
}

// A hand-off that waited while an outside review began has no say in the item any more.
func TestRecordedHandoffKeepsTheReviewItWasAskedUnder(t *testing.T) {
	to := assistantwire.SessionRef{MachineID: "m", SessionID: "s"}
	for name, tc := range map[string]struct {
		asked *uint64
		want  error
	}{"asked before the review": {new(uint64), ErrHandoffStale}, "asked now": {nil, nil}} {
		t.Run(name, func(t *testing.T) {
			b, _, _ := loaded(t, &item{ID: "a", Source: "chat", Last: "1", ExternalReviewGen: 1})
			h, err := b.RecordingHandoff("a", "op", tc.asked)
			if err != nil {
				t.Fatal(err)
			}
			out, err := h.Recorded(to, false, "Handed over", HandoffTask{}, tc.asked, false, time.Now())
			if !errors.Is(err, tc.want) || (len(h.it.Handoffs) == 1) != (tc.want == nil) {
				t.Fatalf("err %v, hand-offs %+v, listed %q", err, h.it.Handoffs, out.ID)
			}
		})
	}
}

// A hand-off that waited in the queue goes out only for the item the user saw, and never to the item's own conversation.
func TestQueuedHandoffRefusal(t *testing.T) {
	other, own := &assistantwire.SessionRef{MachineID: "m", SessionID: "other"}, &assistantwire.SessionRef{MachineID: "m", SessionID: "s"}
	for name, tc := range map[string]struct {
		to   *assistantwire.SessionRef
		move func(*Book, *item)
		want error
	}{
		"as it was":           {other, func(*Book, *item) {}, nil},
		"to its own":          {own, func(*Book, *item) {}, record.ErrCannotReply},
		"on no named machine": {&assistantwire.SessionRef{SessionID: "s"}, func(*Book, *item) {}, nil},
		"under review":        {other, func(_ *Book, it *item) { it.ExternalReview = &assistantwire.InboxExternalReview{SessionID: "r"} }, ErrHandoffStale},
		"reviewed meanwhile":  {other, func(_ *Book, it *item) { it.ExternalReviewGen++ }, ErrHandoffStale},
		"a new message":       {other, func(_ *Book, it *item) { it.Last = "2" }, record.ErrSuggestionStale},
		"merged into another": {other, func(_ *Book, it *item) { it.MergedInto = "b" }, record.ErrSuggestionStale},
		"gone":                {other, func(b *Book, it *item) { delete(b.items, it.ID) }, record.ErrSuggestionStale},
	} {
		t.Run(name, func(t *testing.T) {
			it := processedItem()
			b, _, _ := loaded(t, it)
			seen, generation := record.VersionOf(it), it.ExternalReviewGen
			b.change(func() { tc.move(b, it) })
			if err := b.QueuedHandoffRefusal(it, tc.to, &generation, seen); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
