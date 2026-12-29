//go:build !windows

package readonlycmd_test

import (
	"os"
	"path/filepath"
	"testing"
)

// TestExternalPrefixUnreadableDirectoryFailsClosed exercises the EACCES branch
// of physicalPath (a permission-denied component returns ok=false), which the
// guard must treat as a denial rather than a proven-safe operand.
func TestExternalPrefixUnreadableDirectoryFailsClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}
	f := newAllowFixture(t)
	locked := filepath.Join(f.root, "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	v := runAllow(t, f, [][]string{{"demo-cli", "show"}}, "demo-cli show locked/secret.txt")
	if v.Allowed {
		t.Fatalf("unreadable directory operand was allowed: %+v", v)
	}
}
