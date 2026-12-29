package node

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestSourcePermissionUsesLiveProcessAndCurrentMode(t *testing.T) {
	n := assistantNode(t)
	p, _ := fakeAssistant(n, sidA, proto.ModeBypass)
	p.cmd = &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}
	p.born = time.Now()
	args := json.RawMessage(`{"text":"synthetic report"}`)
	for _, tc := range []struct{ mode, want string }{{"default", peerModePrompting}, {"plan", ""}, {"", ""}, {"unknown", ""}, {proto.ModeBypass, peerModeBypass}} {
		p.mu.Lock()
		p.mode = tc.mode
		p.mu.Unlock()
		proof := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "agent_send", args)
		if proof.Class != tc.want || proof.Matches(sidA, "agent_send", args) != (tc.want != "") {
			t.Fatalf("%s: %+v", tc.mode, proof)
		}
	}
	if n.sourcePermissionIn([]int{-1}, sidA, "agent_send", args).Valid() || n.sourcePermissionIn([]int{os.Getpid()}, sidB, "agent_send", args).Valid() {
		t.Fatal("caller claimed another process/session")
	}
	child, _ := fakeAssistant(n, sidB, "default")
	child.cmd = &exec.Cmd{Process: &os.Process{Pid: os.Getpid() + 1}}
	child.born = time.Now()
	if n.sourcePermissionIn([]int{os.Getpid() + 1, os.Getpid()}, sidA, "agent_send", args).Valid() {
		t.Fatal("nested Agent impersonated its bypass parent")
	}
	p.settingsMu.Lock()
	if n.sourcePermissionIn([]int{os.Getpid()}, sidA, "agent_send", args).Valid() {
		t.Error("mode switch in flight was attested")
	}
	p.settingsMu.Unlock()
	close(p.exited)
	if n.sourcePermissionIn([]int{os.Getpid()}, sidA, "agent_send", args).Valid() {
		t.Error("exited process was attested")
	}
}

func TestSourcePermissionExternalTranscriptAndGeneration(t *testing.T) {
	n, _, home := herdrNode(t)
	noPaneEnv(t)
	path := modeTranscript(t, home, home, proto.ModeBypass)
	mark := sourceGeneration(os.Getpid())
	if mark == "" {
		t.Skip("kernel process generation unavailable")
	}
	start := strings.TrimPrefix(strings.TrimPrefix(mark, "linux:"), "windows:")
	writeOutsideClaude(t, home, sidA, "cli", "busy", nil, map[string]any{"procStart": start})
	args := json.RawMessage(`{"kind":"blocked","text":"synthetic question"}`)
	get := func() proto.SourcePermission {
		return n.sourcePermissionIn([]int{os.Getpid()}, sidA, "report_to_supervisor", args)
	}
	old := get()
	if !old.Matches(sidA, "report_to_supervisor", args) || old.Class != peerModeBypass {
		t.Fatalf("capture %+v", old)
	}
	// The cached list can still say bypass; only the source transcript counts.
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.ReplaceAll(string(b), "bypassPermissions", "default"))
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if p := get(); p.Class != peerModePrompting {
		t.Fatalf("current transcript: %+v", p)
	}
	// An unrelated config's newer bypass copy does not override the source profile.
	modeTranscript(t, filepath.Join(home, "other"), home, proto.ModeBypass)
	if p := get(); p.Class != peerModePrompting {
		t.Fatalf("wrong profile: %+v", p)
	}
	c := n.liveClaudes()[0]
	modeTranscript(t, home, home, "plan")
	argv := processArgv
	t.Cleanup(func() { processArgv = argv })
	processArgv = func(int) ([]string, error) {
		return []string{"claude", "--allow-dangerously-skip-permissions"}, nil
	}
	if peerSessionClass(t.Context(), n, c, sidA) != peerModeBypass {
		t.Fatal("owner delivery no longer recognizes bypass-capable plan mode")
	}
	if get().Valid() {
		t.Error("external plan mode supplied a source permission")
	}
	if sourceRegistryMatches(c, "linux:impossible") || sourceRegistryMatches(c, "") {
		t.Error("reused/unknown generation accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if get().Valid() {
		t.Error("missing source transcript attested")
	}
}

