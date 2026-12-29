package nodekit

import (
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// OK converts err into the standard node {"ok": true} map reply.
func OK(err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// DesktopSessionDeletedError checks Claude Desktop deletion markers for a session.info read.
// When missing is true (no transcript file on disk), only explicit markers and known entry associations apply.
func DesktopSessionDeletedError(path string, missing bool, check func(written time.Time, hasTime bool) bool, notFound func() error) error {
	if missing {
		if check(time.Time{}, false) {
			return &rpc.Error{Code: "conversation_deleted", Message: "Session deleted in Claude Desktop"}
		}
		return notFound()
	}
	st, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if check(time.Time{}, false) {
				return &rpc.Error{Code: "conversation_deleted", Message: "Session deleted in Claude Desktop"}
			}
			return notFound()
		}
		return err
	}
	if check(st.ModTime(), true) {
		return &rpc.Error{Code: "conversation_deleted", Message: "Session deleted in Claude Desktop"}
	}
	return nil
}

// CodexUnavailableSessionInfo builds the session.info map for a Codex app-server session without a local transcript.
func CodexUnavailableSessionInfo(id, thread, model, effort string, stopCause proto.StopCause) map[string]any {
	return map[string]any{
		"session_id": id, "source_kind": "codex_app_server", "source_thread_id": thread,
		"transcript_path": "", "cwd": "", "model": model, "launcher": "", "git_branch": "",
		"version": "", "permission_mode": "", "effort": effort, "context_tokens": 0,
		"output_tokens": 0, "compactions": 0, "turns": 0, "history_unavailable": true,
		"stop_cause": stopCause,
	}
}

// SessionInfoMap builds the standard session.info map reply from resolved transcript and session metadata.
func SessionInfoMap(
	id, path, cwd, model, launcher, mode, effort string, m transcript.Meta, assistant bool,
	stopCause proto.StopCause,
	taskID, workspaceID, workspaceLabel string,
) map[string]any {
	return map[string]any{
		"session_id": id, "transcript_path": path, "cwd": cwd, "model": model, "launcher": launcher,
		"git_branch": m.GitBranch, "version": m.Version, "permission_mode": mode, "effort": effort,
		"context_tokens": m.ContextTokens, "output_tokens": m.OutputTokens, "compactions": m.Compactions,
		"turns": m.Turns, "started_at": m.StartedAt, "last_activity": m.LastActivity,
		"title":     transcript.ListTitle(cmp.Or(m.Title, transcript.Title(m.FirstUser))),
		"assistant": assistant, "history_unavailable": false,
		"stop_cause": stopCause,
		"task_id":    taskID, "task_workspace_id": workspaceID, "workspace_label": workspaceLabel,
	}
}

// ClaudeProbe runs the local Claude version command with a bounded 10s timeout.
// When the login shell reports claude missing (for example right after an installer
// wrote ~/.local/bin/claude before shell rc files reloaded), it falls back to
// probing standard on-disk install directories so node.doctor sees the new binary.
func ClaudeProbe(ctx context.Context, run func(context.Context) ([]byte, error), parse func([]byte, error, bool) (string, bool)) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := run(ctx)
	v, missing := parse(out, err, ctx.Err() != nil)
	if v == "" && missing {
		if dv, found := probeClaudeOnDisk(ctx); found {
			return dv, false
		}
	}
	return v, missing
}

func probeClaudeOnDisk(ctx context.Context) (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", false
	}
	candidates := []string{
		filepath.Join(home, ".local", "bin", "claude"),
		filepath.Join(home, ".claude", "local", "claude"),
	}
	if runtime.GOOS == "windows" {
		candidates = append([]string{filepath.Join(home, ".local", "bin", "claude.exe")}, candidates...)
	}
	for _, bin := range candidates {
		st, err := os.Stat(bin)
		if err != nil || st.IsDir() || (runtime.GOOS != "windows" && st.Mode().Perm()&0111 == 0) {
			continue
		}
		cmd := exec.CommandContext(ctx, bin, "--version")
		out, _ := cmd.CombinedOutput()
		if v := ParseClaudeVersion(string(out)); v != "" {
			return v, true
		}
		return "", true
	}
	return "", false
}

// ManagedUser returns the launcher name a node RPC method runs or probes that may need managed provider secrets.
func ManagedUser(method, launcher, name string) string {
	switch devicewire.LauncherParam(method) {
	case "launcher":
		return launcher
	case "name":
		return name
	}
	return ""
}

// NonNilItems guarantees a non-nil JSON slice for wire replies.
func NonNilItems(items []proto.Item) []proto.Item {
	if items == nil {
		return []proto.Item{}
	}
	return items
}

// InteractiveShell selects the local launcher shell across platforms.
func InteractiveShell(windowsFn func() (string, error), loginFn func() string) (string, error) {
	if runtime.GOOS == "windows" {
		return windowsFn()
	}
	if sh := loginFn(); sh != "" {
		return sh, nil
	}
	return "", errors.New("no supported login shell is available")
}

// LoginShellCmd builds an exec.Cmd running script in the platform login shell.
func LoginShellCmd(ctx context.Context, script string, windowsFn func() (string, error), psScript func(string) string, loginFn func() string, flagFn func(string) string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		shell, err := windowsFn()
		cmd := exec.CommandContext(ctx, shell, "-NoLogo", "-NonInteractive", "-Command", psScript(script))
		if err != nil {
			cmd.Err = err
		}
		return cmd
	}
	shell := loginFn()
	cmd := exec.CommandContext(ctx, shell, flagFn(shell), script)
	cmd.Stdin = nil
	return cmd
}

// ComparableMode is a permission mode for comparing: no mode is the default one.
func ComparableMode(m string) string {
	if m == "" {
		return "default"
	}
	return m
}

// ParseSystemdVersion reads the version from `systemctl --version` ("systemd 255 (255.4-1ubuntu8)"); 0 when unknown.
func ParseSystemdVersion(out string) int {
	line, _, _ := strings.Cut(out, "\n")
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "systemd" {
		return 0
	}
	v, err := strconv.Atoi(f[1])
	if err != nil {
		return 0
	}
	return v
}

// PasswdShell is the base name of the login shell of uid in an /etc/passwd file; "" when it has no entry.
func PasswdShell(passwd string, uid int) string {
	id := strconv.Itoa(uid)
	for _, line := range strings.Split(passwd, "\n") {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) == 7 && f[2] == id && f[6] != "" {
			return filepath.Base(f[6])
		}
	}
	return ""
}

// PendingWatchDelay keeps 500 ms polling during the first minute of a new session,
// then steps up for long-lived unmaterialized dbHistory watches so idle threads
// do not spin at 2 Hz indefinitely.
func PendingWatchDelay(attempt int) time.Duration {
	switch {
	case attempt < 120:
		return 500 * time.Millisecond
	case attempt < 150:
		return 2 * time.Second
	case attempt < 180:
		return 5 * time.Second
	default:
		return 15 * time.Second
	}
}

// uploadStamp is the time an upload adds to a file's name (reserveName).
var uploadStamp = lazyre.New(`-\d{8}-\d{6}(?:-\d+)?$`)

// HealthReportTitle is the name the user knows a report by: the file's, without the upload's time.
func HealthReportTitle(name string) string {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if t := uploadStamp.ReplaceAllString(stem, ""); t != "" {
		return t
	}
	return stem
}
