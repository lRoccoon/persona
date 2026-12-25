package node

// The assistant on an agent runtime (docs/integrations/runtimes.md "Assistant"; DSH first, docs/integrations/dsh.md "Assistant"): a runtime that declares
// the assistant capability runs the conversation, driven with the runtime protocol's own session calls. What is the
// assistant's stays here, as for Claude and Codex: the conversation's state (launcher, directory), the live snapshot
// each message starts with, the permission mode, the shared memory, and the gated skill commands Feishu goes through
// (larkgate.go; Auth-held credentials never leave the node). Nothing in this file is any one runtime's.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// assistantOnRuntime is assistantAgent's answer for a launcher a runtime offers as an assistant launcher.
const assistantOnRuntime = "runtime"

// assistantCall are the calls about an assistant conversation on a runtime that the assistant answers (node.handle).
var assistantCall = map[string]bool{
	"session.send":                true,
	proto.MethodSessionSendUnseen: true,
	"session.interrupt":           true,
	"session.close":               true,
	"session.modes":               true,
	"session.rewind":              true,
	"assistant.permissions.reset": true,
}

// gateToolTimeout bounds one run of a gated command as a runtime's tool (ol events waits at most 300 s by its own
// flags).
var gateToolTimeout = 6 * time.Minute

// assistantRuntime is the runtime offering launcher as an assistant launcher (caps.assistant), nil when none does or
// the login shell has a launcher of that name (except discovered agy account wrappers routed through isolated ACP channel
// pools when an assistant-capable agy runtime is connected).
func (n *Node) assistantRuntime(launcher string) *runtimeConn {
	if strings.HasPrefix(launcher, agyProfilePrefix) {
		h := n.runtimeOf(launcher)
		if h != nil && h.assistant() {
			return h
		}
		return nil
	}
	if launcher == "" {
		return nil
	}
	if shellLauncherNames()[launcher] {
		if hasDiscoveredAgyWrapperEnv(launcher) {
			return n.runtimes.discoveredAgyAssistant()
		}
		return nil
	}
	if m, ok := n.managedLauncher(launcher); ok && m.AgentType() == "agy" {
		if h := n.runtimes.launcherRuntime("agy"); h != nil && h.assistant() {
			return h
		}
	}
	h := n.runtimeOf(launcher)
	if h == nil || !h.assistant() {
		return nil
	}
	return h
}

// Only the local Antigravity companion receives account settings discovered in the login shell.
func (b *runtimeRegistry) discoveredAgyAssistant() *runtimeConn {
	h := b.launcherRuntime(agyAgent)
	if h == nil || h.id() != agyAgent || h.agent() != agyAgent || h.isDaemon() || h.remoteAgent() || !h.assistant() {
		return nil
	}
	return h
}

// canResumeAgy asks the owning companion to load the session without sending input.
// An unsupported check or a generic success without the session receipt requires a handoff.
func (n *Node) canResumeAgy(ctx context.Context, h *runtimeConn, launcher, id string) bool {
	if h == nil || h.remoteAgent() || h.isDaemon() || !n.runtimes.owns(h, id) {
		return false
	}
	channel, err := n.agyChannelForRuntime(n.withSessionAgySource(ctx, id), h, launcher)
	if err != nil {
		return false
	}
	params := map[string]any{"session_id": id}
	if channel != nil {
		params["channel"] = channel
	}
	var result struct {
		Loaded string `json:"loaded_session"`
	}
	check, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return h.peer.Call(check, "session.check_resume", params, &result) == nil && result.Loaded == id
}

// runtimeAssistant: id is an assistant conversation a runtime runs.
func (n *Node) runtimeAssistant(id string) bool { return n.runtimeAssistantIn(id, nil) }

// runtimeAssistantIn is runtimeAssistant with the list pass's path resolutions and guest-directory memo (nil for fresh checks).
func (n *Node) runtimeAssistantIn(id string, pass *codexListPass) bool {
	return runtimeSessionID(id) && n.isAssistantSessionIn(id, pass)
}

func (n *Node) strictRuntimeSession(id string, strict bool) bool {
	if !strict {
		return false
	}
	_, _, known := n.runtimes.belongs(id)
	return known
}

// assistantRuntimeRoute classifies the resolved launcher and the existing conversation.
func (n *Node) assistantRuntimeRoute(id, launcher string, strictRuntime bool) (*runtimeConn, bool) {
	return n.assistantRuntime(launcher), n.runtimeAssistant(id) || strictRuntime
}

// runtimeSessionID: id is shaped like a runtime's conversation. Claude's and Codex's ids are uuids (validID); a
// runtime's are its own (DSH: session-<uuid>).
func runtimeSessionID(id string) bool { return id != "" && !validID(id) && runtimeIDRe.MatchString(id) }

func (n *Node) runtimeAssistantCwd(id, cwd string, st sessionState) string {
	if cwd != "" {
		return cwd
	}
	if st.Cwd != "" {
		return st.Cwd
	}
	if id != "" {
		if row, _, ok := n.runtimes.rowOf(id); ok && row.Cwd != "" {
			return row.Cwd
		}
	}
	return identity.AssistantDir(n.home)
}

// assistantEnvForRuntime returns nil unless the local runtime explicitly accepts dedicated-worker environments and
// session is known (reusing session-scoped proxy leases idempotently per (session, command)).
func (n *Node) assistantEnvForRuntime(h *runtimeConn, cwd, session string) map[string]string {
	if h == nil || !h.assistantEnvironment() || session == "" {
		return nil
	}
	env, _, _ := n.assistantEnvForRuntimeLease(h, cwd, session)
	return env
}

// guestEnvForRuntime returns the minimal isolated environment for a guest runtime worker:
// never syncs owner skills, never creates owner gate wrappers or proxy leases, and never exposes
// PERSONA_ASSISTANT_BIN, PERSONA_SPACE, PERSONA_CATEGORIES, or owner CLI profiles. It always passes a clean
// PATH (with op-guard when active) so the companion never falls back to owner assistantSearchPaths.
func (n *Node) guestEnvForRuntime(h *runtimeConn) map[string]string {
	if h == nil || !h.assistantEnvironment() {
		return nil
	}
	return nodekit.GuestRuntimeEnv(n.dir, n.home, withOpGuardEnv)
}

// assistantEnvForRuntimeLease builds the runtime assistant environment and returns lifecycle hooks when session is
// empty (a new session.start): call bind(id) once session.start returns an id, or release() if starting fails.
func (n *Node) assistantEnvForRuntimeLease(h *runtimeConn, cwd, session string) (map[string]string, func(), func(string)) {
	if h == nil || !h.assistantEnvironment() {
		return nil, func() {}, func(string) {}
	}
	entries, release, bind := n.assistantRuntimeEnv(cwd, session)
	return nodekit.RuntimeEnv(entries), release, bind
}

type runtimeOrchestratorKey struct{}

func withRuntimeOrchestrator(ctx context.Context, orch *proto.OrchestratorConfig) context.Context {
	n := orch.Normalized()
	if n == nil {
		return ctx
	}
	return context.WithValue(ctx, runtimeOrchestratorKey{}, n)
}

func runtimeOrchestratorFrom(ctx context.Context) *proto.OrchestratorConfig {
	orch, _ := ctx.Value(runtimeOrchestratorKey{}).(*proto.OrchestratorConfig)
	return orch
}

type runtimeInterjectKey struct{}

func withRuntimeInterject(ctx context.Context, interject bool) context.Context {
	return context.WithValue(ctx, runtimeInterjectKey{}, interject)
}

// An explicit Queue forbids the legacy Codex steer fallback. The hub also
// sets it when a pending card is visible there before it reaches the node.
func explicitQueue(ctx context.Context) bool {
	return ctx.Value(runtimeInterjectKey{}) == false
}

func runtimeInterjectFrom(ctx context.Context) bool {
	interject, _ := ctx.Value(runtimeInterjectKey{}).(bool)
	return interject
}

// runtimeSupervisionRole is the task follow-up role the manager resolved for this send (the execution assistant.go
// hands the runtime path), and whether there is one to go by.
func runtimeSupervisionRole(ctx context.Context) (assistantwire.SupervisionRole, bool) {
	e, ok := ctx.Value(runtimeCacheExecutionKey{}).(modelExecution)
	return e.SupervisionRole, ok
}

