package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistant/hometerm"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The nodes' MCP tools (mcp.tools / mcp.call): an assistant conversation's or an agent's Persona tools. The manager
// lists and routes them: the phone's (the hub runs them on the connected phone), the connectors', Cua's and ego's
// (the extensions', in this process: ExtensionTools, internal/extmgr), and the assistant's own (here). The skills' gated commands' settings go to
// the assistant's machine only (assistant.lark).

// runtimeCLITool is the DEBUG app's own channel, for the user's scripts only: never a node's.
const runtimeCLITool = "phone_runtime_cli"

// mcpTools are the tools of an assistant conversation or an agent: the phone's, then those of the connectors that
// are ok and give their tools to agents too (mail); for the assistant also its own, then Cua's, ego's and those of
// the connectors only it gets (Feishu, GitHub…).
func (s *Service) mcpTools(ctx context.Context, assistant bool) []proto.Tool {
	ctx = i18n.With(ctx, s.lang(ctx))
	var agents, assistantOnly []proto.Tool
	if s.ext != nil {
		agents, assistantOnly = s.ext.AgentTools(ctx, assistant)
	}
	tools := append(s.phoneTools(ctx), agents...)
	if !assistant {
		tools = append(tools, toolsNamed(resourceToolNames)...)
	}
	if !assistant {
		tools = append(tools, s.knowledgeFolderTools(ctx)...)
		tools = append(tools, s.AgentTools()...)       // report_to_supervisor, todo_decisions, todo_decision_add, todo_bind_thread (agentToolNames)
		tools = append(tools, s.dispatchTools(ctx)...) // dispatch_start, dispatch_read, when agents.dispatch is on (dispatch.go)
	}
	if assistant {
		tools = append(tools, s.Tools(ctx)...)
		tools = append(tools, assistantOnly...)
		if s.externalRunSupervisionEnabled(ctx) {
			tools = withClubAgentTodoArgs(tools) // todo_id / todo_title on club_agent_start and club_agent_send (club_agent_runs.go)
		}
	}
	tools = append(tools, s.fileTransferTools(ctx)...) // file_transfer, unless agents.file_transfer is off (file_transfer.go)
	return localizedMCPTools(tools, s.toolLanguage(ctx))
}

// phoneToolTries is how many times a tool list asks the hub for the phone's tools, phoneToolRetry apart, before it takes the ones the hub last listed (#6422); tests shorten the wait.
var (
	phoneToolTries = 3
	phoneToolRetry = 500 * time.Millisecond
)

// keptPhoneTools is the phone's tools as the hub last listed them (ok: it has answered since the manager started).
type keptPhoneTools struct {
	mu    sync.Mutex
	tools []proto.Tool
	ok    bool
}

// phoneTools are the phone's tools for a tool list, as the hub lists them now. Tool refresh is driven by task links,
// not phone connectivity, and older MCP clients list only once. A list made while the hub can't answer (restarting,
// its link coming back) must not leave the model thinking the phone has no tools (#6422):
// the hub is asked again briefly, then the list it last gave is used. A call is still the phone's to refuse (a source
// turned off since). Only a manager the hub never answered lists none, as before.
func (s *Service) phoneTools(ctx context.Context) []proto.Tool {
	var err error
	for try := 1; ; try++ {
		var phone struct {
			Tools []proto.Tool `json:"tools"`
		}
		if err = s.appCall(ctx, assistantwire.AppPhone, assistantwire.PhoneTools, map[string]any{}, &phone); err == nil {
			tools := augmentPhoneNotifyTools(phone.Tools)
			k := &s.phoneKept
			k.mu.Lock()
			k.tools, k.ok = slices.Clone(tools), true
			k.mu.Unlock()
			return tools
		}
		if try >= phoneToolTries || ctx.Err() != nil {
			break
		}
		t := time.NewTimer(phoneToolRetry)
		select {
		case <-ctx.Done():
			t.Stop()
		case <-t.C:
		}
		if ctx.Err() != nil {
			break
		}
	}
	k := &s.phoneKept
	k.mu.Lock()
	tools, ok := slices.Clone(k.tools), k.ok
	k.mu.Unlock()
	if !ok {
		s.logf("mcp tools: the phone's: %v; none listed yet, so none", err)
		return nil
	}
	s.logf("mcp tools: the phone's: %v; the %d the hub last listed", err, len(tools))
	return tools
}

