package ledger

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func chatWithReply() *item {
	return &item{ID: "a", Source: "chat", Kind: "dm", Title: "Example", Last: "1", Tier: record.TierAction, SuggestSeq: 1,
		Connector:  &assistantwire.InboxConnector{Thread: "t", CanReply: true},
		Suggestion: &record.InboxSuggestion{Version: 1, Kind: record.SuggestReply, Text: "A draft"}}
}

// confirm confirms the item's card with the user's own words, up to where the reply may be sent.
func confirm(t *testing.T, b *Book, version int, words, client string) (*Confirmation, error) {
	t.Helper()
	c, _, err := b.ConfirmReply(t.Context(), "a", NewResponse(version, &words, ReplyRules{}), NewReplyRequest(client, nil, "", ""))
	if err == nil && (c == nil || c.Attempt() == nil || !c.Attempt().Sending()) {
		t.Fatalf("version %d is not stored as sending: %+v", version, c)
	}
	return c, err
}

func inDoubt(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == assistantwire.CodeAssistantInDoubt
}

// Words that may have gone out already are not sent again: neither from their own card, also when the item moved on
// since, nor when the user writes them on a later one.
func TestUncertainReplyIsNotSentAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		version int
		words   string
		move    func(*item)
		sent    bool
	}{
		"the same card":                      {1, "Yes", func(*item) {}, false},
		"the same card, after a new message": {1, "Yes", func(it *item) { it.Last = "2" }, false},
		"a later card":                       {2, "Yes", laterCard, false},
		"other words on a later card":        {2, "No", laterCard, true},
	} {
		t.Run(name, func(t *testing.T) {
			it := chatWithReply()
			b, _, _ := loaded(t, it)
			c, err := confirm(t, b, 1, "Yes", "first")
			if err != nil {
				t.Fatal(err)
			}
			c.Settle(t.Context(), NewReplyOutcome(record.SuggestionUnknown, assistantwire.CodeAssistantInDoubt, false, 0), time.Now(), time.UTC)
			b.change(func() { tc.move(it) })
			_, err = confirm(t, b, tc.version, tc.words, "second")
			if tc.sent && err != nil || !tc.sent && !inDoubt(err) {
				t.Fatalf("sent again: want %v, got %v", tc.sent, err)
			}
		})
	}
}

func laterCard(it *item) {
	g := record.CopySuggestion(it.Suggestion)
	g.Version, g.Text = 2, "Another draft"
	it.Suggestion, it.SuggestSeq = g, 2
}

// The save of the reservation may wait behind another write. What changed meanwhile stops the reply.
func TestReservedReplyIsCheckedOnceMore(t *testing.T) {
	hidden := &assistantwire.InboxVisibilityConfig{Sources: []string{"chat"}, DirectChats: true}
	for name, tc := range map[string]struct {
		move func(*Book, *item)
		now  ReplyRules
		want error
	}{
		"nothing changed":    {func(*Book, *item) {}, ReplyRules{}, nil},
		"filed":              {func(_ *Book, it *item) { it.Done(time.Now(), "user") }, ReplyRules{}, record.ErrSuggestionStale},
		"gone":               {func(b *Book, it *item) { delete(b.items, it.ID) }, ReplyRules{}, record.ErrSuggestionStale},
		"a new card":         {func(_ *Book, it *item) { laterCard(it) }, ReplyRules{}, record.ErrSuggestionStale},
		"a new message":      {func(_ *Book, it *item) { it.Last = "2" }, ReplyRules{}, record.ErrReplyTargetChanged},
		"not to be read now": {func(*Book, *item) {}, NewReplyRules(nil, hidden), record.ErrSuggestionStale},
	} {
		t.Run(name, func(t *testing.T) {
			it := chatWithReply()
			b, _, _ := loaded(t, it)
			c, err := confirm(t, b, 1, "Yes", "first")
			if err != nil {
				t.Fatal(err)
			}
			b.change(func() { tc.move(b, it) })
			if err := c.StillAllowed(tc.now); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
