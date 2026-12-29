//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

const (
	hookConvA = "11111111-1111-4111-8111-111111111111"
	hookConvB = "22222222-2222-4222-8222-222222222222"
)

func agyRow(pane, herdrConv string) host.Agent {
	a := host.Agent{Agent: agyAgent, PaneID: pane}
	if herdrConv != "" {
		a.AgentSession = &host.AgentSession{Source: "herdr:antigravity_cli", Agent: agyAgent, Kind: "id", Value: herdrConv}
	}
	return a
}

// agyNode is a node whose engines list the given rows (by host kind).
func agyNode(t *testing.T, rows map[string][]host.Agent) *Node {
	t.Helper()
	root := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(root, "antigravity-cli"))
	n := &Node{home: root, dir: filepath.Join(root, "node"), bin: "/opt/personad", panes: panes.SeededForTest(nil, map[string]host.Agent{}, nil)}
	for kind, as := range rows {
		seedHostAnswer(n, kind, 1, as, nil)
		for _, a := range as {
			seedLiveAgent(n, otherSession(a), a)
		}
	}
	return n
}

// agyReportedIn is the one conversation the pane of row id is reported in, "" when that is contested.
func agyReportedIn(n *Node, id, pane string) string {
	pair, _ := n.panes.View().AgyReportsOf(id, pane)
	return pair.Agreed()
}

func TestAgyHookReportBindsEveryEngine(t *testing.T) {
	panes := []struct{ kind, pane string }{
		{host.Herdr, "w1:p1"},
		{host.HerdrCore, "herdr-core:t7"},
		{host.Orca, "orca:tab1:leaf1"},
		{host.Tern, "tern:b3"},
	}
	for _, p := range panes {
		row := agyRow(p.pane, "")
		n := agyNode(t, map[string][]host.Agent{p.kind: {row}})
		id := otherSession(row)
		if got := agyReportedIn(n, id, p.pane); got != "" {
			t.Fatalf("%s: conversation before any report: %q", p.pane, got)
		}
		if r := n.hookReport(p.pane, "PreInvocation", hookConvA); r["ok"] != true {
			t.Fatalf("%s: report refused", p.pane)
		}
		if got := agyReportedIn(n, id, p.pane); got != hookConvA {
			t.Errorf("%s: conversation = %q", p.pane, got)
		}
	}
}

func TestAgyHookReportValidation(t *testing.T) {
	row := agyRow("w1:p1", "")
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {row}})
	for name, in := range map[string]nodeclient.AgyReport{
		"not a uuid":     {Event: "PreInvocation", Conversation: "../etc"},
		"unknown event":  {Event: "UnknownEvent", Conversation: hookConvA},
		"path outside":   {Event: "Stop", Conversation: hookConvA, TranscriptPath: "/etc/passwd"},
		"path traversal": {Event: "Stop", Conversation: hookConvA, TranscriptPath: filepath.Join(n.agyDataRoot(), "..", "x")},
		"empty conv":     {Event: "Stop"},
	} {
		b, _ := json.Marshal(in)
		if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: b}); r["ok"] != false {
			t.Errorf("%s: accepted", name)
		}
	}
	if r := n.agyHookKind(sockRequest{Input: []byte(`{}`)}); r["ok"] != false {
		t.Error("no pane: accepted")
	}
	good, _ := json.Marshal(nodeclient.AgyReport{Event: "Stop", Conversation: hookConvA,
		TranscriptPath: filepath.Join(n.agyDataRoot(), "brain", hookConvA, ".system_generated", "logs", "transcript.jsonl")})
	if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: good}); r["ok"] != true {
		t.Error("a transcript in the data directory was refused")
	}
}