// sessionMCPTools are machine's conversation session's tools: a guest conversation's only its own (guest.go; the
// node saying it is one, the hub not knowing it or not able to tell: none), any other's mcpTools. The set the process
// asked for (mcp.tools tool_set, on ctx: toolSetOf): "supervise", a background supervisor's round, narrows an
// assistant conversation's list to the round's (roundTools, supervise_round.go); none, or one this manager does not
// know, is the whole list.
func (s *Service) sessionMCPTools(ctx context.Context, machine, session string, assistant, guestHint bool) []proto.Tool {
	tools, err := s.sessionMCPToolsChecked(ctx, machine, session, assistant, guestHint)
	if err != nil {
		s.logf("mcp tools: %v", err)
		return []proto.Tool{}
	}
	return tools
}

// homeTerminalTools lists home_terminal_read (hometerm) where homeTerminalListed says; each call also checks that the owner sent its turn from a full device.
func (s *Service) homeTerminalTools(ctx context.Context, machine, session string) []proto.Tool {
	if !s.homeTerminalListed(ctx, machine, session) {
		return nil
	}
	return localizedMCPTools(toolsNamed([]string{hometerm.ToolName}), s.toolLanguage(ctx))
}

// homeTerminalListed: never a guest's conversation; one the user opened, or one still starting on machine whose origin
// is not noted yet (its first discovery comes while Start waits on assistant.send, startConversationOn), so the
// first message's list has it. The discovery cursor follows this (guardDiscoveryCursor).
func (s *Service) homeTerminalListed(ctx context.Context, machine, session string) bool {
	if session == "" || s.isGuest(ctx, machine, session) {
		return false
	}
	_, starting, several := s.startingSpace(machine, "")
	return s.userOpened(ctx, session) || (starting || several) && !s.originNoted(ctx, machine, session)
}

// Discovery with a cursor must distinguish a denied/empty list from a failed state read. Otherwise the failed list is cached until an unrelated link changes.
func (s *Service) sessionMCPToolsChecked(ctx context.Context, machine, session string, assistant, guestHint bool) ([]proto.Tool, error) {
	return s.sessionMCPToolsVisible(ctx, machine, session, assistant, guestHint, s.toolVisibilityDecision(ctx, machine, session, true), s.toolLanguage(ctx))
}

