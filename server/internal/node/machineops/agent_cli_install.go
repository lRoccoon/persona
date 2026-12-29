package machineops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	machineprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Allowlisted one-click installation for supported Agent CLIs (`claude`, `codex`).
// Never accepts arbitrary shell input or client-supplied commands: each supported ID
// runs a fixed, sudo-free installer strategy with per-CLI single-flight serialization,
// bounded timeout, process-group cleanup, proxy preservation, and immediate cache refresh.

const (
	agentCLIInstallScriptMaxBytes = 2 << 20
	agentCLIInstallLogMaxLines    = 8
	agentCLIInstallLogMaxChars    = 600
	agentCLIVersionProbeTimeout   = 10 * time.Second
)

var (
	// agentCLISupportedOrder is the canonical allowlist returned by machine.agent_cli.status.
	agentCLISupportedOrder = []string{"claude", "codex"}

	// Test seams.
	agentCLIInstallTimeout  = 10 * time.Minute
	agentCLIScriptFetchTime = 60 * time.Second
	agentCLIClaudeScriptURL = "https://claude.ai/install.sh"
	agentCLIClaudeWinURL    = "https://claude.ai/install.ps1"
	agentCLICodexNPMPackage = "@openai/codex"
	agentCLIInstallOS       = func() string { return runtime.GOOS }
	agentCLISystemDirs      = []string{"/opt/homebrew/bin", "/usr/local/bin"}
	agentCLIDistroNodeDir   = "/usr/bin"
	agentCLIRunInstaller    = defaultRunAgentCLIInstall
	agentCLIProbeVersion    = defaultProbeAgentCLIVersion
	agentCLIFindExecutable  = defaultFindAgentCLIExecutable
	agentCLIDottedVersionRe = lazyre.New(`v?(\d+\.\d+\.\d+[0-9A-Za-z.+-]*)`)
	agentCLISecretRedactRe  = lazyre.New(`(?i)(?:sk-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9_]{8,}|bearer\s+[A-Za-z0-9._~+/=-]{8,}|[a-z][a-z0-9+.-]*://[^\s:@/]+:[^\s@/]+@)`)
)

// AgentCLIInstaller owns per-CLI single-flight background installs for one node connection.
// All fields are unexported so no exported record shape is added.
type AgentCLIInstaller struct {
	home   string
	logger *log.Logger
	mu     sync.Mutex
	states map[string]*agentCLISlot
	bg     sync.WaitGroup
}

type agentCLISlot struct {
	state proto.AgentCLIInstallState
	done  chan struct{}
}

// NewAgentCLIInstaller builds a per-node allowlisted Agent CLI installer.
func NewAgentCLIInstaller(home string, logger *log.Logger) *AgentCLIInstaller {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return &AgentCLIInstaller{
		home:   home,
		logger: logger,
		states: map[string]*agentCLISlot{},
	}
}

func (a *AgentCLIInstaller) logf(format string, args ...any) {
	if a.logger != nil {
		a.logger.Printf(format, args...)
	}
}

// WaitBackground waits for every in-flight background install job to complete (used by tests).
func (a *AgentCLIInstaller) WaitBackground() { a.bg.Wait() }

func isSupportedAgentCLI(cli string) bool {
	return slices.Contains(agentCLISupportedOrder, cli)
}

func normalizeAgentCLIID(raw string) (string, error) {
	cli := strings.ToLower(strings.TrimSpace(raw))
	if cli == "" || !isSupportedAgentCLI(cli) {
		return "", &rpc.Error{
			Code:    "bad_request",
			Message: fmt.Sprintf("unsupported agent CLI %q: supported CLIs are %s", raw, strings.Join(agentCLISupportedOrder, ", ")),
		}
	}
	return cli, nil
}

// Install handles machine.agent_cli.install.
func (a *AgentCLIInstaller) Install(ctx context.Context, p proto.AgentCLIInstallParams) (proto.AgentCLIInstallState, error) {
	cli, err := normalizeAgentCLIID(p.CLI)
	if err != nil {
		return proto.AgentCLIInstallState{}, err
	}
	return a.start(ctx, cli), nil
}

