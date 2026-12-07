package db

import (
	"testing"
	"time"
)

// The conversations' origins are read from the manager's book (settings assistant.origins, as assistant/origins.go
// writes it): the origin and the opening extension by session id, none before anything is noted (#24949).
func TestConversationOrigins(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	if got, err := d.ConversationOrigins(ctx); err != nil || len(got) != 0 {
		t.Fatalf("nothing noted: %v %v", got, err)
	}
	book := map[string]any{
		"duty": map[string]any{"machine_id": "server", "origin": "extension", "ref": "example-duty", "ext": "example-duty", "by": "start", "at": "2026-12-03T02:38:52Z"},
		"mine": map[string]any{"machine_id": "server", "origin": "user", "by": "start"},
	}
	if err := d.PutSetting(ctx, "assistant.origins", book); err != nil {
		t.Fatal(err)
	}
	got, err := d.ConversationOrigins(ctx)
	at := time.Date(2026, 12, 3, 2, 38, 52, 0, time.UTC)
	if err != nil || got["duty"] != (ConversationOrigin{MachineID: "server", Origin: "extension", Ext: "example-duty", At: at}) ||
		got["mine"] != (ConversationOrigin{MachineID: "server", Origin: "user"}) {
		t.Fatalf("the book: %+v %v", got, err)
	}
	titles := map[string]any{"mine": map[string]any{"machine_id": "server", "title": "Find a flat", "by": "model"}, "none": map[string]any{"machine_id": "server", "by": "model"}}
	if err := d.PutSetting(ctx, "assistant.titles", titles); err != nil {
		t.Fatal(err)
	}
	if got, err := d.ConversationTitles(ctx); err != nil || len(got) != 1 || got["mine"] != "Find a flat" {
		t.Fatalf("the titles: %v %v", got, err)
	}
	if err := d.PutSearchItems(ctx, "server", "mine", "h1", 0, []SearchItemRow{
		{Seq: 1, ItemID: "i1", Role: "user", TS: at, Body: "words", Folded: "words"},
		{Seq: 2, ItemID: "i2", Role: "assistant", TS: at.Add(time.Hour), Body: "reply", Folded: "reply"},
	}, false); err != nil {
		t.Fatal(err)
	}
	if got, err := d.SearchLastActivity(ctx); err != nil || !got["mine"].Equal(at.Add(time.Hour)) || len(got) != 1 {
		t.Fatalf("the latest message each conversation's index holds: %v %v", got, err)
	}
}