func (s *Service) sessionMCPToolsVisible(ctx context.Context, machine, session string, assistant, guestHint bool, visibility assistantwire.ToolVisibilityDecision, language string) (result []proto.Tool, resultErr error) {
	if extwire.IsWebBundleReviewSession(session) || visibility.Mode == assistantwire.ToolVisibilityFailClosed {
		return []proto.Tool{}, nil
	}
	defer func() {
		result = localizedMCPTools(visibility.Filter(result, compat.MCPToolIdentity), language)
	}()
	if assistant && !s.assistantDiscovery(ctx, machine, session) {
		s.logf("mcp tools: assistant discovery denied for machine %s session %s (tool_set=%q); falling back to agent tools", machine, short(session), toolSetOf(ctx))
		s.noteAssistantDenied(ctx, machine, session, "mcp.tools")
		assistant = false
	}
	allowed, guest, err := s.guestOf(ctx, machine, session)
	if err != nil {
		return nil, err
	}
	// A proxy reply's guest lists only its one tool, before any other guest's list (bot_handoff.go).
	if id, handoff, err := s.handoffOf(ctx, machine, session); guest && err == nil && handoff {
		_ = id
		return guestTools(s.larkModule().HandoffTools(), allowed), nil
	}
	// A group guest lists the reply tool and the owner-listed connector tools (bot_guest.go).
	if key, group, err := s.groupGuestOf(ctx, machine, session); guest && err == nil && group {
		_ = key
		// The connector tools come from the extensions' own list, agent-facing and assistant-only. mcpTools builds its list from the built-in catalog and panics on a connector's name.
		var connectorTools []proto.Tool
		if s.ext != nil {
			agents, assistantOnly := s.ext.AgentTools(ctx, true)
			for _, t := range append(agents, assistantOnly...) {
				if s.ext.ConnectorTool(t.Name) {
					connectorTools = append(connectorTools, t)
				}
			}
		}
		tools := guestTools(append(s.larkModule().HandoffTools(), connectorTools...), allowed)
		return slices.DeleteFunc(tools, func(t proto.Tool) bool { return isPrivateKnowledgeTool(t.Name) }), nil
	}
	if _, room, err := s.roomOf(ctx, machine, session); guest && err == nil && room {
		return guestTools(s.meetingRoomTools(), allowed), nil
	}
	if !guest {
		if guestHint {
			return []proto.Tool{}, nil
		}
		if !assistant && session != "" {
			if err := s.ensureTodosLoaded(ctx); err != nil {
				return nil, err
			}
		}
		tools := s.mcpTools(ctx, assistant)
		if _, ok := s.store().(systemEventStore); ok && machine != "" && session != "" {
			tools = append(tools, toolsNamed([]string{expandEventTool})...)
		}
		if assistant {
			tools = append(tools, s.healthTools(ctx, machine, session)...)
			tools = append(tools, s.externalSourceTools(ctx, machine, session)...)
			tools = append(tools, s.externalWatchTools(ctx, machine, session)...)
			tools = append(tools, s.homeTerminalTools(ctx, machine, session)...)
			tools = append(tools, s.inboxReconcileTools(ctx, machine, session)...)
			tools = exttools.FilterMainSpace(s.guardTools(ctx, machine, session, tools), s.ext, s.agentCallerSpace(ctx, machine, session))
			tools = append(tools, s.spaceTools(ctx, machine, session)...) // space_state_update (track_space_md.go)
		}
		if !assistant {
			if s.agentKnowledgeAllowed(ctx, machine, session) {
				tools = append(tools, toolsNamed(agentKnowledgeToolNames)...)
			}
			if lt := s.leaderTools(ctx, machine, session); len(lt) > 0 {
				tools = append(tools, lt...)
				if t, ok := s.moduleToolIfAvailable(ctx, modapi.SecondOpinionToolName); ok {
					tools = append(tools, t)
				}
			}
			tools = append(tools, s.spawnTools(ctx, machine, session)...)
			if t, ok := s.moduleToolIfAvailable(ctx, modapi.WebPublishToolName); ok &&
				webpublishadapt.AgentDiscoveryAllowed(ctx, s.modules.WebPublish(), s.id, firstNonEmpty(s.canonical(machine), machine), s.machineTrust(ctx, firstNonEmpty(s.canonical(machine), machine)), session) {
				tools = append(tools, t)
			}
		}
		cfg := s.a2aConfig(ctx)
		_, hasA2A := s.a2aStore()
		if hasA2A == nil && (session == "" && s.a2aMachineAllowed(ctx, cfg, s.canonical(machine)) ||
			s.a2aToolAllowed(ctx, cfg, a2aRef{s.canonical(machine), session})) {
			tools = append(tools, toolsNamed(assistantwire.A2AToolNames)...)
		}
		if assistant && toolSetOf(ctx) == toolSetSupervise {
			tools = roundTools(tools)
		}
		if assistant && s.asideListing(ctx, machine, session) {
			tools = s.asideTools(tools) // a side chat's read-only tools (aside_policy.go)
		}
		tools = foldadapt.FilterBaselineIfFolding(s.ToolFoldingOn(ctx), tools, s.toolFoldingScene(ctx, machine, session, assistant, false, tools), s.ToolFoldingSensitiveMode(ctx), s.ext, visibility.Allowlist)
		return tools, nil
	}
	// A plain guest's persisted allowlist names connector tools as they were when the guest was created. Intersect
	// the listed tools with the connectors that currently offer each name, so a connector removed or a name rebound
	// to an extension mcp_tools tool after the grant is never listed to the guest (the call path and the manager's
	// dispatch scope enforce the same boundary).
	tools := guestTools(s.mcpTools(ctx, assistant), allowed)
	if s.ext != nil {
		tools = slices.DeleteFunc(tools, func(t proto.Tool) bool { return !s.ext.ConnectorTool(t.Name) })
	}
	return slices.DeleteFunc(tools, func(t proto.Tool) bool { return isPrivateKnowledgeTool(t.Name) }), nil
}

