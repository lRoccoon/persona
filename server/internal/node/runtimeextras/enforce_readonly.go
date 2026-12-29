package runtimeextras

import (
	"cmp"
	"context"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/proto"
)

const agyAgentID = "agy"

// IsExternalEnforcedReadonlyAgent reports whether an agent family is outside the built-in CLI families and can
// enforce a read-only boundary in its own runtime.
func IsExternalEnforcedReadonlyAgent(agent string) bool {
	return agent != "" && agent != "claude" && agent != "codex" && agent != "cursor"
}

// IsBuiltinEnforcedReadonlyAgent reports the connection families that never expose the generic external runtime
// enforcement contract, including an empty agent before the runtime identity is known.
func IsBuiltinEnforcedReadonlyAgent(agent string) bool {
	return agent == "" || agent == "claude" || agent == "codex" || agent == "cursor"
}

// IsExternalEnforcedReadonlyRuntime reports whether a runtime connection is outside the built-in engine set and
// belongs to an external agent family.
func IsExternalEnforcedReadonlyRuntime(runtimeID, helloAgent string, isEngine bool) bool {
	return !isEngine && IsExternalEnforcedReadonlyAgent(cmp.Or(helloAgent, runtimeID))
}

// SupportsEnforcedReadonly evaluates one connection's advertised read-only enforcement capability. The connection's
// own agent family is authoritative; a launcher alias cannot project a different built-in or Antigravity family.
func SupportsEnforcedReadonly(runtimeID, helloAgent, launcherAgent, daemon string, remoteAgent, capEnforceReadonly, isEngine, agySandboxSupported bool) bool {
	if daemon != "" || remoteAgent || !capEnforceReadonly || isEngine {
		return false
	}
	connAgent := cmp.Or(helloAgent, runtimeID)
	if !IsExternalEnforcedReadonlyAgent(connAgent) {
		return false
	}
	agent := connAgent
	if launcherAgent != "" {
		if !compatibleLauncherAgent(connAgent, launcherAgent) {
			return false
		}
		agent = launcherAgent
	}
	if agent == agyAgentID {
		return agySandboxSupported
	}
	return true
}

// SupportsNegotiatedEnforcedReadonly adds handshake truthfulness on top of SupportsEnforcedReadonly: once a
// connection completed runtime.hello, it may claim or accept enforced read-only only when that handshake actually
// negotiated the enforce_readonly feature (and delivered an OS sandbox for Antigravity).
func SupportsNegotiatedEnforcedReadonly(runtimeID, helloAgent, launcherAgent, daemon string, remoteAgent, capEnforceReadonly, isEngine, agySandboxSupported, checkNegotiated, enforceReadonlySent, agySandboxSent bool) bool {
	if checkNegotiated {
		if !enforceReadonlySent {
			return false
		}
		if cmp.Or(launcherAgent, helloAgent, runtimeID) == agyAgentID && !agySandboxSent {
			return false
		}
	}
	return SupportsEnforcedReadonly(runtimeID, helloAgent, launcherAgent, daemon, remoteAgent, capEnforceReadonly, isEngine, agySandboxSupported)
}

func compatibleLauncherAgent(connAgent, launcherAgent string) bool {
	if connAgent == agyAgentID {
		return launcherAgent == agyAgentID
	}
	if launcherAgent == agyAgentID || !IsExternalEnforcedReadonlyAgent(launcherAgent) {
		return false
	}
	return true
}

// LauncherIdentity resolves a launcher name to its advertised agent and whether the launcher is known.
func LauncherIdentity(launcher, connAgent, runtimeID, helloLauncher string, count int, launcherAt func(int) (string, string)) (string, bool) {
	if launcher == "" {
		launcher = helloLauncher
		if launcher == "" && count > 0 {
			launcher, _ = launcherAt(0)
		}
	}
	if launcher == "" {
		return connAgent, true
	}
	if count == 0 && IsBuiltinEnforcedReadonlyAgent(connAgent) {
		return connAgent, launcher == connAgent || launcher == runtimeID
	}
	for i := 0; i < count; i++ {
		name, agent := launcherAt(i)
		if name == launcher {
			return cmp.Or(agent, connAgent), true
		}
	}
	return connAgent, false
}

// LauncherSupports reports whether a named launcher's agent satisfies the connection's readonly capability.
func LauncherSupports(launcher string, count int, launcherAt func(int) (string, string), supports func(string) bool) bool {
	for i := 0; i < count; i++ {
		name, agent := launcherAt(i)
		if name == launcher {
			return supports(agent)
		}
	}
	return false
}

