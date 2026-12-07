package nodegraphwire

import "errors"

// Sentinel errors a graph implementation returns (nodegraph.Kernel and the stores behind it). They live in the contract
// so a store can return them without linking the kernel: internal/db's NodeGraphStore is shared with the hub's program,
// which links no application package of the manager's (cmd/persona-hub). nodegraph re-exports each under the same name.
var (
	ErrConflict        = errors.New("nodegraph: optimistic concurrency conflict")
	ErrFenced          = errors.New("nodegraph: epoch fenced")
	ErrExpired         = errors.New("nodegraph: lease or grant expired")
	ErrNotFound        = errors.New("nodegraph: entity not found")
	ErrDuplicateSignal = errors.New("nodegraph: duplicate signal idempotency key")
	ErrInvalidClaim    = errors.New("nodegraph: invalid or stale signal claim")
	ErrUnsupported     = errors.New("nodegraph: operation unsupported")
	ErrInvalid         = errors.New("nodegraph: malformed node, connection or signal")
)