// assistantSendRuntime is assistantSend on a runtime (h, nil when it is not connected): a new conversation is started
// there (session.start with assistant), then the message goes with the snapshot as its context unless public is true,
// the conversation's permission mode and its memory directory; a new conversation's first message also carries the
// instructions only a runtime needs (memory, Feishu). Runtimes that advertise caps.supervision_policy receive manager-owned
// supervision_instructions as an explicit protocol field on session.start and session.send, with the tone card
// (style_instructions) joined after it; non-capable runtimes keep the runtimePolicyDropped boundary (refusing
// supervision deliveries, dropping policy for owner messages) and never get a card.
func (n *Node) assistantSendRuntime(ctx context.Context, h *runtimeConn, id, cwd, launcher, text string, images []proto.Image, mode string, public, strict, modeExplicit bool, origin string, originKnown bool, selected []assistantskills.Entry, previousStopAt int64, modelEffortPolicy ...string) (string, error) {
	hasInput := strings.TrimSpace(text) != "" || len(images) != 0
	if id != "" && hasInput {
		if active := n.runtimes.activeCompaction(id); active != nil && !active.silent {
			return "", runtimeCompactingRefusal(ctx)
		}
	}
	var pickedModel, pickedEffort, policy, style string
	if len(modelEffortPolicy) > 0 {
		pickedModel = modelEffortPolicy[0]
	}
	if len(modelEffortPolicy) > 1 {
		pickedEffort = modelEffortPolicy[1]
	}
	if len(modelEffortPolicy) > 2 {
		policy = modelEffortPolicy[2]
	}
	if len(modelEffortPolicy) > 3 {
		style = modelEffortPolicy[3] // the tone card, joined after the policy (modelExecution.systemLayer)
	}
	var st sessionState
	var known bool
	if n.state != nil {
		st, known = n.state.get(id)
	}
	rawCwd := cwd
	if rawCwd == "" {
		rawCwd = st.Cwd
	}
	if rawCwd == "" && id != "" {
		if row, _, ok := n.runtimes.rowOf(id); ok && row.Cwd != "" {
			rawCwd = row.Cwd
		}
	}
	cwd = n.runtimeAssistantCwd(id, cwd, st)
	if launcher == "" {
		launcher = st.Launcher
	}
	if pickedModel == "" {
		if m, ok := n.managedLauncher(launcher); ok && m.Model != "" {
			pickedModel = m.Model
		}
	}
	if h == nil && id != "" { // its own runtime: the one that has the conversation
		var label string
		if h, label, _ = n.runtimes.belongs(id); h == nil {
			if label == "" {
				label = launcher
			}
			return "", n.runtimeAway(ctx, label)
		}
	}
	if h == nil {
		return "", n.runtimeAway(ctx, launcher)
	}
	ctxGuestTools := guestFrom(ctx)
	guestTools := canonicalGuestTools(ctxGuestTools)
	guestKind := strings.TrimSpace(guestKindFrom(ctx))
	infoGuest, infoRoom, infoKind, infoTools, _ := n.guestSessionInfo(id, rawCwd)
	isRoom := infoRoom || (guestKind == "" && n.roomCwd(rawCwd))
	if len(guestTools) == 0 && len(infoTools) > 0 {
		guestTools = infoTools
	}
	if guestKind == "" {
		if infoKind != "" {
			guestKind = infoKind
		} else if isRoom {
			guestKind = guestMeeting
		}
	}
	isGuest := ctxGuestTools != nil || len(guestTools) > 0 || guestKind != "" || isRoom || infoGuest
	visitor := !isGuest && (nodekit.VisitorFrom(ctx) || n.isVisitorSession(id))
	if visitor && id == "" && (launcher == "pi-web" || h.agent() == piAgent) &&
		(!h.canPreparePiVisitor(launcher) || hasInput || n.state == nil || newIDFrom(ctx) == "") {
		return "", nodekit.ErrVisitorMismatch
	}
	visitorIsolated := visitor && n.runtimeSupportsGuest(h)
	if !visitorIsolated && (nodekit.VisitorBinding(ctx) != "" || visitor && h.agent() == agyAgent) {
		return "", nodekit.ErrVisitorMismatch
	}
	useGuestPolicy := isGuest || visitorIsolated
	noOwnerData := isGuest || visitor
	if isGuest {
		if !n.runtimeSupportsGuest(h) {
			return "", errGuestAgent
		}
		if err := n.validateGuestRuntimePolicy(isRoom, guestKind, guestTools, rawCwd); err != nil {
			return "", err
		}
		guestKind = guestRuntimeKind(guestKind)
	} else if visitorIsolated {
		guestKind = guestVisitor
		guestTools = n.visitorRuntimeTools(ctx, cmp.Or(id, newIDFrom(ctx)))
	}
	if noOwnerData {
		mode, public, policy, style = proto.ModeDefault, true, "", ""
	}
	if origin == originInbox && !noOwnerData {
		if !n.runtimeSupportsInbox(h) {
			return "", refusal(
				proto.CodeLauncherIncompatible,
				i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
				map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"},
			)
		}
		if mode == "auto" || mode == proto.ModePlan {
			mode = proto.ModeDefault
		}
	}
	supportsPolicy := h.supervisionPolicy()
	remote := h.remoteAgent()
	wasRemote := st.RemoteAgent
	if !supportsPolicy && policy != "" {
		if base, _ := prompts.SplitCodeModeGuidance(policy); base != "" {
			if err := n.runtimePolicyDropped(ctx, id); err != nil {
				return "", err
			}
		}
		policy = ""
	}
	role, roleKnown := runtimeSupervisionRole(ctx)
	// Only the policy's wording changed for the role the runtime already runs (a hub upgrade revised the prose): as a
	// Claude process's sameRoleRevision (assistant.go), the message goes in on the policy the runtime runs, and the new
	// wording goes with the first message once it is idle. A changed role still waits for the current work (#29571).
	revision := supportsPolicy && id != "" && known && roleKnown && prompts.SameRolePolicyRevision(st.SupervisionInstructions, policy, st.SupervisionRole, role)
	revisionDeferred := false
	if supportsPolicy && id != "" && known && st.SupervisionInstructions != policy && n.runtimeStatus(h, id) == proto.StatusWorking {
		if !revision {
			n.logf("assistant %s: refused a message: its task follow-up role changed (%q to %q) while the runtime works", short(id), st.SupervisionRole, role)
			return "", refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
		}
		policy, revisionDeferred = st.SupervisionInstructions, true
		n.logf("assistant %s: supervision policy text revised for the same role (%s) while the runtime works: the message goes in on the current text, the new text with the first message once idle", short(id), role)
	}
	if !supportsPolicy {
		style = "" // a runtime without a policy channel has nowhere to keep a card: dropped, never refused
	} else if id != "" && known && st.StyleInstructions != style && n.runtimeStatus(h, id) == proto.StatusWorking {
		style = st.StyleInstructions // a new card never refuses a send: it goes with the first message once idle
	}
	startedNew := id == ""
	execMeta, _ := ctx.Value(runtimeCacheExecutionKey{}).(modelExecution)
	router := !noOwnerData && (execMeta.IsRouter() || st.SessionProfile == string(assistantwire.SessionProfileRouter))
	if router {
		if !h.routerIsolation() {
			return "", refusal(assistantwire.CodeRouterRuntimeUnsupported, "this runtime does not support isolated router sessions", nil)
		}
		var modeErr error
		if mode, modeErr = resolveRouterMode(true, mode, modeExplicit); modeErr != nil {
			return "", refusal(assistantwire.CodeRouterPermissionUnsupported, modeErr.Error(), nil)
		}
	}
	customPrompt, promptUnsupported := modelswitch.ResolveRuntimeSystemPrompt(supportsPolicy, noOwnerData, execMeta.SystemPrompt, st.SystemPrompt)
	if promptUnsupported {
		return "", refusal(assistantwire.CodeSystemPromptRuntime, "this runtime does not support custom router system_prompt", nil)
	}
	system := joinInstructionRemainderAndPolicy(joinInstructionRemainderAndPolicy(policy, style), customPrompt)
	// A runtime that rotates (caps.supervision_policy_rotates) starts a new native session for this input when the
	// text it is sent differs from the text the conversation runs on: the runtime compares the same two strings.
	rotates := runtimePolicyRotates(h.supervisionPolicyRotates(), supportsPolicy && !noOwnerData && id != "" && known, system,
		joinInstructionRemainderAndPolicy(joinInstructionRemainderAndPolicy(st.SupervisionInstructions, st.StyleInstructions), st.SystemPrompt))
	originChanged := !noOwnerData && !startedNew && ((known && assistantOriginToolPolicy(st.Origin) != assistantOriginToolPolicy(origin)) || (!known && origin == originInbox))
	if originChanged {
		if status := n.runtimeStatus(h, id); status == proto.StatusWorking || status == proto.StatusBlocked {
			return "", errAssistantOriginBusy
		}
		if !hasInput {
			return "", errors.New("changing runtime assistant origin requires input to restart the worker")
		}
	}
	var agyChannel *agyChannelSpec
	var agyScope string
	defer func() {
		if agyScope != "" {
			n.existingSourceProxy().ReleaseScope(agyScope)
		}
	}()
	rtSource := assistantModelSource(execMeta)
	if execMeta.Source.Role == "" && known && st.ModelSource.Role != "" {
		rtSource = st.ModelSource.Safe()
	}
	isAgy := h.agent() == agyAgent
	localAgy := isAgy && localAgyCompactionRuntime(h)
	if isAgy {
		var err error
		agyCtx, _ := sourceproxy.WithSessionSource(ctx, rtSource, id, newUUID)
		agyChannel, err = n.agyChannelForRuntime(agyCtx, h, launcher)
		if err != nil {
			return "", err
		}
		if startedNew && agyChannel != nil {
			agyScope = agyChannel.Scope
		}
	}
	orch := runtimeOrchestratorFrom(ctx)
	if err := orch.Validate(); err != nil {
		return "", refusal("invalid_orchestrator_model", err.Error(), nil)
	}
	if isGuest {
		if !orch.Empty() {
			return "", refusal("unsupported", "guest sessions do not support orchestrator settings", nil)
		}
		orch = nil
	} else if visitor {
		orch = nil
	}
	if !orch.Empty() {
		if !isAgy {
			return "", refusal("unsupported", "orchestrator settings require an Antigravity runtime", nil)
		}
		if pickedModel != "" && !proto.IsOrchestratorModelID(pickedModel) {
			return "", refusal("orchestrator_requires_orchestrator_model", "Orchestrator planner and executor settings require an Orchestrator model", nil)
		}
	}
	if isAgy && proto.IsOrchestratorModelID(pickedModel) {
		pickedEffort = ""
	}
	supervisionTurn := !startedNew && ctx.Value(supervisionDeliveryKey{}) == true
	recordedEffort := runtimeextras.RuntimeSupervisionEffort(supervisionTurn, pickedEffort)
	if isAgy && pickedModel != "" && pickedEffort != "" {
		pickedModel, pickedEffort = n.agyRuntimeModelEffort(launcher, pickedModel, pickedEffort)
	}
	main, mainKnown := ctx.Value(runtimeMainConversationKey{}).(bool)
	if !mainKnown {
		main = st.IsMain
	}
	main = main && !noOwnerData && origin != originInbox
	system = joinInstructionRemainderAndPolicy(joinInstructionRemainderAndPolicy(runtimeextras.RuntimeMainPolicy(main && isAgy && supportsPolicy, n.preparedPrompt(cwd).guidedReference, role, policy), style), customPrompt)
	writeProfile, boundaryErr := n.runtimeWriteBoundary(ctx, h, cwd, main)
	if boundaryErr != nil {
		return "", boundaryErr
	}
	var memDir string
	if !noOwnerData {
		n.assistantRuntimeSkillsForSend(cwd)
		if origin != originInbox && !(oneMemory(cwd) && n.assistantLark(ctx).AutoMemoryOff) {
			memDir = n.memoryForUse(cwd)
		}
	}
	var environment map[string]string
	releaseEnv := func() {}
	bindEnv := func(string) {}
	if noOwnerData {
		environment = n.guestEnvForRuntime(h)
	} else {
		environment, releaseEnv, bindEnv = n.assistantEnvForRuntimeLease(h, cwd, id)
	}
	environment, releaseCache, bindCache, restartCache := n.agyCacheWarmEnvironment(ctx, h, id, launcher, agyChannel, environment, noOwnerData || origin == originInbox)
	defer releaseCache()
	turn := map[string]any{"assistant": true}
	nodekit.ApplyRuntimeRouterParams(turn, router)
	if restartCache {
		turn["restart_worker"] = true
	}
	if main && isAgy {
		writeboundary.ApplyRuntimeProfile(turn, writeProfile, h.supportsWriteProfiles())
	}
	standing := !noOwnerData && origin != originInbox && h.standingMemory()
	firstMemory := runtimeextras.ApplyRuntimeMemory(turn, memDir, standing)
	if environment != nil {
		turn["env"] = environment
	}
	if agyChannel != nil {
		turn["channel"] = agyChannel
	} else if isAgy && !startedNew && st.Launcher != launcher {
		// Omitting the channel keeps a warm worker on its previous account.
		turn["native_channel"] = true
	}
	runtimeextras.ApplyRuntimeTurnModel(turn, pickedModel, pickedEffort, supervisionTurn)
	if orch != nil {
		turn["orchestrator"] = orch
	}
	var inboxPolicy *inboxRuntimePolicy
	if origin == originInbox && !noOwnerData {
		p := n.inboxRuntimePolicy(cwd)
		inboxPolicy = &p
	}
	before := n.sessionsBefore(visitor)
	if startedNew {
		startParams := map[string]any{"cwd": cwd, "assistant": true}
		nodekit.ApplyRuntimeRouterParams(startParams, router)
		if nodekit.VisitorRuntime(ctx) != "" {
			startParams["session_id"] = newIDFrom(ctx)
		}
		runtimeextras.CopyStartMemory(startParams, turn)
		if main && isAgy {
			writeboundary.ApplyRuntimeProfile(startParams, writeProfile, h.supportsWriteProfiles())
		}
		runtimeextras.CopyStartLaunchParams(startParams, turn, mode, system, supportsPolicy && !noOwnerData)
		var pendingOrigin *pendingOriginStart
		if (origin == originInbox || useGuestPolicy) && n.state != nil {
			if err := n.awaitStateLoaded(ctx); err != nil {
				releaseEnv()
				return "", err
			}
		}
		if origin == originInbox && !noOwnerData {
			originToken := randHex(16)
			pendingOrigin = n.runtimes.beginOriginStart(h, originToken, originInbox, launcher, cwd, "")
			defer n.runtimes.abortOriginStart(pendingOrigin)
			startParams["origin"] = originInbox
			startParams["origin_token"] = originToken
			startParams["inbox_policy"] = *inboxPolicy
		}
		var pendingGuest *pendingGuestStart
		if useGuestPolicy {
			roomID := ""
			if isGuest {
				roomID = newIDFrom(ctx)
			}
			pendingGuest = n.beginRuntimeGuestPolicy(h, startParams, guestKind, guestTools, launcher, cwd, roomID, "", false)
			pendingGuest.SetVisitorBinding(nodekit.ConfirmVisitor(ctx, n.peer))
			defer n.runtimes.abortGuestStart(pendingGuest)
		}
		requestedStartMode := mode
		startAutoDegraded := false
		s, routerIsolated, err := n.runtimeStartWithAck(ctx, h, startParams, before)
		if err != nil && origin != originInbox && !noOwnerData && !router && h.agent() == agyAgent && mode == "auto" && runtimeextras.IsAgyAutoModeUnavailableErr(err) {
			mode = proto.ModeBypass
			startAutoDegraded = true
			startParams["permission_mode"] = mode
			s, routerIsolated, err = n.runtimeStartWithAck(ctx, h, startParams, nil)
		}
		if err != nil {
			releaseEnv()
			if pendingOrigin != nil {
				if attestedID, ok := n.runtimes.abortOriginStartIfUnattested(pendingOrigin); ok && attestedID != "" {
					n.closeUnattestedRuntimeSession(ctx, h, attestedID)
				}
			}
			if pendingGuest != nil {
				revokeKind := ""
				if isGuest {
					revokeKind = guestKind
				}
				n.abortUnattestedGuest(ctx, h, pendingGuest, revokeKind)
			}
			return "", n.localizeSupervisionRefusal(ctx, runtimeextras.NormalizeAgyPreExecError(isAgy, err, cmp.Or(launcher, agyAgent)))
		}
		if origin == originInbox && !noOwnerData {
			attestedID, attested := n.runtimes.attestedSessionOf(pendingOrigin)
			if !attested || attestedID == "" || s.SessionID == "" || s.SessionID != attestedID {
				if id2, ok2 := n.runtimes.abortOriginStartIfUnattested(pendingOrigin); ok2 && attestedID == "" {
					attestedID = id2
				}
				releaseEnv()
				if s.SessionID != "" {
					n.closeUnattestedRuntimeSession(ctx, h, s.SessionID)
				}
				if attestedID != "" && attestedID != s.SessionID {
					n.closeUnattestedRuntimeSession(ctx, h, attestedID)
				}
				return "", errors.New("antigravity inbox session failed origin attestation")
			}
			if s.PermissionMode == "auto" || s.PermissionMode == proto.ModePlan ||
				(requestedStartMode != proto.ModeBypass && s.PermissionMode == proto.ModeBypass) {
				releaseEnv()
				n.closeUnattestedRuntimeSession(ctx, h, s.SessionID)
				return "", errors.New("antigravity inbox session escalated permission mode")
			}
		}
		if useGuestPolicy {
			revokeKind := ""
			if isGuest {
				revokeKind = guestKind
			}
			if err := n.verifyAttestedGuestStart(ctx, h, pendingGuest, *s, revokeKind); err != nil {
				releaseEnv()
				return "", err
			}
		}
		if visitor && s.SessionID != "" && before[s.SessionID] && !n.isVisitorSession(s.SessionID) {
			releaseEnv()
			return "", nodekit.ErrVisitorMismatch
		}
		if visitor && !visitorIsolated && s.SessionID != "" {
			n.logVisitorWithoutIsolation(s.SessionID, cmp.Or(h.agent(), launcher, "runtime"))
		}
		if err := nodekit.CheckRouterStartResponse(router, routerIsolated, s.PermissionMode); err != nil {
			releaseEnv()
			n.closeUnattestedRuntimeSession(ctx, h, s.SessionID)
			return "", err
		}
		if s.PermissionMode != "" {
			if origin != originInbox && requestedStartMode == "auto" && s.PermissionMode == proto.ModeBypass {
				startAutoDegraded = true
			}
			mode = s.PermissionMode
		}
		if startAutoDegraded {
			st.AutoDegraded = true
		}
		id = s.SessionID
		if agyScope != "" && id != "" {
			n.existingSourceProxy().RebindSession(agyScope, id)
			agyScope = ""
		}
		bindCache(id)
		if localAgy && id != "" {
			defer n.execution().Writes().Take(id)()
		}
		if id == "" {
			releaseEnv()
		} else {
			bindEnv(id)
			if main && isAgy {
				writeboundary.StoreConfinement(&h.writeSandboxed, id, writeProfile.ConfinementKey())
			}
			if n.state != nil {
				if persisted, ok := n.state.get(id); ok {
					st = persisted
					known = true
				}
			}
			if isGuest && n.state != nil {
				if roomID := newIDFrom(ctx); roomID != "" {
					st.GuestRoomID = roomID
					n.state.updateOrCreate(id, sessionState{Cwd: cwd, Launcher: launcher}, func(v *sessionState) bool {
						v.GuestRoomID = roomID
						v.Cwd = cmp.Or(v.Cwd, cwd)
						return true
					})
					n.state.setProvisionalGuestRoom(id, "")
				}
			}
		}
		st.AwaitingFirstMessage = true
		nodekit.RecordRouterStartMeta(router, &st.SessionProfile, &st.StartOpID, &st.RouterPreassignedID, newIDFrom(ctx), id, nodekit.StartOpIDFrom(ctx))
		if supportsPolicy {
			st.SupervisionInstructions, st.StyleInstructions, st.SystemPrompt = policy, style, customPrompt
			if roleKnown {
				st.SupervisionRole = role
			}
		}
	}
	if remote {
		st.RemoteAgent = true
		n.gates().markRemote(id)
	}
	// Defer persisting st.Origin and mode changes across an origin-policy transition until session.send succeeds (or
	// session.attest_origin atomically persists Origin=inbox), so a failed send neither weakens an existing Inbox
	// session nor elevates its permission mode nor hides originChanged on retry.
	deferOriginPersist := !startedNew && originChanged
	if deferOriginPersist {
		if mode != "" {
			turn["mode"] = mode
		} else if origin != originInbox {
			if m := n.assistantModeOf(id); m != "" {
				turn["mode"] = m
			}
		}
	} else {
		n.noteModes(id, mode, recordedEffort)
		if m := n.assistantModeOf(id); m != "" {
			turn["mode"] = m
		}
	}
	originStateChanged := !deferOriginPersist && (st.Origin != origin || st.OriginKnown != originKnown)
	saveLauncher, persistedSource := runtimeextras.RuntimePersistedState(supervisionTurn, known, st.Launcher, launcher, st.ModelSource, sourceSession(rtSource, id))
	sourceChanged := persistedSource.Role != "" && st.ModelSource != persistedSource
	if startedNew || !known || !st.RuntimeAssistant || st.IsMain != main || st.Launcher != saveLauncher || st.Cwd != cwd || hasInput && st.TaskExecution != strict || (remote && !wasRemote) || originStateChanged || sourceChanged || (isGuest && (st.Guest == nil || st.GuestKind == "")) || (visitor && !st.Visitor) {
		if st.StartedAt.IsZero() {
			st.StartedAt = time.Now().UTC()
		}
		st.Launcher, st.Cwd = saveLauncher, cwd
		if persistedSource.Role != "" {
			st.ModelSource = persistedSource
		}
		if !deferOriginPersist {
			st.Origin, st.OriginKnown = origin, originKnown
		}
		st.RuntimeAssistant, st.IsMain = true, main
		if isGuest {
			if st.Guest == nil {
				st.Guest = slices.Clone(guestTools)
			}
			if st.GuestKind == "" {
				st.GuestKind = guestKind
			}
		}
		if visitor {
			if before[id] && !n.isVisitorSession(id) {
				releaseEnv()
				return "", nodekit.ErrVisitorMismatch
			}
			st.Visitor = true
		}
		if hasInput {
			st.TaskExecution = strict
		}
		n.state.put(id, st)
	}
	if !deferOriginPersist {
		n.persistModes(id, mode, recordedEffort, modeExplicit && origin != originInbox)
		if startedNew {
			if st.AutoDegraded {
				n.setAutoDegraded(id, true)
			} else if mode != "" {
				n.setAutoDegraded(id, false)
			}
		} else if modeExplicit && mode != "" && mode != "auto" {
			n.setAutoDegraded(id, false)
		}
	}
	if !hasInput {
		if localAgy && startedNew {
			n.observeAgyCompactionsLocked(id, true)
		}
		awaitList(n.notifySessionsSoon())
		return id, nil
	}
	if isAgy && id != "" && !noOwnerData && !originChanged {
		// Warm the hub MCP snapshot while context building and agy ACP startup run,
		// so session/resume's 5s preload timer hits the local cache or joins the in-flight RPC.
		n.prewarmMCPDiscovery(id, true, localext.AgyAssistantPrewarmQuery(id))
	}
	if !startedNew && !originChanged && isAgy {
		if err := n.agyIdleCompactBeforeInput(ctx, h, id, text, images, true, true); err != nil {
			return "", err
		}
	}
	if id != "" && n.state != nil {
		if rk, revoked := n.state.revokedGuestKind(id); revoked {
			if rk == guestMeeting {
				return "", errRoomRecord
			}
			return "", errGuestAgent
		}
	}
	var agyCompaction *agyCompactionCursor
	if localAgy {
		agyCompaction = n.observeAgyCompactionsLocked(id, startedNew)
		defer n.observeAgyCompactionsLocked(id, false)
	}
	// A message that is only a slash command goes on its own: with the context block in front, an agent that runs its own
	// commands (Antigravity's /compact) takes the line for plain text, records it as `/compact/compact` and runs nothing.
	// The snapshot is not marked as sent, so the next message carries it. A conversation's first message keeps its block:
	// it holds the instructions the runtime needs. Antigravity's own workflow commands are different: agy still needs
	// them at byte 0, but they run with Persona context, which its runtime puts after the command body.
	workflow := false
	isInbox := origin == originInbox || (!originKnown && st.Origin == originInbox)
	if h.agent() == agentprompt.Antigravity {
		if ordered, ok := agentprompt.WorkflowCommand(text); ok {
			// Keep workflow commands out of bare control-command handling (so Persona context, beforeSend, and
			// ttft/working tracking remain intact even on restricted conversations), and promote to byte 0 only
			// for trusted non-inbox, non-guest sessions.
			workflow = true
			if !isInbox && !isGuest {
				text = ordered
			}
		}
	}
	command := nodekit.RuntimeCommandOnly(text, len(images)) && !st.AwaitingFirstMessage && !workflow
	if rotates {
		// The new native session has none of the conversation: this input carries the full context and the
		// compaction recovery, as the first input after a compaction does.
		n.logf("assistant %s: the runtime starts a new session for its changed supervision policy: the message carries the full context", short(id))
		n.contextCompacted(id)
	}
	live, commit := "", func() {}
	if !command {
		if !public {
			live, commit = n.turnContext(id, n.assistantContextForCwd(id, cwd, text))
		}
		// Antigravity loads .agents/rules on every turn. Other generic runtimes have no verified native
		// rule-directory contract, so carry the exact split remainder alongside their bounded AGENTS.md.
		if h.agent() != "agy" {
			remainder, err := assistantInstructionRemainder(cwd, h.agent() != "claude")
			if err != nil {
				return "", err
			}
			if wrapped := prompts.RenderRuntimeInstructionRemainder(remainder); wrapped != "" {
				live = joinInstructionRemainderAndPolicy(wrapped, live)
			}
		}
		if !noOwnerData && st.AwaitingFirstMessage {
			memoryTools := h.remoteAgent() && origin != originInbox && n.guestOf(id) == nil && !visitor && cwd != "" && identity.IsAssistantDir(filepath.Clean(cwd))
			if inst := n.runtimeInstructionsWithTools(cwd, firstMemory, memoryTools); inst != "" {
				live = strings.TrimSpace(inst + "\n" + live)
			}
		}
	}
	if len(selected) > 0 && !noOwnerData {
		skillBlock := selectedSkillInstructions(selected)
		if live != "" {
			live = strings.TrimSpace(live + "\n" + skillBlock)
		} else {
			live = skillBlock
		}
	}
	params := map[string]any{"session_id": id, "text": text}
	if len(images) > 0 {
		params["images"] = images
	}
	// Forward explicit client_msg_id and independent relay once_id without mixing them (#5225, #33163).
	runtimeextras.ApplyRuntimeSendIDs(ctx, params, clientMsgIDFrom(ctx))
	for k, v := range turn {
		params[k] = v
	}
	if live != "" && !noOwnerData {
		params["context"] = live
	}
	if supportsPolicy && !noOwnerData {
		params["supervision_instructions"] = system
	}
	if wake, a2a := ctx.Value(a2aIdleKey{}).(bool); a2a && wake {
		params["a2a_wake_on_send"] = true
	}
	var resumePendingOrigin *pendingOriginStart
	if origin == originInbox && !noOwnerData {
		params["origin"] = originInbox
		if inboxPolicy != nil {
			params["inbox_policy"] = *inboxPolicy
		}
		// Always issue a fresh one-time origin_token on inbox session.send (including right after session.start)
		// so that if the worker crashed and respawned before session.send, the companion can synchronously
		// re-attest the new worker PID before loadSession.
		resumeToken := randHex(16)
		if !startedNew && originChanged {
			resumePendingOrigin = n.runtimes.beginOriginStartTransition(h, resumeToken, originInbox, launcher, cwd, id)
			defer n.runtimes.abortOriginStart(resumePendingOrigin)
			params["restart_worker"] = true
		} else {
			resumePendingOrigin = n.runtimes.beginOriginStart(h, resumeToken, originInbox, launcher, cwd, id)
			defer func() {
				if resumePendingOrigin != nil {
					n.runtimes.abortOriginStart(resumePendingOrigin)
				}
			}()
		}
		params["origin_token"] = resumeToken
	} else if originChanged && !noOwnerData {
		n.runtimes.revokeOriginStartsForSession(h, id)
		params["origin"] = ""
		params["restart_worker"] = true
	}
	var resumePendingGuest *pendingGuestStart
	if useGuestPolicy {
		// Always issue a fresh one-time guest_token on guest session.send so a respawned worker must
		// synchronously re-attest its PID before loading or running a turn.
		resumeRoomID := ""
		if isGuest {
			resumeRoomID = st.GuestRoomID
		}
		resumePendingGuest = n.beginRuntimeGuestPolicy(h, params, guestKind, guestTools, launcher, cwd, resumeRoomID, id, false)
		defer func() {
			if resumePendingGuest != nil {
				n.runtimes.abortGuestStart(resumePendingGuest)
			}
		}()
	}
	compactCommand := command && nodekit.RuntimeCommandWord(text) == "/compact"
	var beforeSend *proto.Session
	if h.agent() == agyAgent && !command {
		if row, ok := h.row(id); ok {
			beforeSend = &row
		}
	}
	if runtimeInterjectFrom(ctx) && !command && !noOwnerData && !isInbox && !originChanged {
		native, err := n.steerRuntime(ctx, h, id, true)
		if err != nil {
			return "", err
		}
		if native {
			params["steer"] = true
		}
		if native && beforeSend != nil && beforeSend.Status == proto.StatusWorking {
			wrappedNote := "<persona-context>\n" + strings.TrimSpace(prompts.RenderInterject(prompts.Interject{Background: false})) + "\n</persona-context>"
			if existing, _ := params["context"].(string); existing != "" {
				params["context"] = strings.TrimSpace(existing + "\n\n" + wrappedNote)
			} else {
				params["context"] = wrappedNote
			}
		}
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeSendCallTimeout(h))
	defer cancel()
	var said json.RawMessage
	sentAt := time.Now()
	ttftGen := h.currentProfileGen()
	ttftKey := n.runtimeTrackKey(h, ttftGen, id)
	if !command {
		n.ttft.armOwned(ttftKey, h.serial, ttftGen, sentAt, "")
	}
	requestedSendMode, _ := params["mode"].(string)
	if ack := n.runtimeModeAckOf(id); requestedSendMode == "" || ack.host != h || ack.mode != requestedSendMode {
		n.setRuntimeModeAck(id, h, "") // a turn that may change the mode confirms nothing until the runtime answers (#25843)
	}
	sendAutoDegraded := false
	n.invalidateRuntimeReadFlights(id)
	defer n.invalidateRuntimeReadFlights(id)
	if main && isAgy && !writeProfile.Sandboxed() {
		h.writeSandboxed.Delete(id)
	}
	finishAgy := n.runtimes.agyWorkBegin(h, "session.send", id)
	err := telemetry.NodeSendOf(ctx).Runtime(&said, func() error { return h.peer.Call(cctx, "session.send", params, &said) })
	if err != nil && revision && !revisionDeferred && supportsPolicy && !noOwnerData && rpcCode(err) == assistantwire.CodeConversationBusy {
		// The runtime still works although its row did not say so (it refuses a policy change until its turn ends, and
		// nothing was typed): the message goes in on the policy and card it runs, as above.
		policy, style, customPrompt, revisionDeferred = st.SupervisionInstructions, st.StyleInstructions, st.SystemPrompt, true
		params["supervision_instructions"] = joinInstructionRemainderAndPolicy(joinInstructionRemainderAndPolicy(runtimeextras.RuntimeMainPolicy(main && isAgy, n.preparedPrompt(cwd).guidedReference, role, policy), style), customPrompt)
		n.logf("assistant %s: the runtime refused a revised supervision policy text for the same role (%s) while it works: sent again on the current text", short(id), role)
		rctx, rcancel := context.WithTimeout(ctx, runtimeSendCallTimeout(h))
		err = telemetry.NodeSendOf(ctx).Runtime(&said, func() error { return h.peer.Call(rctx, "session.send", params, &said) })
		rcancel()
	}
	if err != nil && origin != originInbox && !noOwnerData && !router && h.agent() == agyAgent && params["mode"] == "auto" && runtimeextras.IsAgyAutoModeUnavailableErr(err) {
		mode = proto.ModeBypass
		params["mode"] = mode
		sendAutoDegraded = true
		if !deferOriginPersist {
			n.noteModes(id, mode, recordedEffort)
			n.persistModes(id, mode, recordedEffort, modeExplicit)
			n.setAutoDegraded(id, true)
		}
		rctx, rcancel := context.WithTimeout(ctx, runtimeSendCallTimeout(h))
		err = telemetry.NodeSendOf(ctx).Runtime(&said, func() error { return h.peer.Call(rctx, "session.send", params, &said) })
		rcancel()
	} else if err == nil && router {
		if rErr := nodekit.CheckRouterSendResponse(true, said); rErr != nil {
			finishAgy(rErr, false)
			n.closeUnattestedRuntimeSession(ctx, h, id)
			return "", rErr
		}
	} else if err == nil && useGuestPolicy {
		if pm := nodekit.ResponsePermissionMode(said); pm != "" && pm != proto.ModeDefault {
			escErr := errors.New("guest runtime session escalated permission mode")
			finishAgy(escErr, false)
			if resumePendingGuest != nil {
				n.runtimes.releaseGuestStartRecForCall(resumePendingGuest, false, escErr)
				resumePendingGuest = nil
			}
			if isGuest {
				n.state.revokeGuest(id, guestKind)
			}
			n.closeUnattestedRuntimeSession(ctx, h, id)
			return "", escErr
		}
	} else if err == nil && origin != originInbox && !noOwnerData && !router && h.agent() == agyAgent && requestedSendMode == "auto" {
		if nodekit.ResponsePermissionMode(said) == proto.ModeBypass {
			mode = proto.ModeBypass
			sendAutoDegraded = true
			if !deferOriginPersist {
				n.noteModes(id, mode, recordedEffort)
				n.persistModes(id, mode, recordedEffort, modeExplicit)
				n.setAutoDegraded(id, true)
			}
		}
	}
	finishAgy(err, false)
	if err == nil && !rotates && runtimeAnswerFlag(said, "context_reset") {
		// The runtime started a new session although the node expected none (its record of the policy differed): the
		// next input carries everything again, so nothing the model needs stays lost.
		n.logf("assistant %s: the runtime reported a new session the node did not expect: the next message carries the full context", short(id))
		n.contextCompacted(id)
	}
	if sent, _ := params["mode"].(string); err == nil && !isGuest && sent != "" {
		n.setRuntimeModeAck(id, h, runtimeSettledMode(said, sent)) // the mode the runtime took this turn in (#25843)
	}
	if resumePendingOrigin != nil && (startedNew || !originChanged) {
		n.runtimes.releaseOriginStartRecForCall(resumePendingOrigin, err == nil && runtimeAnswerFlag(said, "queued"), err)
		resumePendingOrigin = nil
	}
	if resumePendingGuest != nil {
		n.runtimes.releaseGuestStartRecForCall(resumePendingGuest, err == nil && runtimeAnswerFlag(said, "queued"), err)
		resumePendingGuest = nil
	}
	if err == nil && origin == originInbox && !startedNew && originChanged && resumePendingOrigin != nil {
		if attestedID, attested := n.runtimes.abortOriginStartIfUnattested(resumePendingOrigin); !attested || attestedID != id {
			n.closeUnattestedRuntimeSession(ctx, h, id)
			return "", errors.New("antigravity inbox session failed origin re-attestation")
		}
	}
	if err = runtimeextras.NormalizeAgyPreExecError(isAgy, err, cmp.Or(launcher, agyAgent)); err != nil {
		n.logRuntimeSendErr(h, "session.send", id, err)
		if origin == originInbox && !startedNew && originChanged && resumePendingOrigin != nil {
			if attestedID, attested := n.runtimes.abortOriginStartIfUnattested(resumePendingOrigin); attested && attestedID == id {
				n.closeUnattestedRuntimeSession(ctx, h, id)
			}
		}
		if runtimeextras.ReclaimFailedNewAgySession(startedNew && !known && isAgy, id, err, func(sid string) {
			releaseEnv()
			n.closeUnattestedRuntimeSession(ctx, h, sid)
			if n.state != nil {
				n.state.delete(sid)
			}
		}) {
			h.writeSandboxed.Delete(id)
		}
		if !command && !maybeDelivered(err) {
			n.ttft.disarmOwned(ttftKey, h.serial, ttftGen, sentAt)
		}
		if isRPCError(err) {
			return "", n.localizeSupervisionRefusal(ctx, n.runtimeBackgroundRefusal(ctx, id, err))
		}
		return "", fmt.Errorf("%s: %w", h.label(), err)
	}
	if deferOriginPersist {
		if origin != originInbox {
			n.runtimes.demoteAttestedWorker(h, id)
		}
		n.state.updateOrCreate(id, sessionState{Cwd: cwd, Launcher: launcher}, func(cur *sessionState) bool {
			cur.Origin, cur.OriginKnown = origin, originKnown
			cur.Launcher = cmp.Or(cur.Launcher, launcher)
			cur.Cwd = cmp.Or(cur.Cwd, cwd)
			cur.RuntimeAssistant = true
			return true
		})
		n.noteModes(id, mode, recordedEffort)
		n.persistModes(id, mode, recordedEffort, modeExplicit && origin != originInbox)
		if sendAutoDegraded {
			n.setAutoDegraded(id, true)
		} else if modeExplicit && mode != "" && mode != "auto" {
			n.setAutoDegraded(id, false)
		}
	}
	bindCache(id)
	n.inputAccepted(ctx, id, previousStopAt, false)
	if h.agent() == agyAgent {
		n.clearAgyStopped(id, sentAt)
	}
	queued := runtimeAnswerFlag(said, "queued")
	if main && isAgy && !queued && params["steer"] != true {
		writeboundary.StoreConfinement(&h.writeSandboxed, id, writeProfile.ConfinementKey())
	}
	if queued {
		if !command {
			n.ttft.disarmOwned(ttftKey, h.serial, ttftGen, sentAt)
		}
		sessionexec.MarkQueued(ctx, runtimeAnswerFlag(said, "queued_durable"))
	}
	if !compactCommand && !queued && (st.AwaitingFirstMessage || beforeSend != nil) {
		n.noteRuntimeWorking(h, id, beforeSend)
	}
	if supportsPolicy && (st.SupervisionInstructions != policy || st.StyleInstructions != style || st.SystemPrompt != customPrompt || roleKnown && st.SupervisionRole != role) || router && st.SessionProfile != string(assistantwire.SessionProfileRouter) {
		n.state.update(id, func(cur *sessionState) bool {
			nodekit.ApplyRuntimePostSendState(supportsPolicy, router, roleKnown, policy, style, customPrompt, role, &cur.SupervisionInstructions, &cur.StyleInstructions, &cur.SystemPrompt, &cur.SupervisionRole, &cur.SessionProfile)
			return true
		})
	}
	commit()
	if compactCommand {
		// The runtime summarizes the conversation: the blocks it was told are gone, so the next message tells it everything
		// again, as after Persona's own compaction.
		n.explicitRuntimeContextCompacted(id, agyCompaction)
	}
	awaitList(n.notifySessionsSoon()) // as a Claude conversation's send: not the whole list's time
	return id, nil
}