// Status handles machine.agent_cli.status.
func (a *AgentCLIInstaller) Status(ctx context.Context, p proto.AgentCLIStatusParams) (proto.AgentCLIStatusReport, error) {
	if strings.TrimSpace(p.CLI) != "" {
		cli, err := normalizeAgentCLIID(p.CLI)
		if err != nil {
			return proto.AgentCLIStatusReport{}, err
		}
		return proto.AgentCLIStatusReport{
			Supported: slices.Clone(agentCLISupportedOrder),
			CLIs:      []proto.AgentCLIInstallState{a.inspect(ctx, cli)},
		}, nil
	}
	out := make([]proto.AgentCLIInstallState, 0, len(agentCLISupportedOrder))
	for _, cli := range agentCLISupportedOrder {
		out = append(out, a.inspect(ctx, cli))
	}
	return proto.AgentCLIStatusReport{
		Supported: slices.Clone(agentCLISupportedOrder),
		CLIs:      out,
	}, nil
}

func (a *AgentCLIInstaller) inspect(ctx context.Context, cli string) proto.AgentCLIInstallState {
	a.mu.Lock()
	var current *proto.AgentCLIInstallState
	if slot := a.states[cli]; slot != nil {
		cp := cloneAgentCLIInstallState(slot.state)
		current = &cp
	}
	a.mu.Unlock()

	if current != nil && current.State == proto.AgentCLIStateInstalling {
		return *current
	}
	if bin := agentCLIFindExecutable(cli, a.home); bin != "" {
		ver := ""
		if current != nil && current.State == proto.AgentCLIStateInstalled && current.Path == bin && current.Version != "" {
			ver = current.Version
		} else {
			ver = agentCLIProbeVersion(ctx, cli, bin, a.home)
		}
		st := proto.AgentCLIInstallState{
			CLI:     cli,
			State:   proto.AgentCLIStateInstalled,
			Path:    bin,
			Version: ver,
		}
		if current != nil && current.State == proto.AgentCLIStateInstalled {
			st.Method = current.Method
			st.StartedAt = current.StartedAt
			st.FinishedAt = current.FinishedAt
		}
		return st
	}
	if current != nil && current.State == proto.AgentCLIStateFailed {
		return *current
	}
	return proto.AgentCLIInstallState{
		CLI:   cli,
		State: proto.AgentCLIStateIdle,
	}
}

func (a *AgentCLIInstaller) start(ctx context.Context, cli string) proto.AgentCLIInstallState {
	a.mu.Lock()
	if a.states == nil {
		a.states = map[string]*agentCLISlot{}
	}
	if slot := a.states[cli]; slot != nil && slot.done != nil {
		cp := cloneAgentCLIInstallState(slot.state)
		a.mu.Unlock()
		return cp
	}
	if bin := agentCLIFindExecutable(cli, a.home); bin != "" {
		now := time.Now().UTC()
		ver := agentCLIProbeVersion(ctx, cli, bin, a.home)
		st := proto.AgentCLIInstallState{
			CLI:        cli,
			State:      proto.AgentCLIStateInstalled,
			Path:       bin,
			Version:    ver,
			FinishedAt: &now,
		}
		a.states[cli] = &agentCLISlot{state: st}
		a.mu.Unlock()
		a.refreshCaches(cli)
		return cloneAgentCLIInstallState(st)
	}

	now := time.Now().UTC()
	done := make(chan struct{})
	slot := &agentCLISlot{
		state: proto.AgentCLIInstallState{
			CLI:       cli,
			State:     proto.AgentCLIStateInstalling,
			Step:      "starting",
			StartedAt: &now,
		},
		done: done,
	}
	a.states[cli] = slot
	a.bg.Add(1)
	snapshot := cloneAgentCLIInstallState(slot.state)
	a.mu.Unlock()

	go a.runJob(cli, slot, done)
	return snapshot
}

