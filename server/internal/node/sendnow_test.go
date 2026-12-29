package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit"
)

// claudeScreen is a Claude Code screen read off a real pane (testdata/claude-<version>-<what>.txt).
func claudeScreen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "claude-"+name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// queueHost shows its scrolled screen, if any, until ctrl+end is pressed, then its queued screen (testkit.ClaudeQueuedScreen when
// none is given) until a send-now key is pressed (unless stuck), then the screen with nothing queued.
type queueHost struct {
	bareHost
	mu        sync.Mutex
	scrolled  string
	atEnd     bool
	queued    string
	sent      bool
	stuck     bool
	first     string
	afterKeys func()
	ansi      string
}

func (h *queueHost) Read(_ context.Context, _ host.PaneRef, opts host.ReadOpts) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if opts.ANSI && h.ansi != "" {
		return h.ansi, nil
	}
	if h.first != "" {
		return h.first, nil
	}
	if h.scrolled != "" && !h.atEnd {
		return h.scrolled, nil
	}
	if h.sent && !h.stuck {
		return testkit.ClaudeIdleScreen, nil
	}
	if h.queued != "" {
		return h.queued, nil
	}
	return testkit.ClaudeQueuedScreen, nil
}

func (h *queueHost) SendKeys(ctx context.Context, p host.PaneRef, keys ...string) error {
	h.mu.Lock()
	for _, k := range keys {
		if k == "ctrl+end" {
			h.atEnd = true
		} else {
			h.sent = true
		}
	}
	h.mu.Unlock()
	if h.afterKeys != nil {
		h.afterKeys()
	}
	return h.bareHost.SendKeys(ctx, p, keys...)
}

func TestAutomaticClaudeSendNowOwnsOneMessageAndRequiresAbsorptionReceipt(t *testing.T) {
	old := sendNowWait
	sendNowWait = 350 * time.Millisecond
	t.Cleanup(func() { sendNowWait = old })
	for _, outcome := range []string{"confirmed", "other queued input", "unknown hint", "unsafe hint", "local draft", "wrong screen", "lost receipt", "wrong receipt", "old receipt"} {
		t.Run(outcome, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			lines := []string{`{"type":"queue-operation","operation":"enqueue","content":"follow-up"}`}
			if outcome == "other queued input" {
				lines = append(lines, `{"type":"queue-operation","operation":"enqueue","content":"local user's draft"}`)
			}
			if outcome == "old receipt" {
				lines = append(lines, `{"type":"queue-operation","operation":"remove","reason":"absorbed_mid_turn","content":"follow-up"}`, lines[0])
			}
			writeLines(t, path, lines)
			ownScreen := strings.ReplaceAll(testkit.ClaudeQueuedScreenCtrlEnter, "Also say the word pineapple at the end.", "follow-up")
			h := &queueHost{bareHost: bareHost{kind: host.Orca}, queued: ownScreen, ansi: strings.ReplaceAll(ownScreen, "❯ Press up to edit queued messages", "❯ \x1b[2mPress up to edit queued messages\x1b[22m")}
			if outcome == "local draft" {
				h.ansi = strings.ReplaceAll(h.ansi, "\x1b[2mPress up to edit queued messages\x1b[22m", "local draft")
			}
			if outcome == "wrong screen" {
				h.ansi = strings.ReplaceAll(h.ansi, "follow-up", "another message")
			}
			if outcome == "unknown hint" {
				h.first = testkit.ClaudeQueuedScreenNoHint
				h.ansi = strings.ReplaceAll(h.ansi, "ctrl+enter to send now", "native action unavailable")
			}
			if outcome == "unsafe hint" {
				h.ansi = strings.ReplaceAll(h.ansi, "ctrl+enter to send now", "ctrl+c to send now")
			}
			h.afterKeys = func() {
				if outcome == "confirmed" {
					appendLine(t, path, `{"type":"queue-operation","operation":"remove","reason":"absorbed_mid_turn","content":"follow-up"}`)
				}
				if outcome == "wrong receipt" {
					appendLine(t, path, `{"type":"queue-operation","operation":"remove","reason":"absorbed_mid_turn","content":"another message"}`)
				}
			}
			n := &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "orca:t1:l1"}}, nil), paths: map[string]string{"s1": path}, metas: map[string]quickMeta{}, bgScans: map[string]*bgScan{}}
			err := n.sendQueuedNowAt(t.Context(), "s1", "follow-up")
			switch outcome {
			case "confirmed":
				if err != nil || len(h.keys) != 1 {
					t.Fatalf("native delivery: %v keys=%v", err, h.keys)
				}
				_ = n.sendQueuedNowAt(t.Context(), "s1", "follow-up")
				if len(h.keys) != 1 {
					t.Fatal("duplicate native delivery")
				}
			case "other queued input", "unknown hint", "unsafe hint", "local draft", "wrong screen":
				if err == nil || maybeDelivered(err) || len(h.keys) != 0 {
					t.Fatalf("unsafe preflight: %v keys=%v", err, h.keys)
				}
			default:
				if err == nil || !maybeDelivered(err) || len(h.keys) != 1 {
					t.Fatalf("uncertain receipt: %v keys=%v", err, h.keys)
				}
			}
		})
	}
}