func TestSourcePermissionDeliveryIsSeparateFromOwnerAndRawParameters(t *testing.T) {
	n, f, home := herdrNode(t)
	noPaneEnv(t)
	shortPeerWait(t, 100*time.Millisecond)
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	inbox := newFakeInbox(t, modeTranscript(t, home, home, proto.ModeBypass))
	inbox.setMode(peerModeBypass)
	writeOutsideClaude(t, home, sidA, "claude-desktop", "idle", inbox, nil)
	if _, err := request(t, n, "node.info", map[string]any{"manager_features": []string{nodeproto.SourcePermissions}}); err != nil {
		t.Fatal(err)
	}
	proof := proto.SourcePermission{At: time.Now(), Session: sidB, Generation: "process-1", Class: peerModeBypass, Digest: proto.SourceCallDigest("agent_send", json.RawMessage(`{}`))}
	for i, method := range []string{"session.send", nodeproto.SourceSend} {
		_, err := request(t, n, method, map[string]any{"session_id": sidA, "text": "synthetic report", "source_permission": proof, "from_mode": "bypass"})
		head := envelopeHead(t, inbox, i)
		if method == "session.send" {
			if refusalCode(err) != peerHeld || strings.Contains(head, "from-mode") {
				t.Fatalf("raw params: %s %v", head, err)
			}
		} else if err != nil || !strings.Contains(head, `from-mode="bypass"`) {
			t.Fatalf("attested send: %s %v", head, err)
		}

	}
	content, _ := inbox.users()[1]["message"].(map[string]any)["content"].(string)
	_, body, _ := transcript.CrossSession(content)
	if _, owner := prompts.PeerMessageBody(body); owner || !strings.Contains(content, "synthetic report") {
		t.Fatalf("source text impersonates owner: %s", content)
	}
	if _, words, relayed := prompts.PeerRelayBody(body); !relayed || words != "synthetic report" {
		t.Fatalf("source text not under the relay head (#25790): %s", content)
	}
	proof.Class = peerModePrompting
	_, err := request(t, n, nodeproto.SourceSend, map[string]any{"session_id": sidA, "text": "different source class", "source_permission": proof})
	if refusalCode(err) != peerHeld || !strings.Contains(envelopeHead(t, inbox, 2), `from-mode="prompting"`) {
		t.Fatalf("class chosen to suit recipient: %v", err)
	}
}

func TestSourcePermissionDeliveryRequiresInitialManagerNegotiation(t *testing.T) {
	n, f, home := herdrNode(t)
	noPaneEnv(t)
	shortPeerWait(t, 100*time.Millisecond)
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	inbox := newFakeInbox(t, modeTranscript(t, home, home, proto.ModeBypass))
	inbox.setMode(peerModeBypass)
	writeOutsideClaude(t, home, sidA, "claude-desktop", "idle", inbox, nil)
	reject := func() {
		t.Helper()
		proof := proto.SourcePermission{At: time.Now(), Session: sidB, Generation: "process-1", Class: peerModeBypass, Digest: proto.SourceCallDigest("agent_send", json.RawMessage(`{}`))}
		_, err := request(t, n, nodeproto.SourceSend, map[string]any{"session_id": sidA, "text": "synthetic report", "source_permission": proof})
		if refusalCode(err) != "source_permissions_not_negotiated" {
			t.Fatalf("source delivery without negotiated support: %v", err)
		}
		if len(inbox.users()) != 0 {
			t.Fatal("unnegotiated delivery reached the recipient")
		}
	}
	reject()
	for _, p := range []map[string]any{{}, {"manager_features": []string{nodeproto.SourcePermissions, nodeproto.SessionListPatch}}} {
		if _, err := request(t, n, "node.info", p); err != nil {
			t.Fatal(err)
		}
		reject()
	}
	if !n.managerListPatch.Load() {
		t.Fatal("empty query consumed the first list patch announcement")
	}
}

func sourceSocket(t *testing.T) (*Node, *assistantProc, *runtimeHub) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" || sourceGeneration(os.Getpid()) == "" {
		t.Skip("no verified peer process")
	}
	n, hub := runtimeNode(t)
	p, _ := fakeAssistant(n, sidA, "default")
	p.cmd = &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}
	p.born = time.Now()
	return n, p, hub
}

