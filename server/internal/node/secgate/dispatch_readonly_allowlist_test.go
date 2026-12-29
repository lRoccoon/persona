package secgate

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func dispatchTestLookPath(name string) (string, error) {
	return "/abs/path/to/" + name, nil
}

func TestMatchDispatchReadonlyPrefix(t *testing.T) {
	prefixes := [][]string{{"demo-cli", "catalog", "list"}, {"opsctl"}, {"demo-cli", "show", ".env"}, {"demo-cli", "dump", "--write"}}
	policy := proto.CommandGatePolicy{ReadOnlyCLIPrefixes: prefixes}
	for _, tc := range []struct {
		line    string
		matched bool
		allowed bool
	}{
		{"demo-cli catalog list", true, true},
		{"demo-cli catalog list --filter=ready", true, true},
		{"opsctl", true, true},
		{"opsctl describe", true, true},
		{"demo-cli catalog", false, false},
		{"demo-cli catalogue list", false, false},
		{"demo-cli catalog list-all", false, false},
		{"Demo-cli catalog list", false, false},
		{"./demo-cli catalog list", false, false},
		{"demo-cli show .env", true, false},
		{"demo-cli dump --write", true, false},
	} {
		t.Run(tc.line, func(t *testing.T) {
			words := strings.Fields(tc.line)
			if matched, allowed := MatchDispatchReadonlyPolicy(policy, words[0], words[1:], dispatchTestLookPath); matched != tc.matched || allowed != tc.allowed {
				t.Errorf("matched=%v allowed=%v, want %v %v", matched, allowed, tc.matched, tc.allowed)
			}
		})
	}
	if matched, allowed := MatchDispatchReadonlyPolicy(proto.CommandGatePolicy{}, "demo-cli", []string{"catalog", "list"}, dispatchTestLookPath); matched || allowed {
		t.Fatal("empty allowlist matched a command")
	}
}

func TestMatchDispatchReadonlyPrefixHardening(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cmd     string
		args    []string
		matched bool
		allowed bool
	}{
		{
			name:    "built-in yct-developer review allowed",
			cmd:     "yct-developer",
			args:    []string{"review", "--format", "json"},
			matched: true,
			allowed: true,
		},
		{
			name:    "absolute path outside PATH rejected",
			cmd:     "/other/yct-developer",
			args:    []string{"review", "--output", "json"},
			matched: false,
			allowed: false,
		},
		{
			name:    "relative path still rejected",
			cmd:     "./yct-developer",
			args:    []string{"review"},
			matched: false,
			allowed: false,
		},
		{
			name:    "dirty traversal absolute path rejected",
			cmd:     "/abs/path/../yct-developer",
			args:    []string{"review"},
			matched: false,
			allowed: false,
		},
		{
			name:    "yct-developer write flags blocked",
			cmd:     "/abs/path/to/yct-developer",
			args:    []string{"review", "--findings-out", "/tmp/findings.json"},
			matched: true,
			allowed: false,
		},
		{
			name:    "topology-out blocked",
			cmd:     "yct-developer",
			args:    []string{"review", "--topology-out=/tmp/topo.json"},
			matched: true,
			allowed: false,
		},
		{
			name:    "topology-review-out blocked",
			cmd:     "yct-developer",
			args:    []string{"review", "--topology-review-out", "out.md"},
			matched: true,
			allowed: false,
		},
		{
			name:    "pair-out blocked",
			cmd:     "yct-developer",
			args:    []string{"review", "--pair-out", "pair.json"},
			matched: true,
			allowed: false,
		},
		{
			name:    "report-out blocked",
			cmd:     "yct-developer",
			args:    []string{"review", "--report-out=rep.md"},
			matched: true,
			allowed: false,
		},
		{
			name:    "arbitrary --out-custom blocked",
			cmd:     "yct-developer",
			args:    []string{"review", "--out-custom=file"},
			matched: true,
			allowed: false,
		},
		{
			name:    "tool binary override denied even for the verified path",
			cmd:     "env",
			args:    []string{"LANG=C", "YCT_DEVELOPER_BIN=/abs/path/to/yct-developer", "/abs/path/to/yct-developer", "review"},
			matched: true,
			allowed: false,
		},
		{
			name:    "dangerous env LD_PRELOAD denied",
			cmd:     "env",
			args:    []string{"LD_PRELOAD=/tmp/hook.so", "yct-developer", "review"},
			matched: true,
			allowed: false,
		},
		{
			name:    "env flag -i denied",
			cmd:     "env",
			args:    []string{"-i", "yct-developer", "review"},
			matched: true,
			allowed: false,
		},
		{
			name:    "env protected path value denied",
			cmd:     "env",
			args:    []string{"CFG=.env", "yct-developer", "review"},
			matched: true,
			allowed: false,
		},
		{
			name:    "post with required flags allowed",
			cmd:     "post",
			args:    []string{"--skip-exec", "--no-state", "check"},
			matched: true,
			allowed: true,
		},
		{
			name:    "post missing --no-state denied",
			cmd:     "post",
			args:    []string{"--skip-exec", "check"},
			matched: true,
			allowed: false,
		},
		{
			name:    "post required flags after -- not counted",
			cmd:     "post",
			args:    []string{"--", "--skip-exec", "--no-state"},
			matched: true,
			allowed: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if matched, allowed := MatchDispatchReadonlyPolicy(proto.CommandGatePolicy{}, tc.cmd, tc.args, dispatchTestLookPath); matched != tc.matched || allowed != tc.allowed {
				t.Errorf("matched=%v allowed=%v, want %v %v", matched, allowed, tc.matched, tc.allowed)
			}
		})
	}
}