// guestRefuses refuses a guest conversation's call of a tool it was not given (and any call of one the hub cannot
// tell about, or that the node says is a guest the hub does not know). A plain guest's persisted allowlist is also
// checked against the connector registry's CURRENT ownership: a granted name whose connector was removed and that
// now resolves to an extension mcp_tools tool must be refused here; the manager's dispatch scope is the race-safe
// backstop for a rebind between this check and dispatch.
func (s *Service) guestRefuses(ctx context.Context, machine, session, name string, guestHint bool) (proto.ToolResult, bool) {
	allowed, guest, err := s.guestOf(ctx, machine, session)
	switch {
	case err != nil:
		s.logf("mcp call %s: %v", name, err)
		return proto.TextResult("tool unavailable for the moment: "+name, true), true
	case !guest && guestHint:
		return proto.TextResult("unknown tool "+name, true), true
	case guest && (isPrivateKnowledgeTool(name) || !slices.Contains(allowed, name)):
		return proto.TextResult("unknown tool "+name, true), true
	}
	if guest {
		kind, _ := s.guestKindOf(ctx, machine, session)
		if !exttools.PlainGuestConnectorOnly(s.ext, kind, name) {
			return proto.TextResult("unknown tool "+name, true), true
		}
	}
	return proto.ToolResult{}, false
}

// mcpCall runs one: a connector's, Cua's or ego's at the hub (it says whether it is one of them), else the assistant's own (for its conversations), else the phone's.
func (s *Service) mcpCall(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) proto.ToolResult {
	name = compat.MCPToolIdentity(name)
	if err := s.toolVisibilityRefusal(ctx, machine, session, name, assistant); err != nil {
		return proto.TextResult(i18n.Localize(err, s.lang(ctx)), true)
	}
	return s.mcpCallWithOrigin(ctx, machine, session, name, args, assistant, "")
}

