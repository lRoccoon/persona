package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// Guest conversations (the hub's assistant/guest.go, docs/assistant/assistant.md ("Guest conversations")): an assistant conversation that
// answers someone else for the user. It runs on Claude Code (no other agent or runtime), never in the warm spare, and its
// process has no built-in tools (--tools "") and none of the owner's Claude Code setup (guestSettingArgs,
// guestSettingsFile: no user settings, CLAUDE.md or AGENTS.md files, rules or auto memory). It loads only Persona's MCP
// server (strict MCP config, no user's or extensions' servers), and only its own tools. The hub lists and runs only those
// for it and gives it no live snapshot; the tools it has are kept in its sessionState.Guest.
// Guest tool bounds and admission rules live in the node-free
// sessionexec/assistant core (W9-D5).
const maxMeetingGuestTools = assistant.GuestMaxMeetingTools

// meetingGuestDefaultBuiltinTools is the default read-only web search built-in exposed to Claude Code meeting
// rooms; WebFetch is added only when the hub explicitly grants guest.web_read=true.
// Local filesystem, shell, edit, agent, and skill tools remain stripped.
const (
	meetingGuestDefaultBuiltinTools = assistant.MeetingGuestDefaultBuiltinTools
	meetingGuestWebReadBuiltinTools = assistant.MeetingGuestWebReadBuiltinTools
)

// checkGuestToolsForKind validates guest tool count and identifier shape.
func checkGuestToolsForKind(kind string, tools []string) error {
	return assistant.CheckGuestToolsForKind(kind, tools)
}

// guestParams is assistant.send's guest: the tools of Persona's it may use, its kind ("" an extension's,
// guestMeeting a meeting's room), and for meeting rooms whether read-only web built-ins are enabled.
type guestParams struct {
	Tools   []string `json:"tools"`
	Kind    string   `json:"kind,omitempty"`
	WebRead *bool    `json:"web_read,omitempty"`
}

// guestRuntimePolicy is the engine-agnostic isolation contract forwarded to an attested runtime advertising
// caps.guest_isolation on session.start and session.send (#20011).
type guestRuntimePolicy = agentexec.GuestPolicy

// guestMeeting is the kind of a meeting's room conversation (docs/assistant/meeting-minutes.md "The room
// conversation"): its own directory below the guest-meeting state directory, and, as every guest, nothing of the
// owner's Claude Code setup in any of its processes (guestSettingArgs).
const guestMeeting = assistant.GuestMeeting

// guestVisitor is the runtime guest_policy.kind used to isolate a visitor session on a caps.guest_isolation runtime.
const guestVisitor = assistant.GuestVisitor

// guestVisitorAgentRoom marks beginGuestStart tokens issued for a visitor-spawned Agent (session.start) so
// attestSessionGuest persists Visitor=true without setting RuntimeAssistant=true.
const guestVisitorAgentRoom = "visitor_agent"

func guestRuntimeKind(kind string) string { return assistant.GuestRuntimeKind(kind) }
func withGuest(ctx context.Context, tools []string) context.Context {
	return withGuestKind(ctx, tools, "")
}
func withGuestKind(ctx context.Context, tools []string, kind string) context.Context {
	return withGuestSpec(ctx, tools, kind, nil)
}
func withGuestSpec(ctx context.Context, tools []string, kind string, webRead *bool) context.Context {
	return nodekit.WithGuestSpec(ctx, tools, kind, webRead)
}
func guestFrom(ctx context.Context) []string     { return nodekit.GuestToolsFrom(ctx) }
func guestKindFrom(ctx context.Context) string   { return nodekit.GuestKindFrom(ctx) }
func guestWebReadFrom(ctx context.Context) *bool { return nodekit.GuestWebReadFrom(ctx) }
func meetingWebReadAllowed(kind string, webRead *bool) bool {
	return assistant.MeetingWebReadAllowed(kind, webRead)
}

type newIDKey struct{}

// withNewID asks ctx's assistant.send for a new conversation to start it under id (new_session_id).
func withNewID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, newIDKey{}, id)
}
func newIDFrom(ctx context.Context) string { id, _ := ctx.Value(newIDKey{}).(string); return id }

// knowsConversation: the node has conversation id already (a process, or its transcript): a start under it is that
// conversation, not a second one. A state alone is not: a guest's is written before its first process starts, and
// one that failed to start left nothing to resume; its start asked again starts it.
func (n *Node) knowsConversation(id string) bool {
	return n.localSessionProc(id) != nil || n.transcriptPath(id) != ""
}
func (n *Node) localSessionProc(id string) *assistantProc {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.processes.Session(id)
}

// errGuestAgent refuses a guest conversation anything but Claude Code on the CLI.
var errGuestAgent = errors.New("a guest conversation runs on Claude Code only (its built-in tools can be taken away there)")

// assistantGuestPrepare makes a guest conversation's directory and writes only its instructions there. A meeting's
// room (kind meeting) gets a directory of its own below the guest-meeting state directory; the answer then says the
// node starts rooms ("kind", "start_ids": a start under a given session id), which a hub needs before it opens one:
// an older node answers neither.
func (n *Node) assistantGuestPrepare(params json.RawMessage) (any, error) {
	reply, err := nodeassistant.W122GuestPrepare(w122GuestDeps{n: n}, params)
	if err != nil {
		return nil, err
	}
	if reply.Meeting() {
		return map[string]any{
			"cwd": reply.Cwd(), "kind": reply.Kind(), "start_ids": reply.StartIDs(),
			"max_tools": reply.MaxTools(), "web_read": reply.WebRead(),
		}, nil
	}
	return map[string]any{"cwd": reply.Cwd()}, nil
}

var uuidRe = assistant.UUIDPattern

