package node

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// The gate's own reading of a command line: op as the program after assignments and wrappers, inside sh -c, in a
// command substitution, or via an absolute path; never as an argument.
func TestOpCalls(t *testing.T) {
	for _, c := range []struct {
		cmd       string
		wantCalls int
	}{
		{"op vault list", 1},
		{"/opt/homebrew/bin/op vault list", 1},
		{"sudo op vault list", 1},
		{"sudo -u me op vault list", 1},
		{"sudo -i op vault list", 1},
		{"env FOO=1 op vault list", 1},
		{"env -i op vault list", 1},
		{"env -S 'op vault list'", 1},
		{"env --split-string='op vault list'", 1},
		{"timeout 5 op vault list", 1},
		{"timeout -s KILL 5 op vault list", 1},
		{"nice -n 10 op vault list", 1},
		{"exec op vault list", 1},
		{"sh -c 'op vault list'", 1},
		{"bash -lc 'op read op://v/i/f'", 1},
		{"echo $(op read op://v/i/f)", 1},
		{"op vault list | head -3", 1},
		{"echo hi && op whoami", 1},
		{"op vault list; op whoami", 2},
		{"op; op vault list", 2},
		{"op| head -1", 1},
		{"op&", 1},
		{`"op" vault list`, 1},
		{`\op vault list`, 1},
		{"o'p' vault list", 1},
		{`\o\p vault list`, 1},
		{"echo $(o'p' vault list)", 1},
		{"echo $(sh -c 'echo $(op vault list)')", 1},
		{"if op vault list; then true; fi", 1},
		{"while op vault list; do true; done", 1},
		{"then op vault list", 1},
		{"do op vault list", 1},
		{"! op vault list", 1},
		{"if ! op vault list; then true; fi", 1},
		{"for x in one; do op vault list; done", 1},
		{"command -v op", 0},
		{"command -V op", 0},
		{"command op vault list", 1},
		{"echo op", 0},
		{"grep -r op .", 0},
		{"echo 'op vault list'", 0},
		{"openssl version", 0},
		{"ls -la", 0},
	} {
		calls, ok := opCalls(c.cmd)
		if !ok {
			t.Errorf("%q: could not be followed", c.cmd)
			continue
		}
		if len(calls) != c.wantCalls {
			t.Errorf("%q: %d op calls, want %d (%v)", c.cmd, len(calls), c.wantCalls, calls)
		}
	}
}

func TestOpBashVerdict(t *testing.T) {
	oldOS := opGateOS
	opGateOS = "darwin"
	t.Cleanup(func() { opGateOS = oldOS })
	t.Setenv(opServiceAccountEnv, "")

	denied := []string{
		"op vault list",
		"/opt/homebrew/bin/op vault list",
		"op",
		"op item get GitHub --fields password",
		"op read op://vault/item/field",
		"op run -- env",
		"sudo op vault list",
		"timeout 5 op vault list",
		"env FOO=1 op vault list",
		"sh -c 'op vault list'",
		"bash -lc 'op read op://v/i/f'",
		"echo $(op read op://v/i/f)",
		"op vault list | head -3",
		"op read op://v/i/f | ssh host cat",
		"(op vault list)",
		`bash -c "op vault list"`,
		"if op vault list; then true; fi",
		"! op vault list",
		"$'op' item list",
		`$"op" item list`,
		"(o'p' vault list)",
	}
	for _, cmd := range denied {
		if why := opBashVerdict(cmd); why == "" {
			t.Errorf("%q: allowed, want refused", cmd)
		} else if !strings.HasPrefix(why, "Refused:") {
			t.Errorf("%q: reason does not start with Refused: %q", cmd, why)
		}
	}

	allowed := []string{
		"op --version",
		"op -v",
		"op version",
		"op whoami",
		"op whoami --account my",
		"command -v op",
		"echo op",
		"grep -r op .",
		"echo 'op vault list'",
		"echo 'op",
		"openssl version",
		"ls -la",
		"",
		"echo 'x",
	}
	for _, cmd := range allowed {
		if why := opBashVerdict(cmd); why != "" {
			t.Errorf("%q: refused, want allowed: %q", cmd, why)
		}
	}
}

