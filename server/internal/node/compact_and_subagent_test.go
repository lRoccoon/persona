package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSilentCompactionPreservesUpdatedAt(t *testing.T) {
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	sameAgyIdleThresholds(n)

	taskID := "agy-11111111-2222-3333-4444-555555555555"
	cwd := filepath.Join(n.home, "proj")
	n.state.put(taskID, sessionState{Launcher: "agy", Cwd: cwd})
	pushAgyRow(t, n, host, proto.Session{
		SessionID: taskID, Cwd: cwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base, LastText: "Business reply",
	})

	clock.set(base.Add(10 * time.Minute))
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	waitFor(t, "silent /compact sent", func() bool { return len(host.got("session.send")) == 1 })

	// While compaction runs, runtime reports Working with a newer UpdatedAt; silent compaction masks both Status and UpdatedAt.
	runningAt := base.Add(10*time.Minute + 2*time.Second)
	pushAgyRow(t, n, host, proto.Session{
		SessionID: taskID, Cwd: cwd, Status: proto.StatusWorking, Rev: 2, ContextTokens: 250_000, UpdatedAt: runningAt, LastText: "Compacting",
	})
	rows := listed(t, n)
	if rows[taskID].Status != proto.StatusDone {
		t.Fatalf("running silent compaction changed status to %q, want %q", rows[taskID].Status, proto.StatusDone)
	}
	if got := rows[taskID].LastText; got != "Business reply" {
		t.Fatalf("running silent preview = %q, want Business reply", got)
	}
	if !rows[taskID].UpdatedAt.Equal(base) {
		t.Fatalf("running silent compaction bumped UpdatedAt to %s, want %s", rows[taskID].UpdatedAt, base)
	}

	// When compaction settles with a bumped UpdatedAt, masked UpdatedAt must stay pinned to base so the session does not jump into Unread.
	settledAt := time.Now().UTC()
	pushAgyRow(t, n, host, proto.Session{
		SessionID: taskID, Cwd: cwd, Status: proto.StatusDone, Rev: 3, ContextTokens: 60_000, UpdatedAt: settledAt, LastText: "Context compacted",
	})
	waitFor(t, "compaction settled", func() bool { return !n.runtimes.compacting(taskID) })
	rows = listed(t, n)
	if !rows[taskID].UpdatedAt.Equal(base) {
		t.Fatalf("settled silent compaction bumped UpdatedAt to %s, want %s", rows[taskID].UpdatedAt, base)
	}
	if got := rows[taskID].LastText; got != "Business reply" {
		t.Fatalf("settled silent preview = %q, want Business reply", got)
	}

	// A trailing metadata update within the settlement grace still keeps UpdatedAt pinned to base.
	pushAgyRow(t, n, host, proto.Session{
		SessionID: taskID, Cwd: cwd, Status: proto.StatusDone, Rev: 4, ContextTokens: 60_000, UpdatedAt: settledAt.Add(2 * time.Second), LastText: "Context compacted",
	})
	rows = listed(t, n)
	if !rows[taskID].UpdatedAt.Equal(base) {
		t.Fatalf("grace-window update bumped UpdatedAt to %s, want %s", rows[taskID].UpdatedAt, base)
	}
	if got := rows[taskID].LastText; got != "Business reply" {
		t.Fatalf("grace-window preview = %q, want Business reply", got)
	}

	// Real post-compact work unmasks UpdatedAt immediately.
	workAt := settledAt.Add(time.Minute)
	pushAgyRow(t, n, host, proto.Session{
		SessionID: taskID, Cwd: cwd, Status: proto.StatusWorking, Rev: 5, ContextTokens: 65_000, UpdatedAt: workAt, LastText: "New work",
	})
	if got := listed(t, n)[taskID]; got.LastText != "New work" || !got.UpdatedAt.Equal(workAt) {
		t.Fatalf("new work kept the compact preview: %q at %s", got.LastText, got.UpdatedAt)
	}
	doneAt := settledAt.Add(2 * time.Minute)
	pushAgyRow(t, n, host, proto.Session{
		SessionID: taskID, Cwd: cwd, Status: proto.StatusDone, Rev: 6, ContextTokens: 70_000, UpdatedAt: doneAt, LastText: "New reply",
	})
	rows = listed(t, n)
	if !rows[taskID].UpdatedAt.Equal(doneAt) {
		t.Fatalf("post-compact real work kept stale UpdatedAt %s, want %s", rows[taskID].UpdatedAt, doneAt)
	}
	if got := rows[taskID].LastText; got != "New reply" {
		t.Fatalf("post-compact preview = %q, want New reply", got)
	}
}

