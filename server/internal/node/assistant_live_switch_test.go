//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
	"pgregory.net/rapid"
)

// liveSwitchStart is a conversation idle on fakeCLI, started on model m1 at process fingerprint proc.
func liveSwitchStart(t *testing.T) (*cliFixture, string, *assistantProc) {
	t.Helper()
	f := cliTestBash(t)
	modelProbeCache.Lock()
	for _, m := range []string{"m1", "m2"} {
		modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "default", "", modelExecution{Model: "m1", Fingerprint: "fp-m1", ProcFingerprint: "proc"})
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	return f, id, f.proc(id)
}

func queueConversationEdit(t *testing.T, n *Node, id, mode, effort string) {
	t.Helper()
	_, changed, kind, err := n.setModelAndModes(t.Context(), id, "", mode, effort, false, nil)
	if err != nil || !changed || kind != "queued" {
		t.Fatalf("edit %s/%s: changed=%t applied=%q err=%v", mode, effort, changed, kind, err)
	}
}

func liveClaude(t *testing.T) testkit.ClaudeConversation {
	t.Helper()
	f, id, p := liveSwitchStart(t)
	return conversationControls(t, f, id, p)
}

func conversationControls(t *testing.T, f *cliFixture, id string, p *assistantProc) testkit.ClaudeConversation {
	t.Helper()
	n := f.n
	return testkit.ClaudeConversation{
		ID:          id,
		Cwd:         p.cwd,
		Dir:         f.dir,
		File:        f.file,
		Starts:      f.starts,
		Alive:       p.alive,
		Idle:        func() { f.idle(t, id) },
		SameProcess: func() bool { return f.proc(id) == p },
		ProcessModel: func() (string, string) {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.model.Model, p.effort
		},
		Busy: func(busy bool) {
			p.mu.Lock()
			p.busy = busy
			p.mu.Unlock()
		},
		PendingApproval: func(pending bool) {
			n.agyIdleMu.Lock()
			defer n.agyIdleMu.Unlock()
			if pending {
				n.pendingIxSessions = map[string]bool{id: true}
			} else {
				delete(n.pendingIxSessions, id)
			}
		},
		PendingFailed: func() bool {
			_, _, failed := n.assistantExec().PendingModes(id)
			return failed
		},
		Wait: cliWait,
		Row:  func() testkit.ClaudeModeRow { return observedModes(f.session(t, id)) },
		State: func() testkit.ClaudeState {
			st, _ := n.state.get(id)
			return testkit.ClaudeState{
				Model: st.Model, AppMode: st.AppMode,
				AppEffort: st.AppEffort, AppModeExplicit: st.AppModeExplicit,
			}
		},
		ControlTranscript: func() { controlTranscript(t, f, id) },
		ControlFile:       func(name, contents string) { controlFile(t, f, name, contents) },
		CheckState:        func(mode, effort string) { checkControlState(t, f, id, mode, effort) },
		Queue:             func(mode, effort string) { queueConversationEdit(t, n, id, mode, effort) },
		Apply: func(mode, effort string) (string, error) {
			_, _, applied, err := n.setModelAndModes(t.Context(), id, "", mode, effort, false, nil)
			return applied, err
		},
		Send: func(ctx context.Context, cwd, text, mode, effort string, opts ...testkit.ClaudeExecution) error {
			var options []modelExecution
			for _, opt := range opts {
				options = append(options, modelExecution{
					Model: opt.Model, Effort: opt.Effort, UseEffort: opt.UseEffort,
					Fingerprint: opt.Fingerprint, ProcFingerprint: opt.ProcFingerprint,
				})
			}
			_, err := n.assistantSend(ctx, id, cwd, "claude", text, nil, mode, effort, options...)
			return err
		},
	}
}

func TestLiveSwitchModelAndEffortInTheRunningProcess(t *testing.T) {
	testkit.CheckLiveSwitchModelAndEffortInTheRunningProcess(t, liveClaude)
}

func TestLiveSwitchFallsBackToARestart(t *testing.T) {
	testkit.CheckLiveSwitchFallsBackToARestart(t, liveClaude)
}

