package readonlycmd

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/shellread"
)

// evaluateCDChain evaluates a flattened command line that contains a `cd`
// segment. It is only reached for node-local dispatch scopes (policy.local),
// where the filesystem can be inspected.
//
// The chain tracks two working directories, matching the shell:
//   - logicCwd is the lexical PWD a default `cd` (-L) reports. `..` is popped
//     lexically against this path, so a symlink component is NOT followed before
//     the pop.
//   - physCwd is the kernel/physical cwd used to resolve later relative paths.
//
// A `-P` cd resolves `..` physically. A default/-L cd is accepted only when its
// lexical-`..` landing and the physical-first landing are the same directory;
// a disagreement is the symlink-plus-`..` ambiguity and fails closed. Any
// control-flow shape that could give `cd` a different scope (pipes, '||',
// subshells, groups, negation) or any cd form that is not a single literal
// directory also fails closed.
func (policy scope) evaluateCDChain(segments [][]string, line, cwd string, external ExternalClassifier) (Verdict, bool) {
	if !shellread.SequentialChain(line) {
		return Verdict{Code: "deny_cd_chain", Subject: "cd"}, true
	}
	// Post-classification cd-failure guard (#34806). Static classification checks
	// the `cd` target before the shell runs. If a concurrent process revokes
	// directory search permission (or moves the target) in the classification-to-
	// execution window, `cd` fails at runtime. Within one '&&' list, bash aborts
	// the remainder of the chain so no suffix executes under the stale cwd.
	// Across a ';' or newline boundary, bash continues to the next top-level
	// statement in the original cwd, where relative paths can resolve to a
	// protected decoy. Refusing any `cd` in a non-final top-level statement also
	// covers conditional `cd` skips before ';' / newline while keeping '&&'
	// chains and a trailing `cd` in the final statement provable.
	groups, ok := shellread.SequentialChainGroups(line)
	if !ok {
		return Verdict{Code: "deny_cd_chain", Subject: "cd"}, true
	}
	if cdFollowedByStatement(groups) {
		return Verdict{Code: "deny_cd_chain", Subject: "cd"}, true
	}
	physCwd := cwd
	logicCwd := policy.logicalRoot
	if logicCwd == "" {
		logicCwd = cwd
	}
	for _, w := range segments {
		if w[0] == "cd" {
			// An external classifier owns gated tools, never the cd builtin in
			// practice; honor a handled denial, but still validate and propagate
			// the directory ourselves so cwd tracking cannot be bypassed.
			if external != nil {
				if handled, allowed := external(w[0], w[1:], physCwd); handled && !allowed {
					return Verdict{Code: "deny_gate_not_readonly", Subject: w[0]}, true
				}
			}
			nextPhys, nextLogic, verdict := policy.resolveCD(w, physCwd, logicCwd)
			if !verdict.Allowed {
				return verdict, true
			}
			physCwd = nextPhys
			logicCwd = nextLogic
			continue
		}
		if external != nil {
			if handled, allowed := external(w[0], w[1:], physCwd); handled {
				if !allowed {
					return Verdict{Code: "deny_gate_not_readonly", Subject: w[0]}, true
				}
				if policy.externalArgsTouchProtected(w, physCwd) {
					return Verdict{Code: "deny_protected_path", Subject: w[0]}, true
				}
				continue
			}
		}
		denied := false
		policy.denied = &denied
		if !policy.safeReadonlySegment(w, physCwd) {
			code := "deny_command_unproven"
			if denied {
				code = "deny_protected_path"
			}
			return Verdict{Code: code, Subject: w[0]}, true
		}
	}
	return Verdict{Allowed: true}, true
}

