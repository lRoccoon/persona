package devices

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// An automatic update that failed for good is told to the owner (Options.NodeUpdateFailed, #24921): once per machine
// and target build, never for a Redeploy, and not for a queued update the hub's newer build replaced.

// toldRecorder collects what Options.NodeUpdateFailed was told, in order.
type toldRecorder struct {
	mu   sync.Mutex
	told [][4]string // machine, name, from, target
}

func recordTold(d *Devices) *toldRecorder {
	r := &toldRecorder{}
	d.opts.NodeUpdateFailed = func(machine, name, from, target string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.told = append(r.told, [4]string{machine, name, from, target})
	}
	return r
}

func (r *toldRecorder) list() [][4]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.told)
}

// The first automatic attempt fails (the machine cannot be reached over ssh): the owner is told which machine, from
// which build to which. A second failure of the same build (the second attempt after a success the machine no longer
// runs, #24544) tells nothing more, and neither does a hub restart.
func TestFailedAutomaticUpdateIsToldOncePerBuild(t *testing.T) {
	hubNodeBinary(t, "linux", "amd64", "hub-build") // before fakeSSH: building it needs the go tool on PATH
	calls := fakeSSH(t)
	d := newTestDevices(t)
	d.cfg.HubVersion = "hub-build"
	d.cfg.AutoUpdateNodes = true
	told := recordTold(d)
	n := &buildNode{info: proto.NodeInfo{Hostname: "laptop", OS: "linux", Arch: "amd64", Version: "old-build"}}
	cfg := MachineConfig{ID: "laptop", Name: "Laptop", Kind: "ssh", SSHHost: "laptop.invalid"}
	m := connectWithRecord(t, d, cfg, n, nodeDeployRecord{Target: "older-build", State: "succeeded", At: time.Now().UTC()})
	eventually(t, 5*time.Second, "the failure told", func() bool { return len(told.list()) > 0 })
	if got, want := told.list(), [][4]string{{"laptop", "Laptop", "old-build", "hub-build"}}; !slices.Equal(got, want) {
		t.Fatalf("told %q, want %q", got, want)
	}
	if record, _ := readDeployRecord(t, d, m); record.State != "failed" || !record.Auto || record.From != "old-build" || record.Resent {
		t.Fatalf("record of the first attempt: %+v", record)
	}
	if len(sshCalls(t, calls)) == 0 {
		t.Fatal("no attempt went out")
	}

	// A Redeploy brought it up since (the record says so); the machine is back on its old build and gets the second
	// attempt, which fails too.
	seedDeployRecord(t, d, m, nodeDeployRecord{Target: "hub-build", State: "succeeded", At: time.Now().UTC()})
	m.reconnect()
	eventually(t, 5*time.Second, "the second attempt kept", func() bool {
		record, _ := readDeployRecord(t, d, m)
		return record.State == "failed" && record.Resent
	})
	if got := told.list(); len(got) != 1 {
		t.Fatalf("the same build was told again: %q", got)
	}

	// After a hub restart (a new Machine on the same database) the build is still told; a new one is not yet.
	again := newMachine(d, cfg)
	if again.claimDeployNotice(context.Background(), "hub-build") {
		t.Fatal("a build already told was told again after a restart")
	}
	if !again.claimDeployNotice(context.Background(), "next-build") {
		t.Fatal("a new build's failure must be told")
	}
	if again.claimDeployNotice(context.Background(), "next-build") {
		t.Fatal("a new build's failure was told twice")
	}
}