func (a *AgentCLIInstaller) runJob(cli string, slot *agentCLISlot, done chan struct{}) {
	defer a.bg.Done()
	defer close(done)

	timeout := agentCLIInstallTimeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	jobCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	setStep := func(step, method string) {
		a.mu.Lock()
		if slot.state.State == proto.AgentCLIStateInstalling {
			if step != "" {
				slot.state.Step = step
			}
			if method != "" {
				slot.state.Method = method
			}
		}
		a.mu.Unlock()
	}

	a.logf("agent-cli: installing %s", cli)
	res, err := agentCLIRunInstaller(jobCtx, a.home, cli, setStep)

	finished := time.Now().UTC()
	if err == nil {
		bin := res.Path
		if bin == "" {
			bin = agentCLIFindExecutable(cli, a.home)
		}
		if bin == "" {
			err = fmt.Errorf("%s installer finished, but the %s binary could not be found in PATH or ~/.local/bin", cli, cli)
		} else {
			res.Path = bin
			if res.Version == "" {
				res.Version = agentCLIProbeVersion(jobCtx, cli, bin, a.home)
			}
		}
	}

	a.mu.Lock()
	slot.done = nil
	slot.state.FinishedAt = &finished
	slot.state.Output = sanitizeAgentCLIOutput(res.Output)
	if res.Method != "" {
		slot.state.Method = res.Method
	}
	if err != nil {
		slot.state.State = proto.AgentCLIStateFailed
		slot.state.Step = ""
		if errors.Is(jobCtx.Err(), context.DeadlineExceeded) {
			slot.state.Error = fmt.Sprintf("installation timed out after %s", timeout.Round(time.Second))
		} else {
			slot.state.Error = sanitizeAgentCLIOutput(err.Error())
		}
		a.mu.Unlock()
		a.logf("agent-cli: install %s failed: %v", cli, err)
		return
	}
	slot.state.State = proto.AgentCLIStateInstalled
	slot.state.Step = ""
	slot.state.Error = ""
	slot.state.Path = res.Path
	slot.state.Version = res.Version
	a.mu.Unlock()

	a.refreshCaches(cli)
	a.logf("agent-cli: installed %s %s at %s via %s", cli, res.Version, res.Path, res.Method)
}

func (a *AgentCLIInstaller) refreshCaches(cli string) {
	ensureLocalBinOnProcessPATH(a.home)
	machineprobe.InvalidateToolchainCaches()
	if cli == "claude" {
		claude.InvalidateAllVersionCaches()
	}
}

func ensureLocalBinOnProcessPATH(home string) {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return
	}
	dirs := []string{
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".local", "share", "pnpm"),
		filepath.Join(home, ".npm-global", "bin"),
	}
	cur := os.Getenv("PATH")
	parts := filepath.SplitList(cur)
	var missing []string
	for _, d := range dirs {
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			continue
		}
		if !slices.Contains(parts, d) {
			missing = append(missing, d)
		}
	}
	if len(missing) == 0 {
		return
	}
	next := strings.Join(append(missing, parts...), string(os.PathListSeparator))
	_ = os.Setenv("PATH", next)
}

type agentCLIInstallResult struct {
	Path    string
	Version string
	Method  string
	Output  string
}

func defaultRunAgentCLIInstall(ctx context.Context, home, cli string, step func(step, method string)) (agentCLIInstallResult, error) {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	switch cli {
	case "claude":
		return installClaudeCLI(ctx, home, step)
	case "codex":
		return installCodexCLI(ctx, home, step)
	default:
		return agentCLIInstallResult{}, fmt.Errorf("unsupported agent CLI %q", cli)
	}
}

func installClaudeCLI(ctx context.Context, home string, step func(step, method string)) (agentCLIInstallResult, error) {
	goos := agentCLIInstallOS()
	if goos == "windows" {
		return installClaudeCLIWindows(ctx, home, step)
	}
	if goos != "linux" && goos != "darwin" {
		return agentCLIInstallResult{}, fmt.Errorf("automatic Claude Code installation is not supported on %s", goos)
	}
	step("downloading installer", "official_script")
	script, err := fetchInstallerScript(ctx, agentCLIClaudeScriptURL)
	if err != nil {
		return agentCLIInstallResult{Method: "official_script"}, fmt.Errorf("failed to download Claude Code installer: %w", err)
	}
	if err := validateShellInstallerScript(script); err != nil {
		return agentCLIInstallResult{Method: "official_script"}, fmt.Errorf("unexpected Claude Code installer payload: %w", err)
	}

	dir, err := os.MkdirTemp("", "persona-claude-install-")
	if err != nil {
		return agentCLIInstallResult{Method: "official_script"}, err
	}
	defer os.RemoveAll(dir)
	scriptPath := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(scriptPath, script, 0o700); err != nil {
		return agentCLIInstallResult{Method: "official_script"}, err
	}

	bashPath, err := exec.LookPath("bash")
	if err != nil {
		bashPath = "/bin/bash"
	}
	step("installing claude", "official_script")
	cmd := exec.CommandContext(ctx, bashPath, scriptPath)
	cmd.Dir = dir
	cmd.Env = agentCLIInstallEnv(home, "")
	osproc.KillGroupOnCancel(cmd)
	var out osproc.TailBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return agentCLIInstallResult{Method: "official_script", Output: out.String()}, ctx.Err()
		}
		return agentCLIInstallResult{Method: "official_script", Output: out.String()},
			fmt.Errorf("Claude Code installer exited with error (%v): %s", err, tailOneLine(out.String(), 4))
	}
	ensureLocalBinOnProcessPATH(home)
	return agentCLIInstallResult{
		Path:   agentCLIFindExecutable("claude", home),
		Method: "official_script",
		Output: out.String(),
	}, nil
}