func TestAgyHookReportAcceptsMultiAccountDataRoot(t *testing.T) {
	row := agyRow("w1:p1", "")
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {row}})
	altRoot := filepath.Join(t.TempDir(), "account-work", ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(altRoot, "brain", hookConvA), 0o700); err != nil {
		t.Fatal(err)
	}
	unverifiedRoot := filepath.Join(t.TempDir(), "no-brain-dir")
	if err := os.MkdirAll(unverifiedRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	origPaneRoots := agyPaneRoots
	scans := 0
	agyPaneRoots = func(_ *Node, _ context.Context, pane string) []string {
		if pane != "w1:p1" {
			return nil
		}
		scans++
		return []string{altRoot, unverifiedRoot}
	}
	t.Cleanup(func() { agyPaneRoots = origPaneRoots })

	altTranscript := filepath.Join(altRoot, "brain", hookConvA, ".system_generated", "logs", "transcript.jsonl")
	first, _ := json.Marshal(nodeclient.AgyReport{
		Event:          "PreInvocation",
		Conversation:   hookConvA,
		TranscriptPath: altTranscript,
	})
	if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: first}); r["ok"] != true {
		t.Fatalf("multi-account hook report was refused: %+v", r)
	}
	if scans != 1 {
		t.Fatalf("agyPaneRoots scans = %d, want 1", scans)
	}
	if got := n.agyRootKnownFor(hookConvA); got != altRoot {
		t.Fatalf("agyRootKnownFor(%s) = %q, want %q", hookConvA, got, altRoot)
	}

	// Second hook uses cached extra root without rescanning pane processes.
	second, _ := json.Marshal(nodeclient.AgyReport{
		Event:          "Stop",
		Conversation:   hookConvA,
		TranscriptPath: altTranscript,
	})
	if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: second}); r["ok"] != true {
		t.Fatalf("second multi-account hook report was refused: %+v", r)
	}
	if scans != 1 {
		t.Fatalf("second hook unexpectedly rescanned pane processes: scans = %d", scans)
	}

	// Outside paths, traversals, and roots lacking a brain directory remain rejected.
	for name, badPath := range map[string]string{
		"outside":         "/etc/passwd",
		"alt traversal":   filepath.Join(altRoot, "..", "outside"),
		"unverified root": filepath.Join(unverifiedRoot, "transcript.jsonl"),
	} {
		b, _ := json.Marshal(nodeclient.AgyReport{Event: "Stop", Conversation: hookConvA, TranscriptPath: badPath})
		if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: b}); r["ok"] != false {
			t.Errorf("%s (%q): unexpectedly accepted", name, badPath)
		}
	}
}

func TestAgyHookReportCoalescesConcurrentPaneScan(t *testing.T) {
	row := agyRow("w1:p1", "")
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {row}})
	altRoot := filepath.Join(t.TempDir(), "account-concurrent", ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(altRoot, "brain", hookConvA), 0o700); err != nil {
		t.Fatal(err)
	}

	scanStarted := make(chan struct{})
	releaseScan := make(chan struct{})
	var scans atomic.Int32
	origPaneRoots := agyPaneRoots
	agyPaneRoots = func(_ *Node, _ context.Context, pane string) []string {
		if pane != "w1:p1" {
			return nil
		}
		if scans.Add(1) == 1 {
			close(scanStarted)
			<-releaseScan
		}
		return []string{altRoot}
	}
	t.Cleanup(func() { agyPaneRoots = origPaneRoots })

	altTranscript := filepath.Join(altRoot, "brain", hookConvA, ".system_generated", "logs", "transcript.jsonl")
	first, _ := json.Marshal(nodeclient.AgyReport{Event: "PreInvocation", Conversation: hookConvA, TranscriptPath: altTranscript})
	second, _ := json.Marshal(nodeclient.AgyReport{Event: "Stop", Conversation: hookConvA, TranscriptPath: altTranscript})

	firstDone := make(chan map[string]any, 1)
	go func() { firstDone <- n.agyHookKind(sockRequest{Pane: "w1:p1", Input: first}) }()
	<-scanStarted

	secondDone := make(chan map[string]any, 1)
	go func() { secondDone <- n.agyHookKind(sockRequest{Pane: "w1:p1", Input: second}) }()

	timer := time.NewTimer(30 * time.Millisecond)
	defer timer.Stop()
	select {
	case res := <-secondDone:
		close(releaseScan)
		<-firstDone
		t.Fatalf("overlapping hook report returned while initial pane scan was still running: %+v", res)
	case <-timer.C:
	}

	close(releaseScan)
	res1 := <-firstDone
	res2 := <-secondDone
	if res1["ok"] != true {
		t.Fatalf("first concurrent hook report refused: %+v", res1)
	}
	if res2["ok"] != true {
		t.Fatalf("second concurrent hook report refused: %+v", res2)
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("agyPaneRoots scans = %d, want 1 (coalesced)", got)
	}
}

