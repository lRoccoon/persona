package node

// Whether an Agent session already found on disk belongs in what this node tells the hub of its Agent work: the
// session list (sessions_offline.go's scanOffline, for Claude; codex_registry.go's codexSessionsIn, for Codex) and,
// built from the same facts, a search over everything the node has ever read (step 2 of #757). The checks below are
// exactly the ones scanOffline and codexSessionsIn always ran inline, pulled out so both can share them with a
// search that has no 80/100/1000-row list to build:
//
//   - another platform's run on this computer (agentFiltered, agentfilters.go) or a program running the Claude Code
//     command line by itself (oneShotRun, claude_oneshot.go) — spared for this node's own assistant conversations
//     (ownPersona.assistantProject), a fork, a runtime's own unlisted session, or (Claude only) a session the Claude
//     Desktop app's sidebar already lists;
//   - a launcher health check's run (isLauncherCheckRun, sessions_offline.go, #2959) or a session the Codex App's
//     approval review opened, not an Agent's (the guardian check, codex_hierarchy.go, codexThreadOriginIn, #5486,
//     #8191);
//   - a session deleted in the Claude Desktop app (claudeDesktopIndex.gone, #8314);
//   - a directory outside this node's session scope (sessionScopeAllows, session_scope.go), the assistant's own
//     directory read as a Codex thread's cwd (identity.IsAssistantDir), or another Persona's assistant conversation
//     on this computer (foreignAssistantRow, foreign_persona.go, #22961);
//   - a blocked Agent folder or Claude config directory, unless the session is kept or the assistant's own
//     (restBlocked, agentdirs.go);
//   - a transcript that never produced any output (a hook probe: no title, no words, read whole).
//
// Deliberately left out, because they decide what a *list* shows rather than whether a session is any Agent's
// conversation at all: the 7-day offline window and the 2 KiB fresh-file grace a just-started transcript gets before
// it is even read (offlineWindow, scanOffline's first pass), and every list's own row cap (the newest 80 of the
// others, 100 of the assistant's own, 1000/300 of Claude Desktop's unarchived/folded sessions, personaStartedSessionsOnly's
// allowance past them). A search over this node's history has none of those; it asks only what is below.

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/transcript"
)

// eligCtx is what one scan of this node's Claude transcripts needs to decide every candidate's eligibility, built
// once per scan (newEligCtx) and handed to each one unchanged. Its maps are never replaced through it, only (for
// desktop's hidden/shown bookkeeping, done by the caller, not here) read: copying eligCtx copies no data, only the
// slice and map headers already shared with the scan that built it.
type eligCtx struct {
	own      func() ownPersona // this node's assistant directories, under every spelling of its data directory (#22961)
	keep     map[string]bool   // the sessions always listed, however old or quiet (the kept conversations; fork's copies are "forked" below)
	forked   map[string]bool   // "Branch to New Chat"'s copies (fork.go): spared the Agent-filter and one-shot-run checks
	unlisted map[string]bool   // a runtime's own sessions it no longer lists (runtimeunlisted.go): spared the one-shot-run check
	desktop  claudeDesktopIndex
	persona  []string // personaProjectDirs: this node's state directory's projects-folder names, Claude's one-shot exemption
	// ownedOnly is personaStartedSessionsOnly: it only widens scanOffline's small-file grace and its row caps for
	// sessions this node started (n.state.ownsLaunch), both list-only concerns the checks below never ask.
	ownedOnly bool
}

// newEligCtx builds the eligibility context for one scan of n's Claude transcripts: keep and forked are the sessions
// scanOffline never leaves out for being quiet or small, unlisted is what a runtime no longer lists of its own, and
// desktop is the Claude Desktop app's current session index (readClaudeDesktopIndex).
func (n *Node) newEligCtx(keep, forked, unlisted map[string]bool, desktop claudeDesktopIndex) eligCtx {
	return eligCtx{
		own: n.lazyOwnPersona(), keep: keep, forked: forked, unlisted: unlisted, desktop: desktop,
		persona: n.personaProjectDirs(), ownedOnly: n.personaStartedSessionsOnly.Load(),
	}
}

// claudeCandidateAllowed is scanOffline's first pass over a Claude transcript not already kept: id's project
// directory is named base, its file is at path. It reports whether the transcript is this node's own assistant
// conversation (assistant: always allowed, counted on its own and spared what follows) and, when it is not, whether
// anything leaves it out before the newest-80 pass ever sees it — another platform's run (agentFiltered) or a
// program running the Claude Code command line by itself (oneShotRun) — unless id is a fork, a runtime's own
// unlisted session, or the Claude Desktop app's sidebar already lists it (inDesktop).
func (n *Node) claudeCandidateAllowed(c eligCtx, id, base, path string, st os.FileInfo, inDesktop bool) (assistant, ok bool) {
	if c.own().assistantProject(base) {
		return true, true
	}
	if !c.forked[id] && n.agentFiltered("claude", path) {
		return false, false
	}
	if !c.forked[id] && !c.unlisted[id] && !inDesktop && n.oneShotRun(id, base, path, st, c.persona) {
		return false, false
	}
	return false, true
}

