package node

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	originInbox = "inbox"
	// inboxLarkRefusal is deliberately actionable: the model has a supported way to finish its turn without sending.
	inboxLarkRefusal = "Inbox conversations cannot make outbound Lark calls directly; use inbox_suggest so the owner can confirm the action."
	// inboxMemoryWriteRefusal tells an Inbox AI twin to record durable conclusions in the knowledge base instead of
	// shared auto-memory, without blocking on an approval card (#21454).
	inboxMemoryWriteRefusal = "Inbox conversations do not write to shared auto-memory; record conclusions in the knowledge base with kb_update instead."
)

// inboxPermissionMode accepts only the manager's dedicated AI-twin field. Missing, Plan and unknown values stay in
// default, preserving the MCP allowlist and rolling-upgrade safety. A live process keeps its existing mode; the latest
// setting applies when a stopped process resumes or a new conversation starts.
func inboxPermissionMode(configured, current string, keepCurrent bool) string {
	if keepCurrent {
		return current
	}
	if configured == proto.ModePlan || !slices.Contains(proto.PermissionModes, configured) {
		return proto.ModeDefault
	}
	return configured
}

// assistantOrigin is the manager-recorded origin for a model call. Session state covers Claude from before process
// start and every resumed conversation; the process record covers Codex while its proc-* key is becoming a thread id.
func (n *Node) assistantOrigin(id string) string {
	origin, _ := n.assistantOriginCwd(id)
	return origin
}

