package node

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestOSC7501GatesClaudeDialogPolling(t *testing.T) {
	n, hc := hcSession(t)
	const pane = "herdr-core:t1"
	permission := screenFixture(t, "claude-2.1.316-danger-rm-120.txt")
	hc.setScreen("t1", permission)
	setStatus := func(state, kind string) {
		t.Helper()
		terminal := hcTerminal("t1", "claude-code", state, 4242, "claude", hcCwd, "", "", "")
		if state == "" {
			terminal["status"] = nil
		} else {
			terminal["status"].(map[string]any)["kind"] = kind
		}
		hc.setTerminals(terminal)
		if err := n.refreshHosts(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	row := func() proto.Session {
		return byID(n.sessionList(t.Context(), false))[sidA]
	}
	waitRead := func() {
		t.Helper()
		eventually(t, "dialog read finished", func() bool {
			n.dialogs.mu.Lock()
			defer n.dialogs.mu.Unlock()
			p := n.dialogs.m[pane]
			return p != nil && !p.reading
		})
	}
	age := func(d time.Duration) {
		t.Helper()
		n.dialogs.mu.Lock()
		defer n.dialogs.mu.Unlock()
		p := n.dialogs.m[pane]
		if p == nil || p.reading {
			t.Fatalf("no resting probe to age: %+v", p)
		}
		p.at = time.Now().Add(-d)
	}

	setStatus("working", "")
	if s := row(); s.Status != proto.StatusWorking {
		t.Fatalf("working row = %+v", s)
	}
	setStatus("idle", "")
	row()
	age(paneDialogEvery)
	if s := row(); s.Status != proto.StatusIdle || len(hc.trace("terminal.read")) != 0 {
		t.Fatalf("idle row = %+v, reads = %v", s, hc.trace("terminal.read"))
	}
	for _, tc := range []struct{ kind, text, question string }{
		{"permission", permission, "Do you want to proceed?"},
		{"question", screenFixture(t, "claude-2.1.316-questions-single-100.txt"), "示例一：先发哪个环境？"}, // i18n-ignore
	} {
		hc.setScreen("t1", tc.text)
		setStatus("blocked", tc.kind)
		if s := row(); s.Status != proto.StatusBlocked {
			t.Fatalf("%s row = %+v", tc.kind, s)
		}
		waitRead()
		if s := row(); s.AttentionReason != tc.question || len(hc.trace("terminal.read")) != 1 {
			t.Fatalf("%s: reason %q, reads = %v", tc.kind, s.AttentionReason, hc.trace("terminal.read"))
		}
		text, _, err := n.screen(t.Context(), sidA, screen.DialogLines, "visible", false)
		dialog := screen.ParseDialog(text)
		if err != nil || dialog == nil || dialog.Question != tc.question || len(dialog.Options) < 2 {
			t.Fatalf("%s options: %+v, %v", tc.kind, dialog, err)
		}
		hc.reset()
	}

	// A resting reporter may still have an unreported terminal-only notice.
	const notice = "We're changing auto mode to no longer charge for classifier requests in Claude Code."
	hc.setScreen("t1", screenFixture(t, "claude-2.1.309-auto-mode-notice-120.txt"))
	setStatus("done", "")
	if s := row(); s.AttentionReason != "" {
		t.Fatalf("old question leaked into resting row: %+v", s)
	}
	age(oscRestingDialogEvery)
	row()
	waitRead()
	if s := row(); s.Status != proto.StatusBlocked || s.AttentionReason != notice {
		t.Fatalf("terminal-only notice: %+v", s)
	}

	// An invalid or cleared report restores the ordinary cadence.
	for _, state := range []string{"future", ""} {
		setStatus("idle", "")
		row()
		setStatus(state, "")
		row()
		hc.reset()
		age(paneDialogEvery)
		row()
		waitRead()
		if s := row(); s.AttentionReason != notice || len(hc.trace("terminal.read")) != 1 {
			t.Fatalf("fallback (%q): reason %q, reads = %v", state, s.AttentionReason, hc.trace("terminal.read"))
		}
	}
}

func TestOSC7501DiscardsReadFromPreviousBlock(t *testing.T) {
	n, hc := hcSession(t)
	const pane = "herdr-core:t1"
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	old := screenFixture(t, "claude-2.1.316-danger-rm-120.txt")
	hc.handle("terminal.read", func(map[string]any) any {
		close(started)
		<-release
		return map[string]string{"text": old}
	})
	a := host.Agent{Agent: "claude", PaneID: pane, OSC7501: &dialogwire.OSC7501Status{
		State: dialogwire.OSC7501Blocked, Kind: dialogwire.OSC7501Permission, Authoritative: true,
	}}
	n.claudeDialogOn(sidA, a, false)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked report did not start a read")
	}
	n.dialogs.mu.Lock()
	p := n.dialogs.m[pane]
	n.dialogs.mu.Unlock()
	a.OSC7501 = &dialogwire.OSC7501Status{State: dialogwire.OSC7501Idle, Authoritative: true}
	n.claudeDialogOn(sidA, a, true)
	unblock()
	eventually(t, "previous read finished", func() bool {
		n.dialogs.mu.Lock()
		defer n.dialogs.mu.Unlock()
		return !p.reading
	})
	if head := n.claudeDialogOn(sidA, a, true); head != "" {
		t.Fatalf("old block supplied a dialog after idle: %q", head)
	}
}

// #2553: Claude Code 2.1.309's auto mode notice held three terminals while herdr called the agents done, so they
// were listed as "Unread". A resting Claude whose screen shows a dialog is now blocked, the dialog's first line its
// reason; once the dialog is gone it is done again.
func TestADialogOnARestingClaudeNeedsYou(t *testing.T) {
	old := paneDialogEvery
	paneDialogEvery = 0
	t.Cleanup(func() { paneDialogEvery = old })
	const id = "0d000000-0000-4000-8000-000000002553"
	f := &fakePane{screens: []string{screenFixture(t, "claude-2.1.309-auto-mode-notice-120.txt"),
		screenFixture(t, "claude-2.1.312-empty-162.txt")}}
	n, _ := testNode(t)
	n.hosts = herdrHosts(f.serve(t))
	seedLiveAgents(n, map[string]host.Agent{id: {Agent: "claude", PaneID: "w1:p1", Cwd: "/work/repo", AgentStatus: proto.StatusDone}})
	row := func() proto.Session {
		for _, s := range n.sessionList(context.Background(), false) {
			if s.SessionID == id {
				return s
			}
		}
		t.Fatal("no row")
		return proto.Session{}
	}
	waitRow := func(status string) proto.Session {
		t.Helper()
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if s := row(); s.Status == status {
				return s
			}
		}
		t.Fatalf("never %s: %+v", status, row())
		return proto.Session{}
	}
	s := waitRow(proto.StatusBlocked)
	if want := "We're changing auto mode to no longer charge for classifier requests in Claude Code."; s.AttentionReason != want {
		t.Fatalf("reason %q", s.AttentionReason)
	}
	f.mu.Lock()
	f.state = 1 // closed at the computer
	f.mu.Unlock()
	if s := waitRow(proto.StatusDone); s.AttentionReason != "" {
		t.Fatalf("reason left %q", s.AttentionReason)
	}

	// A working Claude's screen is not read for a dialog; neither is one Persona drives itself (a picker it opened).
	n.forgetDialog("w1:p1")
	looked := func() bool {
		n.dialogs.mu.Lock()
		defer n.dialogs.mu.Unlock()
		_, ok := n.dialogs.m["w1:p1"]
		return ok
	}
	seedLiveAgent(n, id, host.Agent{Agent: "claude", PaneID: "w1:p1", Cwd: "/work/repo", AgentStatus: proto.StatusWorking})
	if row(); looked() {
		t.Fatal("read a working agent's screen for a dialog")
	}
	seedLiveAgent(n, id, host.Agent{Agent: "claude", PaneID: "w1:p1", Cwd: "/work/repo", AgentStatus: proto.StatusDone})
	n.driving = map[string]bool{id: true}
	if s := row(); looked() || s.Status == proto.StatusBlocked {
		t.Fatalf("read a driven agent's screen for a dialog: %s", s.Status)
	}
}

