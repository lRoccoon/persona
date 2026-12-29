//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func checkClearResult(t *testing.T, n *Node, f *fakeHerdr, old, cwd, wantID string) string {
	t.Helper()
	out, err := request(t, n, nodeproto.MethodSessionClear, map[string]any{"session_id": old, "title": "My agent"})
	if err != nil {
		t.Fatalf("clear: %v\n%s", err, strings.Join(drove(f), "\n"))
	}
	id, _ := out["session_id"].(string)
	if out["ok"] != true || out["previous_session_id"] != old || id == "" || (wantID == "" && id == old) || (wantID != "" && id != wantID) {
		t.Fatalf("clear reply = %v", out)
	}
	a, ok := n.agent(id)
	if !ok || a.PaneID != clearPaneID || a.TabID != "w1:t1" || a.WorkspaceID != "w1" || a.Cwd != cwd {
		t.Fatalf("new Agent placement = %+v, live=%v", a, ok)
	}
	st, _ := n.state.get(id)
	if st.Pane != clearPaneID || st.Cwd != cwd || st.InheritedTitle != "My agent" || len(st.EngineHistory) != 0 ||
		st.PendingSwitch != nil || st.PendingHandoff != nil {
		t.Fatalf("new Agent state = %+v", st)
	}
	if old != id {
		if st, _ := n.state.get(old); st.Pane != "" {
			t.Fatalf("previous session still owns pane %q", st.Pane)
		}
	}
	if got := f.trace("tab.create", "tab.rename", "workspace.create", "agent.prompt"); len(got) != 0 {
		t.Fatalf("clear altered the workspace or sent a first message: %v", got)
	}
	closesNothing(t, f)
	return id
}

func TestSessionClearClaude(t *testing.T) {
	n, f, home, cwd, _ := switchNode(t, proto.StatusIdle, nil)
	n.state.update(sidA, func(st *sessionState) bool {
		st.Pane, st.ConfigDir, st.Model, st.ModelEffort, st.AppMode = clearPaneID, filepath.Join(home, ".claude"), "sonnet", "high", proto.ModeBypass
		st.PendingSwitch = &proto.PendingSwitch{Launcher: "work", At: time.Now()}
		st.PendingHandoff = &recordwire.Handoff{Text: "previous context"}
		st.SideOf = sidB
		return true
	})
	quitsToShell(f, cwd)
	claudeComesUp(t, f, cwd, func(string) bool { return true })
	token, bound, ended := "", "", false
	n.panes.MarkStarting(clearPaneID) // no sweep takes the grant given below
	f.after(func(c herdrCall) {
		if c.Method == "pane.process_info" && token == "" && len(drove(f)) > 0 { // it quit, and another session's hook took the pane
			token = bindReadonlyReport(t, n, clearPaneID, sidC)
		} else if c.Method == "pane.send_input" && token != "" && bound == "" {
			bound, ended = boundTo(n, clearPaneID), !n.readonlyReports.Make().Has(token)
		}
	})

	id := checkClearResult(t, n, f, sidA, cwd, "")
	if bound != sidC || !ended {
		t.Fatalf("clearing took another session's binding (now %q), or left the pane's grant (ended %v)", bound, ended)
	}
	st, _ := n.state.get(id)
	if st.Launcher != "claude" || st.ConfigDir != filepath.Join(home, ".claude") || st.Model != "sonnet" ||
		st.ModelEffort != "high" || st.AppMode != proto.ModeBypass || st.SideOf != sidB {
		t.Fatalf("fresh launch lost its settings: %+v", st)
	}
	starts := typedStarts(f, clearPaneID)
	if len(starts) != 1 || !strings.Contains(starts[0], "--session-id "+id) || strings.Contains(starts[0], "--resume ") {
		t.Fatalf("Claude starts = %q", starts)
	}
	resume := strings.Join(f.trace("pane.report_agent_session"), "\n")
	if !strings.Contains(resume, "--resume "+id) || n.transcriptPath(sidA) == "" || n.transcriptPath(id) != "" {
		t.Fatalf("resume report or transcript continuity is incorrect: %s", resume)
	}
	checkClearTitle(t, n, id, "My agent")
	_, err := request(t, n, "session.rename", map[string]any{"session_id": id, "title": "New custom title"})
	mustNoErr(t, err)
	checkClearTitle(t, n, id, "New custom title")
}

