// Package program owns the extension programs a computer runs for the Hub: their packages and uploads,
// identity slots, running processes, leases and Hub call relay. The Hub sends packages
// (plugin.node.put.*), starts and stops them (…start/…sync), renews leases (…renew) and relays calls
// (…call); events return as plugin.node.event. Programs belong to this process, not one connection,
// so a reconnecting Hub finds them running and a lease-lost one is stopped. Secrets reach a program
// only in initialize.
//
// They live in <persona dir>/node-plugins, never <persona dir>/plugins: on the hub machine the node
// shares the persona dir with the hub whose plugins/ holds installed plugins (#1933). Packages left by
// an older node are not moved or removed; the hub sends them again.
//
//persona:layer application
package program

import (
	"context"
	"encoding/json"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// DirName is where this node keeps plugins' programs, in the persona dir.
	DirName = "node-plugins"
	// ownMark is in each plugin's directory the node made (<dir>/<id>/): sync removes only those (#1933).
	ownMark = ".persona-node"

	// StateMissing is the state of a start with no package of that version here.
	StateMissing = "missing"
	// StateLeaseExpired reports a run the hub did not renew in time.
	StateLeaseExpired = "lease_expired"
	// CodeNotRunning is the code of a call to a program that is not running here.
	CodeNotRunning = "not_running"

	uploadTTL = 10 * time.Minute
)

// Builtins are the in-process programs a taken-over slot falls back to and the node's macOS privacy
// attribution. The node root owns both; the host only calls them for a running built-in slot and while
// building a program's environment.
type Builtins interface {
	// Call answers a built-in program method with its JSON answer, using the connection's LCU caller.
	Call(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error)
	// Privacy returns the macOS attribution the node process itself runs under; empty off darwin/unknown.
	Privacy() (via, program string)
}

// Streams is the node connection's stream multiplexer, as used by HTTP plugin relay. A typed nil
// implementation must be converted to a nil interface before reaching the host.
type Streams interface {
	Open(id string) error
	Start(id string, c io.ReadWriteCloser)
}

// hosts are this process's plugin programs, one host per node data directory (tests run several nodes).
var hosts = struct {
	sync.Mutex
	byDir map[string]*Host
}{byDir: map[string]*Host{}}

// Acquire returns the host for dir, creating it and its lease sweep on the first real program
// request. A non-nil peer binds this connection's event notify, hub caller and built-in operations in
// one lock hold; a nil peer never replaces an existing binding.
func Acquire(dir string, logf func(string, ...any), peer *rpc.Peer, b Builtins) *Host {
	hosts.Lock()
	defer hosts.Unlock()
	h := hosts.byDir[dir]
	if h == nil {
		h = &Host{
			dir:      filepath.Join(dir, DirName),
			logf:     logf,
			now:      time.Now,
			running:  map[string]*run{},
			uploads:  map[string]*upload{},
			builtins: b,
		}
		hosts.byDir[dir] = h
		go h.watchLeases()
	}
	if peer != nil { // the hub's latest connection is where the programs' events go
		h.mu.Lock()
		h.notify = func(event string, params any) { _ = peer.Notify(event, params) }
		h.hubCaller = peer.Call
		h.builtins = b
		h.mu.Unlock()
	}
	return h
}

// Lookup returns dir's host without creating one. The legacy direct connector.* dispatch uses it for
// the imessage hand-off (#16271); a node with no plugin.node.* host keeps the built-in reader only.
func Lookup(dir string) *Host {
	hosts.Lock()
	defer hosts.Unlock()
	return hosts.byDir[dir]
}

type Host struct {
	dir  string // <persona dir>/node-plugins: <id>/<version>/ the packages, <id>/data/ the programs' own, <id>/.persona-node
	logf func(string, ...any)
	now  func() time.Time

	lifecycle      sync.Mutex // serializes identity, package replacement, start and destructive sync
	identities     map[string]proto.PluginNodeIdentity
	identityLoaded bool
	mu             sync.Mutex
	running        map[string]*run
	uploads        map[string]*upload
	notify         func(event string, params any)
	hubCaller      func(ctx context.Context, method string, params, out any) error
	builtins       Builtins // the latest connection's built-in operations and privacy attribution
}

type run struct {
	spec       proto.PluginNodeStart
	sum        string // of spec, Init included: the same start again changes nothing
	proc       *host.Proc
	leaseUntil time.Time
	expired    bool
	stopOnce   sync.Once
}

type upload struct {
	prog   proto.PluginNodeProgram
	size   int64
	file   *os.File
	sum    hash.Hash
	offset int64
	at     time.Time
}

// hubPluginNames are the hub's own in its plugins directory: never a node's, whatever is in them (#1933).
var hubPluginNames = []string{"installed", "data", "staging", "markets", "node-packages"}

// Owns says whether root/id's directory is one this node made (not the hub's, nor anything else that
// is there). root is the node's node-plugins directory (the doctor already joined DirName).
func Owns(root, id string) bool {
	if slices.Contains(hubPluginNames, id) {
		return false
	}
	base, err := os.Lstat(filepath.Join(root, id))
	if err != nil || !base.IsDir() {
		return false
	}
	st, err := os.Lstat(filepath.Join(root, id, ownMark))
	return err == nil && st.Mode().IsRegular()
}

// reservedIDs lists the built-in program slots in announcement order.
var reservedIDs = []string{"cua", "ego", "imessage", "iphone"}

var handoffIDs = map[string]bool{imessagewire.ID: true}

// Reserved reports whether id is one of the in-process built-in slots.
func Reserved(id string) bool { return slices.Contains(reservedIDs, id) }

// CanHandoff reports whether an installed package of id may take that built-in slot over while running.
func CanHandoff(id string) bool { return handoffIDs[id] }

// IDs returns a copy of the reserved built-in ids in announcement order.
func IDs() []string { return slices.Clone(reservedIDs) }