// mcpCallWithOrigin also takes the node's attested conversation origin. It is needed before assistant.send returns: the manager's origin book is written from the returned session afterwards.
func (s *Service) mcpCallWithOrigin(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool, origin string) proto.ToolResult {
	if extwire.IsWebBundleReviewSession(session) {
		return proto.TextResult(i18n.T(s.lang(ctx), "web-bundle.restricted_session"), true)
	}
	if res, refused := s.meetingRefuses(ctx, machine, session, name, assistant); refused {
		return res // a meeting's batch started this turn: only reading tools (meeting_turns.go)
	}
	if assistant && !s.assistantCaller(ctx, machine, session) {
		s.noteAssistantDenied(ctx, machine, session, name)
		return proto.TextResult(i18n.T(s.lang(ctx), "assistant-privacy.assistant_denied"), true)
	}
	if res, refused := s.inboxModelRefusal(ctx, machine, session, origin, name); refused {
		return res
	}
	if res, refused := s.asideModelRefusal(ctx, machine, session, origin, name, assistant); refused {
		return res // a side chat reads only (aside_policy.go)
	}
	if res, refused := s.inboxVisibilityToolRefusal(ctx, machine, session, origin, name, args); refused {
		return res
	}
	if isExternalSourceTool(name) || isExternalWatchTool(name) {
		if !assistant {
			return proto.TextResult("unknown tool "+name, true)
		}
		return s.Tool(ctx, ToolCall{Name: name, Arguments: args, MachineID: machine, SessionID: session})
	}
	if slices.Contains(resourceToolNames, name) {
		return s.resourceTool(ctx, machine, session, name, args)
	}
	if name == "secret_store" {
		return s.toolSecretStoreFor(ctx, machine, session, args, assistant)
	}
	if assistantwire.IsA2ATool(name) {
		return s.a2aTool(ctx, a2aRef{s.canonical(machine), session}, name, args)
	}
	if name == fileTransferTool { // Agents' and assistant conversations' alike (file_transfer.go)
		return s.fileTransferToolCall(ctx, machine, session, args, assistant)
	}
	if name == expandEventTool {
		return s.Tool(ctx, ToolCall{Name: name, Arguments: args, MachineID: machine, SessionID: session})
	}
	if isKnowledgeFolderTool(name) && !assistant {
		return s.Tool(ctx, ToolCall{Name: name, Arguments: args, MachineID: machine, SessionID: session})
	}
	if slices.Contains(agentKnowledgeToolNames, name) {
		if assistant || !s.agentKnowledgeAllowed(ctx, machine, session) {
			return proto.TextResult("unknown tool "+name, true)
		}
		return s.agentKnowledgeCall(ctx, name, args)
	}
	callerSpace := s.agentCallerSpace(ctx, machine, session)
	// Attach the conversation's caller-space/guest policy to the dispatch context. The manager enforces it against
	// its own atomic offer resolution (extmgr/serve.go), so the assistant's discovery-time lookup and the manager's
	// dispatch are not two independent authorization decisions a registry rebind can race.
	_, callerGuest, _ := s.guestOf(ctx, machine, session)
	ctx = connector.WithToolCallScope(ctx, callerSpace == "" && !callerGuest, callerGuest)
	extTool, extResult, extRefused := exttools.BeforeCall(s.ext, assistant, name, callerSpace)
	if extRefused {
		return extResult // NotOfferedResult is already an error result with the exact sentence
	}
	if s.ext != nil { // the connectors', Cua's, ego's: ctx is the node's call (its caller going away withdraws a card)
		if s.ext.ConnectorTool(name) || extTool { // a connector or an extension mcp_tools call is told where it comes from (connector_context.go)
			cc := s.connectorCallContext(ctx, session)
			ownerCaller := false
			if assistant && machine != "" && session != "" && !s.isRoom(session) {
				if _, guest, err := s.guestOf(ctx, machine, session); err == nil && !guest {
					ownerCaller = true
				}
			}
			if ownerCaller {
				if !s.isBackgroundSession(ctx, session) {
					cc.ConversationID = session
				}
				ctx = connector.WithOwnerCaller(ctx)
			} else {
				ctx = connector.WithoutOwnerCaller(ctx)
			}
			ctx = connector.WithCallContext(ctx, cc)
		}
		callerMachine := machine
		if name == "browser_fetch_download" {
			// The file belongs on the machine running this turn. Approval still belongs to the logical conversation.
			if caller, ok := ctx.Value(logicalAuthenticatedKey{}).(logicalAuthenticated); ok &&
				caller.Machine == machine && caller.Session == session && caller.current() {
				callerMachine = caller.PhysicalMachine
			}
		}
		binding, extArgs := takeClubAgentBinding(name, args) // Persona's to-do arguments never reach the connector
		if res, ok := s.ext.CallTool(ctx, callerMachine, session, name, extArgs, assistant); ok {
			res = s.inboxVisibilityToolResult(ctx, machine, session, origin, name, extArgs, res)
			if assistant && isClubAgentWrite(name) && s.ext.ConnectorTool(name) {
				return s.clubAgentTracked(context.WithoutCancel(ctx), session, name, extArgs, binding, res)
			}
			return res
		}
	}
	if !assistant && isAgentTool(name) {
		return s.agentTool(ctx, machine, session, name, args)
	}
	if !assistant && name == "task_spawn" {
		text, err := s.taskSpawn(ctx, machine, session, args)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(text, false)
	}
	if !assistant && name == "task_plan" { // only a task leader's agent has it (task_leader.go)
		return s.leaderTaskPlan(ctx, machine, session, args)
	}
	if !assistant && name == "task_review" {
		return s.leaderTaskReview(ctx, machine, session, args)
	}
	if !assistant && name == modapi.SecondOpinionToolName {
		if _, _, ok := s.leaderTask(ctx, machine, session); ok {
			if out, err, ran := s.runModuleTool(ctx, machine, session, name, args); ran {
				if err != nil {
					return proto.TextResult(err.Error(), true)
				}
				return proto.TextResult(out, false)
			}
		}
		return proto.TextResult("unknown tool "+name, true)
	}
	if name == modapi.WebPublishToolName {
		ctx = webpublishadapt.WithNodeOrigin(ctx, origin)
		if !assistant {
			if out, err, ran := s.runModuleTool(ctx, machine, session, name, args); ran {
				if err != nil {
					return proto.TextResult(err.Error(), true)
				}
				return proto.TextResult(out, false)
			}
			return proto.TextResult("unknown tool "+name, true)
		}
	}
	if !assistant && isDispatchTool(name) {
		return s.dispatchTool(ctx, machine, session, name, args)
	}
	// Per-conversation tools (not in Tools; handlers enforce eligibility) and the assistant's own tools.
	if assistant && (name == spaceStateTool || name == inboxreconcile.ToolName || name == hometerm.ToolName || slices.Contains(healthToolNames, name) || s.isOwnTool(ctx, name)) {
		return s.Tool(ctx, ToolCall{Name: name, Arguments: args, MachineID: machine, SessionID: session})
	}
	switch {
	case name == runtimeCLITool:
		return proto.TextResult("unknown tool "+name, true)
	case strings.HasPrefix(name, "phone_"):
		var phoneNotifyTitle, phoneNotifyBody, phoneNotifySpace string
		var phoneNotifyDecision notifyGateDecision
		if name == "phone_notify" {
			if s.isPageRoutineConversation(ctx, machine, session) {
				return proto.TextResult("phone_notify is not available to a dashboard routine; update the dashboard with page patch and Persona handles alerts", true)
			}
			if s.justMeNow(machine, session) {
				// A Just me turn (meeting_justme.go): a phone on the table shows its notifications to the room. As notify_user's: nothing goes out, the text stays in the conversation, which the meeting page shows.
				return proto.TextResult(justMeNotice(s.lang(ctx)), false)
			}
			// Local phone notifications follow the same privacy, push_cap, and decision-rights rules as notify_user.
			var a map[string]any
			if err := json.Unmarshal(args, &a); err != nil {
				return proto.TextResult(err.Error(), true)
			}
			title, _ := a["title"].(string)
			body, _ := a["body"].(string)
			pushLevel, _ := a["push_level"].(string)
			ownerQuote, _ := a["owner_quote"].(string)
			switch pushLevel {
			case "", assistantwire.LevelP0, assistantwire.LevelP1:
			default:
				return proto.TextResult("push_level must be P0 or P1", true)
			}
			space, _ := s.selfSpace(ctx, session)
			redacted := false
			if s.exitPolicy(ctx, title+"\n"+body, session, space).Redact {
				if a != nil {
					title, body = s.redactedNotice(ctx, s.lang(ctx), space)
					a["title"], a["body"] = title, body
					redacted = true
				}
			}
			phoneNotifyTitle, phoneNotifyBody, phoneNotifySpace = title, body, space
			allow, heldReason, decision := s.evaluatePhoneNotifyGate(ctx, machine, session, space, pushLevel, ownerQuote, time.Now())
			if !allow {
				s.recordNotify(ctx, machine, session, missedHeld)
				s.recordNotification(ctx, notificationEntry{
					kind:       assistantwire.NotificationKindNotifyUser,
					source:     "phone_notify",
					title:      phoneNotifyTitle,
					body:       phoneNotifyBody,
					machineID:  machine,
					sessionID:  session,
					space:      phoneNotifySpace,
					held:       true,
					heldReason: heldReason,
				})
				return proto.TextResult(phoneNotifyHeldText(s.lang(ctx), heldReason), false)
			}
			phoneNotifyDecision = decision
			stripped := false
			if a != nil {
				for _, key := range []string{"push_level", "owner_quote", "related_key", "hush"} {
					if _, has := a[key]; has {
						delete(a, key)
						stripped = true
					}
				}
				if phoneNotifyDecision.Hush {
					// Hush is server-owned: the model can neither force nor cancel it.
					a["hush"] = true
					stripped = true
				}
				if redacted || stripped {
					args, _ = json.Marshal(a)
				}
			}
		}
		var res proto.ToolResult
		params := map[string]any{"name": name, "args": args}
		mcpWaitParams(ctx, params)
		if err := s.appCall(ctx, assistantwire.AppPhone, assistantwire.PhoneCall, params, &res); err != nil {
			return proto.TextResult(err.Error(), true)
		}
		if name == "phone_notify" && !res.IsError {
			if phoneNotifyDecision.ConsumeQuoteKey != "" {
				s.consumeOwnerNotifyQuote(ctx, phoneNotifyDecision.ConsumeQuoteKey, time.Now())
			}
			s.recordNotify(ctx, machine, session, "")
			s.recordNotification(ctx, notificationEntry{
				kind:      assistantwire.NotificationKindNotifyUser,
				source:    "phone_notify",
				title:     phoneNotifyTitle,
				body:      phoneNotifyBody,
				machineID: machine,
				sessionID: session,
				space:     phoneNotifySpace,
			})
		}
		return phoneCreateResultWithSource(name, res)
	}
	return proto.TextResult("unknown tool "+name, true)
}