func TestSessionClearCodex(t *testing.T) {
	n, f, home, cwd := clearCodexNode(t)
	files := codexComesUp(t, f, home, clearPaneID, true)
	id := checkClearResult(t, n, f, sidB, cwd, switchedThread)
	st, _ := n.state.get(id)
	if st.Launcher != "codex" || st.Model != "gpt-6" || st.ModelEffort != "high" || st.AppMode != proto.ModeBypass {
		t.Fatalf("fresh Codex lost its settings: %+v", st)
	}
	got := files()
	if len(got) != 1 || got[0].Dir != cwd || got[0].Prompt != "" {
		t.Fatalf("Codex starts = %+v", got)
	}
	args := strings.Join(got[0].Argv, " ")
	for _, want := range []string{"codex", "gpt-6", "model_reasoning_effort", "high", "--dangerously-bypass-approvals-and-sandbox"} {
		if !strings.Contains(args, want) {
			t.Errorf("Codex args %q missing %q", args, want)
		}
	}
	if strings.Contains(args, " resume ") {
		t.Errorf("fresh Codex resumed a thread: %s", args)
	}
}

func TestSessionClearCodexCanBeRenamed(t *testing.T) {
	n, f, home, cwd := clearCodexNode(t)
	codexHome := filepath.Join(home, ".codex")
	index := filepath.Join(codexHome, "session_index.jsonl")
	oldNames := `{"id":"` + sidB + `","thread_name":"My agent"}` + "\n" +
		`{"id":"` + switchedThread + `","thread_name":"Automatic title"}` + "\n"
	writeFile(t, index, oldNames)
	codexComesUp(t, f, home, clearPaneID, true)
	id := checkClearResult(t, n, f, sidB, cwd, switchedThread)
	checkClearTitle(t, n, id, "My agent")

	n.codices = newCodexRegistry()
	n.codices.scan = func() []codexProcess { return nil }
	remote, _ := connectRemoteFixture(t, n, codexHome, "rename", id)
	remote.mu.Lock()
	remote.response = func(method string, params map[string]any) (any, bool) {
		if method != "thread/name/set" {
			return nil, false
		}
		entry, _ := json.Marshal(map[string]any{"id": params["threadId"], "thread_name": params["name"]})
		if err := os.WriteFile(index, append(append([]byte(oldNames), entry...), '\n'), 0o600); err != nil {
			return &codexError{Code: -32603, Message: err.Error()}, true
		}
		return map[string]any{}, true
	}
	remote.mu.Unlock()
	_, err := request(t, n, "session.rename", map[string]any{"session_id": id, "title": "New custom title"})
	mustNoErr(t, err)
	if got := threadTitle(codexHome, id); got != "New custom title" {
		t.Fatalf("Codex index title = %q", got)
	}
	checkClearTitle(t, n, id, "New custom title")

	remote.mu.Lock()
	remote.reject = "thread/name/set"
	remote.mu.Unlock()
	if _, err := request(t, n, "session.rename", map[string]any{"session_id": id, "title": "Rejected title"}); err == nil {
		t.Fatal("refused rename was accepted")
	}
	checkClearTitle(t, n, id, "New custom title")
}