// The service-account token authorizes without the App, whether the hook's own environment has it or the command
// carries it inline.
func TestOpBashVerdictServiceAccount(t *testing.T) {
	oldOS := opGateOS
	opGateOS = "darwin"
	t.Cleanup(func() { opGateOS = oldOS })

	t.Setenv(opServiceAccountEnv, "")
	if why := opBashVerdict("OP_SERVICE_ACCOUNT_TOKEN=ops_abc op vault list"); why != "" {
		t.Errorf("an inline token: refused, want allowed: %q", why)
	}
	if why := opBashVerdict("env OP_SERVICE_ACCOUNT_TOKEN=ops_abc op vault list"); why != "" {
		t.Errorf("an env token: refused, want allowed: %q", why)
	}
	if why := opBashVerdict("env -i op --version"); why != "" {
		t.Errorf("env -i before an allowed op call: refused, want allowed: %q", why)
	}
	if why := opBashVerdict("OP_SERVICE_ACCOUNT_TOKEN= op vault list"); why == "" {
		t.Error("an empty inline token: allowed, want refused")
	}
	if why := opBashVerdict("OP_SERVICE_ACCOUNT_TOKEN=ops_abc op whoami; op vault list"); why == "" {
		t.Error("a token in the first segment: allowed the second segment, want refused")
	}

	t.Setenv(opServiceAccountEnv, "ops_abc")
	if why := opBashVerdict("op vault list"); why != "" {
		t.Errorf("a token in the environment: refused, want allowed: %q", why)
	}
}

func TestOpCallsKeepServiceAccountPerSegment(t *testing.T) {
	calls, ok := opCalls("OP_SERVICE_ACCOUNT_TOKEN=ops_abc op whoami; env -i op vault list")
	if !ok {
		t.Fatal("command could not be followed")
	}
	if len(calls) != 2 {
		t.Fatalf("%d op calls, want 2: %+v", len(calls), calls)
	}
	if !calls[0].serviceAccount || calls[1].serviceAccount {
		t.Fatalf("service-account state leaked across segments: %+v", calls)
	}
}

// The approval dialog is the Mac App's: elsewhere op never asks, so nothing is refused.
func TestOpBashVerdictOtherOS(t *testing.T) {
	oldOS := opGateOS
	opGateOS = "linux"
	t.Cleanup(func() { opGateOS = oldOS })
	t.Setenv(opServiceAccountEnv, "")
	if why := opBashVerdict("op vault list"); why != "" {
		t.Errorf("on Linux: refused, want allowed: %q", why)
	}
}

