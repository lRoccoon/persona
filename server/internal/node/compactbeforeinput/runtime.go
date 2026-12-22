package compactbeforeinput

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RuntimeSettlement tracks one prompt. The runtime registry serializes
// observations and notifications. Await runs outside the registry lock.
type RuntimeSettlement struct {
	generation      string
	revision        int64
	turnError       string
	silent, sawWork bool
	settled         chan error
}

func NewRuntimeSettlement(row proto.Session, silent bool, generation string) *RuntimeSettlement {
	return &RuntimeSettlement{generation: generation, revision: row.Rev, turnError: row.TurnError, silent: silent, settled: make(chan error, 1)}
}

// Notify accepts a companion's final result. A tagged prompt needs positive
// proof even when the companion saw no error.
func (s *RuntimeSettlement) Notify(generation, failure string, checkpoint bool) bool {
	if s.generation != generation {
		return false
	}
	if generation != "" && failure == "" && !checkpoint {
		failure = "the compact prompt ended without a new checkpoint"
	}
	s.Settle(failure, "")
	return true
}

// Settle records the first terminal result with its original classification.
func (s *RuntimeSettlement) Settle(message, kind string) {
	var failure error
	if message != "" {
		failure = &rpc.Error{Code: kind, Message: message}
	}
	select {
	case s.settled <- failure:
	default:
	}
}

// Observe supports untagged prompts. A revision change alone cannot prove
// a checkpoint on a tagged send.
func (s *RuntimeSettlement) Observe(row proto.Session) {
	if s.generation != "" {
		return
	}
	switch row.Status {
	case proto.StatusWorking, proto.StatusBlocked:
		s.sawWork = true
	case proto.StatusIdle, proto.StatusDone:
		if s.silent && row.Compaction.Running() {
			return
		}
		if s.sawWork || row.Rev != s.revision || row.TurnError != s.turnError {
			s.Settle(row.TurnError, row.TurnErrorKind)
		}
	}
}

func (s *RuntimeSettlement) Await(disconnected <-chan struct{}, timeout time.Duration, lang i18n.Lang) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case failure := <-s.settled:
		return failure
	case <-disconnected:
		return errors.New(i18n.T(lang, "rpc-errors.unreachable"))
	case <-timer.C:
		return errors.New(i18n.T(lang, "rpc-errors.timeout"))
	}
}

// WaitInput keeps the slot until the prompt is finished, even after the
// caller has left. Only ordinary idle maintenance admits input at a checkpoint.
func WaitInput(ctx context.Context, done, checkpoint <-chan struct{}, finish func() error) error {
	select {
	case <-done:
		return finish()
	case <-checkpoint:
	case <-ctx.Done():
	}
	go func() { <-done; finish() }()
	return ctx.Err()
}
