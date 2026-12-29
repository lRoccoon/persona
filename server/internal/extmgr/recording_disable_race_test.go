package extmgr

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// raceRuntime mints a fresh bridge grant on the first revocation, modelling a
// run that starts after applyRuntime read the old process generation but
// before it revoked credentials. Every other call goes to the real service.
type raceRuntime struct {
	*recordinghost.Service

	mu     sync.Mutex
	armed  bool
	minted string
}

// arm enables the restart simulation for the disable reconcile only.
func (r *raceRuntime) arm() {
	r.mu.Lock()
	r.armed = true
	r.mu.Unlock()
}

// RevokeRun deliberately mints the restarted run's token BEFORE the revoke
// lands, so the test reproduces the read-generation -> restart -> revoke race.
func (r *raceRuntime) RevokeRun(id string, generation uint64) {
	r.mu.Lock()
	if r.armed && r.minted == "" {
		var spec host.Spec
		r.Service.BindRun(id, &spec)
		r.minted = tokenFromEnv(spec.StartEnv(), wireTranscribeEnvToken)
	}
	r.mu.Unlock()
	r.Service.RevokeRun(id, generation)
}

func (r *raceRuntime) token() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.minted
}

// TestDisableRevokesCredentialMintedAfterGenerationRead locks the disable race
// in applyRuntime: an oldGen read that precedes a restart must not let the
// restarted run's grant survive the disable. The restarted grant is unbound to
// a generation (its RunStart has not been observed), so only an unconditional
// revoke (generation 0) clears it.
func TestDisableRevokesCredentialMintedAfterGenerationRead(t *testing.T) {
	const id = "disable-race-reader"
	h, _ := extensionTestHub(t)
	withFakeKB(h)
	res := &c2cResolver{}
	svc := recordinghost.New(id, h.cfg.dir,
		recordinghost.WithRelay(h),
		recordinghost.WithInstances(h), recordinghost.WithWriter(meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, nil)),
		recordinghost.WithProvider(func() recordinghost.HostPorts {
			return c2cHostPorts{target: res.resolve}
		}))
	rt := &raceRuntime{Service: svc}
	h.opts.Runtime = rt
	if admission := svc.Start(); admission != nil {
		h.opts.AudioStreamAdmission = admission
	}
	t.Cleanup(svc.Close)

	startKBProcess(t, h, id, `["kb.read"]`)

	hp := h.extensions.get(id)
	if hp == nil || hp.proc == nil {
		t.Fatal("RPC extension process missing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30_000_000_000)
	defer cancel()
	if err := hp.proc.Wait(ctx); err != nil {
		t.Fatalf("RPC extension not ready: %v", err)
	}
	gen := h.Instance(id).Program().Generation()
	t.Logf("precondition generation=%d", gen)
	if gen == 0 {
		t.Fatal("RPC extension never got a process generation")
	}

	// Drive the disable reconcile explicitly so the mint/revoke ordering is
	// fixed; stop the registry's own OnChange from re-applying concurrently.
	h.extensions.reg.OnChange = nil
	if err := h.extensions.reg.SetEnabled(context.Background(), id, false, "test"); err != nil {
		t.Fatalf("disable: %v", err)
	}
	rt.arm()
	if _, disabled := h.extensions.applyRuntime(context.Background(), id, nil); disabled != nil && disabled.proc != nil {
		t.Fatal("disabled extension still runs a process")
	}

	token := rt.token()
	if token == "" {
		t.Fatal("race grant was not minted during revoke")
	}
	socket := filepath.Join(h.cfg.dir, "transcription-bridge.sock")
	if code := c2cUnixStatus(t, socket, "Bearer "+token); code != 401 {
		t.Fatalf("post-restart token status after disable = %d, want 401", code)
	}
}

// TestStopGenerationZeroRevokesEveryGrant proves the unconditional stop path
// used by backup copy, hub shutdown and bots/imessage handoff clears every
// grant for the id, including a grant that is not bound to a generation.
func TestStopGenerationZeroRevokesEveryGrant(t *testing.T) {
	const id = "stop-zero-reader"
	dir := shortTempDir(t)
	res := &c2cResolver{}
	svc := recordinghost.New(id, dir,
		recordinghost.WithLogf(t.Logf),
		recordinghost.WithProvider(func() recordinghost.HostPorts {
			return c2cHostPorts{target: res.resolve}
		}))
	if admission := svc.Start(); admission != nil {
		t.Fatal("unexpected admission gate")
	}
	t.Cleanup(svc.Close)

	var spec host.Spec
	svc.BindRun(id, &spec)
	token := tokenFromEnv(spec.StartEnv(), wireTranscribeEnvToken)
	if token == "" {
		t.Fatal("no grant token")
	}

	hp := &hubExtension{id: id, seams: svc}
	if !hp.stopGeneration(0) {
		t.Fatal("unconditional stop reported failure")
	}
	socket := filepath.Join(dir, "transcription-bridge.sock")
	if code := c2cUnixStatus(t, socket, "Bearer "+token); code != 401 {
		t.Fatalf("grant after gen-0 stop status = %d, want 401", code)
	}
}