type clientMsgIDKey struct{}

// withClientMsgID: the message ctx's assistant send delivers came with client_msg_id id (the app's, a channel's…; ""
// none). A runtime gets it with the message (assistantSendRuntime); Claude's and Codex's lines get it from echo.go.
func withClientMsgID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, clientMsgIDKey{}, id)
}

func clientMsgIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(clientMsgIDKey{}).(string)
	return id
}

// assistantSendResult builds the assistant.send answer: queued (the runtime holds the input behind its active turn;
// nil: this send cannot tell, left out), queued_durable, duplicate (a repeat answered with its first send's receipt:
// nothing new went in), and the permission_mode a runtime may have degraded to.
func (n *Node) assistantSendResult(id string, queued *sessionexec.QueueReceipt) map[string]any {
	res := map[string]any{"session_id": id}
	if queued != nil {
		res["queued"] = queued.Queued()
		if queued.Durable() {
			res["queued_durable"] = true
		}
		if queued.Replayed() {
			res["duplicate"] = true
		}
	}
	if id != "" {
		if n.codexAssistantTitle(id) != nil {
			res["codex_title"] = true
		}
		if m := n.assistantModeOf(id); m != "" {
			res["permission_mode"] = m
		}
		if runtimeSessionID(id) && n.guestOf(id) != nil {
			res["guest_runtime"] = true
		}
	}
	return res
}

