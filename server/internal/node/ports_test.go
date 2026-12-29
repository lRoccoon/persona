package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localport"
	"github.com/nwverse/persona/server/internal/node/machineops/local/portscan"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The probe: an HTML page gives its title, a JSON API is HTTP without one, a socket speaking something else is
// not listed, one that accepts and says nothing yet is pending, and a closed port is nothing.
func TestProbePort(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Host, "localhost:") {
			http.Error(w, "blocked host "+r.Host, http.StatusForbidden) // vite's host check
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><title>Dev page</title>")
	}))
	defer page.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	defer api.Close()
	other := rawServer(t, func(c net.Conn) { _, _ = c.Write([]byte("SSH-2.0-OpenSSH_9\r\n")) })
	silent := rawServer(t, func(c net.Conn) { time.Sleep(localport.Wait + time.Second) })

	ctx := context.Background()
	if got := localport.Probe(ctx, portOf(t, page.URL), "127.0.0.1"); !got.HTTP() || got.Title() != "Dev page" {
		t.Errorf("page: %+v", got)
	}
	if got := localport.Probe(ctx, portOf(t, api.URL), "127.0.0.1"); !got.HTTP() || got.Title() != "" {
		t.Errorf("api: %+v", got)
	}
	if got := localport.Probe(ctx, other, "0.0.0.0"); got.HTTP() {
		t.Errorf("ssh: %+v", got)
	}
	if got := localport.Probe(ctx, silent, "127.0.0.1"); !got.HTTP() || !got.Pending() {
		t.Errorf("silent: %+v", got)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if got := localport.Probe(ctx, closed, ""); got.HTTP() {
		t.Errorf("closed: %+v", got)
	}
}

// A live scan on this machine: a server this test process runs is found as the pane's, with its title; pushed
// again only when that changes; gone once it stops.
func TestScanPortsFindsTheAgentsServer(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("ports are scanned on Linux and macOS")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<title>Scanned</title>")
	}))
	port := portOf(t, srv.URL)
	// The pane's agent (its first process) is not there; the test process is the pane's other process, as the
	// shell a server runs under would be.
	h := &procHost{bareHost: bareHost{kind: host.Herdr}, pids: []int{1 << 30, os.Getpid()}}
	n := &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}}, nil),
		logger: log.New(os.Stderr, "", 0)}
	ctx := context.Background()
	if !n.scanPorts(ctx, false) {
		t.Fatal("the first scan with a server should be a change")
	}
	ps := n.portsOf("w1:p1")
	i := slices.IndexFunc(ps, func(p proto.Port) bool { return p.Port == port })
	if i < 0 {
		t.Fatalf("port %d not found in %+v", port, ps)
	}
	if ps[i].Title != "Scanned" || ps[i].PID != os.Getpid() {
		t.Fatalf("port = %+v", ps[i])
	}
	if n.scanPorts(ctx, false) {
		t.Fatal("nothing changed: no push")
	}
	srv.Close()
	n.scanPorts(ctx, false)
	if slices.ContainsFunc(n.portsOf("w1:p1"), func(p proto.Port) bool { return p.Port == port }) {
		t.Fatal("a stopped server is still listed")
	}
}