// EnforceReadonlyRequested combines an explicit start request with a sticky read-only binding and a dispatch mark.
func EnforceReadonlyRequested(explicit, resumeBound, resumeDispatch bool) bool {
	return explicit || resumeBound || resumeDispatch
}

// ReadonlyRuntimeBinding returns the runtime ID that owns an enforced-readonly start.
func ReadonlyRuntimeBinding(enforce bool, runtimeID string) string {
	if enforce {
		return runtimeID
	}
	return ""
}

// ReadonlyInteractionNeeded reports whether a permission or plan interaction must enter the server-side read-only
// gate. A sticky binding applies even after the connection's advertised family changes.
func ReadonlyInteractionNeeded(permissionOrPlan bool, enforcedRuntime string, metaEnforceReadonly, sessionDispatch, assistantDispatch, familyEnforced bool) bool {
	if !permissionOrPlan {
		return false
	}
	if enforcedRuntime != "" {
		return true
	}
	return familyEnforced && (metaEnforceReadonly || sessionDispatch || assistantDispatch)
}

// UseOSReadonlySandbox narrows OS-sandbox evaluation to an agy session with durable evidence that the actual start
// and current handshake delivered a non-empty sandbox. An existing binding must already carry that evidence; a
// later family rename or handshake cannot upgrade an old binding.
func UseOSReadonlySandbox(agent, runtimeID, enforcedRuntime string, persistedOSSandbox, connSandboxSent, supported bool) bool {
	return agent == agyAgentID && runtimeID == agyAgentID && enforcedRuntime == agyAgentID &&
		persistedOSSandbox && connSandboxSent && supported
}

// EnforceRuntimeDispatchReadonly reports whether a call must carry read-only enforcement. A session bound to a
// runtime keeps enforcement on a later connection even when its current family no longer qualifies.
func EnforceRuntimeDispatchReadonly(enforcedRuntime string, dispatchReadonly, familyEnforced bool) bool {
	if enforcedRuntime != "" {
		return true
	}
	return dispatchReadonly && familyEnforced
}

// MergeBinding preserves the first non-empty sticky runtime binding.
func MergeBinding(dst *string, incoming string) {
	if dst != nil && *dst == "" {
		*dst = incoming
	}
}

// BindRuntimeID records the first runtime ID and reports whether the binding changed.
func BindRuntimeID(dst *string, runtimeID string) bool {
	if dst == nil || runtimeID == "" || *dst != "" {
		return false
	}
	*dst = runtimeID
	return true
}

// BindReadonlyStart marks a state read-only and records its runtime and optional launcher/cwd fallbacks.
func BindReadonlyStart(dispatchReadonly *bool, enforcedRuntime, launcher, cwd *string, runtimeID, fallbackLauncher, fallbackCwd string) bool {
	changed := false
	if runtimeID != "" && dispatchReadonly != nil && !*dispatchReadonly {
		*dispatchReadonly = true
		changed = true
	}
	if BindRuntimeID(enforcedRuntime, runtimeID) {
		changed = true
	}
	if launcher != nil && *launcher == "" && fallbackLauncher != "" {
		*launcher = fallbackLauncher
		changed = true
	}
	if cwd != nil && *cwd == "" && fallbackCwd != "" {
		*cwd = fallbackCwd
		changed = true
	}
	return changed
}

// ReadonlyStartDecision normalizes a start request. enforce asks the caller to mark the session read-only; reject
// asks it to fail closed when the runtime cannot enforce the boundary.
func ReadonlyStartDecision(agent string, isEngine, requested, familyEnforced, resumeBound, shell, discoveredWrapper, launcherSupported bool) (enforce, reject bool) {
	if !requested {
		return false, false
	}
	if agent == agyAgentID && !isEngine {
		if shell || discoveredWrapper || !launcherSupported {
			return false, true
		}
		return true, false
	}
	if !familyEnforced && !resumeBound {
		return false, false
	}
	if shell || !launcherSupported || isEngine {
		return false, true
	}
	return true, false
}