func TestAgyHookReportOnlyForAgyRows(t *testing.T) {
	row := host.Agent{Agent: "claude", PaneID: "w1:p1"}
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {row}})
	n.hookReport("w1:p1", "PreInvocation", hookConvA)
	if got := n.agyReported(row); got != "" {
		t.Errorf("a claude row took a report: %q", got)
	}
}

func TestAgyHooksInstall(t *testing.T) {
	dir := t.TempDir()
	const token = "csrf-test-sentinel-not-a-credential"
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", token)
	path := filepath.Join(dir, "config", "hooks.json")
	want, err := agyHooksWanted("/opt/my tools/personad", "/data/persona", "/home/u")
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := installAgyHooks(path, want); err != nil || !changed {
		t.Fatalf("install: %v %v", changed, err)
	}
	b, _ := os.ReadFile(agyPluginFile(path, "hooks.json"))
	var top map[string]map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	var stop []struct {
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
		Type    string `json:"type"`
	}
	if err := json.Unmarshal(top["persona-agy"]["Stop"], &stop); err != nil {
		t.Fatal(err)
	}
	if wantCmd := agyHookCommand("/opt/my tools/personad", "/data/persona", "/home/u", "Stop"); len(stop) != 1 || stop[0].Command != wantCmd || stop[0].Timeout != 5 || stop[0].Type != "command" {
		t.Errorf("plugin hooks Stop = %+v, want command %q timeout 5 type command", stop, wantCmd)
	}
	if err := filepath.WalkDir(dir, func(p string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			data, readErr := os.ReadFile(p)
			if strings.Contains(string(data), token) || strings.Contains(string(data), "ANTIGRAVITY_CSRF_TOKEN") {
				t.Error("CSRF credential written to disk")
			}
			return readErr
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if st, _ := agyHooksState(path, want); st != "installed" {
		t.Errorf("state = %q", st)
	}
	if changed, err := uninstallAgyHooks(path); err != nil || !changed {
		t.Fatalf("uninstall: %v %v", changed, err)
	}
}

func TestAgyHooksStableBinary(t *testing.T) {
	home := t.TempDir()
	stable := filepath.Join(home, ".persona", "bin", "persona-node")
	writeFile(t, stable, "")
	siblingDaemon := filepath.Join(home, ".persona", "bin", "personad")
	writeFile(t, siblingDaemon, "#!/bin/sh\necho personad\n")
	if err := os.Chmod(siblingDaemon, 0o700); err != nil {
		t.Fatal(err)
	}
	alias, other := filepath.Join(home, "current"), filepath.Join(home, "other")
	writeFile(t, other, "")
	if err := os.Symlink(stable, alias); err != nil {
		t.Fatal(err)
	}
	stStable, err := os.Stat(stable)
	if err != nil {
		t.Fatal(err)
	}
	stDaemon, err := os.Stat(siblingDaemon)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(stStable, stDaemon) {
		t.Fatal("fixture requires distinct inodes for personad and persona-node")
	}
	for _, tc := range []struct {
		mode      os.FileMode
		bin, want string
	}{
		{0o600, alias, alias}, {0o600, siblingDaemon, siblingDaemon}, {0o600, "", ""},
		{0o700, alias, stable}, {0o700, stable, stable}, {0o700, siblingDaemon, stable},
		{0o700, other, other}, {0o700, "/moved/persona-node", "/moved/persona-node"}, {0o700, "", stable},
	} {
		if err := os.Chmod(stable, tc.mode); err != nil {
			t.Fatal(err)
		}
		want, err := agyHooksWanted(tc.bin, "", home)
		wantCmd := agyHookCommand(tc.want, "", home, "Stop")
		if err != nil || stableAgyHookBin(tc.bin, home) != tc.want || !strings.Contains(string(want), wantCmd) {
			t.Fatalf("binary selection for %o %q: %s %v", tc.mode, tc.bin, want, err)
		}
	}
	t.Setenv("PERSONA_SPLIT_PROGRAMS", "0")
	if got := stableAgyHookBin(siblingDaemon, home); got != siblingDaemon {
		t.Fatalf("split-disabled stableAgyHookBin(%q) = %q, want %q", siblingDaemon, got, siblingDaemon)
	}
}

func TestAgyPostToolUsePreservesLifecycle(t *testing.T) {
	n := agyNode(t, nil)
	for _, event := range []string{"PreInvocation", "Stop"} {
		settled := event == "Stop"
		seedAgyReport(n, "w1:p1", panes.NewAgyReport(hookConvB, "", "", time.Time{})) // another conversation: nothing carries over
		seedAgyReport(n, "w1:p1", panes.NewAgyReport(hookConvA, "original", "PreInvocation", time.Time{}).WithTurn("turn", 7, false))
		seedAgyReport(n, "w1:p1", panes.NewAgyReport(hookConvA, "original", event, time.Time{}).WithTurn("turn", 7, settled))
		in, _ := json.Marshal(nodeclient.AgyReport{Event: "PostToolUse", Conversation: hookConvA, TranscriptPath: filepath.Join(n.agyDataRoot(), "tool"), PromptDigest: "tool", InvocationSteps: 99,
			Settled: !settled, LoopbackAddr: "127.0.0.1:12345", PID: 42})
		n.agyHookKind(sockRequest{Pane: "w1:p1", Input: in})
		n.hookReport("w1:p1", "PostToolUse", hookConvA) // says no endpoint: the one before stays
		got := n.panes.View().AgyReport("w1:p1")
		if addr, pid := got.Process(); got.At().IsZero() || addr != "127.0.0.1:12345" || pid != 42 {
			t.Fatalf("tool observation metadata: %+v", got)
		}
		if got.Event() != event || got.PromptDigest() != "turn" || got.InvocationSteps() != 7 || got.Settled() != settled {
			t.Fatalf("tool observation erased %s lifecycle: %+v", event, got)
		}
	}
	n.hookReport("w1:p1", "PostToolUse", hookConvB)
	got := n.panes.View().AgyReport("w1:p1")
	if addr, pid := got.Process(); got.Event() != "PostToolUse" || got.PromptDigest() != "" || got.InvocationSteps() != 0 || got.Settled() || addr != "" || pid != 0 {
		t.Fatalf("new conversation inherited lifecycle or endpoint metadata: %+v", got)
	}
}

func TestAgyHooksDefaultDirOmitsHomeFlag(t *testing.T) {
	cmd := agyHookCommandFor("linux", "/bin/personad", "", "/h", "Stop")
	if cmd != "/bin/personad hook --agy Stop" {
		t.Errorf("cmd = %q", cmd)
	}
}

func TestAgyHookCommandQuoting(t *testing.T) {
	t.Setenv("PERSONA_HOME", "")
	for _, tc := range []struct {
		name, goos, bin, dir, home, event, want string
	}{
		{
			"windows quotes the binary", "windows",
			`C:\Program Files\Persona\bin\persona-node.exe`, "", `C:\Users\Test User`, "Stop",
			`"C:\Program Files\Persona\bin\persona-node.exe" hook --agy Stop`,
		},
		{
			"windows quotes a home directory with spaces", "windows",
			`C:\Program Files\Persona\bin\persona-node.exe`, `D:\Persona Data\node`, `C:\Users\Test User`, "PostToolUse",
			`"C:\Program Files\Persona\bin\persona-node.exe" hook --persona-home "D:\Persona Data\node" --agy PostToolUse`,
		},
		{
			"linux keeps POSIX quoting", "linux",
			"/opt/my tools/personad", "/data/persona", "/home/u", "Stop",
			`'/opt/my tools/personad' hook --persona-home /data/persona --agy Stop`,
		},
		{
			"darwin keeps POSIX quoting", "darwin",
			"/opt/my tools/personad", "/Users/u/Persona Data", "/Users/u", "SessionStart",
			`'/opt/my tools/personad' hook --persona-home '/Users/u/Persona Data' --agy SessionStart`,
		},
	} {
		if got := agyHookCommandFor(tc.goos, tc.bin, tc.dir, tc.home, tc.event); got != tc.want {
			t.Errorf("%s: command = %q, want %q", tc.name, got, tc.want)
		}
	}
	// A directory equal to the platform's default data directory omits --persona-home on Windows too.
	home := `C:\Users\Test User`
	got := agyHookCommandFor("windows", `C:\bin\persona-node.exe`, identity.DataDir(home), home, "Stop")
	if want := `"C:\bin\persona-node.exe" hook --agy Stop`; got != want {
		t.Errorf("default directory: command = %q, want %q", got, want)
	}
}

func TestEnsureAgyHooksOnlyWhenAgyIsHere(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(root, ".gemini", "antigravity-cli"))
	t.Setenv("PATH", t.TempDir())
	n := &Node{home: root, dir: filepath.Join(root, ".persona"), bin: "/opt/personad"}
	file := n.agyHooksFile()
	n.ensureAgyHooks()
	if _, err := os.Stat(file); err == nil {
		t.Fatal("hooks written without agy")
	}
	if err := os.MkdirAll(n.agyDataRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(n.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	n.ensureAgyHooks()
	if st, _ := agyHooksState(file, mustWanted(t, n)); st != "installed" {
		t.Fatalf("state with agy = %q", st)
	}
	var out strings.Builder
	t.Setenv("HOME", root)
	t.Setenv("PERSONA_HOME", n.dir)
	if err := AgyHooksCommand([]string{"uninstall"}, &out); err != nil {
		t.Fatal(err)
	}
	if !n.agyHooksOptedOut() {
		t.Error("uninstall left no opt-out")
	}
	n.ensureAgyHooks()
	if st, _ := agyHooksState(file, mustWanted(t, n)); st != "missing" {
		t.Errorf("the node put the entries back: %q", st)
	}
}

// Starting an agy work agent installs Persona's agy-hooks even if agy was not present when the node started,
// while honoring an explicit opt-out (#13950).
func TestAgyStartEnsuresAgyHooksBeforeLaunch(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, ".gemini", "antigravity-cli"))
	t.Setenv("PATH", t.TempDir()) // agy not on daemon PATH, data dir absent
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})

	file := n.agyHooksFile()
	if _, err := os.Stat(file); err == nil {
		t.Fatal("hooks already existed before start")
	}
	var hooksAtLaunch string
	var ownedAtLaunch, authAtLaunch bool
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && strings.Contains(c.String(), "HERDR_AGENT=agy") {
			hooksAtLaunch, _ = agyHooksState(file, mustWanted(t, n))
			ownedAtLaunch = n.isPersonaOwnedAgyPane(ctx, "w1:p2")
			authAtLaunch = n.authorizeAgyAgentMCP(ctx, nil, nil, sockRequest{Pane: "w1:p2", MCPScope: nodeclient.MCPScopeAgyAgent}, false)
			cancel()
		}
	})
	_, _ = n.startWorkAgent(ctx, n.hosts.Get(host.Herdr).(*herdrHost), home, agyAgent, agyAgent, "", "", "", "do it", "w1", "")
	if hooksAtLaunch != "installed" {
		t.Fatalf("agy-hooks state when agy launched = %q, want installed", hooksAtLaunch)
	}
	if !ownedAtLaunch || !authAtLaunch {
		t.Fatalf("cold-start agy-agent MCP denied at launch: owned=%v auth=%v", ownedAtLaunch, authAtLaunch)
	}
	if n.agyStarting.Has("w1:p2") {
		t.Fatal("agyStarting leaked pane w1:p2 after startWorkAgent returned")
	}

	// Opt-out file prevents re-installing hooks on subsequent launches.
	if _, err := uninstallAgyHooks(file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.dir, agyHooksOffFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	n.ensureAgyHooksForLaunch()
	if st, _ := agyHooksState(file, mustWanted(t, n)); st != "missing" {
		t.Errorf("opted-out node rewrote hooks on launch: %q", st)
	}
}