// assistantGuestDelete removes a meeting's room (assistant.guest_delete {dir, session_id}, at its transcript's cut or
// with its recording): its process, its transcript and every file saved for it in its directory. Only a room's: the
// session must be a meeting guest of this node, or (its state gone) have its transcript under the room's directory's
// project; anything else is refused. Removing what is gone already is not an error.
func (n *Node) assistantGuestDelete(params json.RawMessage) (any, error) {
	return n.assistantGuestDeleteCtx(context.Background(), params)
}
func (n *Node) assistantGuestDeleteCtx(ctx context.Context, params json.RawMessage) (any, error) {
	if err := nodeassistant.W122GuestDeleteRoom(w122GuestDeps{n: n}, ctx, params); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": true}, nil
}

// claudeProjectName is the name Claude Code gives the projects folder of the conversations run in dir.
func claudeProjectName(dir string) string { return nodeassistant.W122GuestClaudeProjectName(dir) }
func (n *Node) guestKindOf(id string) string {
	return nodeassistant.W122GuestKindOf(w122GuestDeps{n: n}, id)
}

// roomState: st is a meeting's room: its kind says so, or, a record that lost its kind (kept by a manager that did not
// store it), its directory is a room's.
func (n *Node) roomState(st sessionState) bool { return n.roomStateIn(st, nil) }
func (n *Node) roomStateIn(st sessionState, pass *codexListPass) bool {
	return st.GuestKind == guestMeeting ||
		(st.GuestKind == "" || st.GuestKind == "revoked") && pass.guestDirs().room(n, st.Cwd)
}
func (n *Node) guestSessionInfo(id, fallbackCwd string) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	return n.guestSessionInfoLookup(id, fallbackCwd, true, nil)
}
func (n *Node) guestSessionInfoFast(id, fallbackCwd string) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	return n.guestSessionInfoLookup(id, fallbackCwd, false, nil)
}

// awaitStateLoaded waits for initial hub state loading to finish before evaluating guest/assistant identity
// on mutating or tool-serving RPCs. If the initial hub state load failed and reloadState is retrying, it fails
// closed until stateReady closes rather than proceeding with empty session state.
func (n *Node) awaitStateLoaded(ctx context.Context) error {
	if n == nil || n.state == nil {
		return nil
	}
	if n.state.isLoading() {
		if err := n.state.loaded(ctx); err != nil {
			return err
		}
	}
	return nodekit.AwaitStateChannels(ctx, n.stateReady, n.stateMissed)
}
func (n *Node) checkAgentVisitor(ctx context.Context, resume, given, cwd string, marked bool) (bool, error) {
	return nodeassistant.W122GuestCheckAgentVisitor(w122GuestDeps{n: n}, ctx, resume, given, cwd, marked, errGuestAgent, errRoomRecord)
}

// guestDirMemo keeps guest-directory answers by working directory and root spellings by kind for one list pass.
// A nil memo uses current filesystem results.
type guestDirMemo struct {
	pass *codexListPass
	seen map[guestDirKey]bool
	memo assistant.GuestDirMemo
}
type guestDirKey struct{ name, cwd string }

func (m *guestDirMemo) room(n *Node, cwd string) bool {
	return m.of(n, "guest-meeting", cwd, meetingRoomCwdIn)
}
func (m *guestDirMemo) ext(n *Node, cwd string) bool { return m.of(n, "guest", cwd, extensionGuestDir) }

// of runs the full check only when cwd could be under a guest root, with links resolved on either side.
func (m *guestDirMemo) of(n *Node, name, cwd string, check func(string, []string, *codexListPass) bool) bool {
	cwd = proto.ExpandHome(strings.TrimSpace(cwd), n.home)
	if cwd == "" {
		return false
	}
	var pass *codexListPass
	var inner *assistant.GuestDirMemo
	if m != nil {
		if v, ok := m.seen[guestDirKey{name, cwd}]; ok {
			return v
		}
		pass, inner = m.pass, &m.memo
	}
	v := inner.Match(name, cwd, pass.ownPersona(n).dirs, guestPathResolver(pass), identity.NodePath, func(c string, bases []string) bool { return check(c, bases, pass) })
	if m != nil {
		m.seen[guestDirKey{name, cwd}] = v
	}
	return v
}
func (n *Node) guestSessionInfoLookup(id, fallbackCwd string, lookDisk bool, pass *codexListPass) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	return nodeassistant.W122GuestResolveSession(w122GuestDeps{n: n, pass: pass, lookDisk: lookDisk}, subagentSep, id, fallbackCwd)
}
func (n *Node) validateGuestRuntimePolicy(isRoom bool, kind string, tools []string, cwd string) error {
	return nodeassistant.W122GuestValidateRuntimePolicy(w122GuestDeps{n: n}, isRoom, kind, tools, cwd, errRoomRecord, errGuestAgent)
}
func guestPathCaseFold() bool       { return nodeassistant.W122GuestPathFold() }
func foldGuestPath(p string) string { return nodeassistant.W122GuestFoldPath(p) }
func guestPathResolver(pass *codexListPass) assistant.PathResolver {
	if pass == nil {
		return nodeassistant.W122GuestDefaultPathResolver()
	}
	return nodeassistant.W122GuestPathResolver(func(path string) string { return workspaceDiskCaseIn(path, pass) }, pass.realPath)
}
func (n *Node) isOwnerAssistantOrSpacePath(cwd string) bool {
	return nodeassistant.W122GuestOwnerAssistantOrSpacePath(cwd, n.ownPersonaOf().dirs, realPath, guestPathResolver(nil))
}
func pathEqualOrUnder(candidate, target string) bool {
	return nodeassistant.W122GuestPathEqualOrUnder(candidate, target)
}

