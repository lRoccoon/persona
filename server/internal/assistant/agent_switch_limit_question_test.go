//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentswitch"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude Code's usage-limit question (#21797): an agent that stopped on its limit and shows the question is blocked,
// and the assistant makes a screen card of it. A launcher switch goes on to the node, which answers the question with
// stop and wait (#6242), only when that card, with that choice selected, is all the agent waits on.

// limitScreen is a screen fixture of Claude Code's usage limit.
func limitScreen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "screen", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// limitQuestionScreen is the question's screen, its selected choice moved to choice (1: stop and wait).
func limitQuestionScreen(t *testing.T, choice int) string {
	text := limitScreen(t, "claude-limit-question.txt")
	if n := string(rune('0' + choice)); choice != 1 {
		text = strings.Replace(strings.Replace(text, "❯ 1.", "  1.", 1), "  "+n+".", "❯ "+n+".", 1)
	}
	return text
}

// limitCard is card id of kind on session: a screen card showing text, or a Bash permission.
func limitCard(kind, id, session, text string) cardbooktest.Card {
	at := time.Now().UTC()
	return cardbooktest.Card{Ix: proto.Interaction{ID: id, MachineID: "mac", SessionID: session, Kind: kind, Screen: text,
		ToolName: map[string]string{proto.IxPermission: "Bash"}[kind], CreatedAt: at, ExpiresAt: at.Add(time.Hour)}}
}

// eachLimitQuestionCase runs check on a switch rig for each set of cards beside an agent the question blocks (a
// Claude Code agent on launcher sub, no usage-limit turn error read yet: the question alone says so); goes only for
// the first.
func eachLimitQuestionCase(t *testing.T, session string, check func(t *testing.T, ft *fleetTest, goes bool)) {
	stop := limitQuestionScreen(t, 1)
	for _, tc := range []struct {
		name  string
		cards []cardbooktest.Card
		goes  bool
	}{
		{"stop and wait selected", []cardbooktest.Card{limitCard(proto.IxScreen, "scr_mac_"+session+"_a", session, stop)}, true},
		{"wait in the terminal selected", []cardbooktest.Card{limitCard(proto.IxScreen, "scr_mac_"+session+"_a", session, limitQuestionScreen(t, 2))}, false},
		{"usage credits selected", []cardbooktest.Card{limitCard(proto.IxScreen, "scr_mac_"+session+"_a", session, limitQuestionScreen(t, 3))}, false},
		{"another terminal dialog", []cardbooktest.Card{limitCard(proto.IxScreen, "scr_mac_"+session+"_a", session, "Do you trust the files in this folder?\n\n ❯ 1. Yes, proceed\n   2. No, exit\n")}, false},
		{"a permission card beside the question", []cardbooktest.Card{limitCard(proto.IxScreen, "scr_mac_"+session+"_a", session, stop), limitCard(proto.IxPermission, "perm1", session, "")}, false},
		{"a permission card", []cardbooktest.Card{limitCard(proto.IxPermission, "perm1", session, "")}, false},
		{"blocked with no card yet", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft, _ := switchRig(t)
			for _, c := range tc.cards {
				pendCard(ft.s, c)
			}
			c := agentRow(session, "sub", proto.StatusBlocked)
			c.State = proto.StateNeedsYou
			ft.sessions("mac", c)
			check(t, ft, tc.goes)
		})
	}
}

func TestAgentSwitchPastTheUsageLimitQuestion(t *testing.T) {
	eachLimitQuestionCase(t, "s1limitq01", func(t *testing.T, ft *fleetTest, goes bool) {
		res, err := switchTool(ft, map[string]any{"machine": "mac", "session_id": "s1limitq01", "launcher": "work"})
		calls := nodeCalls(ft.f)
		if !goes {
			if err == nil || !strings.Contains(err.Error(), "unresolved approval") || len(calls) != 0 {
				t.Fatalf("not refused: %v %q, calls %+v", err, res, calls)
			}
			return
		}
		if err != nil || !strings.Contains(res, "Moved") {
			t.Fatalf("not moved: %v %q", err, res)
		}
		// The pick, then the continuation with switch_now: the node answers the question as it switches.
		if len(calls) != 2 || calls[0].Method != DeviceSessionModes || calls[1].Method != DeviceSessionSend {
			t.Fatalf("calls: %+v", calls)
		}
		p := callParams(t, calls[1])
		if p["switch_now"] != true || !strings.Contains(p["text"].(string), prompts.RenderAgentLimitContinue("")) {
			t.Errorf("send: %v", p)
		}
		requireAutoContinueSource(t, p)
	})
}