func installClaudeCLIWindows(ctx context.Context, home string, step func(step, method string)) (agentCLIInstallResult, error) {
	step("downloading installer", "official_script")
	script, err := fetchInstallerScript(ctx, agentCLIClaudeWinURL)
	if err != nil {
		return agentCLIInstallResult{Method: "official_script"}, fmt.Errorf("failed to download Claude Code installer: %w", err)
	}
	if len(bytes.TrimSpace(script)) == 0 || bytes.HasPrefix(bytes.TrimSpace(script), []byte("<")) {
		return agentCLIInstallResult{Method: "official_script"}, errors.New("unexpected Claude Code installer payload")
	}
	dir, err := os.MkdirTemp("", "persona-claude-install-")
	if err != nil {
		return agentCLIInstallResult{Method: "official_script"}, err
	}
	defer os.RemoveAll(dir)
	scriptPath := filepath.Join(dir, "install.ps1")
	if err := os.WriteFile(scriptPath, script, 0o600); err != nil {
		return agentCLIInstallResult{Method: "official_script"}, err
	}
	shell, err := osproc.PersonaPowerShell()
	if err != nil {
		return agentCLIInstallResult{Method: "official_script"}, fmt.Errorf("PowerShell is required to install Claude Code on Windows: %w", err)
	}
	step("installing claude", "official_script")
	cmd := exec.CommandContext(ctx, shell, "-NoLogo", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", scriptPath)
	cmd.Dir = dir
	osproc.KillGroupOnCancel(cmd)
	var out osproc.TailBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return agentCLIInstallResult{Method: "official_script", Output: out.String()}, ctx.Err()
		}
		return agentCLIInstallResult{Method: "official_script", Output: out.String()},
			fmt.Errorf("Claude Code installer exited with error (%v): %s", err, tailOneLine(out.String(), 4))
	}
	return agentCLIInstallResult{
		Path:   agentCLIFindExecutable("claude", home),
		Method: "official_script",
		Output: out.String(),
	}, nil
}

func installCodexCLI(ctx context.Context, home string, step func(step, method string)) (agentCLIInstallResult, error) {
	goos := agentCLIInstallOS()
	if npmBin := findPackageManager("npm", home); npmBin != "" {
		return installCodexWithNPM(ctx, home, npmBin, step)
	}
	if pnpmBin := findPackageManager("pnpm", home); pnpmBin != "" {
		return installCodexWithPNPM(ctx, home, pnpmBin, step)
	}
	if goos == "darwin" {
		if brewBin := findPackageManager("brew", home); brewBin != "" {
			return installCodexWithBrew(ctx, home, brewBin, step)
		}
		return agentCLIInstallResult{}, errors.New("Node.js (npm), pnpm, or Homebrew is required to install Codex CLI. Install Node.js 22+ or Homebrew first, then retry")
	}
	return agentCLIInstallResult{}, errors.New("Node.js (npm) or pnpm is required to install Codex CLI. Install Node.js 22+ first, then retry")
}

