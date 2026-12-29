package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The standalone terminal (docs/integrations/terminal.md "Standalone terminal"): any pane of the terminal host can be opened as a terminal,
// agent or plain shell. The terminal stream (terminal.go) addresses a session by id; a pane with no agent session has
// none, so it is addressed as "pane:<pane id>". Only the terminal calls (watch, unwatch, screen reads) understand
// that address — session.send, interrupt and the rest still need a session, so a pane address can never be used to
// type into a shell through the chat paths.

// panePrefix starts the stream id of a pane addressed directly.
const panePrefix = "pane:"

// paneListMaxAge: a layout the node took this recently answers panes.list without another snapshot. The node takes
// one on every herdr change anyway; this only covers a first call and a host that stopped telling.
const paneListMaxAge = 3 * time.Second

// terminalPane is the pane a terminal call is about: the pane named by a "pane:" address when the host has it, else
// the pane of the agent session id.
func (n *Node) terminalPane(ctx context.Context, id string) (string, error) {
	if pane, ok := strings.CutPrefix(id, panePrefix); ok {
		return n.shellPane(ctx, pane)
	}
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		if p, ok := n.keptPane(id); ok { // a stopped agent's terminal: the shell it left (stopped.go, #4754)
			return p.PaneID, nil
		}
	}
	return pane, err
}

// shellPane checks that pane is one the host lists (a snapshot is taken when the one kept does not have it: a tab
// opened a moment ago), so a stream cannot be pointed at anything else.
func (n *Node) shellPane(ctx context.Context, pane string) (string, error) {
	if pane == "" {
		return "", errors.New("no pane")
	}
	if n.hasPane(pane) {
		return pane, nil
	}
	if err := n.refreshHosts(ctx); err == nil && n.hasPane(pane) {
		return pane, nil
	}
	return "", fmt.Errorf("pane %s is not running", pane)
}

func (n *Node) hasPane(pane string) bool {
	for _, l := range n.panes.View().Layouts() {
		for p := range l.Panes() {
			if p.PaneID == pane {
				return true
			}
		}
	}
	return false
}

// canSplit and canCloseTab: the host splits a pane (host.Splitter) / closes a whole tab (host.SlotCloser) now, as far
// as it knows without asking: an Orca that answered method_not_found to the call no longer offers it (#17043).
func canSplit(h host.Host) bool {
	if o, ok := h.(*orcaHost); ok {
		return o.CanSplit()
	}
	_, ok := h.(host.Splitter)
	return ok
}

func canCloseTab(h host.Host) bool {
	if o, ok := h.(*orcaHost); ok {
		return o.CanCloseSlot()
	}
	_, ok := h.(host.SlotCloser)
	return ok
}

