package node

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// The home space (docs/integrations/terminal.md "Home space", #24420): one workspace per computer for the user's own
// shells, which the clients call My terminals. The node decides which workspace it is: on the computer's own classic
// herdr server, the workspace labelled exactly homeSpaceLabel (the lowest id when several are). herdr never gives a
// workspace that label itself: without a name given, it labels one after its folder, "~" for the home folder, so
// herdr's "~" workspace is an ordinary one, often the user's first Agent workspace. herdr-core, Orca and a named herdr
// session never keep one: their workspace ids are qualified and a named session's labels carry its name in front
// (sessionLabel). Nothing the node does through Persona makes or unmakes it: a workspace it makes or renames with a
// caller's label never gets homeSpaceLabel (ordinarySpaceLabel), and a rename of the home space itself is refused
// (herdrHost.RenameSpace). Every reader that places an Agent or a folder, or lists workspaces for them, leaves it out
// through homeSpaceCandidate: firstLaunchSpace, the folder that holds a directory (herdrHost.directorySpaces, which
// launchSpaceHolding and a worktree's source read), the folder spaces sessions join (terminalWorkspaces) and the
// workspace catalog (workspaces.list); an Agent's start (workspaceFor) matches a folder's name, which is never it. The
// node makes it on first use, in the home folder and without focus, and never marks its panes persona_tab, so "Close
// finished terminals" never takes them.

func init() { nodeRPC(nodeproto.MethodPanesHome, (*Node).openHomeShell) }

// homeSpaceLabel is the home space's herdr label: what herdr's own sidebar shows for it. Clients never show it; they
// read the listing's role. Its "~/" can be neither a folder's name nor a git branch's, so herdr never labels a
// workspace so on its own (it uses the folder's name, "~" for the home folder).
const homeSpaceLabel = "Persona ~/"

// ordinarySpaceLabel is the label the node gives a workspace it makes or renames on classic herdr with a label it was
// given (a task's title, a new space's name, a rename): label as it is, unless it is exactly homeSpaceLabel, which
// would make that workspace a home space candidate; then without its last "/" ("Persona ~").
func ordinarySpaceLabel(label string) string {
	if label != homeSpaceLabel {
		return label
	}
	return strings.TrimSuffix(label, "/")
}

// homeSpaceCandidate says whether s, a workspace of host on, can be the home space: a workspace of the classic herdr
// host's own server labelled exactly homeSpaceLabel. It is the one test every workspace reader leaves the home space
// out by (panes.go, folderspace.go, workspaces.go, hostherdr_layout.go).
func homeSpaceCandidate(on any, s host.Space) bool {
	if _, ok := on.(*herdrHost); !ok || s.Label != homeSpaceLabel {
		return false
	}
	session, _ := herdr.SplitID(s.ID)
	return session == ""
}

// homeSpaceAmong is the home space among the workspaces of host on: the candidate with the lowest id, "" when none is.
func homeSpaceAmong(on any, spaces []host.Space) string {
	home := ""
	for _, s := range spaces {
		if homeSpaceCandidate(on, s) && (home == "" || s.ID < home) {
			home = s.ID
		}
	}
	return home
}

// homeSpaceIn is the home space of l, host h's kept layout (homeSpaceAmong): "" on a host that keeps none.
func homeSpaceIn(h host.Host, l panes.Layout) string {
	if !keepsHomeSpace(h) {
		return ""
	}
	return homeSpaceAmong(h, slices.Collect(l.SpaceValues()))
}

// keepsHomeSpace says whether host h keeps the home space: the classic herdr host, with its own server to make it on.
func keepsHomeSpace(h host.Host) bool {
	hh, ok := h.(*herdrHost)
	return ok && hh.Client() != nil
}