// An Agent's ordinary Bash request must reach the op gate; the cua-only early return used to drop it first.
func TestOpGateHookReachesAgentBash(t *testing.T) {
	oldOS := opGateOS
	opGateOS = "darwin"
	t.Cleanup(func() { opGateOS = oldOS })
	t.Setenv(opServiceAccountEnv, "")
	n := codexTestNode(t)
	withFakeHub(t, n)
	const agent = "33333333-3333-4333-8333-333333333333"
	for _, command := range []string{"op vault list", "o'p' vault list", `\o\p vault list`} {
		raw, err := json.Marshal(hookInput{
			HookEventName: "PreToolUse", SessionID: agent, ToolName: "Bash", ToolUseID: "toolu_op",
			ToolInput: json.RawMessage(`{"command":` + strconv.Quote(command) + `}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := n.handleHook(context.Background(), sockRequest{Input: raw, Attempt: "a1"})
		if err != nil {
			t.Fatal(err)
		}
		if out == nil {
			t.Fatalf("the Agent's %q op Bash request was dropped before the gate", command)
		}
		encoded, _ := json.Marshal(out)
		if !strings.Contains(string(encoded), `"permissionDecision":"deny"`) {
			t.Fatalf("%q: op Bash gate did not deny: %s", command, encoded)
		}
	}
}

func TestOpBashVerdictParsingHardening(t *testing.T) {
	oldOS := opGateOS
	opGateOS = "darwin"
	t.Cleanup(func() { opGateOS = oldOS })
	t.Setenv(opServiceAccountEnv, "")

	denied := []struct {
		name string
		cmd  string
	}{
		// 1. POSIX sh/bash/zsh -c flag variants and post-c options
		{"sh -cu combined flag", "sh -cu 'op vault list'"},
		{"bash -ce combined flag", "bash -ce 'op vault list'"},
		{"zsh -cf combined flag", "zsh -cf 'op vault list'"},
		{"sh -xcu combined flag", "sh -xcu 'op vault list'"},
		{"sh -c -- separator", "sh -c -- 'op vault list'"},
		{"sh -c - separator", "sh -c - 'op vault list'"},
		{"sh -c -u separate flag", "sh -c -u 'op vault list'"},
		{"sh -c -o errexit", "sh -c -o errexit 'op vault list'"},
		{"sh -co errexit", "sh -co errexit 'op vault list'"},
		{"sh -c +o errexit", "sh -c +o errexit 'op vault list'"},
		{"bash -c --norc", "bash -c --norc 'op vault list'"},
		{"bash -c --rcfile arg", "bash -c --rcfile /dev/null 'op vault list'"},
		{"bash -c --rcfile=arg", "bash -c --rcfile=/dev/null 'op vault list'"},
		{"sh -cu -- separator", "sh -cu -- 'op vault list'"},

		// 2. env -S attached and clustered forms
		{"env -S attached", "env -S'op vault list'"},
		{"env -iS clustered", "env -iS 'op vault list'"},
		{"env -iS attached", "env -iS'op vault list'"},
		{"env -vS clustered", "env -vS 'op vault list'"},
		{"env -S with assignment", "env -S 'FOO=1 op vault list'"},
		{"env -S split program and trailing args", "env -S 'op' vault list"},

		// 3. Inline OP_SERVICE_ACCOUNT_TOKEN cleared by env -i / -u / - / empty reassign
		{"env -i clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -i op vault list"},
		{"env --ignore-environment clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env --ignore-environment op vault list"},
		{"env bare dash clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env - op vault list"},
		{"env -u clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -u OP_SERVICE_ACCOUNT_TOKEN op vault list"},
		{"env -u attached clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -uOP_SERVICE_ACCOUNT_TOKEN op vault list"},
		{"env --unset= clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env --unset=OP_SERVICE_ACCOUNT_TOKEN op vault list"},
		{"env --unset separate clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env --unset OP_SERVICE_ACCOUNT_TOKEN op vault list"},
		{"env -vu clustered clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -vu OP_SERVICE_ACCOUNT_TOKEN op vault list"},
		{"env -iS clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -iS 'op vault list'"},
		{"env -S with -i clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -S '-i op vault list'"},
		{"env -S with -u clears inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -S '-u OP_SERVICE_ACCOUNT_TOKEN op vault list'"},
		{"env -S '-i' before trailing op", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -S '-i' op vault list"},
		{"empty inline reassign clears prior token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc OP_SERVICE_ACCOUNT_TOKEN= op vault list"},
		{"empty env reassign clears prior token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env OP_SERVICE_ACCOUNT_TOKEN= op vault list"},

		// 4. Unparseable-command fallback: heredoc apostrophe & backslash-newline continuations
		{"heredoc with apostrophe and escaped op", "sh <<EOF\n# don't\no\\p vault list\nEOF"},
		{"heredoc with apostrophe and quoted op", "sh <<'EOF'\n# don't\no'p' vault list\nEOF"},
		{"heredoc with unclosed quote and escaped op", "sh <<EOF\necho \"unclosed\no\\p vault list\nEOF"},
		{"subshell backslash-newline split op", "(o\\\np vault list)"},
		{"subshell backslash-newline quoted op", "(o\\\n'p' vault list)"},
		{"subshell with comment apostrophe and escaped op", "(\n# don't\no\\p vault list\n)"},
	}

	for _, tc := range denied {
		t.Run("deny/"+tc.name, func(t *testing.T) {
			if why := opBashVerdict(tc.cmd); why == "" {
				t.Fatalf("bypass cmd=%q was unexpectedly allowed", tc.cmd)
			} else if !strings.HasPrefix(why, "Refused:") {
				t.Fatalf("cmd=%q reason does not start with Refused: %q", tc.cmd, why)
			}
		})
	}

	allowed := []struct {
		name string
		cmd  string
	}{
		{"sh -cu allowed op --version", "sh -cu 'op --version'"},
		{"sh -c -- allowed op whoami", "sh -c -- 'op whoami'"},
		{"sh -c -o errexit allowed op --version", "sh -c -o errexit 'op --version'"},
		{"env -S attached allowed op --version", "env -S'op --version'"},
		{"env -iS allowed op whoami", "env -iS 'op whoami'"},
		{"env -i then reset service account token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -i OP_SERVICE_ACCOUNT_TOKEN=ops_new op vault list"},
		{"env -u unrelated var preserves token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -u OTHER_VAR op vault list"},
		{"env -S preserves inline token", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -S 'op vault list'"},
		{"env -i before allowed op --version", "OP_SERVICE_ACCOUNT_TOKEN=ops_abc env -i op --version"},
		{"sh script arg after filename is not -c", "sh script.sh -c 'op vault list'"},
		{"sh -o errexit script without -c", "sh -o errexit script.sh"},
		{"heredoc without op mention", "cat <<EOF\n# don't\nhello world\nEOF"},
		{"unclosed quote without heredoc", "echo 'op"},
	}

	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if why := opBashVerdict(tc.cmd); why != "" {
				t.Fatalf("benign cmd=%q was falsely refused: %q", tc.cmd, why)
			}
		})
	}
}
