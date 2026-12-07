package node

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

const (
	inboxReadOnlyMaxBytes = 8192
	inboxReadOnlyMaxCmds  = 16
)

var (
	inboxBareCmdRe      = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	inboxHelpSubcmdRe   = lazyre.New(`^[A-Za-z0-9+][A-Za-z0-9_+-]{0,63}$`)
	inboxJqEnvBuiltinRe = lazyre.New(`(^|[^.\w])env\b|\$ENV\b|(^|[^.\w])(import|include)\s+"`)
	inboxNumericFlagRe  = lazyre.New(`^[-+][0-9]+$`)
	inboxCountArgRe     = lazyre.New(`^[+-]?[0-9]+[bBkKmMgGtTpPeEzZyY]*$`)
	inboxGitShortNumRe  = lazyre.New(`^-[0-9]+$`)
	inboxPlainDigitsRe  = lazyre.New(`^[0-9]+$`)
	inboxGitSimPctRe    = lazyre.New(`^[0-9]+%?$`)
	inboxFindOptLevelRe = lazyre.New(`^-O[0-3]$`)
	inboxDiffCtxShortRe = lazyre.New(`^-[UC][0-9]+$`)
)

// inboxLocalReadOnlyBash proves that a Bash command run by an origin:inbox default-mode session is strictly
// local and read-only through four fail-closed layers:
//   - Layer 0: size, truncation, gate verdict, and read-only gate-call preconditions
//   - Layer 1: strict mvdan.cc/sh/v3/syntax Bash AST allowlist (no expansions, substitutions, subshells, assignments, or file writes)
//   - Layer 2: strict command, subcommand, and flag allowlist (help/version, audited local read-only commands, allowed read-only gate calls)
//   - Layer 3: per-operand and implicit-directory credential and sensitive-path checks (original + symlink-resolved paths)
//
// Any command that cannot be statically proven safe returns false and falls back to the ordinary permission card
// without restoring whole-tool Bash Always grants (#15267).
func (n *Node) inboxLocalReadOnlyBash(command, cwd, launchCwd string, cfg proto.AssistantLark, v larkVerdict) bool {
	// Layer 0: preconditions.
	if len(command) == 0 || len(command) > inboxReadOnlyMaxBytes || truncatedCommandNoteRe.MatchString(command) {
		return false
	}
	if v.deny != "" || v.cliWrite || len(v.unread) > 0 || v.unparsed || v.dynamic || v.unsure {
		return false
	}
	for _, c := range v.calls {
		if !larkCallRead(cfg.Gates, c) || larkDecision(cfg, c) != "allow" || !larkCallCanBypass(cfg.Gates, c) || c.isCLIResourceDownload() {
			return false
		}
		if c.fileBody || c.queryUnknown || c.dataInQuery {
			return false
		}
	}

	// Layer 1: strict Bash AST structure allowlist.
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil || len(tree.Stmts) == 0 {
		return false
	}
	astSafe := true
	var calls []*syntax.CallExpr
	pipedCalls := make(map[*syntax.CallExpr]bool)
	syntax.Walk(tree, func(node syntax.Node) bool {
		if !astSafe || node == nil {
			return false
		}
		switch x := node.(type) {
		case *syntax.File, *syntax.Word, *syntax.Lit:
		case *syntax.SglQuoted:
			if x.Dollar {
				astSafe = false
				return false
			}
		case *syntax.DblQuoted:
			if x.Dollar {
				astSafe = false
				return false
			}
		case *syntax.Stmt:
			if x.Background || x.Coprocess || x.Negated || x.Cmd == nil {
				astSafe = false
				return false
			}
			for _, r := range x.Redirs {
				if !inboxReadOnlyRedirAllowed(r) {
					astSafe = false
					return false
				}
			}
		case *syntax.BinaryCmd:
			if x.Op != syntax.Pipe && x.Op != syntax.PipeAll && x.Op != syntax.AndStmt && x.Op != syntax.OrStmt {
				astSafe = false
				return false
			}
			if (x.Op == syntax.Pipe || x.Op == syntax.PipeAll) && x.Y != nil {
				if c, ok := x.Y.Cmd.(*syntax.CallExpr); ok {
					pipedCalls[c] = true
				}
			}
		case *syntax.CallExpr:
			if len(x.Assigns) != 0 || len(x.Args) == 0 {
				astSafe = false
				return false
			}
			calls = append(calls, x)
		case *syntax.Redirect:
			// Validated on *syntax.Stmt above.
		default:
			astSafe = false
			return false
		}
		return astSafe
	})
	if !astSafe || len(calls) == 0 || len(calls) > inboxReadOnlyMaxCmds {
		return false
	}

	// Layer 2 & 3: per-command allowlist, argument audit, and per-operand path guard.
	baseCwd := firstNonEmpty(cwd, launchCwd)
	for _, call := range calls {
		words, ok := literalOnlyWords(call.Args)
		if !ok || len(words) == 0 {
			return false
		}
		if words[0] == "timeout" {
			if len(words) < 3 || !timeoutArg.MatchString(words[1]) {
				return false
			}
			words = words[2:]
		}
		if !n.inboxReadOnlySimpleCommand(words, baseCwd, pipedCalls[call], cfg, v) {
			return false
		}
	}
	return true
}

// inboxReadOnlyRedirAllowed accepts only inert stderr/stdout duplication (2>&1, 1>&2) and discarding output to
// /dev/null (>/dev/null, 1>/dev/null, 2>/dev/null). All file writes, appends, clobbers, heredocs, input redirects,
// and inherited file descriptors (N != 1, 2) are rejected.
func inboxReadOnlyRedirAllowed(r *syntax.Redirect) bool {
	if r == nil || r.Hdoc != nil || r.Word == nil {
		return false
	}
	target, ok := literalOnlyWord(r.Word)
	if !ok {
		return false
	}
	switch r.Op {
	case syntax.DplOut:
		if r.N == nil {
			return target == "2"
		}
		return (r.N.Value == "2" && target == "1") || (r.N.Value == "1" && target == "2")
	case syntax.RdrOut:
		if r.N != nil && r.N.Value != "1" && r.N.Value != "2" {
			return false
		}
		return target == "/dev/null"
	default:
		return false
	}
}

// literalOnlyWords converts AST words into plain strings, failing closed on any dynamic part, trailing escape,
// NUL byte, unquoted glob metacharacter (*, ?, [), or unquoted brace expansion ({, }).
func literalOnlyWords(args []*syntax.Word) ([]string, bool) {
	out := make([]string, len(args))
	for i, arg := range args {
		w, ok := literalOnlyWord(arg)
		if !ok {
			return nil, false
		}
		out[i] = w
	}
	return out, true
}

