package schedule

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// anchorReadHost counts the transcript reads a request makes.
type anchorReadHost struct {
	turnOriginTestHost
	reads int
}

func (h *anchorReadHost) Call(ctx context.Context, device, method string, params, out any) error {
	if method == assistantwire.DeviceSessionItems {
		h.reads++
	}
	return h.turnOriginTestHost.Call(ctx, device, method, params, out)
}

func anchorOf(t *testing.T, ctx context.Context, conversation string) [2]string {
	t.Helper()
	it, err := feedwindow.ResolveWrite(ctx, "plan",
		assistantwire.FeedItem{ID: "f1", Conversation: conversation, Kind: "plan"}, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	return [2]string{string(it.TurnID), string(it.AfterItemID)}
}

func TestCardsFollowTheOwnersMessageOnlyWhereTheReadProvesIt(t *testing.T) {
	said := func(id, text string) proto.Item {
		return proto.Item{ID: id, Role: "user", Kind: proto.KindText, Text: text}
	}
	queued := func(it proto.Item) proto.Item { it.Queued = true; return it }
	call := func(id string) proto.Item {
		return proto.Item{ID: id, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__task_plan", ToolUseID: "call-" + id}
	}
	result := func(id string) proto.Item {
		return proto.Item{ID: "r-" + id, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-" + id}
	}
	reply := proto.Item{ID: "a1#0", Role: "assistant", Kind: proto.KindText, Text: "On it"}
	owner := said("u1#0", "Fix the login crash")
	wake := proto.Item{ID: "w1#0", Role: "system", Kind: proto.KindNotice, Text: "a background task ended", Wake: true}
	patrol := said("p1#0", prompts.MessageSourceText("Run the nightly check", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Nightly"}))
	taken := queued(said("q2#0", "never mind"))
	taken.Withdrawn = true

	cases := []struct {
		name string
		page proto.TurnOriginPage
		err  error
		want [2]string
	}{
		{name: "the opening message", page: proto.TurnOriginPage{Items: []proto.Item{owner, reply, call("t1")}}, want: [2]string{"u1#0", "u1#0"}},
		{name: "a follow-up the turn took in",
			page: proto.TurnOriginPage{Items: []proto.Item{owner, call("t1"), result("t1"), queued(said("q1#0", "and the logout one")), call("t2")}},
			want: [2]string{"u1#0", "q1#0"}},
		{name: "a follow-up without a row",
			page: proto.TurnOriginPage{Items: []proto.Item{owner, taken,
				queued(said("q3#0", `<persona-view-errors reply="1">broken</persona-view-errors>`)), call("t1")}},
			want: [2]string{"u1#0", "u1#0"}},
		{name: "a turn longer than the page",
			page: proto.TurnOriginPage{Items: append(makeCappedAssistantTail()[1:], call("t1")),
				TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &owner, UserItems: []proto.Item{owner}}},
			want: [2]string{"u1#0", "u1#0"}},
		{name: "one of two calls is still running",
			page: proto.TurnOriginPage{Items: []proto.Item{owner, call("t1"), call("t2"), result("t2")}}, want: [2]string{"u1#0", "u1#0"}},
		{name: "a read behind this turn", page: proto.TurnOriginPage{Items: []proto.Item{owner, call("t1"), result("t1"), reply}}},
		{name: "a wake", page: proto.TurnOriginPage{Items: []proto.Item{wake, call("t1")}, TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &wake, UserItems: []proto.Item{wake}}}},
		{name: "a patrol", page: proto.TurnOriginPage{Items: []proto.Item{patrol, call("t1")}}},
		{name: "a partial read", page: proto.TurnOriginPage{Items: []proto.Item{owner, call("t1")}, Partial: true}},
		{name: "a fallback read", page: proto.TurnOriginPage{Items: []proto.Item{owner, call("t1")}, Fallback: true}},
		{name: "an incomplete turn", page: proto.TurnOriginPage{Items: []proto.Item{owner, call("t1")}, TurnOrigin: &proto.TurnOrigin{}}},
		{name: "a failed read", err: errors.New("node offline")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := &anchorReadHost{turnOriginTestHost: turnOriginTestHost{page: tc.page, err: tc.err}}
			ctx := New(host).WithTurnAnchor(t.Context(), "box", "chat-1")
			if host.reads != 0 {
				t.Fatalf("%d transcript reads before any card", host.reads)
			}
			if got := anchorOf(t, ctx, "chat-2"); got != ([2]string{}) || host.reads != 0 {
				t.Fatalf("another conversation's card took the anchor %q (%d reads)", got, host.reads)
			}
			for range 2 {
				if got := anchorOf(t, ctx, "chat-1"); got != tc.want {
					t.Fatalf("the card's turn and item = %q, want %q", got, tc.want)
				}
			}
			if host.reads != 1 {
				t.Fatalf("%d transcript reads for two cards, want 1", host.reads)
			}
		})
	}
}

// A plan reads the turn before it decides how to start, so its card needs no read of its own.
func TestThePlansReadServesItsCard(t *testing.T) {
	owner := proto.Item{ID: "u1#0", Role: "user", Kind: proto.KindText, Text: "Fix the login crash"}
	call := proto.Item{ID: "t1#0", Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__task_plan", ToolUseID: "call-1"}
	host := &anchorReadHost{turnOriginTestHost: turnOriginTestHost{page: proto.TurnOriginPage{Items: []proto.Item{owner, call}}}}
	c := New(host)
	ctx, prov := c.WithTurn(c.WithTurnAnchor(t.Context(), "box", "chat-1"), "box", "chat-1")
	if prov != TurnInteractive || c.TurnProvenance(ctx, "box", "chat-1") != TurnInteractive {
		t.Fatalf("provenance = %v, want interactive", prov)
	}
	if got := anchorOf(t, ctx, "chat-1"); got != [2]string{"u1#0", "u1#0"} || host.reads != 1 {
		t.Fatalf("the plan's card took %q after %d reads, want one read", got, host.reads)
	}
	if c.TurnProvenance(ctx, "box", "chat-2"); host.reads != 2 {
		t.Fatalf("another conversation was judged by this one's read")
	}
}