// ResolveReadonlyStart combines the explicit/resume request, launcher identity, host family and capability checks
// into the request, enforcement and rejection decisions for one start.
func ResolveReadonlyStart(
	explicit, resumeBound, resumeDispatch, replay, isEngine, daemon,
	launcherNonEmpty, launcherKnown, launcherSupported bool,
	mode string, capsReadonly bool,
	connAgent, launcherAgent, requestedLauncher, boundLauncher string,
	familyEnforced, shell, discoveredWrapper bool,
) (want, enforce, reject bool) {
	want = replay || EnforceReadonlyRequested(explicit, resumeBound, resumeDispatch)
	if ReadonlyLauncherRejected(
		want, resumeBound, isEngine, daemon, launcherNonEmpty, launcherKnown, launcherSupported,
		mode, capsReadonly, connAgent, launcherAgent, requestedLauncher, boundLauncher,
	) {
		return want, false, true
	}
	enforce, reject = ReadonlyStartDecision(
		connAgent, isEngine, want, familyEnforced, resumeBound, shell, discoveredWrapper, launcherSupported,
	)
	return want, enforce, reject
}

// ResumeRoute classifies the owner-based resume path. "bound" uses the sticky runtime binding; "owner" accepts a
// known external owner for an explicit or dispatch read-only resume. Empty means the caller may try discovery.
func ResumeRoute(enforcedRuntime string, knownOwner, explicit, dispatchReadonly, familyEnforced bool) string {
	if enforcedRuntime != "" {
		return "bound"
	}
	if knownOwner && (explicit || dispatchReadonly) && familyEnforced {
		return "owner"
	}
	return ""
}

// ReadonlyResumeHostAllowed checks an explicit host against the sticky runtime binding. A dedicated agy host only
// resumes agy bindings; an exclusive engine host (Paseo/Cindy/T3 Code) only resumes a binding of that same engine.
// Terminal hosts (herdr/orca/...) keep allowing external runtimes because the actual pane/ownership checks below
// reject a real agy pane or a conflicting owner.
func ReadonlyResumeHostAllowed(host, enforcedRuntime string, exclusiveEngineHost bool) bool {
	if host == "" || enforcedRuntime == "" {
		return true
	}
	if host == proto.HostAgy && enforcedRuntime != agyAgentID {
		return false
	}
	if exclusiveEngineHost && enforcedRuntime != host {
		return false
	}
	return true
}

func ReadonlyResumeHostMatchesAgy(enforcedRuntime string) bool {
	return enforcedRuntime == agyAgentID
}

// ReadonlyResumeRecordBlocked reports whether a persisted pane, engine or transcript ownership prevents resuming a
// read-only session on target.
func ReadonlyResumeRecordBlocked(engineRuntime, targetRuntimeID string, hasTarget bool, pane string,
	agyPane bool, transcriptPath, ownedTranscript string,
) bool {
	if engineRuntime != "" && (!hasTarget || engineRuntime != targetRuntimeID) {
		return true
	}
	if pane != "" || agyPane {
		return true
	}
	if transcriptPath != "" && ownedTranscript != transcriptPath {
		return true
	}
	return false
}

// ReadonlySessionIDReplayDecision classifies a fresh start that replays a read-only session ID.
func ReadonlySessionIDReplayDecision(pending, bindingConflict bool, boundRuntime, currentRuntime string,
	dispatchReadonly bool,
) (enforce bool, reject bool) {
	if pending || bindingConflict || (boundRuntime != "" && boundRuntime != currentRuntime) {
		return false, true
	}
	if boundRuntime == "" && !dispatchReadonly {
		return false, false
	}
	return true, false
}

// ReadonlyGateBlocked decides fail-closed behavior at entry and at the late pre-dispatch re-check.
func ReadonlyGateBlocked(late, prevEnforce, enforce, pending, conflict bool) bool {
	if pending || conflict {
		return true
	}
	if !late {
		return prevEnforce && !enforce
	}
	return (enforce && !prevEnforce) || (prevEnforce && !enforce)
}

func AskReadonlyGate(permissionOrPlan, pending, conflict bool,
	enforcedRuntime, agent, runtimeID string,
	metaEnforce, sessionDispatch, assistantDispatch, familyEnforced,
	persistedOSSandbox, connSandboxSent, sandboxSupported bool,
) (pendingGate, readonly bool, osSandboxed bool) {
	if !permissionOrPlan {
		return false, false, false
	}
	if pending {
		return true, false, false
	}
	readonly = conflict || ReadonlyInteractionNeeded(
		permissionOrPlan, enforcedRuntime, metaEnforce, sessionDispatch, assistantDispatch, familyEnforced,
	)
	if readonly && !conflict {
		osSandboxed = UseOSReadonlySandbox(
			agent, runtimeID, enforcedRuntime, persistedOSSandbox, connSandboxSent, sandboxSupported,
		)
	}
	return false, readonly, osSandboxed
}

