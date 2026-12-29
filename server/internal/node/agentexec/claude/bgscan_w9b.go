package claude

import (
	"iter"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// bgTmuxEnv is tmux's own process variable: "<socket>,<server pid>,<session index>".
const bgTmuxEnv = "TMUX"

// bgDesktopEntrypoint reports a Claude Code desktop-app launcher entrypoint.
func bgDesktopEntrypoint(entrypoint string) bool {
	return strings.HasPrefix(entrypoint, "claude-desktop")
}

// bgSettingsArg is the last --settings in args, "" for none: Claude Code keeps
// only the last one.
func bgSettingsArg(args []string) string {
	arg, _ := bgSettingsArgIndex(args)
	return arg
}

// bgSettingsArgIndex gives the last settings value and the argument holding it,
// before any prompt separator.
func bgSettingsArgIndex(args []string) (string, int) {
	s, index := "", -1
	for i, a := range args {
		if a == "--" {
			break
		}
		if a == "--settings" && i+1 < len(args) {
			s, index = args[i+1], i+1
		} else if v, ok := strings.CutPrefix(a, "--settings="); ok {
			s, index = v, i
		}
	}
	return s, index
}

// OutsideSource is the source a live claude outside Persona's panes lists under,
// "" for one the node leaves alone. SourceClaudeTerminal holds only while no
// enabled engine lists the pane the claude runs in, which the node checks.
//
// Placement context. These are Claude sessions that run where Persona has no
// terminal pane: a background session Claude's own daemon runs (/fork,
// /background: kind "bg"), one open in Claude's desktop app (entrypoint
// claude-desktop…), and claude in a terminal herdr, Orca, Tern or botmux do not
// run (entrypoint cli). Each writes sessions/<pid>.json with the open session,
// its status (busy/idle/shell/waiting) and, since Claude Code 2.1.29x, its peer
// inbox. They used to list as offline while they worked and a phone message was
// refused (a second claude --resume would write the same transcript); the node
// now lists every live one as running and sends through the inbox when usable,
// refusing with the reason when not — never starting a second claude.
//
// The phone cannot answer a question/permission prompt (those are on the
// computer), stop a turn (no Esc target) or open a terminal there. A claude in
// a pane of Persona's engines lists as before (its pane comes first); one whose
// pane variable names a pane no enabled engine lists with a claude falls through
// to the outside row after a short grace that lets an engine report a freshly
// started claude first.
//
// A parked interactive claude keeps its session with parkedJobId and shows
// Claude's agents view; the pane is not taken for that session. The agents view
// opens the job the session moved to, whose pane is the background job's and
// takes what is typed. On the agents list the pane stays the parked tab (idle);
// a message is never typed into that list.
func OutsideSource(c BgProc) string {
	switch {
	case c.spare || c.parkedJobID != "" || !nodeclient.ValidSessionID(c.sessionID):
		return ""
	case c.kind == "bg":
		return proto.SourceClaudeBg
	case c.kind != "" && c.kind != "interactive":
		return ""
	case bgDesktopEntrypoint(c.entrypoint):
		return proto.SourceClaudeDesktop
	case c.entrypoint == "cli":
		return proto.SourceClaudeTerminal
	}
	return ""
}

// DesktopAppSpare reports a warm claude the desktop app started (its entrypoint) and has not run a turn in yet. For a
// session the app owns it is that session's own claude in the app, not one open elsewhere (#37657); a terminal's or a
// program's spare is not.
func DesktopAppSpare(c BgProc) bool {
	return c.spare && c.parkedJobID == "" && bgDesktopEntrypoint(c.entrypoint)
}

// TurnHeld reports a raw sessions-file status that says a turn runs or waits on
// a dialog: a stop has something to end, and a message is queued behind it.
func TurnHeld(status string) bool { return status == "busy" || status == "waiting" }

// PluginTakesCommand reports whether a slash command may go to an outside
// claude: only the owner's own safe one, as native plugin input. The peer inbox
// and the outside tmux route do not run commands.
func PluginTakesCommand(text, forced, pane string, owner bool, images int) bool {
	return CCPluginSafeSlash(text) && owner && forced == "" && pane == "" && images == 0
}

// OwnsPane reports whether claude c, with session id open, is what runs in a
// pane its environment names: owner is the session the node knows there ("" for
// none) and panePID the process it last saw there.
func OwnsPane(c BgProc, id, owner string, panePID int) bool {
	return owner == "" || owner == id || c.pid > 0 && panePID == c.pid
}

// ListedIn reports whether the hosts' rows show a claude in one of panes.
func ListedIn(rows iter.Seq[host.Agent], panes []string) bool {
	for a := range rows {
		if a.Agent == "claude" && slices.Contains(panes, a.PaneID) {
			return true
		}
	}
	return false
}

// ListedPanes sorts the panes the hosts' rows show an agent in by whose it is: a
// claude that runs session id or none a host knows, any agent of another
// session, and another session's agent that is no claude.
func ListedPanes(rows iter.Seq[host.Agent], id string) (current, otherSession, otherRuntime map[string]bool) {
	current, otherSession, otherRuntime = map[string]bool{}, map[string]bool{}, map[string]bool{}
	for a := range rows {
		if a.PaneID == "" {
			continue
		}
		if sid := a.SessionID(); sid != "" && sid != id {
			if a.Agent != "claude" {
				otherRuntime[a.PaneID] = true
			}
			otherSession[a.PaneID] = true
			continue
		}
		if a.Agent == "claude" {
			current[a.PaneID] = true
		}
	}
	return current, otherSession, otherRuntime
}

// ClaimsPane reports a claude whose environment says which pane it runs in. A
// background session and a warm spare only inherited theirs.
func ClaimsPane(c BgProc) bool { return c.kind != "bg" && !c.spare && c.pid > 0 }

// ProvesSession reports whether c's session file, verified by its start time,
// has id open. Only that can supersede a lagging pane row.
func ProvesSession(c BgProc, id string) bool {
	return c.sessionID == id && FileStart(c.procStart) != ""
}

// PreferredPane picks where session id is typed into among the panes its live
// claude may take: its last pane, then one a host lists it in, then the first.
func PreferredPane(panes []string, last string, current map[string]bool) (string, bool) {
	if len(panes) == 0 {
		return "", false
	}
	for _, pane := range panes {
		if pane == last {
			return pane, true
		}
	}
	for _, pane := range panes {
		if current[pane] {
			return pane, true
		}
	}
	return panes[0], true
}

// NewestTranscript is the most recently written copy of session id's transcript
// under configDir, info nil when there is none.
func NewestTranscript(configDir, id string) (path string, info os.FileInfo) {
	matches, _ := filepath.Glob(filepath.Join(LiteralGlobPathForOS(configDir, runtime.GOOS), "projects", "*", id+".jsonl"))
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && (info == nil || st.ModTime().After(info.ModTime())) {
			path, info = m, st
		}
	}
	return path, info
}

