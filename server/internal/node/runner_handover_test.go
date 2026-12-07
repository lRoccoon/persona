//go:build !windows

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// resetRunnerHandover leaves this process's handover state as a freshly started node has it, now and after the test.
func resetRunnerHandover(t *testing.T) {
	t.Helper()
	reset := func() {
		stopRunnerExit() // a hot exit's state machine of this test process ends with the test
		runnerHandover.Lock()
		runnerHandover.dataDir, runnerHandover.armed, runnerHandover.armedID, runnerHandover.frozen = "", false, "", false
		runnerHandover.tx, runnerHandover.pending, runnerHandover.adopting, runnerHandover.report = nil, nil, false, nil
		runnerHandover.Unlock()
		runnerRecords.Lock()
		clear(runnerRecords.written)
		runnerRecords.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

// residentFixture is a cliTestBash node made resident: a keeper, the shared data directory and a working updater, as
// one `node --attach` process of the same machine has.
func residentFixture(t *testing.T, dataDir, version string) *cliFixture {
	t.Helper()
	f := cliTestBash(t)
	f.n.dir = dataDir
	f.n.keeper = newAssistantKeeper()
	f.n.Version = version
	exe := filepath.Join(t.TempDir(), "persona-node")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.n.updater = nodeupdate.NewForTest(version, exe, func(string) {}, nodeupdate.Options{Supervised: true})
	return f
}

// exitHot is the end of a node process on a hot update: its connection hands the conversations to the keeper, the
// worker arms the handover, and the keeper's stopAll hands the runners to the next image.
func exitHot(t *testing.T, f *cliFixture, updateID string) {
	t.Helper()
	f.n.mu.Lock()
	stop := f.n.keeper.keep(f.n, f.n.procs)
	f.n.procs = map[string]*assistantProc{}
	f.n.mu.Unlock()
	if len(stop) > 0 {
		t.Fatalf("keeper refused %d conversations", len(stop))
	}
	ArmRunnerHandover(updateID)
	f.n.keeper.stopAll()
}

func deltaHellos(f *cliFixture) int {
	f.fh.mu.Lock()
	defer f.fh.mu.Unlock()
	return strings.Count(strings.Join(f.fh.deltas, "\n"), "hello")
}

// The whole hot update, with a real runner process: node A runs a conversation in a runner, commits an update and
// exits hot through the handover state machine, which writes generation 1; the runner keeps running and its CLI
// answers a turn while no node reads it. Node B (the new image, same data directory, nothing shared in memory but this
// package's globals reset as a new process has them) resumes generation 1: the gate socket answers again at the same
// path, the turn answered in the gap is replayed from the applied sequence, a new turn goes through B, confirmation is
// refused until the takeover and the counts match. Then B dies without handing over (the watchdog's rollback) and the
// restored image C takes the runner back from B's periodic record (importLegacyRunnerRecords, generation 2).
func TestRunnerHandoverAcrossNodeProcesses(t *testing.T) {
	resetRunnerHandover(t)
	dir, err := os.MkdirTemp("", "nho-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	a := residentFixture(t, dir, "v1")
	writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeCLI, 0700)
	cliDir := a.dir // the CLI keeps the environment it started with
	id := newUUID()
	p, err := a.n.spawnClaude(id, t.TempDir(), "claude", false, false, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	if p.runner == nil {
		t.Fatal("not runner-hosted")
	}
	a.n.mu.Lock()
	a.n.procs[id] = p
	a.n.mu.Unlock()
	if err := p.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.stdin.Write([]byte("{\"type\":\"user\"}\n")); err != nil {
		t.Fatal(err)
	}
	cliWait(t, "first turn answered on A", func() bool { return deltaHellos(a) >= 1 })
	info := a.n.info(ctx)
	if !slices.Contains(info.Capabilities, nodeproto.SessionHost) {
		t.Fatalf("capabilities with the unconditional session host: %v", info.Capabilities)
	}
	if slices.Contains(info.Capabilities, nodeproto.NodeRunner) || slices.Contains(info.Capabilities, nodeproto.NodeHotUpdate) {
		t.Fatalf("the current node must not announce the legacy runner/hot-update names: %v", info.Capabilities)
	}
	if info.Handover != nil {
		t.Fatalf("a handover reported before any: %+v", info.Handover)
	}
	if len(info.Runners) != 1 || info.Runners[0].Session != id || info.Runners[0].Protocol != 1 || info.Runners[0].Since.IsZero() {
		t.Fatalf("runner inventory %+v", info.Runners)
	}
	if info.RunnersBefore != nil || info.RunnersReattached != nil {
		t.Fatal("counts reported without a handover")
	}
	// A busy runner-hosted conversation is still counted as busy activity, but nothing blocks the hot restart:
	// the exit handover carries it mid-turn.
	p.mu.Lock()
	p.busy = true
	p.mu.Unlock()
	if !AssistantsBusy() {
		t.Fatal("a busy conversation must still be reported by the read-only busy inventory")
	}
	runnerHandover.Lock()
	runnerHandover.dataDir = dir
	runnerHandover.Unlock()
	if err := recordHotCommit(dir, "u1", "v2", "v1"); err != nil {
		t.Fatal(err)
	}
	recordRunnersOnce(a.n.keeper)
	meta := p.runner.meta
	gatePath, _ := noderunner.GatePath(dir, id)

	exitHot(t, a, "u1")
	if !p.runner.handedOff.Load() {
		t.Fatal("runner not handed over")
	}
	if !(osproc.ProcIdentity{Start: meta.StartTime}).StillIs(meta.PID) || !(osproc.ProcIdentity{Start: meta.ChildStartTime}).StillIs(meta.ChildPID) {
		t.Fatal("the hot exit stopped the runner or its CLI")
	}
	var rec runnerRecord
	b, err := os.ReadFile(runnerRecordPath(dir, id))
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if err != nil || rec.RunnerPID != meta.PID || rec.LastSeq == 0 || !rec.Busy || !rec.Gate {
		t.Fatalf("handover record %+v (%v)", rec, err)
	}
	if fi, err := os.Stat(runnerRecordPath(dir, id)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("record mode %v %v", fi, err)
	}
	tx, err := readRunnerTx(dir)
	if err != nil || tx.ID != "u1" || !tx.Exited || tx.Outcomes[id] != "handed_over" || !slices.Equal(tx.Runners, []string{id}) {
		t.Fatalf("transaction %+v (%v)", tx, err)
	}
	if _, owned := ownedRunners.Load(id); owned {
		t.Fatal("the exited image still owns the runner")
	}
	store := handover.NewStore(runnerHandoverStoreDir(dir))
	snap, err := store.Current()
	if err != nil || snap.Generation != 1 || snap.Update != "u1" || len(snap.Entries) != 1 {
		t.Fatalf("generation written at the exit %+v (%v)", snap, err)
	}
	if e := snap.Entries[0]; string(e.Conv) != id || e.Runtime != runnerRuntimeClaude || e.HostPID != meta.PID || e.ChildPID != meta.ChildPID ||
		e.OutSeq != rec.LastSeq || e.InSeq == 0 || e.InSeq != runnerInputs.Written(e.Conv) || len(e.AdapterBlob) == 0 {
		t.Fatalf("snapshot entry %+v, record %+v", e, rec)
	}
	if committed, _ := store.Committed(); committed != 0 {
		t.Fatalf("generation committed before a node took it over: %d", committed)
	}

	// Nobody reads the runner: a turn answered now lands in its journal only.
	gap, err := noderunner.Dial(ctx, meta, rec.LastSeq)
	if err != nil {
		t.Fatal(err)
	}
	if err := gap.Send(runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("{\"type\":\"user\"}\n")}); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 10*time.Second, "turn answered in the gap", func() bool {
		return strings.Count(fileText(t, filepath.Join(cliDir, "stdin.jsonl")), `"type":"user"`) >= 2
	})
	time.Sleep(200 * time.Millisecond) // sleep-ok: bounded wait for the gap turn answer to flush into the journal before close and adoption
	gap.Close()

	// The new image starts: B.
	runnerHandover.Lock()
	runnerHandover.dataDir = ""
	runnerHandover.Unlock()
	bf := residentFixture(t, dir, "v2")
	var startLog strings.Builder
	adoptOrReclaimRunnersIn(ctx, dir, "v2", func(f string, a ...any) { startLog.WriteString(fmt.Sprintf(f, a...) + "\n") })
	if !(osproc.ProcIdentity{Start: meta.StartTime}).StillIs(meta.PID) {
		t.Fatalf("startup reclaimed a runner it should adopt: %s", startLog.String())
	}
	if err := runnerHandoverConfirmable("v2"); !errors.Is(err, errRunnerHandoverIncomplete) {
		t.Fatalf("confirmable before the takeover: %v", err)
	}
	if _, err := bf.n.handleUpdate(ctx, "node.update.confirm", json.RawMessage(`{"version":"v2"}`)); !errors.Is(err, errRunnerHandoverIncomplete) {
		t.Fatalf("node.update.confirm before the takeover: %v", err)
	}
	bf.n.installRunnerAdoptions()
	adopted := bf.n.keeper.adopt(bf.n)
	bf.n.resumeAssistants(adopted)
	if len(adopted) != 1 || adopted[0].id != id {
		t.Fatalf("adopted %v", adopted)
	}
	q := adopted[0]
	cliWait(t, "the gap turn replayed to B", func() bool { return deltaHellos(bf) >= 1 })
	if c, err := net.Dial("unix", gatePath); err != nil {
		t.Fatalf("gate socket not served again at %s: %v", gatePath, err)
	} else {
		c.Close()
	}
	if r := bf.n.handoverReport(); r == nil || !r.Committed() || r.Generation != 1 || r.Before != 1 || r.Reattached != 1 || r.DigestBefore != snap.Digest {
		t.Fatalf("B's handover report %+v", r)
	}
	if committed, _ := store.Committed(); committed != 1 {
		t.Fatalf("generation 1 not committed by B: %d", committed)
	}
	binfo := bf.n.info(ctx)
	if binfo.RunnersBefore == nil || binfo.RunnersReattached == nil || *binfo.RunnersBefore != 1 || *binfo.RunnersReattached != 1 {
		t.Fatalf("counts %v %v", binfo.RunnersBefore, binfo.RunnersReattached)
	}
	if binfo.Instance == nil || len(binfo.Runners) != 1 {
		t.Fatalf("B inventory %+v", binfo.Runners)
	}
	// node.info.handover is what the hub verifies for session_host_v1 (devices/deploy_rpc.go): the update it took
	// over, the generation and the digests of both sides.
	if h := binfo.Handover; !slices.Contains(binfo.Capabilities, nodeproto.SessionHost) || h == nil || !h.Committed() ||
		h.Update != "u1" || h.Generation != 1 || h.Before != 1 || h.Reattached != 1 || h.DigestBefore != snap.Digest || h.DigestAfter != h.DigestBefore {
		t.Fatalf("B's node.info.handover %+v (capabilities %v)", h, binfo.Capabilities)
	}
	// A new turn goes through B to the same CLI, numbered after the inputs A wrote.
	if _, err := q.stdin.Write([]byte("{\"type\":\"user\"}\n")); err != nil {
		t.Fatal(err)
	}
	if got := runnerInputs.Written(sessionhost.ConvID(id)); got <= snap.Entries[0].InSeq {
		t.Fatalf("B's input numbered %d, not after the %d A handed over", got, snap.Entries[0].InSeq)
	}
	waitWithin(t, 10*time.Second, "turn through B", func() bool {
		return strings.Count(fileText(t, filepath.Join(cliDir, "stdin.jsonl")), `"type":"user"`) >= 3
	})
	cliWait(t, "B's own turn answered", func() bool { return deltaHellos(bf) >= 2 })
	if _, err := bf.n.handleUpdate(ctx, "node.update.confirm", json.RawMessage(`{"version":"v2"}`)); err != nil {
		t.Fatalf("node.update.confirm after the takeover: %v", err)
	}
	if _, err := os.Stat(runnerTxPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("confirmed transaction kept")
	}

	// B dies without handing over: only its periodic record says how far it got.
	recordRunnersOnce(bf.n.keeper)
	b, _ = os.ReadFile(runnerRecordPath(dir, id))
	var brec runnerRecord
	if json.Unmarshal(b, &brec) != nil || brec.LastSeq <= rec.LastSeq {
		t.Fatalf("B's record did not advance: %d after %d", brec.LastSeq, rec.LastSeq)
	}
	killNodeOf(bf, q)

	// The rolled-back image C (another version: no transaction for it) takes it over again.
	cf := residentFixture(t, dir, "v1")
	adoptOrReclaimRunnersIn(ctx, dir, "v1", func(string, ...any) {})
	cf.n.installRunnerAdoptions()
	again := cf.n.keeper.adopt(cf.n)
	if len(again) != 1 {
		t.Fatal("the rolled-back image did not take the runner over")
	}
	if err := runnerHandoverConfirmable("v1"); err != nil {
		t.Fatalf("no transaction for the restored version, yet: %v", err)
	}
	if r := cf.n.handoverReport(); r == nil || r.Outcome != sessionhost.OutcomeRolledBack || r.Generation != 2 || r.Before != 1 || r.Reattached != 1 {
		t.Fatalf("C's take back report %+v", r)
	}
	r := again[0]
	time.Sleep(300 * time.Millisecond) // sleep-ok: settle the rolled-back image's replay stream before asserting no prior answers replay
	if got := deltaHellos(cf); got != 0 {
		t.Fatalf("C replayed what B had applied: %d answers", got)
	}
	if _, err := r.stdin.Write([]byte("{\"type\":\"user\"}\n")); err != nil {
		t.Fatal(err)
	}
	cliWait(t, "turn through the rolled-back image", func() bool { return deltaHellos(cf) >= 1 })
	r.stop()
	select {
	case <-r.exited:
	case <-ctx.Done():
		t.Fatal("adopted conversation did not stop")
	}
	waitWithin(t, 15*time.Second, "runner gone and its names removed", func() bool {
		_, err := os.Stat(runnerRecordPath(dir, id))
		return errors.Is(err, os.ErrNotExist) && !(osproc.ProcIdentity{Start: meta.StartTime}).StillIs(meta.PID)
	})
}

// killNodeOf ends f's node process as SIGKILL would, for the runner of q: nothing is stopped or written, the control
// connection just goes, and nothing of that process owns the conversation any more.
func killNodeOf(f *cliFixture, q *assistantProc) {
	q.runner.handedOff.Store(true)
	_ = q.runner.client.Close()
	<-q.runner.done
	q.runner.streams.halt()
	liveAssistants.Delete(q)
	f.n.mu.Lock()
	delete(f.n.procs, q.id)
	f.n.mu.Unlock()
	runnerRecords.Lock()
	clear(runnerRecords.written)
	runnerRecords.Unlock()
}

// A conversation the old image counted but cut, or that it handed over and the new one failed to take over, keeps
// the update unconfirmed; one that finished before the exit is accounted for.
func TestRunnerHandoverConfirmGate(t *testing.T) {
	resetRunnerHandover(t)
	set := func(tx *runnerTx, adopting bool) {
		runnerHandover.Lock()
		runnerHandover.tx, runnerHandover.adopting = tx, adopting
		runnerHandover.Unlock()
	}
	for _, c := range []struct {
		name     string
		tx       *runnerTx
		adopting bool
		ok       bool
	}{
		{"empty inventory", &runnerTx{Target: "v2", Exited: true, done: true}, false, true},
		{"all taken over", &runnerTx{Target: "v2", Runners: []string{"a", "b"}, Outcomes: map[string]string{"a": "handed_over", "b": "finished"}, Exited: true, adopted: map[string]bool{"a": true}, done: true}, false, true},
		{"one not taken over", &runnerTx{Target: "v2", Runners: []string{"a"}, Outcomes: map[string]string{"a": "handed_over"}, Exited: true, adopted: map[string]bool{}, done: true}, false, false},
		{"one cut", &runnerTx{Target: "v2", Runners: []string{"a"}, Outcomes: map[string]string{"a": "stopped"}, Exited: true, done: true}, false, false},
		{"takeover pending", &runnerTx{Target: "v2", Exited: true}, true, false},
		{"old image never said", &runnerTx{Target: "v2", Runners: []string{"a"}, done: true}, false, false},
		{"another version", &runnerTx{Target: "v3", Runners: []string{"a"}}, false, true},
	} {
		set(c.tx, c.adopting)
		err := runnerHandoverConfirmable("v2")
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	b, r := (&runnerTx{Runners: []string{"a", "b", "c"}, Outcomes: map[string]string{"a": "handed_over", "b": "finished", "c": "stopped"}, adopted: map[string]bool{"a": true}}).counts()
	if b != 3 || r != 2 {
		t.Fatalf("counts %d %d", b, r)
	}
}

// A generation whose session is gone without exit evidence: the update's target refuses to resume it, leaves it for
// the image the watchdog restores and refuses confirmation, with the loss in its report; the restored image takes it
// back as far as it can (the lost session released, the rest written again and taken back) and closes it.
func TestRunnerHandoverResumeFailureLeavesGeneration(t *testing.T) {
	resetRunnerHandover(t)
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ghost := sessionhost.ConvID(newUUID())
	store := handover.NewStore(runnerHandoverStoreDir(dir))
	if _, err := store.Write(sessionhost.Snapshot{Update: "u1", Generation: 1, FromInstance: "v1", CreatedAt: time.Now(), Entries: []sessionhost.Hosted{{
		Conv: ghost, Runtime: runnerRuntimeClaude, HostImpl: sessionhost.ImplNodeRunner, HostPID: 1 << 22, HostStart: "gone",
		ChildPID: 1<<22 + 1, ChildStart: "gone", OutSeq: 3, InSeq: 2, Phase: sessionhost.PhaseRunning,
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := writeRunnerTx(dir, &runnerTx{ID: "u1", Target: "v2", From: "v1", Runners: []string{string(ghost)}, Outcomes: map[string]string{string(ghost): "handed_over"}, Exited: true}); err != nil {
		t.Fatal(err)
	}

	b := residentFixture(t, dir, "v2")
	adoptOrReclaimRunnersIn(ctx, dir, "v2", func(string, ...any) {})
	b.n.installRunnerAdoptions()
	r := b.n.handoverReport()
	if r == nil || r.Committed() || r.FailedStage != sessionhost.StageVerify || !slices.Equal(r.Missing, []sessionhost.ConvID{ghost}) || r.Before != 1 || r.Reattached != 0 {
		t.Fatalf("report of a failed resume %+v", r)
	}
	if current, _ := store.CurrentGeneration(); current != 1 {
		t.Fatalf("current generation %d", current)
	}
	if committed, _ := store.Committed(); committed != 0 {
		t.Fatalf("a failed resume committed generation %d", committed)
	}
	if err := runnerHandoverConfirmable("v2"); !errors.Is(err, errRunnerHandoverIncomplete) {
		t.Fatalf("confirmable after a failed resume: %v", err)
	}

	c := residentFixture(t, dir, "v1")
	adoptOrReclaimRunnersIn(ctx, dir, "v1", func(string, ...any) {})
	if _, err := os.Stat(runnerTxPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the restored image kept the update's transaction")
	}
	c.n.installRunnerAdoptions()
	r = c.n.handoverReport()
	if r == nil || r.Outcome != sessionhost.OutcomeRolledBack || r.Before != 1 || !slices.Equal(r.Missing, []sessionhost.ConvID{ghost}) || r.Cause == "" {
		t.Fatalf("report of the take back %+v", r)
	}
	if committed, _ := store.Committed(); committed != 1 {
		t.Fatalf("the take back left generation 1 open: committed %d", committed)
	}
	if got := c.n.keeper.adopt(c.n); len(got) != 0 {
		t.Fatalf("took over %d sessions of nothing", len(got))
	}
}

// The applied cursor never passes an event a line reader has not come back from, on either stream.
func TestRunnerStreamsCursor(t *testing.T) {
	s := newRunnerStreams(4)
	out, errs := s.reader(runnerStdout), s.reader(runnerStderr)
	if s.cursor() != 4 {
		t.Fatal("base cursor")
	}
	done := make(chan error, 1)
	go func() { done <- s.hand(runnerStdout, 5, []byte("five\n")) }()
	buf := make([]byte, 64)
	if n, err := out.Read(buf); err != nil || string(buf[:n]) != "five\n" {
		t.Fatal(n, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s.cursor() != 4 {
		t.Fatalf("cursor past an event still being handled: %d", s.cursor())
	}
	go func() { done <- s.hand(runnerStderr, 6, []byte("six\n")) }()
	if n, err := errs.Read(buf); err != nil || string(buf[:n]) != "six\n" {
		t.Fatal(n, err)
	}
	<-done
	if s.cursor() != 4 {
		t.Fatalf("stderr moved the cursor past stdout's event: %d", s.cursor())
	}
	go func() { _, _ = out.Read(buf) }() // stdout's reader comes back
	waitWithin(t, 2*time.Second, "stdout applied", func() bool { return s.cursor() == 5 })
	s.settle(time.Now().Add(50 * time.Millisecond))
	if s.cursor() != 5 {
		t.Fatalf("cursor %d", s.cursor())
	}
	s.halt()
	if err := s.hand(runnerStdout, 7, []byte("seven\n")); err == nil {
		t.Fatal("handed over after the halt")
	}
	if s.cursor() != 5 {
		t.Fatal("a halted event counted")
	}
}

// Gate addresses survive with their keys; one already in use is never taken over, and release takes back only these.
func TestRunnerGateLeasesRestore(t *testing.T) {
	p := newGateProxy()
	t.Cleanup(func() {
		if p.ln != nil {
			p.ln.Close()
		}
	})
	base, release, err := p.openIn("larkcmd", "conv", true, false)
	if err != nil {
		t.Fatal(err)
	}
	leases := p.leasesOf("conv")
	if len(leases) != 1 || !strings.HasSuffix(base, "/"+leases[0].Key) || leases[0].Command != "larkcmd" || !leases[0].Space {
		t.Fatalf("leases %+v", leases)
	}
	release()
	q := newGateProxy()
	t.Cleanup(func() {
		if q.ln != nil {
			q.ln.Close()
		}
	})
	q.keys["taken"] = gateKey{command: "other", session: "x"}
	back, err := q.restoreLeases("conv", append(leases, runnerGateLease{Key: "taken", Command: "larkcmd"}))
	if err != nil {
		t.Fatal(err)
	}
	if gk := q.keys[leases[0].Key]; gk.command != "larkcmd" || gk.session != "conv" || !gk.space || !q.spaceSession("conv") {
		t.Fatalf("restored %+v", gk)
	}
	if q.keys["taken"].session != "x" {
		t.Fatal("a key in use was taken over")
	}
	back()
	if _, ok := q.keys[leases[0].Key]; ok || q.keys["taken"].session != "x" {
		t.Fatal("release")
	}
}

func TestRunnerGateLeasesRestoreRemoteLatch(t *testing.T) {
	p := newGateProxy()
	t.Cleanup(p.close)
	base, release, err := p.openIn("larkcmd", "conv-remote", false, true)
	if err != nil {
		t.Fatal(err)
	}
	leases := p.leasesOf("conv-remote")
	if len(leases) != 1 || !strings.HasSuffix(base, "/"+leases[0].Key) || !leases[0].Remote || leases[0].Space {
		t.Fatalf("leases = %+v, want single remote=true space=false lease", leases)
	}
	release()

	q := newGateProxy()
	t.Cleanup(q.close)
	back, err := q.restoreLeases("conv-remote", leases)
	if err != nil {
		t.Fatal(err)
	}
	defer back()
	if gk := q.keys[leases[0].Key]; !gk.remote || !q.remoteSession("conv-remote") {
		t.Fatalf("restored remote lease = %+v, remoteSession = %v, want remote=true and remoteSession=true", gk, q.remoteSession("conv-remote"))
	}
	// A later lease opened for the same conversation without explicit remote=true must inherit the restored latch.
	nextBase, err := q.openSession("othercmd", "conv-remote", false, false)
	if err != nil {
		t.Fatal(err)
	}
	nextKey := nextBase[strings.LastIndex(nextBase, "/")+1:]
	if gk := q.keys[nextKey]; !gk.remote {
		t.Fatalf("subsequent session lease = %+v, want inherited remote=true", gk)
	}
}

// TestRunnerHandoverNodeProcessA is node A of TestRunnerHandoverAcrossRealNodeProcesses, in a process of its own: it
// starts a runner-hosted conversation, answers a turn, commits an update, exits hot and ends the process (os.Exit:
// nothing of it is cleaned up, as for a real exec).
func TestRunnerHandoverNodeProcessA(t *testing.T) {
	dir := os.Getenv("PERSONA_TEST_HANDOVER_DIR")
	if dir == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a := residentFixture(t, dir, "v1")
	a.dir = filepath.Join(dir, "cli")
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLI_FAKE_DIR", a.dir)
	writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeCLI, 0700)
	id := os.Getenv("PERSONA_TEST_HANDOVER_CONV")
	p, err := a.n.spawnClaude(id, t.TempDir(), "claude", false, false, cliExec())
	if err != nil || p.runner == nil {
		t.Fatalf("spawn: %v", err)
	}
	a.n.mu.Lock()
	a.n.procs[id] = p
	a.n.mu.Unlock()
	if err := p.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.stdin.Write([]byte("{\"type\":\"user\"}\n")); err != nil {
		t.Fatal(err)
	}
	cliWait(t, "turn answered on A", func() bool { return deltaHellos(a) >= 1 })
	runnerHandover.Lock()
	runnerHandover.dataDir = dir
	runnerHandover.Unlock()
	if err := recordHotCommit(dir, "u1", "v2", "v1"); err != nil {
		t.Fatal(err)
	}
	exitHot(t, a, "u1")
	if err := os.WriteFile(filepath.Join(dir, "a.done"), []byte(id), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

// Node A and node B are separate processes of the test binary, the runner a third one: A's process ends after its hot
// exit, and B, which shares nothing with it but the data directory, takes the runner over, replays nothing A applied,
// serves the gate socket again and carries a new turn to the same CLI.
func TestRunnerHandoverAcrossRealNodeProcesses(t *testing.T) {
	resetRunnerHandover(t)
	dir, err := os.MkdirTemp("", "nhp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = noderunner.ReclaimAll(ctx, dir)
		os.RemoveAll(dir)
	})
	id := newUUID()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunnerHandoverNodeProcessA$", "-test.count=1")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_HANDOVER_DIR="+dir, "PERSONA_TEST_HANDOVER_CONV="+id)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node A: %v\n%s", err, out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "a.done")); string(got) != id {
		t.Fatalf("node A did not finish its hot exit:\n%s", out)
	}
	var rec runnerRecord
	b, err := os.ReadFile(runnerRecordPath(dir, id))
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !(osproc.ProcIdentity{Start: rec.RunnerStart}).StillIs(rec.RunnerPID) {
		t.Fatal("the runner ended with node A's process")
	}
	bf := residentFixture(t, dir, "v2")
	adoptOrReclaimRunnersIn(ctx, dir, "v2", func(string, ...any) {})
	bf.n.installRunnerAdoptions()
	adopted := bf.n.keeper.adopt(bf.n)
	if len(adopted) != 1 {
		t.Fatal("node B did not take the runner over")
	}
	q := adopted[0]
	time.Sleep(300 * time.Millisecond) // sleep-ok: settle node B's adopted runner before asserting no applied answers replay
	if got := deltaHellos(bf); got != 0 {
		t.Fatalf("node B replayed what node A applied: %d answers", got)
	}
	gatePath, _ := noderunner.GatePath(dir, id)
	if c, err := net.Dial("unix", gatePath); err != nil {
		t.Fatalf("gate socket: %v", err)
	} else {
		c.Close()
	}
	if err := runnerHandoverConfirmable("v2"); err != nil {
		t.Fatalf("confirmable after the takeover: %v", err)
	}
	if _, err := q.stdin.Write([]byte("{\"type\":\"user\"}\n")); err != nil {
		t.Fatal(err)
	}
	cliWait(t, "a turn through node B", func() bool { return deltaHellos(bf) >= 1 })
	if n := strings.Count(fileText(t, filepath.Join(dir, "cli", "stdin.jsonl")), `"type":"user"`); n != 2 {
		t.Fatalf("the CLI got %d turns, want 2 (one per node)", n)
	}
	q.stop()
	select {
	case <-q.exited:
	case <-ctx.Done():
		t.Fatal("adopted conversation did not stop")
	}
}

// When this process cannot hand sessions over at an update's exit, runner hosting still runs every headless
// Claude conversation in a detached runner, but the node announces no session-host capability (and no legacy
// runner/hot-update names), reports no node.info.handover (so the hub keeps the legacy deployment), the read-only
// busy inventory still sees busy conversations, ArmRunnerHandover is a no-op (so stopAll stops the runner), and
// startup reclaims orphaned runners and drops leftover handover records. Two causes close the gate the same way.

// A platform with neither in-place exec nor a supervisor's Spawn restart.
func TestRunnerHandoverGatedByPlatformHandover(t *testing.T) {
	old := handoverPlatformSupported
	handoverPlatformSupported = false
	t.Cleanup(func() { handoverPlatformSupported = old })
	runnerHandoverGatedOff(t)
}

// A supervisor whose Windows Job Object forbids breakaway: runners would die with the node, so the handover fails
// closed (osproc.CheckRunnerBreakaway) even where the platform hands over.
func TestRunnerHandoverFailsClosedWithoutBreakaway(t *testing.T) {
	oldPlatform, oldBreakaway := handoverPlatformSupported, runnerBreakaway
	handoverPlatformSupported = true
	runnerBreakaway = func() error { return errors.New("job object forbids breakaway") }
	t.Cleanup(func() { handoverPlatformSupported, runnerBreakaway = oldPlatform, oldBreakaway })
	runnerHandoverGatedOff(t)
}

func runnerHandoverGatedOff(t *testing.T) {
	t.Helper()
	resetRunnerHandover(t)

	// Short, so the runners keep the conventional layout under it. A data directory too long for its sockets puts them
	// in a mirror under HOME, and each node fixture below has a HOME of its own: the restarted node and this cleanup
	// would look for them in another one.
	dir := shortTempDir(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = noderunner.ReclaimAll(ctx, dir)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	a := residentFixture(t, dir, "v1")
	writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeCLI, 0o700)
	id := newUUID()
	p, err := a.n.spawnClaude(id, t.TempDir(), "claude", false, false, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	if p.runner == nil {
		t.Fatal("expected the conversation to run in a runner with unconditional session hosting")
	}
	a.n.mu.Lock()
	a.n.procs[id] = p
	a.n.mu.Unlock()
	if err := p.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.stdin.Write([]byte("{\"type\":\"user\"}\n")); err != nil {
		t.Fatal(err)
	}
	cliWait(t, "turn answered on non-handover platform", func() bool { return deltaHellos(a) >= 1 })

	if runnerHandoverPossible() {
		t.Fatal("runnerHandoverPossible must be false without an exit handover")
	}
	info := a.n.info(ctx)
	if slices.Contains(info.Capabilities, nodeproto.SessionHost) ||
		slices.Contains(info.Capabilities, nodeproto.NodeHotUpdate) || slices.Contains(info.Capabilities, nodeproto.NodeRunner) {
		t.Fatalf("a gate-closed node must announce no handover capability: %v", info.Capabilities)
	}
	if info.Handover != nil {
		t.Fatalf("node.info.handover reported without an exit handover: %+v", info.Handover)
	}
	if len(info.Runners) != 1 || info.Runners[0].Session != id {
		t.Fatalf("runner inventory = %+v, want session %s", info.Runners, id)
	}
	if info.RunnersBefore != nil || info.RunnersReattached != nil {
		t.Fatalf("unexpected handover counts: %v %v", info.RunnersBefore, info.RunnersReattached)
	}

	// The busy conversation is still visible to the read-only inventory; there is no restart-blocking predicate
	// any more, and the exit below stops the runner because the handover is not armed.
	p.mu.Lock()
	p.busy = true
	p.mu.Unlock()
	if !AssistantsBusy() {
		t.Fatal("a busy runner-hosted conversation must still be counted by AssistantsBusy")
	}

	// ArmRunnerHandover must be a no-op, so exitHot stops the runner instead of handing it off.
	meta := p.runner.meta
	ArmRunnerHandover("u1")
	if armed, _, _ := runnerHandoverArmed(); armed {
		t.Fatal("ArmRunnerHandover armed handover without an exit handover")
	}
	exitHot(t, a, "u1")
	if p.runner.handedOff.Load() {
		t.Fatal("runner was handed off without an exit handover")
	}
	waitWithin(t, 15*time.Second, "runner stopped on non-handover exit", func() bool {
		return !(osproc.ProcIdentity{Start: meta.StartTime}).StillIs(meta.PID)
	})

	// Startup reclaim still cleans up orphaned runners and drops any stale handover records or update.json.
	b := residentFixture(t, dir, "v1")
	writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeCLI, 0o700)
	id2 := newUUID()
	q, err := b.n.spawnClaude(id2, t.TempDir(), "claude", false, false, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	b.n.mu.Lock()
	b.n.procs[id2] = q
	b.n.mu.Unlock()
	if err := q.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "default"}); err != nil {
		t.Fatal(err)
	}
	meta2 := q.runner.meta
	if err := writeRunnerRecord(dir, q.snapshot(0, nil), nil); err != nil {
		t.Fatal(err)
	}
	if err := writeRunnerTx(dir, &runnerTx{ID: "u-stale", Target: "v2", Runners: []string{id2}, Exited: true}); err != nil {
		t.Fatal(err)
	}
	killNodeOf(b, q)

	c := residentFixture(t, dir, "v2")
	adoptOrReclaimRunnersIn(ctx, dir, "v2", func(string, ...any) {})
	if (osproc.ProcIdentity{Start: meta2.StartTime}).StillIs(meta2.PID) {
		t.Fatal("orphan runner still running after startup reclaim")
	}
	if _, err := os.Stat(runnerRecordPath(dir, id2)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale handover record kept: %v", err)
	}
	if _, err := os.Stat(runnerTxPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale update.json kept: %v", err)
	}
	c.n.installRunnerAdoptions()
	if got := c.n.keeper.adopt(c.n); len(got) != 0 {
		t.Fatalf("adopted %d conversations without an exit handover", len(got))
	}
}

// A deployment with no conversation running hands over too: the hub verifies node.info.handover after every
// session_host_v1 deployment (devices/deploy_rpc.go), so the exit writes an empty generation for the update and the
// new image commits and reports it, rather than the hub waiting for a report that never comes and rolling back.
func TestSessionHostReportsAnEmptyHandover(t *testing.T) {
	resetRunnerHandover(t)
	dir, err := os.MkdirTemp("", "nho-empty-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	quiet := func(string, ...any) {}

	a := residentFixture(t, dir, "v1")
	adoptOrReclaimRunnersIn(ctx, dir, "v1", quiet)
	a.n.installRunnerAdoptions()
	info := a.n.info(ctx)
	if !slices.Contains(info.Capabilities, nodeproto.SessionHost) {
		t.Fatalf("an idle resident node announces session_host_v1: %v", info.Capabilities)
	}
	if slices.Contains(info.Capabilities, nodeproto.NodeHotUpdate) || slices.Contains(info.Capabilities, nodeproto.NodeRunner) {
		t.Fatalf("the current node must not announce the legacy names: %v", info.Capabilities)
	}
	if info.Handover != nil {
		t.Fatalf("a handover reported before any: %+v", info.Handover)
	}
	if err := recordHotCommit(dir, "u-empty", "v2", "v1"); err != nil {
		t.Fatal(err)
	}
	exitHot(t, a, "u-empty")
	store := handover.NewStore(runnerHandoverStoreDir(dir))
	snap, err := store.Current()
	if err != nil || snap.Generation != 1 || snap.Update != "u-empty" || len(snap.Entries) != 0 || snap.Digest == "" {
		t.Fatalf("generation written at an idle exit %+v (%v)", snap, err)
	}

	// The new image starts and takes the empty generation over.
	runnerHandover.Lock()
	runnerHandover.dataDir = ""
	runnerHandover.Unlock()
	b := residentFixture(t, dir, "v2")
	adoptOrReclaimRunnersIn(ctx, dir, "v2", quiet)
	b.n.installRunnerAdoptions()
	binfo := b.n.info(ctx)
	h := binfo.Handover
	if !slices.Contains(binfo.Capabilities, nodeproto.SessionHost) || h == nil || !h.Committed() || h.Update != "u-empty" ||
		h.Generation != 1 || h.Before != 0 || h.Reattached != 0 || h.Finished != 0 || len(h.Missing) != 0 ||
		h.DigestBefore != snap.Digest || h.DigestAfter != h.DigestBefore {
		t.Fatalf("node.info.handover after an idle update %+v (capabilities %v)", h, binfo.Capabilities)
	}
	if committed, _ := store.Committed(); committed != 1 {
		t.Fatalf("the empty generation was not committed: %d", committed)
	}
	if err := runnerHandoverConfirmable("v2"); err != nil {
		t.Fatalf("an idle update is not confirmable: %v", err)
	}
}