func TestAgentsSwitchPastTheUsageLimitQuestion(t *testing.T) {
	eachLimitQuestionCase(t, "s1limitq02", func(t *testing.T, ft *fleetTest, goes bool) {
		res, err := batchSwitch(ft, map[string]any{"launcher": "work", "agents": []map[string]any{{"machine": "mac", "session_id": "s1limitq02"}}})
		if err != nil {
			t.Fatal(err)
		}
		if !goes {
			if !strings.Contains(res, "unresolved approval") || len(nodeCalls(ft.f)) != 0 || ft.s.queuedSwitchOf("mac", "s1limitq02") != "" {
				t.Fatalf("not refused: %q, calls %+v", res, nodeCalls(ft.f))
			}
			return
		}
		if !strings.Contains(res, "1 switched_and_continued") {
			t.Fatalf("answer:\n%s", res)
		}
		if got := callsFor(ft.f, "s1limitq02"); strings.Join(got, ",") != "session.modes,session.send" {
			t.Fatalf("calls: %v", got)
		}
	})
}

// A switch queued while the agent worked meets the question at the end of its turn: it goes on to the node with the
// continuation, rather than being dropped (or waiting for good); next to anything else it is dropped as before.
func TestQueuedAgentsSwitchPastTheUsageLimitQuestion(t *testing.T) {
	eachLimitQuestionCase(t, "s1limitq03", func(t *testing.T, ft *fleetTest, goes bool) {
		k := switchKey("mac", "s1limitq03")
		items := map[string]agentswitch.QueuedSwitchForTest{k: {Machine: "mac", Session: "s1limitq03", From: "sub", Launcher: "work", At: time.Now().UTC()}}
		ft.s.switchQ.SeedQueueForTest(true, items, nil, nil) // nothing was carried out or tried: no store, no list ran the queue
		ft.s.agentSwitch().RunQueueForTest(context.Background(), "mac")
		if !goes {
			if still := ft.s.queuedSwitchOf("mac", "s1limitq03") != ""; still || len(nodeCalls(ft.f)) != 0 {
				t.Fatalf("not dropped: queued %v, calls %+v", still, nodeCalls(ft.f))
			}
			return
		}
		if got := waitCallsFor(t, ft.f, "s1limitq03", 2); strings.Join(got, ",") != "session.modes,session.send" {
			t.Fatalf("calls: %v", got)
		}
		for _, c := range nodeCalls(ft.f) {
			if p := callParams(t, c); c.Method == DeviceSessionSend && !strings.Contains(p["text"].(string), prompts.RenderAgentLimitContinue("")) {
				t.Errorf("continuation: %v", p)
			}
		}
		waitFor(t, "the queued switch to finish", func() bool { return ft.s.queuedSwitchOf("mac", "s1limitq03") == "" })
	})
}

// Claude Code waiting out its usage limit asks nothing: the status after the wait was chosen and, at the reset,
// "Continuing shortly" get no card and ring nothing; a placeholder made before the status showed goes without ringing.
func TestUsageLimitWaitMakesNoScreenCard(t *testing.T) {
	for _, name := range []string{"claude-limit-auto-continue-56.txt", "claude-limit-continuing-shortly-56.txt"} {
		ft, n := newCardFleet(t, false)
		shortScreenUpgrade(ft.s)
		n.setScreen(limitScreen(t, name))
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		if got, _ := waitCards(ft.s, 1, 300*time.Millisecond); len(got) != 0 {
			t.Fatalf("%s: cards %v", name, got)
		}
		n.setScreen("  ✢ Percolating…\n")
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		if got, _ := waitCards(ft.s, 1, 2*time.Second); got["scr_mac_s1"] == "" {
			t.Fatalf("%s: no placeholder %v", name, got)
		}
		n.setScreen(limitScreen(t, name))
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, 1500*time.Millisecond); len(pushes) != 0 || len(pendingIDs(ft.s)) != 0 {
			t.Fatalf("%s: pushes %d, cards %v", name, len(pushes), pendingIDs(ft.s))
		}
	}
}
