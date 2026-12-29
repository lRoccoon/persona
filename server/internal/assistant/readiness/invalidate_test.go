package readiness

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestInvalidateMachineClearsClaudeVersionAndStartRefusal(t *testing.T) {
	oldRetry := readinessClaudeRetry
	readinessClaudeRetry = time.Hour
	t.Cleanup(func() { readinessClaudeRetry = oldRetry })

	f, s, _ := readyMachineRD1(t)
	// First node.doctor reports claude missing; cached for readinessClaudeRetry (1h).
	f.doctor["server"] = "读不到 claude 的版本"
	r1 := getReadinessRD1(t, s, "", "")
	if cl := readinessStepRD1(t, r1, StepClaude); cl.Code != proto.CodeClaudeMissing {
		t.Fatalf("before install claude step = %+v, want claude_missing", cl)
	}
	// Remember a start refusal too.
	s.StartRefused(t.Context(), "server", "claude", &rpc.Error{Code: proto.CodeClaudeMissing, Message: "missing"})

	// Now claude is installed on the node, and InvalidateMachine drops the negative cache.
	f.doctor["server"] = "2.1.500，支持 --plugin-dir"
	s.InvalidateMachine(t.Context(), "server")

	r2 := getReadinessRD1(t, s, "", "")
	if cl := readinessStepRD1(t, r2, StepClaude); cl.State != StepOK || cl.Version != "2.1.500" {
		t.Fatalf("after InvalidateMachine claude step = %+v, want ok 2.1.500", cl)
	}
}
