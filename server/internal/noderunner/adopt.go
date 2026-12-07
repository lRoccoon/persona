package noderunner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
)

// A node process that replaces another (an in-place exec for an update, a supervisor restart, a restart after a crash)
// takes over the runners the earlier one handed over instead of stopping them: the runner never noticed the controller
// change, its CLI kept running and its output kept landing in its journal. The new controller dials with the last
// sequence the earlier one applied and gets every later event replayed (host.serve).

// ErrRunnerReplaced is returned when the runner at conv's names is not the one the caller expects: another process
// (a newer launch, a reused pid) answers there, or none does.
var ErrRunnerReplaced = errors.New("runner is not the expected process")

// Locate reads conv's metadata and says whether the exact runner process pid/start still runs there and answers on
// its socket. It never dials the control socket, so the runner's current controller (if any) is left alone.
func Locate(ctx context.Context, dataDir, conv string, pid int, start string) (runnerproto.Metadata, error) {
	socket, metaPath, err := paths(dataDir, conv)
	if err != nil {
		return runnerproto.Metadata{}, err
	}
	m, err := ReadMetadata(metaPath)
	if err != nil {
		return m, err
	}
	if m.Conv != conv || m.Socket != socket || m.PID != pid || !(osproc.ProcIdentity{Start: m.StartTime}).Matches(osproc.ProcIdentity{Start: start}) || !(osproc.ProcIdentity{Start: start}).StillIs(pid) {
		return m, ErrRunnerReplaced
	}
	if !answered(ctx, socket) {
		return m, ErrRunnerReplaced
	}
	return m, nil
}

// Adopt re-dials the exact runner pid/start hosting conv and resumes its output after last, the sequence the caller's
// predecessor applied. The runner replays strictly greater sequences; a cursor older than its retention fails with the
// host's replay-gap error, and nothing is adopted.
func Adopt(ctx context.Context, dataDir, conv string, pid int, start string, last uint64) (*Client, runnerproto.Metadata, error) {
	m, err := Locate(ctx, dataDir, conv, pid, start)
	if err != nil {
		return nil, m, err
	}
	c, err := Dial(ctx, m, last)
	return c, m, err
}

// GatePath is the gate socket a node serves for conv's runner (the runner's forwarder dials it, retrying the dial only).
func GatePath(dataDir, conv string) (string, error) {
	socket, _, err := paths(dataDir, conv)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(socket), conv+".gate"), nil
}

// ReleaseGate removes conv's gate socket name once nobody accepts on it, so a new node can listen there again. A live
// listener is left alone with ErrEndpointInUse.
func ReleaseGate(ctx context.Context, dataDir, conv string) error {
	path, err := GatePath(dataDir, conv)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return removeUnanswered(ctx, path)
}

// Settle is Prepared.Wait for a runner this process adopted instead of launching: its control stream ended, so a CLI
// still running would become a second writer after a resume. It stops that CLI, gives the runner up to ten seconds to
// end, and then removes only this runner's own names once its exact identity is gone.
func Settle(m runnerproto.Metadata) {
	if m.ChildPID > 1 && m.ChildStartTime != "" && (osproc.ProcIdentity{Start: m.ChildStartTime}).StillIs(m.ChildPID) {
		_ = osproc.StopSession(m.ChildPID, true)
	}
	if m.PID < 2 || !waitGone(context.Background(), osproc.ProcIdentity{Start: m.StartTime}, m.PID, 10*time.Second) {
		return
	}
	// Every name of the conversation shares the socket's directory (the conventional run/runners root or the
	// deterministic short mirror for an over-long data directory). Verify the metadata still names this exact
	// runner before removing anything.
	root := filepath.Dir(m.Socket)
	meta := filepath.Join(root, m.Conv+".json")
	current, err := ReadMetadata(meta)
	if err != nil || current.PID != m.PID || current.StartTime != m.StartTime {
		return
	}
	_ = os.Remove(m.Socket)
	_ = os.Remove(meta)
	_ = os.RemoveAll(filepath.Join(root, m.Conv+".events"))
	_ = os.Remove(filepath.Join(root, m.Conv+".ended"))
	_ = os.Remove(filepath.Join(root, m.Conv+".gate"))
	_ = os.Remove(m.Socket + ".boot")
}