// Recording an agy pane's resume command also ensures Persona's agy-hooks are installed (#13950).
func TestAgyHoldResumeEnsuresAgyHooks(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, ".gemini", "antigravity-cli"))
	t.Setenv("PATH", t.TempDir())
	f.reply("pane.report_agent", map[string]any{})
	file := n.agyHooksFile()
	n.holdResume(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), "w1:p2", "agy-w1-p2", claudeLaunch{Agent: agyAgent, Launcher: agyAgent})
	if st, _ := agyHooksState(file, mustWanted(t, n)); st != "installed" {
		t.Fatalf("agy-hooks state after holdResume = %q, want installed", st)
	}
}

func mustWanted(t *testing.T, n *Node) json.RawMessage {
	t.Helper()
	w, err := agyHooksWanted(n.bin, n.dir, n.home)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestCheckAgyHooksLines(t *testing.T) {
	root := t.TempDir()
	opts := DoctorOptions{Dir: filepath.Join(root, "node"), Bin: "/opt/personad", AgyHooksFile: filepath.Join(root, "config", "hooks.json")}
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if c := checkAgyHooks(opts); c.Status != DoctorWarn || c.Hint == "" {
		t.Errorf("missing: %+v", c)
	}
	opts.Fix = true
	if !fixAgyHooks(opts) {
		t.Fatal("--fix did not install")
	}
	if c := checkAgyHooks(opts); c.Status != DoctorOK {
		t.Errorf("installed: %+v", c)
	}
	opts.Bin = "/moved/personad"
	if c := checkAgyHooks(opts); c.Status != DoctorWarn {
		t.Errorf("stale: %+v", c)
	}
	if _, err := uninstallAgyHooks(opts.AgyHooksFile); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opts.Dir, agyHooksOffFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if c := checkAgyHooks(opts); c.Status != DoctorOK {
		t.Errorf("opted out: %+v", c)
	}
	if fixAgyHooks(opts) {
		t.Error("--fix put back what was removed on purpose")
	}
}

// The hook's own code against the node's real socket: an Orca pane's PreInvocation names its conversation, and the
// node reads it back, with the hook printing {} as agy needs.
func TestAgyHookOverTheSocket(t *testing.T) {
	home := launchKeyHome(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, ".gemini", "antigravity-cli"))
	row := agyRow("orca:tab1:leaf1", "")
	n := &Node{home: home, panes: panes.SeededForTest(nil, map[string]host.Agent{otherSession(row): row}, nil)}
	seedHostAnswer(n, host.Orca, 1, []host.Agent{row}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := n.listenOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var out strings.Builder
	input := `{"conversationId":"` + hookConvA + `","transcriptPath":"` + filepath.Join(n.agyDataRoot(), "brain", hookConvA, ".system_generated", "logs", "transcript.jsonl") + `","extra":true}`
	env := map[string]string{nodeclient.OrcaPaneEnv: "tab1:leaf1"}
	nodeclient.RunAgyHook(ctx, []string{"PreInvocation"}, strings.NewReader(input), &out, func(k string) string { return env[k] })
	if out.String() != "{}\n" {
		t.Errorf("hook printed %q", out.String())
	}
	if got := n.agyReported(row); got != hookConvA {
		t.Errorf("node's conversation = %q", got)
	}
	env["ANTIGRAVITY_LS_ADDRESS"] = "[::1]:12345"
	for _, event := range []string{"SessionStart", "PostToolUse"} {
		nodeclient.RunAgyHook(ctx, []string{event}, strings.NewReader(input), &out, func(k string) string {
			if k == "ANTIGRAVITY_CSRF_TOKEN" {
				t.Error("hook read CSRF credential")
			}
			return env[k]
		})
		report := n.panes.View().AgyReport(row.PaneID)
		if addr, pid := report.Process(); report.Event() != "SessionStart" || addr != "[::1]:12345" || pid != os.Getppid() {
			t.Fatalf("%s metadata: %+v", event, report)
		}
		delete(env, "ANTIGRAVITY_LS_ADDRESS") // later hooks preserve SessionStart's endpoint
	}
}

func TestAgyHookSubagentPreservesParentReport(t *testing.T) {
	const parentID, subA, subB = hookConvA, "aaaaaaaa-6666-4444-8555-666666666661", "aaaaaaaa-6666-4444-8555-666666666662"
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {agyRow("w1:p1", parentID)}})
	root := n.agyDataRoot()
	agyTestFile(t, root, parentID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Main"}`+"\n")
	agyTestFile(t, root, subA, `{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=`+parentID+`"}`+"\n")
	send := func(rep nodeclient.AgyReport) panes.AgyReport {
		in, _ := json.Marshal(rep)
		if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: in}); r["ok"] != true {
			t.Fatalf("hook %s refused: %+v", rep.Event, r)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.panes.View().AgyReport("w1:p1")
	}
	clearReport := func() { n.panes.UnclearAgy("w1:p1", n.panes.ClearAgyPane(n.paneGrants(), "w1:p1", "")...) }
	send(nodeclient.AgyReport{Event: "PreInvocation", Conversation: parentID, PromptDigest: "d-main", InvocationSteps: 12, LoopbackAddr: "127.0.0.1:43210", PID: 1001})
	for _, ev := range []string{"PreInvocation", "PostToolUse", "Stop"} {
		got := send(nodeclient.AgyReport{Event: ev, Conversation: subA, PromptDigest: "d-sub", Settled: true, LoopbackAddr: "127.0.0.1:54321", PID: 2002})
		if _, pid := got.Process(); got.Conversation() != parentID || got.Event() != "PreInvocation" || got.PromptDigest() != "d-main" || got.InvocationSteps() != 12 || got.Settled() || pid != 1001 {
			t.Fatalf("subagent %s clobbered parent report: %+v", ev, got)
		}
	}
	clearReport()
	if seeded := send(nodeclient.AgyReport{Event: "Stop", Conversation: subA, PromptDigest: "d-sub", Settled: true}); seeded.Conversation() != parentID || seeded.Event() != "PostToolUse" || seeded.Settled() || seeded.PromptDigest() != "" {
		t.Fatalf("cold subagent seed = %+v", seeded)
	}
	clearReport()
	n.hookReport("w1:p1", "PreInvocation", subB)
	agyTestFile(t, root, subB, `{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=`+parentID+`"}`+"\n")
	if upgraded := send(nodeclient.AgyReport{Event: "PostToolUse", Conversation: subB}); upgraded.Conversation() != parentID || upgraded.Settled() {
		t.Fatalf("launch-race subB did not upgrade: %+v", upgraded)
	}
}

