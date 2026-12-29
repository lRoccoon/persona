package node

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/machineops/local/portscan"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// The helper process of TestScanPortsKickedReusesTheListingOnMac: an HTTP server that prints its port and serves until
// its stdin closes.
func TestPortsHelperServer(t *testing.T) {
	if os.Getenv("PERSONA_TEST_PORTS_HELPER") == "" {
		t.Skip("the helper of TestScanPortsKickedReusesTheListingOnMac")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		exitNodeTest(2)
	}
	go func() {
		_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "<title>dev</title>")
		}))
	}()
	fmt.Println(ln.Addr().(*net.TCPAddr).Port)
	_, _ = io.Copy(io.Discard, os.Stdin)
	exitNodeTest(0)
}

// A kicked scan on macOS does not run lsof while the agents' processes are old and the listing is new, still finds
// their server, and runs it again once the listing is portSweep old. The server is a helper process in a session of
// its own: with no terminal, processes starting on the test's terminal (other packages' tests) are not the pane's and
// cannot make the kicked scan list.
func TestScanPortsKickedReusesTheListingOnMac(t *testing.T) {
	helper := exec.Command(os.Args[0], "-test.run=^TestPortsHelperServer$", "-test.count=1")
	helper.Env = append(os.Environ(), "PERSONA_TEST_PORTS_HELPER=1")
	helper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdin, err := helper.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = helper.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("helper: %v", err)
	}
	port, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("helper printed %q", line)
	}

	var logs strings.Builder
	h := &procHost{bareHost: bareHost{kind: host.Herdr}, pids: []int{1 << 30, helper.Process.Pid}}
	n := &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}}, nil),
		logger: log.New(&logs, "", 0)}
	ctx := context.Background()
	found := func() bool {
		return slices.ContainsFunc(n.portsOf("w1:p1"), func(p proto.Port) bool { return p.Port == port })
	}
	n.scanPorts(ctx, false)
	if !found() {
		t.Fatalf("the sweep did not find port %d: %+v\n%s", port, n.portsOf("w1:p1"), logs.String())
	}
	path := os.Getenv("PATH")
	n.ports.lsof.fresh = n.ports.lsof.fresh.Add(-portscan.PortQuiet) // nothing new for portQuiet
	t.Setenv("PATH", t.TempDir())                                    // no lsof: a scan that runs it fails and logs
	n.scanPorts(ctx, true)
	if logs.Len() != 0 || !found() {
		t.Fatalf("the kicked scan ran lsof or lost the port:\n%s%+v", logs.String(), n.portsOf("w1:p1"))
	}
	n.ports.lsof.listed = n.ports.lsof.listed.Add(-portscan.PortSweep) // the listing is portSweep old
	n.scanPorts(ctx, true)
	if !strings.Contains(logs.String(), "lsof") {
		t.Fatalf("the kicked scan with an old listing did not run lsof:\n%s", logs.String())
	}

	// A new listing again, then a recheck (a forward found its port gone): the next kicked scan runs lsof.
	t.Setenv("PATH", path)
	n.scanPorts(ctx, false)
	if !found() {
		t.Fatalf("the sweep after recovering did not find port %d:\n%s", port, logs.String())
	}
	n.ports.lsof.fresh = n.ports.lsof.fresh.Add(-portscan.PortQuiet)
	logs.Reset()
	t.Setenv("PATH", t.TempDir())
	n.recheckPorts()
	n.scanPorts(ctx, true)
	if !strings.Contains(logs.String(), "lsof") {
		t.Fatalf("the kicked scan after a recheck did not run lsof:\n%s", logs.String())
	}
}
