package agentdelivery_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestConfirmRelayTranscriptPaginationBoundaries(t *testing.T) {
	triedAt := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	item := func(seq int, text string) proto.Item {
		return proto.Item{Seq: seq, Role: "user", Kind: proto.KindText, TS: triedAt, Text: text}
	}
	older := item(10, "relay")
	older.TS = triedAt.Add(-time.Minute)
	for _, tc := range []struct {
		name      string
		items     [][]proto.Item
		maxPages  int
		more      bool
		wantFound bool
		wantErr   string
	}{
		{name: "page limit", items: [][]proto.Item{{item(30, "other")}, {item(20, "other")}}, maxPages: 2, more: true, wantErr: "truncated"},
		{name: "older page match", items: [][]proto.Item{{item(30, "other")}, {item(20, "relay")}}, maxPages: 2, more: true, wantFound: true},
		{name: "repeated cursor", items: [][]proto.Item{{item(30, "other")}, {item(30, "other")}}, maxPages: 5, more: true, wantErr: "cursor stalled"},
		{name: "cursor moves forward on last page", items: [][]proto.Item{{item(30, "other")}, {item(40, "other")}}, maxPages: 2, more: true, wantErr: "cursor stalled"},
		{name: "empty page with more history", items: [][]proto.Item{{item(30, "other")}, nil}, maxPages: 5, more: true, wantErr: "empty page with has_more"},
		{name: "past attempt time", items: [][]proto.Item{{older}}, maxPages: 1, more: true},
		{name: "start of transcript", items: [][]proto.Item{{item(1, "other")}}, maxPages: 1, more: true},
		{name: "no more history", items: [][]proto.Item{{item(30, "other")}}, maxPages: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, before int
			found, err := agentdelivery.ConfirmRelayTranscript(
				t.Context(), "", "relay-id", "", "relay", "relay", "", "",
				triedAt, 30*time.Second, false, false, false, tc.maxPages,
				func(_ context.Context, page, beforeSeq int) ([]proto.Item, bool, error) {
					if page != calls || page >= len(tc.items) || beforeSeq != before {
						t.Fatalf("unexpected call %d with cursor %d (want call %d, cursor %d)", page, beforeSeq, calls, before)
					}
					calls++
					items := tc.items[page]
					if len(items) > 0 {
						before = items[0].Seq
					}
					return items, tc.more, nil
				},
			)
			switch {
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			}
			if found != tc.wantFound || calls != len(tc.items) {
				t.Fatalf("found = %v after %d reads, want %v after %d reads", found, calls, tc.wantFound, len(tc.items))
			}
		})
	}
}

func TestConfirmRelayTranscriptStopsPagingWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	triedAt := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	found, err := agentdelivery.ConfirmRelayTranscript(
		ctx, "", "relay-id", "", "relay", "relay", "", "",
		triedAt, 30*time.Second, false, false, false, 5,
		func(_ context.Context, page, _ int) ([]proto.Item, bool, error) {
			if page != 0 {
				t.Fatal("fetched another page after cancellation")
			}
			cancel()
			return []proto.Item{{Seq: 30, TS: triedAt}}, true, nil
		},
	)
	if found || !errors.Is(err, context.Canceled) {
		t.Fatalf("found = %v, error = %v, want context.Canceled", found, err)
	}
}