// guestExtensionCwd reports whether cwd is (or is nested inside) this node's extension guest directory (.persona/guest
// in any state root spelling), matching lexical, symlink-resolved, and case-folded paths on macOS/Windows.
func (n *Node) guestExtensionCwd(cwd string) bool {
	return (*guestDirMemo)(nil).ext(n, cwd)
}
func extensionGuestDir(cwd string, bases []string, pass *codexListPass) bool {
	return nodeassistant.W122GuestExtensionGuestDir(cwd, bases, guestPathResolver(pass))
}
func (n *Node) checkGuestCwd(isRoom bool, cwd string) error {
	return nodeassistant.W122GuestCheckCwd(w122GuestDeps{n: n}, isRoom, cwd, errRoomRecord, errGuestAgent)
}
func (n *Node) guestCaller(c net.Conn) bool {
	return nodeassistant.W122GuestCaller(w122GuestDeps{n: n}, c)
}
func (n *Node) guestOrUnloadedAssistantSockCaller(ctx context.Context, c net.Conn) bool {
	return nodeassistant.W122GuestOrUnloadedCaller(w122GuestDeps{n: n}, ctx, c)
}
func (n *Node) localGuestLauncherBootstrap(ctx context.Context, c net.Conn, launcherName string) (*assistantProc, bool) {
	p, ok := nodeassistant.W122GuestLauncherBootstrap(w122GuestDeps{n: n}, ctx, c, launcherName)
	if !ok {
		return nil, false
	}
	return p.Raw().(*assistantProc), true
}
func (n *Node) isMeetingRoomTranscriptPath(src string) bool {
	return n.isMeetingRoomTranscriptPathIn(src, nil)
}
func (n *Node) isMeetingRoomTranscriptPathIn(src string, pass *codexListPass) bool {
	_, meeting := n.guestTranscriptPathIn(src, pass)
	return meeting
}
func (n *Node) isGuestTranscriptPath(src string) bool { return n.isGuestTranscriptPathIn(src, nil) }
func (n *Node) isGuestTranscriptPathIn(src string, pass *codexListPass) bool {
	guest, _ := n.guestTranscriptPathIn(src, pass)
	return guest
}
func (n *Node) guestTranscriptPathIn(src string, pass *codexListPass) (guest, meeting bool) {
	return guestTranscriptPath(src, guestPathCaseFold(), func() ownPersona { return pass.ownPersona(n) })
}
func guestTranscriptPath(src string, fold bool, own func() ownPersona) (guest, meeting bool) {
	return nodeassistant.W122GuestTranscriptPath(src, fold, func() nodeassistant.W122GuestProjectMarkers {
		persona := own()
		return nodeassistant.NewW122GuestProjectMarkers(persona.meetingProjects, persona.guestProjects)
	})
}
func (n *Node) roomCwd(cwd string) bool { return (*guestDirMemo)(nil).room(n, cwd) }
func meetingRoomCwdIn(cwd string, bases []string, pass *codexListPass) bool {
	return nodeassistant.W122GuestMeetingRoomCwdIn(cwd, bases, guestPathResolver(pass))
}

// errRoomRecord refuses to run a meeting's room whose record lost its tools: without them its process would get the
// assistant's.
var errRoomRecord = errors.New("this meeting's room lost its record on this computer: it does not run without it")

// guestSettingArgs are what every guest's process runs with besides its tool flags, so that only its own CLAUDE.md
// (the guest's, or a room's meeting CLAUDE.md) and what the node passes itself reach the model
// (docs/assistant/assistant.md "Guest conversations", docs/assistant/meeting-minutes.md "Nothing of the owner's Claude
// Code setup"): only the project's settings sources (never the user's: their CLAUDE.md, rules, auto memory, hooks,
// output style, plugins and permissions), and the guest's own --settings (guestSettingsFile), which carries the
// launcher's environment and excludes every CLAUDE.md, AGENTS.md and .claude/rules of the directories above the
// guest's (~/CLAUDE.md, ~/.claude/rules...), which the project source would load too.
func guestSettingArgs() []string { return []string{"--setting-sources", "project"} }

// guestIsolation adds to a guest's settings s what keeps the owner's instructions out: the CLAUDE.md and AGENTS.md
// files and rules of every directory above cwd and of its profile (configDir, "" for none) excluded, no auto-memory.
// --setting-sources project still reads a directory above cwd as a project's: below the home that is
// ~/.claude/CLAUDE.md and every ~/.claude/rules file (#5786), which claudeMdExcludes takes as paths or globs. AGENTS.md
// is read in place of CLAUDE.md where the guest's directory has none of its own.
func guestIsolation(s map[string]any, cwd, home, configDir string) {
	nodekit.ApplyGuestIsolation(s, assistant.ClaudeMdExcludeFiles(cwd, home, configDir, realPath, os.Getenv("CLAUDE_CONFIG_DIR")))
}

// guestSettingsKeys are what a guest's settings keep of the start's (a launcher's own --settings merged with Persona's)
// and of its profile's own settings.json: the environment, the login and the model. Never the rest of those files:
// they are user settings files (`claude --settings ~/.claude/settings.work.json`, ~/.claude/settings.json) whose
// hooks, plugins, output style, status line or permissions would reach the guest, since flag settings load whatever
// --setting-sources says.
var guestSettingsKeys = assistant.GuestSettingsKeys

// keepGuestSettings copies from into s the keys of guestSettingsKeys, the environment merged by name as Claude Code
// ranks a settings file's env under another's. One list, one meaning: what a process that carries none of the user's
// setup -- a guest conversation, the usage probe in a config directory -- keeps of a settings file to sign in the way a
// start there does, since flag settings load whatever --setting-sources says (#3862, #25907).
func keepGuestSettings(s, from map[string]any) {
	nodekit.KeepGuestSettings(s, from, guestSettingsKeys)
}

