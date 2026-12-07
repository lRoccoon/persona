package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func assistantSessionStart(t *testing.T, bin, envFile string) []byte {
	t.Helper()
	t.Setenv("PERSONA_HOME", t.TempDir())
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv("PERSONA_ASSISTANT_BIN", bin)
	t.Setenv("PERSONA_LARK_CLI_GATE", "synthetic-lease-never-persist")
	t.Setenv("CLAUDE_ENV_FILE", envFile)
	var out bytes.Buffer
	RunHook(context.Background(), nil, strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"synthetic-session"}`), &out)
	return out.Bytes()
}

func TestClaudeSessionStartRestoresPathAfterSnapshot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Claude Bash environment")
	}
	base := t.TempDir()
	bin := filepath.Join(base, "managed ' $ literal")
	raw := filepath.Join(base, "raw")
	for _, p := range []string{bin, raw} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for dir, body := range map[string]string{bin: "shim", raw: "raw"} {
		if err := os.WriteFile(filepath.Join(dir, "lark-cli"), []byte("#!/bin/sh\nprintf '%s\\n' "+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	envFile := filepath.Join(base, "session-env.sh")
	if err := os.WriteFile(envFile, []byte("export KEEP_MARKER=preserved\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assistantSessionStart(t, bin, envFile)
	// Resume can run the hook again. Re-sourcing must not duplicate the PATH prefix.
	assistantSessionStart(t, bin, envFile)
	data, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "synthetic-lease-never-persist") {
		t.Fatal("lease leaked into a shell file")
	}
	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			program, err := exec.LookPath(shell)
			if err != nil {
				t.Skip(err)
			}
			flags := []string{"--noprofile", "--norc", "-c"}
			if shell == "zsh" {
				flags = []string{"-f", "-c"}
			}
			// Claude runs the snapshot first, then CLAUDE_ENV_FILE, then user source.
			script := `PATH="$2:/usr/bin:/bin"; . "$1"; . "$1"; lark-cli; printf '%s\n%s\n' "${PATH%%:*}" "$KEEP_MARKER"`
			cmd := exec.Command(program, append(flags, script, "fixture", envFile, raw)...)
			out, err := cmd.CombinedOutput()
			want := "shim\n" + bin + "\npreserved\n"
			if err != nil || string(out) != want {
				t.Fatalf("post-snapshot execution=%q err=%v want=%q", out, err, want)
			}
		})
	}
}

func TestClaudeSessionStartPathFailureStopsSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Claude Bash environment")
	}
	out := assistantSessionStart(t, t.TempDir(), t.TempDir()) // a directory cannot be appended
	var reply struct {
		Continue   *bool  `json:"continue"`
		StopReason string `json:"stopReason"`
	}
	if err := json.Unmarshal(out, &reply); err != nil || reply.Continue == nil || *reply.Continue || reply.StopReason == "" {
		t.Fatalf("unsafe start was not stopped: %s (%v)", out, err)
	}
}

func TestClaudeSessionStartWithoutEnvFileStopsSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Claude Bash environment")
	}
	out := assistantSessionStart(t, t.TempDir(), "")
	var reply map[string]any
	if json.Unmarshal(out, &reply) != nil || reply["continue"] != false {
		t.Fatalf("missing env-file support allowed a prepared shim to be bypassed: %s", out)
	}
}

func TestOrdinarySessionStartLeavesEnvFileAlone(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	t.Setenv("PERSONA_LARK_CLI_GATE", "")
	t.Setenv("PERSONA_ASSISTANT_BIN", t.TempDir())
	envFile := filepath.Join(t.TempDir(), "session-env.sh")
	t.Setenv("CLAUDE_ENV_FILE", envFile)
	var out bytes.Buffer
	RunHook(context.Background(), nil, strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"ordinary"}`), &out)
	if _, err := os.Stat(envFile); !os.IsNotExist(err) {
		t.Fatalf("ordinary session was modified: %v", err)
	}
}
