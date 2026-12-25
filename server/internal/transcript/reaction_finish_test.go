package transcript

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func reactionFinishExample() []proto.Item {
	rows := []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: prompts.RelayMessageText("Reaction wake", &proto.MessageSource{Kind: proto.SourceReaction, ReactionID: "relay-7"}, "relay-7"), ClientMsgID: proto.SegmentOnceIDPrefix + "relay-7"},
		{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call", ToolName: "mcp__persona__persona_tool_call", ToolInput: []byte(`{"name":"message_react","arguments":{"silent":true}}`)},
		{Role: "user", Kind: proto.KindToolResult, ToolUseID: "call", Text: `{"disposition":"silent","reaction_id":"relay-7"}`},
		{Role: "assistant", Kind: proto.KindText, Text: "Acknowledged."},
		{Kind: "turn_duration"},
	}
	for i := range rows {
		rows[i].Seq = i + 1
		rows[i].TS = time.Unix(int64(i+1), 0)
	}
	return rows
}

func TestReactionSilentRecovery(t *testing.T) {
	rows := reactionFinishExample()
	if !CompletedSilentRound(rows) || !LatestSilentReaction(rows) || len(FormalReplies(rows, true)) != 0 {
		t.Fatal("the closing line should stay in the silent reaction round")
	}
	if folded := FoldBackground(rows, NewBackgroundFoldOptions(nil, false)); len(folded) != 1 || folded[0].Kind != proto.KindFold {
		t.Fatalf("background fold: %v", folded)
	}
	if folded := FoldBackground(rows, NewBackgroundFoldOptions([]string{"call"}, false)); len(folded) != len(rows) {
		t.Fatal("an active card was folded")
	}
	if _, why := AssessTurnResume(rows[:3], false, SystemTurnClientIDPrefix+"relay-7"); why != TurnResumeAlreadyAnswered {
		t.Fatalf("a crash between receipt and closing words must not resume: %v", why)
	}
	if _, why := AssessTurnResume(rows[:2], false, SystemTurnClientIDPrefix+"relay-7"); why != TurnResumeEligible {
		t.Fatalf("dangling call: %v", why)
	}
	// Even a contiguous run long enough to fold must retain the receipt.
	work := []proto.Item{{Kind: proto.KindThinking}, {Kind: proto.KindThinking}, {Kind: proto.KindThinking}}
	page := FoldWork(append(work, rows[1:3]...))
	if len(page) != 3 || page[0].Kind != proto.KindFold || page[1].Kind != proto.KindToolUse || page[2].Kind != proto.KindToolResult {
		t.Fatalf("work fold lost disposition: %v", page)
	}
}

func TestReactionSilentRecoveryFailsVisible(t *testing.T) {
	for name, mutate := range map[string]func([]proto.Item) []proto.Item{
		"ordinary":       func(r []proto.Item) []proto.Item { r[0].Text = "Owner"; return r },
		"wrong delivery": func(r []proto.Item) []proto.Item { r[0].ClientMsgID = proto.SegmentOnceIDPrefix + "relay-8"; return r },
		"wrong source": func(r []proto.Item) []proto.Item {
			r[0].Text = prompts.RelayMessageText("Reaction wake", &proto.MessageSource{Kind: proto.SourceReaction, ReactionID: "relay-7"}, "relay-8")
			r[0].ClientMsgID = proto.SegmentOnceIDPrefix + "relay-8"
			return r
		},
		"user": func(r []proto.Item) []proto.Item {
			return append(r, proto.Item{Role: "user", Kind: proto.KindText, Queued: true, Text: "Wait"})
		},
		"promoted": func(r []proto.Item) []proto.Item { r[3].SupervisionUser = true; return r },
		"wrong receipt": func(r []proto.Item) []proto.Item {
			r[2].Text = `{"disposition":"silent","reaction_id":"relay-8"}`
			return r
		},
		"noop": func(r []proto.Item) []proto.Item {
			r[2].Text = `{"disposition":"silent","noop":true,"reaction_id":"relay-7"}`
			return r
		},
		"failed":       func(r []proto.Item) []proto.Item { r[2].IsError = true; return r },
		"foreign tool": func(r []proto.Item) []proto.Item { r[1].ToolName = "mcp__remote__message_react"; return r },
		"unpaired":     func(r []proto.Item) []proto.Item { r[2].ToolUseID = "missing"; return r },
		"duplicate":    func(r []proto.Item) []proto.Item { return append(r, r[2]) },
		"card": func(r []proto.Item) []proto.Item {
			return append(r, proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "ask", ToolName: "ask_user"}, proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "ask", Text: "sent"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			rows := mutate(reactionFinishExample())
			if CompletedSilentRound(rows) || LatestSilentReaction(rows) || silentFinishRecorded(rows) >= 0 {
				t.Fatal("unverified or promoted round was silenced")
			}
		})
	}
}