// meetingRoomProfile is the profile a new room of a node with no session scope signs in with when its start names
// none: the one the assistant's conversations had before each new one got a private profile (assistant_config_dir.go
// "legacy"). A private profile is a new config directory with no login in it (no credentials, no settings.json with a
// gateway's token), and the room answered every question "Not logged in".
const meetingRoomProfile = "legacy"

func (n *Node) startProfile(asked, guestKind string, resume bool) string {
	return nodeassistant.W122GuestStartProfile(asked, guestKind, resume, n.sessionScope != nil)
}

// guestSettingsFile writes guest id's settings: guestSettingsKeys of its profile's settings.json (configDir's, "" for
// none), which --setting-sources project leaves out (a gateway and its token in its env, an apiKeyHelper), with those
// of settings (a file or JSON, "" for none) over them as Claude Code ranks them (env merged by name), Persona's own
// hooks when they go in --settings (personaHooks: no plugin carries them) and guestIsolation. A room's file is named
// for the room, another guest's for the guest.
func (n *Node) guestSettingsFile(id, cwd, configDir, settings string, personaHooks bool) (string, error) {
	return n.isolatedSettingsFile(id, cwd, configDir, settings, personaHooks, false)
}
func (n *Node) visitorSettingsFile(id, cwd, configDir, settings string, personaHooks bool) (string, error) {
	return n.isolatedSettingsFile(id, cwd, configDir, settings, personaHooks, true)
}
func (n *Node) isolatedSettingsFile(id, cwd, configDir, settings string, personaHooks, visitor bool) (string, error) {
	hookPath := ""
	if personaHooks {
		hookPath = filepath.Join(n.dir, map[bool]string{true: "claude-settings.json", false: "assistant-settings.json"}[visitor && !n.isAssistantSession(id)])
	}
	excludeFn := assistant.ClaudeMdExcludeFiles
	if visitor {
		excludeFn = assistant.VisitorClaudeMdExcludeFiles
	}
	b, err := nodekit.BuildIsolatedSettings(configDir, settings, hookPath, cwd, n.home, guestSettingsKeys, excludeFn(cwd, n.home, configDir, realPath, os.Getenv("CLAUDE_CONFIG_DIR")), visitor, readLauncherSettings)
	if err != nil {
		return "", err
	}
	return writeSettings(cmp.Or(n.dir, filepath.Join(n.home, ".persona")), nodekit.IsolatedSettingsName(id, visitor, n.guestKindOf(id) == guestMeeting), b)
}
func (n *Node) isVisitorSession(id string) bool {
	if n == nil || id == "" {
		return false
	}
	return nodeassistant.W122GuestSessionFlag(w122GuestDeps{n: n}, subagentSep, id, true)
}

// visitorRun answers a runtime what goes in front of the program of a session's own process (nodekit.VisitorRun).
func (n *Node) visitorRun(ctx context.Context, params json.RawMessage) (any, error) {
	return nodekit.VisitorRun(params, n.bin, n.awaitStateLoaded(ctx), n.isVisitorSession)
}
func (n *Node) requestOf(c net.Conn, from int) (session string, unsure []string) {
	return nodeassistant.W122GuestRequestOf(w122GuestDeps{n: n}, c, from)
}

// noteVisitorProcesses keeps where each visitor's session runs, for when the node starts again.
func (n *Node) noteVisitorProcesses() {
	if s := n.state; s != nil {
		nodekit.NoteVisitorProcesses(&s.visitorNotes, s.visitors, s.update, func(st *sessionState) *string { return &st.VisitorProcess }, n.runtimes.runsIn)
	}
}

// startVisitorAs readies a visitor's start on h under id, which the hub gives and h is to answer with (VisitorRuntime; no
// other start is held to it): it is kept as the visitor's, with the process it will run in, before h is asked. The func
// takes h's answer: one that names another session is refused (visitorAstray).
func (n *Node) startVisitorAs(ctx context.Context, h *runtimeConn, before map[string]bool, id, cwd, launcher string) (func(answer string, err error) error, error) {
	if nodekit.VisitorRuntime(ctx) == "" {
		return func(_ string, err error) error { return err }, nil
	}
	known := n.isVisitorSession(id) // the same start asked again
	if nodekit.VisitorElsewhere(ctx, h.id()) || !known && before[id] {
		return nil, nodekit.ErrVisitorMismatch
	} else if !n.runtimes.startsVisitor(h, id) {
		return nil, nodekit.ErrVisitorSystem
	}
	st := sessionState{Launcher: launcher, Cwd: cwd, StartedAt: time.Now().UTC(), EngineRuntime: engineRuntimes[h.id()], VisitorProcess: n.runtimes.runsIn(id, "")}
	if !known {
		if err := n.claimVisitor(before, id, st); err != nil {
			n.runtimes.visitorsStart((*nodekit.SessionProcesses).NotStarted, id)
			return nil, err
		}
	}
	n.noteVisitorProcesses()
	return func(answer string, err error) error {
		if err == nil && answer != id {
			n.visitorAstray(ctx, h, before, id, answer, st)
			err = nodekit.ErrVisitorMismatch
		} else if runtimeextras.StartRefused(err) {
			n.runtimes.visitorsStart((*nodekit.SessionProcesses).NotStarted, id) // the id stays the visitor's
		}
		n.noteVisitorProcesses()
		return err
	}, nil
}