// phoneCreateResultWithSource carries the hub's executing-device attribution into the JSON that quick-result cards
// parse. Payload source claims are removed before attested values are added. Failures, malformed responses and
// unrelated tools keep their original content; legacy and queued payloads without source claims stay byte-identical.
func phoneCreateResultWithSource(tool string, res proto.ToolResult) proto.ToolResult {
	if tool != "phone_calendar_create_event" && tool != "phone_reminders_create" || res.IsError {
		return res
	}
	sourceName := strings.TrimSpace(res.SourceDeviceName)
	sourcePlatform := strings.TrimSpace(res.SourceDevicePlatform)
	res.SourceDeviceName, res.SourceDevicePlatform = sourceName, sourcePlatform
	res.Content = slices.Clone(res.Content)
	for i, content := range res.Content {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(content.Text), &payload); err != nil || payload == nil {
			continue
		}
		var state string
		queued := payload["state"] != nil && json.Unmarshal(payload["state"], &state) == nil && state == "queued"
		_, hasName := payload["source_device_name"]
		_, hasPlatform := payload["source_device_platform"]
		if (queued || sourceName == "" && sourcePlatform == "") && !hasName && !hasPlatform {
			continue
		}
		delete(payload, "source_device_name")
		delete(payload, "source_device_platform")
		if !queued {
			if sourceName != "" {
				raw, _ := json.Marshal(sourceName)
				payload["source_device_name"] = raw
			}
			if sourcePlatform != "" {
				raw, _ := json.Marshal(sourcePlatform)
				payload["source_device_platform"] = raw
			}
		}
		text, err := json.Marshal(payload)
		if err != nil {
			continue
		}
		res.Content[i].Text = string(text)
	}
	return res
}

