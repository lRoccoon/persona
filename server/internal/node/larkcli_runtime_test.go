package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestLarkCLIShimProcess is a subprocess entry using the production client, so
// Python really resolves the generated PATH shim rather than a mock classifier.
func TestLarkCLIShimProcess(t *testing.T) {
	if os.Getenv("PERSONA_TEST_LARK_SHIM") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "lark-cli-run" {
			os.Exit(nodeclient.RunLarkCLI(context.Background(), os.Args[i+1:], os.Stdin, os.Stdout, os.Stderr))
		}
	}
	os.Exit(2)
}

func runtimeCLIRig(t *testing.T, mode string, space, remote bool) (*Node, *fakeHub, string, string, string) {
	t.Helper()
	needsLarkGateForCommand(t, "lark-cli api GET /documents/example")
	if runtime.GOOS == "windows" {
		t.Skip("POSIX wrapper integration")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required for the actual script regression")
	}
	n := codexTestNode(t)
	hub := withFakeHub(t, n)
	hub.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
	n.dir = t.TempDir()
	cwd := t.TempDir()
	real := filepath.Join(t.TempDir(), "lark-cli")
	calls := filepath.Join(t.TempDir(), "calls.jsonl")
	// Use an absolute interpreter so replacing PATH in the explicit bypass control works too.
	python, _ := exec.LookPath("python3")
	code := "#!" + python + "\nimport json,sys\nif '--help' in sys.argv:\n print('Risk: write')\nelse:\n with open(" + fmt.Sprintf("%q", calls) + ",'a') as f: f.write(json.dumps(sys.argv[1:])+'\\n')\n print('{}')\n"
	if err := os.WriteFile(real, []byte(code), 0o755); err != nil {
		t.Fatal(err)
	}
	n.larkCfg = proto.AssistantLark{CLI: &proto.LarkCLI{Bin: real, Profile: "work"}}
	n.larkCfgAt = time.Now().Add(time.Hour)
	n.larkRisks = map[string]string{"work\x00docs +update": "write", "work\x00docs list": "read", "work\x00docs get": "read", "work\x00docs search": "read", "work\x00im +messages-send": "write", "work\x00drive files delete": "high-risk-write", "work\x00docs dangerous": "high-risk-write", "work\x00custom unknown": ""}
	n.procs[testThread] = &assistantProc{id: testThread, agent: "claude", cwd: cwd, exited: make(chan struct{})}
	n.noteModes(testThread, mode, "")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	n.bin = filepath.Join(t.TempDir(), "persona-shim-test")
	if err := os.WriteFile(n.bin, []byte("#!/bin/sh\nexec "+shellQuote(exe)+" -test.run '^TestLarkCLIShimProcess$' -- \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gp := n.gates()
	base, err := gp.openSession("lark-cli", testThread, space, remote)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gp.releaseSession(testThread) })
	t.Cleanup(gp.close)
	n.writeLarkCLIWrapper(cwd, n.larkCfg.CLI)
	return n, hub, cwd, base, calls
}

func runRuntimeScript(t *testing.T, cwd, base, script string) error {
	t.Helper()
	python, _ := exec.LookPath("python3")
	cmd := exec.Command(python, "-c", script)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "PERSONA_TEST_LARK_SHIM=1", "PERSONA_LARK_CLI_GATE="+base, "PATH="+cwd+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("script output: %s", out)
	}
	return err
}

func TestLarkCLIRuntimeReadScript(t *testing.T) {
	n, hub, cwd, base, calls := runtimeCLIRig(t, proto.ModeBypass, false, false)
	// Keep the incident shape: an opaque multi-line interpreter script, including
	// a literal dollar sign in actual argv that is data rather than shell expansion.
	script := "import subprocess,json\n" + strings.Repeat("# local data processing\n", 29) + "subprocess.run(['lark-cli','api','GET','/open-apis/docx/v1/documents/example?text=$value'],check=True)\n"
	command := "python3 - <<'PY'\n" + script + "PY"
	decision, _, err := n.larkCheck(context.Background(), testThread, cwd, command, proto.Interaction{SessionID: testThread, Cwd: cwd})
	if err != nil || decision != "" || len(hub.interactions()) != 0 {
		t.Fatalf("script was checked before argv: decision=%q err=%v cards=%d", decision, err, len(hub.interactions()))
	}
	if err := runRuntimeScript(t, cwd, base, script); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(calls)
	if err != nil || !strings.Contains(string(b), "GET") || len(hub.interactions()) != 0 {
		t.Fatalf("read did not execute without cards: %s %v cards=%d", b, err, len(hub.interactions()))
	}
}