// The same real HTTP listener must stay hidden on the Agent and visible on a child server (#14681, #32001).
func TestScanPortsLeavesOutAgentBehindAWrapper(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("ports are scanned on Linux and macOS")
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	port := portOf(t, srv.URL)
	const wrapper = 1 << 30
	for _, child := range []bool{false, true} {
		agent, server := os.Getpid(), wrapper+1
		if child {
			agent, server = server, agent
		}
		front := []herdr.Process{
			{PID: wrapper, Name: "wrapper", Argv: []string{"/opt/claude-tools/bin/wrapper", "run", "--"}},
			{PID: agent, Name: "2.1.330", Argv: []string{"/home/me/.local/bin/claude"}},
			{PID: server, Name: "node", Argv: []string{"node", "server.js"}},
		}
		n, f, _ := herdrNode(t)
		f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"pane_id": "w1:p1", "foreground_processes": front}})
		seedLiveAgents(n, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}})
		n.scanPorts(context.Background(), false)
		if ps := n.portsOf("w1:p1"); slices.ContainsFunc(ps, func(p proto.Port) bool { return p.Port == port }) != child {
			t.Errorf("foreground child=%t: ports = %v", child, ps)
		}
		// Only the wrapper is reported. Resolve the Agent from the process tree before listing sockets.
		for _, cmd := range []string{"agy", "codex", "traex", "omp", "claude", "2.1.330"} {
			procs := map[int]portscan.Proc{
				wrapper: portscan.NewProc(0, "", "bwrap"),
				agent:   portscan.NewProc(wrapper, "", cmd),
				server:  portscan.NewProc(agent, "", "node"),
			}
			found, err := portscan.ScanListeners(context.Background(), procs, map[string][]int{"pane": {wrapper}}, nil, portscan.DefaultOSListeners)
			if err != nil || slices.ContainsFunc(found["pane"], func(l portscan.Listener) bool { return l.Port() == port }) != child {
				t.Errorf("%s child=%t: listeners = %v, %v", cmd, child, found, err)
			}
		}
	}
}

// A scan that keeps failing logs once, and once more when scans work again (#541: a line every 4 seconds).
func TestScanPortsLogsAFailureOnce(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("on Linux the scan reads /proc and has no command to fail")
	}
	var logs strings.Builder
	h := &procHost{bareHost: bareHost{kind: host.Herdr}, pids: []int{1 << 30, os.Getpid()}}
	n := &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}}, nil),
		logger: log.New(&logs, "", 0)}
	ctx := context.Background()
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir()) // no ps, no lsof
	for range 3 {
		n.scanPorts(ctx, false)
	}
	if got := strings.Count(logs.String(), "\n"); got != 1 {
		t.Fatalf("3 failed scans logged %d lines:\n%s", got, logs.String())
	}
	t.Setenv("PATH", path)
	n.scanPorts(ctx, false)
	n.scanPorts(ctx, false)
	if lines := strings.Split(strings.TrimSpace(logs.String()), "\n"); len(lines) != 2 || lines[1] != "ports: scanning again" {
		t.Fatalf("after recovering:\n%s", logs.String())
	}
}

