package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/localport"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/machineops/local/portscan"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// The ports the agents listen on (docs/operations/ports.md): each live agent's processes — what runs under it and what else
// runs on its terminal — and the TCP ports they listen on that answer HTTP, with the page's title. They go out with
// the session list; the list is pushed again only when they change.
//
// Process/socket enumeration and attribution live in machineops/local/portscan. This file keeps the
// Node's sweep loop, per-pane probe cache, listener cache, and port.dial / port.probe RPC handlers.

type portState struct {
	mu     sync.Mutex
	byPane map[string][]proto.Port // pane -> its ports, as last found
	probes map[string]portProbe    // "pid:port" -> what asking it found
	kick   chan struct{}
	// scanErr: the last scan's error, logged when it first happens and when scans work again, not every scan
	// (only scanPorts, on watchPorts' goroutine, touches it).
	scanErr string
	// roots: each live pane's foreground processes as the host last reported them (only scanPorts touches it).
	roots map[string]portscan.PaneRoots
	// lsof: the last socket listing on macOS (only scanPorts touches it); relist: the next scan that gets as far as
	// the socket listing reads it even if kicked (a forward found nothing listening on a port the list has).
	lsof    listenerCache
	procs   map[int]portscan.Proc
	procsAt time.Time
	relist  atomic.Bool
}

// listenerCache keeps the last socket listing where reading one runs a command (lsof on macOS, #21939).
// fresh and listed stay directly accessible to the untouched darwin re-exec test.
type listenerCache struct {
	seen   map[int]portscan.Proc // the owned processes at the last scan
	fresh  time.Time             // when one of them last appeared (a pid not seen before, or seen as another process)
	listed time.Time             // when ls was read
	ls     []portscan.Listener   // the last listing
	ok     bool                  // ls is usable: there was one, and the last attempt did not fail
}

// listeners are pids' listeners: from list on a sweep (kicked false), after a new process, after a failed listing or
// once the last listing is portSweep old, else the last listing's for those of pids still there.
func (c *listenerCache) listeners(pids []int, procs map[int]portscan.Proc, kicked bool, now time.Time,
	list func(pids []int) ([]portscan.Listener, error)) ([]portscan.Listener, error) {
	seen := make(map[int]portscan.Proc, len(pids))
	for _, pid := range pids {
		p := procs[pid]
		if q, in := c.seen[pid]; !in || q != p {
			c.fresh = now
		}
		seen[pid] = p
	}
	c.seen = seen
	if kicked && c.ok && now.Sub(c.fresh) >= portscan.PortQuiet && now.Sub(c.listed) < portscan.PortSweep {
		var out []portscan.Listener
		for _, l := range c.ls {
			if _, in := seen[l.PID()]; in {
				out = append(out, l)
			}
		}
		return out, nil
	}
	ls, err := list(pids)
	c.ls, c.ok, c.listed = ls, err == nil, now
	return ls, err
}

type portProbe struct {
	localport.Result
	tries int
}

// listener is one listening TCP socket (kept for out-of-slice root callers and untouched Windows re-exec tests).
type listener struct {
	pid  int
	port int
	addr string // what it is bound to: 127.0.0.1, 0.0.0.0, ::, ::1, a LAN address
	cmd  string
}

// proc is one process: its parent and its controlling terminal ("" when none).
type proc struct {
	ppid int
	tty  string
	cmd  string
}

// procChildren is each process's children, in pid order.
func procChildren(procs map[int]proc) map[int][]int {
	children := map[int][]int{}
	for pid, p := range procs {
		if p.ppid > 0 && p.ppid != pid {
			children[p.ppid] = append(children[p.ppid], pid)
		}
	}
	for _, c := range children {
		slices.Sort(c)
	}
	return children
}

// kickPorts asks for a scan soon (a transcript grew: a tool call may have started a server).
func (n *Node) kickPorts() {
	select {
	case n.ports.kick <- struct{}{}:
	default:
	}
}

// recheckPorts asks for a scan soon that lists the sockets again (a forward found nothing listening: the port may be
// gone, which a reused listing would not show).
func (n *Node) recheckPorts() {
	n.ports.relist.Store(true)
	n.kickPorts()
}

