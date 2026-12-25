package node

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A failed Claude turn is recovered before its idle state reaches the manager and the scheduled-run watcher. The
// budget belongs to the conversation, not assistantProc: selecting another model restarts that process.
type assistantTurnRecovery struct {
	retried  map[string]bool // one same-model continuation per model
	used     map[string]bool // models this request has already tried, never selected again
	proc     *assistantProc  // working-status placeholder while a model switch has no registered process
	done     chan struct{}   // non-nil while runAssistantRecovery can still send; cleared after its final state update. Guarded by the shared assistantrecovery.Registry mutex (a cross-generation chain field), not by one Node's mutex.
	running  bool
	finished bool // a result completed while handover still owned the process; adopt must not migrate it
	pending  *assistantPendingFailure
	// launcher and from: what the conversation was asked to run when this chain began; switched: it moved to another
	// model. probeFrom is the first concrete identity of a requested launcher default, captured once for this chain.
	// A switched chain that answers holds the conversation there (assistant_fallback_hold.go). Under Node.mu.
	launcher  string
	from      modelExecution
	probeFrom string
	switched  bool
	// lastResult and lastReset are the most recent failure's words and any recovery time they named, kept so the
	// model-recovery marker (#7824) can say why the chain switched and when the configured model is back.
	lastResult string
	lastReset  *time.Time
	// triedOrder keeps r.used in first-use order for the marker's tried-model list.
	triedOrder []string
	// toolSearchRetried: the turn was resent once in a new process with every tool loaded after its endpoint refused
	// tool search (#10365). Its own budget: the same-model and next-model ones stay as they were.
	toolSearchRetried bool
}

// recoveryReg is the AttachWithTransport table shared by every generation and keeper (#33387); callers hold n.mu and compound sections also take registry.mu (n->reg).
func (n *Node) recoveryReg() *assistantrecovery.Registry[*assistantTurnRecovery] {
	if n.keeper() != nil && n.keeper().recovery != nil {
		return n.keeper().recovery // read-only: the keeper/registry are set before the node serves
	}
	if n.recovery == nil {
		n.recovery = assistantrecovery.NewRegistry[*assistantTurnRecovery]() // hand-built node; callers hold n.mu
	}
	return n.recovery
}

func (n *Node) newAssistantRecovery(id, launcher string, execution modelExecution, key, current, replyModel string) *assistantTurnRecovery {
	r := n.buildAssistantRecovery(id, launcher, execution, key, current, replyModel)
	n.recoveryReg().Set(id, r)
	return r
}

// setTurnRecoveryDone publishes the worker's completion channel. The channel is
// a chain field shared across Node generations (adopt resets it and a new
// generation's worker clears it), so it is guarded by the cross-generation
// Registry mutex rather than the mutex of the Node that spawned the worker.
// Callers hold n.mu and the lock order stays node-mu -> registry-mu.
func setTurnRecoveryDone(reg *assistantrecovery.Registry[*assistantTurnRecovery], r *assistantTurnRecovery, done chan struct{}) {
	reg.Lock()
	r.done = done
	reg.Unlock()
}

// clearTurnRecoveryDone clears r.done only when it still names done, so an
// adopt reset or a newer worker's channel is never removed. The compare and
// clear are one registry critical section. It returns whether this call
// cleared the field.
func clearTurnRecoveryDone(reg *assistantrecovery.Registry[*assistantTurnRecovery], r *assistantTurnRecovery, done chan struct{}) bool {
	reg.Lock()
	defer reg.Unlock()
	if r.done != done {
		return false
	}
	r.done = nil
	return true
}

// turnRecoveryDone snapshots r.done under the registry mutex.
func turnRecoveryDone(reg *assistantrecovery.Registry[*assistantTurnRecovery], r *assistantTurnRecovery) chan struct{} {
	reg.Lock()
	defer reg.Unlock()
	if r == nil {
		return nil
	}
	return r.done
}

// buildAssistantRecovery begins a chain and spends its opening budget without inserting it; the caller stores it (#3788). n.mu held.
func (n *Node) buildAssistantRecovery(id, launcher string, execution modelExecution, key, current, replyModel string) *assistantTurnRecovery {
	r := &assistantTurnRecovery{retried: map[string]bool{}, used: map[string]bool{}, launcher: launcher, from: execution}
	if execution.Model == "" || execution.Model == "default" {
		r.probeFrom = replyModel // an unresolved launcher default may still name its concrete model in message_start
	}
	if current != "" {
		r.used[current] = true
		r.triedOrder = append(r.triedOrder, current)
	}
	if from, l, ok := n.recentFallback(id); ok && l == launcher && !execution.NewModelChoice {
		held := n.fallbacks[id]
		if sameModelChoice(execution, from) || held != nil && sameModelChoice(execution, held.to) {
			r.from = from // what the user's setting asks for, not the fallback a failure there came from
			r.retried[key] = true
		}
	}
	return r
}

