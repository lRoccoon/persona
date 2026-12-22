package updateprogram

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/update"
)

// RunningBinary returns the resolved path of the running executable.
func RunningBinary() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// ResolveServerBinary is the program that is the whole server: the running one, unless it is persona-hub, which runs
// the hub alone: then the personad beside it (docs/server/server.md "Programs").
func ResolveServerBinary() (string, error) {
	p, err := RunningBinary()
	if err != nil {
		return "", err
	}
	return ServerBinaryOf(p)
}

// ServerBinaryOf resolves ServerBinary for the running binary p. The personad beside persona-hub is resolved through
// symlinks, as the running binary is: an update replaces the file, never a link to it (an install under the former
// name keeps personad as a link to that file).
func ServerBinaryOf(p string) (string, error) {
	if !IsProgram(p, "persona-hub") {
		return p, nil
	}
	sibling := filepath.Join(filepath.Dir(p), "personad"+filepath.Ext(p))
	resolved, err := filepath.EvalSymlinks(sibling)
	if err != nil {
		return "", fmt.Errorf("persona-hub runs the hub alone and needs the personad beside it (%s): %w", sibling, err)
	}
	return resolved, nil
}

// IsProgram says whether the binary at p is the program name (on Windows name.exe).
// RunAs is Pending.Run for an update that swapped programs beside personad: the persona-hub among them when the hub
// runs as that persona-hub, so it goes on as the hub's own program; "" otherwise (it goes on as personad, the target).
// A release without persona-hub leaves it on personad, the same build, rather than on a persona-hub the update did
// not replace.
func RunAs(running func() (string, error), programs []update.Swapped) string {
	self, err := running()
	if err != nil || !IsProgram(self, "persona-hub") {
		return ""
	}
	for _, s := range programs {
		if filepath.Clean(s.Target) == filepath.Clean(self) {
			return s.Target
		}
	}
	return ""
}

// StartWatchdog runs `<old binary> update-watch <pending>` in its own session, its output in update/watch.log.
func StartWatchdog(prev, pendingPath string) error {
	log, err := os.OpenFile(filepath.Join(filepath.Dir(pendingPath), "watch.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(prev, "update-watch", pendingPath)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = osproc.DetachedAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	// Wait instead of releasing: when the exec into the new version fails the pending marker goes, the watchdog
	// exits, and a child nobody waits for stays a zombie for as long as this hub runs. It stays this process's direct
	// child (update-watch's hubIsParent relies on that); after a successful exec this goroutine is gone and the new
	// image inherits it.
	go func() { _ = cmd.Wait() }()
	return nil
}

// HealthURL is the local Hub health endpoint for the configured listen address.
func HealthURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		port = "18660"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/api/v1/health"
}
