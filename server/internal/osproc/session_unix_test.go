//go:build !windows

package osproc

import (
	"bufio"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// jobSession starts bash as a session leader running a background job with job control, which puts the job in a
// process group of its own, as an interactive shell does with the command it runs. It returns the shell and the job.
func jobSession(t *testing.T) (*exec.Cmd, int) {
	t.Helper()
	cmd := exec.Command("bash", "-c", `set -m; sleep 600 & echo "$!"; wait`)
	cmd.SysProcAttr = SessionGroupAttr()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	job, convErr := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || convErr != nil {
		t.Fatalf("job pid: %q %v %v", line, err, convErr)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-job, syscall.SIGKILL)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	if group, err := syscall.Getpgid(job); err != nil || group == cmd.Process.Pid {
		t.Fatalf("the job shares the shell's group (%d, %v)", group, err)
	}
	return cmd, job
}

// gone polls until pid is no more, or within has passed.
func gone(pid int, within time.Duration) bool {
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		select {
		case <-tick.C:
		case <-deadline.C:
			return false
		}
	}
	return true
}

// StopGroup reaches the shell's group only; StopSession reaches the job in its own group too, before the shell is
// reaped (its contract).
func TestStopSessionReachesAJobInAGroupOfItsOwn(t *testing.T) {
	shell, job := jobSession(t)
	if err := StopGroup(shell.Process.Pid, true); err != nil {
		t.Fatal(err)
	}
	if gone(job, 300*time.Millisecond) {
		t.Fatal("StopGroup reached the job: the case StopSession is for did not arise")
	}
	shell, job = jobSession(t)
	if err := StopSession(shell.Process.Pid, true); err != nil {
		t.Fatal(err)
	}
	_ = shell.Wait()
	if !gone(job, 2*time.Second) {
		t.Fatal("StopSession left the job running")
	}
}