// assistantPendingFailure is a new turn result that arrived while its recovery send was still returning. It is not a
// duplicate of the previous result: swallowing it would leave the conversation working forever.
type assistantPendingFailure struct {
	text  string
	kinds []string
}

type assistantRecoveryContextKey struct{}

// assistantModelServiceFailure is an internal error-kind entry: Codex's structured error proved a 429/5xx even when its
// message has no status; not published as TurnErrorKind. The value is assistantrecovery.ModelServiceFailure.
const assistantModelServiceFailure = assistantrecovery.ModelServiceFailure

// assistantRecordKind is an internal error-kind entry: the agent's record classified the turn, so its kind (kinds[0], ""
// for none) is the whole answer on a usage limit and words are not read (#3788). Value: assistantrecovery.RecordKind.
const assistantRecordKind = assistantrecovery.RecordKind

type assistantRecoveryCall struct {
	recovery *assistantTurnRecovery
	restart  bool
}

var (
	errAssistantRecoveryCancelled = errors.New("assistant recovery superseded")
	errAssistantRecoveryTasks     = errors.New("assistant background tasks are running or not explicitly known to be empty")
)

func withAssistantRecovery(ctx context.Context, recovery *assistantTurnRecovery, restart bool) context.Context {
	return context.WithValue(ctx, assistantRecoveryContextKey{}, assistantRecoveryCall{recovery: recovery, restart: restart})
}

func assistantRecoveryOf(ctx context.Context) (*assistantTurnRecovery, bool) {
	call, _ := ctx.Value(assistantRecoveryContextKey{}).(assistantRecoveryCall)
	return call.recovery, call.restart
}

// noteAssistantRecoveryProcess follows the current process through a model replacement. During keeper handover it
// distinguishes a current result from a replaced process's late result; the latter must not overwrite pending work.
func (n *Node) noteAssistantRecoveryProcess(ctx context.Context, p *assistantProc) {
	recovery, _ := assistantRecoveryOf(ctx)
	if recovery == nil || p == nil {
		return
	}
	n.mu.Lock()
	if n.recoveryReg().Lookup(p.id) == recovery {
		recovery.proc = p
	}
	n.mu.Unlock()
}

// The pure rules are the single source in assistantrecovery; these root aliases keep existing call sites and tests.
var (
	assistantModelRouteUnavailable = assistantrecovery.ModelRouteUnavailable
	assistantRecoverable           = assistantrecovery.Recoverable
	resolvedAssistantDefault       = assistantrecovery.ResolvedDefault
	modelRecoveryIsOriginal        = assistantrecovery.IsOriginal
	modelRecoveryTargetsModel      = assistantrecovery.TargetsModel
)

// recoverySwitched: conversation id's chain has moved it to another model.
func (n *Node) recoverySwitched(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	r := n.recoveryReg().Lookup(id)
	return r != nil && r.switched
}