// visitorAstray takes the answer of h to visitor's start id when it names another session. What h started stays the
// visitor's (SessionProcesses.Astray). A session nothing was known of is noted as the visitor's and stopped; one that was
// there, or that another start may have made meanwhile, is left as it is.
func (n *Node) visitorAstray(ctx context.Context, h *runtimeConn, before map[string]bool, id, answer string, st sessionState) {
	theirs := answer != "" && !before[answer] && !n.runtimes.underWay.MayBe(h.id(), answer) && n.claimVisitor(n.sessionsBefore(true), answer, st) == nil
	n.runtimes.visitorsStart(func(s *nodekit.SessionProcesses, id string) {
		s.Astray(id, map[bool]string{false: answer}[before[answer]], theirs)
	}, id)
	if !theirs {
		return
	}
	n.logVisitorWithoutIsolation(answer, h.id())
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = h.peer.Call(stop, "session.interrupt", nodekit.InterruptParams(answer, false, "visitor_astray", "unmatched_visitor_session"), nil) // for a runtime that closes none
	if n.closeUnattestedRuntimeSession(ctx, h, answer) == nil && h.closes() {
		n.runtimes.visitorsStart((*nodekit.SessionProcesses).Stopped, id)
	}
}

// sessionOfProcess is runtimeRegistry.ownerOfProcess; a session that only a visitor's start was answered with, and that no
// record tells of, stands for the visitor's (visitorAstray).
func (n *Node) sessionOfProcess(pid int) (session string, runtime int) {
	session, runtime = n.runtimes.ownerOfProcess(pid)
	if asked := n.runtimes.strayOf(session); asked != "" {
		if _, recorded := n.state.get(session); !recorded {
			return asked, runtime
		}
	}
	return session, runtime
}

// visitors are the records of the visitors' sessions.
func (s *stateFile) visitors() map[string]sessionState {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return nodekit.Select(s.Sessions, func(st sessionState) bool { return st.Visitor })
}
func (n *Node) bindRequest(ctx context.Context, c net.Conn, req *sockRequest) bool {
	return nodeassistant.W122GuestBindRequest(w122GuestDeps{n: n}, ctx, c, req)
}
func (n *Node) runtimeMayAsk(ctx context.Context, h *runtimeConn, session string, unnamed bool) bool {
	return nodeassistant.W122GuestRuntimeMayAsk(w122GuestDeps{n: n}, ctx, h, session, unnamed)
}
func (n *Node) isRouterSession(id string) bool {
	if n == nil || id == "" {
		return false
	}
	return nodeassistant.W122GuestSessionFlag(w122GuestDeps{n: n}, subagentSep, id, false)
}
func (n *Node) routerMCPAttestation(id string) nodekit.RouterMCPAttestation {
	return nodeassistant.W122GuestRouterMCPAttestation(w122GuestDeps{n: n}, subagentSep, id)
}
func (n *Node) guestOf(id string) []string {
	return nodeassistant.W122GuestTools(w122GuestDeps{n: n}, subagentSep, id)
}
func (n *Node) guestMCPSessionID(id string) string {
	return nodeassistant.W122GuestMCPSessionID(w122GuestDeps{n: n}, subagentSep, id)
}
func (n *Node) findGuestRoomSession(roomID string) string {
	return nodeassistant.W122GuestFindRoomSession(w122GuestDeps{n: n}, roomID)
}

func (n *Node) logVisitorWithoutIsolation(id, runtime string) {
	n.logf("%s", nodekit.VisitorUnisolatedLog(id, runtime))
}
func (n *Node) visitorRuntimeTools(ctx context.Context, id string) []string {
	return n.visitorRuntimeToolsFor(ctx, id, true)
}
func (n *Node) visitorRuntimeToolsFor(ctx context.Context, id string, asAssistant bool) []string {
	return nodeassistant.W122GuestVisitorRuntimeTools(w122GuestDeps{n: n}, ctx, id, asAssistant)
}
func (n *Node) sessionsBefore(capture bool) map[string]bool {
	return nodeassistant.W122GuestSessionsBefore(w122GuestDeps{n: n}, capture)
}
func (n *Node) noteUnisolatedVisitorStart(before map[string]bool, visitor bool, s *proto.Session, err error, runtime string) error {
	if !visitor || err != nil || s == nil || s.SessionID == "" {
		return err
	}
	if n.state != nil {
		if before[s.SessionID] && !n.isVisitorSession(s.SessionID) {
			return nodekit.ErrVisitorMismatch
		}
		conflict := false
		panes.WriteCurrent(s.SessionID, n.resolveAlias, func(id string) {
			n.state.updateOrCreate(id, sessionState{Cwd: s.Cwd, Launcher: s.Launcher, Visitor: true}, func(st *sessionState) bool {
				known := !st.Visitor && before[id]
				conflict, st.Visitor = conflict || known, true
				return !known
			})
		})
		if conflict {
			return nodekit.ErrVisitorMismatch
		}
	}
	n.logVisitorWithoutIsolation(s.SessionID, cmp.Or(runtime, s.Agent, s.Launcher, "unknown"))
	return nil
}
func (n *Node) beginRuntimeGuestPolicy(h *runtimeConn, params map[string]any, kind string, tools []string, launcher, cwd, roomID, expectedID string, forceDefaultMode bool) *pendingGuestStart {
	pending, guest := n.beginGuestIsolation(h, kind, tools, launcher, cwd, roomID, expectedID)
	var env map[string]string
	if forceDefaultMode {
		env = n.guestEnvForRuntime(h)
	}
	nodekit.ApplyGuestPolicyParams(params, guest.Token, guest.Policy, env, forceDefaultMode)
	return pending
}

