package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// #28383: a live Claude whose transcript the node never finds (run by another OS user with a config directory the node
// has not seen) kept an empty page for good. Once it has worked for noTranscriptGrace with no transcript, its history
// reads not_found with reason no_transcript, as /info does; until then, and for a Claude that has not taken a message,
// the page stays empty, as for one that has not written its first line yet (TestItemsOfStartingSession).
func TestItemsOfALiveClaudeWhoseTranscriptIsNeverFound(t *testing.T) {
	n, home := testNode(t)
	n.metas, n.bgScans = map[string]quickMeta{}, map[string]*bgScan{} // the transcript that turns up is read in full
	const (
		working = "11111111-2222-3333-4444-555555550001"
		done    = "11111111-2222-3333-4444-555555550002"
		idle    = "11111111-2222-3333-4444-555555550003"
		blocked = "11111111-2222-3333-4444-555555550004"
		codex   = "11111111-2222-3333-4444-555555550005"
	)
	seedLiveAgent(n, working, host.Agent{Agent: "claude", PaneID: "w1:p1", AgentStatus: proto.StatusWorking})
	seedLiveAgent(n, done, host.Agent{Agent: "claude", PaneID: "w1:p2", AgentStatus: proto.StatusDone})
	seedLiveAgent(n, idle, host.Agent{Agent: "claude", PaneID: "w1:p3", AgentStatus: proto.StatusIdle})
	seedLiveAgent(n, blocked, host.Agent{Agent: "claude", PaneID: "w1:p4", AgentStatus: proto.StatusBlocked})
	seedLiveAgent(n, codex, host.Agent{Agent: "codex", PaneID: "w1:p5", AgentStatus: proto.StatusWorking})

	items := func(id string, params string) (string, error) {
		res, err := n.handle(context.Background(), "session.items", json.RawMessage(`{"session_id":"`+id+`",`+params+`}`))
		b, _ := json.Marshal(res)
		return string(b), err
	}
	emptyPage := func(what, id string) {
		t.Helper()
		if b, err := items(id, `"turns":2`); err != nil || !strings.Contains(b, `"items":[]`) {
			t.Fatalf("%s: want an empty page, got %s %v", what, b, err)
		}
	}
	noTranscript := func(what, id, params string) {
		t.Helper()
		if _, err := items(id, params); rpcCode(err) != codeNotFound || notFoundReason(err) != proto.NotFoundNoTranscript {
			t.Fatalf("%s: want not_found / no_transcript, got %v", what, err)
		}
	}

	// Just seen working: it may not have written its first line yet.
	for _, id := range []string{working, done, idle, blocked, codex} {
		emptyPage("a live agent seen a moment ago", id)
	}

	// Working (or done) with no transcript since past the grace: the page says why, the index too.
	n.missingTranscripts.mu.Lock()
	for id := range n.missingTranscripts.m {
		n.missingTranscripts.m[id] = time.Now().Add(-noTranscriptGrace - time.Second)
	}
	n.missingTranscripts.mu.Unlock()
	noTranscript("a working Claude", working, `"turns":2`)
	noTranscript("a working Claude's input index", working, `"user_inputs":true,"meta_only":true`)
	noTranscript("a Claude done with a turn", done, `"turns":2`)
	// Not sent anything, or at a dialog before its first message, or not a Claude: an empty page as before.
	emptyPage("an idle Claude", idle)
	emptyPage("a blocked Claude", blocked)
	emptyPage("a Codex pane", codex)

	// It rests now: the next time it works, the grace starts again.
	seedLiveAgent(n, working, host.Agent{Agent: "claude", PaneID: "w1:p1", AgentStatus: proto.StatusIdle})
	emptyPage("a Claude that rests now", working)
	seedLiveAgent(n, working, host.Agent{Agent: "claude", PaneID: "w1:p1", AgentStatus: proto.StatusWorking})
	emptyPage("a Claude that works again", working)

	// Its transcript turns up: read as any other.
	dir := filepath.Join(home, ".claude", "projects", "-work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	turn := `{"type":"user","uuid":"u1","sessionId":"` + done + `","timestamp":"2026-12-10T00:00:00Z","message":{"role":"user","content":"hello"}}` + "\n" +
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"` + done + `","timestamp":"2026-12-10T00:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"Hi."}]}}` + "\n" +
		`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","sessionId":"` + done + `","timestamp":"2026-12-10T00:00:02Z","durationMs":1000}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, done+".jsonl"), []byte(turn), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := items(done, `"turns":2`); err != nil || !strings.Contains(b, `"hello"`) {
		t.Fatalf("a Claude whose transcript turned up: want its items, got %s %v", b, err)
	}

	// Its agent goes: the next list pass forgets it.
	deleteLiveAgent(n, done)
	n.sessionListIn(context.Background(), false, nil)
	n.missingTranscripts.mu.Lock()
	_, kept := n.missingTranscripts.m[done]
	n.missingTranscripts.mu.Unlock()
	if kept {
		t.Fatal("a gone agent is still remembered as missing its transcript")
	}
}

// The session list notes a live Claude working with no transcript, so a page opened later reads why at once.
func TestSessionListNotesALiveClaudeWorkingWithNoTranscript(t *testing.T) {
	n, _ := testNode(t)
	const id = "11111111-2222-3333-4444-555555550011"
	seedLiveAgent(n, id, host.Agent{Agent: "claude", PaneID: "w1:p1", AgentStatus: proto.StatusWorking})
	n.sessionListIn(context.Background(), false, nil)
	n.missingTranscripts.mu.Lock()
	since, ok := n.missingTranscripts.m[id]
	n.missingTranscripts.mu.Unlock()
	if !ok || since.IsZero() {
		t.Fatal("the list pass did not note the live Claude with no transcript")
	}
}