// claudeAgentEligible is scanOffline's second pass, once a candidate has a place among the newest counted (deciding
// that is the caller's own cap, not asked here): m is its already-read metadata, assistant is what
// claudeCandidateAllowed found for it, and desktopBucket is whether the Claude Desktop app's sidebar lists it (so it
// is counted on its own, not toward the newest 80 or the assistant's 100). It reports the title and the directory
// the session is listed under (resolved the way scanOffline always has) and whether the transcript at path belongs
// in this node's Agent work at all.
func (n *Node) claudeAgentEligible(c eligCtx, id, path string, st os.FileInfo, m quickMeta, assistant, desktopBucket bool) (title, cwd string, ok bool) {
	if isLauncherCheckRun(path, m) {
		return "", "", false // a launcher health check's run, a hundred a day on each computer (#2959)
	}
	if m.surface == transcript.SurfaceDesktop && c.desktop.DeletedTranscript(id, st.ModTime(), c.keep[id], c.forked[id]) {
		return "", "", false // a session deleted in the desktop app: its entry is gone, its transcript stays (#8314)
	}
	title, cwd = m.title, m.cwd
	if about, ok := c.desktop.About[id]; ok {
		title, cwd = cmp.Or(title, about.Title), cmp.Or(cwd, about.Cwd)
	}
	cwd = n.assistantHome(id, cwd)
	if assistant && !identity.IsAssistantDir(cwd) && !identity.InSpace(cwd) {
		base := filepath.Base(filepath.Dir(path))
		if dir := n.assistantDirOfProject(base); dir != "" {
			cwd = dir
		} else if !isMeetingRoomProject(base) {
			if strings.HasSuffix(base, "-health") {
				cwd = identity.HealthDir(n.home)
			} else if strings.HasSuffix(base, "-assistant") {
				cwd = identity.AssistantDir(n.home)
			}
		}
	}
	if !n.sessionScopeAllows(cwd) {
		return title, cwd, false
	}
	// Another Persona's assistant conversation on this computer: its own node lists it to its own hub (#22961).
	if n.foreignAssistantRow(id, "", cwd, c.own) {
		return title, cwd, false
	}
	// A blocked Agent folder never takes the assistant's own conversations or the sessions the hub keeps out, at rest
	// as in the live list (sessions.go); a blocked Claude config folder still does here.
	if n.restBlocked(id, cwd, c.keep) {
		return title, cwd, false
	}
	// Sessions that never produced output (hook probes): small files read whole with no title and no words. The
	// kept and desktop-counted ones are listed whatever their tail holds (#1163).
	if m.lastText == "" && m.lastTextAt.IsZero() && m.title == "" && !c.keep[id] && !c.forked[id] && !desktopBucket && st.Size() <= quickTail {
		return title, cwd, false
	}
	return title, cwd, true
}

// codexAgentEligible is the check codexSessionsIn (codex_registry.go) runs once a Codex thread resolves to a working
// directory on this computer, wherever that directory came from — its resumed rollout's metadata, or the Codex App's
// own thread row — so both run the same two checks instead of each keeping its own copy: id's transcript or rollout
// is at path (for agentFiltered, "" when there is none to read), and cwd is the directory it resolved to. keep spares
// the sessions the hub keeps from the Agent filter, as every other list and scan does.
//
// Left out, because codexSessionsIn decides them long before a directory is known and they stay exactly where they
// are: whether id is this node's own assistant conversation or another program now has it (isAssistantSessionIn,
// ownedAssistantSource), a program's one-shot run of the Codex CLI (programRun, codex_hierarchy.go), an approval
// review opened for a tool call rather than an Agent (codexThreadOriginIn's guardian, #5486), and a runtime's live
// claim on the thread.
func (n *Node) codexAgentEligible(id, path, cwd string, keep map[string]bool, allowAssistantDir ...bool) bool {
	if n.agentFiltered("codex", path) && !keep[id] { // another platform's runs (agentfilters.go)
		return false
	}
	// A verified child thread of a headless assistant/Space conversation may inherit its parent's assistant
	// directory. The registry passes allowAssistantDir only after checking that parent; ordinary scans keep the
	// exclusion (#29846).
	if identity.IsAssistantDir(cwd) && !(len(allowAssistantDir) > 0 && allowAssistantDir[0]) {
		return false
	}
	return n.sessionScopeAllows(cwd)
}