// A new agent whose first message a dialog of Claude's own kept out is listed with that dialog, not only the generic
// sentence: the lost first message marked the row blocked before the dialog check asked whether its Claude rests, so its
// screen was never read. Every lost-first sentence; with the dialog gone, the sentence is what the row says.
func TestALostFirstMessageIsListedWithItsDialog(t *testing.T) {
	old := paneDialogEvery
	paneDialogEvery = 0
	t.Cleanup(func() { paneDialogEvery = old })
	const id = "0d000000-0000-4000-8000-000000003082"
	const dialog = "We're changing auto mode to no longer charge for classifier requests in Claude Code."
	for _, why := range []string{lostDialog, lostDraft, lostNoBox, lostTimeout} {
		f := &fakePane{screens: []string{screenFixture(t, "claude-2.1.309-auto-mode-notice-120.txt"),
			screenFixture(t, "claude-2.1.312-empty-162.txt")}}
		n, _ := testNode(t)
		n.hosts = herdrHosts(f.serve(t))
		seedLiveAgents(n, map[string]host.Agent{id: {Agent: "claude", PaneID: "w1:p1", Cwd: "/work/repo", AgentStatus: proto.StatusIdle}})
		n.lostFirst.set(id, why, time.Now())
		waitReason := func(want string) {
			t.Helper()
			var s proto.Session
			for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				for _, r := range n.sessionList(context.Background(), false) {
					if r.SessionID == id {
						s = r
					}
				}
				if s.Status == proto.StatusBlocked && s.AttentionReason == want {
					return
				}
			}
			t.Fatalf("%.12s…: never blocked with %q: %s %q", why, want, s.Status, s.AttentionReason)
		}
		waitReason(dialog)
		f.mu.Lock()
		f.state = 1 // closed at the computer; the message is still not in
		f.mu.Unlock()
		waitReason(why)
	}
}

