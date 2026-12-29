package recordinghost

import (
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/extension/host"
)

func (h *fakeHost) setGeneration(generation uint64) {
	h.program.mu.Lock()
	h.program.generation = generation
	h.program.mu.Unlock()
}

// mintCredential runs the same BindRun -> StartEnv path the manager uses when a
// run starts, returning the capture token injected into its environment.
func mintCredential(t *testing.T, svc *Service, id string) string {
	t.Helper()
	var spec host.Spec
	svc.BindRun(id, &spec)
	if spec.StartEnv == nil {
		t.Fatal("BindRun installed no StartEnv")
	}
	env := spec.StartEnv()
	token := tokenFromEnv(env, captureTokenEnv)
	if token == "" {
		t.Fatal("StartEnv injected no capture token")
	}
	return token
}

func newCredentialService(t *testing.T, instances *fakeHost) *Service {
	t.Helper()
	svc := New(moduleID, shortTempDir(t), WithInstances(instances), WithLogf(t.Logf))
	t.Cleanup(svc.Close)
	return svc
}

// TestRunCredentialBoundToGeneration locks the generation binding: a token
// minted for generation N is served only to a live generation-N read, and a new
// run replaces the credential so the old generation can no longer read it.
func TestRunCredentialBoundToGeneration(t *testing.T) {
	instances := runningHost()
	svc := newCredentialService(t, instances)

	firstToken := mintCredential(t, svc, moduleID)
	if runID, token, ok := svc.runCredential(moduleID, 1); !ok || token != firstToken || runID == "" {
		t.Fatalf("generation 1 credential = run=%q token=%q ok=%v", runID, token, ok)
	}
	if _, _, ok := svc.runCredential(moduleID, 2); ok {
		t.Fatal("generation 2 read a generation-1 credential")
	}
	if _, _, ok := svc.runCredential(moduleID, 0); ok {
		t.Fatal("generation 0 must never authorize a credential read")
	}

	// The run restarts into generation 2; its StartEnv stores a fresh token.
	instances.setGeneration(2)
	secondToken := mintCredential(t, svc, moduleID)
	if secondToken == firstToken {
		t.Fatal("new run reused the previous generation token")
	}
	if _, _, ok := svc.runCredential(moduleID, 1); ok {
		t.Fatal("old generation 1 read the new generation credential")
	}
	if runID, token, ok := svc.runCredential(moduleID, 2); !ok || token != secondToken || runID == "" {
		t.Fatalf("generation 2 credential = run=%q token=%q ok=%v", runID, token, ok)
	}
}

// TestRevokeRunGenerationScoped verifies a late stop of an old generation does
// not erase the current generation's credential, while the current generation's
// own stop and the generation-0 (uninstall/disable/shutdown) revoke do.
func TestRevokeRunGenerationScoped(t *testing.T) {
	instances := runningHost()
	svc := newCredentialService(t, instances)
	mintCredential(t, svc, moduleID)

	instances.setGeneration(2)
	currentToken := mintCredential(t, svc, moduleID)

	// A delayed generation-1 stop must leave generation 2 live.
	svc.RevokeRun(moduleID, 1)
	if _, token, ok := svc.runCredential(moduleID, 2); !ok || token != currentToken {
		t.Fatal("late generation-1 stop cleared the generation-2 credential")
	}

	// An unrelated stale generation cannot clear it either.
	svc.RevokeRun(moduleID, 99)
	if _, _, ok := svc.runCredential(moduleID, 2); !ok {
		t.Fatal("stale generation 99 stop cleared the current credential")
	}

	// The current run's own stop clears it.
	svc.RevokeRun(moduleID, 2)
	if _, _, ok := svc.runCredential(moduleID, 2); ok {
		t.Fatal("current generation credential survived its stop")
	}

	// Generation 0 is the unconditional revoke used by shutdown/uninstall.
	instances.setGeneration(3)
	mintCredential(t, svc, moduleID)
	svc.RevokeRun(moduleID, 0)
	if _, _, ok := svc.runCredential(moduleID, 3); ok {
		t.Fatal("generation-0 revoke left a credential")
	}
}

// TestRunCredentialDeniedAfterStop proves the stopped run cannot retrieve its
// token through the candidate/admission path.
func TestRunCredentialDeniedAfterStop(t *testing.T) {
	instances := runningHost()
	instances.setGeneration(7)
	svc := newCredentialService(t, instances)
	token := mintCredential(t, svc, moduleID)

	svc.RevokeRun(moduleID, 7)
	if _, got, ok := svc.runCredential(moduleID, 7); ok {
		t.Fatalf("stopped run retrieved token %q", got)
	}
	// The bridge grant for that token is also gone: the credential map and the
	// audio/session/transcription grants are revoked together on generation 0.
	if _, ok := svc.creds[moduleID]; ok {
		t.Fatal("credential map entry remained after stop")
	}
	_ = token
}

// TestCredentialGenerationConcurrent exercises the credential map under
// concurrent reads, stores and generation-scoped revokes (run with -race).
func TestCredentialGenerationConcurrent(t *testing.T) {
	instances := runningHost()
	svc := newCredentialService(t, instances)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := uint64(1); n <= 200; n++ {
				svc.storeCredential(moduleID, "run", "token")
				_, _, _ = svc.runCredential(moduleID, n)
				svc.RevokeRun(moduleID, n)
			}
		}()
	}
	wg.Wait()
}