func TestSessionClearCodexLazyThread(t *testing.T) {
	n, f, home, cwd := clearCodexNode(t)
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
			f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusIdle, clearPaneID, "w1:t1", "w1", cwd, "")}, nil))
		}
	})
	id := checkClearResult(t, n, f, sidB, cwd, "")
	w := n.panes.View().WaitByID(id)
	if !isCodexWaitID(id) || w == nil {
		t.Fatalf("expected a waiting row, got %q", id)
	}
	if n.attachCodexWait(t.Context(), w, sidB, "stale report") {
		t.Fatal("the waiting row accepted the old thread")
	}
	writeThread(t, home, switchedThread, cwd, "")
	if !n.attachCodexWait(t.Context(), w, switchedThread, "new pane thread") {
		t.Fatal("the waiting row did not bind its new thread")
	}
	st, _ := n.state.get(switchedThread)
	if st.InheritedTitle != "My agent" || st.AppMode != proto.ModeBypass || st.Pane != clearPaneID {
		t.Fatalf("binding lost metadata: %+v", st)
	}
}

func TestSessionClearAgy(t *testing.T) {
	n, f, cwd, id := clearAgyNode(t)
	agyTestFile(t, n.agyDataRoot(), agySwitchConv, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Old context"}`+"\n")
	_, before := agyTestItems(t, n, id, nil)
	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", id, map[string]any{"since_seq": before["to_seq"]})
	t.Cleanup(func() { n.unwatch(id) })
	cmds := agyComesUp(t, f, cwd, sidB, true)
	checkClearResult(t, n, f, id, cwd, id)
	st, _ := n.state.get(id)
	if st.Launcher != agyAgent || st.Model != "gemini-4-neon-high" || st.ModelEffort != "high" || st.AppMode != proto.ModePlan {
		t.Fatalf("fresh Antigravity lost its settings: %+v", st)
	}
	got := cmds()
	if len(got) != 1 || !strings.Contains(got[0], "agy --model gemini-4-neon-high --effort high --mode plan") ||
		strings.Contains(got[0], "--conversation") {
		t.Fatalf("Antigravity starts = %q", got)
	}
	if newConv := n.agyConversation(id, clearPaneID); newConv != sidB {
		t.Fatalf("pane points to %q, want fresh conversation %q", newConv, sidB)
	}
	_, after := agyTestItems(t, n, id, nil)
	history := after["history"]
	if history == before["history"] || after["to_seq"] != 0 {
		t.Fatalf("fresh history is not empty: before=%v after=%v", before, after)
	}
	waitFor(t, "fresh Antigravity history reset", func() bool {
		for _, batch := range hub.spans() {
			if batch.history == history && batch.n == 0 && batch.fromSeq == 0 && batch.toSeq == 0 {
				return true
			}
		}
		return false
	})
	if _, err := request(t, n, "session.rename", map[string]any{"session_id": id, "title": "New custom title"}); !errors.Is(err, host.ErrUnsupported) {
		t.Fatalf("rename without a companion = %v, want %v", err, host.ErrUnsupported) // only a companion renames agy (#35580)
	}
	checkClearTitle(t, n, id, "My agent") // kept by the clear, and left by the refused rename
}

func checkClearTitle(t *testing.T, n *Node, id, want string) {
	t.Helper()
	if row := paneRow(t, n, id); row.Title != want || !row.TitleManual || row.TitleSource != proto.TitleSourceManual {
		t.Fatalf("title = %q (%v, manual=%v), want manual title %q", row.Title, row.TitleSource, row.TitleManual, want)
	}
}

func TestSessionClearRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, status, launcher, code string
	}{
		{"working", proto.StatusWorking, "claude", proto.CodeClearBusy},
		{"needs you", proto.StatusBlocked, "claude", proto.CodeClearBusy},
		{"unknown status", "unknown", "claude", proto.CodeClearBusy},
		{"unknown launcher", proto.StatusIdle, "unavailable-launcher", proto.CodeSwitchLauncherMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, _, _, _ := switchNode(t, tc.status, nil)
			n.state.update(sidA, func(st *sessionState) bool { st.Launcher = tc.launcher; return true })
			_, err := request(t, n, nodeproto.MethodSessionClear, map[string]any{"session_id": sidA})
			if refusalCode(err) != tc.code || len(drove(f)) != 0 {
				t.Fatalf("clear = %v, want %s and an untouched terminal. Inputs: %v", err, tc.code, drove(f))
			}
		})
	}
}