// A Redeploy that fails is shown on the card to whoever pressed it, and nobody is pushed.
func TestFailedRedeployIsNotTold(t *testing.T) {
	hubNodeBinary(t, "linux", "amd64", "hub-build")
	fakeSSH(t)
	d := newTestDevices(t)
	d.cfg.HubVersion = "hub-build"
	told := recordTold(d)
	n := &buildNode{info: proto.NodeInfo{Hostname: "laptop", OS: "linux", Arch: "amd64", Version: "old-build"}}
	m := connectWithRecord(t, d, MachineConfig{ID: "laptop", Name: "laptop", Kind: "ssh", SSHHost: "laptop.invalid"}, n,
		nodeDeployRecord{Target: "older-build", State: "succeeded", At: time.Now().UTC()})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.Redeploy(ctx, "laptop"); err == nil {
		t.Fatal("a Redeploy to an unreachable machine succeeded")
	}
	if record, _ := readDeployRecord(t, d, m); record.State != "failed" || record.Auto || record.From != "old-build" {
		t.Fatalf("record of the Redeploy: %+v", record)
	}
	if got := told.list(); len(got) != 0 {
		t.Fatalf("a failed Redeploy was pushed: %q", got)
	}
}

// A queued automatic update over the update protocol that the node rolled back while the hub was down is told with
// the build the record says the machine had.
func TestQueuedAutomaticUpdateRolledBackIsTold(t *testing.T) {
	hubNodeBinary(t, "linux", "amd64", "hub-build")
	fakeSSH(t)
	d := newTestDevices(t)
	d.cfg.HubVersion = "hub-build"
	d.cfg.AutoUpdateNodes = true
	told := recordTold(d)
	n := &buildNode{info: proto.NodeInfo{Hostname: "mac", OS: "linux", Arch: "amd64", Version: "old-build", NodeUpdate: true}}
	m := connectWithRecord(t, d, MachineConfig{ID: "mac", Name: "mac", Kind: "ssh", SSHHost: "mac.invalid"}, n,
		nodeDeployRecord{Target: "hub-build", State: "queued", Phase: "restarting", Auto: true, From: "old-build", At: time.Now().UTC()})
	eventually(t, 5*time.Second, "the rollback told", func() bool { return len(told.list()) > 0 })
	if got, want := told.list(), [][4]string{{"mac", "mac", "old-build", "hub-build"}}; !slices.Equal(got, want) {
		t.Fatalf("told %q, want %q", got, want)
	}
	if record, _ := readDeployRecord(t, d, m); record.State != "failed" {
		t.Fatalf("record: %+v", record)
	}
	if got := n.updateCalls(); got != 0 {
		t.Fatalf("a build that just rolled back was sent again: %d updates", got)
	}
}

// Outcomes that are not an automatic update failing tell nothing: a Redeploy's, a success, one cut short by the
// manager stopping, and a queued target the hub's newer build left behind.
func TestOnlyFailedAutomaticOutcomesAreTold(t *testing.T) {
	d := newTestDevices(t)
	told := recordTold(d)
	m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh"})
	live := context.Background()
	stopped, cancel := context.WithCancel(live)
	cancel()
	m.tellAutoUpdateFailed(live, nodeDeployRecord{Target: "b1", State: "failed", From: "b0"})
	m.tellAutoUpdateFailed(live, nodeDeployRecord{Target: "b1", State: "succeeded", Auto: true, From: "b0"})
	m.tellAutoUpdateFailed(stopped, nodeDeployRecord{Target: "b1", State: "failed", Auto: true, From: "b0"})
	m.tellAutoUpdateFailed(live, nodeDeployRecord{State: "failed", Auto: true, From: "b0"})
	if got := told.list(); len(got) != 0 {
		t.Fatalf("told %q", got)
	}
	if !hubMovedOn(i18n.Err("devices-deploy.hub_changed")) || hubMovedOn(i18n.Err("devices-deploy.rolled_back")) || hubMovedOn(errors.New("x")) {
		t.Fatal("hubMovedOn must name only devices-deploy.hub_changed")
	}
	m.tellAutoUpdateFailed(live, nodeDeployRecord{Target: "b1", State: "failed", Auto: true, From: "b0"})
	if got, want := told.list(), [][4]string{{"box", "box", "b0", "b1"}}; !slices.Equal(got, want) {
		t.Fatalf("told %q, want %q", got, want)
	}
}