// assistantModeOf is the permission mode the conversation was last set to (session.modes, or a message's),
// falling back to the persisted session state after a node restart, "" none.
func (n *Node) assistantModeOf(id string) string {
	n.mu.Lock()
	mode := n.modes[id].Mode
	n.mu.Unlock()
	if mode != "" || n.state == nil {
		return mode
	}
	st, _ := n.state.get(id)
	return st.AppMode
}

// assistantInterruptRuntime stops the turn of an assistant conversation a runtime runs; nothing when it is away.
func (n *Node) assistantInterruptRuntime(ctx context.Context, id string) error {
	h, label, _ := n.runtimes.belongs(id)
	if h == nil {
		return n.runtimeAway(ctx, label)
	}
	_, err := n.interruptRuntimeTurn(ctx, h, id, false)
	if err == nil {
		n.runtimes.revokeOriginStartsForSession(h, id)
		n.runtimes.revokeGuestStartsForSession(h, id)
	}
	return err
}

// interruptRuntimeTurn asks the current owner to stop just the turn. Only
// an explicit Stop revokes the conversation's startup authorizations.
func (n *Node) interruptRuntimeTurn(ctx context.Context, h *runtimeConn, id string, interactive bool) (bool, error) {
	if h != nil && h.quarantined() {
		return false, runtimeextras.ErrRuntimeQuarantined(h.label())
	}
	dctx := runtimeDispatchFrom(ctx)
	if n.runtimes != nil {
		if _, err := n.runtimes.checkDispatchCtx(h, id, isAgyDesktopSessionID(id), dctx); err != nil {
			return false, err
		}
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeCallTimeout)
	defer cancel()
	var out json.RawMessage
	n.invalidateRuntimeReadFlights(id)
	defer n.invalidateRuntimeReadFlights(id)
	finishAgy := n.runtimes.agyWorkBegin(h, "session.interrupt", id)
	err := h.peer.Call(cctx, "session.interrupt", nodekit.InterruptParams(id, interactive), &out)
	settled := runtimeAnswerFlag(out, "settled")
	finishAgy(err, settled)
	return settled, err
}