func TestSessionClearRollback(t *testing.T) {
	// secondStart has Codex come up, listed as agent, only for the second start typed in the pane.
	secondStart := func(f *fakeHerdr, agent any) {
		f.after(func(c herdrCall) {
			if c.Method != "pane.send_input" {
				return
			}
			if len(typedStarts(f, clearPaneID)) == 1 {
				f.setScreen(clearPaneID, "")
				return
			}
			f.setScreen(clearPaneID, cxReady)
			f.reply("session.snapshot", snapshot(nil, nil, []any{agent}, nil))
		})
	}
	t.Run("Claude", func(t *testing.T) {
		n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
		n.claudeStart, n.claudeReady = time.Second, time.Second
		quitsToShell(f, cwd)
		claudeComesUp(t, f, cwd, func(cmd string) bool { return strings.Contains(cmd, "--resume "+sidA) })
		checkClearRollback(t, n, f, sidA)
		if starts := typedStarts(f, clearPaneID); len(starts) != 2 || !strings.Contains(starts[1], "--resume "+sidA) {
			t.Fatalf("Claude did not resume the original session: %q", starts)
		}
	})
	t.Run("Codex", func(t *testing.T) {
		n, f, _, cwd := clearCodexNode(t)
		secondStart(f, agentOf("codex", sidB, proto.StatusIdle, clearPaneID, "w1:t1", "w1", cwd, ""))
		files := codexComesUp(t, f, "", clearPaneID, false)
		checkClearRollback(t, n, f, sidB)
		if starts := files(); len(starts) != 2 || !strings.HasSuffix(strings.Join(starts[1].Argv, " "), "resume "+sidB) || starts[1].Prompt != "" {
			t.Fatalf("Codex did not resume the original thread: %+v", starts)
		}
	})
	// The row made again has the id of the one before. A look still at that one, which ends only now, leaves it alone.
	t.Run("Codex before its first message", func(t *testing.T) {
		n, f, _, cwd := clearCodexNode(t)
		waiting := agentOf("codex", "", proto.StatusIdle, clearPaneID, "w1:t1", "w1", cwd, "")
		f.reply("session.snapshot", snapshot(nil, nil, []any{waiting}, nil))
		n.forgetPane(clearPaneID)
		id := n.openCodexWait(t.Context(), clearPaneID, cwd, "codex", "", modelExecution{}, time.Now(), "").SessionID
		old := n.panes.View().WaitByID(id)
		secondStart(f, waiting)
		checkClearRollback(t, n, f, id)
		again, token := n.panes.View().WaitByID(id), bindReadonlyReport(t, n, clearPaneID, id)
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		f.reply("pane.get", map[string]any{"pane": map[string]any{"pane_id": clearPaneID, "agent": nil}})
		_ = n.refreshHosts(t.Context())
		for range codexWaitGone {
			n.lookForCodexThreadsOnce(t.Context(), []*panes.Wait{old}, false)
		}
		st, _ := n.state.get(id)
		if again == nil || again == old || n.panes.View().WaitByID(id) != again || boundTo(n, clearPaneID) != id || !n.readonlyReports.Make().Has(token) || st.Pane != clearPaneID {
			t.Errorf("row %p, the one before %p: pane bound to %q, granted %v, saved as %q", again, old, boundTo(n, clearPaneID), n.readonlyReports.Make().Has(token), st.Pane)
		}
		n.mu.Lock()
		n.panes = boundPanes(n.state.panes()) // a restart
		n.mu.Unlock()
		f.reply("session.snapshot", snapshot(nil, nil, []any{waiting}, nil))
		listSessions(t, n)
		if a, ok := n.agent(id); !ok || a.PaneID != clearPaneID || n.panes.View().WaitByID(id) == nil {
			t.Errorf("the row is not known again after a restart: %+v", a)
		}
	})
	t.Run("Antigravity", func(t *testing.T) {
		n, f, cwd, id := clearAgyNode(t)
		f.after(func(c herdrCall) {
			if c.Method != "pane.send_input" {
				return
			}
			if !strings.Contains(str(c.Params["text"]), "--conversation "+agySwitchConv) {
				f.setScreens(clearPaneID, "CLI error: could not start\n", "CLI error: could not start\n")
				return
			}
			f.setScreens(clearPaneID, "? for shortcuts\n", "? for shortcuts\n")
			f.reply("session.snapshot", snapshot(nil, nil, []any{agyAgentRow(proto.StatusIdle, clearPaneID, "w1:t1", "w1", cwd, agySwitchConv)}, nil))
		})
		checkClearRollback(t, n, f, id)
		if conv := n.agyConversation(id, clearPaneID); conv != agySwitchConv {
			t.Fatalf("Antigravity resumed %q", conv)
		}
	})
}