func TestAgyScanRootsScansWhenHerdrAndHookDiffer(t *testing.T) {
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {agyRow("w1:p1", hookConvA)}})
	n.hookReport("w1:p1", "PreInvocation", hookConvB)
	altRoot := filepath.Join(t.TempDir(), "alt-root", ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(altRoot, "brain", hookConvB), 0o700); err != nil {
		t.Fatal(err)
	}
	origPaneRoots, scans := agyPaneRoots, 0
	agyPaneRoots = func(_ *Node, _ context.Context, pane string) []string {
		if pane != "w1:p1" {
			return nil
		}
		scans++
		return []string{altRoot}
	}
	t.Cleanup(func() { agyPaneRoots = origPaneRoots })
	if !n.agyScanRoots() || scans != 1 || n.agyRootKnownFor(hookConvB) != altRoot {
		t.Fatalf("agyScanRoots failed: scans=%d root=%q want=%q", scans, n.agyRootKnownFor(hookConvB), altRoot)
	}
}

func TestAgyAgentMCPLivePaneFallbackAndIsolation(t *testing.T) {
	n, f, _ := herdrNode(t)
	paneReplies := map[string]map[string]any{
		"w1:p1": {"pane_id": "w1:p1", "agent": "", "tokens": map[string]string{personaTabToken: "agent"}},
		"w1:p2": {"pane_id": "w1:p2", "agent": agyAgent, "tokens": map[string]string{personaTabToken: "agy-w1-p2"}},
		"w1:p3": {"pane_id": "w1:p3", "agent": agyAgent},
		"w1:p4": {"pane_id": "w1:p4", "agent": "claude", "tokens": map[string]string{personaTabToken: "s1"}},
		"w1:p5": {"pane_id": "w1:p5", "agent": agyAgent, "restore_error": "dead", "tokens": map[string]string{personaTabToken: "agy-w1-p5"}},
	}
	paneGetCalls := 0
	f.handle("pane.get", func(p map[string]any) any {
		paneGetCalls++
		if row, ok := paneReplies[str(p["pane_id"])]; ok {
			return map[string]any{"pane": row}
		}
		return herdrFail{Code: "pane_not_found", Message: "missing"}
	})
	for _, tc := range []struct {
		name, pane string
		want       bool
	}{
		{"starting persona tab without agent yet", "w1:p1", true},
		{"uncached persona agy tab after restart", "w1:p2", true},
		{"external user-opened agy pane denied", "w1:p3", false},
		{"persona tab running claude denied", "w1:p4", false},
		{"restore-failed pane denied", "w1:p5", false},
		{"missing pane denied", "w1:p9", false},
	} {
		if got := n.authorizeAgyAgentMCP(t.Context(), nil, nil, sockRequest{Pane: tc.pane, MCPScope: nodeclient.MCPScopeAgyAgent}, false); got != tc.want {
			t.Errorf("%s (%s): got %v, want %v", tc.name, tc.pane, got, tc.want)
		}
	}
	if paneGetCalls != 6 {
		t.Fatalf("expected 6 live pane.get probes, got %d", paneGetCalls)
	}
	// Cached layout pane with persona_tab authorizes without issuing a live pane.get RPC.
	n.panes.AcceptLayout(n.panes.View().Epoch(), host.Herdr, 0, panes.NewLayout(nil, nil, []host.Agent{{PaneID: "w1:p6", Agent: "", Tokens: map[string]string{personaTabToken: "agent"}}}, nil, time.Time{}))
	if !n.authorizeAgyAgentMCP(t.Context(), nil, nil, sockRequest{Pane: "w1:p6", MCPScope: nodeclient.MCPScopeAgyAgent}, false) {
		t.Fatal("cached layout pane with persona_tab was denied")
	}
	if paneGetCalls != 6 {
		t.Fatalf("cached layout pane unexpectedly issued pane.get: calls=%d", paneGetCalls)
	}
}

// The mark that lets an Antigravity's tools in is that of the hosts now: an engine switched while the request was looked at
// leaves none to go by.
func TestAgyToolsAreNotLetInByTheHostsBeforeASwitch(t *testing.T) {
	const pane = "w1:p1"
	for name, switched := range map[string]bool{"the same hosts": false, "switched meanwhile": true} {
		n := &Node{state: newState()}
		row := agyRow(pane, "")
		row.Tokens = map[string]string{personaTabToken: "agent"}
		seedHostAnswer(n, host.Herdr, 1, []host.Agent{row}, nil)
		deps, probed := n.hooksOrchDeps(), false
		deps.Starting = func(string) bool { // the first thing asked
			if switched {
				n.mu.Lock()
				n.panes.SwitchHosts(seedGrants{n.paneGrants()})
				n.mu.Unlock()
			}
			return false
		}
		deps.LiveProbe = func(context.Context, func(context.Context) bool) bool { probed = true; return false }
		if owned := agy.HooksOrchOwnedPane(deps, t.Context(), pane); owned == switched || probed != switched {
			t.Errorf("%s: let in %v, asked the terminal %v", name, owned, probed)
		}
	}
}
