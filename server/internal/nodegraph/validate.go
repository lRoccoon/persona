package nodegraph

import "github.com/nwverse/persona/server/internal/nodegraphwire"

// The checks every graph implementation runs before it stores a Node, Connection or Signal live in the contract
// (nodegraphwire/validate.go), so a store checks what it writes without linking this package; these keep their names
// here. Each failure wraps ErrInvalid.

// CheckNode is nodegraphwire.CheckNode: n has an ID of a well-formed kind with separator-free scope/entity, and its
// Kind and State are well formed or left empty for the implementation to fill.
func CheckNode(n nodegraphwire.Node) error { return nodegraphwire.CheckNode(n) }

// CheckConnection is nodegraphwire.CheckConnection: c joins two valid Nodes, its own Kind and every permission it
// carries are well formed, and its Source is well formed or left empty.
func CheckConnection(c nodegraphwire.Connection) error { return nodegraphwire.CheckConnection(c) }

// CheckSignal is nodegraphwire.CheckSignal: s has a well-formed Kind, a valid non-zero Dst, an idempotency key, and
// (when set) a valid Src.
func CheckSignal(s nodegraphwire.Signal) error { return nodegraphwire.CheckSignal(s) }
