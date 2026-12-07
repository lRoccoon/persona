//go:build !windows

package noderunner

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
)

// A conversation's CLI is run by a shell (`echo READY; claude …`), and a shell with job control (an interactive zsh or
// bash) starts it in a process group of its own. These tests run the same shape: bash with job control (set -m), its
// job in a group of its own holding the pipes the shell was given. A stop used to signal the shell's group alone and
// leave stdin open: the job lived on, the runner read its pipes forever and never reaped the shell, reported the end
// or exited, and the node kept the conversation running.

// jobShell starts a runner whose child is bash running job in the background with job control, and returns the job's
// pid, which the shell prints first, and its identity.
func jobShell(t *testing.T, job string) (*Client, <-chan error, int, osproc.ProcIdentity) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("bash: %v", err)
	}
	m, done, _ := startHostCommand(t, 0, []string{bash, "-c", "set -m; " + job + ` & echo "job $!"; wait`})
	c := dial(t, m, 0)
	e := next(t, c)
	pid, err := strconv.Atoi(strings.TrimPrefix(string(e.Data), "job "))
	if e.Type != runnerproto.EventOutput || err != nil {
		t.Fatalf("first output: %+v", e)
	}
	// Never left behind, whatever the test found.
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	if group, err := syscall.Getpgid(pid); err != nil || group != pid {
		t.Fatalf("the job is not in a process group of its own: group %d (%v)", group, err)
	}
	id := osproc.Identify(pid)
	if id.Start == "" {
		t.Fatalf("no identity for the job %d: its end could not be told", pid)
	}
	return c, done, pid, id
}

// awaitExit waits for the runner to report the child's end and exit, and for the job to be gone.
func awaitExit(t *testing.T, c *Client, done <-chan error, pid int, id osproc.ProcIdentity, after string) {
	t.Helper()
	for {
		_ = c.conn.SetReadDeadline(time.Now().Add(8 * time.Second))
		e, err := c.Next()
		if err != nil {
			t.Fatalf("no end reported after %s: the job still holds the shell's pipes (%v)", after, err)
		}
		if e.Type == runnerproto.EventExit {
			break
		}
	}
	waitExit(t, done)
	if !waitGone(context.Background(), id, pid, 2*time.Second) {
		t.Fatalf("the job outlived the runner after %s", after)
	}
}

// term closes the child's stdin: a job that ignores SIGTERM but reads its input ends on EOF, as a CLI does.
func TestTermEndsAShellJobWaitingForInput(t *testing.T) {
	c, done, pid, id := jobShell(t, `(trap "" TERM; exec cat)`)
	send(t, c, runnerproto.Request{Type: runnerproto.RequestSignal, Signal: "term"})
	awaitExit(t, c, done, pid, id, "term")
}

// term reaches every process group of the child's session: a job that reads nothing ends on SIGTERM.
func TestTermReachesAShellJobInAGroupOfItsOwn(t *testing.T) {
	c, done, pid, id := jobShell(t, `sleep 600`)
	send(t, c, runnerproto.Request{Type: runnerproto.RequestSignal, Signal: "term"})
	awaitExit(t, c, done, pid, id, "term")
}

// kill is the fallback: a job that reads nothing and ignores SIGTERM outlives term, and kill ends it.
func TestKillReachesAShellJobThatIgnoresTerm(t *testing.T) {
	c, done, pid, id := jobShell(t, `(trap "" TERM; exec sleep 600)`)
	send(t, c, runnerproto.Request{Type: runnerproto.RequestSignal, Signal: "term"})
	// The runner handles one connection's requests in order: once the heartbeat is answered, term has been handled.
	send(t, c, runnerproto.Request{Type: runnerproto.RequestHeartbeat})
	for e := next(t, c); e.Type != runnerproto.EventHeartbeat; e = next(t, c) {
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the job ignores SIGTERM and reads nothing, yet term ended it: %v", err)
	}
	send(t, c, runnerproto.Request{Type: runnerproto.RequestSignal, Signal: "kill"})
	awaitExit(t, c, done, pid, id, "kill")
}