// On macOS a kicked scan lists the sockets only while a process the agents own is new (#21939).
func TestListenerCacheListsOnSweepsAndNewProcesses(t *testing.T) {
	procs := map[int]portscan.Proc{
		10: portscan.NewProc(1, "ttys001", "zsh"),
		11: portscan.NewProc(10, "ttys001", "node"),
	}
	pids := func() []int { return slices.Sorted(maps.Keys(procs)) }
	var listed int
	open := []portscan.Listener{portscan.NewListener(11, 5173, "::1", "node")}
	list := func(pids []int) ([]portscan.Listener, error) {
		listed++
		var out []portscan.Listener
		for _, l := range open {
			if slices.Contains(pids, l.PID()) {
				out = append(out, l)
			}
		}
		return out, nil
	}
	var c listenerCache
	t0 := time.Unix(1_800_000_000, 0)
	step := func(name string, at time.Duration, kicked bool, wantListed int, wantPorts ...int) {
		t.Helper()
		ls, err := c.listeners(pids(), procs, kicked, t0.Add(at), list)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var ports []int
		for _, l := range ls {
			ports = append(ports, l.Port())
		}
		slices.Sort(ports)
		if listed != wantListed || !slices.Equal(ports, wantPorts) {
			t.Fatalf("%s: listed %d times, ports %v; want %d, %v", name, listed, ports, wantListed, wantPorts)
		}
	}
	s := time.Second
	step("first sweep", 0, false, 1, 5173)
	step("kick while the processes are new", 4*s, true, 2, 5173)
	step("kick, nothing new for portQuiet, the listing portSweep old", portscan.PortQuiet, true, 3, 5173)
	step("kick, nothing new", portscan.PortQuiet+4*s, true, 3, 5173)
	step("sweep", portscan.PortQuiet+5*s, false, 4, 5173)
	step("kick after the sweep", portscan.PortQuiet+9*s, true, 4, 5173)

	// A dev server starts: listed on the kicks after it appears, also once it listens a few seconds later.
	procs[12] = portscan.NewProc(10, "ttys001", "next-server")
	step("kick, a new process", 50*s, true, 5, 5173)
	open = append(open, portscan.NewListener(12, 3000, "127.0.0.1", "next-server"))
	step("kick, the new process listens", 54*s, true, 6, 3000, 5173)
	step("kick, quiet again", 50*s+portscan.PortQuiet, true, 7, 3000, 5173) // the listing is 26 s old
	step("kick, quiet, the listing new", 84*s, true, 7, 3000, 5173)

	// An old process opens a port: the kicks reuse the listing until it is portSweep old.
	open = append(open, portscan.NewListener(10, 8080, "0.0.0.0", "zsh"))
	step("kick, an old process listens", 88*s, true, 7, 3000, 5173)
	step("kick, the listing portSweep old", 80*s+portscan.PortSweep, true, 8, 3000, 5173, 8080)

	// A process that exits takes its listeners out of the reused listing without a new one.
	delete(procs, 12)
	step("kick, a process exited", 99*s, true, 8, 5173, 8080)

	// A pid seen again as another process is new.
	procs[11] = portscan.NewProc(10, "ttys001", "python3")
	step("kick, a reused pid", 103*s, true, 9, 5173, 8080)

	// A failed listing is not reused: the next kick lists again, though the good one before it is new.
	step("sweep", 140*s, false, 10, 5173, 8080)
	fail := errors.New("lsof: exit status 2")
	if _, err := c.listeners(pids(), procs, false, t0.Add(145*s), func([]int) ([]portscan.Listener, error) {
		return nil, fail
	}); err != fail {
		t.Fatalf("failed listing: %v", err)
	}
	step("kick after a failure", 146*s, true, 11, 5173, 8080)
}