// beginGuestIsolation waits for h to prove, with the token it is given, that it keeps the session apart by the policy.
func (n *Node) beginGuestIsolation(h *runtimeConn, kind string, tools []string, launcher, cwd, roomID, expectedID string) (*pendingGuestStart, *agentexec.GuestIsolation) {
	token := randHex(16)
	pending := n.runtimes.beginGuestStart(h, token, kind, tools, launcher, cwd, roomID, expectedID)
	if expectedID == "" {
		pending.SetKnownBefore(n.sessionsBefore(true))
	}
	return pending, &agentexec.GuestIsolation{Token: token, Policy: guestRuntimePolicy{Kind: kind, Tools: slices.Clone(tools), Cwd: cwd, StripBuiltinTools: true, IsolateOwnerSetup: true}}
}
func (n *Node) abortUnattestedGuest(ctx context.Context, h *runtimeConn, pending *pendingGuestStart, revokeKind string) {
	if pending == nil {
		return
	}
	nodeassistant.W122GuestAbortUnattestedGuest(w122GuestDeps{n: n}, ctx, h, pending, revokeKind)
}
func (n *Node) verifyAttestedGuestStart(ctx context.Context, h *runtimeConn, pending *pendingGuestStart, s proto.Session, revokeKind string) error {
	return nodeassistant.W122GuestVerifyAttestedGuestStart(w122GuestDeps{n: n}, ctx, h, pending, s, revokeKind)
}
func (n *Node) assistantDirOf(rel string) string {
	return nodeassistant.W122GuestAssistantDirOf(n.dir, n.home, rel)
}
func (n *Node) stateRoot() string { return nodeassistant.W122GuestStateRoot(n.dir, n.home) }
func (n *Node) preparedDir(rel string) (string, error) {
	return nodeassistant.W122GuestPreparedDir(n.dir, n.home, rel)
}
func workspaceDiskCaseIn(path string, pass *codexListPass) string {
	if pass == nil {
		return nodeassistant.W122GuestWorkspaceDiskCase(path, nil)
	}
	return nodeassistant.W122GuestWorkspaceDiskCase(path, &pass.diskNames)
}

// w122GuestDeps adapts Node state, registries and root-only types to the guest
// cores in node/assistant. The zero pass/lookDisk values serve the non-list
// call paths.
type w122GuestDeps struct {
	n        *Node
	pass     *codexListPass
	lookDisk bool
}