func DispatchReadonlyDecision(ctx context.Context, ix proto.Interaction, cwd string, stateDirs []string,
	osSandboxed bool, classifier func(string, []string, string) (bool, bool),
) (proto.Resolution, error) {
	if ix.Kind == proto.IxPlan {
		return proto.Resolution{
			Allow:   proto.Bool(false),
			Reason:  "gate_rule",
			Message: i18n.T(i18n.From(ctx), "node-dispatch-readonly.deny_plan_mode", i18n.Args{"subject": "ExitPlanMode"}),
		}, nil
	}
	if osSandboxed {
		v := secgate.EvaluateWithOSSandbox(ix.ToolName, ix.MCPServerName, ix.ToolInput, cwd, stateDirs...)
		if v.Allowed {
			return proto.Resolution{Allow: proto.Bool(true)}, nil
		}
		return proto.Resolution{
			Allow:   proto.Bool(false),
			Reason:  "gate_rule",
			Message: i18n.T(i18n.From(ctx), "node-dispatch-readonly."+v.Code, i18n.Args{"subject": v.Subject}),
		}, nil
	}
	v := secgate.EvaluateWithServer(ix.ToolName, ix.MCPServerName, ix.ToolInput, cwd, classifier, stateDirs...)
	if v.Allowed {
		return proto.Resolution{Allow: proto.Bool(true)}, nil
	}
	return proto.Resolution{
		Allow:   proto.Bool(false),
		Reason:  "gate_rule",
		Message: i18n.T(i18n.From(ctx), "node-dispatch-readonly."+v.Code, i18n.Args{"subject": v.Subject}),
	}, nil
}

func BoundaryDecision(ctx context.Context, constraints *proto.BoundaryConstraints, home, stateCwd, cwd string,
	interaction proto.Interaction, classifier func(string, []string, string) (bool, bool), stateDirs ...string,
) (proto.Resolution, bool) {
	if !constraints.Active() {
		return proto.Resolution{}, false
	}
	decision := taskboundary.Evaluate(constraints, home, stateCwd, cwd, interaction.ToolName,
		interaction.MCPServerName, interaction.ToolInput, nil, classifier, stateDirs...)
	return nodekit.RuntimeBoundaryResolution(decision.Denied(), decision.Reason())
}

func ReadonlyLauncherRejected(wantEnforce, stickyBound, isEngine, daemon, launcherNonEmpty, launcherKnown, launcherSupported bool,
	permissionMode string, capsReadonly bool,
	connAgent, launcherAgent, requestedLauncher, boundLauncher string,
) bool {
	if !wantEnforce || daemon {
		return false
	}
	if isEngine {
		if !capsReadonly {
			return true
		}
		return permissionMode != "" && permissionMode != proto.ModePlan && permissionMode != proto.ModeDefault
	}
	if stickyBound {
		if IsBuiltinEnforcedReadonlyAgent(connAgent) || !launcherSupported ||
			(launcherNonEmpty && (!launcherKnown ||
				(boundLauncher != "" && requestedLauncher != boundLauncher))) {
			return true
		}
		return false
	}
	if IsBuiltinEnforcedReadonlyAgent(connAgent) {
		if launcherNonEmpty && (!launcherKnown || IsExternalEnforcedReadonlyAgent(launcherAgent)) {
			return true
		}
		if permissionMode != "" && permissionMode != "plan" && permissionMode != proto.ModeDefault {
			return true
		}
		return !capsReadonly
	}
	return !launcherSupported
}

func PlanStartReadonlyAllowed(mode string, capsReadonly bool) bool {
	return mode != "plan" || capsReadonly
}

// AssistantROLauncherDecision resolves the launcher allowed for an enforced-read-only assistant start.
// Non-agy assistants may start only through the connection's main hello launcher family; an explicit
// launcher from another agent family is rejected. The support callbacks report capability for the resolved launcher.
func AssistantROLauncherDecision(isAgy bool, helloMain, requested string, supportsAny func() bool, supportsLauncher func(string) bool) (string, bool) {
	if isAgy {
		return requested, supportsLauncher(requested)
	}
	if helloMain != "" && requested != "" && requested != helloMain {
		return "", false
	}
	effective := cmp.Or(requested, helloMain)
	if effective == "" {
		return "", supportsAny()
	}
	return effective, supportsLauncher(effective)
}