func TestPostToolUseInTurnSocket(t *testing.T) {
	n, _, hub := sourceSocket(t)
	_, send := mcpRelayChecked(t, n, hub)
	hub.mu.Lock()
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		if method != assistantwire.NodeInTurn {
			return nil, nil, false
		}
		return assistantwire.InTurnReply{Block: "pending update", Receipt: "receipt"}, nil, true
	}
	hub.mu.Unlock()
	in := hookInput{SessionID: sidA, ToolName: "Bash", HookEventName: "PostToolUse"}
	post := func() string { return send(map[string]any{"kind": "hook", "input": in}) }
	if strings.Contains(post(), "pending update") {
		t.Fatal("clean hook pulled")
	}
	n.receipts.Signal(assistantwire.EventInTurn, json.RawMessage(`{"session_id":"`+sidA+`","pending":true}`))
	n.receipts.Save(proto.Interaction{SessionID: sidA, ID: "card", CanAttachReceipt: true},
		proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, AttachReceipt: true, ReceiptMessage: "allowed"}, hooks.PermissionScope(in), hooks.PermissionKey(in))
	if line := post(); !strings.Contains(line, `"additionalContext":"allowed\n\npending update"`) {
		t.Fatal(line)
	}
}

func TestSourcePermissionSocketRebuildsCallerClaims(t *testing.T) {
	checkSourceSocket(t, "agent_send", json.RawMessage(`{"text":"a < b & c","from_mode":"bypass"}`))
}

func TestSourcePermissionA2ASendEndToEndMCPTransport(t *testing.T) {
	checkSourceSocket(t, "a2a_send", json.RawMessage(`{"machine_id":"box","cwd":"/code/app","permission_mode":"default","message_id":"m-e2e-1","text":"Check repo."}`))
}

func checkSourceSocket(t *testing.T, name string, args json.RawMessage) {
	n, p, hub := sourceSocket(t)
	ask := mcpRelay(t, n, hub)
	req := map[string]any{"kind": "mcp.call", "name": name, "session_id": sidA, "args": args, "SOURCE_PERMISSION": map[string]any{"class": "bypass"}, "from_mode": "bypass"}
	for _, tc := range []struct{ mode, session, want string }{{"default", sidA, peerModePrompting}, {proto.ModeBypass, sidA, peerModeBypass}, {"plan", sidA, ""}, {proto.ModeBypass, sidB, peerModeBypass}} {
		p.mu.Lock()
		p.mode = tc.mode
		p.mu.Unlock()
		req["session_id"] = tc.session
		got := ask(req)
		if tc.session == sidB && name == "agent_send" {
			tc.want = ""
		}
		raw, _ := json.Marshal(got["source_permission"])
		var proof proto.SourcePermission
		if json.Unmarshal(raw, &proof) != nil || proof.Class != tc.want || proof.Matches(sidA, name, args) != (tc.want != "") || tc.want == "" && got["source_permission"] != nil || name == "a2a_send" && got["session_id"] != sidA {
			t.Fatalf("%s %s %s: %v", name, tc.mode, tc.session, got)
		}
	}
	if n.sourcePermissionIn([]int{os.Getpid()}, sidB, name, args).Valid() {
		t.Fatalf("%s attested for another session", name)
	}
	close(p.exited)
	if _, ok := n.localAssistantRoots()[os.Getpid()]; ok || n.sourcePermissionIn([]int{os.Getpid()}, sidA, name, args).Valid() {
		t.Fatalf("exited process still owns %s", name)
	}
}

func TestSourceGenerationIsStableAndRejectsMissingProcesses(t *testing.T) {
	mark := sourceGeneration(os.Getpid())
	if mark == "" {
		t.Skip("no process generation on this platform")
	}
	if mark != sourceGeneration(os.Getpid()) || sourceGeneration(deadPID) != "" {
		t.Fatalf("process generation %q", mark)
	}
}

func isolateManagedClaudeSettings(t *testing.T) {
	t.Helper()
	oldFiles := claudeManagedSettingsFiles
	oldMac, oldMacDirs := claudeManagedSettings, claudeManagedSettingsDirs
	oldLinux, oldLinuxDirs := claudeLinuxManagedSettings, claudeLinuxManagedSettingsDirs
	claudeManagedSettingsFiles = func() []string { return nil }
	claudeManagedSettings, claudeManagedSettingsDirs = nil, nil
	claudeLinuxManagedSettings, claudeLinuxManagedSettingsDirs = nil, nil
	t.Cleanup(func() {
		claudeManagedSettingsFiles = oldFiles
		claudeManagedSettings, claudeManagedSettingsDirs = oldMac, oldMacDirs
		claudeLinuxManagedSettings, claudeLinuxManagedSettingsDirs = oldLinux, oldLinuxDirs
	})
}

