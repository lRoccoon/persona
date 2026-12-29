package recordinghost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension/host"
)

// TestOnUpAfterCredentialRevokedDoesNotPanic locks the startup race: the
// candidate run's credential can be revoked before the process reports up, so
// OnUp must observe the missing entry and skip activation rather than
// dereference a nil credential.
func TestOnUpAfterCredentialRevokedDoesNotPanic(t *testing.T) {
	h := runningHost()
	svc := New(moduleID, shortTempDir(t), WithInstances(h), WithLogf(t.Logf),
		WithWriter(meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, nil)))

	var spec host.Spec
	svc.BindRun(moduleID, &spec)
	if spec.OnUp == nil {
		t.Fatal("candidate run has no OnUp hook")
	}

	// The credential is revoked (disable/stop) before the process reports up.
	svc.clearCredential(moduleID)

	spec.OnUp() // must not panic
	if runID, _ := svc.deps.Writer.RunIdentity(); runID != "" {
		t.Fatalf("run %q was activated after its revocation", runID)
	}
}