func (d w122GuestDeps) PreparedDir(rel string) (string, error) { return d.n.preparedDir(rel) }
func (d w122GuestDeps) OwnerPath(cwd string) bool              { return d.n.isOwnerAssistantOrSpacePath(cwd) }
func (d w122GuestDeps) AwaitStateLoaded(ctx context.Context) error {
	return d.n.awaitStateLoaded(ctx)
}
func (d w122GuestDeps) ValidID(id string) bool           { return validID(id) }
func (d w122GuestDeps) RuntimeSessionID(id string) bool  { return runtimeSessionID(id) }
func (d w122GuestDeps) AssistantDirOf(rel string) string { return d.n.assistantDirOf(rel) }
func (d w122GuestDeps) TranscriptPath(id string) string  { return d.n.transcriptPath(id) }
func (d w122GuestDeps) GuestDeleteState(id string) (cwd string, room, known bool) {
	if d.n.state == nil {
		return "", false, false
	}
	st, ok := d.n.state.get(id)
	return st.Cwd, d.n.roomState(st), ok
}
func (d w122GuestDeps) RevokedGuestInfo(id string) (kind, cwd string, revoked bool) {
	if d.n.state == nil {
		return "", "", false
	}
	return d.n.state.revokedGuestInfo(id)
}
func (d w122GuestDeps) RuntimeListedInfo(id string) (cwd string, hasRow, hasBelongs bool) {
	if d.n.runtimes == nil {
		return "", false, false
	}
	if row, _, ok := d.n.runtimes.rowOf(id); ok {
		return row.Cwd, true, true
	}
	h, _, _ := d.n.runtimes.belongs(id)
	return "", false, h != nil
}
func (d w122GuestDeps) CancelAssistantRecovery(id string) { d.n.cancelAssistantRecovery(id) }
func (d w122GuestDeps) RevokeGuestWithCwd(id, kind, cwd string) {
	if d.n.state != nil {
		d.n.state.revokeGuestWithCwd(id, kind, cwd)
	}
}
func (d w122GuestDeps) RevokeRuntimeGuestStart(ctx context.Context, id string) {
	if d.n.runtimes == nil {
		return
	}
	d.n.runtimes.revokeGuestStartsForSession(nil, id)
	h, _, _ := d.n.runtimes.belongs(id)
	d.n.closeUnattestedRuntimeSession(ctx, h, id)
}
func (d w122GuestDeps) StopRoomProcess(id string) bool {
	if p := d.n.takeAssistant(id); p != nil && stopAndWait([]*assistantProc{p}) > 0 {
		return true
	}
	return false
}
func (d w122GuestDeps) RevokedGuestKind(id string) (string, bool) {
	if d.n.state == nil {
		return "", false
	}
	return d.n.state.revokedGuestKind(id)
}
func (d w122GuestDeps) GuestStateRow(id string) (cwd, kind string, tools []string, room, ok bool) {
	if d.n.state == nil {
		return "", "", nil, false, false
	}
	st, found := d.n.state.get(id)
	return st.Cwd, st.GuestKind, st.Guest, d.n.roomStateIn(st, d.pass), found
}
func (d w122GuestDeps) GuestRoomID(id string) (kind, cwd string, ok bool) {
	if d.n.state == nil {
		return "", "", false
	}
	rv, found := d.n.state.hasGuestRoomID(id)
	return rv.GuestKind, rv.Cwd, found
}
func (d w122GuestDeps) RuntimeCwd(id string) string {
	if d.n.runtimes == nil {
		return ""
	}
	if row, _, ok := d.n.runtimes.rowOf(id); ok {
		return row.Cwd
	}
	return ""
}
func (d w122GuestDeps) RuntimeTranscript(id string) string {
	if d.n.runtimes == nil {
		return ""
	}
	return d.n.runtimes.transcriptOf(id)
}
func (d w122GuestDeps) GuestDirRoom(cwd string) bool { return d.pass.guestDirs().room(d.n, cwd) }
func (d w122GuestDeps) GuestDirExt(cwd string) bool  { return d.pass.guestDirs().ext(d.n, cwd) }
func (d w122GuestDeps) GuestTranscript(tid string) (guest, room bool) {
	if !validID(tid) {
		return false, false
	}
	return d.n.guestTranscriptPathIn(d.n.claudeTranscript(tid, d.lookDisk), d.pass)
}
func (d w122GuestDeps) StatePresent() bool              { return d.n.state != nil }
func (d w122GuestDeps) IsVisitorSession(id string) bool { return d.n.isVisitorSession(id) }
func (d w122GuestDeps) GuestVisitor(id string) (visitor, ok bool) {
	if d.n.state == nil {
		return false, false
	}
	st, found := d.n.state.get(id)
	return st.Visitor, found
}
func (d w122GuestDeps) GuestSessionInfo(id, cwd string) (isGuest, isRoom bool, kind string, tools []string, outCwd string) {
	return d.n.guestSessionInfo(id, cwd)
}
func (d w122GuestDeps) W122GuestTools(id string) []string {
	if d.n.state == nil {
		return nil
	}
	st, _ := d.n.state.get(id)
	return st.Guest
}
func (d w122GuestDeps) GuestRoomClaim(id string) (storedRoomID, provisionalRoomID string, hasGuestTools bool) {
	if d.n.state == nil {
		return "", "", false
	}
	st, ok := d.n.state.get(id)
	if !ok || len(st.Guest) == 0 {
		return "", "", false
	}
	return st.GuestRoomID, d.n.state.provisionalGuestRoom(id), true
}
func (d w122GuestDeps) ByGuestRoom(roomID string) string {
	if d.n.state == nil {
		return ""
	}
	id, _, _ := d.n.state.byGuestRoom(roomID)
	return id
}
func (d w122GuestDeps) IsRouterSession(id string) bool { return d.n.isRouterSession(id) }
func (d w122GuestDeps) RouterState(id string) (profile, startOpID, routerPreassignedID string, ok bool) {
	if d.n.state == nil {
		return "", "", "", false
	}
	st, found := d.n.state.get(id)
	return st.SessionProfile, st.StartOpID, st.RouterPreassignedID, found
}
func (d w122GuestDeps) AssistantCaller(c net.Conn) (string, bool) { return d.n.assistantCaller(c) }
func (d w122GuestDeps) AssistantOriginInLine(line []int) (string, bool, bool) {
	return d.n.assistantOriginInLine(line, parentPID)
}
func (d w122GuestDeps) PeerPID(c net.Conn) (int, error) { return peerPID(c) }
func (d w122GuestDeps) Lineage(pid int) []int           { return lineage(pid, parentPID) }
func (d w122GuestDeps) RuntimesPresent() bool           { return d.n.runtimes != nil }
func (d w122GuestDeps) RuntimeWorkerInLine(line []int) (string, bool) {
	id, _, ok := d.n.runtimeWorkerSessionInLine(line, nil, parentPID)
	return id, ok
}
func (d w122GuestDeps) LocalAssistantIn(line []int) bool {
	_, ok := assistantIn(line, d.n.localAssistantRoots())
	return ok
}
func (d w122GuestDeps) ClaudeOrPaneForPID(pid int) bool {
	_, ok := d.n.liveClaudeForPID(pid)
	return ok || len(d.n.panesForKnownPID(pid)) > 0
}
func (d w122GuestDeps) RuntimeAssistantIn(line []int) bool {
	return d.n.runtimes != nil && d.n.runtimes.assistantIn(line) != nil
}
func (d w122GuestDeps) ClosedRuntimeWorkerCaller(c net.Conn) bool {
	return d.n.closedRuntimeWorkerCaller(c)
}
func (d w122GuestDeps) RecordsLoaded() bool { return d.n.recordsLoaded() }
func (d w122GuestDeps) SessionProcReady(id string) bool {
	p := d.n.localSessionProc(id)
	return p == nil || p.hasStarted()
}
func (d w122GuestDeps) VisitorsNow() (nodekit.VisitorProcesses, bool) {
	return nodeassistant.W122GuestVisitorsNow(d)
}
func (d w122GuestDeps) RuntimeRunsAlone(id string) (alone bool) {
	d.n.runtimes.visitorsStart(func(s *nodekit.SessionProcesses, id string) { alone = s.Alone(id) }, id)
	return alone
}
func (d w122GuestDeps) TerminalsStarted() bool {
	return d.n.panes.View().LastPanesKnown() == false
}
func (d w122GuestDeps) RefreshHosts(ctx context.Context) error { return d.n.refreshHosts(ctx) }
func (d w122GuestDeps) LocalLineRoots(line []int) ([]int, map[int]string) {
	return nodekit.Below(line, nodeLineage()), d.n.localAssistantRoots()
}
func (d w122GuestDeps) ClaudeSessionForPID(pid int) (string, bool) {
	c, ok := d.n.liveClaudeForPID(pid)
	return c.SessionID, ok
}
func (d w122GuestDeps) PaneCallersForPID(pid int) []string {
	var ids []string
	for _, pane := range d.n.panesForKnownPID(pid) {
		ids = append(ids, d.n.paneCaller(pane))
	}
	return ids
}
func (d w122GuestDeps) SessionOfProcess(pid int) (session string, runtime int) {
	return d.n.sessionOfProcess(pid)
}
func (d w122GuestDeps) HasKnownPanes(pid int) bool {
	return len(d.n.panesForKnownPID(pid)) > 0
}
func (d w122GuestDeps) MatchingVisitorAgent(line []int) string {
	if d.n.state == nil {
		return ""
	}
	for id := range d.n.state.visitors() {
		if a, runs := d.n.agent(id); runs && d.n.paneMatchesHostProcesses(context.Background(), a.PaneID, line) {
			return id
		}
	}
	return ""
}
func (d w122GuestDeps) BootstrapProc(id string) nodeassistant.W122GuestBootstrapProc {
	p := d.n.localSessionProc(id)
	if p == nil {
		return nodeassistant.NewW122GuestBootstrapProc(false, false, "", "", "", false, false, false, nil)
	}
	return nodeassistant.NewW122GuestBootstrapProc(
		true, p.guest, p.agent, p.launcher, p.cwd, p.attributable(), p.hasStarted(), p.guestLaunchDone.Load(), p)
}
func (d w122GuestDeps) ManagedLauncher(name string) bool {
	_, managed := d.n.managedLauncher(name)
	return managed
}
func (d w122GuestDeps) StateFlagView(id string) (nodeassistant.W122GuestFlagView, bool) {
	if d.n.state == nil {
		return nodeassistant.W122GuestFlagView{}, false
	}
	st, ok := d.n.state.get(id)
	return nodeassistant.NewW122GuestFlagView(st.Visitor, st.SessionProfile != ""), ok
}
func (d w122GuestDeps) ProcFlagView(id string) (direct, provisional nodeassistant.W122GuestFlagView, directOK, provisionalOK, visitorListed bool) {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	view := func(p *assistantProc) nodeassistant.W122GuestFlagView {
		return nodeassistant.NewW122GuestFlagView(p.visitor, p.model.SessionProfile != assistantwire.SessionProfileDefault)
	}
	if p := d.n.processes.Session(id); p != nil {
		direct, directOK = view(p), true
	}
	for _, p := range d.n.processes.Keys() {
		if p.cx != nil && p.cx.visitorID == id {
			visitorListed = true
		}
	}
	if p := d.n.processes.Provisional(id); p != nil {
		provisional, provisionalOK = view(p), true
	}
	return direct, provisional, directOK, provisionalOK, visitorListed
}
func (d w122GuestDeps) VisitorRecords() []nodeassistant.W122GuestVisitorRecord {
	if d.n.state == nil {
		return nil
	}
	var records []nodeassistant.W122GuestVisitorRecord
	for id, st := range d.n.state.visitors() {
		records = append(records, nodeassistant.NewW122GuestVisitorRecord(id, st.VisitorProcess, nodekit.Ended(st.StopCause)))
	}
	return records
}
func (d w122GuestDeps) RuntimeVisitorRow(id string) (h any, listed bool) {
	if d.n.runtimes == nil {
		return nil, false
	}
	row, hh, ok := d.n.runtimes.rowOf(id)
	return hh, ok && row.Status != proto.StatusOffline
}
func (d w122GuestDeps) RuntimeSupportsGuest(h any) bool {
	return d.n.runtimeSupportsGuest(h.(*runtimeConn))
}
func (d w122GuestDeps) RuntimeRunsIn(id, kept string) string { return d.n.runtimes.runsIn(id, kept) }
func (d w122GuestDeps) RuntimeConnPID(h any) int             { return runtimeConnPID(h.(*runtimeConn)) }
func (d w122GuestDeps) RuntimeConnID(h any) string           { return h.(*runtimeConn).id() }
func (d w122GuestDeps) RuntimeOwns(h any, id string) bool {
	return d.n.runtimes.owns(h.(*runtimeConn), id)
}
func (d w122GuestDeps) RuntimePIDOf(runtime string) int      { return d.n.runtimes.pidOf(runtime) }
func (d w122GuestDeps) AgentRunning(id string) bool          { _, runs := d.n.agent(id); return runs }
func (d w122GuestDeps) SessionProcExists(id string) bool     { return d.n.localSessionProc(id) != nil }
func (d w122GuestDeps) IsAssistantSession(id string) bool    { return d.n.isAssistantSession(id) }
func (d w122GuestDeps) PaneCaller(pane string) string        { return d.n.paneCaller(pane) }
func (d w122GuestDeps) TaskCodexCaller(thread string) string { return d.n.taskCodexCaller(thread) }
func (d w122GuestDeps) StateSessionIDs() []string {
	if d.n.state == nil {
		return nil
	}
	return d.n.state.sessionIDs()
}
func (d w122GuestDeps) NodeSessionIDs() (agents, codexWaiting []string) {
	v := d.n.panes.View()
	for id := range v.Agents() {
		agents = append(agents, id)
	}
	for _, w := range v.Waits() {
		codexWaiting = append(codexWaiting, w.ID())
	}
	return agents, codexWaiting
}
func (d w122GuestDeps) RuntimeSessionIDs() []string {
	if d.n.runtimes == nil {
		return nil
	}
	var ids []string
	d.n.runtimes.mu.Lock()
	defer d.n.runtimes.mu.Unlock()
	for _, h := range d.n.runtimes.conns {
		h.mu.Lock()
		for _, s := range h.sessions {
			ids = append(ids, s.SessionID)
		}
		h.mu.Unlock()
	}
	return ids
}
func (d w122GuestDeps) PendingKnownBefore(pending any, sid string) bool {
	return pending.(*pendingGuestStart).KnownBefore(sid)
}
func (d w122GuestDeps) DiscoverMCP(ctx context.Context, query assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
	return d.n.discoverMCP(ctx, query)
}
func (d w122GuestDeps) AbortGuestStartIfUnattested(pending any) (string, bool) {
	return d.n.runtimes.abortGuestStartIfUnattested(pending.(*pendingGuestStart))
}
func (d w122GuestDeps) AttestedGuestSessionOf(pending any) (string, bool) {
	return d.n.runtimes.attestedGuestSessionOf(pending.(*pendingGuestStart))
}
func (d w122GuestDeps) RevokeGuestState(id, kind string) {
	if d.n.state != nil {
		d.n.state.revokeGuest(id, kind)
	}
}
func (d w122GuestDeps) CloseRuntimeSession(ctx context.Context, h any, id string) {
	d.n.closeUnattestedRuntimeSession(ctx, h.(*runtimeConn), id)
}