// closeUnattestedRuntimeSession immediately terminates a runtime session that failed origin attestation or
// self-escalated permissions, clearing any bound worker PID so no turn or MCP call can use it.
func (n *Node) closeUnattestedRuntimeSession(ctx context.Context, h *runtimeConn, id string) (err error) {
	if id == "" {
		return nil
	}
	if n.runtimes != nil {
		n.runtimes.revokeOriginStartsForSession(h, id)
		n.runtimes.revokeGuestStartsForSession(h, id)
	}
	if h != nil && h.peer != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = h.peer.Call(cctx, "session.close", map[string]any{"session_id": id}, nil)
	}
	if n.runtimes != nil {
		n.runtimes.clearAttestedWorker(h, id)
	}
	return err
}

// runtimeStartWith starts a session on h with params (cwd and the rest) and lists it right away (runtimeStart).
func (n *Node) runtimeStartWith(ctx context.Context, h *runtimeConn, params map[string]any) (*proto.Session, error) {
	s, _, err := n.runtimeStartWithAck(ctx, h, params, nil)
	return s, err
}

func (n *Node) runtimeStartWithAck(ctx context.Context, h *runtimeConn, params map[string]any, visitorBefore map[string]bool) (*proto.Session, bool, error) {
	cctx, cancel := context.WithTimeout(ctx, runtimeStartBudget)
	defer cancel()
	callParams := maps.Clone(params)
	if callParams == nil {
		callParams = map[string]any{}
	}
	if ms := runtimeextras.RuntimeStartTimeoutMS(cctx); ms > 0 {
		callParams["timeout_ms"] = ms
	}
	startGen := h.currentProfileGen()
	given, _ := callParams["session_id"].(string)
	cwd, _ := callParams["cwd"].(string)
	defer n.runtimes.underWay.Begin(h.id(), given)()
	answered, err := n.startVisitorAs(ctx, h, visitorBefore, given, cwd, "")
	if err != nil {
		return nil, false, err
	}
	var raw json.RawMessage
	if err := h.peer.Call(cctx, "session.start", callParams, &raw); err != nil {
		return nil, false, answered("", err)
	}
	sess, isolated, err := nodekit.DecodeRuntimeStartReply(raw)
	if err = cmp.Or(err, answered(sess.SessionID, nil)); err != nil {
		return nil, false, err
	}
	if visitorBefore != nil && h.agent() == piAgent {
		if err := n.claimVisitor(visitorBefore, sess.SessionID, sessionState{}); err != nil {
			return nil, false, err
		}
	}
	s, err := n.listStartedAtGen(h, startGen, sess, "")
	return s, isolated, err
}

