// Package catalogsupport runs a CLI for its model list and reads what it prints. Which CLI, which command and what the
// rows mean are each family's own source.
//
//persona:layer library
package catalogsupport

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Framed runs a one-shot catalog command that prints 0x1e (Record Separator) first, isolating the CLI's output from
// ~/.zshrc banners. A non-zero exit is summarized by detail.
func Framed(ctx context.Context, name string, cmd *exec.Cmd, detail func(...string) string) ([]byte, error) {
	var stderr osproc.TailBuffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s models: %w", name, ctx.Err())
	}
	if err != nil {
		_, afterMarker, hasMarker := bytes.Cut(out, []byte{0x1e})
		if !hasMarker {
			afterMarker = out
		}
		if text := detail(stderr.String(), string(afterMarker)); text != "" {
			return nil, fmt.Errorf("%s models failed: %w (%s)", name, err, text)
		}
		return nil, fmt.Errorf("%s models failed: %w", name, err)
	}
	_, catalog, ok := bytes.Cut(out, []byte{0x1e})
	if !ok {
		return nil, fmt.Errorf("%s model catalog: missing catalog marker", name)
	}
	return catalog, nil
}

// dialogError is a failed Dialog run carrying its raw stderr and exit code (when the process exited on its own
// before cancellation), so callers can recognize structured failures such as a missing CLI binary.
type dialogError struct {
	err      error
	stderr   string
	exitCode int
}

func (e *dialogError) Error() string { return e.err.Error() }
func (e *dialogError) Unwrap() error { return e.err }

// DialogFailure extracts the raw stderr and exit code from a Dialog error, if present.
func DialogFailure(err error) (stderr string, exitCode int, ok bool) {
	var de *dialogError
	if !errors.As(err, &de) {
		return "", 0, false
	}
	return de.stderr, de.exitCode, true
}

// Dialog starts a CLI that is asked for its models over stdin and stdout, and stops it once ask has its answer: the
// CLI would sit waiting for a message.
func Dialog(ctx context.Context, name string, cmd *exec.Cmd, detail func(...string) string,
	ask func(io.Writer, io.Reader) ([]proto.AgentModel, error)) ([]proto.AgentModel, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr osproc.TailBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	waited := false
	finish := func() error {
		if waited {
			return nil
		}
		waited = true
		_ = cmd.Cancel() // the whole group
		return cmd.Wait()
	}
	defer func() { _ = finish() }()
	type result struct {
		models []proto.AgentModel
		err    error
	}
	done := make(chan result, 1)
	go func() {
		models, err := ask(stdin, stdout)
		done <- result{models, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			exitCode := 0
			if errors.Is(r.err, io.ErrUnexpectedEOF) || errors.Is(r.err, io.EOF) {
				// Process closed stdout without answering: collect its exit status and flush stderr before reading it.
				_ = stdin.Close()
				waited = true
				if waitErr := cmd.Wait(); waitErr != nil {
					var ee *exec.ExitError
					if errors.As(waitErr, &ee) {
						exitCode = ee.ExitCode()
					}
				}
			}
			rawStderr := stderr.String()
			var base error
			if text := detail(rawStderr); text != "" {
				base = fmt.Errorf("%s 没有给出模型列表：%w（%s）", name, r.err, text)
			} else {
				base = fmt.Errorf("%s 没有给出模型列表：%w", name, r.err)
			}
			return nil, &dialogError{err: base, stderr: rawStderr, exitCode: exitCode}
		}
		return r.models, nil
	case <-ctx.Done():
		return nil, agentexec.ErrCatalogSilent
	}
}

// WithModelCheck lists while passes asks whether the launcher takes a model at all. One that does not keeps its list
// and is locked with the reason.
func WithModelCheck(passes func() error, list func() (proto.LauncherModels, error)) (proto.LauncherModels, error) {
	var locked error
	var wg sync.WaitGroup
	wg.Go(func() { locked = passes() })
	res, err := list()
	wg.Wait()
	if err != nil {
		return proto.LauncherModels{}, err
	}
	if locked != nil {
		res.Locked = locked.Error()
	}
	return res, nil
}

// JSONLines calls fn with each line of r that looks like a JSON object (an interactive zsh may print banners first)
// until fn says it is done.
func JSONLines(r io.Reader, fn func([]byte) (bool, error)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16<<20) // a gateway's whole catalogue arrives on one line
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) > 0 && line[0] != '{' && bytes.IndexByte(line, '{') > 0 {
			line = []byte(strings.TrimSpace(textfmt.StripTerminalEscapes(string(line))))
		}
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		if done, err := fn(line); done || err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// DefaultRow is the row of the model a configuration names (its id, else what an alias resolves to), else the row
// marked default; nil without either.
func DefaultRow(models []proto.AgentModel, model string) *proto.AgentModel {
	if model != "" {
		for i := range models {
			if models[i].ID == model {
				return &models[i]
			}
		}
		for i := range models {
			if models[i].Resolved == model {
				return &models[i]
			}
		}
	}
	for i := range models {
		if models[i].Default {
			return &models[i]
		}
	}
	return nil
}