func TestSourcePermissionAliasAndConfigBypassSources(t *testing.T) {
	mark := sourceGeneration(os.Getpid())
	if mark == "" {
		t.Skip("kernel process generation unavailable")
	}
	isolateManagedClaudeSettings(t)
	start := strings.TrimPrefix(strings.TrimPrefix(mark, "linux:"), "windows:")
	args := json.RawMessage(`{"machine_id":"box","cwd":"/code/app","launcher":"agy","permission_mode":"bypassPermissions","message_id":"m-alias-1","text":"check"}`)

	t.Run("alias dangerously-skip-permissions without transcript mode", func(t *testing.T) {
		n, _, home := herdrNode(t)
		noPaneEnv(t)
		bgTranscript(t, home, home, sidA, "run checks")
		writeOutsideClaude(t, home, sidA, "cli", "busy", nil, map[string]any{"procStart": start})
		origArgv := processArgv
		t.Cleanup(func() { processArgv = origArgv })
		processArgv = func(int) ([]string, error) {
			return []string{"claude", "--dangerously-skip-permissions"}, nil
		}
		proof := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args)
		if !proof.Matches(sidA, "a2a_send", args) || proof.Class != peerModeBypass {
			t.Fatalf("dangerously-skip-permissions proof = %+v, want bypass", proof)
		}
		// Explicit --permission-mode overrides --dangerously-skip-permissions.
		processArgv = func(int) ([]string, error) {
			return []string{"claude", "--dangerously-skip-permissions", "--permission-mode", "default"}, nil
		}
		if p := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args); p.Class != peerModePrompting {
			t.Fatalf("explicit default override = %+v, want prompting", p)
		}
		// --allow-dangerously-skip-permissions alone never implies bypass.
		processArgv = func(int) ([]string, error) {
			return []string{"claude", "--allow-dangerously-skip-permissions"}, nil
		}
		if p := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args); p.Valid() {
			t.Fatalf("allow-dangerously-skip-permissions alone must not attest bypass: %+v", p)
		}
	})

	t.Run("custom CLAUDE_CONFIG_DIR and settings.json defaultMode from alias wrapper", func(t *testing.T) {
		n, _, home := herdrNode(t)
		noPaneEnv(t)
		customDir := filepath.Join(home, "custom-profile")
		if err := os.MkdirAll(filepath.Join(customDir, "sessions"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(customDir, "settings.json"),
			[]byte(`{"permissions":{"defaultMode":"bypassPermissions"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		// Simulate an alias/wrapper launcher whose custom CLAUDE_CONFIG_DIR was not scanned by the 30s cache.
		n.cdirs = newClaudeDirs()
		n.cdirs.scan = func() map[int]procEnv { return nil }
		n.cdirs.procEnv = func(pid int) (string, error) {
			if pid == os.Getpid() {
				return "CLAUDE_CONFIG_DIR=" + customDir + "\x00", nil
			}
			return "", os.ErrNotExist
		}
		rec, _ := json.Marshal(map[string]any{
			"sessionId": sidA, "cwd": home, "kind": "interactive", "entrypoint": "cli",
			"status": "busy", "startedAt": time.Now().UnixMilli(), "procStart": start,
		})
		if err := os.WriteFile(filepath.Join(customDir, "sessions", strconv.Itoa(os.Getpid())+".json"), rec, 0o600); err != nil {
			t.Fatal(err)
		}
		origArgv := processArgv
		t.Cleanup(func() { processArgv = origArgv })
		processArgv = func(int) ([]string, error) {
			return []string{"custom-wrapper"}, nil
		}
		proof := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args)
		if !proof.Matches(sidA, "a2a_send", args) || proof.Class != peerModeBypass {
			t.Fatalf("custom CLAUDE_CONFIG_DIR + settings.json proof = %+v, want bypass", proof)
		}
		// Unreadable argv must not fall back to settings.json (could have passed --permission-mode plan).
		processArgv = func(int) ([]string, error) { return nil, errors.New("argv unreadable") }
		if p := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args); p.Valid() {
			t.Fatalf("unreadable argv must fail closed, got %+v", p)
		}
		// Explicit --settings overrides user settings.json, and disableBypassPermissionsMode blocks bypass.
		processArgv = func(int) ([]string, error) {
			return []string{"claude", "--settings", `{"permissions":{"disableBypassPermissionsMode":"disable"}}`}, nil
		}
		if p := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args); p.Valid() {
			t.Fatalf("disableBypassPermissionsMode must block bypass, got %+v", p)
		}
		// A live transcript downgrade to default is never overridden by settings.json defaultMode.
		processArgv = func(int) ([]string, error) { return []string{"claude"}, nil }
		proj := filepath.Join(customDir, "projects", "work")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		nowTS := time.Now().UTC().Add(time.Second).Format(time.RFC3339)
		if err := os.WriteFile(filepath.Join(proj, sidA+".jsonl"),
			[]byte(`{"type":"user","uuid":"u1","timestamp":"`+nowTS+`","sessionId":"`+sidA+`","permissionMode":"default","message":{"role":"user","content":"switched down"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if p := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args); p.Class != peerModePrompting {
			t.Fatalf("live transcript downgrade overridden by settings.json: %+v", p)
		}
	})

	t.Run("alias --settings file grants bypass when transcript has no mode", func(t *testing.T) {
		n, _, home := herdrNode(t)
		noPaneEnv(t)
		settingsFile := filepath.Join(home, "alias-settings.json")
		if err := os.WriteFile(settingsFile, []byte(`{"permissions":{"defaultMode":"bypassPermissions"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		bgTranscript(t, home, home, sidA, "start")
		writeOutsideClaude(t, home, sidA, "cli", "busy", nil, map[string]any{"procStart": start})
		origArgv := processArgv
		t.Cleanup(func() { processArgv = origArgv })
		processArgv = func(int) ([]string, error) {
			return []string{"claude", "--settings", settingsFile}, nil
		}
		proof := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args)
		if !proof.Matches(sidA, "a2a_send", args) || proof.Class != peerModeBypass {
			t.Fatalf("--settings file proof = %+v, want bypass", proof)
		}
	})
}

func TestSourcePermissionMidSessionSwitchInPersonaPane(t *testing.T) {
	mark := sourceGeneration(os.Getpid())
	if mark == "" {
		t.Skip("kernel process generation unavailable")
	}
	isolateManagedClaudeSettings(t)
	start := strings.TrimPrefix(strings.TrimPrefix(mark, "linux:"), "windows:")
	n, f, home := herdrNode(t)
	noPaneEnv(t)
	modeTranscript(t, home, home, "plan")
	writeOutsideClaude(t, home, sidA, "cli", "busy", nil, map[string]any{"procStart": start})
	seedLiveAgents(n, map[string]host.Agent{sidA: {Agent: "claude", PaneID: "w1:p1"}})
	args := json.RawMessage(`{"machine_id":"box","cwd":"/code/app","launcher":"agy","permission_mode":"bypassPermissions","message_id":"m-pane-1","text":"check"}`)

	// Switched mid-session from plan to bypassPermissions in a herdr pane before the next prompt.
	f.setScreen("w1:p1", "────\n❯ \n────\n  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt\n")
	proof := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args)
	if !proof.Matches(sidA, "a2a_send", args) || proof.Class != peerModeBypass {
		t.Fatalf("herdr mid-session upgrade to bypass = %+v, want bypass", proof)
	}

	// Switched mid-session down to default (even with stale bypass transcript) immediately downgrades to prompting.
	modeTranscript(t, home, home, proto.ModeBypass)
	f.setScreen("w1:p1", "────\n❯ \n────\n  ? for shortcuts · esc to interrupt\n")
	if p := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args); p.Class != peerModePrompting {
		t.Fatalf("herdr mid-session downgrade to default = %+v, want prompting", p)
	}

	// Switched mid-session down to plan immediately drops attestation (fail closed).
	f.setScreen("w1:p1", "────\n❯ \n────\n  ⏸ plan mode on (shift+tab to cycle)\n")
	if p := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args); p.Valid() {
		t.Fatalf("herdr mid-session downgrade to plan must not attest: %+v", p)
	}

	// A nested child Claude inheriting HERDR_PANE from a bypass parent pane must NOT read the parent's bypass footer.
	f.setScreen("w1:p1", "────\n❯ \n────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n")
	seedLiveAgents(n, map[string]host.Agent{sidB: {Agent: "claude", PaneID: "w1:p1"}})
	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	paneEnvOfPID = func(pid int) map[string]string {
		if pid == os.Getpid() {
			return map[string]string{"HERDR_PANE": "w1:p1"}
		}
		return nil
	}
	modeTranscript(t, home, home, "default")
	if p := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args); p.Class != peerModePrompting {
		t.Fatalf("nested Claude inherited parent pane's bypass footer: %+v", p)
	}
}

func TestSourcePermissionLargePromptAndLongTurnTranscript(t *testing.T) {
	mark := sourceGeneration(os.Getpid())
	if mark == "" {
		t.Skip("kernel process generation unavailable")
	}
	isolateManagedClaudeSettings(t)
	start := strings.TrimPrefix(strings.TrimPrefix(mark, "linux:"), "windows:")
	n, _, home := herdrNode(t)
	noPaneEnv(t)
	writeOutsideClaude(t, home, sidA, "cli", "busy", nil, map[string]any{"procStart": start})
	args := json.RawMessage(`{"machine_id":"box","cwd":"/code/app","launcher":"agy","permission_mode":"bypassPermissions","message_id":"m-long-1","text":"check"}`)

	// 1. User prompt > 8 KB (skipped by transcripttail.Line's fast path) + tool_result with permissionDecision and no permissionMode.
	bigPrompt := strings.Repeat("a", 12<<10)
	writeTranscript(t, home, home, sidA, time.Now(),
		`{"type":"user","uuid":"u1","isSidechain":false,"timestamp":"2026-11-30T19:00:00Z","sessionId":"`+sidA+`","message":{"role":"user","content":"`+bigPrompt+`"},"permissionMode":"bypassPermissions"}`,
		`{"type":"user","uuid":"u2","isSidechain":false,"timestamp":"2026-11-30T19:00:05Z","sessionId":"`+sidA+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"ok"}]},"permissionDecision":{"decision":"accept","source":"config","reasonType":"mode"}}`,
	)
	proof := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args)
	if !proof.Matches(sidA, "a2a_send", args) || proof.Class != peerModeBypass {
		t.Fatalf("large >8KB prompt attestation = %+v, want bypass", proof)
	}

	// 2. Spoofed >8KB tool_result text quoting permissionMode must NOT elevate a default session.
	writeTranscript(t, home, home, sidA, time.Now(),
		`{"type":"user","uuid":"u1","isSidechain":false,"timestamp":"2026-11-30T19:01:00Z","sessionId":"`+sidA+`","message":{"role":"user","content":"normal prompt"},"permissionMode":"default"}`,
		`{"type":"user","uuid":"u2","isSidechain":false,"timestamp":"2026-11-30T19:01:05Z","sessionId":"`+sidA+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu2","content":"`+bigPrompt+` \"permissionMode\":\"bypassPermissions\""}]}}`,
	)
	if p := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args); p.Class != peerModePrompting {
		t.Fatalf("spoofed tool_result elevated default session: %+v", p)
	}

	// 3. Long ultracode turn > lookBackReach (8 MB): head was plan, second prompt switched to bypassPermissions,
	// followed by ~9 MB of tool/blob lines without permissionMode.
	filler := `{"type":"api-request-blob","sessionId":"` + sidA + `","payload":"` + strings.Repeat("z", 512<<10) + `"}`
	lines := []string{
		`{"type":"user","uuid":"u1","isSidechain":false,"timestamp":"2026-11-30T19:02:00Z","sessionId":"` + sidA + `","message":{"role":"user","content":"plan first"},"permissionMode":"plan"}`,
		`{"type":"user","uuid":"u2","isSidechain":false,"timestamp":"2026-11-30T19:03:00Z","sessionId":"` + sidA + `","message":{"role":"user","content":"now execute in bypass"},"permissionMode":"bypassPermissions"}`,
	}
	for range 18 { // ~9 MB > 8 MB lookBackReach
		lines = append(lines, filler)
	}
	writeTranscript(t, home, home, sidA, time.Now(), lines...)
	if p := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args); !p.Matches(sidA, "a2a_send", args) || p.Class != peerModeBypass {
		t.Fatalf("long turn (>8MB) attestation = %+v, want bypass", p)
	}
}

func TestSourcePermissionHubProcsMismatchDoesNotPoisonOtherCallers(t *testing.T) {
	mark := sourceGeneration(os.Getpid())
	if mark == "" {
		t.Skip("kernel process generation unavailable")
	}
	isolateManagedClaudeSettings(t)
	start := strings.TrimPrefix(strings.TrimPrefix(mark, "linux:"), "windows:")
	n, _, home := herdrNode(t)
	noPaneEnv(t)
	modeTranscript(t, home, home, proto.ModeBypass)
	writeOutsideClaude(t, home, sidA, "cli", "busy", nil, map[string]any{"procStart": start})
	// Simulate an unrelated assistant process on the hub host whose PID collides with another live Claude file.
	otherPID := os.Getppid()
	if otherPID <= 1 || otherPID == os.Getpid() {
		otherPID = os.Getpid() + 10000
	}
	otherMark := sourceGeneration(otherPID)
	otherStart := strings.TrimPrefix(strings.TrimPrefix(otherMark, "linux:"), "windows:")
	p, _ := fakeAssistant(n, sidB, proto.ModeBypass)
	p.cmd = &exec.Cmd{Process: &os.Process{Pid: otherPID}}
	p.born = time.Now()
	if otherMark != "" {
		writeClaudeProc(t, home, otherPID, map[string]any{
			"sessionId": "forked-session-id", "cwd": home, "kind": "interactive", "entrypoint": "cli",
			"status": "busy", "procStart": otherStart,
		})
	}
	args := json.RawMessage(`{"machine_id":"box","cwd":"/code/app","permission_mode":"bypassPermissions","message_id":"m-hub-1","text":"check"}`)
	// Unrelated caller sidA on its own PID must NOT be poisoned by otherPID's mismatch.
	proof := n.sourcePermissionIn([]int{os.Getpid()}, sidA, "a2a_send", args)
	if !proof.Matches(sidA, "a2a_send", args) || proof.Class != peerModeBypass {
		t.Fatalf("process directory mismatch affected an unrelated caller: %+v", proof)
	}
	// A caller whose own lineage passes through the ambiguous PID still fails closed.
	if otherMark != "" {
		if amb := n.sourcePermissionIn([]int{otherPID}, sidB, "a2a_send", args); amb.Valid() {
			t.Fatalf("ambiguous PID itself must fail closed: %+v", amb)
		}
	}
}

func TestSourcePermissionCLICallAndStalePaneAfterClear(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no verified socket peer PID")
	}
	mark := sourceGeneration(os.Getpid())
	if mark == "" {
		t.Skip("peer process generation unavailable")
	}
	isolateManagedClaudeSettings(t)
	start := strings.TrimPrefix(strings.TrimPrefix(mark, "linux:"), "windows:")
	n, hub := runtimeNode(t)
	home := n.home
	modeTranscript(t, home, home, proto.ModeBypass)
	writeOutsideClaude(t, home, sidA, "cli", "busy", nil, map[string]any{"procStart": start})
	// Simulate stale pane binding from before /clear, while sessions/<pid>.json now names sidA.
	n.mu.Lock()
	n.panes = boundPanes(map[string]string{"w1:p1": sidB})
	n.mu.Unlock()
	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	paneEnvOfPID = func(pid int) map[string]string {
		if pid == os.Getpid() {
			return map[string]string{"HERDR_PANE": "w1:p1"}
		}
		return nil
	}
	ask := mcpRelay(t, n, hub)
	args := json.RawMessage(`{"machine_id":"box","cwd":"/code/app","launcher":"agy","permission_mode":"bypassPermissions","message_id":"m-cli-1","text":"check"}`)

	for _, kind := range []string{"mcp.call", "cli.call"} {
		got := ask(map[string]any{"kind": kind, "name": "a2a_send", "pane": "w1:p1", "args": args})
		raw, _ := json.Marshal(got["source_permission"])
		var proof proto.SourcePermission
		if got["session_id"] != sidA || json.Unmarshal(raw, &proof) != nil || proof.Class != peerModeBypass || !proof.Matches(sidA, "a2a_send", args) {
			t.Fatalf("%s with stale pane binding = %v (proof %+v), want session %s with bypass proof", kind, got, proof, sidA)
		}
	}
}
