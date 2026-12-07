package noderunner

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
)

// A runner outlives the node that launched it. When that node ends without stopping it (a crash, SIGKILL, the update
// recovery process stopping a version that never confirmed), nothing adopts the runner yet: its CLI waits for input
// nobody sends, and the controller never marked it idle, so the orphan hook never fires. Its rendezvous names stay
// taken, so every later launch for the conversation fails on them. A runner killed outright leaves the same names
// behind with no owner at all. Reclaim frees one conversation's names for a node that does not own them.

// reclaimStopWait bounds how long Reclaim waits for a live runner to stop by itself before killing it.
var reclaimStopWait = 8 * time.Second

// What Reclaim found for one conversation (plain strings: a runner adapter keeps no named primitives).
const (
	// ReclaimNone: nothing of the conversation was left.
	ReclaimNone = ""
	// ReclaimStale: only names whose owner had already ended were left; they were removed.
	ReclaimStale = "stale"
	// ReclaimStopped: a live runner was stopped and its names removed.
	ReclaimStopped = "stopped"
)

// ErrEndpointInUse is returned when a listener still answers on one of the conversation's names after any runner
// the metadata names was stopped: a launch in progress, or a runner that could not be stopped. Nothing is removed.
var ErrEndpointInUse = errors.New("runner endpoint still in use")