func TestListenerCacheListsEveryPortSweepUnderKicks(t *testing.T) {
	procs := map[int]portscan.Proc{10: portscan.NewProc(1, "ttys001", "zsh")}
	var at []time.Duration
	var c listenerCache
	t0 := time.Unix(1_800_000_000, 0)
	end := 10 * time.Minute
	for now := time.Duration(0); now <= end; now += portscan.PortKickGap {
		if _, err := c.listeners([]int{10}, procs, now > 0, t0.Add(now), func([]int) ([]portscan.Listener, error) {
			at = append(at, now)
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i, next := range append(at[1:], end) {
		if gap := next - at[i]; gap >= portscan.PortSweep+portscan.PortKickGap {
			t.Fatalf("a listing at %v, the next at %v: %v apart", at[i], next, gap)
		}
	}
	if kicks := int(end/portscan.PortKickGap) + 1; len(at) > kicks/3 {
		t.Fatalf("listed %d times in %d kicked scans", len(at), kicks)
	}
}

// A forward that finds nothing listening asks for a scan that lists the sockets again.
func TestAForwardToAGonePortAsksForAListing(t *testing.T) {
	_, restore := portscan.SetDialerForTest(func(context.Context, int, string) (net.Conn, error) {
		return nil, errors.New("connection refused")
	})
	t.Cleanup(restore)
	n := &Node{}
	n.ports.kick = make(chan struct{}, 1)
	if !n.mayReuseListing(true) || n.mayReuseListing(false) {
		t.Fatal("only a kicked scan may reuse the listing")
	}
	_, err := n.portDial(context.Background(), json.RawMessage(`{"id":"st1","port":3000}`))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "port_gone" {
		t.Fatalf("port.dial = %v", err)
	}
	select {
	case <-n.ports.kick:
	default:
		t.Fatal("no scan asked for")
	}
	n.scanPorts(context.Background(), true) // no agents: it ends before listing anything
	if n.mayReuseListing(true) {
		t.Fatal("the scan after a gone port reused the listing")
	}
	if !n.mayReuseListing(true) {
		t.Fatal("the recheck outlived its scan")
	}
}

type procHost struct {
	bareHost
	pids []int
}

func (h *procHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) { return h.pids, nil }

func rawServer(t *testing.T, serve func(net.Conn)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); serve(c) }()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func portOf(t *testing.T, u string) int {
	t.Helper()
	i := strings.LastIndexByte(u, ':')
	p, err := strconv.Atoi(u[i+1:])
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Two panes, a server each: one scan asks each server once, and the next asks neither.
func TestProbePanesKeepsEveryPanesProbes(t *testing.T) {
	var hits [2]atomic.Int32
	var ports [2]int
	for i := range hits {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits[i].Add(1)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "<title>pane %d</title>", i)
		}))
		t.Cleanup(srv.Close)
		ports[i] = portOf(t, srv.URL)
	}
	n := &Node{}
	found := map[string][]portscan.Listener{
		"w1:p1": {portscan.NewListener(101, ports[0], "127.0.0.1", "")},
		"w1:p2": {portscan.NewListener(102, ports[1], "127.0.0.1", "")},
	}
	ctx := context.Background()
	for range 2 {
		got := n.probePanes(ctx, found)
		if len(got["w1:p1"]) != 1 || len(got["w1:p2"]) != 1 {
			t.Fatalf("ports = %+v", got)
		}
	}
	if a, b := hits[0].Load(), hits[1].Load(); a != 1 || b != 1 {
		t.Fatalf("two scans asked the servers %d and %d times, want once each", a, b)
	}

	// The second pane's server gone: its result goes, the first pane's stays.
	delete(found, "w1:p2")
	n.probePanes(ctx, found)
	n.ports.mu.Lock()
	_, kept := n.ports.probes["101:"+strconv.Itoa(ports[0])]
	_, stale := n.ports.probes["102:"+strconv.Itoa(ports[1])]
	n.ports.mu.Unlock()
	if !kept || stale {
		t.Fatalf("after the second pane went: first kept %v, second kept %v", kept, stale)
	}
	// No listener found anywhere: nothing is kept.
	n.probePanes(ctx, nil)
	n.ports.mu.Lock()
	left := len(n.ports.probes)
	n.ports.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d results kept with no listener left", left)
	}
	if hits[0].Load() != 1 {
		t.Fatalf("the first server was asked %d times", hits[0].Load())
	}
}

// countingProcHost reports pids as a pane's foreground processes and counts the asks.
type countingProcHost struct {
	bareHost
	mu    sync.Mutex
	pids  []int
	asked int
}

func (h *countingProcHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked++
	return h.pids, nil
}

func (h *countingProcHost) set(pids ...int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pids = pids
}

func (h *countingProcHost) asks() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.asked
}