// openHomeShell is panes.home: a shell in the home space, made on first use. Calls take turns (homeSpaceMu), each
// looking at herdr afresh, so two at once still make one space. Reuse answers with the space's newest plain shell tab
// (newestHomeShell) and opens one only when it has none; without it a new shell tab opens, in the folder asked for
// (checked as panes.new checks it) or the home folder. Refusals: home_space_unavailable when the computer's engine has
// no classic herdr host, engine_missing when herdr does not answer and starting it did not help.
func (n *Node) openHomeShell(ctx context.Context, p nodeproto.PanesHomeRequest) (proto.NewShellResult, error) {
	start, err := n.shellFolder(p.Cwd)
	if err != nil {
		return proto.NewShellResult{}, err
	}
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || !keepsHomeSpace(h) {
		return proto.NewShellResult{}, failure(homeSpaceUnavailable,
			i18n.T(i18n.From(ctx), "rpc-errors."+homeSpaceUnavailable), nil)
	}
	n.homeSpaceMu.Lock()
	defer n.homeSpaceMu.Unlock()
	startErr := n.ensureHerdr(ctx, "open a shell in the home space") // herdrstart.go
	snap, err := h.Snapshot(ctx)                                     // the live list, not the layout kept: it may be old
	if err != nil {
		return proto.NewShellResult{}, herdrMissing(ctx, err, startErr)
	}
	home := n.homeFolder()
	ws := homeSpaceAmong(h, snap.Spaces)
	taken := map[string]bool{}
	if ws == "" {
		created, err := h.CreateHomeSpace(ctx, home)
		if err != nil {
			return proto.NewShellResult{}, hostFailure(ctx, "terminal_open_failed", err)
		}
		if created != nil && created.SlotID != "" {
			_ = renameSlot(ctx, h, created.SlotID, "shell")
		}
		if p.Reuse || start == "" || start == home || created == nil || created.SpaceID == "" {
			return n.shellCreated(ctx, h, created) // the new space's first tab is the shell asked for
		}
		ws, taken["shell"] = created.SpaceID, true // a new tab in the folder asked for, beside the first
	} else {
		if p.Reuse {
			if pane, tab, ok := n.newestHomeShell(snap, ws); ok {
				return proto.NewShellResult{Pane: pane, Terminal: panePrefix + pane, TabID: proto.PaneTabID(tab)}, nil
			}
		}
		for _, t := range snap.Slots {
			if t.SpaceID == ws {
				taken[t.Label] = true
			}
		}
	}
	created, err := h.CreateSlot(ctx, ws, cmp.Or(start, home), tabLabel("shell", taken))
	if err != nil {
		return proto.NewShellResult{}, hostFailure(ctx, "terminal_open_failed", err)
	}
	return n.shellCreated(ctx, h, created)
}

// homeSpaceUnavailable: the computer's engine has no classic herdr host to keep the home space on.
const homeSpaceUnavailable = "home_space_unavailable"

// homeSpaceRename: a rename through Persona (space.rename, worktree.rename) asked for the home space, which keeps its
// label so that it stays the home space (herdrHost.RenameSpace).
const homeSpaceRename = "home_space_rename"

// homeSpaceRenameRefused is the home_space_rename refusal, in ctx's language; the hub words it in the reader's.
func homeSpaceRenameRefused(ctx context.Context) error {
	return failure(homeSpaceRename, i18n.T(i18n.From(ctx), "rpc-errors."+homeSpaceRename), nil)
}

// homeFolder is the home folder the home space starts in, symbolic links followed (as a checked cwd is).
func (n *Node) homeFolder() string {
	home := n.home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return realPath(filepath.Clean(home))
}

// newestHomeShell is the home space ws's newest plain shell tab in snap, and the pane to open in it: the tab with the
// highest number (then id) whose every pane is a plain shell, as panes.list says it (plainShellLocked), and its first
// pane. ok is false when the space has no such tab.
func (n *Node) newestHomeShell(snap *host.Layout, ws string) (pane, tab string, ok bool) {
	n.mu.Lock()
	v := n.panes.View()
	sessionOf := paneSessions(v)
	byTab := map[string][]string{}
	plain := map[string]bool{}
	for _, p := range snap.Panes {
		if p.PaneID == "" || p.RestoreFailed || p.WorkspaceID != ws || p.TabID == "" {
			continue
		}
		shell := n.plainShellLocked(v, p, sessionOf)
		if before, seen := plain[p.TabID]; seen {
			shell = shell && before
		}
		plain[p.TabID] = shell
		byTab[p.TabID] = append(byTab[p.TabID], p.PaneID)
	}
	n.mu.Unlock()
	number := map[string]int{}
	for _, t := range snap.Slots {
		number[t.ID] = t.Number
	}
	for _, t := range slices.Sorted(maps.Keys(byTab)) {
		if plain[t] && (tab == "" || number[t] > number[tab] || number[t] == number[tab] && t > tab) {
			tab = t
		}
	}
	if tab == "" {
		return "", "", false
	}
	panes := byTab[tab]
	slices.SortFunc(panes, func(a, b string) int {
		ia, aok := snap.PaneIndex[a]
		ib, bok := snap.PaneIndex[b]
		if aok && bok && ia != ib {
			return cmp.Compare(ia, ib)
		}
		return cmp.Compare(a, b)
	})
	return panes[0], tab, true
}

// herdrMissing is engine_missing for a call that needed classic herdr's own server, which did not answer (err);
// startErr is why starting it did not help, nil when it was not tried or seemed to work. The hub words it in the
// reader's language by its reason (apierr's engine_missing).
func herdrMissing(ctx context.Context, err, startErr error) error {
	reason := engineUnavailable
	if startErr != nil && !errors.Is(startErr, errHerdrNotInstalled) {
		reason = engineStartFailed
	}
	name := cmp.Or(proto.EngineNames[proto.EngineHerdr], proto.EngineHerdr)
	return refusal(engineMissing, i18n.T(i18n.From(ctx), "rpc-errors.engine_"+reason, i18n.Args{"engine": name}),
		map[string]any{"detail": herdrMissingDetail(err, startErr), "engine": proto.EngineHerdr, "reason": reason})
}