// claudeResultKinds reads what the transcript says of the just-ended failed turn (transcript.claudeErrorKind): a result
// carries only text, a usage-limit text need not say "usage limit" (#3495), and not every such text is one (#3788). A turn
// Claude continues alone after the reset counts as a usage limit (typing would cancel it); a turn error brings
// assistantRecordKind. Read fresh, not the list cache that holds a growing transcript's meta for seconds.
func (n *Node) claudeResultKinds(id string) []string {
	path := n.transcriptPath(id)
	if path == "" {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	f := readQuickMeta(path, st).turnErr
	gatewayQuota := false
	taskExecution := false
	if f.kind == proto.TurnErrorUsageLimit && f.text != "" && assistantwire.GatewayQuotaText(f.text) {
		gatewayQuota = true
		if st, _ := n.state.get(id); st.TaskExecution {
			taskExecution = true // only strict tasks own a bounded same-model retry
		}
	}
	return nodeassistant.W122ResultKinds(f.resumes, f.text, f.kind, gatewayQuota, taskExecution)
}

// clearAssistantRecovery ends p's chain on a result that needs no recovery. answered: the turn succeeded, so a chain
// that had moved to another model holds the conversation on it (assistant_fallback_hold.go).
func (n *Node) clearAssistantRecovery(p *assistantProc, answered bool) {
	if p == nil || p.id == "" {
		return
	}
	p.mu.Lock()
	launcher, model := p.launcher, p.model
	p.mu.Unlock()
	n.mu.Lock()
	if n.recoveryClosed && n.processes.Session(p.id) != p {
		reg := n.recoveryReg()
		reg.Lock()
		if r := reg.Table()[p.id]; r != nil && (r.proc == nil || r.proc == p) {
			r.finished = true // the result handler may clear busy only after adopt has inspected it
		}
		reg.Unlock()
		owner := p.ownerOr(n)
		n.mu.Unlock()
		if owner != n { // the result handler read the old owner before adoption; finish on the current one
			owner.clearAssistantRecovery(p, answered)
		}
		return
	}
	needPersist := false
	var completed *assistantTurnRecovery
	if n.processes.Session(p.id) == p { // a replaced process's late result cannot clear its replacement's recovery
		r, _ := n.recoveryReg().Pop(p.id)
		completed = r
		if answered && r != nil && r.switched && r.launcher == launcher { // side effects stay under n.mu (n.mu->state.mu)
			if r.from.Model == model.Model {
				needPersist = n.releaseModelRecoveryLocked(p.id, r.from.Model)
			}
			n.holdFallback(p.id, launcher, r.from, model) // after any release: a configured answer keeps the sticky hold (#3788)
		}
	}
	n.mu.Unlock()
	p.mu.Lock()
	if completed != nil && p.turnRecovery == completed {
		p.turnRecovery = nil // the next queued turn must not inherit the finished turn's chain
	}
	p.mu.Unlock()
	if needPersist {
		n.persistModelRecovery(p.id)
		n.notifySessions()
	}
}

// cancelAssistantRecovery lets a user's newer message take over and releases the old turn's held busy flag, so a newer
// send refused before delivery does not leave the conversation working forever. No idle event is published: a successful
// send marks itself working, a refused one returns to its caller. A delivered recovery turn is answering (its busy is the
// process's own); clearing it would restart the process mid-answer (#3495).
func (n *Node) cancelAssistantRecovery(id string) {
	if id == "" {
		return
	}
	n.mu.Lock()
	reg := n.recoveryReg()
	r := reg.Lookup(id)
	held := r != nil && (r.running || r.pending != nil)
	p := n.processes.Session(id)
	if r != nil && p != nil {
		p.mu.Lock()
		p.turnRecovery = r // cancellation of the map entry does not rewrite this process's busy turn
		p.mu.Unlock()
	}
	reg.Delete(id)
	n.mu.Unlock()
	if held && p != nil {
		p.mu.Lock()
		p.busy = false
		p.mu.Unlock()
	}
}

// recoverAssistantResult reserves this model's same-model retry or, after it fails, a move to the next model. True keeps
// the turn working: publishing the error now would let a scheduled run fail and rerun the task before recovery ends.
func (n *Node) recoverAssistantResult(p *assistantProc, failed bool, result string, kinds ...string) bool {
	return n.recoverAssistantResultFor(p, nil, failed, result, kinds...)
}

// recoverAssistantResultFor optionally requires the recovery that captured a pending result to still own the session.
// That identity check prevents a result delayed by process replacement from restarting a turn the user has cancelled.
func (n *Node) recoverAssistantResultFor(p *assistantProc, expected *assistantTurnRecovery, failed bool, result string, kinds ...string) bool {
	if proto.IsExternalLauncher(p.launcher) {
		return false // an explicit adapter pick never enters automatic model recovery
	}
	// A model the chain switched to that the gateway lacks was the recovery's pick: spent, remembered for the launcher,
	// and the chain moves on (#4283, #5234). A user-picked model stays theirs unless it answered within the hour, when
	// the gateway only failed momentarily (#5234). Predicates live in the node-free assistantrecovery core; here are the
	// lock reads and side effects (tool-search memory, budgets, goroutine).
	unavailable := failed && assistantModelRouteUnavailable(result) && n.recoverySwitched(p.id)
	p.mu.Lock()
	executionProtected := strictProtectedExecution(p.model)
	strict := p.model.Strict
	replyModel := p.replyModel
	repliedAt := p.repliedAt
	agent := p.agent
	toolSearchForceOff := p.toolSearch.forceOff
	p.mu.Unlock()
	v, stop, toolSearchRemembered := nodeassistant.W122FailureVerdict(w122RecoveryDeps{n}, p.id, p.launcher, p.model.Model, p.endpoint,
		result, failed, unavailable, executionProtected, strict, toolSearchForceOff, agent, replyModel, repliedAt, kinds)
	if toolSearchRemembered {
		// The endpoint refused Claude Code's tool search (#10365): the rule remembered it for the launcher/model, so
		// the next start loads every tool and the turn is resent once in such a process; refused again, the turn ends.
		n.logger.Printf("assistant %s: %s refused tool search for model %q: remembered, its next start loads every tool", short(p.id), p.launcher, p.model.Model)
	}
	if stop {
		// Deferral: ordinary service failures go to the manager's durable scheduler; strict task turns keep their
		// bounded same-model retry here. Protected/Stop verdicts belong to the owner's durable wait path.
		return false
	}
	ordinary := v.Ordinary()
	unavailable = v.Unavailable()
	toolSearch := v.ToolSearch()
	p.mu.Lock()
	if p.manual || p.compacting {
		p.mu.Unlock()
		return false
	}
	launcher, cwd, execution := p.launcher, p.cwd, p.model
	replyModel = p.replyModel
	busy, turnRecovery := p.busy, p.turnRecovery
	key := execution.Model // the launcher's default stays one budget even when its concrete name arrives on a later attempt
	current := key
	if current == "" {
		current = replyModel // used only to locate that default in the launcher's ordered list
	}
	p.mu.Unlock()

	n.mu.Lock()
	reg := n.recoveryReg()
	r := reg.Lookup(p.id)
	if busy && turnRecovery != nil && (expected == nil || turnRecovery == expected) {
		// The busy process's own chain is authoritative even if a newer request has already entered the map.
		r = turnRecovery
	}
	if n.recoveryClosed {
		owner := p.ownerOr(n)
		if owner != n { // a result that read the old owner just before adoption continues on the new one
			n.mu.Unlock()
			return owner.recoverAssistantResultFor(p, expected, failed, result, kinds...)
		}
		if assistantRecoveryGapGate != nil {
			assistantRecoveryGapGate()
		} // test seam: adopt runs in the owner-read/adoption-lock gap
		// Publish a gap failure atomically with adopt's claim under the same k.mu -> reg.mu order (#33387, W5-5).
		keeper := n.keeper()
		if keeper != nil {
			keeper.mu.Lock()
		}
		// Recheck under k.mu: adopt binds the new owner there; forward instead of parking a failure its snapshot passed (#33387 W5-5b).
		if owner = p.ownerOr(n); owner != n {
			if keeper != nil {
				keeper.mu.Unlock()
			}
			n.mu.Unlock()
			return owner.recoverAssistantResultFor(p, expected, failed, result, kinds...)
		}
		reg.Lock()
		release := func() {
			reg.Unlock()
			if keeper != nil {
				keeper.mu.Unlock()
			}
			n.mu.Unlock()
		}
		table := reg.Table()
		r = table[p.id] // under reg: adopt may have migrated the entry since the unlocked lookup
		if busy && turnRecovery != nil && (expected == nil || turnRecovery == expected) {
			r = turnRecovery
		}
		if r != nil && r.probeFrom == "" && (r.from.Model == "" || r.from.Model == "default") &&
			(execution.Model == "" || execution.Model == "default") {
			r.probeFrom = replyModel
		}
		if r == nil {
			// Start the budget for the keeper to carry (#3495) only while adopt will see it.
			carries := keeper != nil && keeper.sessions.Has(p.id, p)
			if expected != nil || n.processes.Session(p.id) != p && !carries {
				release()
				return false
			}
			r = n.buildAssistantRecovery(p.id, launcher, execution, key, current, replyModel)
		}
		if (expected != nil && r != expected) || (r.proc != nil && r.proc != p) {
			release()
			return false
		}
		table[p.id] = r
		r.pending = &assistantPendingFailure{text: result, kinds: kinds}
		nodeassistant.W122RecordFailureResult(r, result)
		r.finished = false
		r.proc = p
		release()
		p.mu.Lock()
		p.busy = true
		p.mu.Unlock()
		return true
	}
	if r != nil && r.probeFrom == "" && (r.from.Model == "" || r.from.Model == "default") &&
		(execution.Model == "" || execution.Model == "default") {
		r.probeFrom = replyModel // a retry may be the first attempt that names the concrete launcher default
	}
	if n.processes.Session(p.id) != p || (expected != nil && r != expected) {
		n.mu.Unlock()
		return false
	}
	if r == nil {
		r = n.buildAssistantRecovery(p.id, launcher, execution, key, current, replyModel)
	}
	reg.Set(p.id, r)
	r.proc = p
	if r.running {
		r.pending = &assistantPendingFailure{text: result, kinds: kinds}
		nodeassistant.W122RecordFailureResult(r, result)
		n.mu.Unlock()
		p.mu.Lock()
		p.busy = true
		p.mu.Unlock()
		return true
	}
	toolSearchRetry, stop, same := nodeassistant.W122PrepareRetry(w122RecoveryDeps{n}, r, p.launcher, result,
		unavailable, ordinary, toolSearch, execution.Strict, key, current, replyModel)
	if stop {
		n.mu.Unlock()
		return false
	}
	done := make(chan struct{})
	setTurnRecoveryDone(reg, r, done)
	n.mu.Unlock()
	if toolSearchRetry {
		// The same model in a new process (runAssistantRecovery restarts a stale one); no other budget spent.
		p.mu.Lock()
		p.busy = true
		p.mu.Unlock()
		n.logger.Printf("assistant %s: resent once with every tool loaded", short(p.id))
		go func() {
			defer func() {
				clearTurnRecoveryDone(reg, r, done)
				close(done)
			}()
			n.runAssistantRecovery(p, r, launcher, cwd, execution, current, true)
		}()
		return true
	}

	if unavailable {
		n.clearStalePersistedModel(p.id, launcher, key)
		if replyModel != "" && replyModel != key {
			n.clearStalePersistedModel(p.id, launcher, replyModel)
		}
	}

	p.mu.Lock()
	p.busy = true // before the goroutine can finish: the caller must never overwrite an already-published final idle
	p.mu.Unlock()
	go func() {
		defer func() {
			clearTurnRecoveryDone(reg, r, done)
			close(done)
		}()
		n.runAssistantRecovery(p, r, launcher, cwd, execution, current, same)
	}()
	return true
}

// nextAssistantModel shells to assistantrecovery.NextModel (pure ordering/fit/preference); the root assistantFit supplies inputs.
func nextAssistantModel(list proto.LauncherModels, current string, used map[string]bool, fit assistantFit) (string, bool) {
	return assistantrecovery.NextModel(list, current, used, assistantrecovery.NewFit(fit.need, fit.prefer, fit.windows))
}

// assistantRecoveryModels is launchers.models, replaced by deterministic tests without a CLI or model call.
var assistantRecoveryModels = func(ctx context.Context, n *Node, launcher string) (proto.LauncherModels, error) {
	return n.launcherModels(withLauncherPurpose(ctx, "assistant"), launcher, "", false)
}

// assistantRecoverySend is the ordinary assistantSend recovery path, replaceable by a deterministic process handoff test.
var assistantRecoverySend func(context.Context, *Node, *assistantProc, string, string, modelExecution) error

// assistantRecoveryGapGate is a test seam in the closed branch between the owner read and the adoption lock (#33387 W5-5b).
var assistantRecoveryGapGate func()

func init() {
	assistantRecoverySend = sendAssistantRecovery
}

func sendAssistantRecovery(ctx context.Context, n *Node, p *assistantProc, launcher, cwd string, execution modelExecution) error {
	execution.OriginDecisionRequired = true
	if execution.supervision {
		ctx = context.WithValue(ctx, supervisionDeliveryKey{}, true)
	}
	_, err := n.assistantSend(ctx, p.id, cwd, launcher, prompts.RenderModelRetry(), nil, "", "", execution)
	return err
}

func (n *Node) runAssistantRecovery(p *assistantProc, r *assistantTurnRecovery, launcher, cwd string, execution modelExecution, current string, same bool) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	executionProtected := strictProtectedExecution(execution)
	sent, err := nodeassistant.W122RunRecovery(w122RecoveryDeps{n}, r, ctx, p.id, launcher,
		&execution.Execution, current, same, executionProtected,
		func() error {
			restart := !same || n.toolSearchStale(p) || n.categoriesStale(p, cwd)
			return assistantRecoverySend(withAssistantRecovery(ctx, r, restart), n, p, launcher, cwd, execution)
		},
		func() { n.finishAssistantRecovery(p, r) },
	)
	if !sent {
		return
	}
	var pending *assistantPendingFailure
	var currentProc *assistantProc
	n.mu.Lock()
	if n.recoveryReg().Lookup(p.id) == r {
		r.running = false
		pending, r.pending = r.pending, nil
		currentProc = n.processes.Session(p.id)
	}
	n.mu.Unlock()
	if err == nil {
		if pending != nil {
			// A model switch replaces assistantProc. Its first result may already be pending when the send returns;
			// retry that current process, not the old process that started this recovery attempt.
			if currentProc != nil && n.recoverAssistantResultFor(currentProc, r, true, pending.text, pending.kinds...) {
				return
			}
			if currentProc == nil {
				currentProc = p
			}
			n.finishAssistantRecovery(currentProc, r)
		}
		return
	}
	n.logger.Printf("assistant %s: model recovery did not start: %v", p.id[:8], err)
	if currentProc == nil {
		currentProc = p
	}
	n.finishAssistantRecovery(currentProc, r)
}

