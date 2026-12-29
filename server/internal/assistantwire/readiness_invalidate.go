package assistantwire

import "github.com/nwverse/persona/server/internal/buswire"

// MethodReadinessInvalidate tells the assistant to drop cached readiness probes
// (Claude Code version, auth status, launcher inventory) for one machine so the
// next readiness assessment reflects a freshly installed agent CLI immediately.
// Older managers answer unknown method and fall back to their retry window.
const MethodReadinessInvalidate = "assistant.readiness.invalidate"

// ReadinessMachineID names one machine whose cached readiness probes are invalidated.
type ReadinessMachineID string

// ReadinessInvalidateParams identifies the machine whose cached readiness probes
// should be invalidated (empty invalidates every machine).
type ReadinessInvalidateParams struct {
	MachineID ReadinessMachineID `json:"machine_id,omitempty"`
}

var ReadinessInvalidateMethod = buswire.Method[ReadinessInvalidateParams, buswire.None]{Name: MethodReadinessInvalidate}

func init() {
	addModuleMethods(MethodReadinessInvalidate) // answered by assistant/readiness through kernel/seam
}