// Send now presses Claude Code's own send-now only while its screen offers it, the keys its hint names, and is done
// when the queue is gone.
func TestSendQueuedNow(t *testing.T) {
	defer func(d time.Duration) { sendNowWait = d }(sendNowWait)
	sendNowWait = 600 * time.Millisecond
	node := func(h *queueHost, agent string) *Node {
		return &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: agent, PaneID: "orca:t1:l1"}}, nil), paths: map[string]string{}, metas: map[string]quickMeta{}, bgScans: map[string]*bgScan{}}
	}

	for screen, want := range map[string]string{
		testkit.ClaudeQueuedScreen:                "ctrl+x ctrl+s",
		testkit.ClaudeQueuedScreenCtrlEnter:       "ctrl+enter",
		testkit.ClaudeQueuedScreenQueuedLabel:     "ctrl+enter",
		claudeScreen(t, "2.1.321-send-now-herdr"): "ctrl+enter",
		claudeScreen(t, "2.1.321-send-now-tmux"):  "ctrl+x ctrl+s",
		claudeScreen(t, "2.1.326-send-now-herdr"): "ctrl+enter",
		// another binding, as the hint names it: pressed as named
		"❯ Also run the linter.\n  ctrl+x ctrl+q to send now\n❯ Press up to edit queued messages": "ctrl+x ctrl+q",
	} {
		h := &queueHost{bareHost: bareHost{kind: host.Orca}, queued: screen}
		if err := node(h, "claude").sendQueuedNow(context.Background(), "s1"); err != nil {
			t.Fatalf("send now with %q: %v", want, err)
		}
		if got := strings.Join(h.keys, " "); got != want {
			t.Fatalf("keys %q, want the hint's %q", got, want)
		}
	}

	// nothing queued on the screen (the queue was taken a moment ago): no key at all
	h := &queueHost{bareHost: bareHost{kind: host.Orca}, first: testkit.ClaudeIdleScreen}
	if err := node(h, "claude").sendQueuedNow(context.Background(), "s1"); refusalCode(err) != "nothing_queued" || len(h.keys) != 0 {
		t.Fatalf("nothing queued: %v, keys %q", err, h.keys)
	}

	// Antigravity CLI (agy): recognizes "(alt+m to send immediately)" and dispatches alt+m
	const agyQueuedScreen = "  Working on tests...\n\nCheck the linter output... (alt+m to send immediately)\n────────────────────────────────────────"
	h = &queueHost{bareHost: bareHost{kind: host.Orca}, queued: agyQueuedScreen}
	if err := node(h, agyAgent).sendQueuedNow(context.Background(), "s1"); err != nil {
		t.Fatalf("agy send now: %v", err)
	}
	if got := strings.Join(h.keys, " "); got != "alt+m" {
		t.Fatalf("agy keys %q, want alt+m", got)
	}

	// not a Claude or agy: refused before looking
	h = &queueHost{bareHost: bareHost{kind: host.Orca}}
	if err := node(h, "codex").sendQueuedNow(context.Background(), "s1"); refusalCode(err) != "send_now_unsupported" || len(h.keys) != 0 {
		t.Fatalf("codex: %v, keys %q", err, h.keys)
	}

	// the key went in and the queue stays on the screen: in doubt, delivery unknown
	h = &queueHost{bareHost: bareHost{kind: host.Orca}, stuck: true}
	err := node(h, "claude").sendQueuedNow(context.Background(), "s1")
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "send_now_in_doubt" || !strings.Contains(string(re.Data), `"delivered":"unknown"`) {
		t.Fatalf("stuck: %v", err)
	}
}