// listPanes is the terminal browser's tree: from the layouts the node keeps, refreshed first when they are older
// than paneListMaxAge (or a host has none yet).
func (n *Node) listPanes(ctx context.Context) (proto.PanesResponse, error) {
	hs := n.hosts.All()
	if len(hs) == 0 {
		return proto.PanesResponse{}, errNoHost
	}
	v := n.panes.View()
	stale := false
	for _, h := range hs {
		l, ok := v.LayoutOf(h.Kind())
		if !ok || time.Since(l.At()) > paneListMaxAge {
			stale = true
		}
	}
	if stale {
		if err := n.refreshHosts(ctx); err != nil && !n.panes.View().HasLayout() {
			return proto.PanesResponse{}, err
		}
	}
	out := proto.PanesResponse{Hosts: []proto.PaneHost{}}
	caps := map[string]proto.PaneHost{} // what each host can do; asked outside the lock (a first ask may run a process)
	for _, h := range hs {
		c := proto.PaneHost{}
		if st, ok := h.(host.Streamer); ok {
			c.Stream = st.CanObserve()
		}
		if ct, ok := h.(host.Controller); ok {
			c.Control = ct.CanControl()
		}
		_, c.NewTab = h.(host.Launcher)
		c.Worktree = localws.CanWorktree(h)
		c.Abilities = n.paneAbilities(h)
		caps[h.Kind()] = c
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	v = n.panes.View()
	sessionOf := paneSessions(v)
	for _, h := range hs {
		l, ok := v.LayoutOf(h.Kind())
		if !ok {
			continue
		}
		ph := caps[h.Kind()]
		ph.Kind, ph.Workspaces, ph.Tabs, ph.Panes = proto.PaneHostKind(h.Kind()), []proto.PaneSpace{}, []proto.PaneTab{}, []proto.PaneItem{}
		home := homeSpaceIn(h, l) // the home space (panes_home.go), on the host that keeps it
		for s := range l.SpaceValues() {
			space := proto.PaneSpace{ID: proto.PaneWorkspaceID(s.ID), Label: s.Label, Number: s.Number, Cwd: s.Cwd, Branch: s.Branch}
			if s.ID == home {
				space.Role = proto.PaneSpaceRoleHome
			}
			ph.Workspaces = append(ph.Workspaces, space)
		}
		sort.Slice(ph.Workspaces, func(i, j int) bool {
			a, b := ph.Workspaces[i], ph.Workspaces[j]
			return a.Number < b.Number || a.Number == b.Number && a.ID < b.ID
		})
		for t := range l.SlotValues() {
			ph.Tabs = append(ph.Tabs, proto.PaneTab{ID: proto.PaneTabID(t.ID), WorkspaceID: proto.PaneWorkspaceID(t.SpaceID), Label: t.Label, Number: t.Number})
		}
		sort.Slice(ph.Tabs, func(i, j int) bool {
			a, b := ph.Tabs[i], ph.Tabs[j]
			return a.Number < b.Number || a.Number == b.Number && a.ID < b.ID
		})
		for p := range l.Panes() {
			if p.PaneID == "" {
				continue
			}
			item := proto.PaneItem{Pane: p.PaneID, Terminal: panePrefix + p.PaneID, TabID: proto.PaneTabID(p.TabID),
				WorkspaceID: proto.PaneWorkspaceID(p.WorkspaceID), Agent: p.Agent, Status: proto.PaneItemStatus(p.AgentStatus),
				Title: p.Title, Cwd: p.Cwd, SessionID: wireids.SessionID(sessionOf[p.PaneID])}
			if id := n.personaTabLocked(v, p); validID(id) && p.Agent == "" && item.SessionID == "" {
				item.AgentSession = id // the terminal a stopped agent left (stopped.go)
			}
			ph.Panes = append(ph.Panes, item)
		}
		out.Hosts = append(out.Hosts, ph)
	}
	return out, nil
}

// paneSessions maps each pane an agent session of the node runs in to that session (the lowest id when two
// claim a pane, the same one every time).
func paneSessions(v panes.View) map[string]string {
	sessionOf := map[string]string{}
	for id, a := range v.Agents() {
		if a.PaneID == "" {
			continue
		}
		if old, ok := sessionOf[a.PaneID]; !ok || id < old {
			sessionOf[a.PaneID] = id
		}
	}
	return sessionOf
}

// plainShellLocked says whether p is a plain shell as panes.list lists it: no agent in it, no agent session of the
// node's on it (sessionOf, paneSessions), and not the terminal a stopped agent left (agent_session). n.mu is held.
func (n *Node) plainShellLocked(v panes.View, p host.Agent, sessionOf map[string]string) bool {
	return p.Agent == "" && sessionOf[p.PaneID] == "" && !validID(n.personaTabLocked(v, p))
}

// paneAbilities is what the menu methods (panes_actions.go, rename.go) can do on h, from what h implements: the
// clients gate their items on it, not on the host's name (#17053), so a host that gains Splitter or SlotCloser gets its
// items without a client change. Split and close tab go through canSplit / canCloseTab: an older Orca without the call
// reports false (#17043).
func (n *Node) paneAbilities(h host.Host) *proto.PaneAbilities {
	_, organizes := h.(host.Organizer)
	return &proto.PaneAbilities{Rename: organizes, ClosePane: organizes, Split: canSplit(h), CloseTab: canCloseTab(h),
		Git: drivesScreen(h), RunHere: n.runsHere(h), HomeSpace: keepsHomeSpace(h)}
}

// runsHere is what runAgentInPane asks of the host before it looks at the pane: a start goes through the default
// engine's launcher, so only in that host's panes, and the host must name a pane's foreground programs to tell a shell
// prompt.
func (n *Node) runsHere(h host.Host) bool {
	launch, err := n.launcherFor(n.defaultKind())
	if err != nil {
		return false
	}
	lh, ok := launch.(host.Host)
	if !ok || lh.Kind() != h.Kind() {
		return false
	}
	_, names := h.(host.ForegroundNamer)
	return names
}

// newShell opens a plain shell: a new tab in workspace ws of the host kind (herdr tab create --no-focus, so the
// computer's own view does not jump). It starts in the workspace's directory as the host reported it, or in dir when the
// file page asks for its folder (#5832: a folder the read guard lets the page see, given to the host as the tab's
// starting directory, never typed into the shell; Orca, whose terminals take none, gets it with the request that makes
// the terminal: openShell), and is named shell, shell-2…. With dir and no ws, the first workspace
// of a host that opens tabs; when that host has none yet, a new workspace in dir (newShellSpace). Only a user's explicit
// action calls this.
func (n *Node) newShell(ctx context.Context, kind, ws, dir string) (proto.NewShellResult, error) {
	kind = spaceHostKind(kind)
	start, err := n.shellFolder(dir)
	if err != nil {
		return proto.NewShellResult{}, err
	}
	if start != "" && n.isRuntimeWorkspace(ws) {
		// A runtime's workspace (a Paseo session's workspace_id) has no terminal: the shell opens in the terminal
		// engine's workspace that holds the folder, else in a new one there; never in one that only happens to be first.
		if kind, ws = n.launchSpaceHolding(ctx, start); ws == "" {
			return n.newShellSpace(ctx, "", start)
		}
	}
	picked := false // ws is not the user's choice but the first workspace (firstLaunchSpace)
	if ws == "" && start != "" {
		if ws = n.firstLaunchSpace(kind); ws == "" {
			return n.newShellSpace(ctx, kind, start)
		}
		picked = true
	}
	if ws == "" {
		return proto.NewShellResult{}, errors.New("no workspace")
	}
	var launch host.Launcher
	for _, h := range n.hosts.All() {
		if l, ok := h.(host.Launcher); ok && (kind == "" || h.Kind() == kind) {
			if _, has := n.spaceOf(h.Kind(), ws); has {
				launch = l
				break
			}
		}
	}
	if launch == nil {
		return proto.NewShellResult{}, fmt.Errorf("workspace %s is not on a host that can open tabs", ws)
	}
	space, _ := n.spaceOf(launch.(host.Host).Kind(), ws)
	cwd := cmp.Or(start, space.Cwd)
	if cwd == "" { // a workspace the host reports no directory for: the home directory, like a new terminal window
		cwd, _ = os.UserHomeDir()
	}
	target := ws
	if _, places := launch.(shellOpener); places && picked {
		target = "" // a host that places the user's shell itself (Orca) takes the workspace holding the folder
	}
	created, err := openShell(ctx, launch, target, cwd, tabLabel("shell", n.tabLabels(ctx, launch, ws)))
	if err != nil {
		return proto.NewShellResult{}, hostFailure(ctx, "terminal_open_failed", err)
	}
	return n.shellCreated(ctx, launch, created)
}

// shellFolder is the folder a new shell asked for starts in: dir resolved ("~" the home folder) with its links
// followed, when the read guard lets the device see it and it is a folder; "" when dir is empty.
func (n *Node) shellFolder(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", nil
	}
	_, real, err := n.resolveDir(dir, "")
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", fmt.Errorf("%s is not a folder", dir)
	}
	return real, nil
}

