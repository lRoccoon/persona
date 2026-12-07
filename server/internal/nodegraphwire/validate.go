package nodegraphwire

import (
	"fmt"
	"strings"
)

// The checks every graph implementation runs before it stores a Node, Connection or Signal. They hold the grammar of
// the open vocabularies (ValidName) and nothing else: a kind, state, source or permission passes for
// being well formed, whether or not any component has named it before. Each failure wraps ErrInvalid. They
// are the contract's, not the kernel's, so a store checks what it writes without linking nodegraph (errors.go).

func checkNodeID(id NodeID, role string) error {
	if !id.Kind.Valid() {
		return fmt.Errorf("%w: %s kind %q", ErrInvalid, role, id.Kind)
	}
	if id.Entity == "" {
		return fmt.Errorf("%w: %s entity is required", ErrInvalid, role)
	}
	if strings.ContainsAny(string(id.Scope), ":|") {
		return fmt.Errorf("%w: %s scope %q contains reserved separator", ErrInvalid, role, id.Scope)
	}
	if strings.ContainsAny(string(id.Entity), ":|") {
		return fmt.Errorf("%w: %s entity %q contains reserved separator", ErrInvalid, role, id.Entity)
	}
	return nil
}

// CheckNode reports whether n can be stored: it has an ID of a well-formed kind with separator-free scope/entity, and
// its Kind and State are well formed or left empty for the implementation to fill.
func CheckNode(n Node) error {
	if n.ID.IsZero() {
		return fmt.Errorf("%w: node id is required", ErrInvalid)
	}
	if err := checkNodeID(n.ID, "node id"); err != nil {
		return err
	}
	if n.Kind != "" && n.Kind != n.ID.Kind {
		return fmt.Errorf("%w: node kind %q does not match id kind %q", ErrInvalid, n.Kind, n.ID.Kind)
	}
	if n.State != "" && !n.State.Valid() {
		return fmt.Errorf("%w: node state %q", ErrInvalid, n.State)
	}
	return nil
}

// CheckConnection reports whether c can be stored: it joins two valid Nodes, its own Kind and every
// permission it carries are well formed, and its Source is well formed or left empty.
func CheckConnection(c Connection) error {
	if c.Src.IsZero() || c.Dst.IsZero() || c.Kind == "" {
		return fmt.Errorf("%w: connection src, dst, and kind are required", ErrInvalid)
	}
	if err := checkNodeID(c.Src, "connection src"); err != nil {
		return err
	}
	if err := checkNodeID(c.Dst, "connection dst"); err != nil {
		return err
	}
	if !c.Kind.Valid() {
		return fmt.Errorf("%w: connection kind %q", ErrInvalid, c.Kind)
	}
	if c.Source != "" && !c.Source.Valid() {
		return fmt.Errorf("%w: connection source %q", ErrInvalid, c.Source)
	}
	for _, p := range c.Perms {
		if !p.Valid() {
			return fmt.Errorf("%w: connection permission %q", ErrInvalid, p)
		}
	}
	return nil
}

// CheckSignal reports whether s can be enqueued: it has a well-formed Kind, a valid non-zero Dst, an
// idempotency key, and (when set) a valid Src.
func CheckSignal(s Signal) error {
	if s.Kind == "" || s.IdempotencyKey == "" {
		return fmt.Errorf("%w: signal kind and idempotency key are required", ErrInvalid)
	}
	if !s.Kind.Valid() {
		return fmt.Errorf("%w: signal kind %q", ErrInvalid, s.Kind)
	}
	if s.Dst.IsZero() {
		return fmt.Errorf("%w: signal dst is required", ErrInvalid)
	}
	if err := checkNodeID(s.Dst, "signal dst"); err != nil {
		return err
	}
	if !s.Src.IsZero() {
		if err := checkNodeID(s.Src, "signal src"); err != nil {
			return err
		}
	}
	if s.Epoch < 0 || s.Attempts < 0 || s.MaxAttempts < 0 {
		return fmt.Errorf("%w: signal epoch and attempt counts must be nonnegative", ErrInvalid)
	}
	return nil
}
