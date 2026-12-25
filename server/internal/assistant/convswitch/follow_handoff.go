package convswitch

import (
	"cmp"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Following the defaults onto another kind of agent (docs/assistant/model-config.md "Handing off to another kind of
// agent"). A conversation that follows Model configuration on every message (the main conversation, the supervisors, a
// scheduled task's conversation, one Switch all models made follow) keeps its own agent when the defaults move to
// another kind of agent: Claude Code cannot resume a Codex session. With assistant.follow_defaults_across_agents on
// (off by default), such a conversation is handed off on its next message instead, through the conversation switch:
// the message waits in the switch's queue and goes as the new agent's first turn, and the new segment has no model of
// its own, so it keeps following the defaults' model on that launcher. A handoff never interrupts: a turn under way, a
// queue or another switch leaves it for a later message. One that fails or ends without taking over is not tried again
// for the same launcher for FollowHandoffRetry.

// FollowHandoffRetry is how long a failed handoff is not tried again for the same target launcher.
const FollowHandoffRetry = 30 * time.Minute

type followHandoffFailure struct {
	target string
	at     time.Time
}

// FollowHandoffs is the failed handoffs held back, by session id. The zero value is ready.
type FollowHandoffs struct {
	mu     sync.Mutex
	failed map[string]followHandoffFailure
}

// Held reports whether sid's handoff to target is still inside its retry cooldown at now.
func (f *FollowHandoffs) Held(sid, target string, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.failed[sid]
	return ok && h.target == target && now.Sub(h.at) < FollowHandoffRetry
}

// Note records how a handoff of sid to target went: a failure holds that target back, a success forgets it.
func (f *FollowHandoffs) Note(sid, target string, now time.Time, failed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !failed {
		delete(f.failed, sid)
		return
	}
	if f.failed == nil {
		f.failed = map[string]followHandoffFailure{}
	}
	f.failed[sid] = followHandoffFailure{target: target, at: now}
}

// followSource is what a conversation currently executes on when deciding whether a default change requires a
// cross-agent or cross-runtime handoff.
type followSource struct {
	epoch         int64
	machine       string
	launcher      string
	engineKind    string
	runtimeSource string
	external      bool
}

// resolveFollowSource determines the conversation's active execution identity. For a multi-stage conversation
// (Epoch > 1 with active segment Ordinal > 1), the active segment c.Active() is authoritative rather than the retired
// root session row. For an unswitched conversation, the live session row is used, allowing SourceRuntime adapters
// such as agy while rejecting external adapters and unknown runtime engines.
func resolveFollowSource(machine string, row proto.Session, known bool, c *db.LogicalConversation, launcherAgent func(execMachine, launcher string) string) (followSource, bool) {
	if c != nil {
		if c.Deleted || c.Switch != nil {
			return followSource{}, false
		}
		if a, ok := c.Active(); ok && c.Epoch > 1 && a.Ordinal > 1 {
			execMachine := cmp.Or(a.MachineID, machine)
			external := proto.IsExternalLauncher(a.Launcher) || strings.Contains(a.Engine, "|external:")
			kind := models.AssistantKind(proto.AssistantEngineKind(a.Engine))
			if kind == "" && a.Launcher != "" && !external && launcherAgent != nil {
				kind = models.AssistantKind(launcherAgent(execMachine, a.Launcher))
			}
			_, runtimeSource, _ := strings.Cut(a.Engine, "|runtime:")
			return followSource{
				epoch:         c.Epoch,
				machine:       execMachine,
				launcher:      a.Launcher,
				engineKind:    kind,
				runtimeSource: runtimeSource,
				external:      external,
			}, true
		}
	}
	if !known {
		return followSource{}, false
	}
	epoch := int64(1)
	if c != nil {
		epoch = c.Epoch
	}
	agent := row.Agent
	if agent == "" && row.SourceKind != proto.SourceRuntime {
		agent = "claude"
	}
	var runtimeSource string
	if row.SourceKind == proto.SourceRuntime {
		runtimeSource = row.SourceInstanceID
	}
	return followSource{
		epoch:         epoch,
		machine:       machine,
		launcher:      row.Launcher,
		engineKind:    models.AssistantKind(agent),
		runtimeSource: runtimeSource,
		external:      proto.IsExternalLauncher(row.Launcher),
	}, true
}

// PlanFollowHandoff builds the LogicalSwitchRequest for an automatic cross-agent handoff to binding when the
// conversation currently runs another kind of agent, has owner message content, is not on an external adapter, and is
// not held back by a recent failure.
func PlanFollowHandoff(machine, sid string, row proto.Session, known bool, c *db.LogicalConversation, binding assistantwire.ModelBinding, hasContent bool, now time.Time, handoffs *FollowHandoffs, launcherAgent func(execMachine, launcher string) string) (LogicalSwitchRequest, bool) {
	return PlanFollowHandoffWithSource(machine, sid, row, known, c, binding, hasContent, now, handoffs, launcherAgent, nil)
}

// PlanFollowHandoffWithSource extends PlanFollowHandoff to also hand off across same-engine runtime connection
// boundaries (for example, a native Claude session following a runtime-sourced Claude default, or switching between
// distinct runtime instances).
func PlanFollowHandoffWithSource(machine, sid string, row proto.Session, known bool, c *db.LogicalConversation, binding assistantwire.ModelBinding, hasContent bool, now time.Time, handoffs *FollowHandoffs, launcherAgent, launcherRuntimeSource func(execMachine, launcher string) string) (LogicalSwitchRequest, bool) {
	if !hasContent {
		return LogicalSwitchRequest{}, false
	}
	src, ok := resolveFollowSource(machine, row, known, c, launcherAgent)
	if !ok || src.external || src.engineKind == "" {
		return LogicalSwitchRequest{}, false
	}
	target, ok := strings.CutPrefix(binding.Provider, "launcher.")
	if !ok || target == "" || proto.IsExternalLauncher(target) || target == src.launcher {
		return LogicalSwitchRequest{}, false
	}
	var targetAgent string
	if launcherAgent != nil {
		targetAgent = launcherAgent(src.machine, target)
	}
	theirs := models.AssistantKind(targetAgent)
	if theirs == "" {
		return LogicalSwitchRequest{}, false
	}
	if src.engineKind == theirs {
		if launcherRuntimeSource == nil {
			return LogicalSwitchRequest{}, false
		}
		targetRuntime := launcherRuntimeSource(src.machine, target)
		if src.runtimeSource == targetRuntime {
			return LogicalSwitchRequest{}, false
		}
	}
	if handoffs != nil && handoffs.Held(sid, target, now) {
		return LogicalSwitchRequest{}, false
	}
	return LogicalSwitchRequest{
		OperationID:    "follow-defaults-" + randomHex(12),
		ExpectedEpoch:  src.epoch,
		MachineID:      src.machine,
		Launcher:       target,
		Model:          binding.Model,
		Effort:         binding.Effort,
		FollowsDefault: true,
	}, true
}

// FollowHandoffEndedTarget returns the target launcher when op is a follow-defaults handoff that ended without taking
// over.
func FollowHandoffEndedTarget(op *db.ConversationSwitch) (string, bool) {
	if op == nil {
		return "", false
	}
	var p LogicalSwitchRequest
	if json.Unmarshal(op.Request, &p) != nil || !p.FollowsDefault || p.AutoFreshSegment {
		return "", false
	}
	return p.Launcher, true
}

// PlanLeadPin resolves a direction lead's pin on an unswitched conversation when the session is known, not on an
// external adapter, and targets the same agent kind (verifying runtime connection identity for SourceRuntime). A pin
// that leaves the managed private profile the session runs in (leaves, from its launcher to the pin's) is skipped as
// one of another kind is: the node would refuse every send on it.
func PlanLeadPin(machine, execMachine string, row proto.Session, known bool, pinLauncher, pinModel, pinEffort string, launcherAgent func(execMachine, launcher string) string, adapterOK func() bool, leaves func(from, to string) bool) (models.ModelPick, bool) {
	if !known || proto.IsExternalLauncher(row.Launcher) || proto.IsExternalLauncher(pinLauncher) || leaves != nil && leaves(row.Launcher, pinLauncher) {
		return models.ModelPick{}, false
	}
	agent := row.Agent
	if agent == "" && row.SourceKind != proto.SourceRuntime {
		agent = "claude"
	}
	own := models.AssistantKind(agent)
	var pinAgent string
	if launcherAgent != nil {
		pinAgent = launcherAgent(cmp.Or(execMachine, machine), pinLauncher)
	}
	if own == "" || own != models.AssistantKind(pinAgent) {
		return models.ModelPick{}, false
	}
	if row.SourceKind == proto.SourceRuntime && adapterOK != nil && !adapterOK() {
		return models.ModelPick{}, false
	}
	return models.ModelPick{MachineID: machine, Launcher: pinLauncher, Model: pinModel, Effort: pinEffort}, true
}

// PlanLogicalLeadPin resolves a direction lead's pin on a multi-stage active segment (Ordinal > 1) when the segment
// has no model of its own, neither launcher is external, and the pin targets the same execution engine without
// leaving the segment's managed private profile (leaves, as PlanLeadPin).
func PlanLogicalLeadPin(machine, execMachine, curLauncher, curEngine, curModel, pinLauncher, pinModel, pinEffort string, launcherAgent func(execMachine, launcher string) string, checkEngine func(execMachine, launcher string) (string, error), leaves func(from, to string) bool) (models.ModelPick, bool) {
	if strings.TrimSpace(curModel) != "" || proto.IsExternalLauncher(curLauncher) || strings.Contains(curEngine, "|external:") || proto.IsExternalLauncher(pinLauncher) ||
		leaves != nil && leaves(curLauncher, pinLauncher) {
		return models.ModelPick{}, false
	}
	on := cmp.Or(execMachine, machine)
	own := models.AssistantKind(proto.AssistantEngineKind(curEngine))
	if own == "" && curLauncher != "" && launcherAgent != nil {
		own = models.AssistantKind(launcherAgent(on, curLauncher))
	}
	var pinAgent string
	if launcherAgent != nil {
		pinAgent = launcherAgent(on, pinLauncher)
	}
	if own == "" || own != models.AssistantKind(pinAgent) {
		return models.ModelPick{}, false
	}
	if pinLauncher != curLauncher && checkEngine != nil {
		if eng, err := checkEngine(on, pinLauncher); err != nil || eng != curEngine {
			return models.ModelPick{}, false
		}
	}
	return models.ModelPick{MachineID: on, Launcher: pinLauncher, Model: pinModel, Effort: pinEffort}, true
}