// finishAssistantRecoveryOnExit waits for an in-flight send before treating exit as final: a failed starter may be
// replaced by assistantSend's missing-command retry, so its old exit must not clear the replacement's recovery.
func (n *Node) finishAssistantRecoveryOnExit(p *assistantProc, r *assistantTurnRecovery) {
	defer n.execution().Writes().Take(p.id)()
	n.mu.Lock()
	current := n.processes.Session(p.id)
	valid := n.recoveryReg().Lookup(p.id) == r
	n.mu.Unlock()
	if valid && current == nil {
		n.finishAssistantRecovery(p, r)
	} else if !valid { // cancelled meanwhile (a Stop): the exit is the last word, as without a recovery (#3495)
		n.emitDelta(p.id, "")
		n.notifySessions()
	}
}

// finishAssistantRecovery publishes the exhausted or undeliverable recovery's final idle state. Its transcript keeps
// the original upstream error; the scheduled-run watcher can fail only now, not between two recovery attempts.
func (n *Node) finishAssistantRecovery(p *assistantProc, r *assistantTurnRecovery) {
	n.mu.Lock()
	current := n.processes.Session(p.id) == p
	exhausted, lastResult, lastReset, tried, routeFailure := nodeassistant.W122FinishDecision(r)
	ok := n.recoveryReg().DeleteIf(p.id, func(v *assistantTurnRecovery) bool { return v == r },
		func(v *assistantTurnRecovery) { v.running = false }) // an exhausted chain leaves no bookkeeping behind
	n.mu.Unlock()
	if !ok {
		return
	}
	if exhausted {
		// A switched chain keeps From/To; a tool-search-only resend (#10365) records none (the hub words it itself).
		n.recordRecoveryExhausted(p.id, ModelRecoveryReason(lastResult), lastReset, tried)
	}
	if routeFailure {
		n.handleModelRouteFailureForced(p, lastResult, true)
	}
	if current {
		p.mu.Lock()
		p.busy = false
		p.lastActive = time.Now()
		if p.turnRecovery == r {
			p.turnRecovery = nil
		}
		p.mu.Unlock()
	}
	n.emitDelta(p.id, "")
	n.notifySessions()
}