// dismiss_notice closes a notice Enter only closes, then the send goes on; without it, or for any other dialog,
// the send is refused with the dialog's first line and nothing is pressed.
func TestDismissNoticeClosesOnlyNotices(t *testing.T) {
	old := noticeSettle
	noticeSettle = 0
	t.Cleanup(func() { noticeSettle = old })
	notice := screenFixture(t, "claude-2.1.309-auto-mode-notice-120.txt")
	empty := screenFixture(t, "claude-2.1.312-empty-162.ansi")
	ctx := context.Background()

	f := &fakePane{screens: []string{notice, empty}}
	n := &Node{hosts: herdrHosts(f.serve(t))}
	code, data := refusalOf(t, n.checkPaneFor(ctx, "w1:p1", "claude", sendOpts{}))
	if code != "dialog_open" || data["notice"] != true || data["delivered"] != "none" ||
		data["dialog"] != "We're changing auto mode to no longer charge for classifier requests in Claude Code." || len(f.keys) != 0 {
		t.Fatalf("without dismiss_notice: %s %v keys %v", code, data, f.keys)
	}
	// A dialog an allow left on the terminal: the screen may still show the notice it replaced.
	n.allowed.m = map[string]*allowWatch{sidA: {pane: "w1:p1", head: "Dangerous rm operation"}}
	opts := sendOpts{DismissNotice: true, lockedSession: sidA}
	if code, _ := refusalOf(t, n.checkPaneFor(ctx, "w1:p1", "claude", opts)); code != "dialog_open" || len(f.keys) != 0 {
		t.Fatalf("with another dialog known to wait: %s keys %v", code, f.keys)
	}
	n.allowed.m[sidA].head = screen.DialogHead(notice) // the notice itself is what it left
	if err := n.checkPaneFor(ctx, "w1:p1", "claude", opts); err != nil {
		t.Fatalf("with dismiss_notice: %v", err)
	}
	if len(f.keys) != 1 || len(f.keys[0]) != 1 || f.keys[0][0] != "enter" {
		t.Fatalf("keys %v", f.keys)
	}

	for _, name := range []string{"claude-2.1.312-trust-162.ansi", "claude-2.1.312-model-picker-162.ansi", "claude-2.1.316-danger-rm-120.txt"} {
		g := &fakePane{screens: []string{screenFixture(t, name), empty}}
		m := &Node{hosts: herdrHosts(g.serve(t))}
		code, data := refusalOf(t, m.checkPaneFor(ctx, "w1:p1", "claude", sendOpts{DismissNotice: true}))
		if code != "dialog_open" || data["notice"] != false || data["dialog"] == nil || len(g.keys) != 0 {
			t.Fatalf("%s: %s %v keys %v", name, code, data, g.keys)
		}
	}
}