// shellOpener is a host that opens the user's own shell (New Terminal, Open Terminal Here) differently from a tab it
// types a command into: Orca, whose terminals do not take a starting directory, has the new shell put in its folder
// and gives it no launch grant (orcaHost.OpenShell). space "" is a new space for cwd, as CreateSpace.
type shellOpener interface {
	OpenShell(ctx context.Context, space, cwd, label string) (*host.Created, error)
}

// openShell opens the user's shell in cwd: in space, else in a new space (CreateSpace), on launch.
func openShell(ctx context.Context, launch host.Launcher, space, cwd, label string) (*host.Created, error) {
	if o, ok := launch.(shellOpener); ok {
		return o.OpenShell(ctx, space, cwd, label)
	}
	if space == "" {
		return launch.CreateSpace(ctx, cwd, label)
	}
	return launch.CreateSlot(ctx, space, cwd, label)
}

// newShellSpace opens the shell as the first tab of a new workspace in dir, named after it, on the first host (of kind,
// when given) that opens tabs: a computer whose engine is running with no workspace yet still gets a terminal, the way
// an Agent start does (newTab).
func (n *Node) newShellSpace(ctx context.Context, kind, dir string) (proto.NewShellResult, error) {
	launch, created, err := n.openSpace(ctx, kind, dir, "shell", true)
	if errors.Is(err, errNoLauncher) {
		return proto.NewShellResult{}, errors.New("no workspace")
	}
	if err != nil {
		return proto.NewShellResult{}, hostFailure(ctx, "terminal_open_failed", err)
	}
	return n.shellCreated(ctx, launch, created)
}