// A queue whose send-now hint Persona can't press is refused as unrecognized, with nothing pressed and no word of
// updating Claude Code: a hint naming keys a terminal can't send, or only a click, is quoted, and a queue the
// transcript has with no hint on the screen is refused the same way.
func TestSendQueuedNowUnrecognized(t *testing.T) {
	node := func(h *queueHost) *Node {
		return &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "orca:t1:l1"}}, nil), paths: map[string]string{}, metas: map[string]quickMeta{}, bgScans: map[string]*bgScan{}}
	}

	h := &queueHost{bareHost: bareHost{kind: host.Orca}, first: testkit.ClaudeQueuedScreenOtherKeys}
	err := node(h).sendQueuedNow(context.Background(), "s1")
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "send_now_unrecognized" || len(h.keys) != 0 {
		t.Fatalf("other keys: %v, keys %q", err, h.keys)
	}
	if !strings.Contains(re.Message, `"cmd+enter to send now"`) || strings.Contains(re.Message, "update") {
		t.Fatalf("message %q should quote the hint and not ask for an update", re.Message)
	}
	if !strings.Contains(string(re.Data), `"delivered":"none"`) {
		t.Fatalf("data %s", re.Data)
	}

	h = &queueHost{bareHost: bareHost{kind: host.Orca}, first: "❯ Also run the linter at the end.\n  click to send now"}
	err = node(h).sendQueuedNow(context.Background(), "s1")
	if !errors.As(err, &re) || re.Code != "send_now_unrecognized" || len(h.keys) != 0 || !strings.Contains(re.Message, `"click to send now"`) {
		t.Fatalf("a click: %v, keys %q", err, h.keys)
	}

	h = &queueHost{bareHost: bareHost{kind: host.Orca}, first: testkit.ClaudeQueuedScreenNoHint}
	n := node(h)
	p := filepath.Join(t.TempDir(), "s1.jsonl")
	writeLines(t, p, []string{`{"type":"queue-operation","operation":"enqueue","content":"Also run the linter at the end."}`})
	n.paths["s1"] = p
	err = n.sendQueuedNow(context.Background(), "s1")
	if !errors.As(err, &re) || re.Code != "send_now_unrecognized" || len(h.keys) != 0 || strings.Contains(re.Message, "update") {
		t.Fatalf("no hint, queued in the transcript: %v, keys %q", err, h.keys)
	}

	// the same screen with the transcript's queue empty: nothing queued, not unrecognized
	writeLines(t, p, []string{`{"type":"queue-operation","operation":"enqueue","content":"x"}`, `{"type":"queue-operation","operation":"remove","content":"x"}`})
	h = &queueHost{bareHost: bareHost{kind: host.Orca}, first: testkit.ClaudeQueuedScreenNoHint}
	n = node(h)
	n.paths["s1"] = p
	if err := n.sendQueuedNow(context.Background(), "s1"); refusalCode(err) != "nothing_queued" || len(h.keys) != 0 {
		t.Fatalf("no hint, nothing in the transcript: %v, keys %q", err, h.keys)
	}
}