// assistantOriginCwd also returns the trusted directory the assistant process started in. A hook's current cwd may
// have changed since then and must not inherit directory-local assumptions made for the original assistant directory.
func (n *Node) assistantOriginCwd(id string) (string, string) {
	if n.state != nil {
		if st, ok := n.state.get(id); ok && st.Origin != "" {
			return st.Origin, st.Cwd
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	read := func(p *assistantProc) (string, string) {
		if p == nil {
			return "", ""
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.origin, p.cwd
	}
	if p := n.procs[id]; p != nil {
		return read(p)
	}
	if p := n.akeys[id]; p != nil {
		return read(p)
	}
	if p := n.spare; p != nil && p.id == id {
		return read(p)
	}
	for _, p := range n.akeys {
		if p != nil && (p.id == id || p.cx != nil && p.cx.key == id) {
			return read(p)
		}
	}
	return "", ""
}

// inboxReadRules lets an Inbox investigation read the owner's installed Skills and knowledge base. Claude Code checks
// both a requested symlink path and its resolved target, so a linked Skills root or direct child Skill needs both rules.
// Nested links keep the usual permission flow. A comma cannot be carried by the comma-joined --allowedTools value.
func (n *Node) inboxReadRules() []string {
	var skillRoots []string
	if n.home != "" {
		skillRoots = append(skillRoots, filepath.Join(n.home, ".claude", "skills"))
	}
	if n.dir != "" {
		skillRoots = append(skillRoots, filepath.Join(n.dir, "skills"))
	}
	roots := slices.Clone(skillRoots)
	if n.dir != "" {
		roots = append(roots, filepath.Join(n.dir, "data"))
	}
	var rules []string
	add := func(path string) {
		if path == "" || strings.Contains(path, ",") {
			return
		}
		path = filepath.ToSlash(filepath.Clean(path))
		if path[0] != '/' {
			path = "/" + path // a Windows drive path
		}
		rule := "Read(/" + path + "/**)"
		if !slices.Contains(rules, rule) {
			rules = append(rules, rule)
		}
	}
	for _, root := range roots {
		if strings.Contains(root, ",") {
			continue
		}
		add(root)
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			add(resolved)
		}
	}
	// Installed Skills are commonly one symlink per Skill. Resolve just this bounded level rather than walking a Skill's
	// contents: its files may contain unrelated links, which retain the normal approval boundary.
	for _, root := range skillRoots {
		if strings.Contains(root, ",") {
			continue
		}
		entries, _ := os.ReadDir(root)
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink == 0 {
				continue
			}
			resolved, err := filepath.EvalSymlinks(filepath.Join(root, entry.Name()))
			if err != nil {
				continue
			}
			if info, err := os.Stat(resolved); err == nil && info.IsDir() {
				add(resolved)
			}
		}
	}
	return rules
}

// inboxSecretEntry is one secret file/glob or secret directory denied for origin:inbox.
type inboxSecretEntry struct {
	path      string
	directory bool
}

// agySecretNames are the credential/configuration files inside an Antigravity CLI data directory that must never be
// read or modified by an Inbox conversation.
var agySecretNames = []string{
	"antigravity-oauth-token",
	"settings.json",
	"mcp_config.json",
	"hooks.json",
	"conversation_summaries.db",
	"conversation_summaries.db-wal",
	"conversation_summaries.db-shm",
	"conversation_summaries.db-journal",
	"conversation_summaries.db*",
}

// inboxRuntimePolicy is the node-computed isolation policy delivered to the verified built-in Antigravity companion
// when starting or resuming an origin:inbox conversation.
type inboxRuntimePolicy struct {
	DenyReadPaths     []string `json:"deny_read_paths,omitempty"`
	ForbidElicitation bool     `json:"forbid_elicitation"`
	ForceCommandAsk   bool     `json:"force_command_ask"`
}

func (n *Node) inboxSecretDenyEntries(includeAgy bool) []inboxSecretEntry {
	var entries []inboxSecretEntry
	add := func(p string, directory bool) {
		if p != "" {
			entries = append(entries, inboxSecretEntry{path: p, directory: directory})
		}
	}
	if n.dir != "" {
		for _, name := range identity.DataSecrets {
			add(filepath.Join(n.dir, name), false)     // exact rules also make the launch contract explicit
			add(filepath.Join(n.dir, name+"*"), false) // DataSecrets covers backups by their name prefix
		}
		// These primary keys also have exact rules, rather than relying on the suffix globs below.
		for _, name := range []string{"secret.key", "launch.key"} {
			add(filepath.Join(n.dir, name), false)
		}
		for _, glob := range identity.DataCredentialGlobs() {
			add(filepath.Join(n.dir, glob), false)
		}
		for _, dir := range append(slices.Clone(identity.DataSecretDirs), "managers", "run", "extensions/run") {
			add(filepath.Join(n.dir, dir), true)
		}
	}
	if n.home != "" {
		for _, dir := range secretDirs {
			add(filepath.Join(n.home, dir), true)
		}
		for _, name := range secretFiles {
			add(filepath.Join(n.home, name), false)
		}
	}
	claude, codex := n.knownAgentDirs()
	for _, dir := range claude {
		for _, name := range claudeSecretNames {
			add(filepath.Join(dir, name), false)
		}
	}
	for _, dir := range codex {
		for _, name := range codexSecretNames {
			add(filepath.Join(dir, name), false)
		}
	}
	if includeAgy {
		for _, dir := range n.inboxAgyRoots() {
			for _, name := range agySecretNames {
				add(filepath.Join(dir, name), false)
			}
			for _, sub := range []string{agyInboxPolicyDirName, "persona-supervision", "conversations"} {
				add(filepath.Join(dir, sub), true)
			}
			if parent := filepath.Dir(dir); parent != "" && parent != dir {
				add(filepath.Join(parent, "config"), true)
			}
		}
		if n.home != "" {
			add(filepath.Join(n.home, ".gemini", "config"), true)
		}
	}
	return entries
}

// inboxAgyRoots are the Antigravity CLI data directories whose credentials and Persona policy folders are closed to
// an Inbox conversation: the configured one and the default under the home directory.
func (n *Node) inboxAgyRoots() []string {
	var roots []string
	add := func(dir string) {
		if dir = proto.ExpandHome(strings.TrimSpace(dir), n.home); dir != "" && filepath.IsAbs(dir) {
			dir = filepath.Clean(dir)
			if !slices.Contains(roots, dir) {
				roots = append(roots, dir)
			}
		}
	}
	add(n.agyDataRoot())
	if n.home != "" {
		add(filepath.Join(n.home, ".gemini", "antigravity-cli"))
	}
	return roots
}

// agyInboxPolicyDirName is the folder under an Antigravity data directory where the companion writes each Inbox
// conversation's isolated settings (integrations/antigravity/lib/inbox-policy.js, INBOX_POLICY_DIR_NAME).
const agyInboxPolicyDirName = "persona-inbox-policy"

// agyInboxPolicyDirRe is one conversation's folder under agyInboxPolicyDirName, as the companion names it.
var agyInboxPolicyDirRe = lazyre.New(`^inbox-[A-Za-z0-9_.-]{1,120}$`)

// inboxOwnSteps is the one read an Inbox Antigravity conversation has inside the policy folder: the tool outputs
// agy cut short and spilled for it (#24923). agy runs such a conversation with its data directory under
// <agy data>/persona-inbox-policy/inbox-<id>/gemini/antigravity-cli, where brain is a link to the real <agy data>/brain,
// so the notice it shows the model names <that directory>/brain/<conversation>/.system_generated/steps/<N>/output.txt.
// The zero value grants nothing.
type inboxOwnSteps struct {
	conversation string
}

// inboxOwnStepsFor grants the exception to a read or an in-file search asked by the Antigravity conversation itself.
// Every other tool, writes included, keeps the whole policy folder closed.
func inboxOwnStepsFor(runtimeID, sessionID, toolName string) inboxOwnSteps {
	if runtimeID != agyRuntimeID {
		return inboxOwnSteps{}
	}
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "read", "view_file", "read_file", "grep", "grep_search":
	default:
		return inboxOwnSteps{}
	}
	conversation, ok := agyConversationID(sessionID)
	if !ok {
		return inboxOwnSteps{}
	}
	return inboxOwnSteps{conversation: conversation}
}