// With a hub that sends ProcRev, the process key leaves the model list but keeps what the model in use takes of it.
func TestProcessKeySplitsTheCatalogRevision(t *testing.T) {
	n, _ := testNode(t)
	base := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "m", ProcRev: "r1", Rev: "1",
		Models: []proto.ProviderModel{{ID: "m", ContextWindow: 200000}, {ID: "big", ContextWindow: 1000000}}}
	n.setManaged([]proto.ManagedLauncher{base})
	opt := modelExecution{Model: "m", Fingerprint: "b"}
	plain, key := n.executionFingerprint("p", opt), n.processKey("p", opt)
	if n.processKey("p", modelExecution{Model: "m", Effort: "high", UseEffort: true, Fingerprint: "b"}) != key {
		t.Fatal("an effort change is in the process key")
	}
	if n.processKey("p", modelExecution{Model: "big", Fingerprint: "b"}) == key {
		t.Fatal("a model with a 1M window shares the 200K one's process key")
	}
	added := base
	added.Rev, added.Models = "2", append(append([]proto.ProviderModel{}, base.Models...), proto.ProviderModel{ID: "new"})
	n.setManaged([]proto.ManagedLauncher{added})
	if n.executionFingerprint("p", opt) != plain || n.processKey("p", opt) != key {
		t.Fatal("a model added to the list restarts a process on another model")
	}
	resized := base
	resized.Rev, resized.Models = "3", []proto.ProviderModel{{ID: "m", ContextWindow: 1000000}}
	n.setManaged([]proto.ManagedLauncher{resized})
	if n.processKey("p", opt) == key {
		t.Fatal("the window of the model in use changed and kept the process")
	}
	moved := base
	moved.ProcRev = "r2"
	n.setManaged([]proto.ManagedLauncher{moved})
	if n.processKey("p", opt) == key {
		t.Fatal("a new ProcRev kept the process")
	}
}

