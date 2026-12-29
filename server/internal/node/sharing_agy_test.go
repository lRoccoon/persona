package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/wireids"
)

func agyFullTestFile(t *testing.T, root, id, contents string) string {
	t.Helper()
	file := filepath.Join(root, "brain", id, filepath.FromSlash(agyFullTranscriptPath))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	agyTestWrite(t, file, contents)
	return file
}

func shareProjectionCall(t *testing.T, n *Node, req devicewire.ShareProjectionRequest) devicewire.ShareProjection {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := n.shareProjection(context.Background(), raw)
	if err != nil {
		t.Fatalf("shareProjection error: %v", err)
	}
	return got
}

// sharesTurn says whether p is complete and shares one turn: the typed prompt as a user message (#25543), then the
// answer.
func sharesTurn(p devicewire.ShareProjection, prompt, answer string) bool {
	return p.Complete && p.Frontier.Adapter == "agy-jsonl.v1" && len(p.Messages) == 2 &&
		p.Messages[0].Message.Role == devicewire.PublicShareRoleUser && p.Messages[0].Message.Text == prompt &&
		p.Messages[1].Message.Role == devicewire.PublicShareRoleAssistant && p.Messages[1].Message.Text == answer
}

func TestShareProjectionAgyCLIAndDesktop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	n := &Node{home: home, state: newState()}

	const (
		cliConvID     = "a0000000-0000-4000-8000-000000000001"
		cliSessionID  = "agy-" + cliConvID
		desktopConvID = "a0000000-0000-4000-8000-000000000010"
		desktopSID    = agyDesktopPrefix + desktopConvID
		ideConvID     = "a0000000-0000-4000-8000-000000000011"
		ideSID        = agyDesktopPrefix + ideConvID
		inc           = "synthetic-incarnation-1"
	)

	turn1 := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nSynthetic prompt\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Synthetic answer one"}`,
	}, "\n") + "\n"
	cliPath := agyFullTestFile(t, n.agyDataRoot(), cliConvID, turn1)

	desktopTurn := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nSynthetic desktop prompt\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Synthetic desktop answer"}`,
	}, "\n") + "\n"
	desktopPath := agyFullTestFile(t, filepath.Join(home, ".gemini", "antigravity"), desktopConvID, desktopTurn)
	// Fallback ~/.gemini/antigravity-ide root coexisting with ~/.gemini/antigravity and ~/.gemini/antigravity-cli.
	agyFullTestFile(t, filepath.Join(home, ".gemini", "antigravity-ide"), ideConvID, desktopTurn)

	// 1. Companion CLI session ID (agy-<uuid>) resolves transcript_full.jsonl under ~/.gemini/antigravity-cli.
	first := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   wireids.SessionID(cliSessionID),
		Incarnation: inc,
	})
	if !sharesTurn(first, "Synthetic prompt", "Synthetic answer one") {
		t.Fatalf("companion CLI projection: %+v", first)
	}

	// 2. Antigravity Desktop session ID (desktop-agy-<uuid>) resolves under ~/.gemini/antigravity AND ~/.gemini/antigravity-ide.
	dFirst := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   wireids.SessionID(desktopSID),
		Incarnation: "desktop-inc",
	})
	if !sharesTurn(dFirst, "Synthetic desktop prompt", "Synthetic desktop answer") {
		t.Fatalf("desktop primary root projection: %+v", dFirst)
	}
	ideProj := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   wireids.SessionID(ideSID),
		Incarnation: "ide-inc",
	})
	if !sharesTurn(ideProj, "Synthetic desktop prompt", "Synthetic desktop answer") {
		t.Fatalf("desktop antigravity-ide fallback projection: %+v", ideProj)
	}

	// Desktop append + prune/rewrite verification.
	agyTestAppend(t, desktopPath, `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"Desktop future answer"}`+"\n")
	dSecond := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   wireids.SessionID(desktopSID),
		Incarnation: "desktop-inc",
		Previous:    &dFirst.Frontier,
	})
	if !dSecond.Complete || len(dSecond.Messages) != 3 || dSecond.Messages[2].FirstSeen < dFirst.Frontier.EOF {
		t.Fatalf("desktop appended projection: %+v", dSecond)
	}
	// Simulate pruneTranscriptFile truncation on desktop transcript_full.jsonl -> source_changed.
	agyTestWrite(t, desktopPath, desktopTurn)
	dPruned := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   wireids.SessionID(desktopSID),
		Incarnation: "desktop-inc",
		Previous:    &dSecond.Frontier,
	})
	if dPruned.Complete || dPruned.Reason != "source_changed" {
		t.Fatalf("expected source_changed after desktop file prune, got: %+v", dPruned)
	}

	// 3. CLI append + post-frontier rewind + same-length rewrite.
	turn2 := `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"Synthetic answer two"}` + "\n"
	agyTestAppend(t, cliPath, turn2)
	second := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   wireids.SessionID(cliSessionID),
		Incarnation: inc,
		Previous:    &first.Frontier,
	})
	if !second.Complete || len(second.Messages) != 3 || second.Messages[2].FirstSeen < first.Frontier.EOF {
		t.Fatalf("appended CLI projection: %+v", second)
	}
	agyTestAppend(t, cliPath, `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:02:00Z","content":"Rewound answer"}`+"\n")
	rewound := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   wireids.SessionID(cliSessionID),
		Incarnation: inc,
		Previous:    &second.Frontier,
	})
	if rewound.Complete || rewound.Reason != "branch_changed" {
		t.Fatalf("expected branch_changed on CLI rewind, got: %+v", rewound)
	}
	rawBytes, err := os.ReadFile(cliPath)
	if err != nil {
		t.Fatal(err)
	}
	rawBytes[15] = 'X'
	if err := os.WriteFile(cliPath, rawBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	rewritten := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   wireids.SessionID(cliSessionID),
		Incarnation: inc,
		Previous:    &second.Frontier,
	})
	if rewritten.Complete || rewritten.Reason != "source_changed" {
		t.Fatalf("expected source_changed on CLI rewrite, got: %+v", rewritten)
	}

	// 4. Inspect recovers recorded incarnation; non-inspect mismatch returns source_changed.
	const convID2 = "a0000000-0000-4000-8000-000000000002"
	const sessionID2 = "agy-" + convID2
	agyFullTestFile(t, n.agyDataRoot(), convID2, turn1)
	n.state.put(sessionID2, sessionState{Incarnation: "recorded-inc"})
	inspected := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		Inspect:     true,
		SessionID:   wireids.SessionID(sessionID2),
		Incarnation: "probe-inc",
	})
	if !inspected.Complete || inspected.Frontier.Incarnation != "recorded-inc" {
		t.Fatalf("inspect did not recover recorded incarnation: %+v", inspected)
	}
	mismatch := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   wireids.SessionID(sessionID2),
		Incarnation: "wrong-inc",
	})
	if mismatch.Complete || mismatch.Reason != "source_changed" {
		t.Fatalf("expected source_changed on incarnation mismatch, got: %+v", mismatch)
	}

	// 5. Live herdr pane running agy CLI resolves via agyConversation + extra multi-account root.
	const paneConvID = "a0000000-0000-4000-8000-000000000003"
	extraRoot := filepath.Join(t.TempDir(), "account-2")
	agyFullTestFile(t, extraRoot, paneConvID, turn1)
	n.agyRoots.extra = []string{extraRoot}
	agent := host.Agent{
		Agent:  agyAgent,
		PaneID: agyTestPane,
		AgentSession: &host.AgentSession{
			Source: "herdr:antigravity_cli",
			Agent:  agyAgent,
			Kind:   "id",
			Value:  paneConvID,
		},
	}
	paneSessionID := otherSession(agent)
	seedLiveAgents(n, map[string]host.Agent{paneSessionID: agent})
	seedHostAnswer(n, "herdr", 1, []host.Agent{agent}, nil)

	paneProj := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   wireids.SessionID(paneSessionID),
		Incarnation: "pane-inc",
	})
	if !sharesTurn(paneProj, "Synthetic prompt", "Synthetic answer one") {
		t.Fatalf("live agy pane projection: %+v", paneProj)
	}

	// 6. Explicit env overrides (ANTIGRAVITY_CLI_CONFIG_DIR and ANTIGRAVITY_APP_DATA_DIR) work independently.
	overrideCLI := filepath.Join(t.TempDir(), "custom-cli")
	overrideDesktop := filepath.Join(t.TempDir(), "custom-desktop")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", overrideCLI)
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", overrideDesktop)
	const overrideCLIID = "a0000000-0000-4000-8000-000000000020"
	const overrideDesktopID = "a0000000-0000-4000-8000-000000000021"
	agyFullTestFile(t, overrideCLI, overrideCLIID, turn1)
	agyFullTestFile(t, overrideDesktop, overrideDesktopID, desktopTurn)
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: wireids.SessionID("agy-" + overrideCLIID), Incarnation: "inc"}); !got.Complete {
		t.Fatalf("ANTIGRAVITY_CLI_CONFIG_DIR override failed: %+v", got)
	}
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: wireids.SessionID(agyDesktopPrefix + overrideDesktopID), Incarnation: "inc"}); !got.Complete {
		t.Fatalf("ANTIGRAVITY_APP_DATA_DIR override failed: %+v", got)
	}
}

