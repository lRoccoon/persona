package views

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type starHost struct{ onStore }

func (starHost) PendingInteractionsForSession(string, string) []proto.Interaction { return nil }
func (starHost) OpenTaskPlansForSession(context.Context, string) []time.Time      { return nil }

func (starHost) LoadHighlightItemMeta(context.Context, string, string, string, []proto.UserInputPosition, []saved.Star) map[string]db.ConversationItemSummary {
	return map[string]db.ConversationItemSummary{
		"segment:two:line1#0": {Seq: 1, SourceFingerprint: "segment:two:abcdef0123456789abcdef0123456789"},
		"segment:two:line2#0": {Seq: 2, SourceFingerprint: "segment:two:abcdef0123456789abcdef0123456789"},
	}
}

func TestPositionalStarsStayInTheOverlayForFingerprintChecks(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	c := New(starHost{onStore{fakeHub: newFakeHub(), store: store}})
	star := func(id, fingerprint string, seq int) saved.Star {
		return saved.Star{StarInput: saved.StarInput{
			StarSource: saved.StarSource{Machine: "server", Session: "chat", Item: id, SourceFingerprint: fingerprint},
			Seq:        seq,
		}}
	}
	stars := []saved.Star{
		star("segment:two:line1#0", "segment:two:abcdef0123456789abcdef0123456789", 1),
		star("segment:two:line2#0", "segment:two:00000000000000000000000000000000", 2),
		star("segment:two:line3#0", "", 3),
		star("segment:two:stable", "", 0),
	}
	if err := store.PutSetting(ctx, saved.StarredKey, map[string][]saved.Star{"stars": stars}); err != nil {
		t.Fatal(err)
	}
	req := json.RawMessage(`{"session_id":"chat","user_inputs":true,"highlights":true}`)
	params, ok := ParseHighlightRequest(req)
	if !ok {
		t.Fatal("expected a highlight request")
	}
	var forwarded struct {
		Stars []string `json:"starred_item_ids"`
	}
	if err := json.Unmarshal(c.PrepareHighlightParams(ctx, "server", params, req), &forwarded); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(forwarded.Stars, []string{"segment:two:stable"}) {
		t.Fatalf("forwarded %q, want only the stable ID", forwarded.Stars)
	}

	index := json.RawMessage(`{"total":3,"inputs":[
		{"id":"segment:two:line1#0","seq":1},
		{"id":"segment:two:line2#0","seq":2},
		{"id":"segment:two:line3#0","seq":3}
	]}`)
	raw := c.OverlayTimelineHighlights(ctx, "server", "chat", index)
	var got proto.UserInputIndex
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Inputs) != 3 || !slices.Equal(got.Inputs[0].Marks, []string{proto.MarkStarred}) ||
		len(got.Inputs[1].Marks) != 0 || len(got.Inputs[2].Marks) != 0 {
		t.Fatalf("only the matching fingerprint should mark a turn, got %s", raw)
	}
}