// handleModelRouteFailure clears a stale persisted/recovery-selected model from sessionState on model_not_found/route so
// later turns fall back to the launcher default instead of repeating the failure (#15622); an explicit per-turn pick stays.
func (n *Node) handleModelRouteFailure(p *assistantProc, result string) {
	n.handleModelRouteFailureForced(p, result, false)
}

func (n *Node) handleModelRouteFailureForced(p *assistantProc, result string, forceFromRecovery bool) {
	if p == nil || p.id == "" || !assistantModelRouteUnavailable(result) {
		return
	}
	p.mu.Lock()
	launcher := p.launcher
	model := p.model.Model
	persisted := p.model.PersistedModel
	fromRecovery := forceFromRecovery || p.model.FromRecovery
	p.mu.Unlock()
	if model == "" {
		return
	}
	st, ok := n.state.get(p.id)
	session := nodeassistant.W122NewModelSession(ok, st.Launcher, st.ModelFromRecovery, st.ModelRecovery)
	nodeassistant.W122HandleRouteFailure(w122RecoveryDeps{n}, p.id, launcher, model, persisted, fromRecovery, session)
}

// noteModelRouteUnavailable records model (and its resolved gateway arg, if any) as unavailable on launcher and drops
// any active fallback hold targeting that failing model.
func (n *Node) noteModelRouteUnavailable(id, launcher, model string) {
	nodeassistant.W122NoteRouteUnavailable(w122RecoveryDeps{n}, id, launcher, model)
}

