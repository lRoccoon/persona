package transcript_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	agy "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReactionSilentTailNoise(t *testing.T) {
	wake := prompts.RelayMessageText("Reaction wake", &proto.MessageSource{Kind: proto.SourceReaction, ReactionID: "relay-r"}, "relay-r")
	for _, tc := range []struct {
		name, input string
		quiet       bool
	}{
		{"bound", wake, true},
		{"ordinary", "hello", false},
		{"wrong envelope", strings.Replace(wake, "relay-r", "relay-other", 1), false},
		{"different id", strings.ReplaceAll(wake, "relay-r", "relay-other"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":` + strconv.Quote(tc.input) + `}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_message_react","args":{"silent":true}}]}`,
				`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"disposition\":\"silent\",\"reaction_id\":\"relay-r\"}"}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n"
			steps, _ := agy.ParseSteps([]byte(raw), "reaction")
			if got := agy.SummarizeTurn(steps).TurnError(); (got == "") != tc.quiet {
				t.Fatalf("turn error: %q", got)
			}
			failed := false
			for _, it := range agy.MapHistory(steps, time.Now(), nil).Items() {
				failed = failed || strings.Contains(it.Text, "generation error")
			}
			if failed == tc.quiet {
				t.Fatalf("trailing error visible: %v", failed)
			}
		})
	}
}
