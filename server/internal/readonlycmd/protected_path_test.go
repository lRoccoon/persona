package readonlycmd

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestProtectedPathArgumentLiteralForms(t *testing.T) {
	denied := []string{
		"/etc/passwd",
		"/proc/self/environ",
		"/dev/null",
		"/root/.ssh/id_rsa",
		".ssh/config",
		".aws/credentials",
		".env",
		"id_rsa",
		"hub.json",
		".persona/hub.json",
		"file:///etc/passwd",
		"file:///proc/self/environ",
		"file://localhost/etc/passwd",
		"file://localhost/.ssh/id_rsa",
		"--file=file://localhost/etc/passwd",
		// A path attached to a later short option inside a getopt cluster.
		"-vf.ssh/keys",
		"-x.env",
		"--file=.aws/credentials",
		"--config=hub.json",
	}
	for _, arg := range denied {
		t.Run("deny/"+arg, func(t *testing.T) {
			if !HasProtectedPathArgument(arg) {
				t.Fatalf("HasProtectedPathArgument(%q) = false, want true", arg)
			}
		})
	}

	allowed := []string{
		"report.csv",
		"sub/notes.txt",
		"docs/README.md",
		"--format json",
		"--output=json",
		"-o json",
		"-owide",
		"--filter=ready",
	}
	for _, arg := range allowed {
		t.Run("allow/"+arg, func(t *testing.T) {
			if HasProtectedPathArgument(arg) {
				t.Fatalf("HasProtectedPathArgument(%q) = true, want false", arg)
			}
		})
	}
}

// TestRapidProtectedPathConstructedGrammar feeds independently constructed
// protected-path shapes (absolute system/credential paths, file URLs with empty
// or localhost hosts, and paths attached inside short-option clusters) and
// requires detection. The grammar is built from security categories rather than
// the implementation branches, so it is a counterexample invariant.
func TestRapidProtectedPathConstructedGrammar(t *testing.T) {
	systemPaths := []string{
		"/etc/passwd",
		"/proc/1/environ",
		"/dev/null",
		"/sys/kernel/debug",
		"/private/etc/passwd",
	}
	credentialPaths := []string{
		".ssh/config",
		".aws/credentials",
		".env",
		"id_rsa",
		".persona/hub.json",
		".lark-cli/profile",
	}
	hosts := []string{"", "localhost"}
	clusters := []string{"-f", "-vf", "-x", "-abc"}
	optionPrefixes := []string{"", "--file=", "--config=", "-f"}

	rapid.Check(t, func(rt *rapid.T) {
		category := rapid.IntRange(0, 3).Draw(rt, "category")
		var arg string
		switch category {
		case 0:
			p := rapid.SampledFrom(systemPaths).Draw(rt, "system-path")
			arg = rapid.SampledFrom(optionPrefixes).Draw(rt, "prefix") + p
		case 1:
			p := rapid.SampledFrom(credentialPaths).Draw(rt, "credential-path")
			arg = rapid.SampledFrom(optionPrefixes).Draw(rt, "prefix") + p
		case 2:
			host := rapid.SampledFrom(hosts).Draw(rt, "host")
			p := rapid.SampledFrom(append(append([]string{}, systemPaths...), credentialPaths...)).Draw(rt, "url-path")
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			arg = "file://" + host + p
		default:
			cluster := rapid.SampledFrom(clusters).Draw(rt, "cluster")
			p := rapid.SampledFrom(append(append([]string{}, credentialPaths...), systemPaths...)).Draw(rt, "attached-path")
			arg = cluster + p
		}
		if !HasProtectedPathArgument(arg) {
			rt.Fatalf("constructed protected operand %q was not detected", arg)
		}
	})
}

// TestRapidOrdinaryPathGrammar keeps the scanner from over-blocking ordinary
// workspace words, output formats and attached format values.
func TestRapidOrdinaryPathGrammar(t *testing.T) {
	segments := []string{"src", "docs", "app", "sub", "main.go", "README.md", "report.csv", "notes.txt"}
	flags := []string{"--format", "--filter", "--config", "-o", "--output"}
	values := []string{"json", "yaml", "table", "wide", "text", "ready"}
	rapid.Check(t, func(rt *rapid.T) {
		choice := rapid.IntRange(0, 2).Draw(rt, "shape")
		var arg string
		switch choice {
		case 0:
			arg = rapid.SampledFrom(segments).Draw(rt, "segment") + "/" + rapid.SampledFrom(segments).Draw(rt, "leaf")
		case 1:
			arg = rapid.SampledFrom(flags).Draw(rt, "flag") + " " + rapid.SampledFrom(values).Draw(rt, "value")
		default:
			arg = rapid.SampledFrom([]string{"-ojson", "-owide", "--format=json", "--output=table"}).Draw(rt, "attached")
		}
		if HasProtectedPathArgument(arg) {
			rt.Fatalf("ordinary operand %q was flagged protected", arg)
		}
	})
}