// clearStalePersistedModel clears session id's persisted Model when it still names badModel on launcher, resetting
// ModelFingerprint to "launcher-default" so the next turn starts cleanly on the launcher's default model.
func (n *Node) clearStalePersistedModel(id, launcher, badModel string) bool {
	if id == "" || badModel == "" || n.state == nil {
		return false
	}
	cleared := false
	n.state.update(id, func(v *sessionState) bool {
		if !nodeassistant.W122StalePersistedMatch(v.Model, v.Launcher, badModel, launcher) {
			return false
		}
		v.Model = ""
		v.ModelEffort = ""
		v.ModelFingerprint = "launcher-default"
		v.ModelFromRecovery = false
		cleared = true
		return true
	})
	return cleared
}

// sanitizePersistedModel resets a persisted sessionState.Model to the launcher default when reuse would trap the
// conversation on a stale/unavailable/recovery-selected model (#15622). Explicit per-turn choices never reach it.
func (n *Node) sanitizePersistedModel(ctx context.Context, id, launcher string, st sessionState, execution *modelExecution, crossEngine, followsSetting bool, callerEffort string) {
	nodeassistant.W122SanitizePersistedModel(w122RecoveryDeps{n}, ctx, id, launcher,
		st.ModelFromRecovery, st.ModelRecovery, &execution.Execution, crossEngine, followsSetting, callerEffort)
}