// resolveCD validates one literal cd and returns the next physical and logical
// working directories.
func (policy scope) resolveCD(w []string, physCwd, logicCwd string) (string, string, Verdict) {
	dir, physicalMode, ok := parseLiteralCD(w[1:])
	if !ok {
		// Bare `cd` (HOME), `cd -` (OLDPWD), extra arguments or unsupported
		// flags are not a single provable literal directory. Variable and
		// command-substitution forms already fail CheckedPipeline with
		// deny_shell_syntax before reaching this propagator.
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}

	// Physical-first interpretation (symlinks resolved before ".."). This is
	// also the path gate every other segment and `git -C` use.
	denied := false
	policy.denied = &denied
	if !policy.readPath(dir, physCwd, false) {
		code := "deny_command_unproven"
		if denied {
			code = "deny_protected_path"
		}
		return "", "", Verdict{Code: code, Subject: "cd"}
	}
	physFirst, ok := policy.resolve(dir, physCwd)
	if !ok {
		return "", "", Verdict{Code: "deny_protected_path", Subject: "cd"}
	}
	if policy.protectedAncestor(physFirst) {
		// Refuse to land on a home/state root or a filesystem root, mirroring
		// the `git -C` guard. Deeper ordinary subdirectories are unaffected.
		return "", "", Verdict{Code: "deny_protected_path", Subject: "cd"}
	}
	info, err := os.Stat(physFirst)
	if err != nil || !info.IsDir() {
		// A cd target that is missing or not a directory cannot be the effective
		// cwd; tolerating it would recreate the missing-relative-path confusion.
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	if !dirSearchable(physFirst) {
		// Deterministic runtime cd failure (no search permission). With a ';'
		// separator the next segment would run in the old cwd, so do not
		// propagate the target as if cd succeeded.
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}

	if physicalMode {
		// cd -P resolves ".." physically and sets PWD to the physical path.
		return physFirst, physFirst, Verdict{Allowed: true}
	}

	// cd -L / default: bash pops ".." lexically against the logical PWD.
	newLogic := lexicalJoin(logicCwd, dir)
	lexPhys, ok := physicalPath(newLogic)
	if !ok {
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	// Consistency guard: when the lexical-`..` landing and the physical-first
	// landing differ, a symlink was crossed by "..". The two models disagree
	// about the effective cwd; fail closed instead of guessing.
	if filepath.Clean(lexPhys) != filepath.Clean(physFirst) {
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	// Consistent: the kernel cwd is physFirst. Keep the lexical logical path so
	// a later ".." pops the symlink component the way bash -L does.
	return physFirst, newLogic, Verdict{Allowed: true}
}

// lexicalJoin joins an absolute logical base with a cd argument using lexical
// ".." handling. An absolute argument replaces the base.
func lexicalJoin(base, arg string) string {
	if filepath.IsAbs(arg) {
		return filepath.Clean(arg)
	}
	return filepath.Clean(filepath.Join(base, arg))
}

// cdFollowedByStatement reports whether any `cd` appears in a top-level
// statement that is followed by another ';' or newline statement. When `cd`
// fails at runtime (whether skipped by a failing left-hand '&&' command or
// rejected because target permissions changed after classification), a
// following ';' or newline statement still runs in the original cwd.
func cdFollowedByStatement(groups [][]string) bool {
	for gi, names := range groups {
		if gi >= len(groups)-1 {
			break
		}
		for _, name := range names {
			if name == "cd" {
				return true
			}
		}
	}
	return false
}

// parseLiteralCD accepts only a single literal cd directory with the supported
// -L/-P mode options. The words have already been proven literal (no
// expansion/glob) by CheckedPipeline.
//
// Bash parses cd options only before the first positional operand and lets the
// LAST of -L/-P win (including inside a clustered short option such as -PL).
// Anything else — unknown options (-e/-@), clustered unsupported flags, a lone
// `-` (OLDPWD), more than one operand, or no directory — is rejected so the
// caller fails closed. A `--` ends option parsing; following -L/-P tokens are
// literal directory names.
func parseLiteralCD(args []string) (dir string, physicalMode bool, ok bool) {
	physical := false
	optionsDone := false
	haveDir := false
	for _, a := range args {
		if !optionsDone && !haveDir {
			if a == "--" {
				optionsDone = true
				continue
			}
			// A lone "-" is OLDPWD, which is not statically provable.
			if a == "-" {
				return "", false, false
			}
			// A clustered short option such as "-PL"/"-LP": each rune is an
			// option, and the last L/P determines the mode. Any other rune makes
			// the cluster unsupported and we fail closed.
			if strings.HasPrefix(a, "-") && a != "-" {
				cluster := strings.TrimPrefix(a, "-")
				if cluster == "" {
					return "", false, false
				}
				for _, r := range cluster {
					switch r {
					case 'P':
						physical = true
					case 'L':
						physical = false
					default:
						return "", false, false
					}
				}
				continue
			}
		}
		// Positional operand. Bash stops option parsing at the first operand, so
		// any further token (including a trailing -L/-P) is a second argument.
		if haveDir {
			return "", false, false
		}
		dir = a
		haveDir = true
	}
	if !haveDir {
		return "", false, false // bare `cd` resolves to $HOME
	}
	return dir, physical, true
}
