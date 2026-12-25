package convattention

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReactionSilentPushAndUnread(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	c, h := newAttentionOn(t, store)
	row := proto.Session{Assistant: true, MachineID: "server", SessionID: "secondary", Status: proto.StatusDone, State: proto.StateUnread, Rev: 3}
	if c.SilentReaction(ctx, "server", row) || attentionReads(h) != 0 {
		t.Fatal("unrelated assistant chat was scanned")
	}
	at := time.Unix(12345, 0)
	rows := attentionTestItems(at, at.Add(time.Minute))
	rows[3].Source = &proto.MessageSource{Kind: proto.SourceReaction, ReactionID: "first"}
	rows[4].ToolName = "mcp__persona__message_react"
	rows[5].Text = `{"disposition":"silent","reaction_id":"first"}`
	c.TrackReaction(ctx, "server", "secondary")
	c, h = newAttentionOn(t, store)
	h.setItems(rows...)
	if !c.SilentReaction(ctx, "server", row) {
		t.Fatal("a verified reaction should suppress push after restart")
	}
	c.Apply(&row, "conv1", "server")
	if row.State != proto.StateUnread {
		t.Fatal("earlier unread reply was lost")
	}
	row.SeenAt = at.Add(time.Second)
	c.Apply(&row, "conv1", "server")
	if row.State != proto.StateIdle || attentionReads(h) != 1 {
		t.Fatalf("state %s, reads %d", row.State, attentionReads(h))
	}
	row.PendingInteractions = 1
	if c.SilentReaction(ctx, "server", row) {
		t.Fatal("pending interaction was silenced")
	}
	row.PendingInteractions = 0
	row.Rev++
	row.State = proto.StateUnread
	rows[5].SupervisionUser = true
	h.setItems(rows...)
	if c.SilentReaction(ctx, "server", row) {
		t.Fatal("promoted reaction was silenced")
	}
	c.Apply(&row, "conv1", "server")
	if row.State != proto.StateUnread {
		t.Fatal("stale revision hid the latest reply")
	}
}