// Explicit small_model / tier routes must stay in modelStartKey even when the session switches to that same model ID,
// so switching claude-sonnet-5-5 -> claude-haiku-5-5 or gemini-4-neon-high -> gemini-4-neon-xhigh hits liveSwitch
// (set_model) instead of drifting processKey and restarting.
func TestModelStartKeyKeepsConfiguredSmallModelRouteAndLiveSwitches(t *testing.T) {
	f := cliTestBash(t)
	f.fakeLaunch(t)
	gw := proto.ManagedLauncher{
		Name:       "gw",
		Kind:       "api",
		API:        "messages",
		BaseURL:    "https://gw.example.com",
		APIKey:     "sk-test",
		Model:      "claude-sonnet-5-5",
		SmallModel: "claude-haiku-5-5",
		ProcRev:    "r1",
		Rev:        "1",
		Models: []proto.ProviderModel{
			{ID: "claude-sonnet-5-5", ContextWindow: 200000},
			{ID: "claude-haiku-5-5", ContextWindow: 200000},
			{ID: "gemini-4-neon-high", ContextWindow: 1000000, MaxOutputTokens: 65536},
			{ID: "gemini-4-neon-xhigh", ContextWindow: 1000000, MaxOutputTokens: 65536},
		},
	}
	f.n.setManaged([]proto.ManagedLauncher{gw})
	modelProbeCache.Lock()
	for _, m := range []string{"claude-sonnet-5-5", "claude-haiku-5-5", "gemini-4-neon-high", "gemini-4-neon-xhigh"} {
		modelProbeCache.results[f.n.home+"\x00gw\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()

	sonnetKey := f.n.processKey("gw", modelExecution{Model: "claude-sonnet-5-5", Fingerprint: "fp-s", ProcFingerprint: "proc"})
	haikuKey := f.n.processKey("gw", modelExecution{Model: "claude-haiku-5-5", Fingerprint: "fp-h", ProcFingerprint: "proc"})
	if sonnetKey != haikuKey {
		t.Fatalf("small_model match drifted processKey: diff=%s", f.n.processKeyDiff("gw", modelExecution{Model: "claude-sonnet-5-5", ProcFingerprint: "proc"}, modelExecution{Model: "claude-haiku-5-5", ProcFingerprint: "proc"}))
	}
	gHighKey := f.n.processKey("gw", modelExecution{Model: "gemini-4-neon-high", Fingerprint: "fp-gh", ProcFingerprint: "proc"})
	gXHighKey := f.n.processKey("gw", modelExecution{Model: "gemini-4-neon-xhigh", Fingerprint: "fp-gx", ProcFingerprint: "proc"})
	if gHighKey != gXHighKey {
		t.Fatalf("same-window folded gemini variants drifted processKey: diff=%s", f.n.processKeyDiff("gw", modelExecution{Model: "gemini-4-neon-high", ProcFingerprint: "proc"}, modelExecution{Model: "gemini-4-neon-xhigh", ProcFingerprint: "proc"}))
	}

	// End-to-end live switch: claude-sonnet-5-5 -> claude-haiku-5-5 -> launcher default "" stays in 1 process.
	cwd := t.TempDir()
	id, err := f.n.assistantSend(context.Background(), "", cwd, "gw", "turn 1", nil, "default", "", modelExecution{Model: "claude-sonnet-5-5", Fingerprint: "fp-s", ProcFingerprint: "proc"})
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p := f.proc(id)
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "gw", "turn 2", nil, "", "", modelExecution{Model: "claude-haiku-5-5", Fingerprint: "fp-h", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("sonnet -> haiku (small_model) restarted process (%d starts)", f.starts())
	}
	// Returning to launcher default "" resolves gw.Model and switches live too.
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "gw", "turn 3", nil, "", "", modelExecution{Model: "", Fingerprint: "fp-def", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("haiku -> launcher default restarted process (%d starts)", f.starts())
	}
	stdin := f.file("stdin.jsonl")
	if !strings.Contains(stdin, `"model":"claude-haiku-5-5"`) || !strings.Contains(stdin, `"model":"claude-sonnet-5-5"`) {
		t.Fatalf("expected set_model requests in stdin: %s", stdin)
	}
}

func foldedEffortFixture(t *testing.T, models []string) testkit.FoldedEffortHarness {
	f := cliTestBash(t)
	modelProbeCache.Lock()
	for _, m := range models {
		modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()
	cwd, id := t.TempDir(), ""
	var first *assistantProc
	return testkit.FoldedEffortHarness{
		Send: func(text, mode, effort, model, specEffort, fp string) error {
			exec := modelExecution{Model: model, Effort: effort, UseEffort: true, Fingerprint: fp, ProcFingerprint: "proc"}
			if specEffort != "" {
				exec = exec.withExec(&proto.ExecTurn{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: specEffort}, WireModel: model})
			}
			gotID, err := f.n.assistantSend(context.Background(), id, cwd, "claude", text, nil, mode, effort, exec)
			if err != nil {
				return err
			}
			id = gotID
			f.idle(t, id)
			if first == nil {
				first = f.proc(id)
			}
			return nil
		},
		Effort:     func() string { _, eff := f.n.modesOf(id); return eff },
		ProcEffort: func() string { p := f.proc(id); p.mu.Lock(); defer p.mu.Unlock(); return p.effort },
		LiveSwitch: func(model, effort, fp string) bool {
			return f.n.liveSwitch(context.Background(), first, "claude", modelExecution{Model: model, Effort: effort, UseEffort: true, Fingerprint: fp, ProcFingerprint: "proc"})
		},
		SameProcess: func() bool { return f.proc(id) == first },
		Starts:      f.starts,
		Stdin:       func() string { return f.file("stdin.jsonl") },
	}
}

func TestFoldedSuffixEffortUpdatesDisplayedEffortWithoutWireControl(t *testing.T) {
	testkit.CheckFoldedSuffixEffortUpdatesDisplayedEffortWithoutWireControl(t, foldedEffortFixture(t, []string{"claude-sonnet-5-5", "gemini-4-neon-high", "gemini-4-neon-xhigh"}))
}

// liveSwitch does not switch a process live (the caller falls back to --resume) for another process's key, a working
// process, or an empty wire model.
func TestLiveSwitchFallsBackWhereItCannotSwitchLive(t *testing.T) {
	f, _, p := liveSwitchStart(t)

	// 1. procKey mismatch.
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "other"}) {
		t.Fatal("procKey mismatch should not live switch")
	}

	// 2. a working process.
	p.mu.Lock()
	p.busy = true
	p.mu.Unlock()
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "proc"}) {
		t.Fatal("working process should not live switch")
	}
	p.mu.Lock()
	p.busy = false
	p.mu.Unlock()

	// 3. empty wire model (unmanaged launcher default "").
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "", Fingerprint: "fp-def", ProcFingerprint: "proc"}) {
		t.Fatal("empty wire model should not live switch")
	}
}

