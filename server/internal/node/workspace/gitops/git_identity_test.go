package gitops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGitIdentitySourceReplacement(t *testing.T) {
	dir := t.TempDir()
	source, other := filepath.Join(dir, "source"), filepath.Join(dir, "other")
	for _, name := range []string{source, other} {
		if _, err := git(t.Context(), dir, "init", "-b", "main", name); err != nil {
			t.Fatal(err)
		}
	}
	read := func() proto.RepositoryIdentity {
		t.Helper()
		id, err := New(nil).GitIdentity(t.Context(), source)
		if err != nil || id.CommonDirFingerprint == "" {
			t.Fatalf("identity: %+v, %v", id, err)
		}
		return id
	}
	first := read()
	original := filepath.Join(dir, "original")
	if err := os.Rename(source, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, source); err != nil {
		t.Fatal(err)
	}
	replaced := read()
	if first.CommonDir != replaced.CommonDir || first.CommonDirFingerprint == replaced.CommonDirFingerprint {
		t.Fatalf("same-path replacement: %+v -> %+v", first, replaced)
	}
	if err := os.Rename(source, other); err != nil {
		t.Fatal(err)
	}
	link := func(target string) {
		t.Helper()
		if err := os.Symlink(target, source); err != nil {
			t.Fatal(err)
		}
	}
	link(original)
	before := read()
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	link(other)
	after := read()
	if before.Cwd == after.Cwd || before.CommonDirFingerprint != first.CommonDirFingerprint || after.CommonDirFingerprint != replaced.CommonDirFingerprint {
		t.Fatalf("retargeted link: %+v -> %+v", before, after)
	}
}

func TestGitIdentityLinkedRelativeOrigin(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	checkout := filepath.Join(dir, "worktrees", "topic")
	for _, args := range [][]string{
		{"init", "-b", "main", source},
		{"-C", source, "config", "remote.origin.url", "../upstream.git"},
		{"-C", source, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "initial"},
		{"-C", source, "worktree", "add", "-b", "topic", checkout},
	} {
		if _, err := git(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) proto.RepositoryIdentity {
		t.Helper()
		id, err := New(nil).GitIdentity(t.Context(), path)
		if err != nil || !id.CommonDirFingerprintSupported || id.CommonDirFingerprint == "" || id.Origin == "" {
			t.Fatalf("identity: %+v, %v", id, err)
		}
		return id
	}
	a, b := read(source), read(checkout)
	if a.Origin == b.Origin || a.CommonDir != b.CommonDir || a.CommonDirFingerprint != b.CommonDirFingerprint {
		t.Fatalf("linked identities: %+v, %+v", a, b)
	}
}
