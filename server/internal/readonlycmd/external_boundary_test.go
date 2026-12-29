package readonlycmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

// TestExternalPathResolvesSymlinkDotDotAtLinkDestination pins the kernel's
// "resolve the link first, then apply .." semantics. Lexical filepath.Join
// cleaning would collapse escape_sub/.. against the workspace and miss the
// state directory the link points into.
func TestExternalPathResolvesSymlinkDotDotAtLinkDestination(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	sub := filepath.Join(root, "sub")
	state := filepath.Join(base, "state")
	stateSub := filepath.Join(state, "sub")
	for _, d := range []string{sub, stateSub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sub, "note.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "data.txt"), []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../state/sub", filepath.Join(root, "escape_sub")); err != nil {
		t.Fatal(err)
	}
	policy := scope{root: root, home: base, state: []string{state}}

	if !policy.externalPathTouchProtected("escape_sub/../data.txt", root) {
		t.Fatal("symlink/.. escape into state must be denied")
	}
	if policy.externalPathTouchProtected("sub/note.txt", root) {
		t.Fatal("ordinary workspace operand must be allowed")
	}
}

// TestExternalPathFailClosedOnUnresolvable pins dangling links and ".." through
// a missing component as denials instead of the previous fail-open allow.
func TestExternalPathFailClosedOnUnresolvable(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	state := filepath.Join(base, "state")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../state/future.txt", filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	policy := scope{root: root, state: []string{state}}

	for _, candidate := range []string{"dangling", "missing/../../etc/passwd"} {
		if !policy.externalPathTouchProtected(candidate, root) {
			t.Fatalf("unresolvable operand %q must be denied", candidate)
		}
	}
}

// TestExternalPathStrictWorkspaceBoundary mirrors policy.resolve's
// strictWorkspace containment check for external verdicts.
func TestExternalPathStrictWorkspaceBoundary(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "notes.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy := scope{root: root, strictWorkspace: true}

	if !policy.externalPathTouchProtected("../outside/notes.txt", root) {
		t.Fatal("strict workspace must deny an operand resolving outside root")
	}
	if policy.externalPathTouchProtected("notes.txt", root) {
		t.Fatal("missing leaf inside root must remain allowed")
	}
	// A missing absolute token can be an API endpoint ("/me"), not a file: the
	// existence-gated containment check must not treat it as a boundary escape.
	if policy.externalPathTouchProtected("/persona-external-pseudo-path/me", root) {
		t.Fatal("missing API-style absolute operand must not be treated as a file escape")
	}
}

// TestExternalPathScratchBoundary mirrors the scratch-state escape check for a
// symlink that is lexically inside root but physically outside it.
func TestExternalPathScratchBoundary(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	state := filepath.Join(base, "state")
	for _, d := range []string{root, outside, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "notes.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside", filepath.Join(root, "escape_out")); err != nil {
		t.Fatal(err)
	}
	policy := scope{
		root:         root,
		state:        []string{state},
		scratchState: state,
		logicalRoot:  root,
	}
	if !policy.externalPathTouchProtected("escape_out/notes.txt", root) {
		t.Fatal("scratch scope must deny a symlink resolving outside root")
	}
}

// TestExternalPathSpaceBoundary mirrors the cross-privacy-space isolation
// check using an identity-tracked sibling space.
func TestExternalPathSpaceBoundary(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	other := filepath.Join(base, "spaces", "other")
	for _, d := range []string{root, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	notes := filepath.Join(other, "notes.txt")
	if err := os.WriteFile(notes, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity.SetTrackDirs(base, map[string]string{other: "qa-other"})
	t.Cleanup(func() { identity.SetTrackDirs(base, nil) })

	policy := scope{root: root, space: "qa-mine"}
	if !policy.externalPathTouchProtected(notes, root) {
		t.Fatal("an operand in another privacy space must be denied")
	}
	policy.space = "qa-other"
	if policy.externalPathTouchProtected(notes, root) {
		t.Fatal("an operand in the matching space must remain allowed")
	}
}