// inboxPathKey compares paths as the file system does: exactly, except on Windows.
func inboxPathKey(p string) string {
	p = filepath.ToSlash(filepath.Clean(p))
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

// inboxOwnStepsOpen returns the deny patterns that close the policy folder, when candidates (every written and resolved
// form of one requested path) all stay inside this conversation's own steps directory: the written form under a
// conversation's policy folder, and at least one form inside the real <agy data>/brain/<conversation>. A path that
// leaves the directory by "..", names another conversation, or reaches anything else through a link has a form outside
// it and gets nothing, so the caller refuses it as before.
func (n *Node) inboxOwnStepsOpen(own inboxOwnSteps, candidates []string) []string {
	if own.conversation == "" || len(candidates) == 0 {
		return nil
	}
	steps := "/brain/" + own.conversation + "/.system_generated/steps/"
	var realDirs, policyDirs []string
	for _, root := range n.inboxAgyRoots() {
		for _, r := range inboxOriginalAndResolved(root) {
			realDirs = append(realDirs, inboxPathKey(r)+steps)
			policyDirs = append(policyDirs, inboxPathKey(filepath.Join(r, agyInboxPolicyDirName)))
		}
	}
	inReal := func(cand string) bool {
		for _, dir := range realDirs {
			if strings.HasPrefix(cand, dir) && len(cand) > len(dir) {
				return true
			}
		}
		return false
	}
	inPolicy := func(cand string) bool {
		for _, dir := range policyDirs {
			rest, ok := strings.CutPrefix(cand, dir+"/")
			if !ok {
				continue
			}
			name, rest, ok := strings.Cut(rest, "/")
			if !ok || !agyInboxPolicyDirRe.MatchString(name) {
				continue
			}
			if file, ok := strings.CutPrefix(rest, "gemini/antigravity-cli"+steps); ok && file != "" {
				return true
			}
		}
		return false
	}
	reached := false
	for _, cand := range candidates {
		key := inboxPathKey(cand)
		switch {
		case inReal(key):
			reached = true
		case inPolicy(key):
		default:
			return nil
		}
	}
	if !reached {
		return nil
	}
	patterns := make([]string, 0, len(policyDirs))
	for _, dir := range policyDirs {
		patterns = append(patterns, strings.ToLower(dir)+"/**")
	}
	return patterns
}

// inboxSecretDenyRules keeps the bare Inbox Read allow away from credentials. The data names and closed directories
// are the same lists used by the path guard and agent sandbox; the home and agent paths are the path guard's lists too.
// Both written and resolved paths are needed because Claude checks the requested path and its symlink target. These
// are Read rules only: Bash and every outbound or mutation tool retain their ordinary permission flow.
func (n *Node) inboxSecretDenyRules() []string {
	var rules []string
	for _, entry := range n.inboxSecretDenyEntries(false) {
		for _, p := range inboxOriginalAndResolved(entry.path) {
			rule := inboxReadDenyRule(p, entry.directory)
			if rule != "" && !slices.Contains(rules, rule) {
				rules = append(rules, rule)
			}
		}
	}
	return rules
}

// inboxAgySecretDenyPaths extends inboxSecretDenyRules with Antigravity credential/settings paths and returns
// slash-normalized original and EvalSymlinks-resolved patterns (with /** for directories) for both companion-side
// --settings permissions.deny and node-side runtimeAsk hard-deny enforcement.
func (n *Node) inboxAgySecretDenyPaths() []string {
	var patterns []string
	for _, entry := range n.inboxSecretDenyEntries(true) {
		for _, p := range inboxOriginalAndResolved(entry.path) {
			pat := filepath.ToSlash(filepath.Clean(p))
			if pat == "" {
				continue
			}
			if entry.directory {
				pat += "/**"
			}
			if !slices.Contains(patterns, pat) {
				patterns = append(patterns, pat)
			}
		}
	}
	return patterns
}

func (n *Node) inboxRuntimePolicy(cwds ...string) inboxRuntimePolicy {
	patterns := n.inboxAgySecretDenyPaths()
	for _, pat := range n.inboxSharedMemoryDenyPaths(cwds...) {
		if !slices.Contains(patterns, pat) {
			patterns = append(patterns, pat)
		}
	}
	return inboxRuntimePolicy{
		DenyReadPaths:     patterns,
		ForbidElicitation: true,
		ForceCommandAsk:   true,
	}
}

// assistantSharedMemoryDirs returns the assistant's shared auto-memory directories (default profile and any other
// configured profile copies) for the assistant workspace(s) in cwds, n.dir/assistant, and n.home/.persona/assistant.
func (n *Node) assistantSharedMemoryDirs(cwds ...string) []string {
	var dirs []string
	add := func(dir string) {
		if dir == "" {
			return
		}
		dir = filepath.Clean(dir)
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	var candidates []string
	addCwd := func(c string) {
		if c = strings.TrimSpace(c); c != "" && !slices.Contains(candidates, c) {
			candidates = append(candidates, c)
		}
	}
	for _, c := range cwds {
		addCwd(c)
	}
	if n.dir != "" {
		addCwd(filepath.Join(n.dir, "assistant"))
	}
	if n.home != "" {
		addCwd(identity.AssistantDir(n.home))
	}
	for _, cwd := range candidates {
		if !oneMemory(cwd) {
			continue
		}
		key := memoryKey(cwd)
		add(n.memoryDir(cwd))
		for _, p := range n.projectDirs() {
			add(filepath.Join(p, key, "memory"))
		}
	}
	return dirs
}

func (n *Node) inboxSharedMemoryDenyPaths(cwds ...string) []string {
	var patterns []string
	for _, dir := range n.assistantSharedMemoryDirs(cwds...) {
		for _, p := range inboxOriginalAndResolved(dir) {
			pat := filepath.ToSlash(filepath.Clean(p))
			if pat == "" {
				continue
			}
			pat += "/**"
			if !slices.Contains(patterns, pat) {
				patterns = append(patterns, pat)
			}
		}
	}
	return patterns
}

func (n *Node) isInboxSharedMemoryPath(rawPath, baseCwd string, sessionCwds ...string) bool {
	if rawPath == "" {
		return false
	}
	uncleanedList, _ := inboxUncleanedCandidates(rawPath, baseCwd, n.home)
	if len(uncleanedList) == 0 {
		return false
	}
	var candidates []string
	for _, uncleaned := range uncleanedList {
		clean := filepath.Clean(uncleaned)
		for _, c := range inboxOriginalAndResolved(clean) {
			if !slices.Contains(candidates, c) {
				candidates = append(candidates, c)
			}
		}
		for _, probe := range []string{uncleaned, clean} {
			if real, err := n.realPath(probe); err == nil && real != "" && !slices.Contains(candidates, real) {
				candidates = append(candidates, real)
			}
		}
	}
	patterns := n.inboxSharedMemoryDenyPaths(append(slices.Clone(sessionCwds), baseCwd)...)
	for _, cand := range candidates {
		for _, pat := range patterns {
			if inboxDenyPatternMatches(cand, pat) {
				return true
			}
		}
	}
	return false
}

func (n *Node) isInboxSharedMemoryWrite(toolName string, toolInput json.RawMessage, baseCwd string, sessionCwds ...string) bool {
	switch toolName {
	case "Write", "Edit", "MultiEdit", "NotebookEdit":
	default:
		return false
	}
	p := workspaceToolPath(toolName, toolInput)
	if p == "" {
		return false
	}
	return n.isInboxSharedMemoryPath(p, baseCwd, sessionCwds...)
}

func (n *Node) codexPathsTouchSharedMemory(paths []string, grantRoot, cwd, sessionCwd string) bool {
	for _, p := range paths {
		if n.isInboxSharedMemoryPath(p, cwd, sessionCwd) {
			return true
		}
	}
	return grantRoot != "" && n.isInboxSharedMemoryPath(grantRoot, cwd, sessionCwd)
}

func (n *Node) inboxRuntimePermissionMemoryDenied(toolName string, toolInput json.RawMessage, baseCwd, sessionCwd string) bool {
	isBash := strings.EqualFold(strings.TrimSpace(toolName), "bash") || strings.EqualFold(strings.TrimSpace(toolName), "run_command")
	if isBash {
		return false
	}
	if strings.TrimSpace(string(toolInput)) == "" {
		return false
	}
	var v any
	if err := json.Unmarshal(toolInput, &v); err != nil {
		return false
	}
	var paths, cwds, patterns []string
	if collectInboxToolPaths(v, 0, &paths, &cwds, &patterns) {
		return false
	}
	bases := []string{}
	if baseCwd != "" {
		bases = append(bases, baseCwd)
	}
	for _, c := range cwds {
		if n.isInboxSharedMemoryPath(c, baseCwd, sessionCwd) {
			return true
		}
		if resolved, bad := n.resolveInboxBaseDir(c, baseCwd); !bad {
			for _, r := range resolved {
				if r != "" && !slices.Contains(bases, r) {
					bases = append(bases, r)
				}
			}
		}
	}
	if len(bases) == 0 {
		bases = []string{""}
	}
	for _, p := range paths {
		for _, b := range bases {
			if n.isInboxSharedMemoryPath(p, b, sessionCwd) {
				return true
			}
		}
	}
	return false
}

// inboxSecretPathDenied reports whether rawPath (or its resolved symlink target) refers to a credential or secret path
// that origin:inbox conversations must never read or modify.
func (n *Node) inboxSecretPathDenied(rawPath string) bool {
	return n.inboxSecretPathDeniedIn(rawPath, "")
}

// inboxSecretPathDeniedIn is inboxSecretPathDenied resolving relative paths against baseCwd when provided.
func (n *Node) inboxSecretPathDeniedIn(rawPath, baseCwd string) bool {
	return n.inboxSecretPathDeniedWithMode(rawPath, baseCwd, false)
}

func inboxDecodeFileURI(raw string) (decoded string, isFileURI, bad bool) {
	if !strings.HasPrefix(strings.ToLower(raw), "file:") {
		return raw, false, false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", true, true
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return "", true, true
	}
	p := u.Path
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	if strings.TrimSpace(p) == "" {
		return "", true, true
	}
	return filepath.FromSlash(p), true, false
}

// inboxJoinUncleaned concatenates baseCwd and rel WITHOUT calling filepath.Clean so symlink + ".." traversals
// (e.g. /tmp/link/../secret.key where /tmp/link -> ~/.persona/assistant) are evaluated against the filesystem before
// lexical ".." collapse.
func inboxJoinUncleaned(baseCwd, rel string) string {
	if baseCwd == "" {
		return absPath(rel)
	}
	return strings.TrimRight(baseCwd, `/\`) + string(os.PathSeparator) + rel
}

// inboxExpandHomeUncleaned expands "~" and "~/..." (and `~\...` on Windows) against home without calling
// filepath.Join/filepath.Clean, preserving any symlink + ".." components so realPath resolves symlinks before ".." climbs.
func inboxExpandHomeUncleaned(p, home string) string {
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || (filepath.Separator == '\\' && strings.HasPrefix(p, `~\`)) {
		return inboxJoinUncleaned(home, p[2:])
	}
	return p
}

// inboxLiteralTildePresent reports whether baseCwd contains a literal "~" entry (or cannot be safely checked),
// which could cause a quoted "~/..." or literal tool argument to diverge between $HOME/... and <baseCwd>/~/....
func inboxLiteralTildePresent(baseCwd string) bool {
	if strings.TrimSpace(baseCwd) == "" || !filepath.IsAbs(baseCwd) {
		return true
	}
	_, err := os.Lstat(inboxJoinUncleaned(baseCwd, "~"))
	return !errors.Is(err, fs.ErrNotExist)
}

// inboxUncleanedCandidates expands rawPath against home and baseCwd without trimming literal filename whitespace
// or collapsing symlink + ".." segments. When rawPath has leading/trailing whitespace, both the verbatim path
// (what OS file APIs open) and the trimmed variant (what trimming tools open) are checked. When rawPath starts
// with "~" and baseCwd contains a literal "~" entry, both $HOME/... and <baseCwd>/~/... are checked. A non-empty
// relative baseCwd fails closed (bad == true).
func inboxUncleanedCandidates(rawPath, baseCwd, home string) ([]string, bool) {
	if rawPath == "" {
		return nil, false
	}
	variants := []string{rawPath}
	if trimmed := strings.TrimSpace(rawPath); trimmed != rawPath && trimmed != "" {
		variants = append(variants, trimmed)
	}
	var out []string
	add := func(cand string) {
		if cand != "" && !slices.Contains(out, cand) {
			out = append(out, cand)
		}
	}
	anyBad := false
	for _, v := range variants {
		if truncatedCommandNoteRe.MatchString(v) {
			anyBad = true
			continue
		}
		if decoded, isURI, bad := inboxDecodeFileURI(v); isURI {
			if bad {
				anyBad = true
				continue
			}
			v = decoded
		}
		exp := inboxExpandHomeUncleaned(v, home)
		resolveBase := baseCwd
		if filepath.IsAbs(exp) {
			add(exp)
			if strings.HasPrefix(v, "~") {
				if resolveBase == "" {
					if wd, err := os.Getwd(); err == nil && filepath.IsAbs(wd) {
						resolveBase = wd
					} else {
						anyBad = true
						continue
					}
				} else if !filepath.IsAbs(resolveBase) {
					anyBad = true
					continue
				}
				if inboxLiteralTildePresent(resolveBase) {
					add(inboxJoinUncleaned(resolveBase, v))
				}
			}
			continue
		}
		if resolveBase == "" {
			if wd, err := os.Getwd(); err == nil && filepath.IsAbs(wd) {
				resolveBase = wd
			} else {
				anyBad = true
				continue
			}
		} else if !filepath.IsAbs(resolveBase) {
			anyBad = true
			continue
		}
		add(inboxJoinUncleaned(resolveBase, exp))
	}
	return out, anyBad
}

func (n *Node) inboxSecretPathDeniedWithMode(rawPath, baseCwd string, recursive bool) bool {
	return n.inboxSecretPathDeniedFor(inboxOwnSteps{}, rawPath, baseCwd, recursive)
}

// inboxSecretPathDeniedFor is inboxSecretPathDeniedWithMode for a caller that knows which conversation asks: own lets
// that conversation read its own spilled tool outputs and nothing else in the policy folder.
func (n *Node) inboxSecretPathDeniedFor(own inboxOwnSteps, rawPath, baseCwd string, recursive bool) bool {
	if rawPath == "" {
		return false
	}
	uncleanedList, bad := inboxUncleanedCandidates(rawPath, baseCwd, n.home)
	if bad {
		return true
	}
	var candidates []string
	for _, uncleaned := range uncleanedList {
		clean := filepath.Clean(uncleaned)
		if !filepath.IsAbs(uncleaned) || !filepath.IsAbs(clean) {
			return true
		}
		for _, c := range inboxOriginalAndResolved(clean) {
			if !slices.Contains(candidates, c) {
				candidates = append(candidates, c)
			}
		}
		// Resolve symlinks on the UNCLEANED path first so symlink + ".." cannot escape lexical cleaning.
		for _, probe := range []string{uncleaned, clean} {
			if real, err := n.realPath(probe); err != nil {
				if errors.Is(err, errOffLimits) || errors.Is(err, errTooManyLinks) {
					return true
				}
				if real != "" && !slices.Contains(candidates, real) {
					candidates = append(candidates, real)
				}
			} else if real != "" && !slices.Contains(candidates, real) {
				candidates = append(candidates, real)
			}
		}
	}
	patterns := n.inboxAgySecretDenyPaths()
	open := n.inboxOwnStepsOpen(own, candidates)
	for _, cand := range candidates {
		if errors.Is(n.offLimits(cand), errOffLimits) {
			return true
		}
		if recursive && inboxSensitiveVirtualRoot(cand) {
			return true
		}
		for _, pat := range patterns {
			if slices.Contains(open, strings.ToLower(strings.TrimSpace(filepath.ToSlash(pat)))) {
				continue
			}
			if inboxDenyPatternMatches(cand, pat) {
				return true
			}
			if recursive && inboxPathIsAncestorOfPattern(cand, pat) {
				return true
			}
		}
	}
	return false
}

func inboxSensitiveVirtualRoot(candidate string) bool {
	cand := fold(filepath.Clean(candidate))
	return cand == "/" || cand == "/proc" || strings.HasPrefix(cand, "/proc/") || cand == "/sys" || strings.HasPrefix(cand, "/sys/")
}

func inboxPathIsAncestorOfPattern(candidate, pattern string) bool {
	cand := fold(filepath.Clean(candidate))
	pat := strings.ToLower(strings.TrimSpace(filepath.ToSlash(pattern)))
	if cand == "" || pat == "" {
		return false
	}
	target := strings.TrimSuffix(pat, "/**")
	if target == "" {
		return false
	}
	if cand == "/" {
		return strings.HasPrefix(target, "/")
	}
	return target == cand || strings.HasPrefix(target, cand+"/")
}

func inboxDenyPatternMatches(candidate, pattern string) bool {
	cand := fold(filepath.Clean(candidate))
	pat := strings.ToLower(strings.TrimSpace(filepath.ToSlash(pattern)))
	if cand == "" || pat == "" {
		return false
	}
	if strings.HasSuffix(pat, "/**") {
		dir := strings.TrimSuffix(pat, "/**")
		return cand == dir || strings.HasPrefix(cand, dir+"/")
	}
	if strings.Contains(pat, "*") {
		if path.Dir(cand) != path.Dir(pat) {
			return false
		}
		matched, err := path.Match(path.Base(pat), path.Base(cand))
		return err == nil && matched
	}
	return cand == pat
}

func isInboxRecursiveSearchTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "grep", "glob", "grep_search", "find_by_name", "list_dir", "search_files", "find_files", "ripgrep", "fd":
		return true
	}
	return false
}

func isInboxFileOrSearchTool(toolName string) bool {
	if isInboxRecursiveSearchTool(toolName) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "read", "write", "edit", "multiedit", "notebookedit",
		"view_file", "read_file", "write_to_file", "write_file",
		"replace_file_content", "multi_replace_file_content", "edit_file",
		"delete_file", "move_file", "remove_file", "rename_file", "copy_file",
		"notebook_edit", "view_file_outline", "view_code_item":
		return true
	}
	return false
}

func inboxPatternCheck(pat string) (prefix string, denied bool) {
	if pat == "" {
		return "", false
	}
	trimmed := strings.TrimSpace(pat)
	if truncatedCommandNoteRe.MatchString(pat) || (trimmed != pat && truncatedCommandNoteRe.MatchString(trimmed)) {
		return "", true
	}
	norm := strings.ReplaceAll(pat, `\`, "/")
	// Reject any ".." path segment anywhere in a glob pattern (e.g. "../secret.key", "*/../../secret.key", "{../a,b}").
	for _, piece := range strings.FieldsFunc(norm, func(r rune) bool { return r == '/' || r == '{' || r == '}' || r == ',' }) {
		if piece == ".." || strings.TrimSpace(piece) == ".." {
			return "", true
		}
	}
	// Reject character classes [...] containing "/" or before a "/" that could match "." (e.g. "[.][.]/secret.key").
	for i := 0; i < len(norm); i++ {
		if norm[i] != '[' {
			continue
		}
		end := strings.IndexByte(norm[i+1:], ']')
		if end < 0 {
			if strings.ContainsAny(norm[i:], "./") {
				return "", true
			}
			break
		}
		body := norm[i+1 : i+1+end]
		after := norm[i+2+end:]
		if strings.Contains(body, "/") {
			return "", true
		}
		if strings.Contains(after, "/") && (strings.Contains(body, ".") || strings.HasPrefix(body, "^") || strings.HasPrefix(body, "!")) {
			return "", true
		}
		i = i + 1 + end
	}
	// Reject brace expansions {...} containing path separators, "~", or ".." (e.g. "{/Users/.../secret.key,*.md}"),
	// while preserving safe extension braces such as "**/*.{ts,tsx}".
	braceDepth := 0
	for i := 0; i < len(norm); i++ {
		switch norm[i] {
		case '{':
			braceDepth++
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
		default:
			if braceDepth > 0 {
				if norm[i] == '/' || norm[i] == '~' || (norm[i] == '.' && i+1 < len(norm) && norm[i+1] == '.') {
					return "", true
				}
			}
		}
	}
	if braceDepth > 0 && (strings.ContainsAny(norm, "/~") || strings.Contains(norm, "..")) {
		return "", true
	}
	trimmedNorm := strings.TrimSpace(norm)
	if !strings.ContainsAny(norm, "/") && !strings.HasPrefix(norm, "~") && !strings.HasPrefix(trimmedNorm, "~") &&
		!strings.HasPrefix(strings.ToLower(pat), "file:") && !strings.HasPrefix(strings.ToLower(trimmed), "file:") {
		return "", false
	}
	if idx := strings.IndexAny(pat, "*?[{"); idx >= 0 {
		head := pat[:idx]
		if slash := strings.LastIndexAny(head, `/\`); slash >= 0 {
			head = head[:slash+1]
		} else if strings.TrimSpace(head) == "~" {
			return head, false
		} else {
			return "", false
		}
		return head, false
	}
	return pat, false
}

func (n *Node) resolveInboxBaseDir(raw, fallbackBase string) ([]string, bool) {
	if raw == "" {
		return nil, false
	}
	uncleanedList, bad := inboxUncleanedCandidates(raw, fallbackBase, n.home)
	if bad {
		return nil, true
	}
	var out []string
	add := func(cand string) {
		if cand != "" && !slices.Contains(out, cand) {
			out = append(out, cand)
		}
	}
	for _, uncleaned := range uncleanedList {
		clean := filepath.Clean(uncleaned)
		if !filepath.IsAbs(uncleaned) || !filepath.IsAbs(clean) {
			return nil, true
		}
		add(uncleaned)
		add(clean)
		for _, probe := range []string{uncleaned, clean} {
			if real, err := n.realPath(probe); err != nil {
				if errors.Is(err, errOffLimits) || errors.Is(err, errTooManyLinks) {
					return nil, true
				}
				add(real)
			} else {
				add(real)
			}
		}
	}
	return out, false
}

func (n *Node) inboxRuntimePermissionSecretDenied(toolName string, toolInput json.RawMessage, baseCwd string) bool {
	return n.inboxRuntimePermissionSecretDeniedFor(inboxOwnSteps{}, toolName, toolInput, baseCwd)
}

// inboxRuntimePermissionSecretDeniedFor is inboxRuntimePermissionSecretDenied with the asking conversation's own
// spilled tool outputs readable (inboxOwnStepsFor decides whether the tool gets that).
func (n *Node) inboxRuntimePermissionSecretDeniedFor(own inboxOwnSteps, toolName string, toolInput json.RawMessage, baseCwd string) bool {
	isBash := strings.EqualFold(strings.TrimSpace(toolName), "bash") || strings.EqualFold(strings.TrimSpace(toolName), "run_command")
	if isBash {
		return false
	}
	fileOrSearch := isInboxFileOrSearchTool(toolName)
	recursive := isInboxRecursiveSearchTool(toolName)
	baseDirs, badBase := n.resolveInboxBaseDir(baseCwd, "")
	if badBase {
		return true
	}
	var v any
	if strings.TrimSpace(string(toolInput)) == "" {
		if recursive {
			return len(baseDirs) == 0 || n.inboxSecretPathDeniedFor(own, baseCwd, baseCwd, true)
		}
		return false
	}
	if err := json.Unmarshal(toolInput, &v); err != nil {
		return true // fail closed on malformed tool input in inbox mode
	}
	var paths, cwds, patterns []string
	if overflow := collectInboxToolPaths(v, 0, &paths, &cwds, &patterns); overflow {
		return true // fail closed on deeply nested payloads
	}
	if !fileOrSearch && len(paths) == 0 && len(cwds) == 0 && len(patterns) == 0 {
		return false
	}
	fallbackBases := slices.Clone(baseDirs)
	if len(fallbackBases) == 0 {
		fallbackBases = []string{baseCwd}
	}
	searchCwds := []string{}
	addBase := func(dst *[]string, cand string) {
		if cand != "" && !slices.Contains(*dst, cand) {
			*dst = append(*dst, cand)
		}
	}
	for _, c := range cwds {
		if c == "" {
			continue
		}
		for _, fb := range fallbackBases {
			if n.inboxSecretPathDeniedFor(own, c, fb, recursive) {
				return true
			}
			resolved, bad := n.resolveInboxBaseDir(c, fb)
			if bad {
				return true
			}
			for _, r := range resolved {
				addBase(&searchCwds, r)
			}
		}
	}
	for _, b := range baseDirs {
		addBase(&searchCwds, b)
	}
	if len(searchCwds) == 0 {
		searchCwds = []string{""}
	}
	if recursive && len(paths) == 0 {
		if len(baseDirs) == 0 && len(cwds) == 0 {
			return true // fail closed when recursive search omits both path and cwd
		}
		for _, c := range searchCwds {
			for _, fb := range fallbackBases {
				if c != "" && n.inboxSecretPathDeniedFor(own, c, fb, true) {
					return true
				}
			}
		}
	}
	patternBases := slices.Clone(searchCwds)
	for _, p := range paths {
		for _, c := range searchCwds {
			if n.inboxSecretPathDeniedFor(own, p, c, recursive) {
				return true
			}
			resolved, bad := n.resolveInboxBaseDir(p, c)
			if bad {
				return true
			}
			for _, r := range resolved {
				addBase(&patternBases, r)
			}
		}
	}
	for _, pat := range patterns {
		prefix, denied := inboxPatternCheck(pat)
		if denied {
			return true
		}
		if prefix != "" {
			for _, b := range patternBases {
				if n.inboxSecretPathDeniedFor(own, prefix, b, true) {
					return true
				}
			}
		}
	}
	return false
}

func appendInboxStringOrSlice(val any, out *[]string) bool {
	switch x := val.(type) {
	case string:
		if x != "" {
			*out = append(*out, x)
		}
		return true
	case []any:
		allStrings := true
		for _, item := range x {
			if s, ok := item.(string); ok {
				if s != "" {
					*out = append(*out, s)
				}
			} else {
				allStrings = false
			}
		}
		return allStrings
	}
	return false
}

func collectInboxToolPaths(v any, depth int, paths, cwds, patterns *[]string) bool {
	if depth > 8 {
		return true
	}
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			switch strings.ReplaceAll(strings.ToLower(k), "_", "") {
			case "filepath", "filepaths", "notebookpath", "path", "paths", "absolutepath", "targetfile",
				"directorypath", "directories", "searchpath", "searchpaths", "searchdirectory",
				"source", "destination", "target", "targets",
				"filename", "file", "files", "dir", "directory", "uri", "fileuri",
				"root", "rootdir", "rootpath":
				if !appendInboxStringOrSlice(val, paths) {
					if collectInboxToolPaths(val, depth+1, paths, cwds, patterns) {
						return true
					}
				}
			case "cwd", "workdir", "workingdirectory":
				if !appendInboxStringOrSlice(val, cwds) {
					if collectInboxToolPaths(val, depth+1, paths, cwds, patterns) {
						return true
					}
				}
			case "pattern", "glob", "include":
				if !appendInboxStringOrSlice(val, patterns) {
					if collectInboxToolPaths(val, depth+1, paths, cwds, patterns) {
						return true
					}
				}
			default:
				if collectInboxToolPaths(val, depth+1, paths, cwds, patterns) {
					return true
				}
			}
		}
	case []any:
		for _, item := range x {
			if collectInboxToolPaths(item, depth+1, paths, cwds, patterns) {
				return true
			}
		}
	}
	return false
}

// inboxOriginalAndResolved includes a missing path's physical form too: EvalSymlinks resolves its deepest existing
// parent and the missing suffix is then restored. This does not read the path's contents.
func inboxOriginalAndResolved(path string) []string {
	path = filepath.Clean(path)
	paths := []string{path}
	current, suffix := path, []string{}
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			if resolved != path {
				paths = append(paths, resolved)
			}
			return paths
		}
		parent := filepath.Dir(current)
		if parent == current {
			return paths
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
}

func inboxReadDenyRule(path string, directory bool) string {
	if path == "" {
		return ""
	}
	path = filepath.ToSlash(filepath.Clean(path))
	if path[0] != '/' {
		path = "/" + path // a Windows drive path
	}
	if directory {
		path += "/**"
	}
	return "Read(/" + path + ")"
}

// inboxLarkOutbound says whether a parsed command can make a Lark change or is too opaque to prove read-only. It runs
// before configured allows, bypass-safe bot send/reply, and phone confirmation: none of those is an Inbox confirmation.
func inboxLarkOutbound(cfg proto.AssistantLark, v larkVerdict, command string) bool {
	for _, c := range v.calls {
		if !larkCallRead(cfg.Gates, c) {
			return true
		}
	}
	if v.cliWrite || v.unknown {
		return true
	}
	if _, write := gateWrite(cfg.Gates, command); write {
		return true
	}
	// A command substitution or unparsed fragment associated with a gated call cannot be shown to be read-only.
	return (v.unsure || v.unparsed) && (len(v.calls) > 0 || larkCLIRe.MatchString(command))
}