func TestAgyIdleCompactedWatermarkSurvivesNodeRestart(t *testing.T) {
	base := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	taskID := "agy-22222222-3333-4444-5555-666666666666"

	// Node 1: compacts successfully while reported ContextTokens stays >= threshold.
	n1, host1, _ := runtimeCompactFixture(t)
	clock1 := setAgyIdleClock(n1, base)
	n1.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 1, ContextTokens: 200_000})
	persistedJSON := map[string][]byte{}
	n1.state.persist = func(id string, v sessionState) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal sessionState: %v", err)
		}
		persistedJSON[id] = raw
	}
	cwd := filepath.Join(n1.home, "proj")
	n1.state.put(taskID, sessionState{Launcher: "agy", Cwd: cwd})
	row := proto.Session{SessionID: taskID, Cwd: cwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base}
	pushAgyRow(t, n1, host1, row)

	clock1.set(base.Add(2 * time.Minute))
	n1.sweepAgyIdleCompactions(t.Context(), clock1.get())
	waitFor(t, "node1 sent /compact", func() bool { return len(host1.got("session.send")) == 1 })

	settledAt := base.Add(2*time.Minute + 5*time.Second)
	pushAgyRow(t, n1, host1, proto.Session{SessionID: taskID, Cwd: cwd, Status: proto.StatusWorking, Rev: 2, ContextTokens: 250_000, UpdatedAt: base.Add(2*time.Minute + time.Second)})
	settledRow := proto.Session{SessionID: taskID, Cwd: cwd, Status: proto.StatusDone, Rev: 3, ContextTokens: 250_000, UpdatedAt: settledAt}
	pushAgyRow(t, n1, host1, settledRow)
	waitFor(t, "node1 persisted watermark", func() bool {
		at, ok := n1.persistedAgyIdleCompacted(taskID)
		return ok && !at.IsZero()
	})
	// Subsequent state.put without AgyIdleCompacted must preserve the persisted watermark.
	n1.state.put(taskID, sessionState{Launcher: "agy", Cwd: cwd})
	if at, ok := n1.persistedAgyIdleCompacted(taskID); !ok || at.IsZero() {
		t.Fatalf("state.put cleared AgyIdleCompacted watermark: ok=%v at=%s", ok, at)
	}

	// Simulated node restart round-tripping through db.NodeSession (exactly like Hub state.put / state.load).
	n2, host2, _ := runtimeCompactFixture(t)
	clock2 := setAgyIdleClock(n2, base.Add(2*time.Hour))
	n2.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 1, ContextTokens: 200_000})
	loaded := map[string]sessionState{}
	for id, raw := range persistedJSON {
		var hubRow db.NodeSession
		if err := json.Unmarshal(raw, &hubRow); err != nil {
			t.Fatalf("unmarshal db.NodeSession: %v", err)
		}
		hubOut, err := json.Marshal(hubRow)
		if err != nil {
			t.Fatalf("marshal db.NodeSession: %v", err)
		}
		var st sessionState
		if err := json.Unmarshal(hubOut, &st); err != nil {
			t.Fatalf("unmarshal sessionState: %v", err)
		}
		loaded[id] = st
	}
	n2.state.merge(loaded)
	pushAgyRow(t, n2, host2, settledRow)

	// Sweep after restart must NOT re-compact while UpdatedAt has not advanced past the watermark.
	n2.sweepAgyIdleCompactions(t.Context(), clock2.get())
	if _, ready := agyIdleReadyNow(n2, n2.runtimes.ownerOf(taskID), settledRow, clock2.get()); ready {
		t.Fatal("restarted node re-marked compacted session ready without new activity")
	}
	if got := len(host2.got("session.send")); got != 0 {
		t.Fatalf("restarted node sent %d compactions, want 0", got)
	}

	// A tiny 2s trailing tick still respects the watermark.
	trailing := settledRow
	trailing.Rev, trailing.UpdatedAt = 4, settledAt.Add(2*time.Second)
	pushAgyRow(t, n2, host2, trailing)
	if _, ready := agyIdleReadyNow(n2, n2.runtimes.ownerOf(taskID), trailing, clock2.get()); ready {
		t.Fatal("trailing 2s tick prematurely cleared persisted watermark")
	}

	// Real newer activity past the watermark clears it and makes the session eligible again once idle.
	activeAt := base.Add(3 * time.Hour)
	activeRow := settledRow
	activeRow.Rev, activeRow.UpdatedAt = 5, activeAt
	pushAgyRow(t, n2, host2, activeRow)
	if _, ok := n2.persistedAgyIdleCompacted(taskID); ok {
		t.Fatal("persisted watermark not cleared after newer activity")
	}
	clock2.set(activeAt.Add(2 * time.Minute))
	if _, ready := agyIdleReadyNow(n2, n2.runtimes.ownerOf(taskID), activeRow, clock2.get()); !ready {
		t.Fatal("session should be ready again after watermark cleared and idle elapsed")
	}
}