// mailAttachment answers a node's mail.attachment: the bytes of the attachment mail_save_attachment saves on that
// machine (node/mailattachment.go), for a caller that could call the tool through mcp.call: not a work machine, an
// assistant conversation only when it is one, a guest only when it was given the tool; then the extensions decide
// whether the mail connector offers it to that caller (extmgr MailAttachment).
func (s *Service) mailAttachment(ctx context.Context, machine string, req proto.MailAttachmentRequest) (proto.MailAttachment, error) {
	// Not named "name": the i18n key check resolves constants by name across the package, and a constant called name would turn every "prefix."+name text wrapper into one whole key.
	const saveAttachmentTool = "mail_save_attachment"
	if err := s.toolVisibilityRefusal(ctx, machine, req.SessionID, saveAttachmentTool, req.Assistant); err != nil {
		return proto.MailAttachment{}, err
	}
	if req.Assistant && !s.assistantCaller(ctx, machine, req.SessionID) {
		return proto.MailAttachment{}, errors.New(i18n.T(s.lang(ctx), "assistant-privacy.assistant_denied"))
	}
	res, refused := s.guestRefuses(ctx, machine, req.SessionID, saveAttachmentTool, req.Guest)
	if !refused {
		res, refused = s.meetingRefuses(ctx, machine, req.SessionID, saveAttachmentTool, req.Assistant)
	}
	if refused {
		var why strings.Builder
		for _, c := range res.Content {
			why.WriteString(c.Text)
		}
		return proto.MailAttachment{}, errors.New(why.String())
	}
	if s.ext == nil {
		return proto.MailAttachment{}, errors.New("mail is not available")
	}
	return s.ext.MailAttachment(ctx, req)
}