// A fullscreen Claude Code scrolled up has its queued message and hint off screen (#4537, the screens read off
// 2.1.321): the node scrolls back to the end with Claude Code's own key, finds the hint there and presses its keys.
// When the end shows no hint either, nothing but the scroll key went in.
func TestSendQueuedNowScrolledUp(t *testing.T) {
	defer func(d, s time.Duration) { sendNowWait, sendNowScrollWait = d, s }(sendNowWait, sendNowScrollWait)
	sendNowWait, sendNowScrollWait = 600*time.Millisecond, 300*time.Millisecond
	node := func(h *queueHost) *Node {
		return &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "orca:t1:l1"}}, nil), paths: map[string]string{}, metas: map[string]quickMeta{}, bgScans: map[string]*bgScan{}}
	}
	scrolled := claudeScreen(t, "2.1.321-send-now-scrolled")
	if hint, _ := nodekit.SendNowOffer(scrolled); hint != "" {
		t.Fatalf("the scrolled screen has no hint, got %q", hint)
	}

	h := &queueHost{bareHost: bareHost{kind: host.Orca}, scrolled: scrolled, queued: claudeScreen(t, "2.1.321-send-now-back-at-end")}
	if err := node(h).sendQueuedNow(context.Background(), "s1"); err != nil {
		t.Fatalf("scrolled up: %v", err)
	}
	if got := strings.Join(h.keys, " "); got != "ctrl+end ctrl+enter" {
		t.Fatalf("keys %q, want the scroll back, then the hint's ctrl+enter", got)
	}

	// macOS names no key in the pill: Claude Code's own ctrl+end all the same
	mac := strings.Replace(scrolled, "Jump to bottom (ctrl+End) ↓", "Jump to bottom (click) ↓", 1)
	h = &queueHost{bareHost: bareHost{kind: host.Orca}, scrolled: mac, queued: claudeScreen(t, "2.1.321-send-now-back-at-end")}
	if err := node(h).sendQueuedNow(context.Background(), "s1"); err != nil || strings.Join(h.keys, " ") != "ctrl+end ctrl+enter" {
		t.Fatalf("macOS pill: %v, keys %q", err, h.keys)
	}

	// older output scrolled into view quotes a hint: not the queue's, the one at the end is pressed
	quoting := strings.Replace(scrolled, "  Ran 1 shell command", "  ⎿  ctrl+x ctrl+q to send now", 1)
	if hint, _ := nodekit.SendNowOffer(quoting); hint != "ctrl+x ctrl+q to send now" {
		t.Fatalf("the quoting screen should hold a hint-shaped line, got %q", hint)
	}
	h = &queueHost{bareHost: bareHost{kind: host.Orca}, scrolled: quoting, queued: claudeScreen(t, "2.1.321-send-now-back-at-end")}
	if err := node(h).sendQueuedNow(context.Background(), "s1"); err != nil || strings.Join(h.keys, " ") != "ctrl+end ctrl+enter" {
		t.Fatalf("a quoted hint above: %v, keys %q", err, h.keys)
	}

	// still no hint at the end, with the queue in the transcript: refused, only the scroll key pressed
	h = &queueHost{bareHost: bareHost{kind: host.Orca}, first: scrolled}
	n := node(h)
	p := filepath.Join(t.TempDir(), "s1.jsonl")
	writeLines(t, p, []string{`{"type":"queue-operation","operation":"enqueue","content":"third queued probe: reply THIRD-OK"}`})
	n.paths["s1"] = p
	if err := n.sendQueuedNow(context.Background(), "s1"); refusalCode(err) != "send_now_unrecognized" || strings.Join(h.keys, " ") != "ctrl+end" {
		t.Fatalf("no hint at the end: %v, keys %q", err, h.keys)
	}
}
