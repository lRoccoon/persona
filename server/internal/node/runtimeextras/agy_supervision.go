package runtimeextras

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// AgyMainPolicy resolves the supervision instructions delivered to an Antigravity main conversation.
// Antigravity inlines supervision instructions into its session AGENTS.md rule file and enforces hardcoded protection
// boundaries on supervision paths, so it must never be instructed to read .persona-supervision.md from disk:
//   - When policy is already full inline instructions (e.g. guided mode), keep it inline instead of shortening to a pointer.
//   - When policy is a file-backed pointer (e.g. direct/autonomous mode), inline the prepared full reference when
//     available, or fall back to the inline-only pointer that omits the file-read instruction.
func AgyMainPolicy(prepared string, role assistantwire.SupervisionRole, policy string) string {
	if role != assistantwire.SupervisionRoleMain || policy == "" {
		return policy
	}
	if autonomous, ok := prompts.MatchSupervisionPointer(policy); ok {
		if prepared != "" && !strings.Contains(prepared, prompts.SupervisionReferenceFile) {
			return prepared
		}
		return prompts.RenderSupervisionPointerInline(prompts.SupervisionParts{Autonomous: autonomous})
	}
	if policy == prompts.RenderGuidedSupervisionPointer() {
		if prepared != "" && !strings.Contains(prepared, prompts.SupervisionReferenceFile) {
			return prepared
		}
		return prompts.RenderSupervisionPointerInline(prompts.SupervisionParts{})
	}
	return policy
}

// RuntimeMainPolicy applies AgyMainPolicy when delivering supervision instructions to an Antigravity main conversation.
func RuntimeMainPolicy(isAgyMain bool, prepared string, role assistantwire.SupervisionRole, policy string) string {
	if !isAgyMain {
		return policy
	}
	base, codeMode := prompts.SplitCodeModeGuidance(policy)
	policy = AgyMainPolicy(prepared, role, base)
	if codeMode {
		policy = prompts.WithCodeModeGuidance(policy)
	}
	return policy
}

// ApplyRuntimeTurnModel sets per-turn model, effort, and temporary_model on a runtime session.send payload.
// Supervision deliveries onto an existing session mark temporary_model so the runtime applies the override for this
// turn only without persisting it or overwriting the conversation's own model/effort.
func ApplyRuntimeTurnModel(turn map[string]any, model, effort string, temporary bool) {
	if model != "" {
		turn["model"] = model
	}
	if effort != "" {
		turn["effort"] = effort
	}
	if temporary {
		turn["temporary_model"] = true
	}
}

// RuntimePersistedState keeps the owner's saved launcher and model source intact during a temporary supervision turn
// on an existing runtime session.
func RuntimePersistedState(supervisionTurn, known bool, stLauncher, launcher string, stSource, persistedSource modelhttp.Source) (string, modelhttp.Source) {
	if supervisionTurn && known && stLauncher != "" {
		return stLauncher, stSource
	}
	return launcher, persistedSource
}

// RuntimeSupervisionEffort drops the supervision turn's effort before noteModes/persistModes so the owner's effort
// stays untouched.
func RuntimeSupervisionEffort(supervisionTurn bool, effort string) string {
	if supervisionTurn {
		return ""
	}
	return effort
}

// ApplyIdleSupervisionSessionMask hides a borrowed supervision process's temporary launcher and model once its turn is
// idle with no turn error, while preserving live progress and failed-turn quota/error attribution.
func ApplyIdleSupervisionSessionMask(s *proto.Session, procSupervision, busy bool, procLauncher, procModel string, hasState bool, stLauncher, ownerModel string) {
	if s.RequestedModel == nil && (!procSupervision || busy || s.TurnError != "") {
		model := procModel
		s.RequestedModel = &model
	}
	if !procSupervision || busy || s.TurnError != "" {
		return
	}
	if hasState {
		borrowed := (stLauncher != "" && procLauncher != stLauncher) ||
			(procModel != "" && !strings.EqualFold(procModel, ownerModel)) ||
			(ownerModel != "" && s.Model != "" && !strings.EqualFold(s.Model, ownerModel))
		if borrowed {
			s.Launcher = cmp.Or(stLauncher, s.Launcher)
			s.Model = ownerModel
		}
		return
	}
	if procModel != "" && strings.EqualFold(s.Model, procModel) {
		s.Model = ""
	}
}