func TestAgyIdlePolicyPersistsAcrossNodeRestart(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()

	// Fresh node with no persisted policy preserves upstream default (Enabled=true).
	nFresh := &Node{dir: dir}
	if p := nFresh.agyIdleCompactionPolicy(); !p.Enabled {
		t.Fatalf("fresh node default policy Enabled = %v, want true", p.Enabled)
	}

	// Node 1 saves Hub-configured Enabled=false policy to disk.
	n1 := &Node{dir: dir}
	n1.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{
		Enabled: false, IdleMinutes: 15, ContextTokens: 250_000,
	})
	if _, err := os.Stat(filepath.Join(dir, "agy-idle-compaction.json")); err != nil {
		t.Fatalf("persisted policy file missing: %v", err)
	}

	// Node 2 restarts against the same dir BEFORE receiving node.configure: must stay Enabled=false.
	n2, _ := runtimeNode(t)
	n2.dir = dir
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"] = "agy", "Antigravity", "agy"
	host2 := dialRuntime(t, n2, hello)

	got := n2.agyIdleCompactionPolicy()
	if got.Enabled || got.IdleMinutes != 15 || got.ContextTokens != 250_000 {
		t.Fatalf("restarted node policy = %+v, want Enabled=false IdleMinutes=15 ContextTokens=250000", got)
	}
	clock2 := setAgyIdleClock(n2, base)
	taskID := "agy-33333333-4444-5555-6666-777777777777"
	cwd := filepath.Join(n2.home, "proj")
	n2.state.put(taskID, sessionState{Launcher: "agy", Cwd: cwd})
	pushAgyRow(t, n2, host2, proto.Session{
		SessionID: taskID, Cwd: cwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 300_000, UpdatedAt: base,
	})
	clock2.set(base.Add(30 * time.Minute))
	n2.sweepAgyIdleCompactions(t.Context(), clock2.get())
	if sends := host2.got("session.send"); len(sends) != 0 {
		t.Fatalf("disabled persisted policy still compacted: %s", sends)
	}
}

