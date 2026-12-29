package node

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
)

// Antigravity data directories besides the default (#17097).
const (
	agyRootsRescan      = agy.RootsRescan
	agyRootsMaxProcs    = agy.RootsMaxProcs
	agyRootsScanTimeout = agy.RootsScanTimeout
)

type agyRootsState struct {
	mu     sync.Mutex
	extra  []string
	scan   agy.RootScanGate
	swarms agyswarm.Working // the Swarm workers at work (agyswarm.go)
}

var agyPaneRoots = (*Node).readAgyPaneRoots

func readAgyRootOfPID(pid int) string { return agy.RootFromEnvBytes(procEnvBytes(pid)) }

func agyHasConversation(root, conversation string) bool {
	return agy.HasConversation(root, conversation)
}

func (n *Node) agyRootFor(conversation string) string {
	return agy.ResolveRoot(
		n.agyDataRoot(),
		conversation,
		validID,
		&n.agyRoots.mu,
		&n.agyRoots.extra,
		n.agyCandidateDataRoots,
		n.agyScanRuntimeRoots,
		n.agyScanRoots,
	)
}

func (n *Node) agyRootForRuntime(h *runtimeConn, conversation string) string {
	if !validID(conversation) {
		return n.agyDataRoot()
	}
	if dir := h.agyDataDir(); dir != "" && agy.HasConversation(dir, conversation) {
		n.rememberAgyRoot(dir)
		return dir
	}
	return n.agyRootFor(conversation)
}

func (n *Node) rememberAgyRoot(dir string) {
	agy.RememberRoot(&n.agyRoots.mu, &n.agyRoots.extra, n.agyDataRoot(), dir)
}

func (n *Node) localAgyRuntimes() []*runtimeConn {
	if n.runtimes == nil {
		return nil
	}
	n.runtimes.mu.Lock()
	conns := slices.Collect(maps.Values(n.runtimes.conns))
	n.runtimes.mu.Unlock()
	var out []*runtimeConn
	for _, h := range conns {
		h.mu.Lock()
		ok := h.ready && agy.IsLocalCompactionRuntime(h.hello.Agent, h.hello.Runtime, h.daemon, h.hello.Caps.RemoteAgent)
		h.mu.Unlock()
		if ok {
			out = append(out, h)
		}
	}
	return out
}

func (n *Node) agyCandidateDataRoots() []string {
	var raw []string
	for _, h := range n.localAgyRuntimes() {
		raw = append(raw, h.agyDataDir())
	}
	launcherCache.Lock()
	for _, env := range launcherCache.agyEnvs {
		raw = append(raw, agyswarm.DataDirFromEnvMap(env))
	}
	launcherCache.Unlock()
	n.managed.mu.Lock()
	for _, l := range n.managed.byID {
		if l.AgentType() == agyAgent {
			raw = append(raw, agyswarm.DataDirFromEnvSlice(managedEnv(l)))
		}
	}
	n.managed.mu.Unlock()
	if profiles, err := loadAgyProfiles(n.home); err == nil {
		for _, p := range profiles {
			if p.Enabled {
				raw = append(raw, agyProfileData(agyProfileHome(n.home, p.ID)))
			}
		}
	}
	return agyswarm.CandidateDataRoots(n.agyDataRoot(), raw)
}

func (n *Node) agyPrefixForRoot(rootDir string) string {
	return agyswarm.PrefixForRoot(n.agyDataRoot(), rootDir, agyRuntimeID, func(yield func(string, string, string) bool) {
		for _, h := range n.localAgyRuntimes() {
			h.mu.Lock()
			rtID, dir, firstSID := h.hello.Runtime, h.hello.DataDir, ""
			if len(h.sessions) > 0 {
				firstSID = h.sessions[0].SessionID
			}
			h.mu.Unlock()
			if !yield(rtID, dir, firstSID) {
				return
			}
		}
	}, sameDir)
}

func (n *Node) agyScanRuntimeRoots() {
	def := n.agyDataRoot()
	for _, h := range n.localAgyRuntimes() {
		h.mu.Lock()
		ok, pid := h.sameUser && h.pid > 0 && h.hello.DataDir == "", h.pid
		h.mu.Unlock()
		if ok {
			n.agyRoots.scan.ScanPID(&n.agyRoots.mu, &n.agyRoots.extra, def, pid, time.Now, agyRootsRescan, readAgyRootOfPID)
		}
	}
}

func (n *Node) agyRootKnownFor(conversation string) string {
	return agy.ResolveKnownRoot(n.agyDataRoot(), conversation, validID, &n.agyRoots.mu, &n.agyRoots.extra)
}

func (n *Node) agyScanRoots() bool {
	var reported []agy.ReportedPane
	v := n.panes.View()
	for a := range v.HostAgents() {
		if a.Agent != agyAgent || a.PaneID == "" {
			continue
		}
		pair := v.AgyReported(panebind.PaneRow(a))
		herdr, hook := pair.Herdr(), pair.Hook()
		if validID(herdr) {
			reported = append(reported, agy.NewReportedPane(a.PaneID, herdr))
		}
		if validID(hook) && hook != herdr {
			reported = append(reported, agy.NewReportedPane(a.PaneID, hook))
		}
	}
	if len(reported) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), agyRootsScanTimeout)
	defer cancel()
	return agy.ScanReportedPanes(ctx, n.agyDataRoot(), reported, &n.agyRoots.mu, &n.agyRoots.extra, n.agyScanPaneRootsCtx)
}

func (n *Node) agyScanPaneRoots(pane string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), agyRootsScanTimeout)
	defer cancel()
	return n.agyScanPaneRootsCtx(ctx, pane)
}

func (n *Node) agyScanPaneRootsCtx(ctx context.Context, pane string) bool {
	return n.agyRoots.scan.ScanPane(ctx, &n.agyRoots.mu, &n.agyRoots.extra, n.agyDataRoot(), pane, time.Now, agyRootsRescan, func(c context.Context, p string) []string {
		return agyPaneRoots(n, c, p)
	})
}

func (n *Node) agyValidTranscriptPath(pane, path string) bool {
	return agyswarm.ValidTranscriptPath(n.agyDataRoot(), path, &n.agyRoots.mu, &n.agyRoots.extra, func() { n.agyScanPaneRoots(pane) }, pathUnder)
}

func (n *Node) readAgyPaneRoots(ctx context.Context, pane string) []string {
	roots, err := n.paneProcesses(ctx, pane)
	if err != nil || len(roots) == 0 {
		return nil
	}
	procs, err := listProcs(ctx)
	if err != nil {
		return nil
	}
	return agyswarm.WalkProcRoots(ctx, roots, procChildren(procs), agyRootsMaxProcs, readAgyRootOfPID)
}