// TranscriptMode is the permission mode a transcript of size bytes records and
// when. mode and at are the quick read's; one it found only at the head, or not
// at all, gives way to the newest record further back.
func TranscriptMode(path string, size int64, mode string, at time.Time, fromHead bool) (string, time.Time) {
	if mode == "" || fromHead {
		if scanned, scannedAt := LastTranscriptPermissionMode(path, size); scanned != "" {
			return scanned, scannedAt
		}
	}
	return mode, at
}

// LaunchDecidesMode reports whether c's command line and settings say its mode
// better than a transcript that records mode at at: none recorded, or recorded
// before this process started.
func LaunchDecidesMode(c BgProc, mode string, at time.Time) bool {
	return c.pid > 0 && (mode == "" || c.startedAt > 0 && !at.IsZero() && at.UnixMilli() < c.startedAt)
}

// BusyCLI reports a terminal claude whose turn runs. The process registry has
// already checked the PID and its start marker where available. A launcher name
// or a recent transcript alone cannot prove activity.
func BusyCLI(c BgProc) bool {
	return c.pid > 0 && c.status == "busy" && c.entrypoint == "cli" && (c.kind == "interactive" || c.kind == "") &&
		!c.spare && c.parkedJobID == "" && nodeclient.ValidSessionID(c.sessionID)
}

// LacksPaneActivity reports a claude pane row with no usable host status, which
// a custom launcher may leave. Rows with an explicit decision are left alone.
func LacksPaneActivity(s proto.Session) bool {
	return s.Agent == "claude" && s.PaneID != "" && s.SourceKind == "" && !s.Starting && !s.Assistant &&
		(s.Status == proto.StatusOffline || s.Status == proto.StatusUnknown || s.Status == "")
}

// OutsideStatus is c's status for its row before anything else is known.
func OutsideStatus(c BgProc) string {
	if status := MapBgStatus(c.status); status != "" {
		return status
	}
	return proto.StatusUnknown
}

// OutsideUpdatedAt is when c last changed by its session file, for a row
// without a transcript.
func OutsideUpdatedAt(c BgProc) time.Time {
	switch {
	case c.statusUpdatedAt > 0:
		return time.UnixMilli(c.statusUpdatedAt).UTC()
	case c.startedAt > 0:
		return time.UnixMilli(c.startedAt).UTC()
	}
	return time.Time{}
}

// UnboundRow is the read-only row of a busy terminal claude whose pane binding
// the host lost: visible, without claiming that pane.
func UnboundRow(s proto.Session) proto.Session {
	// An empty source denotes a writable legacy terminal to consumers.
	s.SourceKind = proto.SourceClaudeTerminal
	s.ReadOnlyReason = proto.ReadOnlyClaudeUnbound
	s.Capabilities = &proto.SessionCapabilities{Read: true, Modes: proto.CanModes(false), QueueEdit: proto.Bool(false), QueueSendNow: proto.Bool(false)}
	return s
}

// OutsidePaneRow is row s of a claude in a tmux pane. It says where it runs and
// no hooks of Persona's run there: the pane's screen is what its approval shows
// on, so it gets that screen and the keys into it. dialog is the first line of a
// dialog that screen shows while no turn runs: the claude's status file says
// waiting when one has the keyboard, but a build that does not.
func OutsidePaneRow(s proto.Session, pane, dialog string) proto.Session {
	if dialog != "" {
		s.Status, s.AttentionReason = proto.StatusBlocked, dialog
	}
	s.PaneID = pane
	s.Capabilities.Terminal = true
	s.Capabilities.Send = true
	s.Capabilities.Approve = true
	s.Capabilities.Interrupt = true
	s.Capabilities.PluginInput = false // this pane, not the plugin, carries the owner's input
	s.Capabilities.Model = proto.Bool(true)
	s.Capabilities.Modes = proto.CanModes(true)
	s.Capabilities.QueueEdit, s.Capabilities.QueueSendNow = proto.Bool(true), proto.Bool(true)
	s.Efforts = slices.Clone(proto.EffortLevels)
	s.ReadOnlyReason = ""
	return s
}