// ReadonlyWriteMode filters the mode a read-only-bound session may persist: default/plan are allowed (plan then
// clears itself elsewhere), while any non-default/non-plan mode write is ignored so a concurrent read-only bind
// cannot be overwritten by a stale mode ack.
func ReadonlyWriteMode(dispatch, enforced bool, mode string) string {
	if (dispatch || enforced) && mode != "" && mode != proto.ModeDefault && mode != proto.ModePlan {
		return ""
	}
	return mode
}

// ForkCandidateIDs extracts the two valid candidate session ids a strict fork reply can carry: the outer id and the
// nested row id. Both are returned (outer first) when well-formed, distinct from the source and not excluded by the
// caller (pre-existing owners, another connection's owner or already persisted state), so a mismatched reply can
// taint every id the runtime might re-push while unrelated sessions stay untouched.
func ForkCandidateIDs(sourceID, outerID string, row *proto.Session, validID, excluded func(string) bool) (string, string) {
	valid := func(id string) bool {
		return id != "" && id != sourceID && (validID == nil || validID(id)) && (excluded == nil || !excluded(id))
	}
	outer := ""
	if valid(outerID) {
		outer = outerID
	}
	inner := ""
	if row != nil && valid(row.SessionID) && row.SessionID != outer {
		inner = row.SessionID
	}
	return outer, inner
}

// OwnerIDSet copies the keys of an owner map into a set, for snapshotting registry ownership while its lock is held.
func OwnerIDSet[V any](owners map[string]V) map[string]bool {
	out := make(map[string]bool, len(owners))
	for id := range owners {
		out[id] = true
	}
	return out
}

// ForkExcludedID builds the strict-fork exclusion predicate: ids owned before the fork window, ids currently owned
// by another connection (otherOwner must report live ownership under the registry lock), or already present in state.
func ForkExcludedID(owned map[string]bool, otherOwner func(string) bool, knownState func(string) bool) func(string) bool {
	return func(id string) bool {
		if owned[id] {
			return true
		}
		if otherOwner != nil && otherOwner(id) {
			return true
		}
		return knownState != nil && knownState(id)
	}
}

// StartTaintCandidateID returns id when a failed enforced read-only start should isolate it: valid ids explicitly
// predicted by the caller are always kept, while unexpected ids already owned before the window, owned by another
// connection or present in persisted state are excluded so a bad reply cannot poison unrelated sessions.
func StartTaintCandidateID(id string, predicted []string, validID, excluded func(string) bool) string {
	if id == "" || (validID != nil && !validID(id)) {
		return ""
	}
	if slices.Contains(predicted, id) {
		return id
	}
	if excluded != nil && excluded(id) {
		return ""
	}
	return id
}

// AssistantCommandRequestMode returns the permission mode the assistant command gate needs for an AGY assistant
// session; other runtimes and non-assistant sessions pass an empty mode.
func AssistantCommandRequestMode(agy, assistantSession bool, mode string) string {
	if agy && assistantSession {
		return mode
	}
	return ""
}

// AgyPlanApprovedModeDecision validates the mode reported after an ExitPlanMode approval. The exact requested mode is
// accepted; auto may degrade to bypassPermissions unless the caller blocks the degradation (Guest or Inbox origin).
func AgyPlanApprovedModeDecision(requested, applied string, degradeBlocked func() bool) (degraded, allowed bool) {
	if applied == requested {
		return false, true
	}
	if requested == "auto" && applied == proto.ModeBypass {
		if degradeBlocked != nil && degradeBlocked() {
			return false, false
		}
		return true, true
	}
	return false, false
}

// ApprovedResolution reports whether a decision explicitly allows or approves the interaction.
func ApprovedResolution(res proto.Resolution) bool {
	return !res.Dismiss && ((res.Allow != nil && *res.Allow) || (res.Approve != nil && *res.Approve))
}

// AgyPlanModeTransition computes the persisted mode change after an AGY plan approval. A read-only bind blocks the
// write; an unchanged mode is not persisted.
func AgyPlanModeTransition(dispatchReadonly, enforcedRuntime bool, currentMode string, currentDegraded bool, mode string, degraded bool) (nextMode string, nextDegraded bool, changed, blocked bool) {
	if dispatchReadonly || enforcedRuntime {
		return currentMode, currentDegraded, false, true
	}
	if currentMode == mode && currentDegraded == degraded {
		return currentMode, currentDegraded, false, false
	}
	return mode, degraded, true, false
}