func installCodexWithNPM(ctx context.Context, home, npmBin string, step func(step, method string)) (agentCLIInstallResult, error) {
	step("installing codex via npm", "npm")
	prefix := filepath.Join(home, ".local")
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), 0o755); err != nil {
		return agentCLIInstallResult{Method: "npm"}, fmt.Errorf("cannot prepare user install prefix %s: %w", prefix, err)
	}
	cmd := exec.CommandContext(ctx, npmBin, "install", "-g", "--prefix", prefix, "--no-audit", "--no-fund", agentCLICodexNPMPackage)
	cmd.Env = agentCLIInstallEnv(home, filepath.Dir(npmBin))
	osproc.KillGroupOnCancel(cmd)
	var out osproc.TailBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return agentCLIInstallResult{Method: "npm", Output: out.String()}, ctx.Err()
		}
		return agentCLIInstallResult{Method: "npm", Output: out.String()},
			fmt.Errorf("npm install %s failed (%v): %s", agentCLICodexNPMPackage, err, tailOneLine(out.String(), 4))
	}
	ensureLocalBinOnProcessPATH(home)
	bin := filepath.Join(prefix, "bin", "codex")
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(bin + ".cmd"); err == nil {
			bin = bin + ".cmd"
		}
	}
	if st, err := os.Stat(bin); err != nil || st.IsDir() {
		bin = agentCLIFindExecutable("codex", home)
	}
	return agentCLIInstallResult{
		Path:   bin,
		Method: "npm",
		Output: out.String(),
	}, nil
}

func installCodexWithPNPM(ctx context.Context, home, pnpmBin string, step func(step, method string)) (agentCLIInstallResult, error) {
	step("installing codex via pnpm", "pnpm")
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return agentCLIInstallResult{Method: "pnpm"}, fmt.Errorf("cannot prepare user bin directory %s: %w", binDir, err)
	}
	cmd := exec.CommandContext(ctx, pnpmBin, "add", "-g", agentCLICodexNPMPackage)
	env := agentCLIInstallEnv(home, filepath.Dir(pnpmBin))
	if os.Getenv("PNPM_HOME") == "" {
		env = append(env, "PNPM_HOME="+binDir)
	}
	cmd.Env = env
	osproc.KillGroupOnCancel(cmd)
	var out osproc.TailBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return agentCLIInstallResult{Method: "pnpm", Output: out.String()}, ctx.Err()
		}
		return agentCLIInstallResult{Method: "pnpm", Output: out.String()},
			fmt.Errorf("pnpm add -g %s failed (%v): %s", agentCLICodexNPMPackage, err, tailOneLine(out.String(), 4))
	}
	ensureLocalBinOnProcessPATH(home)
	return agentCLIInstallResult{
		Path:   agentCLIFindExecutable("codex", home),
		Method: "pnpm",
		Output: out.String(),
	}, nil
}

func installCodexWithBrew(ctx context.Context, home, brewBin string, step func(step, method string)) (agentCLIInstallResult, error) {
	step("installing codex via Homebrew", "brew")
	cmd := exec.CommandContext(ctx, brewBin, "install", "--cask", "codex")
	cmd.Env = append(agentCLIInstallEnv(home, filepath.Dir(brewBin)), "HOMEBREW_NO_AUTO_UPDATE=1")
	osproc.KillGroupOnCancel(cmd)
	var out osproc.TailBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return agentCLIInstallResult{Method: "brew", Output: out.String()}, ctx.Err()
		}
		return agentCLIInstallResult{Method: "brew", Output: out.String()},
			fmt.Errorf("brew install --cask codex failed (%v): %s", err, tailOneLine(out.String(), 4))
	}
	return agentCLIInstallResult{
		Path:   agentCLIFindExecutable("codex", home),
		Method: "brew",
		Output: out.String(),
	}, nil
}

func defaultFindAgentCLIExecutable(bin, home string) string {
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	var candidates []string
	if jsEnv := strings.TrimSpace(os.Getenv("PERSONA_NODEJS")); jsEnv != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(jsEnv), bin))
	}
	if home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", bin))
		if runtime.GOOS == "windows" {
			candidates = append(candidates, filepath.Join(home, ".local", "bin", bin+".exe"), filepath.Join(home, ".local", "bin", bin+".cmd"))
		}
		candidates = append(candidates,
			filepath.Join(home, ".claude", "local", bin),
			filepath.Join(home, ".volta", "bin", bin),
			filepath.Join(home, ".local", "share", "pnpm", bin),
			filepath.Join(home, ".fnm", "current", "bin", bin),
			filepath.Join(home, ".asdf", "shims", bin),
			filepath.Join(home, ".local", "share", "mise", "shims", bin),
		)
		nvmDir := strings.TrimSpace(os.Getenv("NVM_DIR"))
		if nvmDir == "" {
			nvmDir = filepath.Join(home, ".nvm")
		}
		if entries, err := os.ReadDir(filepath.Join(nvmDir, "versions", "node")); err == nil {
			for i := len(entries) - 1; i >= 0; i-- {
				if entries[i].IsDir() {
					candidates = append(candidates, filepath.Join(nvmDir, "versions", "node", entries[i].Name(), "bin", bin))
				}
			}
		}
	}
	for _, dir := range agentCLISystemDirs {
		candidates = append(candidates, filepath.Join(dir, bin))
	}
	if agentCLIDistroNodeDir != "" {
		candidates = append(candidates, filepath.Join(agentCLIDistroNodeDir, bin))
	}
	seen := map[string]bool{}
	for _, p := range candidates {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if st, err := os.Stat(p); err == nil && !st.IsDir() && (st.Mode().Perm()&0111 != 0 || runtime.GOOS == "windows") {
			return p
		}
	}
	return ""
}

