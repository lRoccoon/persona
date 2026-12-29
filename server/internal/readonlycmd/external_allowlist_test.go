package readonlycmd_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
	"pgregory.net/rapid"
)

// allowFixture is a node-local workspace with a sibling manager state dir,
// a sibling ordinary directory and a workspace symlink escaping to state.
type allowFixture struct {
	root   string
	sub    string
	shared string
	state  string
	home   string
}

func newAllowFixture(t *testing.T) allowFixture {
	t.Helper()
	base := t.TempDir()
	f := allowFixture{
		root:   filepath.Join(base, "workspace"),
		sub:    filepath.Join(base, "workspace", "sub"),
		shared: filepath.Join(base, "shared"),
		state:  filepath.Join(base, "state"),
		home:   filepath.Join(base, "home"),
	}
	for _, d := range []string{f.root, f.sub, f.shared, f.state, f.home, filepath.Join(f.state, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{
		filepath.Join(f.state, "data.txt"):        "state",
		filepath.Join(f.state, "sub", "data.txt"): "state-sub",
		filepath.Join(f.shared, "notes.txt"):      "ok",
		filepath.Join(f.sub, "note.txt"):          "ok",
	} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Links inside the workspace that escape into the state dir.
	if err := os.Symlink("../state", filepath.Join(f.root, "escape")); err != nil {
		t.Fatal(err)
	}
	// A link to a subdirectory: a trailing "/.." must be resolved relative to
	// the link destination by the kernel, not lexically against the workspace.
	if err := os.Symlink("../state/sub", filepath.Join(f.root, "escape_sub")); err != nil {
		t.Fatal(err)
	}
	// A dangling link cannot be physically resolved.
	if err := os.Symlink("../state/future.txt", filepath.Join(f.root, "dangling")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", f.home)
	return f
}

func allowClassifier(prefixes [][]string) readonlycmd.ExternalClassifier {
	rules := make([]proto.ReadOnlyCLIRule, 0, len(prefixes))
	for _, prefix := range prefixes {
		rules = append(rules, proto.ReadOnlyCLIRule{Prefix: prefix})
	}
	lookPath := func(name string) (string, error) { return name, nil }
	return func(cmd string, args []string, cwd string) (bool, bool) {
		return secgate.MatchDispatchReadonlyRules(rules, cmd, args, lookPath)
	}
}

func runAllow(t *testing.T, f allowFixture, prefixes [][]string, command string) readonlycmd.Verdict {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return readonlycmd.EvaluateForDispatch(raw, f.root, allowClassifier(prefixes), f.state)
}

func TestExternalPrefixResolvesRelativeTraversal(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}

	denied := []string{
		"demo-cli show ../state/data.txt",
		"demo-cli show ../state/nested/deep.txt",
		"demo-cli show escape/data.txt",
		"demo-cli show escape",
		// Symlink component followed by "..": the kernel resolves ".." against
		// the link target (state/sub -> state), so this reaches state/data.txt.
		"demo-cli show escape_sub/../data.txt",
		// Dangling link and ".." through a missing component are unresolvable.
		"demo-cli show dangling",
		"demo-cli show missing/../../etc/passwd",
		"demo-cli show --write",
		// An env wrapper names the executable inside its arguments; the
		// wrapper word and assignments are not path operands, but the real
		// command's operands still go through the protected-path screen.
		"env LANG=C demo-cli show ../state/data.txt",
	}
	absState, err := filepath.Abs(filepath.Join(f.state, "data.txt"))
	if err != nil {
		t.Fatal(err)
	}
	denied = append(denied, "demo-cli show "+absState)
	if rel, relErr := filepath.Rel(f.root, "/etc/passwd"); relErr == nil && runtime.GOOS != "windows" {
		denied = append(denied, "demo-cli show "+rel)
	}
	for _, command := range denied {
		t.Run("deny/"+command, func(t *testing.T) {
			v := runAllow(t, f, prefixes, command)
			if v.Allowed {
				t.Fatalf("external prefix allowed protected path command %q: %+v", command, v)
			}
		})
	}

	allowed := []string{
		"demo-cli show notes.txt",
		"demo-cli show sub/note.txt",
		"demo-cli show ../shared/notes.txt",
		"demo-cli show --format json",
		"demo-cli show -o json",
		"demo-cli show v1.0..v2.0",
		"demo-cli show --url=https://example.com/v1/items",
		"env LANG=C demo-cli show notes.txt",
	}
	for _, command := range allowed {
		t.Run("allow/"+command, func(t *testing.T) {
			v := runAllow(t, f, prefixes, command)
			if !v.Allowed {
				t.Fatalf("ordinary read-only external command denied %q: %+v", command, v)
			}
		})
	}
}

// TestRapidExternalPrefixEscapeInvariant composes an escape root with a leaf
// drawn from a bounded grammar. Every generated operand must be resolved by
// cwd and symlink expansion and denied; the generator only produces escaping
// operands so the invariant cannot be vacuous.
func TestRapidExternalPrefixEscapeInvariant(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	roots := []string{"../state", "escape"}
	leaves := []string{"data.txt", "nested/deep.txt", ""}
	rapid.Check(t, func(rt *rapid.T) {
		root := rapid.SampledFrom(roots).Draw(rt, "escape-root")
		leaf := rapid.SampledFrom(leaves).Draw(rt, "leaf")
		arg := root
		if leaf != "" {
			arg = root + "/" + leaf
		}
		v := runAllow(t, f, prefixes, "demo-cli show "+arg)
		if v.Allowed {
			rt.Fatalf("escaping operand %q was allowed: %+v", arg, v)
		}
	})
}

// TestRapidExternalPrefixSafeInvariant draws ordinary workspace and sibling
// read operands that are neither protected nor state; every one must stay
// allowed so the resolver does not turn into a blanket ".." ban.
func TestRapidExternalPrefixSafeInvariant(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	operands := []string{
		"notes.txt",
		"sub/note.txt",
		"../shared/notes.txt",
		"--format json",
		"-o json",
		"--output=json",
		"v1.0..v2.0",
	}
	rapid.Check(t, func(rt *rapid.T) {
		operand := rapid.SampledFrom(operands).Draw(rt, "operand")
		v := runAllow(t, f, prefixes, "demo-cli show "+operand)
		if !v.Allowed {
			rt.Fatalf("ordinary operand %q denied: %+v", operand, v)
		}
	})
}

// TestWorkspaceReadAtExternalPrefixEnforcesRoot mirrors the strict-workspace
// gate in policy.resolve for the card/read-proof entry point.
func TestWorkspaceReadAtExternalPrefixEnforcesRoot(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	ext := allowClassifier(prefixes)
	run := func(command string) bool {
		raw, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		return readonlycmd.WorkspaceReadAt(raw, f.root, f.root, ext)
	}
	if run("demo-cli show sub/note.txt") != true {
		t.Fatal("workspace operand must stay proven inside the root")
	}
	if run("demo-cli show ../shared/notes.txt") != false {
		t.Fatal("strict workspace must deny an external command resolving outside root")
	}
}
