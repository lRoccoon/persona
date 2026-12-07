package node

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestClaudeAssistantPathSurvivesShellStartup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX interactive shell")
	}
	for _, shellName := range []string{"bash", "zsh"} {
		t.Run(shellName, func(t *testing.T) {
			shell, err := exec.LookPath(shellName)
			if err != nil {
				t.Skip(err)
			}
			home := t.TempDir()
			raw := filepath.Join(home, "raw")
			managed := filepath.Join(home, "managed ' bin")
			for _, dir := range []string{raw, managed} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{".bashrc", ".bash_profile", ".zshrc", ".zprofile"} {
				if err := os.WriteFile(filepath.Join(home, name), []byte("export PATH="+shellQuote(raw)+":/usr/bin:/bin\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, dir := range []string{raw, managed} {
				if err := os.WriteFile(filepath.Join(dir, "lark-cli"), []byte("#!/bin/sh\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(raw, "claude"), []byte("#!/bin/sh\nprintf 'resolved='\ncommand -v lark-cli\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("ZDOTDIR", home)
			n := codexTestNode(t)
			n.home, n.dir = home, t.TempDir()
			env := []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=" + managed + ":/usr/bin:/bin", "PERSONA_ASSISTANT=1", "PERSONA_ASSISTANT_BIN=" + managed, "PERSONA_LARK_CLI_GATE=synthetic-lease"}
			cmd := n.assistantCLICommand(shell, "claude", home, false, []string{"--permission-mode", proto.ModeBypass}, env)
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "resolved="+filepath.Join(managed, "lark-cli")) {
				t.Fatalf("startup lost node PATH: %s err=%v", out, err)
			}
		})
	}
}