func TestEvaluateReadonlyBashDispatchAbsPathAndEnvUnwrap(t *testing.T) {
	cwd := t.TempDir()
	ext := func(cmd string, args []string, _ string) (bool, bool) {
		return MatchDispatchReadonlyPolicy(proto.CommandGatePolicy{}, cmd, args, dispatchTestLookPath)
	}
	for _, tc := range []struct {
		command string
		allowed bool
	}{
		{"yct-developer review", true},
		{"/other/yct-developer review --format=json", false},
		{"env LANG=C YCT_DEVELOPER_BIN=/abs/path/to/yct-developer /abs/path/to/yct-developer review", false},
		{"post --skip-exec --no-state", true},
		{"post --skip-exec", false},
		{"./yct-developer review", false},
		{"/abs/path/to/yct-developer review --findings-out /tmp/f.json", false},
		{"env LD_PRELOAD=/tmp/bad.so yct-developer review", false},
		{"/usr/bin/rm -rf /", false},
	} {
		t.Run(tc.command, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.command})
			v := Evaluate("Bash", raw, cwd, ext)
			if v.Allowed != tc.allowed {
				t.Errorf("Evaluate(%q) allowed=%v (code=%s subject=%s), want %v", tc.command, v.Allowed, v.Code, v.Subject, tc.allowed)
			}
		})
	}
}

func TestDispatchReadonlyCLIIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("dispatch accepts POSIX absolute paths")
	}
	cwd, bin, other := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin)
	executable := func(dir, name string) string {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		return file
	}
	installed := executable(bin, "yct-developer")
	shadow := executable(cwd, "yct-developer")
	missing := executable(cwd, "post")
	wrapper, fakeWrapper := executable(bin, "env"), executable(cwd, "env")
	link := filepath.Join(other, "yct-developer")
	if err := os.Symlink(shadow, link); err != nil {
		t.Fatal(err)
	}
	target := executable(other, "demo-cli")
	installedLink := filepath.Join(bin, "demo-cli")
	if err := os.Symlink(target, installedLink); err != nil {
		t.Fatal(err)
	}
	policy := proto.CommandGatePolicy{
		ReadOnlyCLIPrefixes: [][]string{{"opsctl", "show"}},
		ReadOnlyCLIRules:    []proto.ReadOnlyCLIRule{{Prefix: []string{"demo-cli", "list"}, RequiredFlags: []string{"--dry-run"}}},
	}
	classify := func(cmd string, args []string, _ string) (bool, bool) {
		return MatchDispatchReadonlyPolicy(policy, cmd, args, exec.LookPath)
	}
	lookup := func() (string, bool, bool) { return cwd, true, true }
	for _, tc := range []struct {
		command string
		allowed bool
	}{
		{installed + " review --format=json", true},
		{shadow + " review", false},
		{link + " review", false},
		{installedLink + " list --dry-run", true},
		{target + " list --dry-run", false},
		{missing + " --skip-exec --no-state", false},
		{wrapper + " LANG=C " + installed + " review", true},
		{fakeWrapper + " LANG=C yct-developer review", false},
		{"env LANG=C " + shadow + " review", false},
		{"env LANG=C LC_ALL=C LC_TIME=C TZ=UTC NO_COLOR=1 TERM=dumb yct-developer review", true},
		{"env PYTHONPATH=lib yct-developer review", false},
		{"env NODE_PATH=lib yct-developer review", false},
		{"env GIT_CONFIG_COUNT=1 post --skip-exec --no-state", false},
		{"env GIT_CONFIG_GLOBAL=config opsctl show", false},
		{"env LANG=C YCT_DEVELOPER_BIN=other yct-developer review", false},
		{"env DEMO_BIN=other demo-cli list --dry-run", false},
		{"env LC_TOOL_BIN=other opsctl show", false},
		{"env UNKNOWN=1 opsctl show", false},
		{"env LANG=.env opsctl show", false},
		{"opsctl show", true},
		{"demo-cli list --dry-run", true},
		{"demo-cli list", false},
		{"demo-cli list --dry-run --write", false},
	} {
		t.Run(tc.command, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.command})
			v, enforced := EvaluateDispatchReadonly("PreToolUse", "s1", "Bash", "", raw, cwd, false, false, lookup, nil, classify)
			if !enforced || v.Allowed != tc.allowed {
				t.Errorf("PreToolUse enforced=%v verdict=%+v, want allowed=%v", enforced, v, tc.allowed)
			}
			if _, read, external := ReadPathsWithDispatch("Bash", raw, cwd, cwd, true, classify); read != tc.allowed || external != tc.allowed {
				t.Errorf("PermissionRequest read=%v external=%v, want both %v", read, external, tc.allowed)
			}
		})
	}
}