func (n *Node) runtimeInstructionsWithTools(cwd, memDir string, memoryTools bool) string {
	r := prompts.RuntimeInstructions{Dir: memDir, MemoryTools: memoryTools}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, g := range n.assistantLark(ctx).Gates {
		if g.Tool != nil && n.gateScript(cwd, &g) != "" {
			r.Gates = append(r.Gates, prompts.RuntimeGate{Title: g.Title, Command: g.Command, Tool: g.Tool.Name})
		}
	}
	return runtimeextras.FirstTurnInstructions(r)
}

// assistantRuntimeSkillsForSend refreshes skills only while this process still has the prepare's connector state.
// After a restart, disk state can prove only the instruction fallback; running a full sync then would treat forgotten
// connectors as signed out and remove their skills before the manager's next prepare.
func (n *Node) assistantRuntimeSkillsForSend(cwd string) {
	if n.assistantDirectoryPrepared(cwd) {
		n.assistantRuntimeSkills(cwd)
		return
	}
	if n.assistantInstructionDirectoryPrepared(cwd) {
		n.restoreAssistantInstructionFallback(cwd)
	}
}

// assistantRuntimeSkills puts the assistant's skills where agent runtimes look for a project's (<cwd>/.agents/skills),
// beside Claude's (.claude/skills, assistantLarkEnv).
func (n *Node) assistantRuntimeSkills(cwd string) {
	n.syncRuntimeSkillDir(cwd, filepath.Join(cwd, ".agents", "skills"))
	n.restoreAssistantInstructionFallback(cwd)
}

