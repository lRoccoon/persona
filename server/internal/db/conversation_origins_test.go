package db

import "testing"

// The conversations' origins are read from the manager's book (settings assistant.origins, as assistant/origins.go
// writes it): the origin and the opening extension by session id, none before anything is noted (#24949).
func TestConversationOrigins(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	if got, err := d.ConversationOrigins(ctx); err != nil || len(got) != 0 {
		t.Fatalf("nothing noted: %v %v", got, err)
	}
	book := map[string]any{
		"duty": map[string]any{"machine_id": "server", "origin": "extension", "ref": "example-duty", "ext": "example-duty", "by": "start"},
		"mine": map[string]any{"machine_id": "server", "origin": "user", "by": "start"},
	}
	if err := d.PutSetting(ctx, "assistant.origins", book); err != nil {
		t.Fatal(err)
	}
	got, err := d.ConversationOrigins(ctx)
	if err != nil || got["duty"] != (ConversationOrigin{Origin: "extension", Ext: "example-duty"}) || got["mine"] != (ConversationOrigin{Origin: "user"}) {
		t.Fatalf("the book: %+v %v", got, err)
	}
}