func TestSessionClearAssistantRefused(t *testing.T) {
	n, f, _, _, _ := switchNode(t, proto.StatusIdle, nil)
	n.processes.Register(sidA, "", &assistantProc{})
	_, err := n.handle(t.Context(), nodeproto.MethodSessionClear, json.RawMessage(`{"session_id":"`+sidA+`"}`))
	if refusalCode(err) != proto.CodeClearUnsupported || len(drove(f)) != 0 {
		t.Fatalf("clear Assistant = %v, inputs %v", err, drove(f))
	}
}

func TestSessionClearCodexPreservesLiveSettings(t *testing.T) {
	// cleared are the arguments of the Codex the clear started, whose record has model and effort.
	cleared := func(t *testing.T, n *Node, f *fakeHerdr, home, cwd, model, effort string) string {
		t.Helper()
		files := codexComesUp(t, f, home, clearPaneID, true)
		id := checkClearResult(t, n, f, sidB, cwd, switchedThread)
		st, _ := n.state.get(id)
		got := files()
		if len(got) != 1 || st.Model != model || st.ModelEffort != effort {
			t.Fatalf("cleared Codex state = model %q effort %q, want %q / %q; starts %+v", st.Model, st.ModelEffort, model, effort, got)
		}
		return strings.Join(got[0].Argv, " ")
	}
	t.Run("rollout model and effort override startup", func(t *testing.T) {
		n, f, home, cwd := clearCodexNode(t)
		rollout := n.transcriptPath(sidB)
		if rollout == "" {
			t.Fatal("missing rollout path for sidB")
		}
		// Prime meta cache before appending a fresh live switch to verify cache invalidation.
		_ = n.metaOf(sidB)
		appendLine(t, rollout, cxSettingsLine("gpt-5.4", "low"))

		args := cleared(t, n, f, home, cwd, "gpt-5.4", "low")
		if !strings.Contains(args, "gpt-5.4") || !strings.Contains(args, "low") || strings.Contains(args, "gpt-6") || strings.Contains(args, "high") {
			t.Fatalf("Codex args = %q, want gpt-5.4 and low", args)
		}
	})

	t.Run("no-effort model drops stale startup effort", func(t *testing.T) {
		n, f, home, cwd := clearCodexNode(t)
		rollout := n.transcriptPath(sidB)
		writeFile(t, filepath.Join(codexHomeOf(rollout), "models_cache.json"), cxModelsCache)
		appendLine(t, rollout, cxSettingsLine("gpt-c", ""))

		args := cleared(t, n, f, home, cwd, "gpt-c", "")
		if !strings.Contains(args, "gpt-c") || strings.Contains(args, "model_reasoning_effort") {
			t.Fatalf("Codex args = %q, want gpt-c without model_reasoning_effort", args)
		}
	})

	t.Run("pending -32601 app-server settings override startup", func(t *testing.T) {
		n, f, home, cwd := clearCodexNode(t)
		codexHome := filepath.Join(home, ".codex")
		n.codices = newCodexRegistry()
		n.codices.scan = func() []codexProcess { return nil }
		n.codices.config.LegacyHome = canonicalCodexHome(codexHome, n.home)
		_, c := connectRemoteFixture(t, n, codexHome, "clear-pending", sidB)
		n.mergeCodexPending(sidB, c.generation, sidB, codex.EffortChange("gpt-5.4", "minimal"))

		args := cleared(t, n, f, home, cwd, "gpt-5.4", "minimal")
		if !strings.Contains(args, "gpt-5.4") || !strings.Contains(args, "minimal") {
			t.Fatalf("Codex args = %q, want gpt-5.4 and minimal", args)
		}
	})
}