func TestSessionStartSubagentProvenance(t *testing.T) {
	n, _ := runtimeNode(t)
	n.mu.Lock()
	n.machineID = "mac-studio"
	n.mu.Unlock()
	hello := agyTestHello(agyRuntimeID)
	hello["launcher"] = "agy-test"
	hello["caps"] = map[string]any{"start": true, "send": true, "assistant": true}
	rt := dialRuntime(t, n, hello)
	launcherName := "agy-test"
	const childID = "agy-44444444-5555-6666-7777-888888888888"
	rt.mu.Lock()
	rt.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{
				"session": proto.Session{
					SessionID: childID,
					Cwd:       n.home,
					Status:    proto.StatusWorking,
				},
			}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	rt.mu.Unlock()

	// Resume + is_subagent must be rejected.
	badRaw, _ := json.Marshal(map[string]any{
		"cwd":               n.home,
		"launcher":          "agy",
		"resume_session_id": childID,
		"is_subagent":       true,
	})
	if _, err := n.handle(t.Context(), "session.start", badRaw); err == nil {
		t.Fatal("expected resume with is_subagent to fail")
	} else {
		var re *rpc.Error
		if !strings.Contains(err.Error(), "subagent") && (re == nil) {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	// Start with explicit subagent provenance.
	startRaw, _ := json.Marshal(map[string]any{
		"cwd":               n.home,
		"launcher":          launcherName,
		"is_subagent":       true,
		"parent_session_id": "parent-sess-1",
		"parent_machine_id": "remote-box",
		"subagent_origin":   proto.SubagentOriginDispatch,
	})
	out, err := n.handle(t.Context(), "session.start", startRaw)
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	resMap, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(resMap, &startRes); err != nil {
		t.Fatal(err)
	}
	if !startRes.Session.IsSubagent || startRes.Session.ParentSessionID != "parent-sess-1" ||
		startRes.Session.ParentMachineID() != "remote-box" || startRes.Session.SubagentOrigin() != proto.SubagentOriginDispatch {
		t.Fatalf("start response missing subagent provenance: %+v", startRes.Session)
	}

	// Persisted state survives subsequent state.put and db.NodeSession round-trip.
	n.state.put(childID, sessionState{Launcher: "agy", Cwd: n.home})
	st, ok := n.state.get(childID)
	if !ok || !st.IsSubagent || st.ParentSessionID != "parent-sess-1" || st.ParentMachineID != "remote-box" || st.SubagentOrigin != proto.SubagentOriginDispatch {
		t.Fatalf("state lost subagent provenance after put: ok=%v st=%+v", ok, st)
	}
	rawSt, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var dbRow db.NodeSession
	if err := json.Unmarshal(rawSt, &dbRow); err != nil {
		t.Fatal(err)
	}
	if !dbRow.IsSubagent || dbRow.ParentSessionID != "parent-sess-1" || dbRow.ParentMachineID != "remote-box" || dbRow.SubagentOrigin != proto.SubagentOriginDispatch {
		t.Fatalf("db.NodeSession dropped subagent provenance: %+v", dbRow)
	}

	// decorateState restores subagent fields on non-blocked sessions.
	row := proto.Session{SessionID: childID, Cwd: n.home, Status: proto.StatusDone}
	n.decorateState(&row, false)
	if !row.IsSubagent || row.ParentSessionID != "parent-sess-1" || row.ParentMachineID() != "remote-box" || row.SubagentOrigin() != proto.SubagentOriginDispatch {
		t.Fatalf("decorateState did not restore subagent provenance: %+v", row)
	}

	// Preserve #4494: blocked subagent stays surfaced as top-level with asking_parent_session_id.
	blocked := proto.Session{SessionID: childID, Cwd: n.home, Status: proto.StatusBlocked}
	n.decorateState(&blocked, false)
	if blocked.IsSubagent || blocked.AskingParentSessionID() != "parent-sess-1" {
		t.Fatalf("blocked subagent should surface with asking_parent_session_id: is_subagent=%v asking=%q", blocked.IsSubagent, blocked.AskingParentSessionID())
	}

	// Idle auto-compaction skips explicit subagent sessions.
	h := n.runtimes.byRuntime(agyRuntimeID)
	if n.agySessionSafeIdle(h, proto.Session{SessionID: childID, Status: proto.StatusDone}) {
		t.Fatal("agySessionSafeIdle returned true for explicit subagent session")
	}
}

func TestAgyDesktopA2ACallerVerification(t *testing.T) {
	n, _ := runtimeNode(t)
	const (
		rawA  = "aaaa1111-1111-4111-8111-111111111111"
		rawB  = "bbbb2222-2222-4222-8222-222222222222"
		sessA = "desktop-agy-" + rawA
		sessB = "desktop-agy-" + rawB
	)

	hello := map[string]any{
		"runtime":   "desktop-agy",
		"agent":     "antigravity-desktop",
		"name":      "Antigravity Desktop",
		"version":   "0.1.0",
		"host_pids": []int{5000},
		"caps":      map[string]any{"assistant": false},
	}
	rt, err := helloAt(t, n.runtimeHost.path, withInstance(hello, "desktop-main"))
	if err != nil {
		t.Fatal(err)
	}
	publishRuntimeSessions(t, n, rt, sessA, sessB)
	setRuntimeConnPID(t, n, "desktop-agy", 4000) // launchd companion PID (sibling of language_server 5000)

	origHubPIDs := agyDesktopHubPIDsOf
	t.Cleanup(func() { agyDesktopHubPIDsOf = origHubPIDs })
	agyDesktopHubPIDsOf = func(string) []int { return nil }

	parents := map[int]int{
		// language_server (5000) -> direct MCP server (5100)
		5100: 5000,
		// language_server (5000) -> shell (5200) -> personad tool (5201)
		5200: 5000,
		5201: 5200,
		// language_server (5000) -> shell (5300 pinned to rawA) -> spoofed child (5301 forging rawB)
		5300: 5000,
		5301: 5300,
		// language_server (5000) -> env-less shell (5400) -> grandchild (5401 forging MCPConversationID)
		5400: 5000,
		5401: 5400,
		// second language_server (6000) -> shell (6100) -> personad tool (6101)
		6100: 6000,
		6101: 6100,
		// unrelated process tree (9000 -> 9001)
		9001: 9000,
	}
	envs := map[int]map[string]string{
		5200: {agyConversationEnv: rawA},
		5201: {agyConversationEnv: rawA},
		5300: {agyConversationEnv: rawA},
		5301: {agyConversationEnv: rawB, "PERSONA_SESSION_ID": sessB},
		6100: {agyConversationEnv: rawB},
		6101: {agyConversationEnv: rawB},
		9000: {agyConversationEnv: rawA, "PERSONA_SESSION_ID": sessA},
		9001: {agyConversationEnv: rawA, "PERSONA_SESSION_ID": sessA},
	}
	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	paneEnvOfPID = func(pid int) map[string]string { return envs[pid] }
	parent := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 1, nil
	}

	// 1. Verified via hello host_pids (CLI tool inside language_server -> shell -> personad).
	if got := n.a2aAgentCallerOf(5201, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, ""); got != sessA {
		t.Fatalf("desktop-agy CLI caller via host_pids = %q, want %q", got, sessA)
	}
	// 2. Direct MCP server child (runtimeIdx == 1) carrying MCPConversationID in _meta.
	if got := n.a2aAgentCallerOf(5100, parent, sockRequest{Kind: "mcp.call", Name: "a2a_sessions", MCPConversationID: rawA}, ""); got != sessA {
		t.Fatalf("desktop-agy direct MCP caller via _meta = %q, want %q", got, sessA)
	}
	// 3. Grandchild shell (runtimeIdx == 2) attempting to spoof MCPConversationID is rejected (both env-less and mismatching).
	if got := n.a2aAgentCallerOf(5401, parent, sockRequest{Kind: "mcp.call", Name: "a2a_send", MCPConversationID: rawB}, ""); got != "" {
		t.Fatalf("env-less grandchild shell spoofed MCPConversationID as %q", got)
	}
	if got := n.a2aAgentCallerOf(5301, parent, sockRequest{Kind: "mcp.call", Name: "a2a_send", MCPConversationID: rawB}, ""); got != "" {
		t.Fatalf("mismatching grandchild shell spoofed MCPConversationID as %q", got)
	}
	// 4. Child inside rawA shell forging rawB env is rejected when claiming sessB.
	if got := n.a2aAgentCallerOf(5301, parent, sockRequest{Kind: "mcp.call", Name: "a2a_send", SessionID: sessB}, sessB); got != "" {
		t.Fatalf("cross-session spoof succeeded as %q", got)
	}
	// 5. Unrelated local process forging env is rejected.
	if got := n.a2aAgentCallerOf(9001, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, ""); got != "" {
		t.Fatalf("unrelated process forged desktop-agy caller as %q", got)
	}

	// 6. Dynamic runtime.host_pids event updates verified host PIDs to 6000 and drops 5000.
	if err := rt.peer.Notify("runtime.host_pids", map[string]any{"pids": []int{6000}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime.host_pids applied", func() bool {
		return n.a2aAgentCallerOf(6101, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, "") == sessB
	})
	if got := n.a2aAgentCallerOf(5201, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, ""); got != "" {
		t.Fatalf("old host_pid still verified after runtime.host_pids replacement: %q", got)
	}

	// 7. Hub daemon discovery fallback (agyDesktopHubPIDsOf) verifies language_server even without companion host_pids.
	if err := rt.peer.Notify("runtime.host_pids", map[string]any{"pids": []int{}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "host_pids cleared", func() bool {
		return n.a2aAgentCallerOf(6101, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, "") == ""
	})
	agyDesktopHubPIDsOf = func(string) []int { return []int{5000} }
	if got := n.a2aAgentCallerOf(5201, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, ""); got != sessA {
		t.Fatalf("hub discovery fallback failed: got %q, want %q", got, sessA)
	}

	// 8. Remote daemon runtime never vouches for local processes.
	hDesk := setRuntimeConnPID(t, n, "desktop-agy", 4000)
	hDesk.mu.Lock()
	hDesk.daemon = "remote-daemon"
	hDesk.mu.Unlock()
	if got := n.a2aAgentCallerOf(5201, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, ""); got != "" {
		t.Fatalf("remote daemon desktop-agy vouched for local process as %q", got)
	}
}

func TestReadAgyDesktopHubPIDsValidation(t *testing.T) {
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	origAlive := agyDesktopHubAlive
	t.Cleanup(func() { agyDesktopHubAlive = origAlive })
	agyDesktopHubAlive = func(pid, port int) bool { return pid == 7777 && port == 51234 }
	home := t.TempDir()
	daemonDir := filepath.Join(home, ".gemini", "antigravity", "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	valid := filepath.Join(daemonDir, "hub_51234.json")
	if err := os.WriteFile(valid, []byte(`{"pid":7777,"httpPort":51234,"csrfToken":"tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Stale/dead hub descriptor is ignored even when file invariants pass.
	dead := filepath.Join(daemonDir, "hub_51237.json")
	if err := os.WriteFile(dead, []byte(`{"pid":7778,"httpPort":51237,"csrfToken":"tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Mismatched port is ignored.
	badPort := filepath.Join(daemonDir, "hub_51235.json")
	if err := os.WriteFile(badPort, []byte(`{"pid":8888,"httpPort":99999,"csrfToken":"tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// World-readable file is ignored on Unix.
	if runtime.GOOS != "windows" {
		world := filepath.Join(daemonDir, "hub_51236.json")
		if err := os.WriteFile(world, []byte(`{"pid":9999,"httpPort":51236,"csrfToken":"tok"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(world, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pids := readAgyDesktopHubPIDs(home)
	if len(pids) != 1 || pids[0] != 7777 {
		t.Fatalf("readAgyDesktopHubPIDs = %v, want [7777]", pids)
	}
}

func TestReadAgyDesktopHubPIDsIDEAndEnvDir(t *testing.T) {
	origAlive := agyDesktopHubAlive
	t.Cleanup(func() { agyDesktopHubAlive = origAlive })
	agyDesktopHubAlive = func(int, int) bool { return true }
	writeHub := func(t *testing.T, root string, port, pid int) {
		t.Helper()
		daemonDir := filepath.Join(root, "daemon")
		if err := os.MkdirAll(daemonDir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", port))
		raw := fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"tok"}`, pid, port)
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("discovers antigravity-ide descriptor when default antigravity dir is absent", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
		home := t.TempDir()
		writeHub(t, filepath.Join(home, ".gemini", "antigravity-ide"), 52001, 4100)

		pids := readAgyDesktopHubPIDs(home)
		if !slices.Equal(pids, []int{4100}) {
			t.Fatalf("readAgyDesktopHubPIDs(ide only) = %v, want [4100]", pids)
		}
	})

	t.Run("merges both antigravity and antigravity-ide descriptors", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
		home := t.TempDir()
		writeHub(t, filepath.Join(home, ".gemini", "antigravity"), 52001, 4100)
		writeHub(t, filepath.Join(home, ".gemini", "antigravity-ide"), 52002, 4200)

		pids := readAgyDesktopHubPIDs(home)
		if !slices.Equal(pids, []int{4100, 4200}) {
			t.Fatalf("readAgyDesktopHubPIDs(both) = %v, want [4100 4200]", pids)
		}
	})

	t.Run("scopes strictly to ANTIGRAVITY_APP_DATA_DIR when set", func(t *testing.T) {
		home := t.TempDir()
		customDir := filepath.Join(t.TempDir(), "custom-agy-desktop")
		writeHub(t, filepath.Join(home, ".gemini", "antigravity"), 52001, 4100)
		writeHub(t, customDir, 52003, 4300)
		t.Setenv("ANTIGRAVITY_APP_DATA_DIR", customDir)

		pids := readAgyDesktopHubPIDs(home)
		if !slices.Equal(pids, []int{4300}) {
			t.Fatalf("readAgyDesktopHubPIDs(env) = %v, want [4300]", pids)
		}
		// agyDesktopHostPIDs also honors ANTIGRAVITY_APP_DATA_DIR when n.home is empty.
		n := &Node{}
		if got := n.agyDesktopHostPIDs(); !slices.Equal(got, []int{4300}) {
			t.Fatalf("agyDesktopHostPIDs(empty home, env set) = %v, want [4300]", got)
		}
	})
}

func (n *Node) persistedAgyIdleCompacted(id string) (time.Time, bool) {
	if n.state == nil || id == "" {
		return time.Time{}, false
	}
	st, ok := n.state.get(id)
	if !ok || st.AgyIdleCompacted == nil {
		return time.Time{}, false
	}
	return st.AgyIdleCompacted.RowUpdatedAt, true
}