func TestLarkCLIRuntimeSendScript(t *testing.T) {
	n, hub, cwd, base, calls := runtimeCLIRig(t, proto.ModeBypass, false, false)
	script := "import subprocess\nsubprocess.run(['lark-cli','im','+messages-send','--as','user','--text','hello $literal'],check=True)\n"
	command := "python3 - <<'PY'\n" + script + "PY"
	if d, _, err := n.larkCheck(context.Background(), testThread, cwd, command, proto.Interaction{SessionID: testThread, Cwd: cwd}); d != "" || err != nil || len(hub.interactions()) != 0 {
		t.Fatalf("premature script card: %q %v", d, err)
	}
	if err := runRuntimeScript(t, cwd, base, script); err == nil {
		t.Fatal("denied send executed")
	}
	cards := hub.interactions()
	if len(cards) != 1 || !cards[0].OutwardWrite || strings.Contains(cards[0].Summary, "subprocess") {
		t.Fatalf("need one actual send card: %+v", cards)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("denied send reached CLI: %v", err)
	}
}

func TestLarkCLIRuntimePolicies(t *testing.T) {
	for _, tc := range []struct {
		name, mode                 string
		args                       []string
		space, remote, deny, allow bool
		cards                      int
		run                        bool
	}{
		{name: "list read", mode: proto.ModeDefault, args: []string{"docs", "list"}, run: true},
		{name: "get read", mode: proto.ModeDefault, args: []string{"docs", "get"}, run: true},
		{name: "search read", mode: proto.ModeDefault, args: []string{"docs", "search"}, run: true},
		{name: "profile override", mode: proto.ModeBypass, args: []string{"--profile", "other", "docs", "get"}},
		{name: "bot send", mode: proto.ModeBypass, args: []string{"im", "+messages-send", "--as", "bot"}, run: true},
		{name: "last actor user", mode: proto.ModeBypass, args: []string{"im", "+messages-send", "--as", "bot", "--as", "user"}, cards: 1},
		{name: "ordinary bypass write", mode: proto.ModeBypass, args: []string{"docs", "+update"}, run: true},
		{name: "default write", mode: proto.ModeDefault, args: []string{"docs", "+update"}, cards: 1},
		{name: "space write", mode: proto.ModeBypass, args: []string{"docs", "+update"}, space: true, cards: 1},
		{name: "remote write", mode: proto.ModeBypass, args: []string{"docs", "+update"}, remote: true, cards: 1},
		{name: "space read", mode: proto.ModeBypass, args: []string{"api", "GET", "/documents/example"}, space: true, run: true},
		{name: "deny read", mode: proto.ModeBypass, args: []string{"api", "GET", "/documents/example"}, deny: true},
		{name: "configured send", mode: proto.ModeBypass, args: []string{"im", "+messages-send"}, allow: true, run: true},
		{name: "space configured send", mode: proto.ModeBypass, args: []string{"im", "+messages-send"}, allow: true, space: true, cards: 1},
		{name: "remote configured send", mode: proto.ModeBypass, args: []string{"im", "+messages-send"}, allow: true, remote: true, cards: 1},
		{name: "delete", mode: proto.ModeBypass, args: []string{"drive", "files", "delete"}, cards: 1},
		{name: "high risk", mode: proto.ModeBypass, args: []string{"docs", "dangerous"}, cards: 1},
		{name: "unknown", mode: proto.ModeBypass, args: []string{"custom", "unknown"}, cards: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub, cwd, base, calls := runtimeCLIRig(t, tc.mode, tc.space, tc.remote)
			if tc.deny {
				n.larkCfg.Rules = []proto.LarkRule{{Method: "*", Path: "**", Action: "deny"}, {Method: "*", Path: "**", Action: "allow"}}
			}
			if tc.allow {
				n.larkCfg.Rules = []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-send", Action: "allow"}}
			}
			argv, _ := json.Marshal(append([]string{"lark-cli"}, tc.args...))
			err := runRuntimeScript(t, cwd, base, "import subprocess\nsubprocess.run("+string(argv)+",check=True)\n")
			if (err == nil) != tc.run || len(hub.interactions()) != tc.cards {
				t.Fatalf("run=%v cards=%d want run=%v cards=%d", err == nil, len(hub.interactions()), tc.run, tc.cards)
			}
			_, stat := os.Stat(calls)
			if (stat == nil) != tc.run {
				t.Fatalf("actual CLI execution=%v want %v", stat == nil, tc.run)
			}
		})
	}
}