func TestRapidDispatchReadonlyExecutableAndEnv(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		wrapper := rapid.SampledFrom([]string{"env", "/abs/path/to/env", "/other/env"}).Draw(t, "wrapper")
		cmd := rapid.SampledFrom([]string{"opsctl", "/abs/path/to/opsctl", "/other/opsctl", "./opsctl"}).Draw(t, "command")
		args := rapid.SliceOfN(rapid.SampledFrom([]string{"LANG=C", "LC_MESSAGES=C", "TZ=UTC", "TERM=dumb", "NO_COLOR=1"}), 0, 4).Draw(t, "environment")
		override := rapid.Bool().Draw(t, "override")
		if override {
			key := rapid.StringMatching(`[A-Z]{1,12}_BIN`).Draw(t, "key")
			args = slices.Insert(args, rapid.IntRange(0, len(args)).Draw(t, "position"), key+"=other")
		}
		policy := proto.CommandGatePolicy{ReadOnlyCLIPrefixes: [][]string{{"opsctl", "show"}}}
		_, allowed := MatchDispatchReadonlyPolicy(policy, wrapper, append(args, cmd, "show"), dispatchTestLookPath)
		want := wrapper != "/other/env" && (cmd == "opsctl" || cmd == "/abs/path/to/opsctl") && !override
		if allowed != want {
			t.Fatalf("%s %v %s show allowed=%v, want %v", wrapper, args, cmd, allowed, want)
		}
	})
}

func TestMatchDispatchReadonlyPrefixChecksArguments(t *testing.T) {
	policy := proto.CommandGatePolicy{ReadOnlyCLIPrefixes: [][]string{{"demo-cli", "list"}}}
	for _, tc := range []struct {
		args    string
		allowed bool
	}{
		{"-o json", true}, {"-o yaml", true}, {"-o table", true}, {"-o wide", true}, {"-o text", true},
		{"--output json", true}, {"--output=yaml", true}, {"-o=table", true}, {"-owide", true}, {"-votext", true},
		{"--format json --filter=ready", true}, {"--config=config/public.json", true},
		{"-o", false}, {"-o result.json", false}, {"-o result", false}, {"-o./result", false},
		{"--output=results/out", false}, {"--output ./out", false}, {"--output=", false}, {"--output=jso", false},
		{"-i", false}, {"-i.bak", false}, {"-vi", false}, {"--in-place=false", false},
		{"--write", false}, {"--out=report", false}, {"--output-file out", false}, {"--output-f=out", false},
		{"--out-file=out", false}, {"--output-path out", false}, {"-Oout", false}, {"-vO out", false},
		{".ssh/config", false}, {"--file=.aws/credentials", false}, {".persona/data", false},
		{"--config=hub.json", false}, {".lark-cli/profile", false}, {"id_rsa", false}, {"id_ed25519", false},
		{"/proc/1/environ", false}, {"file:///proc/1/environ", false}, {"--file=%2Eenv", false}, {"--file=work/.ENV.local", false},
		{"file://localhost/proc/1/environ", false}, {"file://localhost/etc/passwd", false},
		{"--file=file://localhost/etc/passwd", false}, {"-vf.ssh/keys", false},
		{".envrc", false}, {"--config=private/*.json", false},
	} {
		t.Run(tc.args, func(t *testing.T) {
			args := append([]string{"list"}, strings.Fields(tc.args)...)
			if matched, allowed := MatchDispatchReadonlyPolicy(policy, "demo-cli", args, dispatchTestLookPath); !matched || allowed != tc.allowed {
				t.Errorf("matched=%v allowed=%v, want true %v", matched, allowed, tc.allowed)
			}
		})
	}
}