// Reclaim stops the runner left for conv under dataDir, if any, and removes the names it leaves: socket, metadata,
// spill directory, exit evidence, bootstrap rendezvous and gate socket. The caller must not own a runner for conv itself. Nothing is
// removed while a listener still answers on it, so the name of a live owner is never unlinked: a runner is stopped
// first (through runner_v1, then by its exact process identity), and a name is removed only once nobody accepts on it.
func Reclaim(ctx context.Context, dataDir, conv string) (string, error) {
	socket, metaPath, err := paths(dataDir, conv)
	if err != nil {
		return ReclaimNone, err
	}
	root := filepath.Dir(socket)
	events := filepath.Join(root, conv+".events")
	ended := filepath.Join(root, conv+".ended")
	names := []string{metaPath, events, ended, socket + ".boot", filepath.Join(root, conv+".gate"), socket}
	found := false
	for _, name := range names {
		if _, err := os.Lstat(name); err == nil {
			found = true
			break
		}
	}
	if !found {
		return ReclaimNone, nil
	}
	result := ReclaimStale
	if m, err := ReadMetadata(metaPath); err == nil && m.Conv == conv && m.Socket == socket {
		if (osproc.ProcIdentity{Start: m.StartTime}).StillIs(m.PID) {
			stopRunner(ctx, m)
			result = ReclaimStopped
		}
		// A runner gone without its cleanup may leave its CLI running in a group of its own.
		if child := (osproc.ProcIdentity{Start: m.ChildStartTime}); m.ChildPID > 1 && child.StillIs(m.ChildPID) {
			_ = osproc.StopSession(m.ChildPID, true)
		}
	}
	// Removal order keeps a new owner safe: a new runner binds the socket before it writes metadata or its spill
	// directory, and it can bind only once the socket name is gone, so the socket goes last.
	for _, side := range []string{socket + ".boot", filepath.Join(root, conv+".gate")} {
		if err := removeUnanswered(ctx, side); err != nil {
			return result, err
		}
	}
	if answered(ctx, socket) {
		return result, ErrEndpointInUse
	}
	if err := os.Remove(metaPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if err := os.RemoveAll(events); err != nil {
		return result, err
	}
	if err := os.Remove(ended); err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if err := removeUnanswered(ctx, socket); err != nil {
		return result, err
	}
	return result, nil
}

// ReclaimAll reclaims every conversation with names left under dataDir. Only a node that owns no runner may call it:
// a resident node before it serves anything. It returns the conversations it stopped or cleaned, and the first error.
func ReclaimAll(ctx context.Context, dataDir string) (map[string]string, error) {
	return ReclaimAllExcept(ctx, dataDir, nil)
}

// ReclaimAllExcept is ReclaimAll leaving the conversations in keep alone: the runners a starting node is about to
// adopt (adopt.go). Only the starting node, which owns no other runner yet, may call it.
func ReclaimAllExcept(ctx context.Context, dataDir string, keep map[string]bool) (map[string]string, error) {
	convs := map[string]bool{}
	for _, root := range runnerRoots(dataDir) {
		entries, err := os.ReadDir(root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			name := e.Name()
			for _, suffix := range []string{".sock.boot", ".sock", ".json", ".events", ".ended", ".gate"} {
				if conv, ok := strings.CutSuffix(name, suffix); ok {
					if validID.MatchString(conv) && !keep[conv] {
						convs[conv] = true
					}
					break
				}
			}
		}
	}
	// In parallel: each live runner may take reclaimStopWait to stop, and a resident node waits for all of them.
	type found struct {
		conv string
		r    string
		err  error
	}
	results := make(chan found, len(convs))
	for conv := range convs {
		go func() {
			r, err := Reclaim(ctx, dataDir, conv)
			results <- found{conv, r, err}
		}()
	}
	out := map[string]string{}
	var first error
	for range convs {
		f := <-results
		if f.r != ReclaimNone {
			out[f.conv] = f.r
		}
		if f.err != nil && first == nil {
			first = f.err
		}
	}
	return out, first
}

// stopRunner asks a live runner to stop through its own control protocol, so it ends its CLI and removes its names,
// and kills it by its exact identity when it does not stop in time.
func stopRunner(ctx context.Context, m runnerproto.Metadata) {
	identity := osproc.ProcIdentity{Start: m.StartTime}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	c, err := Dial(dctx, m, 0)
	cancel()
	if err == nil {
		// "close" stops a runner that keeps a cache proxy (requestStop: stdin, SIGTERM, SIGKILL after 5 s); the
		// signal ends the CLI of one without, after which the runner exits by itself. Follow with a heartbeat and
		// drain until it answers (or exits) so closing the socket never races ahead of the runner's request reader.
		_ = c.Send(runnerproto.Request{Type: runnerproto.RequestCache, Data: []byte(`{"action":"close"}`)})
		_ = c.Send(runnerproto.Request{Type: runnerproto.RequestSignal, Signal: "term"})
		if c.Send(runnerproto.Request{Type: runnerproto.RequestHeartbeat}) == nil {
			ackWait := min(reclaimStopWait, 2*time.Second)
			_ = c.conn.SetReadDeadline(time.Now().Add(ackWait))
			for {
				ev, err := c.Next()
				if err != nil || ev.Type == runnerproto.EventHeartbeat || ev.Type == runnerproto.EventExit {
					break
				}
			}
		}
		_ = c.Close()
	}
	if waitGone(ctx, identity, m.PID, reclaimStopWait) {
		waitUnanswered(ctx, m.Socket, time.Second)
		return
	}
	if m.ChildPID > 1 && (osproc.ProcIdentity{Start: m.ChildStartTime}).StillIs(m.ChildPID) {
		_ = osproc.StopSession(m.ChildPID, true)
	}
	_ = identity.KillIfStill(m.PID)
	if waitGone(ctx, identity, m.PID, time.Second) {
		waitUnanswered(ctx, m.Socket, time.Second)
	}
}

// waitUnanswered waits briefly after a runner exits for the kernel to finish releasing its listening Unix socket fd
// (on Linux a multi-threaded process's thread leader can report zombie before sibling threads finish exit_files).
func waitUnanswered(ctx context.Context, path string, within time.Duration) {
	if !answered(ctx, path) {
		return
	}
	timer := time.NewTimer(within)
	defer timer.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for answered(ctx, path) {
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		}
	}
}

// waitGone waits up to within for the exact process instance to end and says whether it has.
func waitGone(ctx context.Context, identity osproc.ProcIdentity, pid int, within time.Duration) bool {
	timer := time.NewTimer(within)
	defer timer.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for identity.StillIs(pid) {
		select {
		case <-tick.C:
		case <-ctx.Done():
			return !identity.StillIs(pid)
		case <-timer.C:
			return !identity.StillIs(pid)
		}
	}
	return true
}

// answered says whether a listener accepts on the Unix socket path.
func answered(ctx context.Context, path string) bool {
	if _, err := os.Lstat(path); err != nil {
		return false
	}
	dctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(dctx, "unix", path)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// removeUnanswered removes a socket name nobody accepts on any more.
func removeUnanswered(ctx context.Context, path string) error {
	if answered(ctx, path) {
		return ErrEndpointInUse
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