// errNoLauncher: no host of the machine opens tabs (it enables no terminal engine).
var errNoLauncher = errors.New("no host that opens tabs")

// launchSpace makes a new workspace in dir, named after it, on the first host (of kind, when given) that opens tabs,
// its first tab named after label (label, label-2… as the workspace's tabs leave free).
func (n *Node) launchSpace(ctx context.Context, kind, dir, label string) (host.Launcher, *host.Created, error) {
	return n.openSpace(ctx, kind, dir, label, false)
}

// openSpace is launchSpace; userShell: its tab is the user's own shell (openShell), not one a command is typed into.
func (n *Node) openSpace(ctx context.Context, kind, dir, label string, userShell bool) (host.Launcher, *host.Created, error) {
	for _, h := range n.hosts.All() {
		launch, ok := h.(host.Launcher)
		if !ok || (kind != "" && h.Kind() != kind) {
			continue
		}
		var created *host.Created
		var err error
		if userShell {
			created, err = openShell(ctx, launch, "", dir, filepath.Base(dir))
		} else {
			created, err = launch.CreateSpace(ctx, dir, filepath.Base(dir))
		}
		if err != nil {
			return launch, nil, err
		}
		if created != nil && created.SlotID != "" {
			var taken map[string]bool
			if _, ok := launch.(*herdrCoreHost); ok {
				taken = n.tabLabels(ctx, launch, created.SpaceID) // CreateSpace can reuse an app space by its folder
			}
			_ = renameSlot(ctx, launch, created.SlotID, tabLabel(label, taken))
		}
		return launch, created, nil
	}
	return nil, nil, errNoLauncher
}