func (n *Node) restoreAssistantInstructionFallback(cwd string) {
	n.assistantSkillsMu.Lock()
	defer n.assistantSkillsMu.Unlock()
	if assistantskills.ViewsGuideReady(cwd) {
		return
	}
	mode, err := os.ReadFile(filepath.Join(cwd, assistantInstructionMode))
	if err != nil || string(mode) != assistantInstructionModeViews {
		return // compact view instructions were never selected for this directory
	}
	full, err := os.ReadFile(filepath.Join(cwd, assistantInstructionFallback))
	if err != nil {
		n.logger.Printf("assistant: restore complete instructions: %v", err)
		return
	}
	nonClaude, err := os.ReadFile(filepath.Join(cwd, assistantNonClaudeFallback))
	if err != nil && !os.IsNotExist(err) {
		n.logger.Printf("assistant: restore complete non-Claude instructions: %v", err)
		return
	}
	if err := writeAssistantInstructionFiles(cwd, string(full), string(nonClaude)); err != nil {
		n.logger.Printf("assistant: restore complete instructions: %v", err)
		return
	}
	// Stay on the complete form until a later prepare verifies the managed skill again.
	if err := writeIfChanged(filepath.Join(cwd, assistantInstructionMode), []byte(assistantInstructionModeFull)); err != nil {
		n.logger.Printf("assistant: record complete-instruction fallback: %v", err)
	}
}

// gateScript finds a command gate's skill in this runtime view, the owner's skills, or the main assistant.
func (n *Node) gateScript(cwd string, g *proto.CommandGate) string {
	if g == nil {
		return ""
	}
	return assistantskills.GateScript(cwd, n.assistantDirOf(".persona/assistant"), assistantskills.UserDir(), g.Script)
}

// gateTool is the command gate offering the runtime tool name, nil when none does.
func (n *Node) gateTool(name string) *proto.CommandGate {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, g := range n.assistantLark(ctx).Gates {
		if g.Tool != nil && g.Tool.Name == name {
			return &g
		}
	}
	return nil
}

// gateTools are the runtime tools of the command gates whose skill is on this machine (the user's skills, or already
// in the assistant's directory).
func (n *Node) gateTools() []proto.Tool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out []proto.Tool
	for _, g := range n.assistantLark(ctx).Gates {
		if g.Tool == nil || g.Tool.Name == "" {
			continue
		}
		if n.gateScript(identity.AssistantDir(n.home), &g) == "" {
			continue
		}
		out = append(out, proto.Tool{Name: g.Tool.Name, Description: g.Tool.Description, InputSchema: gateToolSchema(g),
			Shell: []string{g.Command, g.Script}})
	}
	return out
}

func gateToolSchema(g proto.CommandGate) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"args"}, "properties": map[string]any{
		"args": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
			"description": "The words after " + g.Command + ": METHOD PATH [JSON body] and its flags, one per item"}}})
	return raw
}