func TestLarkCLIRuntimeShimBypasses(t *testing.T) {
	for _, kind := range []string{"absolute", "PATH"} {
		t.Run(kind, func(t *testing.T) {
			n, hub, cwd, base, calls := runtimeCLIRig(t, proto.ModeBypass, false, false)
			bin := n.larkCfg.CLI.Bin
			argv, _ := json.Marshal([]string{bin, "im", "+messages-send"})
			script := "import subprocess\nsubprocess.run(" + string(argv) + ",check=True)\n"
			if kind == "PATH" {
				script = "import os,subprocess\nos.environ['PATH']=" + fmt.Sprintf("%q", filepath.Dir(bin)) + "\nsubprocess.run(['lark-cli','im','+messages-send'],check=True)\n"
			}
			if err := runRuntimeScript(t, cwd, base, script); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(calls); err != nil || len(hub.interactions()) != 0 {
				t.Fatalf("expected documented shim bypass, execution=%v cards=%d", err, len(hub.interactions()))
			}
		})
	}
}

func TestLarkCLIRuntimeLeaseRevocation(t *testing.T) {
	n, hub, cwd, base, calls := runtimeCLIRig(t, proto.ModeBypass, false, false)
	n.gates().releaseSession(testThread)
	if n.larkCLIRuntimeSession(testThread) {
		t.Fatal("released session still defers static checks")
	}
	if err := runRuntimeScript(t, cwd, base, "import subprocess\nsubprocess.run(['lark-cli','api','GET','/documents/example'],check=True)\n"); err == nil {
		t.Fatal("revoked shim executed")
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) || len(hub.interactions()) != 0 {
		t.Fatal("revocation executed a call")
	}
}

func TestLarkCLIRuntimePreparedEnvironment(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	n, _, _, _, _ := runtimeCLIRig(t, proto.ModeBypass, false, false)
	n.gates().releaseSession(testThread)
	cwd := t.TempDir()
	env, release := n.assistantLarkEnv(cwd, testThread)
	defer release()
	var base string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "PERSONA_LARK_CLI_GATE="); ok {
			base = value
		}
	}
	if base == "" || !n.larkCLIRuntimeSession(testThread) {
		t.Fatal("prepared process has no argv-checking lease")
	}
	if err := runRuntimeScript(t, n.assistantBin(cwd), base, "import subprocess\nsubprocess.run(['lark-cli','api','GET','/documents/example'],check=True)\n"); err != nil {
		t.Fatal(err)
	}
	release()
	if n.larkCLIRuntimeSession(testThread) {
		t.Fatal("process cleanup did not revoke CLI lease")
	}
}

func TestLarkCLIRuntimeCodexBypassWithoutCommandCallback(t *testing.T) {
	approval, _ := codexPolicy(proto.ModeBypass)
	if approval != "never" {
		t.Fatal("test must cover native Codex approvals disabled")
	}
	n, hub, cwd, base, calls := runtimeCLIRig(t, proto.ModeBypass, false, false)
	n.procs[testThread].agent = "cx_test"
	// No app-server requestApproval is emitted: the real child shim is the gate.
	err := runRuntimeScript(t, cwd, base, "import subprocess\nsubprocess.run(['lark-cli','im','+messages-send','--as','user','--text','hello'],check=True)\n")
	if err == nil || len(hub.interactions()) != 1 {
		t.Fatalf("Codex never missed actual send approval: err=%v cards=%d", err, len(hub.interactions()))
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatal("unapproved Codex send executed")
	}
}

func TestLarkCLIRuntimeKeepsIdentifiedStaticDeny(t *testing.T) {
	n, hub, cwd, _, _ := runtimeCLIRig(t, proto.ModeBypass, false, false)
	n.larkCfg.Rules = []proto.LarkRule{{Method: "GET", Path: "/documents/**", Action: "deny"}}
	decision, _, err := n.larkCheck(context.Background(), testThread, cwd, "lark-cli api GET /documents/example", proto.Interaction{SessionID: testThread, Cwd: cwd})
	if err != nil || decision != "deny" || len(hub.interactions()) != 0 {
		t.Fatalf("identified deny lost before deferral: %q %v", decision, err)
	}
}

func TestLarkCLIRuntimeFailedWrapperKeepsStaticGate(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	n, _, _, _, _ := runtimeCLIRig(t, proto.ModeBypass, false, false)
	n.gates().releaseSession(testThread)
	cwd := t.TempDir()
	// A directory at the wrapper path makes its installation fail without relying
	// on chmod (the test can run as root). No deferred-check lease may be issued.
	if err := os.MkdirAll(filepath.Join(n.assistantBin(cwd), "lark-cli"), 0o700); err != nil {
		t.Fatal(err)
	}
	env, release := n.assistantLarkEnv(cwd, testThread)
	defer release()
	for _, entry := range env {
		if strings.HasPrefix(entry, "PERSONA_LARK_CLI_GATE=") {
			t.Fatal("failed wrapper received an argv-checking lease")
		}
	}
	if n.larkCLIRuntimeSession(testThread) {
		t.Fatal("failed wrapper disabled static CLI checks")
	}
}