func TestLiveSwitchClearsEffortBackToAuto(t *testing.T) {
	testkit.CheckLiveSwitchClearsEffortBackToAuto(t, foldedEffortFixture)
}

func TestConversationModesRespectPendingApproval(t *testing.T) {
	f := cliTestBash(t)
	n := f.n
	id, err := n.assistantSend(t.Context(), "", t.TempDir(), "claude", "one", nil, proto.ModeDefault, "medium", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	controlTranscript(t, f, id)
	p := f.proc(id)
	testkit.CheckConversationModesRespectPendingApproval(t, conversationControls(t, f, id, p))
}

// codexModesFixture is a Codex conversation whose turn "active" runs. No settle timer looks at it.
func codexModesFixture(t *testing.T) (*Node, *assistantProc, *codexConn, *fakeAppServer) {
	t.Helper()
	n := codexTestNode(t)
	withFakeHub(t, n)
	p, c, f := newFakeCodex(t, n, t.TempDir())
	p.id, c.threadID, c.turnID = testThread, testThread, "active"
	p.born, p.settleArmed = time.Now().Add(-time.Hour), true
	p.model = modelExecution{Model: "selected", UseEffort: true, Effort: "low"}
	c.models = map[string]codexModelEfforts{"selected": {levels: []string{"low", "high"}}}
	n.state.put(testThread, sessionState{Launcher: "codex", Cwd: p.cwd, OriginKnown: true, AppMode: proto.ModeDefault})
	n.processes.Register(testThread, "", p)
	return n, p, c, f
}

func TestConversationModesCodexActiveTurn(t *testing.T) {
	n, p, c, f := codexModesFixture(t)
	c.asks["waiting"] = func() { t.Error("answered approval") }
	queueConversationEdit(t, n, testThread, proto.ModeBypass, "")
	queueConversationEdit(t, n, testThread, "", "high")
	if got := n.codexPermissionMode(testThread); got != proto.ModeDefault || len(f.sent("thread/settings/update")) != 0 {
		t.Fatalf("active policy changed: %s", got)
	}
	c.mu.Lock()
	if len(c.asks) != 1 || c.turnID != "active" {
		t.Error("lost active turn or approval")
	}
	delete(c.asks, "waiting")
	c.turnID = ""
	c.mu.Unlock()
	n.settleConversationEdit(p)
	if err := c.deliver(t.Context(), "", "next", nil); err != nil {
		t.Fatal(err)
	}
	turns := f.sent("turn/start")
	var turn struct {
		ThreadID, ApprovalPolicy, Model, Effort string
		SandboxPolicy                           struct{ Type string }
	}
	if len(turns) != 1 || json.Unmarshal(turns[0].Params, &turn) != nil || turn.ThreadID != testThread || turn.ApprovalPolicy != "never" || turn.SandboxPolicy.Type != "dangerFullAccess" || turn.Model != "selected" || turn.Effort != "high" {
		t.Fatalf("turn: %+v", turn)
	}
}

// codexTerminalFixture is codexModesFixture with native thread settings and one background terminal that never ends.
func codexTerminalFixture(t *testing.T) (*Node, *assistantProc, *codexConn, *fakeAppServer) {
	t.Helper()
	n, p, c, f := codexModesFixture(t)
	sandbox := codexSandboxPolicy("auto", t.TempDir())
	sandbox["excludeSlashTmp"], sandbox["excludeTmpdirEnvVar"] = true, true
	f.results["thread/resume"] = map[string]any{"thread": map[string]any{"id": testThread}, "model": "selected", "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandbox": sandbox}
	f.results["thread/backgroundTerminals/list"] = map[string]any{"data": []any{map[string]any{"command": "find /tmp/stalled"}}}
	assistantPermissionUpdates(t, f, map[string]any{"approvalPolicy": "on-request", "sandboxPolicy": sandbox})
	if err := c.start(t.Context(), testThread, p.cwd, true); err != nil || !c.permissions.Supported() || !c.syncTasks(t.Context()) || len(p.tasks) != 1 {
		t.Fatalf("no native settings or terminal: %v, tasks %q", err, p.tasks)
	}
	t.Cleanup(func() { // ends the settle look's timers
		p.mu.Lock()
		p.tasks = nil
		p.mu.Unlock()
	})
	return n, p, c, f
}

// A background terminal that never ends does not keep an edit pending once the turn is over (#39558), and neither the
// edit nor the next message ends the terminal.
func TestConversationModesCodexOnlyTerminalLeft(t *testing.T) {
	for name, edit := range map[string]struct{ mode, effort, approval, wantEffort string }{"permission": {proto.ModeBypass, "", "never", "low"}, "effort": {"", "high", "untrusted", "high"}} {
		t.Run(name, func(t *testing.T) {
			n, p, c, f := codexTerminalFixture(t)
			queueConversationEdit(t, n, testThread, edit.mode, edit.effort)
			probes := len(f.sent("thread/settings/update"))
			c.notification("turn/completed", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"active","status":"completed"}}`))
			c.syncTasks(t.Context()) // the one the end of the turn asks for
			p.lastOut.Store(0)       // quiet since the fixture's birth
			n.roundSettled(p)
			if mode, effort, failed := n.assistantExec().PendingModes(testThread); mode+effort != "" || failed || len(f.sent("thread/settings/update")) != probes+1 {
				t.Fatalf("still pending after the turn settled: %q %q failed=%t", mode, effort, failed)
			}
			if _, err := n.assistantSend(t.Context(), testThread, p.cwd, "codex", "next", nil, "", "", p.model); err != nil {
				t.Fatal(err)
			}
			var turn struct{ ApprovalPolicy, Effort string }
			if turns := f.sent("turn/start"); len(turns) != 1 || json.Unmarshal(turns[0].Params, &turn) != nil || turn.ApprovalPolicy != edit.approval || turn.Effort != edit.wantEffort {
				t.Fatalf("next turn: %d %+v", len(turns), turn)
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if len(p.tasks) != 1 || !p.alive() || p.stopped.Load() || n.processes.Session(testThread) != p || len(f.sent("thread/backgroundTerminals/clean")) != 0 {
				t.Fatalf("lost the terminal or its process: tasks %q", p.tasks)
			}
		})
	}
}

// conversationHolds turns on and off what codexapptest.EditWaits names, as often as asked.
func conversationHolds(n *Node, p *assistantProc) map[string]func(on bool) {
	live, exited, model := p.exited, make(chan struct{}), p.model
	close(exited)
	holds := map[string]func(bool){
		"terminal":     func(on bool) { p.tasks = map[bool][]string{true: {"find /tmp/stalled"}}[on] },
		"dead":         func(on bool) { p.exited = map[bool]chan struct{}{true: exited, false: live}[on] },
		"replaced":     func(on bool) { n.processes.Register(testThread, "", map[bool]*assistantProc{true: {}, false: p}[on]) },
		"busy":         func(on bool) { p.busy = on },
		"compaction":   func(on bool) { p.compacting = on },
		"manual":       func(on bool) { p.manual = on },
		"release":      func(on bool) { p.releaseCompaction = on },
		"held message": func(on bool) { p.written = map[bool][]assistantInput{true: {{queued: true}}}[on] },
		"control":      func(on bool) { p.controls = map[bool]map[string]chan assistantControlResponse{true: {"c": nil}}[on] },
		"card":         func(on bool) { n.pendingIxSessions = map[string]bool{testThread: on} },
		"recovery": func(on bool) {
			n.recoveryReg().Replace(map[bool]map[string]*assistantTurnRecovery{true: {testThread: {}}}[on])
		},
		"hook": codexapptest.Lasting(func() func() { return n.hookFlights.enter(testThread) }),
		"live question": codexapptest.Lasting(func() func() {
			_, leave := n.activeAskTable().Enter(context.Background(), proto.Interaction{SessionID: testThread})
			return func() { leave() }
		}),
	}
	if p.cx != nil {
		holds["turn"] = func(on bool) { p.cx.turnID = map[bool]string{true: "active"}[on] }
		holds["question"] = func(on bool) {
			p.cx.asks = map[bool]map[string]context.CancelFunc{true: {"q": func() {}}, false: {}}[on]
		}
		holds["new process"] = func(on bool) { // started with a routine's read-only tools
			p.codexRoutine, p.model = map[bool]string{true: "job"}[on], model
			if on {
				p.model.Strict, p.model.Source.Role, p.model.Source.Routine = true, "routine", "job"
			}
		}
	}
	return holds
}

// Whatever else holds the conversation still defers the edit while the terminal is listed.
func TestConversationModesCodexTerminalAndWork(t *testing.T) {
	for _, name := range append(codexapptest.EditHolds(), "new process") {
		t.Run(name, func(t *testing.T) {
			n, p, c, f := codexTerminalFixture(t)
			holds := conversationHolds(n, p)
			hold := func(name string, on bool) {
				for _, mu := range []*sync.Mutex{&n.agyIdleMu, &n.mu, &p.mu, &c.mu} {
					mu.Lock()
					defer mu.Unlock()
				}
				holds[name](on)
			}
			hold("turn", false)
			hold(name, true)
			probes := len(f.sent("thread/settings/update"))
			queueConversationEdit(t, n, testThread, proto.ModeBypass, "high")
			n.settleConversationEdit(p)
			if mode, effort, _ := n.assistantExec().PendingModes(testThread); mode != proto.ModeBypass || effort != "high" || len(f.sent("thread/settings/update")) != probes {
				t.Fatalf("applied under a hold: pending %q %q", mode, effort)
			}
			if name == "new process" {
				hold("terminal", false) // which the new process would have ended
			} else {
				hold(name, false)
			}
			n.roundSettled(p)
			if mode, effort, failed := n.assistantExec().PendingModes(testThread); mode+effort != "" || failed || len(f.sent("thread/settings/update")) != probes+1 {
				t.Fatalf("still pending once released: %q %q failed=%t", mode, effort, failed)
			}
		})
	}
}

// checkEditWaits has a conversation take steps and compares it with the model after each.
func checkEditWaits(t rapid.TB, w codexapptest.EditWaits, steps []string) {
	n := &Node{}
	p := &assistantProc{agent: "claude", born: time.Now(), exited: make(chan struct{})}
	if w.Codex {
		p.agent, p.cx = "codex", &codexConn{n: n, p: p}
	}
	holds := conversationHolds(n, p)
	for i, step := range append([]string{"mode:"}, steps...) {
		w.Step(step)
		for name, hold := range holds {
			hold(w.On(name))
		}
		got := [3]bool{conversationRuntime{updateDeps{n}, p, w.Mode}.EditBlocked(testThread), n.conversationEditBlocked(testThread, p), n.conversationEditBlocked(testThread, nil)}
		if want := [3]bool{w.Deferred(), w.Working(true), w.Working(false)}; got != want {
			t.Fatalf("after %q: edit deferred, working, working without its process = %v, want %v", steps[:i], got, want)
		}
	}
}

// In any order of work, terminals, exits and modes, an edit waits exactly when the rule says so (#39558).
func TestConversationEditWaitsProperty(t *testing.T) {
	for name, w := range map[string]codexapptest.EditWaits{"codex": {Codex: true}, "claude": {}} {
		t.Run(name, func(t *testing.T) {
			for _, steps := range w.Examples() {
				checkEditWaits(t, w, steps)
			}
			steps := rapid.SliceOfN(rapid.SliceOf(rapid.SampledFrom(w.Steps())), 20, 40) // some 150 steps, in parts that shrink away
			rapid.Check(t, func(t *rapid.T) { checkEditWaits(t, w, slices.Concat(steps.Draw(t, "steps")...)) })
		})
	}
}

// Claude Code's background tasks do wake it, and an edit may replace its process: they still defer the edit.
func TestConversationModesClaudeBackgroundTask(t *testing.T) {
	f, id, p := liveSwitchStart(t)
	p.mu.Lock()
	p.tasks = []string{"a background command"}
	p.mu.Unlock()
	queueConversationEdit(t, f.n, id, proto.ModeBypass, "high")
	f.n.settleConversationEdit(p)
	if mode, effort, _ := f.n.assistantExec().PendingModes(id); mode != proto.ModeBypass || effort != "high" || f.proc(id) != p || !p.alive() || f.starts() != 1 {
		t.Fatalf("applied over a background task: pending %q %q, starts %d", mode, effort, f.starts())
	}
}

func TestConversationEffortProcessEnvironment(t *testing.T) {
	testkit.CheckConversationEffortProcessEnvironment(t, assistantEffortEnv, fakeCLIAuthStatus, func(edit func(string) string) testkit.ClaudeStart {
		f := cliTestHome(t, func(t *testing.T, script string) { fakeClaudeHomeBash(t, edit(script)) })
		return testkit.ClaudeStart{
			Send: func(cwd, text, mode, effort string) (string, error) {
				return f.n.assistantSend(t.Context(), "", cwd, "claude", text, nil, mode, effort, cliExec())
			},
			Idle: func(id string) { f.idle(t, id) }, File: f.file,
		}
	})
}

func TestConversationModeResumeAndRestore(t *testing.T) {
	testkit.CheckConversationModeResumeAndRestore(t, liveClaude)
}

func TestConversationModeRefusedAtSettle(t *testing.T) {
	testkit.CheckConversationModeRefusedAtSettle(t, liveClaude)
}

func TestConversationFollowUpDoesNotChangeActiveExecution(t *testing.T) {
	testkit.CheckConversationFollowUpDoesNotChangeActiveExecution(t, liveClaude)
}

func TestLiveSwitchAndSameTurnIdleSupervisionReuse(t *testing.T) {
	f, id, p := liveSwitchStart(t)
	h := testkit.SupervisionReuseHarness{
		PrepareBusySupervision: func() {
			// Keep the first reply from clearing busy while the second send is adopting the process.
			controlFile(t, f, "hold", "")
			p.mu.Lock()
			p.busy, p.model.supervision, p.model.Model, p.model.Exec = true, true, "claude-opus-4-6", &proto.ExecTurn{Spec: proto.ExecutionSpec{Effort: "high"}}
			p.mu.Unlock()
			f.n.mu.Lock()
			delete(f.n.modes, id)
			f.n.mu.Unlock()
			f.n.state.update(id, func(st *sessionState) bool { st.FollowsSetting, st.AppEffort = false, ""; return true })
		},
		PrepareIdleSupervision: func(model, role, session string) {
			p.mu.Lock()
			p.busy, p.model.Model, p.model.supervision, p.model.FollowsSetting, p.model.Source = false, model, true, false, modelhttp.Source{Role: role, Session: session}
			p.procKey = f.n.processKey("claude", modelExecution{Model: "m1", Fingerprint: "fp-m1", ProcFingerprint: "proc", FollowsSetting: true, Source: modelhttp.Source{Role: role}})
			p.fingerprint = f.n.executionFingerprint("claude", p.model)
			p.mu.Unlock()
		},
		MarkBusy: func(b bool) { p.mu.Lock(); p.busy = b; p.mu.Unlock() },
		ClearEffortState: func() {
			f.n.state.update(id, func(st *sessionState) bool { st.AppEffort = ""; return true })
			f.n.mu.Lock()
			delete(f.n.modes, id)
			f.n.mu.Unlock()
		},
		SendRPC: func(payload map[string]any) error {
			payload["session_id"], payload["launcher"], payload["cwd"] = id, "claude", p.cwd
			_, err := nodeCall(t, f.n, "assistant.send", payload)
			return err
		},
		SendTurn: func(sup bool, text, model, effort, fp string, follows bool, role, session string) error {
			ctx := context.Background()
			if sup {
				ctx = context.WithValue(ctx, supervisionDeliveryKey{}, true)
			}
			_, err := f.n.assistantSend(ctx, id, p.cwd, "claude", text, nil, "default", effort, modelExecution{
				Model: model, Effort: effort, Fingerprint: fp, ProcFingerprint: "proc", FollowsSetting: follows, Source: modelhttp.Source{Role: role, Session: session},
			})
			if err == nil {
				f.idle(t, id)
			}
			return err
		},
		RecordEffort: func(effort string) { f.n.recordAssistantMode(p, "effort", effort) },
		Inspect: func() testkit.SupervisionProcState {
			cur := f.proc(id)
			cur.mu.Lock()
			m := cur.model
			cur.mu.Unlock()
			st, _ := f.n.state.get(id)
			f.n.mu.Lock()
			noted := f.n.modes[id].Effort
			f.n.mu.Unlock()
			return testkit.SupervisionProcState{
				SameProc: cur == p, Supervision: m.supervision, Protected: strictProtectedExecution(m),
				FollowsSetting: m.FollowsSetting, SourceRole: m.Source.Role, SourceSession: m.Source.Session,
				NotedEffort: noted, PersistedFollows: st.FollowsSetting, PersistedEffort: st.AppEffort,
			}
		},
	}
	testkit.CheckLiveSwitchAndSameTurnIdleSupervisionReuse(t, h)
	testkit.CheckBusySupervisionProcReuse(t, h)
}