func TestShareProjectionAgyRefusals(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	n := &Node{home: home, state: newState()}

	turn := `{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Synthetic answer"}` + "\n"

	// 1. Compact transcript.jsonl ONLY (no transcript_full.jsonl) fails as source_incomplete for both CLI and Desktop.
	const compactCLIID = "b0000000-0000-4000-8000-000000000001"
	agyTestFile(t, n.agyDataRoot(), compactCLIID, turn)
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: wireids.SessionID("agy-" + compactCLIID), Incarnation: "inc-1"}); got.Complete || got.Reason != "source_incomplete" {
		t.Fatalf("compact-only CLI transcript accepted: %+v", got)
	}
	const compactDesktopID = "b0000000-0000-4000-8000-000000000006"
	agyTestFile(t, n.agyDesktopDataRoot(), compactDesktopID, turn)
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: wireids.SessionID(agyDesktopPrefix + compactDesktopID), Incarnation: "inc-1"}); got.Complete || got.Reason != "source_incomplete" {
		t.Fatalf("compact-only Desktop transcript accepted: %+v", got)
	}

	// 2. transcript_full.jsonl containing truncated_fields fails as source_incomplete.
	const truncatedID = "b0000000-0000-4000-8000-000000000002"
	agyFullTestFile(t, n.agyDataRoot(), truncatedID,
		`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Clipped","truncated_fields":["content"]}`+"\n")
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: wireids.SessionID("agy-" + truncatedID), Incarnation: "inc-1"}); got.Complete || got.Reason != "source_incomplete" {
		t.Fatalf("truncated transcript_full accepted: %+v", got)
	}

	// 3. Symlinked transcript_full.jsonl fails as source_unsupported (both CLI and Desktop).
	const symlinkID = "b0000000-0000-4000-8000-000000000003"
	compactFile := agyTestFile(t, n.agyDataRoot(), symlinkID, turn)
	symlinkFull := filepath.Join(filepath.Dir(compactFile), "transcript_full.jsonl")
	if err := os.Symlink(compactFile, symlinkFull); err != nil {
		t.Fatal(err)
	}
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: wireids.SessionID("agy-" + symlinkID), Incarnation: "inc-1"}); got.Complete || got.Reason != "source_unsupported" {
		t.Fatalf("symlinked transcript_full accepted: %+v", got)
	}

	// 4. Desktop session cannot resolve a CLI-only conversation (roots stay isolated).
	const cliOnlyID = "b0000000-0000-4000-8000-000000000004"
	agyFullTestFile(t, n.agyDataRoot(), cliOnlyID, turn)
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: wireids.SessionID(agyDesktopPrefix + cliOnlyID), Incarnation: "inc-1"}); got.Complete || got.Reason != "source_incomplete" {
		t.Fatalf("desktop-agy resolved CLI root: %+v", got)
	}

	// 5. Unknown runtime session ID remains source_unsupported.
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: "opencode-synthetic-1", Incarnation: "inc-1"}); got.Complete || got.Reason != "source_unsupported" {
		t.Fatalf("unknown runtime accepted: %+v", got)
	}

	// 6. Scoped node denies unscoped agy CLI and Desktop records as source_unsupported.
	const scopedID = "b0000000-0000-4000-8000-000000000005"
	agyFullTestFile(t, n.agyDataRoot(), scopedID, turn)
	agyFullTestFile(t, n.agyDesktopDataRoot(), scopedID, turn)
	scoped := &Node{home: home, state: newState(), sessionScope: &nodeSessionScope{dir: t.TempDir()}}
	if got := shareProjectionCall(t, scoped, devicewire.ShareProjectionRequest{SessionID: wireids.SessionID("agy-" + scopedID), Incarnation: "inc-1"}); got.Complete || got.Reason != "source_unsupported" {
		t.Fatalf("scoped node exposed agy CLI transcript: %+v", got)
	}
	if got := shareProjectionCall(t, scoped, devicewire.ShareProjectionRequest{SessionID: wireids.SessionID(agyDesktopPrefix + scopedID), Incarnation: "inc-1"}); got.Complete || got.Reason != "source_unsupported" {
		t.Fatalf("scoped node exposed agy Desktop transcript: %+v", got)
	}

	// 7. Live agy pane with unresolved conversation fails as source_incomplete.
	unresolved := host.Agent{Agent: agyAgent, PaneID: "w2:p2"}
	unresolvedID := otherSession(unresolved)
	seedLiveAgents(n, map[string]host.Agent{unresolvedID: unresolved})
	seedHostAnswer(n, "herdr", 1, []host.Agent{unresolved}, nil)
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: wireids.SessionID(unresolvedID), Incarnation: "inc-1"}); got.Complete || got.Reason != "source_incomplete" {
		t.Fatalf("unresolved agy pane: %+v", got)
	}
}
