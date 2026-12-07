package nodegraph

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/domainkit/clock"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

// Type aliases for Signal and Commit contract types (zero app-exported-record overhead).
type (
	SignalID        = nodegraphwire.SignalID
	SignalKind      = nodegraphwire.SignalKind
	SignalState     = nodegraphwire.SignalState
	IdempotencyKey  = nodegraphwire.IdempotencyKey
	CorrelationID   = nodegraphwire.CorrelationID
	LeaseOwner      = nodegraphwire.LeaseOwner
	CommitID        = nodegraphwire.CommitID
	ClaimGeneration = nodegraphwire.ClaimGeneration
	Epoch           = nodegraphwire.Epoch
	GrantHop        = nodegraphwire.GrantHop
	Authority       = nodegraphwire.Authority
	Signal          = nodegraphwire.Signal
	Claim           = nodegraphwire.Claim
	Delivery        = nodegraphwire.Delivery
	SignalFilter    = nodegraphwire.SignalFilter
	NodeCheck       = nodegraphwire.NodeCheck
	EdgeCheck       = nodegraphwire.EdgeCheck
	CommitRequest   = nodegraphwire.CommitRequest
	CommitReceipt   = nodegraphwire.CommitReceipt
)

// Sentinel errors returned by Kernel operations: the contract's (nodegraphwire/errors.go), so the stores behind a
// Kernel return the same values without linking this package.
var (
	ErrConflict        = nodegraphwire.ErrConflict
	ErrFenced          = nodegraphwire.ErrFenced
	ErrExpired         = nodegraphwire.ErrExpired
	ErrNotFound        = nodegraphwire.ErrNotFound
	ErrDuplicateSignal = nodegraphwire.ErrDuplicateSignal
	ErrInvalidClaim    = nodegraphwire.ErrInvalidClaim
	ErrUnsupported     = nodegraphwire.ErrUnsupported
	ErrInvalid         = nodegraphwire.ErrInvalid
)

// Committer executes atomic Node/Connection/Signal transitions with optimistic version and Epoch checks.
type Committer interface {
	Commit(ctx context.Context, req nodegraphwire.CommitRequest) (nodegraphwire.CommitReceipt, error)
}

// SignalQueue manages time-scheduled, idempotent, lease-protected Signal deliveries.
type SignalQueue interface {
	ClaimDue(ctx context.Context, kinds []nodegraphwire.SignalKind, owner nodegraphwire.LeaseOwner, limit int, leaseTTL time.Duration) ([]nodegraphwire.Delivery, error)
	RetryAfter(ctx context.Context, claim nodegraphwire.Claim, delay time.Duration, reason string) error
	Discard(ctx context.Context, claim nodegraphwire.Claim, state nodegraphwire.SignalState, reason string) error
	ListSignals(ctx context.Context, filter nodegraphwire.SignalFilter) ([]nodegraphwire.Signal, error)
}

// AuthorityVerifier checks an Authority delegation chain against live graph Connections, Expiry, and Epochs.
type AuthorityVerifier interface {
	Verify(ctx context.Context, auth nodegraphwire.Authority) (nodegraphwire.Decision, error)
}

// ClockProvider exposes the authoritative monotonic/injectable Clock used by the graph kernel.
type ClockProvider interface {
	Clock() clock.Clock
}

// Kernel is the full Node + Connection + Signal + Commit + Clock L0 kernel interface.
type Kernel interface {
	Port
	Committer
	SignalQueue
	AuthorityVerifier
	ClockProvider
}

// AsKernel returns p as a full Kernel when supported.
func AsKernel(p Port) (Kernel, bool) {
	k, ok := p.(Kernel)
	return k, ok
}
