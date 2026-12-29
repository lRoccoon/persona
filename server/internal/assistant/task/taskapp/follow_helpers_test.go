package taskapp

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/softfail"
)

// A soft-fail notice goes to the chat the task came from, which has no row of the Agent's turn. Written with the
// context the turn's receipt is written with, it names neither that turn nor a row of it (#42620). The write is
// resolved as the hub's feed write path resolves it.
func TestSoftFailNoticeNamesNoRowOfTheAgentsTurn(t *testing.T) {
	tracker := softfail.New(softfail.WithMode(softfail.ModeEnforce))
	var res softfail.Result
	for range softfail.ProtocolErrorThreshold {
		res = tracker.Observe(softfail.NewTurnObservation("box", "s1", softfail.RoleWorker, false, nil,
			proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync"))
	}
	if !res.EmitNotice() {
		t.Fatalf("no notice after %d protocol errors: %+v", softfail.ProtocolErrorThreshold, res)
	}
	var wrote []assistantwire.FeedItem
	write := func(ctx context.Context, id string) {
		it, err := feedwindow.ResolveWrite(ctx, assistantwire.FeedNotice,
			assistantwire.FeedItem{ID: id, Conversation: "conv1", Kind: assistantwire.FeedNotice}, struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		wrote = append(wrote, it)
	}
	anchored := feedwindow.WithTurnAnchor(t.Context(), "conv1", "turn-1", "item-9")
	EmitSoftFailNotice(anchored, res, "todo-1", "conv1", write)
	if len(wrote) != 1 || wrote[0].ID != res.NoticeFeedID("todo-1") {
		t.Fatalf("wrote %+v, want the one notice %q", wrote, res.NoticeFeedID("todo-1"))
	}
	if n := wrote[0]; n.TurnID != "" || n.AfterItemID != "" {
		t.Fatalf("the notice names turn %q and row %q of the Agent's transcript", n.TurnID, n.AfterItemID)
	}
	// Neither a to-do made by hand (no chat to write to) nor a result that asks for no notice writes one.
	EmitSoftFailNotice(anchored, res, "todo-1", "", write)
	EmitSoftFailNotice(anchored, softfail.Result{}, "todo-1", "conv1", write)
	if len(wrote) != 1 {
		t.Fatalf("%d notices written, want only the first", len(wrote))
	}
}
