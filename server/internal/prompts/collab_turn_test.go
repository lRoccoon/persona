package prompts

import (
	"os"
	"testing"
)

func TestCollabTurnGolden(t *testing.T) {
	got := RenderCollabTurn(CollabTurn{
		GroupName: "Release room", Topic: "Ship 1.0", SpeakerName: "Verifier", Role: "reviewer",
		RunID: "run_000003", Round: 1, TurnID: "turn_000004",
		Messages: []CollabTurnLine{
			{ID: "msg_000002", Revision: 1, RunID: "run_000003", Sender: "Owner", Text: "@codex implement, then @verifier test"},
			{ID: "msg_000005", Revision: 2, RunID: "run_000003", Sender: "Codex", Text: "Patch ready. @verifier",
				Notes: []CollabTurnNote{{ID: "ann_000006", Kind: "critique", By: "Owner", Text: "Keep the rollback."}}},
		},
		Evidence: []string{"pr#12"},
		Members:  []string{"codex"},
	})
	want, err := os.ReadFile("testdata/collab_turn.golden")
	if os.Getenv("PERSONA_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile("testdata/collab_turn.golden", []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("prompt differs from testdata/collab_turn.golden:\n%s", got)
	}
}