// mayReuseListing: whether a scan about to list the sockets may reuse the last listing: only a kicked one, and not
// when a recheck was asked for since the last listing.
func (n *Node) mayReuseListing(kicked bool) bool {
	return !n.ports.relist.Swap(false) && kicked
}

// watchPorts scans while the node serves the hub.
func (n *Node) watchPorts(ctx context.Context) {
	t := time.NewTicker(portscan.PortSweep)
	defer t.Stop()
	var last time.Time
	for {
		kicked := false
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-n.ports.kick:
			kicked = true
			select {
			case <-ctx.Done():
				return
			case <-time.After(max(500*time.Millisecond, time.Until(last.Add(portscan.PortKickGap)))):
			}
		}
		last = time.Now()
		if n.scanPorts(ctx, kicked) {
			n.notifySessions()
		}
	}
}

// scanPorts finds each live agent's ports; changed: they differ from the last scan.
func (n *Node) scanPorts(ctx context.Context, kicked bool) (changed bool) {
	panes := map[string]bool{}
	for _, a := range n.panes.View().Agents() {
		if a.PaneID != "" {
			panes[a.PaneID] = true
		}
	}
	failed := func(err error) bool {
		if e := err.Error(); e != n.ports.scanErr {
			n.logger.Printf("ports: %v (logged again only if it changes)", err)
			n.ports.scanErr = e
		}
		return false
	}
	var procs map[int]portscan.Proc
	if len(panes) > 0 {
		now := time.Now()
		if kicked && runtime.GOOS == "linux" && n.ports.procs != nil && now.Sub(n.ports.procsAt) < time.Second {
			procs = n.ports.procs
		} else {
			var err error
			if procs, err = portscan.ListProcs(ctx, updateProcessArgv); err != nil {
				return failed(err)
			}
			n.ports.procs, n.ports.procsAt = procs, now
		}
	}
	roots := map[string][]int{}
	kept := map[string]portscan.PaneRoots{}
	for pane := range panes {
		if r, ok := n.ports.roots[pane].Reuse(procs); ok {
			roots[pane], kept[pane] = r.PIDs(), r
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		pids, err := n.paneProcesses(pctx, pane)
		cancel()
		if err != nil || len(pids) == 0 {
			continue
		}
		roots[pane] = pids
		// Kept only for the agent itself: a shell first (claude not started yet) stays while claude starts under it.
		if lead, ok := procs[pids[0]]; ok && !shellProgram(lead.Cmd()) {
			kept[pane] = portscan.NewPaneRoots(pids, procs)
		}
	}
	n.ports.roots = kept
	var found map[string][]portscan.Listener
	if len(roots) > 0 {
		var err error
		lsof := func(ctx context.Context, pids []int) ([]portscan.Listener, error) {
			reuse := n.mayReuseListing(kicked)
			return n.ports.lsof.listeners(pids, procs, reuse, time.Now(), func(pids []int) ([]portscan.Listener, error) {
				return portscan.DefaultOSListeners(ctx, pids)
			})
		}
		if found, err = portscan.ScanListeners(ctx, procs, roots, n.panesOfPID, lsof); err != nil {
			return failed(err)
		}
	}
	if n.ports.scanErr != "" {
		n.logger.Printf("ports: scanning again")
		n.ports.scanErr = ""
	}
	next := n.probePanes(ctx, found)
	n.ports.mu.Lock()
	defer n.ports.mu.Unlock()
	changed = portscan.PortsKey(next) != portscan.PortsKey(n.ports.byPane)
	n.ports.byPane = next
	return changed
}

// panesOfPID are the panes a process's engine pane variables name, as the hosts write PaneIDs.
func (n *Node) panesOfPID(pid int) []string { return n.enginePaneRefs(paneEnvOfPID(pid)) }

// portsOf is a pane's ports from the last scan.
func (n *Node) portsOf(pane string) []proto.Port {
	if pane == "" {
		return nil
	}
	n.ports.mu.Lock()
	defer n.ports.mu.Unlock()
	return n.ports.byPane[pane]
}

// listedPort is the listener the last scan found on port, if any (where to dial it).
func (n *Node) listedPort(port int) (proto.Port, bool) {
	n.ports.mu.Lock()
	defer n.ports.mu.Unlock()
	for _, ps := range n.ports.byPane {
		for _, p := range ps {
			if p.Port == port {
				return p, true
			}
		}
	}
	return proto.Port{}, false
}

// probePanes is each pane's listeners that answer HTTP.
func (n *Node) probePanes(ctx context.Context, found map[string][]portscan.Listener) map[string][]proto.Port {
	next := map[string][]proto.Port{}
	live := map[string]bool{}
	for pane, ls := range found {
		if ps := n.httpPorts(ctx, ls, live); len(ps) > 0 {
			next[pane] = ps
		}
	}
	n.ports.mu.Lock()
	for key := range n.ports.probes {
		if !live[key] {
			delete(n.ports.probes, key)
		}
	}
	n.ports.mu.Unlock()
	return next
}

// httpPorts keeps the listeners that answer HTTP, one per port, with their titles.
func (n *Node) httpPorts(ctx context.Context, ls []portscan.Listener, live map[string]bool) []proto.Port {
	var out []proto.Port
	seen := map[int]bool{}
	for _, l := range ls {
		if seen[l.Port()] {
			continue
		}
		key := strconv.Itoa(l.PID()) + ":" + strconv.Itoa(l.Port())
		live[key] = true
		n.ports.mu.Lock()
		if n.ports.probes == nil {
			n.ports.probes = map[string]portProbe{}
		}
		pr, ok := n.ports.probes[key]
		n.ports.mu.Unlock()
		if !ok || (pr.Pending() && pr.tries < 5) {
			got := portProbe{Result: localport.Probe(ctx, l.Port(), l.Addr())}
			got.tries = pr.tries + 1
			pr = got
			n.ports.mu.Lock()
			n.ports.probes[key] = pr
			n.ports.mu.Unlock()
		}
		if !pr.HTTP() {
			continue
		}
		seen[l.Port()] = true
		out = append(out, proto.Port{Port: l.Port(), Addr: l.Addr(), PID: l.PID(), Process: l.Cmd(), Title: pr.Title()})
	}
	slices.SortFunc(out, func(a, b proto.Port) int { return a.Port - b.Port })
	return out
}

// Minimal root bridges kept solely for out-of-slice root callers (agyoutside.go, agyinput.go,
// agyroots.go, hostherdrcore*, orca_terminal_close.go) and untouched re-exec tests (ports_windows_test.go).

func listProcs(ctx context.Context) (map[int]proc, error) {
	procs, err := portscan.ListProcs(ctx, updateProcessArgv)
	if err != nil {
		return nil, err
	}
	out := make(map[int]proc, len(procs))
	for pid, p := range procs {
		out[pid] = proc{ppid: p.PPID(), tty: p.TTY(), cmd: p.Cmd()}
	}
	return out, nil
}

func scanListeners(ctx context.Context, procs map[int]proc, roots map[string][]int,
	panesOf func(pid int) []string, lsof func(ctx context.Context, pids []int) ([]listener, error)) (map[string][]listener, error) {
	psProcs := make(map[int]portscan.Proc, len(procs))
	for pid, p := range procs {
		psProcs[pid] = portscan.NewProc(p.ppid, p.tty, p.cmd)
	}
	var psLsof func(ctx context.Context, pids []int) ([]portscan.Listener, error)
	if lsof != nil {
		psLsof = func(ctx context.Context, pids []int) ([]portscan.Listener, error) {
			ls, err := lsof(ctx, pids)
			if err != nil {
				return nil, err
			}
			out := make([]portscan.Listener, 0, len(ls))
			for _, l := range ls {
				out = append(out, portscan.NewListener(l.pid, l.port, l.addr, l.cmd))
			}
			return out, nil
		}
	}
	found, err := portscan.ScanListeners(ctx, psProcs, roots, panesOf, psLsof)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]listener, len(found))
	for pane, ls := range found {
		out[pane] = fromPortscanListeners(ls)
	}
	return out, nil
}

