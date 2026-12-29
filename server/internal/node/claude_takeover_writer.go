package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/osproc"
)

const canStopClaudeWriter = runtime.GOOS == "linux" || runtime.GOOS == "darwin"

type claudeTakeoverWriter = claude.TakeoverWriter
type takeoverWriterPort struct{}

func (takeoverWriterPort) StopSupported() bool                    { return canStopClaudeWriter }
func (takeoverWriterPort) Alive(pid int) bool                     { return osproc.Alive(pid) }
func (takeoverWriterPort) AliveMine(pid int) bool                 { return osproc.AliveMine(pid) }
func (takeoverWriterPort) StartMark(pid int) string               { return procStartMark(pid) }
func (takeoverWriterPort) ProcGone(pid int, start string) bool    { return procGone(pid, start) }
func (takeoverWriterPort) FileStart(procStart string) string      { return claudeFileStart(procStart) }
func (takeoverWriterPort) ProcessArgv(pid int) ([]string, error)  { return processArgv(pid) }
func (takeoverWriterPort) IsClaudeCmd(argv []string) bool         { return isClaudeCmd(argv) }
func (takeoverWriterPort) SameProcess(pid int, start string) bool { return sameProcess(pid, start) }
func (takeoverWriterPort) Sleep(ctx context.Context, d time.Duration) bool {
	return sleepCtx(ctx, d)
}

func (takeoverWriterPort) ReadProcess(path string) (claude.TakeoverProcess, error) {
	c, err := readClaudeTakeoverProcess(path)
	if err != nil {
		return claude.TakeoverProcess{}, err
	}
	return claude.NewTakeoverProcess(c.SessionID, c.Entrypoint, c.Spare, c.ParkedJobID,
		c.Kind, c.ProcStart, c.StartedAt), nil
}

// claudeWriterIn reads the selected profile's registry afresh through the sink
// scan. A duplicate writer is the node's fork_only refusal.
func claudeWriterIn(id, profile string) (claudeTakeoverWriter, error) {
	writer, err := claude.ScanTakeoverWriters(id, profile, takeoverWriterPort{})
	if errors.Is(err, claude.ErrTakeoverForkOnly) {
		return writer, claudeTakeoverRefusal("fork_only")
	}
	return writer, err
}

func readClaudeTakeoverProcess(path string) (claudeProc, error) {
	var c claudeProc
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, claudeFileMaxBytes)).Decode(&c)
	return c, err
}

func canStopClaudeTakeoverWriter(w claudeTakeoverWriter) bool { return w.CanStop(takeoverWriterPort{}) }
func goneClaudeTakeoverWriter(w claudeTakeoverWriter) bool    { return w.Gone(takeoverWriterPort{}) }

// fillClaudeTakeoverResume carries the approved writer's launch model/mode into
// the resume plan, matching the first-non-empty composition.
func fillClaudeTakeoverResume(w claudeTakeoverWriter, r *resumed) {
	if model, mode, ok := w.ResumeOverrides(takeoverWriterPort{}); ok {
		r.execution.Model = firstNonEmpty(r.execution.Model, model)
		r.mode = firstNonEmpty(r.mode, mode)
	}
}

func mapClaudeStopErr(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, claude.ErrOutsideCloseNotInTerminal):
		return failure("close_not_in_terminal", i18n.T(i18n.From(ctx), "rpc-errors.close_not_in_terminal"), nil)
	case errors.Is(err, claude.ErrTakeoverForkOnly):
		return claudeTakeoverRefusal("fork_only")
	case errors.Is(err, claude.ErrTakeoverChanged):
		return claudeTakeoverRefusal("changed")
	default:
		return err
	}
}

func stopClaudeTakeoverWriter(w claudeTakeoverWriter, ctx context.Context, id, profile string) error {
	return mapClaudeStopErr(ctx, w.Stop(ctx, id, profile, takeoverWriterPort{}, takeoverExitWait))
}

func (n *Node) closeOutsideClaudeCLI(ctx context.Context, id string) (bool, error) {
	var found claudeProc
	outside := func(sid string) (claude.BgProc, bool) {
		c, ok := n.outsideClaude(sid)
		found = c
		return claudeEvidence(c), ok
	}
	source := func(claude.BgProc) string { return n.outsideSource(found) }
	handled, err := claude.CloseOutsideCLI(ctx, id, outside, source, takeoverWriterPort{}, takeoverExitWait,
		func(sid string) bool { _, ok := n.agent(sid); return ok },
		func(sid string) (pids []int) {
			for _, c := range n.liveClaudes() {
				if c.SessionID == sid {
					pids = append(pids, c.pid)
				}
			}
			return pids
		})
	if handled && err == nil {
		n.readonlyReports.Make().RevokeSession(id)
	}
	return handled, mapClaudeStopErr(ctx, err)
}
