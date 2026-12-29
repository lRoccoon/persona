//go:build !windows

package machineops

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	machineprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentCLIInstallClaudeScriptDownloadAndExec(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`#!/bin/sh
set -eu
mkdir -p "$HOME/.local/bin"
cat > "$HOME/.local/bin/claude" <<'EOF'
#!/bin/sh
echo "2.1.500 (Claude Code)"
EOF
chmod +x "$HOME/.local/bin/claude"
echo "claude installed ok"
`))
	}))
	defer srv.Close()

	origURL := agentCLIClaudeScriptURL
	origFind := agentCLIFindExecutable
	origSystem := agentCLISystemDirs
	origDistro := agentCLIDistroNodeDir
	t.Cleanup(func() {
		agentCLIClaudeScriptURL = origURL
		agentCLIFindExecutable = origFind
		agentCLISystemDirs = origSystem
		agentCLIDistroNodeDir = origDistro
	})
	agentCLISystemDirs = []string{t.TempDir()}
	agentCLIDistroNodeDir = t.TempDir()
	agentCLIClaudeScriptURL = srv.URL + "/install.sh"
	agentCLIFindExecutable = func(bin, h string) string {
		p := filepath.Join(h, ".local", "bin", bin)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
		return ""
	}

	localProbe := machineprobe.NewLocal(home, filepath.Join(home, ".persona"), nil)
	before, err := localProbe.Toolchain(context.Background(), proto.MachineToolchainParams{})
	if err != nil {
		t.Fatalf("before Toolchain: %v", err)
	}
	if before.Cached {
		t.Fatal("first toolchain probe should not be cached")
	}

	inst := NewAgentCLIInstaller(home, nil)
	st, err := inst.Install(context.Background(), proto.AgentCLIInstallParams{CLI: "claude"})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if st.State != proto.AgentCLIStateInstalling {
		t.Fatalf("initial state = %+v", st)
	}
	inst.WaitBackground()

	rep, err := inst.Status(context.Background(), proto.AgentCLIStatusParams{CLI: "claude"})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	got := rep.CLIs[0]
	if got.State != proto.AgentCLIStateInstalled || got.Version != "2.1.500" || got.Method != "official_script" {
		t.Fatalf("installed state = %+v", got)
	}

	after, err := localProbe.Toolchain(context.Background(), proto.MachineToolchainParams{})
	if err != nil {
		t.Fatalf("after Toolchain: %v", err)
	}
	if after.Cached {
		t.Fatal("toolchain probe after CLI install should bypass invalidated cache")
	}
}

func TestAgentCLIInstallCodexMissingPrereqsGivesActionableError(t *testing.T) {
	home := t.TempDir()
	empty := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", empty)

	origSystem := agentCLISystemDirs
	origDistro := agentCLIDistroNodeDir
	origOS := agentCLIInstallOS
	origFind := agentCLIFindExecutable
	t.Cleanup(func() {
		agentCLISystemDirs = origSystem
		agentCLIDistroNodeDir = origDistro
		agentCLIInstallOS = origOS
		agentCLIFindExecutable = origFind
	})
	agentCLISystemDirs = []string{empty}
	agentCLIDistroNodeDir = empty
	agentCLIInstallOS = func() string { return "linux" }
	agentCLIFindExecutable = func(string, string) string { return "" }

	inst := NewAgentCLIInstaller(home, nil)
	if _, err := inst.Install(context.Background(), proto.AgentCLIInstallParams{CLI: "codex"}); err != nil {
		t.Fatalf("Install codex: %v", err)
	}
	inst.WaitBackground()

	rep, err := inst.Status(context.Background(), proto.AgentCLIStatusParams{CLI: "codex"})
	if err != nil {
		t.Fatalf("Status codex: %v", err)
	}
	got := rep.CLIs[0]
	if got.State != proto.AgentCLIStateFailed || !strings.Contains(got.Error, "Node.js (npm)") {
		t.Fatalf("codex failed state = %+v, want actionable npm prerequisite error", got)
	}
}