// An upgrade notice above Claude's bottom status row is still closed once before the send; without dismiss_notice it
// refuses as a notice and presses nothing.
func TestDismissNoticeClosesNoticeAboveAStatusRow(t *testing.T) {
	old := noticeSettle
	noticeSettle = 0
	t.Cleanup(func() { noticeSettle = old })
	notice := screenFixture(t, "claude-2.1.358-upgrade-notice-status-120.txt")
	f := &fakePane{screens: []string{notice, screenFixture(t, "claude-2.1.312-empty-162.ansi")}}
	n := &Node{hosts: herdrHosts(f.serve(t))}
	code, data := refusalOf(t, n.checkPaneFor(context.Background(), "w1:p1", "claude", sendOpts{}))
	if code != "dialog_open" || data["notice"] != true || len(f.keys) != 0 {
		t.Fatalf("without dismiss_notice: %s %v keys %v", code, data, f.keys)
	}
	if err := n.checkPaneFor(context.Background(), "w1:p1", "claude", sendOpts{DismissNotice: true}); err != nil {
		t.Fatalf("with dismiss_notice: %v", err)
	}
	if len(f.keys) != 1 || len(f.keys[0]) != 1 || f.keys[0][0] != "enter" {
		t.Fatalf("keys %v", f.keys)
	}
}

// A notice Enter does not close (or Claude is slow to redraw) is pressed once, not again: a second Enter would land
// in Claude's input box and send its suggestion. The send is refused.
func TestDismissNoticePressesEnterOnce(t *testing.T) {
	old := noticeSettle
	noticeSettle = 50 * time.Millisecond
	t.Cleanup(func() { noticeSettle = old })
	f := &fakePane{screens: []string{screenFixture(t, "claude-2.1.309-auto-mode-notice-120.txt")}} // stays on screen
	n := &Node{hosts: herdrHosts(f.serve(t))}
	code, data := refusalOf(t, n.checkPaneFor(context.Background(), "w1:p1", "claude", sendOpts{DismissNotice: true}))
	if code != "dialog_open" || data["notice"] != true {
		t.Fatalf("%s %v", code, data)
	}
	if len(f.keys) != 1 {
		t.Fatalf("pressed %v", f.keys)
	}
}

// #2872: the answer Claude leaves above a notice is often a numbered list ("I'll do three things: 1. … 2. …"). Its
// numbers are the conversation's, not the notice's options: dismiss_notice still closes the notice with one Enter and
// the send goes on instead of being refused with notice:false.
func TestDismissNoticeUnderANumberedAnswer(t *testing.T) {
	old := noticeSettle
	noticeSettle = 0
	t.Cleanup(func() { noticeSettle = old })
	notice := strings.Replace(screenFixture(t, "claude-2.1.309-auto-mode-notice-120.txt"), "⏺ All 48 tests pass.",
		"⏺ I'll do three things:\n  1. Fix the race in the watcher\n  2. Add a regression test\n  3. Push the branch", 1)
	f := &fakePane{screens: []string{notice, screenFixture(t, "claude-2.1.312-empty-162.ansi")}}
	n := &Node{hosts: herdrHosts(f.serve(t))}
	if err := n.checkPaneFor(context.Background(), "w1:p1", "claude", sendOpts{DismissNotice: true}); err != nil {
		t.Fatalf("the notice under a numbered answer was not closed: %v", err)
	}
	if len(f.keys) != 1 || len(f.keys[0]) != 1 || f.keys[0][0] != "enter" {
		t.Fatalf("keys %v", f.keys)
	}
}