// persistedModelAvailableOnLauncher reports whether a persisted model is valid for launcher without spawning a CLI
// probe. The pure matching rules live in assistantrecovery.PersistedModelAvailable; this shell supplies the Node
// lookups.
func (n *Node) persistedModelAvailableOnLauncher(ctx context.Context, launcher, model string, requireKnown bool) bool {
	return assistantrecovery.PersistedModelAvailable(ctx, launcher, model, requireKnown,
		n.managedLauncher, n.resolveClaudeModelArg, n.cachedLauncherModels, managedConfiguredModels)
}

// managedConfiguredModels is the node shell for the pure configured-model identity set; providerEnv stays in the
// launcher environment layer and is injected.
func managedConfiguredModels(l proto.ManagedLauncher) map[string]bool {
	return assistantrecovery.ManagedConfiguredModels(l, providerEnv)
}

func (n *Node) cachedLauncherModels(name, agent string) (proto.LauncherModels, bool) {
	fp := n.catalogFingerprint(name)
	candidates := []string{agent}
	if agent == "" {
		candidates = []string{"claude", "codex"}
	}
	launcherModelsCache.Lock()
	defer launcherModelsCache.Unlock()
	for _, a := range candidates {
		if a == "" {
			continue
		}
		key := n.home + "\x00" + name + "\x00" + a + "\x00" + fp
		if at, ok := launcherModelsCache.at[key]; ok && time.Since(at) < launcherModelsStale {
			return launcherModelsCache.got[key], true
		}
	}
	return proto.LauncherModels{}, false
}

// w122RecoveryDeps adapts Node state to the assistant package's recovery
// rules ports. W122* methods only convert fields/root types; locking and the
// recovery registry stay on the Node side.
type w122RecoveryDeps struct{ n *Node }

func (d w122RecoveryDeps) W122Lock()   { d.n.mu.Lock() }
func (d w122RecoveryDeps) W122Unlock() { d.n.mu.Unlock() }
func (d w122RecoveryDeps) W122Logf(format string, args ...any) {
	d.n.logger.Printf(format, args...)
}

func (d w122RecoveryDeps) W122ModelUnavailable(launcher, model string) bool {
	return d.n.isModelUnavailable(launcher, model)
}
func (d w122RecoveryDeps) W122ClaudeArg(launcher, model string) string {
	return d.n.claudeModelArg(launcher, model)
}
func (d w122RecoveryDeps) W122AssistantAgent(ctx context.Context, launcher string) (string, error) {
	return d.n.assistantAgent(ctx, launcher)
}
func (d w122RecoveryDeps) W122ResolveClaudeArg(ctx context.Context, launcher, model string) (string, error) {
	return d.n.resolveClaudeModelArg(ctx, launcher, model)
}
func (d w122RecoveryDeps) W122PersistedAvailable(ctx context.Context, launcher, model string, requireKnown bool) bool {
	return d.n.persistedModelAvailableOnLauncher(ctx, launcher, model, requireKnown)
}

