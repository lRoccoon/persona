//go:build linux

package codexstart_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

// TestLinuxArgLimitIsTheKernels runs a program with an argument on each side of the limit: this is how a long first
// message failed (#51475).
func TestLinuxArgLimitIsTheKernels(t *testing.T) {
	if os.Getpagesize() != 4096 {
		t.Skip("the kernel allows 32 pages, more than 128 KiB with larger pages")
	}
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true on this computer")
	}
	for _, tc := range []struct {
		bytes int
		fits  bool
	}{
		{codexstart.LinuxArgLimit - 1, true}, // and its NUL
		{codexstart.LinuxArgLimit, false},
	} {
		arg := strings.Repeat("a", tc.bytes)
		if err := exec.Command(bin, "--", arg).Run(); (err == nil) != tc.fits || !tc.fits && !errors.Is(err, syscall.E2BIG) {
			t.Errorf("running with an argument of %d bytes: %v, want it to run: %v", tc.bytes, err, tc.fits)
		}
		if err := codexstart.CheckCommandLine([]string{bin, "--", arg}); (err == nil) != tc.fits {
			t.Errorf("CheckCommandLine with an argument of %d bytes: %v, want it to fit: %v", tc.bytes, err, tc.fits)
		}
	}
}

// TestLinuxLaunchRefusesAnOversizedLauncherArgument: only the first message has another way in. Any other argument that
// is too long stops the launch before exec, and the refusal says why.
func TestLinuxLaunchRefusesAnOversizedLauncherArgument(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	bin := filepath.Join(dir, "codex-wrapper")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	argv := []string{bin, "-c", "developer_instructions=" + strings.Repeat("x", codexstart.LinuxArgLimit)}
	_, filePrompt, deferred := codexstart.PlanPromptDelivery("linux", argv, "short prompt", testInertControls)
	if deferred || filePrompt != "short prompt" {
		t.Fatalf("a short prompt was deferred (%v) because of the launcher's own argument", deferred)
	}
	l, err := launchFile(codexstart.StartFile{Argv: argv, Prompt: filePrompt, Dir: dir}, "")
	if err != nil {
		t.Fatal(err)
	}
	path, _, _, err := l.Command(codexstart.LoginShell{}, &fakeBoundary{}, codexstart.CheckCommandLine, nil)
	if err == nil || !strings.HasPrefix(err.Error(), codexstart.StartErrorPrefix) || !strings.Contains(err.Error(), "131072") {
		t.Fatalf("oversized launcher argument: %v, want a refusal that names the limit", err)
	}
	if path != "" {
		t.Fatalf("%s would run with an argument the kernel refuses", path)
	}
}