// startProc runs name args until the test ends (or it is stopped); its pid.
func startProc(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

// A pane's foreground processes are asked for once while its first process stays the same (#5515).
func TestScanPortsAsksForAPanesProcessesOnce(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("ports are scanned on Linux and macOS")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<title>Kept</title>")
	}))
	defer srv.Close()
	port := portOf(t, srv.URL)
	lead := startProc(t, "sleep", "300") // the agent: not a shell, alive for the test
	h := &countingProcHost{bareHost: bareHost{kind: host.Herdr}}
	h.set(lead.Process.Pid, os.Getpid())
	n := &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}}, nil),
		logger: log.New(os.Stderr, "", 0)}
	ctx := context.Background()
	hasPort := func() bool {
		return slices.ContainsFunc(n.portsOf("w1:p1"), func(p proto.Port) bool { return p.Port == port })
	}
	for range 5 {
		n.scanPorts(ctx, false)
		if !hasPort() {
			t.Fatalf("port %d not found in %+v", port, n.portsOf("w1:p1"))
		}
	}
	if got := h.asks(); got != 1 {
		t.Fatalf("5 scans asked the host %d times, want 1", got)
	}

	// The agent exits (a new one starts in the pane): asked again, and then kept again.
	_ = lead.Process.Kill()
	_ = lead.Wait()
	next := startProc(t, "sleep", "300")
	h.set(next.Process.Pid, os.Getpid())
	n.scanPorts(ctx, false)
	n.scanPorts(ctx, false)
	if got := h.asks(); got != 2 {
		t.Fatalf("after the first process changed: %d asks, want 2", got)
	}
	if !hasPort() {
		t.Fatal("the server is no longer found after the new first process")
	}

	// A shell first is not kept: claude starting under it would be taken for one of the pane's servers.
	sh := startProc(t, "sh", "-c", "sleep 300; :")
	h.set(sh.Process.Pid, os.Getpid())
	n.ports.roots = nil
	n.scanPorts(ctx, false)
	n.scanPorts(ctx, false)
	if got := h.asks(); got != 4 {
		t.Fatalf("with a shell first: %d asks, want 4 (asked on every scan)", got)
	}

	// A pane no longer live is forgotten.
	seedLiveAgents(n, map[string]host.Agent{})
	n.scanPorts(ctx, false)
	if len(n.ports.roots) != 0 {
		t.Fatalf("roots kept for a gone pane: %+v", n.ports.roots)
	}
}

// A pane's other foreground processes are reused only while each is unchanged.
func TestScanPortsDropsAChangedCachedProcess(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("ports are scanned on Linux and macOS")
	}
	lead := startProc(t, "sleep", "300")
	other := startProc(t, "sleep", "300")
	h := &countingProcHost{bareHost: bareHost{kind: host.Herdr}}
	h.set(lead.Process.Pid, other.Process.Pid, os.Getpid())
	n := &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}}, nil),
		logger: log.New(os.Stderr, "", 0)}
	ctx := context.Background()
	n.scanPorts(ctx, false)
	if got := n.ports.roots["w1:p1"].PIDs(); len(got) != 3 {
		t.Fatalf("kept %v, want all 3 pids", got)
	}

	// The second exits: dropped.
	_ = other.Process.Kill()
	_ = other.Wait()
	n.scanPorts(ctx, false)
	if got, want := n.ports.roots["w1:p1"].PIDs(), []int{lead.Process.Pid, os.Getpid()}; !slices.Equal(got, want) {
		t.Fatalf("after the second exited: kept %v, want %v", got, want)
	}

	// The test process's pid stood for another process when it was cached (a reused pid): dropped.
	staleProcs := map[int]portscan.Proc{
		lead.Process.Pid: n.ports.procs[lead.Process.Pid],
		os.Getpid():      portscan.NewProc(n.ports.procs[os.Getpid()].PPID(), n.ports.procs[os.Getpid()].TTY(), "not-"+n.ports.procs[os.Getpid()].Cmd()),
	}
	n.ports.roots["w1:p1"] = portscan.NewPaneRoots([]int{lead.Process.Pid, os.Getpid()}, staleProcs)
	n.scanPorts(ctx, false)
	if got, want := n.ports.roots["w1:p1"].PIDs(), []int{lead.Process.Pid}; !slices.Equal(got, want) {
		t.Fatalf("after a reused pid: kept %v, want %v", got, want)
	}
	if got := h.asks(); got != 1 {
		t.Fatalf("the host was asked %d times, want 1 (the first process never changed)", got)
	}
}