func lsofListeners(ctx context.Context, pids []int) ([]listener, error) {
	ls, err := portscan.LsofListeners(ctx, pids)
	if err != nil {
		return nil, err
	}
	return fromPortscanListeners(ls), nil
}

func procfsListeners(root string, pids []int) []listener {
	return fromPortscanListeners(portscan.ProcfsListeners(root, pids))
}

func fromPortscanListeners(in []portscan.Listener) []listener {
	out := make([]listener, 0, len(in))
	for _, l := range in {
		out = append(out, listener{pid: l.PID(), port: l.Port(), addr: l.Addr(), cmd: l.Cmd()})
	}
	return out
}

// portDial is port.dial: a stream (streams.Mux) to the port on this machine, at the address the scan found it on,
// else at loopback. Only this machine's own addresses are ever dialed.
func (n *Node) portDial(ctx context.Context, params json.RawMessage) (any, error) {
	var p devicewire.PortDial
	if err := json.Unmarshal(params, &p); err != nil || p.ID == "" || p.Port <= 0 || p.Port > 65535 {
		return nil, errors.New("port.dial: need id and port")
	}
	link := p.Link && p.Port == termhost.ScreenSharingPort && p.Pair != "" && n.screenLinks() != nil
	if link && p.Attach {
		return n.reattachScreen(p.ID, p.Pair, false)
	}
	addr := ""
	if l, ok := n.listedPort(p.Port); ok {
		addr = l.Addr
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := portscan.DialPort(dctx, p.Port, addr)
	if err != nil {
		n.recheckPorts() // it may be gone: the list says so sooner
		return nil, &rpc.Error{Code: "port_gone", Message: fmt.Sprintf("nothing is listening on port %d", p.Port)}
	}
	if err := n.streams.Open(p.ID); err != nil {
		_ = c.Close()
		return nil, err
	}
	if p.KeepAwake {
		c = &watchedConn{Conn: c, done: awake.watch()}
	}
	if p.Port == termhost.ScreenSharingPort && p.Pair != "" {
		if media := n.screenMedia(); media != nil {
			c = media.Observe(p.Pair, c)     // follow Screen Sharing's login so screen.dial can bind to it (#3954)
			media.AskPermission(p.Pair, nil) // once it signs in: macOS asks for the helper's grant, once per version
		}
		if n.inputs != nil {
			c = n.inputs.wrap(p.Pair, c) // the phone's scroll records out of the stream, to Persona Input (#7775)
		}
	}
	if link {
		// The hub can disable sessions while the TCP dial is in flight.
		n.linksMu.Lock()
		links := n.screenLinks()
		if links != nil {
			relay := links.Open(p.Pair, c)
			n.linksMu.Unlock()
			n.streams.Start(p.ID, relay)
			return map[string]any{"link": 1}, nil
		}
		n.linksMu.Unlock()
	}
	if tcp, ok := c.(streams.HalfCloseConn); ok && p.StreamVersion == devicewire.PortStreamHalfCloseV1 {
		n.streams.StartHalfClose(p.ID, tcp, true)
		return devicewire.PortDialReply{StreamVersion: p.StreamVersion}, nil
	}
	n.streams.Start(p.ID, c)
	return map[string]any{}, nil
}

// reattachScreen is a hub relay rejoining the live screen session for pair (#6398).
func (n *Node) reattachScreen(id, pair string, video bool) (any, error) {
	s := n.screenSession(pair)
	if s == nil || (video && !s.HasVideo()) {
		return nil, &rpc.Error{Code: "session_gone", Message: "no live screen session for this pair"}
	}
	if err := n.streams.Open(id); err != nil {
		return nil, err
	}
	relay, ok := s.Reattach(video)
	if !ok {
		n.streams.Abort(id, errors.New("the screen session ended"))
		return nil, &rpc.Error{Code: "session_gone", Message: "the screen session ended"}
	}
	n.streams.Start(id, relay)
	return map[string]any{"link": 1}, nil
}

// portProbeRPC is port.probe: whether anything answers on the port here, and its page's title.
func (n *Node) portProbeRPC(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Port int `json:"port"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Port <= 0 || p.Port > 65535 {
		return nil, errors.New("port.probe: need a port")
	}
	addr := ""
	if l, ok := n.listedPort(p.Port); ok {
		addr = l.Addr
	}
	pr := localport.Probe(ctx, p.Port, addr)
	if !pr.HTTP() && pr.Title() == "" {
		// Not HTTP, or nothing there: tell them apart by connecting.
		dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		c, err := localport.Dial(dctx, p.Port, addr)
		cancel()
		if err != nil {
			return map[string]any{"port": p.Port, "listening": false}, nil
		}
		_ = c.Close()
	}
	return map[string]any{"port": p.Port, "listening": true, "http": pr.HTTP(), "title": pr.Title()}, nil
}