func findPackageManager(name, home string) string {
	return defaultFindAgentCLIExecutable(name, home)
}

func agentCLIInstallEnv(home, extraBinDir string) []string {
	env := os.Environ()
	var prepend []string
	if extraBinDir != "" {
		prepend = append(prepend, extraBinDir)
	}
	if home != "" {
		prepend = append(prepend, filepath.Join(home, ".local", "bin"))
	}
	curPath := os.Getenv("PATH")
	parts := filepath.SplitList(curPath)
	var merged []string
	for _, d := range prepend {
		if d != "" && !slices.Contains(merged, d) {
			merged = append(merged, d)
		}
	}
	for _, d := range parts {
		if d != "" && !slices.Contains(merged, d) {
			merged = append(merged, d)
		}
	}
	newPath := strings.Join(merged, string(os.PathListSeparator))
	replaced := false
	for i, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			env[i] = "PATH=" + newPath
			replaced = true
			break
		}
	}
	if !replaced {
		env = append(env, "PATH="+newPath)
	}
	env = append(env, "CI=1", "NO_COLOR=1")
	return env
}

func fetchInstallerScript(ctx context.Context, rawURL string) ([]byte, error) {
	fetchTimeout := agentCLIScriptFetchTime
	if fetchTimeout <= 0 {
		fetchTimeout = 60 * time.Second
	}
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(fctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Persona-Node-Installer/1.0")
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, agentCLIInstallScriptMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > agentCLIInstallScriptMaxBytes {
		return nil, errors.New("installer script exceeds size limit")
	}
	return data, nil
}

func validateShellInstallerScript(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return errors.New("empty script")
	}
	if bytes.HasPrefix(trimmed, []byte("<")) {
		return errors.New("received HTML/XML instead of shell script")
	}
	if !bytes.HasPrefix(trimmed, []byte("#!")) {
		return errors.New("missing shell shebang")
	}
	return nil
}

func defaultProbeAgentCLIVersion(ctx context.Context, cli, binPath, home string) string {
	if binPath == "" {
		return ""
	}
	pctx, cancel := context.WithTimeout(ctx, agentCLIVersionProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(pctx, binPath, "--version")
	cmd.Env = agentCLIInstallEnv(home, filepath.Dir(binPath))
	osproc.KillGroupOnCancel(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return ""
	}
	if cli == "claude" {
		if v := claude.ParseVersion(string(out)); v != "" {
			return v
		}
	}
	if m := agentCLIDottedVersionRe.FindStringSubmatch(string(out)); m != nil {
		return m[1]
	}
	return ""
}

func tailOneLine(out string, n int) string {
	var kept []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			kept = append(kept, line)
		}
	}
	if len(kept) > n {
		kept = kept[len(kept)-n:]
	}
	return strings.Join(kept, " | ")
}

func sanitizeAgentCLIOutput(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = agentCLISecretRedactRe.ReplaceAllString(s, "[redacted]")
	lines := strings.Split(s, "\n")
	var kept []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			kept = append(kept, line)
		}
	}
	if len(kept) > agentCLIInstallLogMaxLines {
		kept = kept[len(kept)-agentCLIInstallLogMaxLines:]
	}
	joined := strings.Join(kept, "\n")
	if len(joined) > agentCLIInstallLogMaxChars {
		joined = joined[len(joined)-agentCLIInstallLogMaxChars:]
	}
	return joined
}

func cloneAgentCLIInstallState(st proto.AgentCLIInstallState) proto.AgentCLIInstallState {
	out := st
	if st.StartedAt != nil {
		t := *st.StartedAt
		out.StartedAt = &t
	}
	if st.FinishedAt != nil {
		t := *st.FinishedAt
		out.FinishedAt = &t
	}
	return out
}
