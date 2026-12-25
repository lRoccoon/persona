package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

// liveSwitch is the L0 switch (docs/assistant/execution-spec.md, "Switch levels"): a send whose process key is the
// running process's own and whose model or effort is another goes into that process, with no restart, no compaction
// and no new segment. Claude Code takes the model by set_model (measured on 2.1.325: the same process; it checks the
// new model with one request and answers check_rejected, keeping the old one, when that fails) and the effort by
// apply_flag_settings, which syncAssistantModes sends before the message from the effort recorded here. Codex's
// app-server takes both with each turn/start (assistant_codex_thread.go), so recording them is the switch.
//
// It reports whether it switched; when not, nothing changed and the send's restart check replaces the process as
// before: another process key, a busy or interactive process, another agent, a model the launcher can only name by
// its default, a refused or unanswered set_model.
func (n *Node) liveSwitch(ctx context.Context, p *assistantProc, launcher string, execution modelExecution) bool {
	if p == nil || p.launcher != launcher || !p.alive() || p.visitor || execution.Visitor {
		return false
	}
	p.mu.Lock()
	before, key, fp := p.model, p.procKey, p.fingerprint
	agent, tui := p.agent, p.tui
	claude := agent == "claude" && !tui && p.cx == nil
	codex := agent == "codex" && p.cx != nil
	working := p.workingLocked()
	p.mu.Unlock()
	if sameTurn(before, execution) && (fp == "" || fp == n.executionFingerprint(launcher, execution)) {
		return false
	}
	if working {
		n.logf("assistant %s: live switch skipped (working): %s/%s -> %s/%s", short(p.id), before.Model, before.Effort, execution.Model, execution.Effort)
		return false
	}
	if !claude && !codex {
		reason := "set_model unsupported"
		if agent == "claude" && tui {
			reason = "interactive tui"
		}
		n.logf("assistant %s: live switch skipped (%s): %s/%s -> %s/%s", short(p.id), reason, before.Model, before.Effort, execution.Model, execution.Effort)
		return false
	}
	if key == "" {
		n.logf("assistant %s: live switch skipped (empty procKey): %s/%s -> %s/%s", short(p.id), before.Model, before.Effort, execution.Model, execution.Effort)
		return false
	}
	if key != n.processKey(launcher, execution) {
		n.logf("assistant %s: live switch skipped (procKey mismatch: %s): %s/%s -> %s/%s", short(p.id), n.processKeyDiff(launcher, before, execution), before.Model, before.Effort, execution.Model, execution.Effort)
		return false
	}
	if claude && before.Model != execution.Model {
		targetModel := execution.Model
		if targetModel == "" {
			if l, ok := n.managedLauncher(launcher); ok && l.Model != "" {
				targetModel = l.Model
			}
		}
		wire, err := n.resolveClaudeModelArg(ctx, launcher, targetModel)
		if err != nil || wire == "" {
			n.logf("assistant %s: live switch skipped (wire empty for %q: %v)", short(p.id), execution.Model, err)
			return false // the launcher's default has no name to switch to: a new process starts on it
		}
		if err := p.control(ctx, map[string]any{"subtype": "set_model", "model": wire}); err != nil {
			n.logf("assistant %s: live model switch to %s refused: %v; restarting instead", short(p.id), execution.Model, err)
			return false
		}
	}
	p.mu.Lock()
	p.model.Model, p.model.ExplicitModel, p.model.ModelAliases = execution.Model, execution.ExplicitModel, execution.ModelAliases
	p.model.Effort, p.model.UseEffort = execution.Effort, execution.UseEffort
	p.model.Exec, p.model.supervision = execution.Exec, execution.supervision
	if !execution.supervision {
		p.model.FollowsSetting, p.model.Source = execution.FollowsSetting, execution.Source
	}
	p.model.Fingerprint, p.model.ProcFingerprint = execution.Fingerprint, execution.ProcFingerprint // the hub's includes the model
	model := p.model
	p.mu.Unlock()
	fingerprint := n.executionFingerprint(launcher, model)
	p.mu.Lock()
	p.fingerprint = fingerprint
	p.mu.Unlock()
	n.logf("assistant %s: live switch to %s/%s", short(p.id), execution.Model, execution.Effort)
	return true
}

func sameTurn(a, b modelExecution) bool { return modelswitch.SameTurn(a.Execution, b.Execution) }