func TestSessionClearAgyPreservesLiveSettings(t *testing.T) {
	t.Run("suffixed model and mode switch preserved and stale modes cleared", func(t *testing.T) {
		n, f, cwd, id := clearAgyNode(t)
		n.noteAgySwitch(id, "gemini-4-neon-low", "", "gemini-4-neon-low", "low", true)
		n.noteModes(id, proto.ModeDefault, "")

		cmds := agyComesUp(t, f, cwd, sidB, true)
		checkClearResult(t, n, f, id, cwd, id)
		st, _ := n.state.get(id)
		if st.Model != "gemini-4-neon-low" || st.ModelEffort != "low" || st.AppMode != proto.ModeDefault {
			t.Fatalf("fresh Antigravity state = model %q effort %q mode %q, want gemini-4-neon-low / low / default",
				st.Model, st.ModelEffort, st.AppMode)
		}
		got := cmds()
		if len(got) != 1 || !strings.Contains(got[0], "agy --model gemini-4-neon-low --effort low") || strings.Contains(got[0], "--mode plan") {
			t.Fatalf("Antigravity starts = %q", got)
		}
		n.mu.Lock()
		m := n.modes[id]
		n.mu.Unlock()
		if m.Model != nil || m.Mode != "" {
			t.Fatalf("stale pre-clear modes remained on reused agy pane: %+v", m)
		}
	})

	t.Run("unsuffixed effort switch preserved", func(t *testing.T) {
		n, f, cwd, id := clearAgyNode(t)
		n.state.update(id, func(st *sessionState) bool {
			st.Model, st.ModelEffort, st.AppMode = "claude-sonnet-4-6", "low", proto.ModeDefault
			return true
		})
		n.noteAgySwitch(id, "", "", "claude-sonnet-4-6", "high", true)

		cmds := agyComesUp(t, f, cwd, sidB, true)
		checkClearResult(t, n, f, id, cwd, id)
		st, _ := n.state.get(id)
		if st.Model != "claude-sonnet-4-6" || st.ModelEffort != "high" {
			t.Fatalf("fresh Antigravity state = model %q effort %q, want claude-sonnet-4-6 / high", st.Model, st.ModelEffort)
		}
		got := cmds()
		if len(got) != 1 || !strings.Contains(got[0], "agy --model claude-sonnet-4-6 --effort high") {
			t.Fatalf("Antigravity starts = %q", got)
		}
	})

	t.Run("switch to orchestrator drops stale startup effort", func(t *testing.T) {
		n, f, cwd, id := clearAgyNode(t)
		n.state.update(id, func(st *sessionState) bool {
			st.Model, st.ModelEffort, st.AppMode = "claude-sonnet-4-6", "high", proto.ModeDefault
			return true
		})
		n.noteAgySwitch(id, "orchestrator", "", "orchestrator", "", true)

		cmds := agyComesUp(t, f, cwd, sidB, true)
		checkClearResult(t, n, f, id, cwd, id)
		st, _ := n.state.get(id)
		if st.Model != "orchestrator" || st.ModelEffort != "" {
			t.Fatalf("fresh Antigravity state = model %q effort %q, want orchestrator / empty", st.Model, st.ModelEffort)
		}
		got := cmds()
		if len(got) != 1 || !strings.Contains(got[0], "agy --model orchestrator") || strings.Contains(got[0], "--effort") {
			t.Fatalf("Antigravity starts = %q", got)
		}
	})
}