// assistantGateTool runs a gated command for an assistant conversation on a runtime: the gate decides first, as for a
// Bash call of Claude's or a local assistant_environment runtime's (larkCheckOutcome: reads go, writes are confirmed on
// the phone with editable text for eligible proxy-authenticated send/reply calls, the configured rules deny), then the
// skill's script runs here with the gate's credentials in its environment only.
func (n *Node) assistantGateTool(ctx context.Context, g *proto.CommandGate, session string, raw json.RawMessage) proto.ToolResult {
	var a struct {
		Args []string `json:"args"`
	}
	if json.Unmarshal(raw, &a) != nil || len(a.Args) == 0 {
		return proto.TextResult(`args: the words after `+g.Command+`, e.g. ["GET", "/me"]`, true)
	}
	if gateUsageRequested(a.Args) {
		return proto.TextResult(gateUsage(g.Command), true)
	}
	st, _ := n.state.get(session)
	cwd := st.Cwd
	if cwd == "" {
		cwd = identity.AssistantDir(n.home)
	}
	env, release := n.assistantLarkEnv(cwd, session) // also syncs the skills into .claude/skills
	defer release()                                  // this run's address at the gate proxy
	script := n.gateScript(cwd, g)
	if script == "" {
		return proto.TextResult("这台电脑上没有 "+g.Command+" 所在的技能（"+g.Script+"）", true)
	}
	words := make([]string, len(a.Args))
	for i, w := range a.Args {
		words[i] = shellQuote(w)
	}
	command := g.Command + " " + strings.Join(words, " ")
	ix := proto.Interaction{
		ID:           "ix_" + randHex(6),
		SessionID:    session,
		Cwd:          cwd,
		CreatedAt:    time.Now().UTC(),
		ExpiresAt:    time.Now().Add(nodeclient.HookTimeout).UTC(),
		ToolName:     g.Tool.Name,
		ToolInput:    raw,
		SessionTitle: filepath.Base(cwd),
	}
	if s, _, ok := n.runtimes.rowOf(session); ok && s.Title != "" {
		ix.SessionTitle = s.Title
	}
	cfg := n.assistantLark(ctx)
	call, _, original, editable := n.editableLarkCall(cfg, command, cwd)
	if editable {
		ix.EditableText = original
	}
	out, err := n.larkCheckOutcome(ctx, session, cwd, command, ix)
	if err != nil {
		return proto.TextResult("没有执行："+err.Error(), true)
	}
	if out.decision != "allow" {
		return gateToolDenyResult(out)
	}
	editedApplied := editable && out.editedText != "" && (out.editedText != original || out.editedFrom != "")
	if editable && out.editedText != "" && out.editedText != original {
		card := out.card
		if card.InteractionID == "" {
			card.InteractionID = ix.ID
		}
		if err := n.applyLarkProxyEdit(ctx, cfg, session, card, call, out.editedText); err != nil {
			return proto.TextResult("没有执行："+err.Error(), true)
		}
	}
	rctx, cancel := context.WithTimeout(ctx, gateToolTimeout)
	defer cancel()
	res := runGateScript(rctx, g.Command, script, a.Args, cwd, env)
	if editedApplied {
		res = appendEditedExecutionErrorNotice(res, out.editedText)
	}
	return res
}

func appendEditedExecutionErrorNotice(res proto.ToolResult, editedText string) proto.ToolResult {
	if !res.IsError {
		return res
	}
	notice := proto.EditedExecutionErrorNotice(editedText)
	if notice == "" {
		return res
	}
	if len(res.Content) == 0 {
		res.Content = []proto.Content{{Type: "text", Text: notice}}
		return res
	}
	res.Content = slices.Clone(res.Content)
	for i := len(res.Content) - 1; i >= 0; i-- {
		if res.Content[i].Type == "text" {
			if strings.TrimSpace(res.Content[i].Text) == "" {
				res.Content[i].Text = notice
			} else {
				res.Content[i].Text = strings.TrimRight(res.Content[i].Text, "\n") + "\n\n" + notice
			}
			return res
		}
	}
	res.Content = append(res.Content, proto.Content{Type: "text", Text: notice})
	return res
}

// gateToolDenyResult maps a non-allow larkCheckOutcome to an MCP tool result, keeping detached pending cards as
// non-error WaitingText/ClarifyingText, preserving owner deny notes, and avoiding misleading retry prompts on dismiss.
func gateToolDenyResult(out larkCheckOutcome) proto.ToolResult {
	switch {
	case out.pending:
		msg := strings.TrimSpace(out.reason)
		if msg == "" {
			msg = approvalops.WaitingText + " The command was not executed."
		}
		return proto.TextResult(msg, false)
	case out.dismiss:
		msg := strings.TrimSpace(out.reason)
		if msg == "" {
			msg = "审批已取消或未完成，没有执行，请勿自动重试。"
		}
		return proto.TextResult(msg, true)
	case out.userDenied:
		if out.userNote != "" {
			return proto.TextResult("没有执行（用户已拒绝）："+out.userNote, true)
		}
		msg := strings.TrimSpace(out.reason)
		if msg == "" {
			msg = "用户拒绝了这次操作，没有执行。"
		}
		return proto.TextResult(msg, true)
	default:
		msg := strings.TrimSpace(out.reason)
		if msg == "" {
			msg = "权限校验未放行，无法执行该操作。"
		}
		return proto.TextResult("没有执行："+msg, true)
	}
}

// gateOutputCap is how much of a gated command's output goes back to the assistant; gateOutputNotice follows it when
// there was more.
const gateOutputCap = 64 * 1024

const gateOutputNotice = "\n…（输出太长，后面的没有放进来；用 -o 写到文件里再读）"

// runGateScript runs a gated command's skill script with bash in cwd and returns its combined output as the tool's
// result: an error result when it exits non-zero (with its output) or cannot run. The script runs in a process group of
// its own (killGroupOnCancel): at ctx's end the whole group is killed, and a child that still holds the output pipe
// (sleep 300 &) no longer keeps the call waiting past WaitDelay. On Unix the group is also stopped once the script has
// exited, so what it left running does not outlive the call. Only the first gateOutputCap bytes are kept in memory.
func runGateScript(ctx context.Context, name, script string, args []string, cwd string, env []string) proto.ToolResult {
	cmd := osproc.BashCommand(ctx, append([]string{script}, args...)...) // Windows: Git Bash, never WSL's bash.exe
	cmd.Dir, cmd.Env = cwd, append(withoutEnv(os.Environ(), []string{categoriesEnv}), env...)
	killGroupOnCancel(cmd)
	osproc.MSYSCmdLine(cmd) // after killGroupOnCancel replaced SysProcAttr: arguments as Git Bash splits them
	out := &cappedBuffer{max: gateOutputCap}
	cmd.Stdout, cmd.Stderr = out, out // the same comparable writer: exec calls it from one goroutine at a time
	if err := cmd.Start(); err != nil {
		return proto.TextResult(name+": "+err.Error(), true)
	}
	err := cmd.Wait()
	if runtime.GOOS != "windows" {
		// The group outlives its leader while a member is left; already empty is ESRCH. Not on Windows: there the
		// stop is taskkill /T by the leader's pid, which is gone (and may be reused) once it has exited.
		_ = osproc.StopGroup(cmd.Process.Pid, true)
	}
	if errors.Is(err, exec.ErrWaitDelay) { // the script exited 0; a child it left held the pipe until WaitDelay
		err = nil
	}
	text := string(out.buf)
	if out.dropped > 0 {
		text += gateOutputNotice
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return proto.TextResult(name+": "+err.Error(), true)
	}
	return proto.TextResult(text, err != nil)
}

// cappedBuffer keeps the first max bytes written to it and counts the rest without holding them.
type cappedBuffer struct {
	buf     []byte
	max     int
	dropped int64
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), b.max-len(b.buf))
	b.buf = append(b.buf, p[:keep]...)
	b.dropped += int64(len(p) - keep)
	return len(p), nil
}

func fileExists(p string) bool {
	return transcriptFileExistsIn(p, nil)
}

func transcriptFileExistsIn(p string, pass *codexListPass) bool {
	isDir, err := pass.pathPresence(p)
	return err == nil && !isDir
}

// runtimePolicyRotates is the node's half of the rotation rule (spec/fixtures/runtime-policy-rotation): a rotating
// runtime that carries this input's policy starts a new native session when the text it is sent (sending: policy and
// style card joined) differs from the text the conversation runs on (running). The OpenCode companion's
// rotationNeeded compares the same two strings.
func runtimePolicyRotates(rotating, carriesPolicy bool, sending, running string) bool {
	return rotating && carriesPolicy && sending != running
}