// isOwnTool: name is one of the assistant's own tools.
func (s *Service) isOwnTool(ctx context.Context, name string) bool {
	for _, t := range s.Tools(ctx) {
		if t.Name == name {
			return true
		}
	}
	return false
}

// assistantLark is what the assistant's machine gets for its skills' commands (proto.AssistantLark): lark-cli's
// settings and rules, and the plugins' command gates (the hub's, app.call hub). The default assistant machine gets the
// full configuration; another machine gets otherMachineLark, which withholds credential-bearing configuration and
// keeps only credential-free relay metadata.
func (s *Service) assistantLark(ctx context.Context, machine string) (proto.AssistantLark, error) {
	policy := s.commandGate.Policy()
	if s.ext == nil {
		return proto.AssistantLark{Policy: policy}, nil
	}
	cfg, err := s.ext.AssistantLark(ctx)
	if err != nil {
		return cfg, err
	}
	cfg.Policy = policy
	if s.sameMachine(machine, s.settings(ctx).MachineID) {
		return cfg, nil
	}
	return otherMachineLark(cfg), nil
}

// otherMachineLark is what another personal machine's gate gets for the assistant conversations the manager starts
// there (a Lark /agent placed on it, #5479): the rules and lark-cli's name, so its lark-cli calls go by lark-cli's own
// risk levels instead of all being confirmed. It also gets relayed command gates without their Env or Auth: the local
// node generates their wrappers and proxy, and the manager retrieves the credentials when it answers gate.relay. Direct
// command gates, the extensions' MCP servers and the manager computer's profile stay here; that machine uses its
// lark-cli's default profile, and an absolute bin is looked up there by its base name.
func otherMachineLark(cfg proto.AssistantLark) proto.AssistantLark {
	out := proto.AssistantLark{Rules: cfg.Rules, Policy: cfg.Policy}
	for _, g := range cfg.Gates {
		if !g.Relay || g.BaseEnv == "" || g.SocketEnv == "" {
			continue
		}
		g.Env, g.Auth = nil, nil
		out.Gates = append(out.Gates, g)
	}
	if cfg.CLI != nil {
		out.CLI = &proto.LarkCLI{Bin: cfg.CLI.Bin}
		if out.CLI.Bin != "" {
			out.CLI.Bin = filepath.Base(out.CLI.Bin)
		}
	}
	return out
}

// assistantSummary is the text a gated command's card shows, as its plugin names what the ids are; false: none.
func (s *Service) assistantSummary(ctx context.Context, tool, summary string) (string, bool) {
	if tool == "" {
		return summary, false
	}
	if s.ext == nil {
		return summary, false
	}
	return s.ext.AssistantSummary(ctx, tool, summary)
}

// Localize only fixed built-in definitions, after discovery/permission filtering. The source slices and third-party tool contracts are never rewritten.
func localizedMCPTools(tools []proto.Tool, lang string) []proto.Tool {
	out := slices.Clone(tools)
	for i, t := range out {
		localized := prompts.LocalizeTool(prompts.MCPTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}, lang)
		out[i].Description, out[i].InputSchema = localized.Description, localized.InputSchema
	}
	return out
}

// A zero Service can enumerate its static tools without a configured hub.
func (s *Service) toolLanguage(ctx context.Context) string {
	if s.hub == nil {
		return ""
	}
	return string(s.lang(ctx))
}