func (d w122RecoveryDeps) W122NoteUnavailable(launcher, model string) {
	d.n.noteUnavailable(launcher, model)
}
func (d w122RecoveryDeps) W122DeleteFallbackIfModel(id, launcher, model string) {
	if f := d.n.fallbacks[id]; f != nil && f.launcher == launcher && f.to.Model == model {
		delete(d.n.fallbacks, id)
	}
}
func (d w122RecoveryDeps) W122ClearStale(id, launcher, model string) bool {
	return d.n.clearStalePersistedModel(id, launcher, model)
}

// W122ModelRecovery/W122Put/W122Notify back the same-package marker helpers
// without routing through the extracted root forwards.
func (d w122RecoveryDeps) W122ModelRecovery(id string) *proto.ModelRecovery {
	return d.n.modelRecovery(id)
}
func (d w122RecoveryDeps) W122Put(id string, r *proto.ModelRecovery) {
	d.n.putModelRecovery(id, r)
}
func (d w122RecoveryDeps) W122Notify() { d.n.notifySessions() }

func (d w122RecoveryDeps) W122Protected(id string) bool { return d.n.recoveryProtected(id) }
func (d w122RecoveryDeps) W122NoteToolSearchRefused(launcher, model, endpoint string) bool {
	return d.n.noteToolSearchRefused(launcher, model, endpoint)
}
func (d w122RecoveryDeps) W122RecoveryFrom(id string) (modelswitch.Execution, bool) {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	if cur := d.n.recoveryReg().Lookup(id); cur != nil {
		return cur.from.Execution, true
	}
	return modelswitch.Execution{}, false
}
func (d w122RecoveryDeps) W122Models(ctx context.Context, launcher string) (proto.LauncherModels, error) {
	return assistantRecoveryModels(ctx, d.n, launcher)
}
func (d w122RecoveryDeps) W122MarkUnavailableUsed(launcher string, used map[string]bool) {
	d.n.markUnavailableUsed(launcher, used)
}
func (d w122RecoveryDeps) W122FallbackFit(ctx context.Context, id, launcher string, list proto.LauncherModels, configured, current string) (int, int, map[string]int) {
	fit := d.n.assistantFallbackFit(ctx, id, launcher, list, configured, current)
	return fit.need, fit.prefer, fit.windows
}

// w122RecoveryTurn ports the chain fields the send worker reads and updates.
func (r *assistantTurnRecovery) W122RecoveryUsed() map[string]bool { return r.used }
func (r *assistantTurnRecovery) W122RecoveryFromModel() string     { return r.from.Model }
func (r *assistantTurnRecovery) W122RecoveryFromExecution() modelswitch.Execution {
	return r.from.Execution
}
func (r *assistantTurnRecovery) W122RecoveryTriedOrder() []string { return r.triedOrder }
func (r *assistantTurnRecovery) W122RecoveryAppendTried(model string) {
	r.triedOrder = append(r.triedOrder, model)
}
func (r *assistantTurnRecovery) W122RecoveryProbeFrom() string { return r.probeFrom }
func (r *assistantTurnRecovery) W122RecoverySetProbeFrom(model string) {
	r.probeFrom = model
}
func (r *assistantTurnRecovery) W122RecoverySetSwitched()             { r.switched = true }
func (r *assistantTurnRecovery) W122RecoveryLastResult() string       { return r.lastResult }
func (r *assistantTurnRecovery) W122RecoveryLastReset() *time.Time    { return r.lastReset }
func (r *assistantTurnRecovery) W122RecoveryRetried() map[string]bool { return r.retried }
func (r *assistantTurnRecovery) W122RecoveryToolSearchRetriedPtr() *bool {
	return &r.toolSearchRetried
}
func (r *assistantTurnRecovery) W122RecoveryToolSearchRetried() bool   { return r.toolSearchRetried }
func (r *assistantTurnRecovery) W122RecoverySwitched() bool            { return r.switched }
func (r *assistantTurnRecovery) W122RecoverySetRunning(v bool)         { r.running = v }
func (r *assistantTurnRecovery) W122RecoverySetLastResult(v string)    { r.lastResult = v }
func (r *assistantTurnRecovery) W122RecoverySetLastReset(t *time.Time) { r.lastReset = t }