// DirectModesReadonlyReplyAction clears stale acknowledgements for protected
// sessions, including sessions that became protected during the RPC.
func DirectModesReadonlyReplyAction(enforceRO, protectedNow bool, requestedMode, replyMode, enforcedMode string) (refuse, clearMode bool) {
	if !enforceRO && !protectedNow {
		return false, false
	}
	return !modelpool.ReadonlyModesReplyAllowed(requestedMode, replyMode, enforcedMode), true
}

// DirectModesReadonlyPrecheckBlocked reports whether a non-guest session.modes call or retry must be refused
// before dispatching to the runtime because the session is read-only protected and requests a permission mode change.
func DirectModesReadonlyPrecheckBlocked(useGuestPolicy, protected bool, requestedMode string) bool {
	return !useGuestPolicy && protected && ModeWriteBlocked(requestedMode, true)
}

// ReadonlyReplayExpectedRuntime decides whether a session ID replay route needs a specific runtime. A sticky
// binding pins the runtime; a dispatch-readonly session only needs one when its current owner is an external
// enforced-readonly runtime.
func ReadonlyReplayExpectedRuntime(boundRT string, dispatch, ownerKnown, ownerExternal bool, ownerID func() string) (expectedRT string, needsTarget bool) {
	if boundRT != "" {
		return boundRT, true
	}
	if !dispatch || !ownerKnown || !ownerExternal {
		return "", false
	}
	return ownerID(), true
}

// ReplayRouteAllowed verifies that the selected runtime matches the expected binding and current owner.
func ReplayRouteAllowed(expectedRT, targetRT string, ownerMatches bool) bool {
	return targetRT != "" && targetRT == expectedRT && ownerMatches
}

// AgyStartModeDecision resolves the persisted mode and degradation state for an Antigravity session.start. Enforced
// read-only starts persist default even when the caller requested a writable mode; degradation tracking still follows
// an auto request whose runtime reported bypassPermissions.
func AgyStartModeDecision(enforce bool, requestedMode, reportedMode string) (mode string, degraded, trackDegraded bool) {
	if requestedMode != "" {
		degraded = requestedMode == "auto" && reportedMode == proto.ModeBypass
		trackDegraded = true
	}
	if enforce {
		return proto.ModeDefault, degraded, trackDegraded
	}
	if requestedMode == "" {
		return "", false, false
	}
	return cmp.Or(reportedMode, requestedMode), degraded, true
}

// ModeWriteBlocked reports whether a session.modes call asks to change a protected permission mode.
func ModeWriteBlocked(mode string, modesCall bool) bool {
	return mode != "" && (modesCall || mode != proto.ModeDefault)
}

// ClearWritableMode replaces a cached non-default, non-plan mode after a read-only bind with the default mode.
func ClearWritableMode(mode string) string {
	if mode != "" && mode != proto.ModeDefault && mode != proto.ModePlan {
		return proto.ModeDefault
	}
	return mode
}

// AcquireModeLock acquires mu when enabled and returns a release function that is safe to call repeatedly. The
// caller must keep the lock only across the guarded commit/bind transition and release it before notifications.
func AcquireModeLock(mu sync.Locker, enabled bool) func() {
	if !enabled {
		return func() {}
	}
	mu.Lock()
	var once sync.Once
	return func() { once.Do(mu.Unlock) }
}

// CommitGuardedMode serializes a mode commit against concurrent read-only bind cleanup under mu. When blocked
// reports read-only protection inside the lock, onBlocked runs and commit is skipped; it returns whether commit ran.
func CommitGuardedMode(mu sync.Locker, blocked func() bool, onBlocked, commit func()) bool {
	mu.Lock()
	defer mu.Unlock()
	if blocked != nil && blocked() {
		if onBlocked != nil {
			onBlocked()
		}
		return false
	}
	if commit != nil {
		commit()
	}
	return true
}

// RecheckApproval re-runs the read-only gate after an early approval exit. The gate callback returns whether it handled
// the interaction; a handled/error result replaces the decision, while denials and errors pass through unchanged.
// clearPending drops the pending plan for an intercepted plan card.
func RecheckApproval(ix proto.Interaction, res proto.Resolution, err error, recheck func() (proto.Resolution, bool, error), clearPending func(string)) (proto.Resolution, bool, error) {
	if err != nil || !ApprovedResolution(res) {
		return res, false, err
	}
	rr, handled, roErr := recheck()
	if handled || roErr != nil {
		if ix.Kind == proto.IxPlan && clearPending != nil {
			clearPending(ix.SessionID)
		}
		return rr, true, roErr
	}
	return res, false, err
}