// launchSpaceHolding is the workspace, and its host's kind, of a host that opens tabs whose folder is dir or holds it,
// the deepest one: where a terminal for a folder of a runtime's workspace goes (a Paseo session's, which has none of
// its own). "" when none does but one in the home folder or at the root, which hold everything and so nothing in
// particular.
func (n *Node) launchSpaceHolding(ctx context.Context, dir string) (kind, ws string) {
	home, depth := realPath(filepath.Clean(n.home)), -1
	for _, h := range n.hosts.All() {
		if _, ok := h.(host.Launcher); !ok {
			continue
		}
		s, err := spaceHoldingDirectory(ctx, h, dir)
		if err != nil || s.Workspace() == "" || s.Cwd() == home || s.Cwd() == string(filepath.Separator) {
			continue
		}
		if len(s.Cwd()) > depth {
			kind, ws, depth = h.Kind(), s.Workspace(), len(s.Cwd())
		}
	}
	return kind, ws
}

// errNoPaneCreated: the engine said a new tab was made but named no pane in it.
var errNoPaneCreated = errors.New("the engine answered with no pane")

// shellCreated answers with the new shell's pane once it is in the layout the terminal call checks.
func (n *Node) shellCreated(ctx context.Context, launch host.Launcher, created *host.Created) (proto.NewShellResult, error) {
	if created == nil || created.Pane.ID == "" {
		return proto.NewShellResult{}, hostFailure(ctx, "terminal_open_failed", errNoPaneCreated)
	}
	pane := created.Pane.String()
	_ = n.refreshHosts(ctx, launch.(host.Host))
	return proto.NewShellResult{Pane: pane, Terminal: panePrefix + pane, TabID: proto.PaneTabID(created.SlotID)}, nil
}

// firstLaunchSpace is a workspace of the first host (of kind, when given) that opens tabs, by its id's order; "" when
// none (Open Terminal Here from a computer's page, which names no workspace). Never the home space (panes_home.go):
// that one holds the user's own shells, not a folder's.
func (n *Node) firstLaunchSpace(kind string) string {
	for _, h := range n.hosts.All() {
		if _, ok := h.(host.Launcher); !ok || (kind != "" && h.Kind() != kind) {
			continue
		}
		v := n.panes.View()
		l, _ := v.LayoutOf(h.Kind())
		ids := make([]string, 0, l.SpaceCount())
		for id, s := range l.Spaces() {
			if !homeSpaceCandidate(h, s) {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			slices.Sort(ids)
			return ids[0]
		}
	}
	return ""
}

// spaceOf is a workspace of a host's last layout.
func (n *Node) spaceOf(kind, ws string) (host.Space, bool) {
	l, ok := n.panes.View().LayoutOf(kind)
	if !ok {
		return host.Space{}, false
	}
	return l.Space(ws)
}

// paneForegroundWait bounds how long panes.list waits for the programs in front of its plain panes.
var paneForegroundWait = 1500 * time.Millisecond

// paneForegrounds names the program in front of each pane with no agent (herdr: pane.process_info) for the terminal
// list (#4754): "zsh" at a prompt, "vim", "npm"… Nothing on the screen is read; a pane the host cannot answer for in
// time keeps none.
func (n *Node) paneForegrounds(ctx context.Context, out *proto.PanesResponse) {
	ctx, cancel := context.WithTimeout(ctx, paneForegroundWait)
	defer cancel()
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for hi := range out.Hosts {
		fg, ok := n.hosts.Get(string(out.Hosts[hi].Kind)).(host.ForegroundNamer)
		if !ok {
			continue
		}
		for pi := range out.Hosts[hi].Panes {
			p := &out.Hosts[hi].Panes[pi]
			if p.Agent != "" {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				if names, err := fg.PaneForeground(ctx, n.hosts.Ref(p.Pane)); err == nil {
					p.Foreground = frontProgram(names)
				}
			}()
		}
	}
	wg.Wait()
}

// frontProgram is the program a pane shows in front: the first that is not a shell, else its shell, without a login
// shell's leading "-" or a directory.
func frontProgram(names []string) string {
	pick := ""
	for _, name := range names {
		if !shellProgram(name) {
			pick = name
			break
		}
		if pick == "" {
			pick = name
		}
	}
	return filepath.Base(strings.TrimPrefix(pick, "-"))
}
