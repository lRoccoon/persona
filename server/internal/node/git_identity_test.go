package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGitIdentityAcrossWorktreesAndClones(t *testing.T) {
	f := newPullFixture(t)
	tree := filepath.Join(t.TempDir(), "outside-checkout")
	runPullGit(t, f.local, "worktree", "add", "-b", "identity-worker", tree)
	clone := filepath.Join(t.TempDir(), "another-checkout")
	runPullGit(t, f.local, "clone", filepath.Join(filepath.Dir(f.local), "remote.git"), clone)
	read := func(cwd string) proto.RepositoryIdentity {
		t.Helper()
		params, _ := json.Marshal(map[string]any{"cwd": cwd, "identity_only": true})
		out, err := f.node.handle(context.Background(), "git.status", params)
		if err != nil {
			t.Fatal(err)
		}
		identity, ok := out.(proto.RepositoryIdentity)
		if !ok || identity.Version != 1 || !identity.PathResolved || !identity.IsRepo || identity.CommonDirFingerprint == "" {
			t.Fatalf("identity-only response: %#v", out)
		}
		return identity
	}
	main, worktree, otherClone := read(f.local), read(tree), read(clone)
	if main.CommonDirFingerprint != worktree.CommonDirFingerprint || main.CommonDir != worktree.CommonDir || main.Root == worktree.Root {
		t.Fatalf("worktree identity: %+v %+v", main, worktree)
	}
	if main.Origin == "" || main.Origin != otherClone.Origin || main.CommonDirFingerprint == otherClone.CommonDirFingerprint || main.CommonDir == otherClone.CommonDir {
		t.Fatalf("clone identity: %+v %+v", main, otherClone)
	}
	if main.Root != realPath(f.local) || worktree.Cwd != realPath(tree) {
		t.Fatalf("physical paths: %+v %+v", main, worktree)
	}
	if info, err := f.node.gitIdentity(context.Background(), t.TempDir()); err != nil || info.IsRepo || !info.NonRepoVerified || info.Version != 1 {
		t.Fatalf("plain directory: %+v %v", info, err)
	}
	if status := runPullGit(t, f.local, "status", "--porcelain"); status != "" {
		t.Fatal(status)
	}
}

func TestGitIdentityResolvesSymlinkBeforeParent(t *testing.T) {
	f, outside, broken := newPullFixture(t), t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "child"), filepath.Join(f.local, "escape")); err != nil {
		t.Fatal(err)
	}
	if identity, err := f.node.gitIdentity(t.Context(), f.local+"/escape/.."); err != nil || identity.Cwd != realPath(outside) || identity.IsRepo {
		t.Fatalf("link/.. identity: %+v %v", identity, err)
	}
	_ = os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: /nonexistent/worktrees/wt1\n"), 0600)
	for _, bad := range []string{filepath.Join(f.local, "missing"), broken} {
		if _, err := f.node.gitIdentity(t.Context(), bad); err == nil {
			t.Fatalf("path %q returned a usable identity instead of error", bad)
		}
	}
}