func literalOnlyWord(word *syntax.Word) (string, bool) {
	if word == nil {
		return "", false
	}
	var out strings.Builder
	var walk func(parts []syntax.WordPart, inDblQuotes bool) bool
	walk = func(parts []syntax.WordPart, inDblQuotes bool) bool {
		for _, part := range parts {
			switch p := part.(type) {
			case *syntax.Lit:
				if !inDblQuotes && hasUnescapedShellGlobOrBrace(p.Value) {
					return false
				}
				if writeUnescapedLit(&out, p.Value, inDblQuotes) {
					return false
				}
			case *syntax.SglQuoted:
				if p.Dollar || inDblQuotes {
					return false
				}
				out.WriteString(p.Value)
			case *syntax.DblQuoted:
				if p.Dollar || inDblQuotes {
					return false
				}
				if !walk(p.Parts, true) {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	if !walk(word.Parts, false) {
		return "", false
	}
	val := out.String()
	if strings.ContainsRune(val, 0) {
		return "", false
	}
	return val, true
}

func hasUnescapedShellGlobOrBrace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		switch s[i] {
		case '*', '?', '[', ']', '{', '}':
			return true
		}
	}
	return false
}

// inboxReadOnlySimpleCommand checks one simple command against Categories C (already-allowed read-only gate calls),
// A (bare --help / --version), and B (audited local read-only commands).
func (n *Node) inboxReadOnlySimpleCommand(words []string, baseCwd string, pipedIn bool, cfg proto.AssistantLark, v larkVerdict) bool {
	if len(words) == 0 {
		return false
	}
	cmd := words[0]
	if cmd == "" || strings.Contains(cmd, "/") || strings.Contains(cmd, `\`) || strings.HasPrefix(cmd, "=") {
		return false
	}

	// Category C: already-parsed, rule-allowed read-only lark-cli or command-gate call.
	if cmd == "lark-cli" {
		return inboxReadOnlyLarkCLICall(words[1:], v) || inboxHelpOrVersionAllowed(words, cfg.Gates)
	}
	if gateIdx := gateOf(cfg.Gates, cmd); gateIdx >= 0 {
		return inboxReadOnlyGateCall(gateIdx, words, v)
	}

	// Category A: bare command name + 0..3 safe subcommands + single terminal help/version flag.
	if inboxHelpOrVersionAllowed(words, cfg.Gates) {
		return true
	}

	// Category B: audited local read-only inspection and filtering commands.
	return n.inboxReadOnlyLocalCommand(cmd, words[1:], baseCwd, pipedIn)
}

func inboxReadOnlyLarkCLICall(args []string, v larkVerdict) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		key, _, _ := strings.Cut(a, "=")
		switch {
		case key == "-o", key == "--output", strings.HasPrefix(a, "-o"),
			key == "--profile":
			return false
		}
	}
	for _, c := range v.calls {
		if c.CLI && slices.Equal(c.Args, args) {
			return true
		}
	}
	return false
}

func inboxReadOnlyGateCall(gateIdx int, words []string, v larkVerdict) bool {
	if len(words) < 3 {
		return false
	}
	method := strings.ToUpper(words[1])
	if method != "GET" && method != "HEAD" {
		return false
	}
	if !strings.HasPrefix(words[2], "/") {
		return false
	}
	// Reject output/file-writing or local-file-reading curl flags on gate calls.
	for i := 3; i < len(words); i++ {
		arg := words[i]
		key, val, inline := strings.Cut(arg, "=")
		switch key {
		case "-s", "--silent", "-S", "--show-error", "-i", "--include":
			if inline {
				return false
			}
		case "-m", "--max-time", "--url-query", "-H", "--header":
			if !inline {
				if i+1 >= len(words) {
					return false
				}
				i++
				val = words[i]
			}
			if strings.HasPrefix(val, "@") {
				return false
			}
		default:
			return false
		}
	}
	return slices.ContainsFunc(v.calls, func(c larkCall) bool {
		return !c.CLI && c.Gate == gateIdx
	})
}

var inboxHelpMultiSubcmdCommands = map[string]bool{
	"git":      true,
	"go":       true,
	"lark-cli": true,
	"personad": true,
}

// inboxHelpAllowedCommands is the strict allowlist of bare commands permitted on the
// --help / -h / --version / -V fast path (Category B audited local read-only commands plus
// lark-cli and personad). Any command outside this allowlist (including shells, interpreters,
// exec wrappers such as xcrun/arch/caffeinate/sandbox-exec, alternative runtimes such as pypy3,
// network CLIs, destructive tools, and unknown binaries) fails closed.
var inboxHelpAllowedCommands = map[string]bool{
	// Multi-subcommand CLIs (0..3 safe subcommands allowed).
	"git": true, "go": true, "lark-cli": true, "personad": true,
	// Category B single-layer audited read-only utilities (exact 2-word form only).
	"pwd": true, "uname": true, "whoami": true, "uptime": true, "nproc": true,
	"hostname": true, "free": true, "id": true, "which": true, "type": true,
	"basename": true, "dirname": true, "date": true,
	"cat": true, "head": true, "tail": true, "wc": true, "nl": true,
	"cut": true, "tr": true, "column": true, "fold": true, "fmt": true,
	"rev": true, "tac": true, "strings": true, "file": true, "stat": true,
	"realpath": true, "readlink": true, "sha256sum": true, "shasum": true, "md5sum": true,
	"diff": true, "cmp": true, "comm": true, "paste": true,
	"ls": true, "tree": true, "du": true, "df": true,
	"sort": true, "uniq": true, "sed": true, "jq": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true,
	"fd": true, "fdfind": true, "find": true,
}

func inboxHelpOrVersionAllowed(words []string, gates []proto.CommandGate) bool {
	if len(words) < 2 || len(words) > 5 {
		return false
	}
	cmd := words[0]
	if !inboxBareCmdRe.MatchString(cmd) || !inboxHelpAllowedCommands[cmd] {
		return false
	}
	if cmd != "lark-cli" && gateOf(gates, cmd) >= 0 {
		return false
	}
	last := words[len(words)-1]
	switch last {
	case "--help", "-h", "--version", "-V":
	default:
		return false
	}
	if !inboxHelpMultiSubcmdCommands[cmd] {
		return len(words) == 2
	}
	for _, sub := range words[1 : len(words)-1] {
		if !inboxHelpSubcmdRe.MatchString(sub) || strings.Contains(sub, "..") {
			return false
		}
	}
	return true
}

func (n *Node) inboxReadOnlyLocalCommand(cmd string, args []string, baseCwd string, pipedIn bool) bool {
	switch cmd {
	case "pwd":
		return inboxCheckOnlyBoolFlags(args, map[string]bool{"-L": true, "-P": true})
	case "uname":
		return inboxCheckSimpleFlags(args, "asnrvmpio", map[string]bool{
			"--all": false, "--kernel-name": false, "--nodename": false,
			"--kernel-release": false, "--kernel-version": false, "--machine": false,
			"--processor": false, "--hardware-platform": false, "--operating-system": false,
		}, 0, 0, nil)
	case "whoami", "uptime", "nproc":
		return inboxCheckSimpleFlags(args, "ps", map[string]bool{
			"--all": false, "--ignore": true, "--pretty": false, "--since": false,
		}, 0, 0, nil)
	case "hostname":
		return inboxCheckSimpleFlags(args, "sfiIda", map[string]bool{
			"--short": false, "--fqdn": false, "--ip-address": false,
			"--all-ip-addresses": false, "--domain": false, "--alias": false,
		}, 0, 0, nil)
	case "free":
		return inboxCheckSimpleFlags(args, "bkmghtwl", map[string]bool{
			"--bytes": false, "--kibi": false, "--mebi": false, "--gibi": false,
			"--tebi": false, "--kilo": false, "--mega": false, "--giga": false,
			"--human": false, "--si": false, "--total": false, "--wide": false, "--lohi": false,
		}, 0, 0, nil)
	case "id":
		return inboxCheckSimpleFlags(args, "ugGnra", map[string]bool{
			"--user": false, "--group": false, "--groups": false, "--name": false, "--real": false,
		}, 0, 1, func(op string) bool {
			return inboxBareCmdRe.MatchString(op)
		})
	case "which", "type":
		return inboxCheckSimpleFlags(args, "aptPfs", nil, 1, 16, func(op string) bool {
			return inboxBareCmdRe.MatchString(op)
		})
	case "basename", "dirname":
		return n.inboxCheckPathNameUtil(cmd, args, baseCwd)
	case "date":
		return n.inboxCheckDate(args, baseCwd)
	case "cat":
		return n.inboxCheckFileReader(args, baseCwd, "nbseEtTvAu", "", map[string]bool{
			"--number": false, "--number-nonblank": false, "--squeeze-blank": false,
			"--show-ends": false, "--show-tabs": false, "--show-all": false, "--show-nonprinting": false,
		}, false, false)
	case "head":
		return n.inboxCheckHead(args, baseCwd)
	case "tail":
		return n.inboxCheckTail(args, baseCwd)
	case "wc":
		return n.inboxCheckFileReader(args, baseCwd, "lwcmL", "", map[string]bool{
			"--lines": false, "--words": false, "--bytes": false, "--chars": false,
			"--max-line-length": false, "--total": true,
		}, false, false)
	case "nl":
		return n.inboxCheckFileReader(args, baseCwd, "p", "bdfhilnsvw", map[string]bool{
			"--body-numbering": true, "--section-delimiter": true, "--footer-numbering": true,
			"--header-numbering": true, "--line-increment": true, "--join-blank-lines": true,
			"--number-format": true, "--no-renumber": false, "--number-separator": true,
			"--starting-line-number": true, "--number-width": true,
		}, false, false)
	case "cut":
		return n.inboxCheckFileReader(args, baseCwd, "nsz", "bcdf", map[string]bool{
			"--bytes": true, "--characters": true, "--delimiter": true, "--fields": true,
			"--complement": false, "--only-delimited": false, "--output-delimiter": true, "--zero-terminated": false,
		}, false, false)
	case "tr":
		return inboxCheckSimpleFlags(args, "cCdst", map[string]bool{
			"--complement": false, "--delete": false, "--squeeze-repeats": false, "--truncate-set1": false,
		}, 1, 2, nil)
	case "column":
		return n.inboxCheckFileReader(args, baseCwd, "txneLJd", "socNORTWH", map[string]bool{
			"--table": false, "--separator": true, "--output-separator": true, "--output-width": true,
			"--fillrows": false, "--json": false, "--table-columns": true, "--table-noheadings": false,
			"--table-right": true, "--table-truncate": true, "--table-hide": true, "--table-wrap": true,
			"--table-empty-lines": false,
		}, false, false)
	case "fold":
		return n.inboxCheckFileReader(args, baseCwd, "bs", "w", map[string]bool{
			"--bytes": false, "--spaces": false, "--width": true,
		}, false, false)
	case "fmt":
		return n.inboxCheckFmt(args, baseCwd)
	case "rev":
		return n.inboxCheckFileReader(args, baseCwd, "", "", nil, false, false)
	case "tac":
		return n.inboxCheckFileReader(args, baseCwd, "br", "s", map[string]bool{
			"--before": false, "--regex": false, "--separator": true,
		}, false, false)
	case "strings":
		return n.inboxCheckStrings(args, baseCwd)
	case "file":
		return n.inboxCheckFileReader(args, baseCwd, "biILhszkN0", "", map[string]bool{
			"--brief": false, "--mime": false, "--mime-type": false, "--mime-encoding": false,
			"--dereference": false, "--no-dereference": false, "--keep-going": false,
			"--no-pad": false, "--print0": false,
		}, false, false)
	case "stat":
		// Reject -f fail-closed: GNU stat -f (--file-system) is boolean while BSD/macOS stat -f takes a format argument.
		return n.inboxCheckFileReader(args, baseCwd, "Ltxsrl", "c", map[string]bool{
			"--dereference": false, "--format": true, "--printf": true, "--terse": false, "--file-system": false,
		}, false, false)
	case "realpath", "readlink":
		return n.inboxCheckRealpathReadlink(cmd, args, baseCwd)
	case "sha256sum", "shasum", "md5sum":
		return n.inboxCheckChecksum(cmd, args, baseCwd)
	case "diff":
		return n.inboxCheckDiff(args, baseCwd)
	case "cmp":
		return n.inboxCheckFileReader(args, baseCwd, "blsv", "in", map[string]bool{
			"--print-bytes": false, "--ignore-initial": true, "--verbose": false,
			"--bytes": true, "--quiet": false, "--silent": false,
		}, false, false)
	case "comm":
		return n.inboxCheckFileReader(args, baseCwd, "123z", "", map[string]bool{
			"--check-order": false, "--nocheck-order": false, "--output-delimiter": true,
			"--total": false, "--zero-terminated": false,
		}, false, false)
	case "paste":
		return n.inboxCheckFileReader(args, baseCwd, "sz", "d", map[string]bool{
			"--delimiters": true, "--serial": false, "--zero-terminated": false,
		}, false, false)
	case "ls":
		return n.inboxCheckLS(args, baseCwd)
	case "tree":
		return n.inboxCheckTree(args, baseCwd)
	case "du":
		return n.inboxCheckDU(args, baseCwd)
	case "df":
		return n.inboxCheckFileReader(args, baseCwd, "hHkmPTila", "Btx", map[string]bool{
			"--human-readable": false, "--si": false, "--inodes": false, "--portability": false,
			"--print-type": false, "--type": true, "--exclude-type": true, "--local": false,
			"--all": false, "--total": false, "--output": true, "--block-size": true,
		}, false, false)
	case "sort":
		return n.inboxCheckSort(args, baseCwd)
	case "uniq":
		return n.inboxCheckUniq(args, baseCwd)
	case "sed":
		return n.inboxCheckSed(args, baseCwd)
	case "jq":
		return n.inboxCheckJQ(args, baseCwd)
	case "grep", "egrep", "fgrep":
		return n.inboxCheckGrep(args, baseCwd)
	case "rg":
		return n.inboxCheckRG(args, baseCwd, pipedIn)
	case "fd", "fdfind":
		return n.inboxCheckFD(args, baseCwd)
	case "find":
		return n.inboxCheckFind(args, baseCwd)
	case "git":
		return n.inboxCheckGit(args, baseCwd)
	case "go":
		return n.inboxCheckGo(args, baseCwd)
	default:
		return false
	}
}

func inboxCheckOnlyBoolFlags(args []string, allowed map[string]bool) bool {
	for _, a := range args {
		if !allowed[a] {
			return false
		}
	}
	return true
}

func inboxCheckSimpleFlags(args []string, shortBool string, longFlags map[string]bool, minPos, maxPos int, checkPos func(string) bool) bool {
	var pos []string
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			takesVal, ok := longFlags[key]
			if !ok {
				return false
			}
			if takesVal {
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			} else if inline {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				if !strings.ContainsRune(shortBool, rune(arg[j])) {
					return false
				}
			}
			continue
		}
		pos = append(pos, arg)
	}
	if len(pos) < minPos || (maxPos >= 0 && len(pos) > maxPos) {
		return false
	}
	if checkPos != nil {
		for _, p := range pos {
			if !checkPos(p) {
				return false
			}
		}
	}
	return true
}

func (n *Node) inboxCheckPathNameUtil(cmd string, args []string, baseCwd string) bool {
	var pos []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--zero":
				if inline {
					return false
				}
			case "--multiple":
				if cmd != "basename" || inline {
					return false
				}
			case "--suffix":
				if cmd != "basename" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'z':
				case 'a':
					if cmd != "basename" {
						return false
					}
				case 's':
					if cmd != "basename" {
						return false
					}
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		pos = append(pos, arg)
	}
	if len(pos) == 0 {
		return false
	}
	for _, p := range pos {
		if !n.inboxReadOnlyPathAllowed(p, baseCwd, false) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckDate(args []string, baseCwd string) bool {
	if !safeDateArgs(args) {
		return false
	}
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--utc", "--universal", "--rfc-email", "--rfc-2822", "--iso-8601", "--rfc-3339":
				if key == "--rfc-3339" && !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--date":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--file", "--reference":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val != "-" && !n.inboxReadOnlyPathAllowed(val, baseCwd, false) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'u', 'R':
				case 'I':
					j = len(arg)
				case 'd':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'f', 'r':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if val != "-" && !n.inboxReadOnlyPathAllowed(val, baseCwd, false) {
						return false
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
	}
	return true
}

func (n *Node) inboxCheckFileReader(args []string, baseCwd, shortBool, shortVal string, longFlags map[string]bool, recursive, checkCwdWhenEmpty bool) bool {
	var files []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			takesVal, ok := longFlags[key]
			if !ok {
				return false
			}
			if takesVal {
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			} else if inline {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				ch := rune(arg[j])
				if strings.ContainsRune(shortVal, ch) {
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				} else if !strings.ContainsRune(shortBool, ch) {
					return false
				}
			}
			continue
		}
		seenOperand = true
		if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	if len(files) == 0 && checkCwdWhenEmpty {
		return n.inboxReadOnlyPathAllowed(baseCwd, baseCwd, recursive)
	}
	for _, f := range files {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, recursive) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckHead(args []string, baseCwd string) bool {
	var files []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && inboxNumericFlagRe.MatchString(arg) && strings.HasPrefix(arg, "-") {
			if seenOperand {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--lines", "--bytes":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !inboxCountArgRe.MatchString(val) {
					return false
				}
			case "--quiet", "--silent", "--verbose", "--zero-terminated":
				if inline {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'q', 'v', 'z':
				case 'n', 'c':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if !inboxCountArgRe.MatchString(val) {
						return false
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	for _, f := range files {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckTail(args []string, baseCwd string) bool {
	var files []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && inboxNumericFlagRe.MatchString(arg) {
			if seenOperand {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--lines", "--bytes":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !inboxCountArgRe.MatchString(val) {
					return false
				}
			case "--quiet", "--silent", "--verbose", "--zero-terminated":
				if inline {
					return false
				}
			default:
				// Explicitly rejects --follow, --retry, --pid, --sleep-interval, etc.
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'q', 'v', 'z':
				case 'n', 'c':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if !inboxCountArgRe.MatchString(val) {
						return false
					}
					j = len(arg)
				default:
					// Explicitly rejects -f, -F, and any combined form like -fn/-nf.
					return false
				}
			}
			continue
		}
		seenOperand = true
		if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	for _, f := range files {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckFmt(args []string, baseCwd string) bool {
	var files []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && inboxGitShortNumRe.MatchString(arg) {
			if seenOperand {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--crown-margin", "--split-only", "--tagged-paragraph", "--uniform-spacing":
				if inline {
					return false
				}
			case "--width", "--goal", "--prefix":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'c', 's', 't', 'u':
				case 'w', 'g':
					// Reject -p fail-closed: BSD/macOS fmt -p is boolean while GNU fmt -p takes a prefix argument; --prefix remains available.
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	for _, f := range files {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckStrings(args []string, baseCwd string) bool {
	// GNU binutils strings expands @response-file arguments via libiberty expandargv()
	// before option parsing (even after "--" or as a flag value); reject any @-prefixed token fail-closed.
	for _, arg := range args {
		if strings.HasPrefix(strings.TrimSpace(arg), "@") {
			return false
		}
	}
	var files []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && inboxGitShortNumRe.MatchString(arg) {
			if seenOperand {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--all", "--print-file-name", "--include-all-whitespace":
				if inline {
					return false
				}
			case "--bytes", "--radix", "--encoding", "--output-separator":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'a', 'o', 'f', 'w':
				case 'n', 't', 'e', 's':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	for _, f := range files {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckRealpathReadlink(cmd string, args []string, baseCwd string) bool {
	var files []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--canonicalize", "--canonicalize-existing", "--canonicalize-missing",
				"--no-newline", "--quiet", "--silent", "--no-symlinks", "--strip", "--zero", "--logical", "--physical":
				if inline {
					return false
				}
			case "--relative-to", "--relative-base":
				if cmd != "realpath" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !n.inboxReadOnlyPathAllowed(val, baseCwd, false) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				if !strings.ContainsRune("femnqszLP", rune(arg[j])) {
					return false
				}
			}
			continue
		}
		seenOperand = true
		files = append(files, arg)
	}
	if len(files) == 0 {
		return false
	}
	for _, f := range files {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckChecksum(cmd string, args []string, baseCwd string) bool {
	shortVal := ""
	if cmd == "shasum" {
		shortVal = "a"
	}
	// Deliberately excludes -c / --check because a checksum manifest file can name arbitrary secret paths.
	return n.inboxCheckFileReader(args, baseCwd, "btz", shortVal, map[string]bool{
		"--binary": false, "--text": false, "--tag": false, "--zero": false,
		"--algorithm": cmd == "shasum",
	}, false, false)
}

func (n *Node) inboxCheckDiff(args []string, baseCwd string) bool {
	recursive := false
	var flagFiles, targets []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && inboxDiffCtxShortRe.MatchString(arg) {
			if seenOperand {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--recursive":
				if inline {
					return false
				}
				recursive = true
			case "--unified", "--context", "--color":
				// Optional value via =val; bare flag does not consume next arg.
			case "--brief", "--report-identical-files", "--ignore-case", "--ignore-all-space",
				"--ignore-space-change", "--ignore-blank-lines", "--ignore-tab-expansion",
				"--ignore-trailing-space", "--text", "--new-file", "--show-c-function",
				"--side-by-side", "--minimal", "--expand-tabs", "--suppress-common-lines",
				"--no-dereference":
				if inline {
					return false
				}
			case "--width", "--ignore-matching-lines", "--exclude", "--label", "--tabsize":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--from-file", "--to-file":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				targets = append(targets, val)
			case "--exclude-from":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				flagFiles = append(flagFiles, val)
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'r':
					recursive = true
				case 'u', 'c', 'q', 's', 'i', 'w', 'b', 'B', 'E', 'Z', 'a', 'N', 'p', 'y', 'd', 't':
				case 'U', 'C', 'W', 'I', 'x', 'L':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'X':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					flagFiles = append(flagFiles, val)
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		if afterEnd || arg != "-" {
			targets = append(targets, arg)
		}
	}
	if len(targets) == 0 {
		return false
	}
	for _, f := range flagFiles {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	for _, f := range targets {
		if !n.inboxReadOnlyContentSearchPathAllowed(f, baseCwd, recursive) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckLS(args []string, baseCwd string) bool {
	recursive := false
	var paths []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--recursive":
				if inline {
					return false
				}
				recursive = true
			case "--all", "--almost-all", "--human-readable", "--reverse", "--classify",
				"--directory", "--inode", "--numeric-uid-gid", "--size", "--full-time",
				"--group-directories-first", "--no-group", "--si":
				if inline {
					return false
				}
			case "--color", "--time-style", "--sort", "--time", "--format", "--indicator-style", "--quoting-style", "--width", "--hide", "--ignore":
				if !inline && key != "--color" {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'R':
					recursive = true
				case 'a', 'A', 'l', 'h', 'r', 't', 'S', '1', 'd', 'F', 'G', 'i', 'n', 'o', 'g', 's', 'U', 'u', 'c', 'X', 'v', 'p', 'k', 'm', 'x', 'C', 'Q', 'b', 'q':
				default:
					// Reject -T, -w, -I fail-closed: GNU ls takes an argument while BSD/macOS ls treats them as boolean flags;
					// long flags (--width, --ignore) remain available.
					return false
				}
			}
			continue
		}
		seenOperand = true
		paths = append(paths, arg)
	}
	if len(paths) == 0 {
		return n.inboxReadOnlyPathAllowed(baseCwd, baseCwd, recursive)
	}
	for _, p := range paths {
		if !n.inboxReadOnlyPathAllowed(p, baseCwd, recursive) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckTree(args []string, baseCwd string) bool {
	// Always recursive; forbids -o/--output (writes file) and --fromfile.
	var paths []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--dirsfirst", "--noreport", "--prune", "--gitignore", "--matchdirs", "--ignore-case", "--du", "--inodes", "--device":
				if inline {
					return false
				}
			case "--filelimit", "--sort", "--timefmt", "--charset":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'a', 'd', 'f', 'i', 'q', 'N', 'Q', 'p', 'u', 'g', 's', 'h', 'D', 'F', 'v', 'r', 't', 'c', 'U', 'n', 'C', 'A', 'S', 'x', 'J':
				case 'L', 'P', 'I':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					// Rejects -o (write output file) and unknown flags.
					return false
				}
			}
			continue
		}
		seenOperand = true
		paths = append(paths, arg)
	}
	if len(paths) == 0 {
		return n.inboxReadOnlyPathAllowed(baseCwd, baseCwd, true)
	}
	for _, p := range paths {
		if !n.inboxReadOnlyPathAllowed(p, baseCwd, true) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckDU(args []string, baseCwd string) bool {
	// Always recursive; forbids --files0-from.
	var paths []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--all", "--apparent-size", "--bytes", "--total", "--human-readable", "--si",
				"--inodes", "--summarize", "--one-file-system", "--separate-dirs", "--null":
				if inline {
					return false
				}
			case "--max-depth", "--block-size", "--threshold", "--exclude", "--time-style":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--exclude-from":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !n.inboxReadOnlyPathAllowed(val, baseCwd, false) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'a', 'b', 'c', 'h', 'H', 'k', 'm', 'g', 's', 'x', 'P', 'S', '0':
				case 'd', 'B', 't', 'I':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'X':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if !n.inboxReadOnlyPathAllowed(val, baseCwd, false) {
						return false
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		paths = append(paths, arg)
	}
	if len(paths) == 0 {
		return n.inboxReadOnlyPathAllowed(baseCwd, baseCwd, true)
	}
	for _, p := range paths {
		if !n.inboxReadOnlyPathAllowed(p, baseCwd, true) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckSort(args []string, baseCwd string) bool {
	writesFile, runsProgram := inspectSortArgs(args)
	if writesFile || runsProgram {
		return false
	}
	var files []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			// Explicitly reject --output, --compress-program, --files0-from, --temporary-directory, --random-source.
			switch key {
			case "--ignore-leading-blanks", "--dictionary-order", "--ignore-case",
				"--general-numeric-sort", "--ignore-nonprinting", "--month-sort",
				"--human-numeric-sort", "--numeric-sort", "--random-sort", "--reverse",
				"--version-sort", "--check", "--merge", "--stable", "--unique", "--zero-terminated":
				if inline && key != "--check" {
					return false
				}
			case "--key", "--field-separator", "--buffer-size", "--batch-size", "--parallel", "--sort":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'b', 'd', 'f', 'g', 'i', 'M', 'h', 'n', 'R', 'r', 'V', 'c', 'C', 'm', 's', 'u', 'z':
				case 'k', 't', 'S':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					// Rejects -o, -T, and unknown flags.
					return false
				}
			}
			continue
		}
		seenOperand = true
		if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	for _, f := range files {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckUniq(args []string, baseCwd string) bool {
	if !safeUniqArgs(args) {
		return false
	}
	var files []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--count", "--repeated", "--all-repeated", "--group", "--ignore-case", "--unique", "--zero-terminated":
				if inline && key != "--all-repeated" && key != "--group" {
					return false
				}
			case "--skip-fields", "--skip-chars", "--check-chars":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'c', 'd', 'D', 'i', 'u', 'z':
				case 'f', 's', 'w':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		files = append(files, arg)
	}
	if len(files) > 1 {
		return false
	}
	if len(files) == 1 && (afterEnd || files[0] != "-") {
		return n.inboxReadOnlyPathAllowed(files[0], baseCwd, false)
	}
	return true
}

// inboxSedScriptReadsOnly verifies a sed script uses only read-only, non-executing,
// non-file-reading commands (delegating to the allowlist scanner in sedScriptReadsOnly).
func inboxSedScriptReadsOnly(code string) bool {
	return sedScriptReadsOnly(code)
}

func (n *Node) inboxCheckSed(args []string, baseCwd string) bool {
	var scripts, files []string
	hasE := false
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--quiet", "--silent", "--regexp-extended":
				if inline {
					return false
				}
			case "--expression":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				hasE = true
				scripts = append(scripts, val)
			default:
				// Explicitly rejects --in-place, --file, etc.
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'n', 'E', 'r':
				case 'e':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					hasE = true
					scripts = append(scripts, val)
					j = len(arg)
				default:
					// Explicitly rejects -i, -f, etc.
					return false
				}
			}
			continue
		}
		seenOperand = true
		if !hasE && len(scripts) == 0 {
			scripts = append(scripts, arg)
		} else if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	if len(scripts) == 0 {
		return false
	}
	for _, sc := range scripts {
		if !inboxSedScriptReadsOnly(sc) {
			return false
		}
	}
	for _, f := range files {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckJQ(args []string, baseCwd string) bool {
	var filter string
	hasFilter := false
	var files []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			// Explicitly rejects --from-file and --library-path (symmetric with sed rejecting -f/--file)
			// so external filter/module files cannot bypass the inline env/$ENV redline or TOCTOU.
			switch key {
			case "--raw-output", "--raw-input", "--slurp", "--compact-output", "--null-input",
				"--exit-status", "--ascii-output", "--sort-keys", "--color-output", "--monochrome-output",
				"--join-output", "--raw-output0", "--tab", "--unbuffered", "--stream", "--seq":
				if inline {
					return false
				}
			case "--indent":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--arg", "--argjson":
				if inline || i+2 >= len(args) {
					return false
				}
				i += 2
			case "--argfile", "--slurpfile", "--rawfile":
				if inline || i+2 >= len(args) {
					return false
				}
				files = append(files, args[i+2])
				i += 2
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'r', 'R', 's', 'c', 'n', 'e', 'a', 'S', 'C', 'M', 'j', '0':
				default:
					// Explicitly rejects -f (from-file), -L (library-path), and unknown flags.
					return false
				}
			}
			continue
		}
		seenOperand = true
		if !hasFilter {
			filter = arg
			hasFilter = true
		} else if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	if !hasFilter {
		return false
	}
	if inboxJqEnvBuiltinRe.MatchString(filter) {
		return false
	}
	for _, f := range files {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	return true
}

type inboxPosArg struct {
	val      string
	afterEnd bool
}

func (n *Node) inboxCheckGrep(args []string, baseCwd string) bool {
	recursive := false
	hasPatternFlag := false
	var flagFiles []string
	var pos []inboxPosArg
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && inboxGitShortNumRe.MatchString(arg) {
			if seenOperand {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--recursive":
				if inline {
					return false
				}
				recursive = true
			case "--extended-regexp", "--fixed-strings", "--basic-regexp", "--perl-regexp",
				"--ignore-case", "--invert-match", "--word-regexp", "--line-regexp",
				"--count", "--files-without-match", "--files-with-matches", "--only-matching",
				"--quiet", "--silent", "--no-messages", "--line-number", "--with-filename",
				"--no-filename", "--byte-offset", "--initial-tab", "--null", "--text",
				"--null-data", "--line-buffered":
				if inline {
					return false
				}
			case "--color", "--colour":
				// Optional value via =when.
			case "--regexp":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				hasPatternFlag = true
			case "--file", "--exclude-from":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if key == "--file" {
					hasPatternFlag = true
				}
				if val != "-" {
					flagFiles = append(flagFiles, val)
				}
			case "--directories":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				switch val {
				case "recurse":
					recursive = true
				case "read", "skip":
				default:
					return false
				}
			case "--max-count", "--after-context", "--before-context", "--context",
				"--binary-files", "--label", "--include", "--exclude", "--exclude-dir":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'r':
					recursive = true
				case 'E', 'F', 'G', 'P', 'i', 'v', 'w', 'x', 'c', 'L', 'l', 'o', 'q', 's', 'n', 'H', 'h', 'b', 'T', 'Z', 'u', 'a', 'I', 'z':
				case 'e':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					hasPatternFlag = true
					j = len(arg)
				case 'f':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					hasPatternFlag = true
					if val != "-" {
						flagFiles = append(flagFiles, val)
					}
					j = len(arg)
				case 'd':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					switch val {
					case "recurse":
						recursive = true
					case "read", "skip":
					default:
						return false
					}
					j = len(arg)
				case 'm', 'A', 'B', 'C':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		pos = append(pos, inboxPosArg{val: arg, afterEnd: afterEnd})
	}
	if !hasPatternFlag {
		if len(pos) == 0 {
			return false
		}
		pos = pos[1:]
	}
	var paths []string
	for _, p := range pos {
		if p.afterEnd || p.val != "-" {
			paths = append(paths, p.val)
		}
	}
	for _, f := range flagFiles {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	if len(paths) == 0 {
		if recursive {
			return n.inboxReadOnlyContentSearchPathAllowed(baseCwd, baseCwd, true)
		}
		return true
	}
	for _, p := range paths {
		if !n.inboxReadOnlyContentSearchPathAllowed(p, baseCwd, recursive) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckRG(args []string, baseCwd string, pipedIn bool) bool {
	hasPatternFlag := false
	filesMode := false
	typeListMode := false
	var flagFiles []string
	var pos []inboxPosArg
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			// Explicitly rejects --pre, --pre-glob, --hostname-bin, --search-zip, --follow, etc.
			switch key {
			case "--files":
				if inline {
					return false
				}
				filesMode = true
			case "--type-list":
				if inline {
					return false
				}
				typeListMode = true
			case "--line-number", "--no-line-number", "--with-filename", "--no-filename",
				"--ignore-case", "--case-sensitive", "--smart-case", "--fixed-strings",
				"--invert-match", "--word-regexp", "--line-regexp", "--count", "--count-matches",
				"--files-with-matches", "--files-without-match", "--only-matching", "--quiet",
				"--no-messages", "--hidden", "--no-ignore", "--no-ignore-vcs", "--no-ignore-dot",
				"--multiline", "--multiline-dotall", "--pcre2", "--heading", "--no-heading",
				"--column", "--vimgrep", "--json", "--stats", "--null", "--null-data", "--trim",
				"--text", "--binary", "--no-config", "--one-file-system", "--passthrough",
				"--glob-case-insensitive", "--include-zero", "--byte-offset":
				if inline {
					return false
				}
			case "--regexp":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				hasPatternFlag = true
			case "--file", "--ignore-file":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if key == "--file" {
					hasPatternFlag = true
				}
				if val != "-" {
					flagFiles = append(flagFiles, val)
				}
			case "--after-context", "--before-context", "--context", "--max-count",
				"--max-depth", "--maxdepth", "--max-filesize", "--max-columns",
				"--type", "--type-not", "--type-add", "--type-clear", "--glob", "--iglob",
				"--threads", "--color", "--colors", "--encoding", "--engine", "--sort", "--sortr",
				"--replace", "--field-context-separator", "--field-match-separator", "--context-separator":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'n', 'N', 'H', 'I', 'i', 's', 'S', 'F', 'v', 'w', 'x', 'c', 'l', 'o', 'q', 'U', 'P', 'u', 'a', '0', 'b', 'p':
				case 'e':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					hasPatternFlag = true
					j = len(arg)
				case 'f':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					hasPatternFlag = true
					if val != "-" {
						flagFiles = append(flagFiles, val)
					}
					j = len(arg)
				case 'A', 'B', 'C', 'm', 'M', 't', 'T', 'g', 'j', 'd', 'E', 'r':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					// Explicitly rejects -L (--follow) and unknown short flags.
					return false
				}
			}
			continue
		}
		seenOperand = true
		pos = append(pos, inboxPosArg{val: arg, afterEnd: afterEnd})
	}
	if !filesMode && !typeListMode && !hasPatternFlag {
		if len(pos) == 0 {
			return false
		}
		pos = pos[1:]
	}
	var paths []string
	for _, p := range pos {
		if p.afterEnd || p.val != "-" {
			paths = append(paths, p.val)
		}
	}
	for _, f := range flagFiles {
		if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	if len(paths) == 0 {
		if typeListMode || (pipedIn && !filesMode) {
			return true
		}
		return n.inboxReadOnlyContentSearchPathAllowed(baseCwd, baseCwd, true)
	}
	for _, p := range paths {
		if !n.inboxReadOnlyContentSearchPathAllowed(p, baseCwd, true) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckFD(args []string, baseCwd string) bool {
	effBase := baseCwd
	seenBaseDir := false
	var flagFiles, searchPaths, pos []string
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			// Explicitly rejects --exec, --exec-batch, etc.
			switch key {
			case "--hidden", "--no-ignore", "--no-ignore-vcs", "--no-ignore-parent", "--unrestricted",
				"--case-sensitive", "--ignore-case", "--glob", "--fixed-strings", "--absolute-path",
				"--list-details", "--full-path", "--print0", "--quiet", "--prune",
				"--strip-cwd-prefix", "--one-file-system", "--show-errors":
				if inline {
					return false
				}
			case "--max-depth", "--min-depth", "--exact-depth", "--type", "--extension", "--exclude",
				"--size", "--changed-within", "--changed-before", "--color", "--threads", "--max-results",
				"--format", "--path-separator":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--ignore-file":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				} else if strings.HasPrefix(val, "~") {
					// Bash does not tilde-expand after "="; reject ambiguous inline tilde paths fail-closed.
					return false
				}
				flagFiles = append(flagFiles, val)
			case "--search-path":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				} else if strings.HasPrefix(val, "~") {
					return false
				}
				searchPaths = append(searchPaths, val)
			case "--base-directory":
				if seenBaseDir {
					return false
				}
				seenBaseDir = true
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				} else if strings.HasPrefix(val, "~") {
					return false
				}
				if strings.HasPrefix(val, "~") && inboxLiteralTildePresent(baseCwd) {
					return false
				}
				if !n.inboxReadOnlyPathAllowed(val, baseCwd, true) {
					return false
				}
				joined := inboxJoinBase(baseCwd, val, n.home)
				if !filepath.IsAbs(joined) {
					return false
				}
				resolved, err := n.realPath(joined)
				if err != nil || resolved == "" || !filepath.IsAbs(resolved) {
					return false
				}
				if st, serr := os.Stat(resolved); serr != nil || !st.IsDir() {
					return false
				}
				effBase = resolved
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'H', 'I', 'u', 's', 'i', 'g', 'F', 'a', 'l', 'p', '0', '1', 'q':
				case 'd', 't', 'e', 'E', 'S', 'c', 'j':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					// Explicitly rejects -x, -X, and unknown flags.
					return false
				}
			}
			continue
		}
		pos = append(pos, arg)
	}
	for _, f := range flagFiles {
		if !n.inboxReadOnlyPathAllowed(f, effBase, false) {
			return false
		}
		if effBase != baseCwd && !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
			return false
		}
	}
	if len(searchPaths) > 0 {
		if len(pos) > 1 {
			return false
		}
		for _, p := range searchPaths {
			if !n.inboxReadOnlyPathAllowed(p, effBase, true) {
				return false
			}
		}
		return true
	}
	if len(pos) >= 2 {
		for _, p := range pos[1:] {
			if !n.inboxReadOnlyPathAllowed(p, effBase, true) {
				return false
			}
		}
		return true
	}
	return n.inboxReadOnlyPathAllowed(effBase, effBase, true)
}

func (n *Node) inboxCheckFind(args []string, baseCwd string) bool {
	i := 0
	for i < len(args) {
		a := args[i]
		// Reject -L / -H symlink-following flags; allow only -P (no-follow) and -O[0-3].
		if a == "-P" || inboxFindOptLevelRe.MatchString(a) {
			i++
			continue
		}
		break
	}
	var paths []string
	for i < len(args) {
		a := args[i]
		if a == "" || strings.HasPrefix(a, "-") || a == "(" || a == ")" || a == "!" || a == "," {
			break
		}
		paths = append(paths, a)
		i++
	}
	if len(paths) == 0 {
		if !n.inboxReadOnlyPathAllowed(baseCwd, baseCwd, true) {
			return false
		}
	} else {
		for _, p := range paths {
			if !n.inboxReadOnlyPathAllowed(p, baseCwd, true) {
				return false
			}
		}
	}
	// Strictly allowlist read-only find expression predicates/actions.
	// Rejects -exec, -execdir, -ok, -okdir, -delete, -fls, -fprint, -fprint0, -fprintf, -files0-from, etc.
	for ; i < len(args); i++ {
		tok := args[i]
		switch tok {
		case "(", ")", "!", "-not", "-a", "-and", "-o", "-or", ",",
			"-print", "-print0", "-ls", "-prune", "-depth", "-mount", "-xdev",
			"-empty", "-readable", "-writable", "-executable", "-true", "-false",
			"-daystart", "-noleaf", "-nowarn", "-warn",
			"-ignore_readdir_race", "-noignore_readdir_race":
		case "-name", "-iname", "-path", "-ipath", "-wholename", "-iwholename",
			"-lname", "-ilname", "-regex", "-iregex", "-regextype",
			"-type", "-xtype", "-maxdepth", "-mindepth", "-size",
			"-mtime", "-mmin", "-atime", "-amin", "-ctime", "-cmin",
			"-perm", "-user", "-group", "-uid", "-gid", "-links", "-inum", "-printf":
			if i+1 >= len(args) {
				return false
			}
			i++
		case "-samefile", "-newer", "-anewer", "-cnewer":
			if i+1 >= len(args) {
				return false
			}
			i++
			if !n.inboxReadOnlyPathAllowed(args[i], baseCwd, false) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckGit(args []string, baseCwd string) bool {
	gitCwd := baseCwd
	i := 0
	for i < len(args) {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			break
		}
		switch {
		case arg == "-C":
			if i+1 >= len(args) {
				return false
			}
			i++
			dir := args[i]
			if strings.HasPrefix(dir, "~") && inboxLiteralTildePresent(gitCwd) {
				return false
			}
			if inboxHasCredentialSegment(dir) || !n.inboxReadOnlyPathAllowed(dir, gitCwd, true) {
				return false
			}
			gitCwd = inboxJoinBase(gitCwd, dir, n.home)
		case strings.HasPrefix(arg, "-C") && len(arg) > 2:
			dir := arg[2:]
			if strings.HasPrefix(dir, "~") {
				return false
			}
			if inboxHasCredentialSegment(dir) || !n.inboxReadOnlyPathAllowed(dir, gitCwd, true) {
				return false
			}
			gitCwd = inboxJoinBase(gitCwd, dir, n.home)
		case arg == "--no-pager", arg == "-P", arg == "--literal-pathspecs",
			arg == "--glob-pathspecs", arg == "--noglob-pathspecs",
			arg == "--icase-pathspecs", arg == "--no-optional-locks", arg == "--bare":
		default:
			// Explicitly rejects -c, --config-env, --exec-path, --upload-pack, --git-dir, --work-tree, etc.
			return false
		}
		i++
	}
	if i >= len(args) {
		return false
	}
	// Verify the effective git directory itself is not a credential directory or sensitive ancestor.
	if !n.inboxReadOnlyPathAllowed(gitCwd, baseCwd, true) {
		return false
	}
	sub := args[i]
	subArgs := args[i+1:]
	switch sub {
	case "status":
		return n.inboxCheckGitStatus(subArgs, gitCwd)
	case "log", "shortlog":
		return n.inboxCheckGitLogShowDiff(sub, subArgs, gitCwd)
	case "show":
		return n.inboxCheckGitLogShowDiff(sub, subArgs, gitCwd)
	case "diff":
		return n.inboxCheckGitLogShowDiff(sub, subArgs, gitCwd)
	case "branch":
		return inboxCheckGitBranch(subArgs)
	case "tag":
		return inboxCheckGitTag(subArgs)
	case "symbolic-ref":
		return inboxCheckGitSymbolicRef(subArgs)
	case "grep":
		return n.inboxCheckGitGrep(subArgs, gitCwd)
	case "blame", "annotate":
		return n.inboxCheckGitBlame(subArgs, gitCwd)
	case "cat-file":
		return n.inboxCheckGitCatFile(subArgs, gitCwd)
	case "ls-tree":
		return n.inboxCheckGitLsTree(subArgs, gitCwd)
	case "ls-files":
		return n.inboxCheckGitLsFiles(subArgs, gitCwd)
	case "rev-parse", "rev-list", "describe", "merge-base", "name-rev", "for-each-ref", "show-ref":
		return n.inboxCheckGitReadOnlyPlumbing(sub, subArgs, gitCwd)
	default:
		return false
	}
}

func inboxJoinBase(baseCwd, dir, home string) string {
	if dir != strings.TrimSpace(dir) {
		return ""
	}
	expanded := inboxExpandHomeUncleaned(dir, home)
	if filepath.IsAbs(expanded) || baseCwd == "" {
		return expanded
	}
	return inboxJoinUncleaned(baseCwd, expanded)
}

func inboxHasCredentialSegment(p string) bool {
	if p == "" {
		return false
	}
	check := func(s string) bool {
		for _, seg := range strings.Split(strings.ReplaceAll(s, "\\", "/"), "/") {
			if seg != "" && credentialName(seg) {
				return true
			}
		}
		return false
	}
	return check(p) || check(filepath.Clean(p))
}

func inboxHasPathTraversalSegment(p string) bool {
	slash := filepath.ToSlash(strings.ReplaceAll(p, "\\", "/"))
	return slash == ".." || strings.HasPrefix(slash, "../") || strings.HasSuffix(slash, "/..") || strings.Contains(slash, "/../")
}

func inboxStripGitRevSuffix(tok string) string {
	if len(tok) <= 1 {
		return tok
	}
	cut := -1
	if idx := strings.IndexAny(tok[1:], "~^"); idx >= 0 {
		cut = idx + 1
	}
	if idx := strings.Index(tok[1:], "@{"); idx >= 0 {
		if cut < 0 || idx+1 < cut {
			cut = idx + 1
		}
	}
	if cut > 0 {
		return tok[:cut]
	}
	return tok
}

// inboxGitPathspecAllowed validates a pure git pathspec (after "--", in git status/ls-files, or the extracted
// path portion of rev:path / -L range:file). Magic pathspecs, wildcards, traversals, and any credential or
// sensitive path fail closed.
func (n *Node) inboxGitPathspecAllowed(arg, gitCwd string, recursive bool) bool {
	if arg == "" || arg != strings.TrimSpace(arg) || strings.ContainsRune(arg, 0) || truncatedCommandNoteRe.MatchString(arg) {
		return false
	}
	if strings.HasPrefix(arg, ":") {
		return false
	}
	if strings.ContainsAny(arg, "*?[]\\") || inboxHasPathTraversalSegment(arg) {
		return false
	}
	if inboxHasCredentialSegment(arg) {
		return false
	}
	return n.inboxReadOnlyPathAllowed(arg, gitCwd, recursive)
}

func (n *Node) inboxGitSingleTokenAllowed(tok, gitCwd string, recursive bool) bool {
	if tok == "" || tok != strings.TrimSpace(tok) || strings.ContainsRune(tok, 0) || truncatedCommandNoteRe.MatchString(tok) {
		return false
	}
	if strings.HasPrefix(tok, ":") || strings.ContainsAny(tok, "*?[]\\") || inboxHasPathTraversalSegment(tok) {
		return false
	}
	checkTok := tok
	if strings.HasPrefix(checkTok, "^") {
		if len(checkTok) == 1 {
			return false
		}
		rest := checkTok[1:]
		if strings.HasPrefix(rest, "^") || strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, "/") ||
			strings.HasPrefix(rest, "~") || strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, ".") {
			return false
		}
		checkTok = rest
	}
	if larkMentionsConfigPath(checkTok) || inboxHasCredentialSegment(checkTok) {
		return false
	}
	if !n.inboxReadOnlyPathAllowed(checkTok, gitCwd, recursive) {
		return false
	}
	if baseTok := inboxStripGitRevSuffix(checkTok); baseTok != "" && baseTok != checkTok {
		if larkMentionsConfigPath(baseTok) || inboxHasCredentialSegment(baseTok) {
			return false
		}
		if !n.inboxReadOnlyPathAllowed(baseTok, gitCwd, recursive) {
			return false
		}
	}
	return true
}

// inboxGitOperandAllowed validates any positional git operand before "--" (revision, revision range,
// rev:path, :stage:path, or DWIM pathspec). Every operand and every extracted path component is routed
// through Layer 3 so credential-named files (including dotless names like id_rsa), rev:path forms, and
// magic pathspecs cannot bypass the credential guard.
func (n *Node) inboxGitOperandAllowed(arg, gitCwd string, recursive bool) bool {
	if arg == "" || arg != strings.TrimSpace(arg) || strings.ContainsRune(arg, 0) || truncatedCommandNoteRe.MatchString(arg) {
		return false
	}
	if strings.ContainsAny(arg, "*?[]\\") {
		return false
	}
	if strings.Contains(arg, ":") {
		if strings.Contains(arg, "..") {
			return false
		}
		if strings.HasPrefix(arg, ":(") || strings.HasPrefix(arg, ":!") ||
			strings.HasPrefix(arg, ":^") || strings.HasPrefix(arg, ":/") {
			return false
		}
		if larkMentionsConfigPath(arg) || inboxHasCredentialSegment(arg) {
			return false
		}
		if !n.inboxReadOnlyPathAllowed(arg, gitCwd, recursive) {
			return false
		}
		if strings.HasPrefix(arg, ":") {
			// Only allow explicit stage-index syntax :0:<path>..:3:<path>; reject shorthand :<path> and magic forms.
			if len(arg) < 4 || arg[1] < '0' || arg[1] > '3' || arg[2] != ':' {
				return false
			}
			pathPart := arg[3:]
			if pathPart == "" || strings.Contains(pathPart, ":") || strings.HasPrefix(pathPart, "/") || strings.HasPrefix(pathPart, "~") {
				return false
			}
			return n.inboxGitPathspecAllowed(pathPart, gitCwd, recursive)
		}
		revPart, pathPart, _ := strings.Cut(arg, ":")
		if revPart == "" || pathPart == "" || strings.Contains(pathPart, ":") {
			return false
		}
		if strings.HasPrefix(pathPart, "/") || strings.HasPrefix(pathPart, "~") {
			return false
		}
		if !n.inboxGitSingleTokenAllowed(revPart, gitCwd, false) {
			return false
		}
		return n.inboxGitPathspecAllowed(pathPart, gitCwd, recursive)
	}
	if strings.Contains(arg, "..") {
		if inboxHasPathTraversalSegment(arg) {
			return false
		}
		sep := ".."
		if strings.Contains(arg, "...") {
			sep = "..."
		}
		left, right, _ := strings.Cut(arg, sep)
		if (left == "" && right == "") || strings.Contains(left, "..") || strings.Contains(right, "..") {
			return false
		}
		for _, side := range []string{left, right} {
			if side == "" {
				continue
			}
			if strings.HasPrefix(side, ".") || strings.HasPrefix(side, "/") || strings.HasPrefix(side, "~") {
				return false
			}
			if !n.inboxGitSingleTokenAllowed(side, gitCwd, recursive) {
				return false
			}
		}
		return true
	}
	return n.inboxGitSingleTokenAllowed(arg, gitCwd, recursive)
}

func (n *Node) inboxCheckGitStatus(args []string, gitCwd string) bool {
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, _, _ := strings.Cut(arg, "=")
			switch key {
			case "--short", "--branch", "--porcelain", "--long", "--verbose",
				"--untracked-files", "--ignored", "--ignore-submodules", "--column",
				"--no-column", "--ahead-behind", "--no-ahead-behind", "--renames",
				"--no-renames", "--show-stash", "--null":
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 's', 'b', 'v', 'z', 'u':
					if arg[j] == 'u' {
						j = len(arg) // optional mode like -uno/-uall
					}
				default:
					return false
				}
			}
			continue
		}
		if !n.inboxGitPathspecAllowed(arg, gitCwd, true) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckGitLogShowDiff(sub string, args []string, gitCwd string) bool {
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			// Explicitly reject file-writing, external-command, and outside-repo flags.
			switch key {
			case "--output", "--output-indicator-new", "--output-indicator-old", "--output-indicator-context",
				"--ext-diff", "--textconv", "--no-index", "--orderfile":
				return false
			case "--oneline", "--stat", "--numstat", "--shortstat", "--dirstat", "--summary",
				"--patch", "--no-patch", "--name-only", "--name-status", "--raw", "--cached", "--staged",
				"--graph", "--decorate", "--no-decorate", "--all", "--branches", "--tags", "--remotes",
				"--first-parent", "--merges", "--no-merges", "--reverse", "--follow", "--full-diff",
				"--abbrev-commit", "--no-abbrev-commit", "--color", "--no-color", "--word-diff",
				"--ignore-all-space", "--ignore-space-change", "--ignore-blank-lines", "--ignore-cr-at-eol",
				"--check", "--quiet", "--exit-code", "--no-ext-diff", "--no-textconv", "--no-renames",
				"--find-renames", "--find-copies", "--numbered", "--email", "--numbered-summary",
				"--left-right", "--cherry-pick", "--cherry-mark", "--boundary", "--topo-order", "--date-order",
				"--ancestry-path", "--simplify-by-decoration", "--pickaxe-regex", "--pickaxe-all",
				"--regexp-ignore-case", "--extended-regexp", "--fixed-strings", "--invert-grep",
				"--all-match", "--no-walk", "--patch-with-stat", "--compact-summary", "--histogram", "--patience",
				"--unified", "--abbrev", "--pretty", "--submodule", "--color-moved":
				// Optional-value flags accept inline "=value" only so they cannot swallow a following pathspec.
			case "--relative":
				if inline && val != "" {
					if !n.inboxGitPathspecAllowed(val, gitCwd, false) {
						return false
					}
				}
			case "--max-count", "--skip", "--inter-hunk-context":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !inboxPlainDigitsRe.MatchString(val) {
					return false
				}
			case "--since", "--after", "--until", "--before",
				"--author", "--committer", "--grep", "--format", "--date",
				"--diff-filter", "--src-prefix", "--dst-prefix":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if inboxGitShortNumRe.MatchString(arg) {
				continue
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'p', 'u', 's', 'w', 'b', 'q', 'm', 'c', 'i', 'E', 'F', 'e', 'g':
				case 'n':
					var num string
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
						num = args[i]
					} else {
						num = arg[j+1:]
					}
					if !inboxPlainDigitsRe.MatchString(num) {
						return false
					}
					j = len(arg)
				case 'U':
					// -U[n] takes an optional inline digit count and never consumes the next argv element.
					if j+1 < len(arg) {
						if !inboxPlainDigitsRe.MatchString(arg[j+1:]) {
							return false
						}
						j = len(arg)
					}
				case 'M', 'C':
					// -M[n%] / -C[n%] take an optional inline similarity threshold and never consume the next argv element.
					if j+1 < len(arg) {
						if !inboxGitSimPctRe.MatchString(arg[j+1:]) {
							return false
						}
						j = len(arg)
					}
				case 'S', 'G':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'L':
					var lval string
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
						lval = args[i]
					} else {
						lval = arg[j+1:]
					}
					idx := strings.LastIndex(lval, ":")
					if idx < 0 || idx+1 >= len(lval) {
						return false
					}
					if !n.inboxGitPathspecAllowed(lval[idx+1:], gitCwd, false) {
						return false
					}
					j = len(arg)
				default:
					// Rejects -O (orderfile) and unknown short flags.
					return false
				}
			}
			continue
		}
		if afterEnd {
			if !n.inboxGitPathspecAllowed(arg, gitCwd, false) {
				return false
			}
		} else {
			if !n.inboxGitOperandAllowed(arg, gitCwd, false) {
				return false
			}
		}
	}
	_ = sub
	return true
}

func inboxCheckGitBranch(args []string) bool {
	hasList := false
	posCount := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			posCount += len(args) - i - 1
			break
		}
		if strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--list":
				if inline {
					return false
				}
				hasList = true
			case "--all", "--remotes", "--verbose", "--show-current",
				"--color", "--no-color", "--abbrev", "--no-abbrev",
				"--column", "--no-column", "--ignore-case", "--omit-empty",
				"--merged", "--no-merged":
			case "--contains", "--no-contains", "--points-at", "--sort", "--format":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				// Explicitly rejects --delete, --move, --copy, --force, --set-upstream-to, etc.
				return false
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'l':
					hasList = true
				case 'a', 'r', 'v', 'i':
				default:
					// Rejects -d, -D, -m, -M, -c, -C, -f, -u, etc.
					return false
				}
			}
			continue
		}
		posCount++
	}
	// Without -l/--list, positional arguments create a branch.
	return posCount == 0 || hasList
}

func inboxCheckGitTag(args []string) bool {
	if len(args) == 0 {
		return true
	}
	hasList := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--list":
				if inline {
					return false
				}
				hasList = true
			case "--color", "--no-color", "--column", "--no-column", "--ignore-case", "--merged", "--no-merged":
			case "--sort", "--format", "--contains", "--no-contains", "--points-at":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				// Rejects --annotate, --sign, --delete, --force, --message, --file, --verify, etc.
				return false
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'l':
					hasList = true
				case 'i':
				case 'n':
					j = len(arg) // optional line count -n1
				default:
					return false
				}
			}
			continue
		}
	}
	return hasList
}

func inboxCheckGitSymbolicRef(args []string) bool {
	posCount := 0
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") {
			switch arg {
			case "-q", "--quiet", "--short", "--no-recurse", "--recurse":
			default:
				// Rejects -d, --delete, -m.
				return false
			}
			continue
		}
		posCount++
	}
	return posCount <= 1
}

func (n *Node) inboxCheckGitGrep(args []string, gitCwd string) bool {
	var preDashDash, postDashDash []string
	afterEnd := false
	seenOperand := false
	hasPattern := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--no-index", "--open-files-in-pager", "--textconv":
				return false
			case "--line-number", "--column", "--ignore-case", "--word-regexp", "--invert-match",
				"--files-with-matches", "--files-without-match", "--name-only", "--count",
				"--only-matching", "--extended-regexp", "--basic-regexp", "--perl-regexp",
				"--fixed-strings", "--cached", "--untracked", "--no-exclude-standard",
				"--heading", "--break", "--full-name", "--show-function", "--function-context",
				"--quiet", "--null", "--color", "--no-color", "--all-match", "--and", "--or", "--not":
			case "--max-depth", "--max-count", "--after-context", "--before-context", "--context", "--threads":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !inboxPlainDigitsRe.MatchString(val) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'n', 'i', 'w', 'v', 'l', 'L', 'c', 'o', 'E', 'G', 'P', 'F', 'I', 'p', 'W', 'q', 'z', 'h', 'H':
				case 'e':
					hasPattern = true
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'A', 'B', 'C', 'm':
					var num string
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
						num = args[i]
					} else {
						num = arg[j+1:]
					}
					if !inboxPlainDigitsRe.MatchString(num) {
						return false
					}
					j = len(arg)
				default:
					// Rejects -O (open in pager), -f (pattern file), and unknown flags.
					return false
				}
			}
			continue
		}
		if afterEnd {
			postDashDash = append(postDashDash, arg)
			continue
		}
		seenOperand = true
		preDashDash = append(preDashDash, arg)
	}
	revs := preDashDash
	if !hasPattern {
		if len(preDashDash) == 0 {
			return false
		}
		// The first positional argument before "--" (when -e was not supplied) is the search pattern.
		revs = preDashDash[1:]
	}
	// Any remaining positional operand before "--" is a tree/rev/object; route through Layer 3.
	for _, op := range revs {
		if !n.inboxGitOperandAllowed(op, gitCwd, true) {
			return false
		}
	}
	if len(postDashDash) == 0 {
		return n.inboxReadOnlyContentSearchPathAllowed(gitCwd, gitCwd, true)
	}
	for _, p := range postDashDash {
		if !n.inboxGitPathspecAllowed(p, gitCwd, true) {
			return false
		}
		if !n.inboxReadOnlyContentSearchPathAllowed(p, gitCwd, true) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckGitBlame(args []string, gitCwd string) bool {
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--contents", "--ignore-revs-file":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if inboxHasCredentialSegment(val) || !n.inboxReadOnlyPathAllowed(val, gitCwd, false) {
					return false
				}
			case "--porcelain", "--line-porcelain", "--incremental", "--show-email", "--show-name",
				"--show-number", "--show-stats", "--root", "--long", "--suppress", "--first-parent",
				"--reverse", "--color-lines", "--color-by-age", "--score-debug", "--abbrev":
			case "--ignore-rev", "--date":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'b', 'c', 'e', 'f', 'l', 'n', 'p', 's', 't', 'w', 'M', 'C':
				case 'L':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if afterEnd {
			if !n.inboxGitPathspecAllowed(arg, gitCwd, false) {
				return false
			}
		} else {
			if !n.inboxGitOperandAllowed(arg, gitCwd, false) {
				return false
			}
		}
	}
	return true
}

// inboxCheckGitCatFile strictly allowlists single-object read-only cat-file queries (-t, -s, -e, -p, or
// "<type> <object>") and rejects batch/filter modes (--batch, --batch-check, --batch-all-objects,
// --batch-command, --textconv, --filters, --follow-symlinks).
func (n *Node) inboxCheckGitCatFile(args []string, gitCwd string) bool {
	hasModeFlag := false
	afterEnd := false
	var positionals []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") {
			switch arg {
			case "-t", "-s", "-e", "-p":
				if hasModeFlag {
					return false
				}
				hasModeFlag = true
			default:
				return false
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	if hasModeFlag {
		if len(positionals) != 1 {
			return false
		}
		return n.inboxGitOperandAllowed(positionals[0], gitCwd, false)
	}
	if len(positionals) != 2 {
		return false
	}
	switch positionals[0] {
	case "blob", "tree", "commit", "tag":
	default:
		return false
	}
	return n.inboxGitOperandAllowed(positionals[1], gitCwd, false)
}

func (n *Node) inboxCheckGitLsTree(args []string, gitCwd string) bool {
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--long", "--name-only", "--name-status", "--object-only",
				"--full-name", "--full-tree", "--abbrev":
			case "--format":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'd', 'r', 't', 'l', 'z':
				default:
					return false
				}
			}
			continue
		}
		if afterEnd {
			if !n.inboxGitPathspecAllowed(arg, gitCwd, true) {
				return false
			}
		} else {
			if !n.inboxGitOperandAllowed(arg, gitCwd, true) {
				return false
			}
		}
	}
	return true
}

func (n *Node) inboxCheckGitLsFiles(args []string, gitCwd string) bool {
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--cached", "--deleted", "--others", "--ignored", "--stage", "--unmerged",
				"--killed", "--modified", "--full-name", "--directory", "--no-empty-directory",
				"--exclude-standard", "--deduplicate", "--eol", "--abbrev":
			case "--format", "--exclude":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'c', 'd', 'o', 'i', 's', 'u', 'k', 'm', 't', 'v', 'f', 'z':
				case 'x':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if !n.inboxGitPathspecAllowed(arg, gitCwd, true) {
			return false
		}
	}
	return true
}

func (n *Node) inboxCheckGitReadOnlyPlumbing(sub string, args []string, gitCwd string) bool {
	var (
		longBool   map[string]bool // true = inline "=val" permitted (optional value), false = no inline value
		longNum    map[string]bool // requires plain digits (inline or next arg)
		longString map[string]bool // requires arbitrary string value (inline or next arg)
		shortBool  string
		shortNum   string // short flags taking plain digits (inline or next arg)
		shortCount bool   // allow -<N> such as -5
	)
	switch sub {
	case "rev-parse":
		longBool = map[string]bool{
			"--show-toplevel": false, "--show-superproject-working-tree": false,
			"--show-prefix": false, "--show-cdup": false, "--show-object-format": true,
			"--git-dir": false, "--absolute-git-dir": false, "--git-common-dir": false,
			"--is-inside-git-dir": false, "--is-inside-work-tree": false,
			"--is-bare-repository": false, "--is-shallow-repository": false,
			"--abbrev-ref": true, "--short": true, "--symbolic": false,
			"--symbolic-full-name": false, "--verify": false, "--quiet": false,
			"--revs-only": false, "--no-revs": false, "--flags": false, "--no-flags": false,
			"--all": false, "--branches": true, "--tags": true, "--remotes": true,
			"--HEAD": false, "--not": false,
		}
		shortBool = "q"
	case "rev-list":
		longBool = map[string]bool{
			"--count": false, "--all": false, "--branches": true, "--tags": true, "--remotes": true,
			"--first-parent": false, "--merges": false, "--no-merges": false,
			"--min-parents": true, "--max-parents": true, "--reverse": false,
			"--left-right": false, "--left-only": false, "--right-only": false,
			"--cherry-pick": false, "--cherry-mark": false, "--cherry": false, "--boundary": false,
			"--topo-order": false, "--date-order": false, "--author-date-order": false,
			"--ancestry-path": true, "--simplify-by-decoration": false, "--full-history": false,
			"--dense": false, "--sparse": false, "--oneline": false,
			"--abbrev-commit": false, "--no-abbrev-commit": false, "--abbrev": true,
			"--pretty": true, "--header": false, "--parents": false, "--children": false,
			"--timestamp": false, "--objects": false, "--objects-edge": false,
			"--no-walk": true, "--quiet": false,
		}
		longNum = map[string]bool{"--max-count": true, "--skip": true}
		longString = map[string]bool{
			"--since": true, "--after": true, "--until": true, "--before": true,
			"--author": true, "--committer": true, "--grep": true, "--format": true,
		}
		shortBool = "q"
		shortNum = "n"
		shortCount = true
	case "describe":
		longBool = map[string]bool{
			"--dirty": true, "--broken": true, "--all": false, "--tags": false,
			"--contains": false, "--exact-match": false, "--always": false,
			"--first-parent": false, "--long": false, "--abbrev": true,
			"--candidates": true, "--debug": false,
		}
		longString = map[string]bool{"--match": true, "--exclude": true}
	case "merge-base":
		longBool = map[string]bool{
			"--all": false, "--octopus": false, "--is-ancestor": false,
			"--independent": false, "--fork-point": false,
		}
		shortBool = "a"
	case "name-rev":
		longBool = map[string]bool{
			"--tags": false, "--all": false, "--name-only": false,
			"--no-undefined": false, "--always": false,
		}
		longString = map[string]bool{"--refs": true, "--exclude": true}
	case "for-each-ref":
		longBool = map[string]bool{
			"--merged": true, "--no-merged": true, "--ignore-case": false,
			"--omit-empty": false, "--color": true, "--no-color": false,
		}
		longNum = map[string]bool{"--count": true}
		longString = map[string]bool{
			"--format": true, "--sort": true, "--contains": true,
			"--no-contains": true, "--points-at": true,
		}
	case "show-ref":
		longBool = map[string]bool{
			"--head": false, "--heads": false, "--tags": false, "--dereference": false,
			"--hash": true, "--verify": false, "--abbrev": true, "--quiet": false, "--exists": false,
		}
		shortBool = "hdsq"
	default:
		return false
	}

	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch {
			case longNum[key]:
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !inboxPlainDigitsRe.MatchString(val) {
					return false
				}
			case longString[key]:
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				allowInline, ok := longBool[key]
				if !ok || (inline && !allowInline) {
					return false
				}
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if shortCount && inboxGitShortNumRe.MatchString(arg) {
				continue
			}
			for j := 1; j < len(arg); j++ {
				ch := rune(arg[j])
				switch {
				case strings.ContainsRune(shortBool, ch):
				case strings.ContainsRune(shortNum, ch):
					var num string
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
						num = args[i]
					} else {
						num = arg[j+1:]
					}
					if !inboxPlainDigitsRe.MatchString(num) {
						return false
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if afterEnd {
			if !n.inboxGitPathspecAllowed(arg, gitCwd, false) {
				return false
			}
		} else {
			if !n.inboxGitOperandAllowed(arg, gitCwd, false) {
				return false
			}
		}
	}
	return true
}

func (n *Node) inboxCheckGo(args []string, baseCwd string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "version":
		var files []string
		for _, a := range args[1:] {
			switch a {
			case "-m", "-v":
			default:
				if strings.HasPrefix(a, "-") {
					return false
				}
				files = append(files, a)
			}
		}
		for _, f := range files {
			if !n.inboxReadOnlyPathAllowed(f, baseCwd, false) {
				return false
			}
		}
		return true
	case "doc":
		if !n.inboxReadOnlyPathAllowed(baseCwd, baseCwd, false) {
			return false
		}
		posCount := 0
		for _, a := range args[1:] {
			switch a {
			case "-all", "-c", "-cmd", "-short", "-src", "-u":
			default:
				if strings.HasPrefix(a, "-") {
					return false
				}
				if strings.HasPrefix(a, "/") || strings.HasPrefix(a, "~") || strings.Contains(a, "..") {
					return false
				}
				posCount++
			}
		}
		return posCount <= 2
	default:
		return false
	}
}

// inboxReadOnlyPathAllowed is Layer 3: every explicit path operand, path-taking flag value, and implicit search
// directory must pass lark-cli config checks, inboxSecretPathDeniedWithMode (which resolves symlinks before lexical
// clean and blocks sensitive ancestors in recursive mode), readGuarded, searchCovers (when recursive), and
// isInboxExtraForbiddenReadPath.
func (n *Node) inboxReadOnlyPathAllowed(arg, baseCwd string, recursive bool) bool {
	if arg == "" || arg != strings.TrimSpace(arg) || strings.ContainsRune(arg, 0) || truncatedCommandNoteRe.MatchString(arg) {
		return false
	}
	// Reject @response-file operands (e.g. GNU binutils strings @list) and file: URIs fail-closed.
	if strings.HasPrefix(arg, "@") || strings.HasPrefix(strings.ToLower(arg), "file:") {
		return false
	}
	// Reject ~otheruser syntax; allow "~" and "~/..." only when home is known.
	if strings.HasPrefix(arg, "~") && arg != "~" && !strings.HasPrefix(arg, "~/") {
		return false
	}
	if strings.HasPrefix(arg, "~") && n.home == "" {
		return false
	}
	if larkMentionsConfigPath(arg) {
		return false
	}
	if n.inboxSecretPathDeniedWithMode(arg, baseCwd, recursive) {
		return false
	}

	// Build candidate uncleaned paths: if arg starts with "~", validate the uncleaned $HOME expansion and,
	// whenever baseCwd contains a literal "~" entry (or cannot be safely checked), also validate the literal
	// relative path under baseCwd (because Bash does not tilde-expand quoted '~/...' or --flag=~/...).
	var uncleanedList []string
	expanded := inboxExpandHomeUncleaned(arg, n.home)
	if filepath.IsAbs(expanded) {
		uncleanedList = append(uncleanedList, expanded)
		if strings.HasPrefix(arg, "~") {
			if strings.TrimSpace(baseCwd) == "" || !filepath.IsAbs(baseCwd) {
				return false
			}
			if inboxLiteralTildePresent(baseCwd) {
				uncleanedList = append(uncleanedList, inboxJoinUncleaned(baseCwd, arg))
			}
		}
	} else {
		if strings.TrimSpace(baseCwd) == "" || !filepath.IsAbs(baseCwd) {
			return false
		}
		uncleanedList = append(uncleanedList, inboxJoinUncleaned(baseCwd, expanded))
	}

	stateDirs := []string{n.dir, identity.DataDir(n.home)}
	for _, uncleaned := range uncleanedList {
		clean := filepath.Clean(uncleaned)
		if !filepath.IsAbs(uncleaned) || !filepath.IsAbs(clean) {
			return false
		}
		candidates := inboxOriginalAndResolved(clean)
		for _, probe := range []string{uncleaned, clean} {
			real, err := n.realPath(probe)
			if err != nil && (errors.Is(err, errOffLimits) || errors.Is(err, errTooManyLinks)) {
				return false
			}
			if real != "" && !slices.Contains(candidates, real) {
				candidates = append(candidates, real)
			}
		}
		for _, cand := range candidates {
			if larkMentionsConfigPath(cand) {
				return false
			}
			if readGuarded(cand, "", n.home, stateDirs) {
				return false
			}
			if recursive && searchCovers(cand, n.home, stateDirs) {
				return false
			}
			if isInboxExtraForbiddenReadPath(cand, n.home, recursive) {
				return false
			}
		}
	}
	return true
}

// inboxReadOnlyContentSearchPathAllowed runs Layer 3 on a path operand or implicit directory for commands that read
// file contents across directories (rg, grep -r, diff, git grep). If the resolved target is a directory, it walks the
// subtree fail-closed (reusing grepReadsCredentials plus symlink, lark-config, secret-path, and error checks).
func (n *Node) inboxReadOnlyContentSearchPathAllowed(arg, baseCwd string, recursive bool) bool {
	if !n.inboxReadOnlyPathAllowed(arg, baseCwd, recursive) {
		return false
	}
	var uncleanedList []string
	expanded := inboxExpandHomeUncleaned(arg, n.home)
	if filepath.IsAbs(expanded) {
		uncleanedList = append(uncleanedList, expanded)
		if strings.HasPrefix(arg, "~") && inboxLiteralTildePresent(baseCwd) {
			uncleanedList = append(uncleanedList, inboxJoinUncleaned(baseCwd, arg))
		}
	} else {
		if strings.TrimSpace(baseCwd) == "" || !filepath.IsAbs(baseCwd) {
			return false
		}
		uncleanedList = append(uncleanedList, inboxJoinUncleaned(baseCwd, expanded))
	}
	stateDirs := []string{n.dir, identity.DataDir(n.home)}
	for i, uncleaned := range uncleanedList {
		clean := filepath.Clean(uncleaned)
		if !filepath.IsAbs(uncleaned) || !filepath.IsAbs(clean) {
			return false
		}
		target := clean
		for _, probe := range []string{uncleaned, clean} {
			real, err := n.realPath(probe)
			if err != nil && (errors.Is(err, errOffLimits) || errors.Is(err, errTooManyLinks)) {
				return false
			}
			if real != "" {
				target = real
				break
			}
		}
		fi, err := os.Stat(target)
		if err != nil {
			// For a secondary literal "<baseCwd>/~/..." probe when arg started with "~", ENOENT is normal
			// (no literal "~" directory exists in baseCwd); otherwise fail closed.
			if i > 0 && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return false
		}
		if fi.IsDir() && n.inboxContentTreeDenied(target, stateDirs) {
			return false
		}
	}
	return true
}

// inboxContentTreeDenied returns true when a directory tree that a content-search utility would read contains any
// credential-named file, lark-cli config path, Persona space, guarded/secret path, symlink to a sensitive path or
// directory, unreadable entry, or more than grepScanLimit entries.
func (n *Node) inboxContentTreeDenied(dir string, stateDirs []string) bool {
	if grepReadsCredentials(dir) {
		return true
	}
	count := 0
	denied := false
	walkErr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			denied = true
			return fs.SkipAll
		}
		count++
		if count > grepScanLimit {
			denied = true
			return fs.SkipAll
		}
		if credentialName(d.Name()) || larkMentionsConfigPath(p) {
			denied = true
			return fs.SkipAll
		}
		if p != dir {
			if d.IsDir() && identity.SpaceOf(p) != "" {
				denied = true
				return fs.SkipAll
			}
			if readGuarded(p, "", n.home, stateDirs) || isInboxExtraForbiddenReadPath(p, n.home, d.IsDir()) {
				denied = true
				return fs.SkipAll
			}
			if n.inboxSecretPathDeniedWithMode(p, dir, d.IsDir()) {
				denied = true
				return fs.SkipAll
			}
		}
		if d.Type()&fs.ModeSymlink != 0 {
			resolved, rerr := n.realPath(p)
			if rerr != nil || resolved == "" {
				denied = true
				return fs.SkipAll
			}
			if !n.inboxReadOnlyPathAllowed(resolved, dir, false) {
				denied = true
				return fs.SkipAll
			}
			tfi, serr := os.Stat(resolved)
			if serr != nil || tfi.IsDir() {
				denied = true
				return fs.SkipAll
			}
		}
		return nil
	})
	return walkErr != nil || denied
}

var inboxHomeForbiddenFiles = map[string]bool{
	".bashrc": true, ".bash_profile": true, ".bash_login": true, ".bash_logout": true, ".bash_history": true,
	".zshrc": true, ".zprofile": true, ".zlogin": true, ".zlogout": true, ".zshenv": true, ".zsh_history": true,
	".profile": true, ".cshrc": true, ".tcshrc": true, ".kshrc": true, ".sh_history": true, ".history": true,
	".lesshst": true, ".python_history": true, ".node_repl_history": true, ".psql_history": true,
	".mysql_history": true, ".sqlite_history": true, ".gitconfig": true, ".git-credentials": true,
}

func isInboxExtraForbiddenReadPath(cand, home string, recursive bool) bool {
	clean := filepath.Clean(cand)
	lowerSlash := strings.ToLower(filepath.ToSlash(clean))
	if lowerSlash == "/proc" || strings.HasPrefix(lowerSlash, "/proc/") {
		return true
	}
	if lowerSlash == "/sys" || strings.HasPrefix(lowerSlash, "/sys/") {
		return true
	}
	if (lowerSlash == "/dev" || strings.HasPrefix(lowerSlash, "/dev/")) && lowerSlash != "/dev/null" {
		return true
	}
	if recursive && clean == "/" {
		return true
	}
	if home == "" {
		return false
	}
	homeClean := filepath.Clean(home)
	homes := []string{homeClean}
	if realHome := realPath(homeClean); realHome != "" && realHome != homeClean {
		homes = append(homes, realHome)
	}
	for _, h := range homes {
		if !within(clean, h) {
			continue
		}
		if clean == h {
			if recursive {
				return true
			}
			continue
		}
		rel, err := filepath.Rel(h, clean)
		if err != nil || rel == "." {
			return recursive
		}
		relSlash := filepath.ToSlash(rel)
		top, rest, hasRest := strings.Cut(relSlash, "/")
		if top == ".config" {
			// Block ~/.config as a recursive root and direct access under ~/.config.
			return true
		}
		if !hasRest && rest == "" && inboxHomeForbiddenFiles[strings.ToLower(top)] {
			return true
		}
	}
	return false
}
