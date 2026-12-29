package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/mcpwaitreport"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardreceipt"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/phonetools"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// ---- the nodes' events and requests ----

// nodeEventCheckWait bounds the tombstone check of a node's event (#18578: never hold the node's read loop).
const nodeEventCheckWait = 3 * time.Second

// InputQueued takes the hub's report of a queued send as the node's own, less NodeEvent's segment check: it names a logical conversation.
func (s *Service) InputQueued(raw json.RawMessage) { s.nodeEvent(assistantwire.QueuedTurn(raw)) }

// NodeEvent takes a node's event before the hub does (devices.Options.Event); false: the hub does not get it.
func (s *Service) nodeEvent(machine, event string, params json.RawMessage) bool {
	if event == "launchers.changed" {
		s.models().LaunchersChanged(machine)
		s.resumeSetupRelays(context.Background(), machine, "")
		return false
	}
	if event == proto.EventTaintPivot {
		var ev proto.TaintPivotEvent
		if json.Unmarshal(params, &ev) == nil {
			s.autonomyEngine().ObserveTaintPivot(s.canonical(machine), ev)
		}
		return false
	}
	if !assistantwire.IsListNodeEvent(event) {
		check, cancel := context.WithTimeout(context.Background(), nodeEventCheckWait)
		err := s.conversationParamsAvailable(check, machine, params)
		cancel()
		if err != nil {
			return false
		}
	}
	var hook map[string]any
	if event == "hook.event" && json.Unmarshal(params, &hook) == nil {
		if sid, _ := hook["session_id"].(string); sid != "" {
			s.agentDecisionPrompt(machine, sid, hook)
		}
	}
	if event == "session.items" {
		// Raw runtime items invalidate an existing review before followedItems filters them for other consumers.
		s.topics().ItemsChanged(machine, params)
		s.observeToolItems(machine, params, SessionItems{})
	}
	if event == nodeproto.EventCompactDelivery {
		handleCompactDeliveryEvent(s, machine, params)
		return false
	}
	if !s.fleetOn() {
		return true
	}
	switch event {
	case "sessions.changed":
		// Reuse devices' decoded list instead of re-decoding the payload; nested slices are read-only.
		if s.devs != nil {
			if list, ok := s.devs.Sessions(machine); ok {
				s.setSessionsFromNode(machine, list, logicalhistory.Projection{})
				return false
			}
		}
		var p struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if json.Unmarshal(params, &p) == nil {
			s.setSessions(machine, p.Sessions)
		}
		return false // the hub gets the list as the apps do (fleet.sessions)
	case nodeproto.EventSessionTurn: // which message a turn runs: its third-party mark is that turn's (autonomy/taint)
		s.autonomyEngine().NoteNodeTurnJSON(s.canonical(machine), params)
		return false
	case "sessions.revs":
		s.syncPlanInteractions(machine)
	case "session.items": // the channels' (fleet_follow.go); the apps get them from the hub
		s.followedItems(machine, params)
	case "session.delta":
		s.followedDelta(machine, params)
	case "interaction.dismiss":
		var p nodeInteractionEnd
		if json.Unmarshal(params, &p) == nil {
			s.endNodeInteraction(p, "dismissed", "The approval was dismissed on the computer; this card did not apply the change.", &proto.Resolution{Dismiss: true, AnsweredBy: proto.AnsweredByTerminal})
		}
		return false
	case "interaction.cancel":
		var p nodeInteractionEnd
		if json.Unmarshal(params, &p) == nil {
			s.endNodeInteraction(p, "cancelled", "The approval was cancelled on the computer; nothing changed.", nil)
		}
		return false
	case "codex.interactions": // the Codex questions and approvals open on this machine (fleet_ix_codex.go)
		s.syncCodexInteractions(machine, params)
		return false
	case "hook.event":
		if p := hook; p != nil {
			if sid, _ := p["session_id"].(string); sid != "" {
				// A report-only hook (node/globalhooks.go) is not Persona's hooks running in the session: it asks for
				// no card, so it must not hold the screen's back (hasHooks). Its Stop still counts for stopDuplicate.
				if p["report_only"] != true {
					s.fleet.mu.Lock()
					if s.fleet.hooked == nil {
						s.fleet.hooked = map[[2]string]bool{}
					}
					s.fleet.hooked[[2]string{machine, sid}] = true
					s.fleet.mu.Unlock()
				}
				s.resetIdleObservation(machine, sid)
				s.noteStop(machine, sid, p)
				s.meetingHooks().Prompt(machine, sid, p) // the user's own prompt to an Agent ends its meeting turn (meeting_turns.go)
			}
		}
		// the hub shows it to the apps (hook_event)
	}
	return true
}

func handleCompactDeliveryEvent(s *Service, machine string, params json.RawMessage) {
	ev, ok := agentdelivery.ParseCompactDeliveryEvent(params)
	if !ok {
		return
	}
	sid, msgID, now := string(ev.SessionID), string(ev.ClientMsgID), time.Now()
	if ev.Delivered {
		s.progressMade(machine, sid, now)
		return
	}
	detail, ctx := agentdelivery.CompactDeliveryFailureDetail(ev.Error), context.Background()
	matched := false
	for _, origin := range matchingParkedHandoffs(s, ctx, machine, sid, msgID) {
		s.tasks.reviews.acquire(origin.ID)
		cur, exists := s.todoNow(origin.ID)
		p := cur.Supervision.parking()
		if exists && p != nil && p.Handoff != nil {
			changed, _ := s.finishTaskHandoff(ctx, origin.ID, p.Handoff.ID, "failed", detail, now, true)
			matched = matched || changed
		}
		s.tasks.reviews.release(origin.ID)
	}
	if !matched && msgID != "" {
		s.tasks.compactFailures.Remember(machine, sid, msgID, detail)
	}
	if t, ok := s.taskOf(ctx, machine, sid); ok && t.DoneAt == nil && t.Supervision != nil {
		s.signal(superviseSignal{Todo: t.ID, Kind: sigIdle, Handoff: true, Machine: machine, Session: sid,
			Key: agentdelivery.CompactDeliveryFailureKey(msgID, sid), Detail: detail, At: now})
	}
}

type nodeInteractionEnd struct {
	ID        string         `json:"id"`
	CreatedAt time.Time      `json:"created_at"`
	target    *cardbook.Card // exact live occurrence pinned before admission, including legacy zero timestamps
}

// endNodeInteraction applies a node's cancellation only to the occurrence that node was waiting on (occurrence-less
// events: by id only), so a delayed cancel never ends a same-ID replacement.
func (s *Service) endNodeInteraction(p nodeInteractionEnd, status, preparedText string, resolution *proto.Resolution) {
	runCtx := s.runCtx()
	retry := func(event nodeInteractionEnd) {
		// A database-only legacy row can have no creation time. Its ID
		// alone cannot identify the same card on a later attempt.
		if event.CreatedAt.IsZero() && event.target == nil {
			return
		}
		time.AfterFunc(time.Minute, func() {
			if runCtx.Err() == nil {
				s.endNodeInteraction(event, status, preparedText, resolution)
			}
		})
	}
	// Serialize the absent-card check and its durable end with installation
	// of this ID. Once installed, only the live coordinator may decide it.
	var release func()
	if p.target != nil || !p.CreatedAt.IsZero() {
		release = s.fleet.admissions.Lock(p.ID)
	} else {
		release = s.fleet.admissions.TryLock(p.ID)
	}
	if release == nil {
		// A legacy event has no occurrence yet. Pin the card already visible
		// in history before waiting behind a same-ID registration.
		if live, at := s.fleet.cards.PinNamed(p.ID); live != nil {
			p.target, p.CreatedAt = live, at
		} else {
			if recorder, ok := s.store().(interactionRecorder); ok {
				ctx, cancel := context.WithTimeout(runCtx, historyTimeout)
				rec, err := recorder.InteractionRecord(ctx, p.ID)
				cancel()
				if err == nil && rec != nil && rec.Status == "pending" {
					p.CreatedAt = rec.Interaction.CreatedAt
				}
			}
		}
		if p.target != nil || !p.CreatedAt.IsZero() {
			go func() {
				if runCtx.Err() == nil {
					s.endNodeInteraction(p, status, preparedText, resolution)
				}
			}()
		}
		return
	}
	defer release()
	inTerminal := resolution != nil && resolution.AnsweredBy == proto.AnsweredByTerminal
	end, live, ix := s.fleet.cards.EndedAtNode(p.ID, p.target, p.CreatedAt, inTerminal)
	switch end {
	case cardbook.NodeEndOther: // never wait for a clarification send on the node's event reader
		return
	case cardbook.NodeEndApproval:
		by := ""
		if resolution != nil {
			by = resolution.AnsweredBy
		}
		// Once the hook has released its turn, transport cancellation and terminal dismissal cannot take the decision
		// away from the owner.
		resolveFlow.End(resolvePortFor(s), live, cardbook.NewEnding(status, "", preparedText).UnlessKept().By(by))
		return
	case cardbook.NodeEndCard:
		if p.CreatedAt.IsZero() {
			s.recordEnd(p.ID, status, resolution)
			s.finishInteraction(p.ID)
			return
		}
		if err := s.recordEndOccurrenceStrict(ix, status, resolution); err != nil {
			s.logf("record node interaction occurrence outcome: %v", err)
		}
		s.finishPending(live)
		return
	}

	// Legacy nodes send only an ID. Preserve their direct terminal write for
	// unjournaled cards; no occurrence read or delayed ID-only write is needed.
	if p.CreatedAt.IsZero() {
		readCtx, cancel := context.WithTimeout(runCtx, historyTimeout)
		_, protected, err := s.approvals.Find(journalPort(s), readCtx, func(a approvaldurable.JournalEntry) bool {
			// Legacy commands lack both occurrence fields and may lack a kind.
			legacyCommand := a.CreatedAt.IsZero() && (a.Kind == "" || a.Kind == proto.IxPermission)
			if a.ID != p.ID || a.Finalized || (a.Fingerprint == "" && !legacyCommand) {
				return false
			}
			return a.Status == "applying" || a.Result != "" || !a.WaitingUntil.IsZero()
		})
		cancel()
		if err == nil && !protected {
			s.recordEnd(p.ID, status, resolution)
			s.finishInteraction(p.ID)
			return
		}
	}
	// The waiter may already have returned while its durable row remains. Read
	// the full occurrence so strict finalization never inserts or ends a guessed
	// ID-only row, and never touch a different current occurrence.
	recorder, ok := s.store().(interactionRecorder)
	if ok {
		ctx, cancel := context.WithTimeout(context.Background(), historyTimeout)
		defer cancel()
		rec, err := recorder.InteractionRecord(ctx, p.ID)
		if err != nil {
			s.logf("read node interaction occurrence: %v", err)
			// Only an identified occurrence can be retried. An ID-only end
			// must never be delivered later to a replacement on another clock.
			if !p.CreatedAt.IsZero() {
				retry(p)
			}
			return
		}
		if rec != nil && !p.CreatedAt.IsZero() && !p.CreatedAt.Equal(rec.Interaction.CreatedAt) {
			return
		}
		if rec != nil && rec.Status == "pending" {
			released, err := s.detachedNodeEndAfterRelease(ctx, rec.Interaction)
			if err != nil {
				// The terminal event is one-shot. Recheck this exact stored
				// occurrence after the journal recovers, including legacy events.
				s.logf("defer node outcome for %s: %v", p.ID, err)
				retry(nodeInteractionEnd{ID: p.ID, CreatedAt: rec.Interaction.CreatedAt})
				return
			}
			if released {
				return
			}
			if !p.CreatedAt.IsZero() {
				if err := s.recordEndOccurrenceStrict(rec.Interaction, status, resolution); err != nil {
					s.logf("record node interaction occurrence outcome: %v", err)
				}
				return
			}
		}
	}
	if p.CreatedAt.IsZero() {
		s.recordEnd(p.ID, status, resolution)
		s.finishInteraction(p.ID)
	}
}

// NodeRequest answers a node's requests that are the manager's (devices.Options.Answer); no tombstone check of their ids.
func (s *Service) nodeRequest(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	switch method {
	case assistantwire.NodeVisitorBind:
		out, err := larkxComponent(s).BindVisitor(ctx, machine, params)
		return out, true, err
	case assistantwire.NodeReadonlyStop:
		p, err := mcpdedup.DecodeRequest(params)
		if err != nil {
			return nil, true, err
		}
		ctx = context.WithValue(ctx, readonlyStopReportKey{}, true)
		return s.agentTool(ctx, s.canonical(machine), p.SessionID(), "report_to_supervisor", p.Args()), true, nil
	case assistantwire.NodeHeldRefused:
		return struct{}{}, true, s.keptMessages().KeepRefused(ctx, machine, params)
	case assistantwire.NodeTerminalReclaim:
		var q assistantwire.TerminalReclaimQuery
		if err := json.Unmarshal(params, &q); err != nil {
			return nil, true, err
		}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return nil, true, err
		}
		return assistantwire.TerminalReclaimReply{Allowed: s.terminalReclaimAllowed(ctx, machine, q, time.Now()), IdleChecked: q.IdleSeconds != nil}, true, nil
	case assistantwire.MethodOwnerLines: // its Agents' lines, for the owner's words (#25219)
		out, err := s.ownerWords().NodeLines(ctx, machine, s.settings(ctx).MachineID, params, s.lineJudged)
		return out, true, err
	case assistantwire.NodeGoalWait:
		var q assistantwire.GoalWaitQuery
		if err := json.Unmarshal(params, &q); err != nil {
			return nil, true, err
		}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return nil, true, err
		}
		t, ok := s.openTodoOfAgent(machine, q.SessionID.String())
		waiting, _ := s.sessionGoalWait(t, s.canonical(machine), q.SessionID.String())
		return assistantwire.GoalWaitReply{Waiting: ok && waiting}, true, nil
	case "direction.create":
		if !s.fleetOn() {
			return nil, false, nil
		}
		var in directionCreateInput
		if err := json.Unmarshal(params, &in); err != nil {
			return directionNodeReply(nil, directionInvalidf("arguments: %v", err)), true, nil
		}
		view, err := s.createOutsideDirection(ctx, in)
		return directionNodeReply(view, err), true, nil
	case "direction.progress":
		if !s.fleetOn() {
			return nil, false, nil
		}
		var in struct {
			ID string `json:"id"`
			assistantwire.LeaderProgressInput
		}
		if err := json.Unmarshal(params, &in); err != nil {
			return directionNodeReply(nil, directionInvalidf("arguments: %v", err)), true, nil
		}
		view, err := s.writeDirectionProgress(ctx, strings.TrimSpace(in.ID), in.LeaderProgressInput)
		return directionNodeReply(view, err), true, nil
	case assistantwire.MethodConversationQuietSend:
		if !s.fleetOn() {
			return nil, false, nil
		}
		var in assistantwire.QuietSendRequest
		if err := json.Unmarshal(params, &in); err != nil {
			return quietSendNodeInvalidReply("arguments: " + err.Error()), true, nil
		}
		return s.quietMessageNode(ctx, machine, in), true, nil
	case assistantwire.MethodConversationDaemonAlert:
		if !s.fleetOn() {
			return nil, false, nil
		}
		var in assistantwire.DaemonAlertRequest
		if err := json.Unmarshal(params, &in); err != nil {
			return assistantwire.DaemonAlertReply{Status: assistantwire.DaemonAlertInvalid, Code: "invalid_params", Reason: "arguments: " + err.Error()}, true, nil
		}
		return s.daemonAlertNode(ctx, machine, in), true, nil
	case "direction.file":
		if !s.fleetOn() {
			return nil, false, nil
		}
		mid, sid, target, err := convpins.DirectionFileNodeArgs(params, machine)
		if err != nil {
			return directionFileNodeReply(directionFilingResult{}, nil, directionInvalidf("%v", err)), true, nil
		}
		out, refusal, err := s.fileDirectionSessionInput(ctx, fileDirectionSessionInput{Machine: mid, Session: sid, Target: target})
		return directionFileNodeReply(out, refusal, err), true, nil
	case assistantwire.MethodDirectionFiling: // personad file-session --get (#33333)
		if !s.fleetOn() {
			return nil, false, nil
		}
		return convpins.DirectionFilingNode(params, machine, s.canonical, validSessionID, func(k [2]string) (string, bool, error) {
			records, err := s.directionSessionRecords(ctx)
			if err != nil {
				return "", false, err
			}
			e, ok := s.directionEntries(records)[k]
			return e.Direction, ok && e.live(), nil
		}, func(id string) string { d, _, _ := s.directions().Snapshot(ctx, id); return d.Project }), true, nil
	}
	if err := s.conversationParamsAvailable(ctx, machine, params); err != nil {
		return nil, true, err
	}
	if !s.fleetOn() {
		return nil, false, nil
	}
	decode := func(out any) error { return json.Unmarshal(params, out) }
	switch method {
	case "computer.elicit": // LCU asked the person something; the card is the same one as app approval
		if s.ext == nil {
			return map[string]any{"action": "cancel"}, true, nil
		}
		var p struct {
			CallID json.RawMessage `json:"call_id"`
		}
		_ = json.Unmarshal(params, &p)
		var callID string
		_ = json.Unmarshal(p.CallID, &callID)
		ctx = s.mcpWaits.Join(ctx, callID)
		out, err := s.ext.AnswerComputerElicit(ctx, machine, params)
		return out, true, err
	case "interaction.create":
		var p struct {
			Interaction       proto.Interaction `json:"interaction"`
			Origin            string            `json:"origin"`
			CodexParent       string            `json:"codex_parent_session_id"`
			SupervisorAnswers bool              `json:"codex_supervisor_answers"`
			SupervisorDecline *bool             `json:"codex_supervisor_decline"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, true, err
		}
		p.Interaction.MachineID = machine
		s.resetIdleObservation(machine, p.Interaction.SessionID)
		s.placeCard(&p.Interaction)
		if sum, ok := s.assistantSummary(ctx, p.Interaction.ToolName, p.Interaction.Summary); ok {
			p.Interaction.Summary = sum
		}
		if p.Origin != "" {
			ctx = withInteractionOrigin(ctx, p.Origin)
		}
		var native *cardbook.NativeRequest
		if (p.CodexParent != "" && p.CodexParent != p.Interaction.SessionID || p.SupervisorAnswers) &&
			p.Interaction.Agent == "codex" && p.Interaction.Kind == proto.IxPermission && strings.HasPrefix(p.Interaction.ID, "codex-") {
			native = cardbook.NewNativeRequest(p.CodexParent, p.SupervisorAnswers, p.SupervisorDecline == nil || *p.SupervisorDecline)
			ctx = context.WithValue(ctx, nativeCodexCardKey{}, native)
		}
		r, err := s.nodeInteraction(ctx, p.Interaction)
		cardreceipt.StampDenyResolution(s.lang(ctx), p.Interaction.Kind, &r, err)
		if native != nil && native.Supervised() {
			return struct {
				proto.Resolution
				SupervisorDecision bool `json:"supervisor_decision"`
			}{r, true}, true, err
		}
		return r, true, err
	case assistantwire.MethodCloseoutCheck: // a turn that did work ends without a closeout (agents_closeout.go)
		return models.HandleAssistantRequest(ctx, assistantwire.CloseoutCheckMethod, decode, func(ctx context.Context, p assistantwire.CloseoutCheckRequest) (assistantwire.CloseoutCheckResponse, error) {
			return s.closeoutCheck(ctx, machine, p), nil
		})
	case devicewire.MethodAuthorizeTaskTerminal:
		var p devicewire.TaskTerminalCloseRequest
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, true, err
		}
		return map[string]bool{"authorized": s.authorizeTaskTerminal(ctx, machine, p)}, true, nil
	case assistantwire.MethodCloseoutBrief: // a session starts: the closeout's form, up front (agents_closeout_brief.go)
		return models.HandleAssistantRequest(ctx, assistantwire.CloseoutBriefMethod, decode, func(ctx context.Context, p assistantwire.CloseoutBriefRequest) (assistantwire.CloseoutBriefResponse, error) {
			return s.closeoutStart(ctx, machine, p), nil
		})
	case "assistant.lark":
		out, err := s.assistantLark(ctx, machine)
		return out, true, err
	case nodeproto.DeliveryConfirmed:
		return s.fleet.batchDelivery.Confirmed(machine, params), true, nil
	case proto.MethodLarkSent: // a write the gate proxy forwarded and the API took (node/gateproxy.go)
		if s.ext == nil {
			return nil, true, errors.New("lark.sent: no extensions, there is no ledger")
		}
		out, err := s.ext.RecordNodeSent(nodeSentCtx(s, ctx, machine, params), machine, params)
		if err == nil {
			s.recordNodeDocWrite(ctx, machine, params)
		}
		return out, true, err
	case proto.MethodGateRelay: // a relayed command gate's call, for the extension's socket here (#12904)
		r, ok := s.ext.(interface {
			RelayGate(ctx context.Context, machine string, params json.RawMessage) (any, error)
		})
		if !ok {
			return nil, true, errors.New("gate.relay: no extensions here to relay to")
		}
		out, err := r.RelayGate(ctx, machine, params)
		return out, true, err
	case proto.MethodPluginNodeHubCall: // a program on that computer calls the hub (extmgr/extension_node_calls.go)
		r, ok := s.ext.(interface {
			NodeProgramHubCall(ctx context.Context, machine string, params json.RawMessage) (any, error)
		})
		if !ok {
			return nil, true, errors.New("plugin.node.hub_call: no extensions here")
		}
		out, err := r.NodeProgramHubCall(ctx, machine, params)
		return out, true, err
	case proto.MethodMailAttachment: // mail_save_attachment's bytes for the node that saves them (fleet_tools.go)
		var p proto.MailAttachmentRequest
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, true, err
		}
		out, err := s.mailAttachment(ctx, machine, p)
		return out, true, err
	case assistantwire.NodeMCPTools:
		ctx = withToolSet(ctx, params) // a narrower set the process asks for (supervise_round.go)
		var p assistantwire.MCPToolsQuery
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, true, err
		}
		session := p.SessionID.String()
		ctx = sessionauth.WithMCPAttestation(ctx, p.ModelSourceKnown, p.ModelSourceRoutine, p.SessionProfile, p.RouterStartOpID.String(), p.RouterPreassignedSession.String())
		ctx = withNodeCallerCwd(ctx, machine, session, p.CallerCwd)
		if p.VisibilityOnly {
			decision := s.toolVisibilityDecision(ctx, machine, session, false)
			return assistantwire.MCPToolsReply{ToolVisibility: &decision}, true, nil
		}
		if p.LeaderOnly {
			decision := s.toolVisibilityDecision(ctx, machine, session, true)
			if decision.Mode == assistantwire.ToolVisibilityFailClosed {
				out := s.mcpVisibilityDiscoveryFailure(ctx, decision)
				if !p.WithVisibility {
					delete(out, "tool_visibility")
				}
				return out, true, nil
			}
			out := map[string]any{"tools": exttools.ProjectTools(decision.Filter(s.runtimeLeaderTools(ctx, machine, session, p.Guest), compat.MCPToolIdentity), s.ext), "op_id_dedup": true}
			if p.WithVisibility && (session != "" || decision.Mode != assistantwire.ToolVisibilityOpen) {
				out["tool_visibility"] = decision
			}
			return out, true, nil
		}
		out := s.sessionMCPToolsSince(phonetools.ForQuery(ctx, p), machine, session, p.Assistant, p.Guest, p.Revision)
		visibility, _ := out["tool_visibility"].(assistantwire.ToolVisibilityDecision)
		if (!p.CatalogOnly || p.ToolSet == assistantwire.ToolSetDesktop || p.ToolSet == assistantwire.ReadonlyReportsToolSet) && exttools.PrepareDiscoveryReply(out, p) {
			return out, true, nil
		}
		cfg := s.settings(ctx)
		tools, full, guest := exttools.DiscoveryToolsWithLevel(out, out["tools"], s.ext, cfg.Tools.CodeMode(),
			p.Assistant && s.assistantDiscovery(ctx, machine, session), p.Guest || s.isGuest(ctx, machine, session), toolSetOf(ctx), exttools.WorkerCodeModeCheck(ctx, machine, session, s.conversationAgyRestriction, s.conversationOriginOf, s.session))
		if p.ToolSet == assistantwire.ToolSetDesktop || p.ToolSet == assistantwire.ReadonlyReportsToolSet {
			return out, true, nil
		}
		folding := cfg.Tools.Folds()
		// A side chat lists its source's tools, so it is folded as its source too (#33555).
		listCtx, listed, side := s.toolListingSource(ctx, machine, session, p.Assistant && !guest)
		effectiveAssistant := p.Assistant && s.assistantDiscovery(listCtx, machine, listed)
		compact := p.WithSOTASurface && effectiveAssistant && !guest && !side && s.sotaToolSurfaceOn(ctx)
		var scene toolfold.Scene
		if compact || folding && full {
			scene = s.toolFoldingScene(listCtx, machine, listed, effectiveAssistant, guest, tools)
		}
		if compact && scene.SupportsSOTASurface() && p.WithSOTASurfaceScene {
			s.fleet.telemetry.ApplySOTASurface(ctx, scene, out, visibility, session, s.toolLanguage(ctx), p.SOTAClient, s.capabilitySensitivity())
		} else if compact && scene == toolfold.SceneMain {
			s.fleet.telemetry.ApplyMainSurface(ctx, out, visibility, session, s.toolLanguage(ctx), p.SOTAClient, s.capabilitySensitivity())
		} else if full {
			// Legacy path defers only an assistant non-guest; with tool_folding on toolfold decides per Scene (Agents too).
			deferring := effectiveAssistant && !guest
			if folding {
				marked, folded := s.withToolFolding(listCtx, listed, scene, tools, deferring)
				out["tools"] = marked
				if folded {
					out["folding"] = true
					if !effectiveAssistant && !guest && session != "" {
						mid := s.canonical(machine)
						task, _ := s.taskOf(ctx, mid, session)
						if policy := s.todoPolicy(ctx, task); !policy.HidesFromExtensions() && !policy.DeniesMainRead() {
							out["read_hints"] = readAccess(s).Hints(ctx, mid, session, tools, visibility)
						}
					}
				}
			} else {
				out["tools"] = s.withToolLoading(listCtx, listed, tools, deferring)
			}
		}
		exttools.FinalizeCatalogOnly(out, p, effectiveAssistant, guest)
		return out, true, nil
	case assistantwire.NodeInTurn:
		var q assistantwire.InTurnQuery
		if err := json.Unmarshal(params, &q); err != nil {
			return nil, true, err
		}
		out, err := s.pullInTurn(ctx, machine, q)
		return out, true, err
	case assistantwire.NodeToolErrorRecall:
		var q assistantwire.ToolErrorRecallQuery
		if err := json.Unmarshal(params, &q); err != nil {
			return nil, true, err
		}
		return s.handleToolErrorRecall(ctx, machine, q), true, nil
	case "mcp.call":
		p, err := mcpdedup.DecodeRequest(params)
		if err != nil {
			return nil, true, err
		}
		ctx = sessionauth.WithRouterAttestation(ctx, p.SessionProfile(), p.RouterStartOpID(), p.RouterPreassignedSession())
		name := compat.MCPToolIdentity(p.Name())
		if candidate := p.ReadScopeSessionID().String(); candidate != "" && p.SessionID() == "" && !p.Assistant() && !p.Guest() && !p.VisibilityUnattributed() {
			scoped := withNodeCallerCwd(ctx, machine, candidate, p.CallerCwd())
			if _, ok := readAccess(s).ForCall(scoped, s.canonical(machine), candidate, name, false); ok {
				// Logical callers must enter with their session ID so the outer route can verify
				// the active segment before dispatch.
				if _, _, logical, err := s.logicalCaller(ctx, machine, candidate); err != nil || logical != nil {
					return proto.TextResult("unknown tool "+name, true), true, nil
				}
				p = p.WithReadScopeSession()
			}
		}
		ctx = withNodeCallerCwd(ctx, machine, p.SessionID(), p.CallerCwd())
		ctx = devicewire.WithSourcePermission(ctx, proto.SourcePermission{})
		if sp := p.SourcePermission(); sp.Matches(p.SessionID(), p.Name(), p.Args()) {
			ctx = devicewire.WithSourcePermission(ctx, sp)
		}
		p = p.WithName(compat.MCPToolIdentity(p.Name()))
		if p.CodeWriteHash() != "" {
			if reason := s.codeWriteDenialReason(ctx, machine, p); reason != "" {
				return proto.ErrorResult("write_not_allowed", reason, 0), true, nil
			}
		}
		// Check the attested role before consulting receipts. A former main
		// conversation cannot replay its board after the owner switches chats.
		if assistantwire.IsResourceLaneTool(p.Name()) {
			main := s.isMainOn(ctx, machine, p.SessionID())
			if !p.VerifiedLaneCaller(main) || p.Origin() == OriginAside ||
				main && !s.assistantCaller(ctx, machine, p.SessionID()) ||
				!main && (!s.laneAgent(ctx, machine, p.SessionID()) || !s.a2aToolAllowed(ctx, s.a2aConfig(ctx), a2aRef{s.canonical(machine), p.SessionID()})) {
				return proto.TextResult("lane tool requires a verified caller with the matching role", true), true, nil
			}
			ctx = context.WithValue(ctx, verifiedLaneCallerKey{}, p.SessionID())
		}
		if p.Name() == modapi.MessageReactTool && (p.VisibilityUnattributed() || p.SessionID() == "" || p.Guest() || !p.Assistant() || p.Origin() == OriginAside) {
			return proto.TextResult("unknown tool "+p.Name(), true), true, nil
		}
		if p.Name() == expandEventTool {
			if !p.VerifiedEventCaller() || p.VisibilityUnattributed() || p.SessionID() == "" || p.Guest() {
				return proto.TextResult("expand_event requires a verified conversation", true), true, nil
			}
			ctx = context.WithValue(ctx, verifiedEventCallerKey{}, true)
		}
		visibilityMachine, visibilitySession := machine, p.SessionID()
		if p.VisibilityUnattributed() {
			visibilitySession = ""
		} else if visibilitySession == "" && p.VisibilitySessionID() != "" {
			var err error
			visibilityMachine, visibilitySession, _, err = s.logicalCaller(ctx, machine, p.VisibilitySessionID().String())
			if err != nil {
				return nil, true, err
			}
		}
		scene, err := s.toolVisibilityRefusal(ctx, visibilityMachine, visibilitySession, p.Name(), p.Assistant())
		if err != nil {
			return proto.TextResult(i18n.Localize(err, s.lang(ctx)), true), true, nil
		}
		if r := s.supervisionPolicyOf().CallRefusal(ctx, machine, p); r != "" {
			return proto.TextResult(r, true), true, nil
		} // live authz incl. folded persona_tool_call; via never participates (#41245)
		if p.CompactScheduleOnce() && p.Name() == "schedule_followup" && scene.SupportsSOTASurface() && !p.Guest() {
			ctx = schedule.WithSOTAOnce(ctx)
		}
		var notify func(devicewire.NodeEvent)
		if notifier, ok := s.logicalHistory().PhysicalDevices().(interface{ Notify(devicewire.NodeEvent) }); ok {
			notify = notifier.Notify
		}
		ctx = s.mcpWaits.Open(ctx, notify, machine, p.CallIDString(), p.WaitUpdates())
		defer s.mcpWaits.End(ctx)
		if res, refused := s.guestRefuses(ctx, machine, p.SessionID(), p.Name(), p.Guest()); refused {
			return res, true, nil
		}
		ctx = p.WithSchema(ctx, machine, scene, s.sessionMCPToolsChecked, s.toolLanguage, s.logf)
		session := s.guestEffectiveSession(ctx, machine, p.SessionID()) // a guest's calls run in its runtime conversation
		var executed atomic.Bool
		run := s.fleet.telemetry.ObserveMCP(scene, p, func(ctx context.Context) proto.ToolResult {
			executed.Store(true)
			if id, handoff, err := s.handoffOf(ctx, machine, p.SessionID()); err == nil && handoff {
				return s.larkModule().HandoffToolCall(ctx, id, p.Name(), p.Args())
			}
			if key, dm, err := s.guests.dm.KeyFor(ctx, s.meetingSession(), machine, p.SessionID()); err == nil && dm {
				return larkxComponent(s).Dispatch(ctx, key, p.SessionID(), p.Name(), p.Args(), p.Origin(),
					func(ctx context.Context, session, name string, args json.RawMessage, origin string) proto.ToolResult {
						res := s.mcpCallWithOrigin(ctx, machine, session, name, args, true, origin)
						return s.a2aAttachInTurn(ctx, session, res, machine)
					})
			}
			if key, group, err := s.groupGuestOf(ctx, machine, p.SessionID()); err == nil && group {
				return s.groupGuestToolCall(ctx, machine, session, key, p.Name(), p.Args(), p.Origin())
			}
			if rec, room, err := s.roomOf(ctx, machine, p.SessionID()); err == nil && room {
				if meetingtools.IsAllowedWorkTool(p.Name()) {
					return meetingtools.DispatchWorkTool(ctx, s.lang(ctx), p.Name(), p.Args(), withOutwardReader, s.toolKB, func(cctx context.Context, name string, args json.RawMessage) proto.ToolResult {
						var res proto.ToolResult
						params := map[string]any{"name": name, "args": args}
						mcpwaitreport.Params(cctx, params)
						if err := s.appCall(cctx, assistantwire.AppPhone, assistantwire.PhoneCall, params, &res); err != nil {
							return proto.TextResult(err.Error(), true)
						}
						return res
					}, func(t string) string { return outwardText(true, t) })
				}
				return s.roomToolCall(ctx, rec, p.Name(), p.Args())
			}
			if res, stop := s.unmatchedGuestRefusal(ctx, machine, p.SessionID(), p.Name(), p.Guest()); stop {
				return res
			}
			res := s.mcpCallWithOrigin(ctx, machine, session, p.Name(), p.Args(), p.Assistant(), p.Origin())
			if p.Assistant() {
				res = s.a2aAttachInTurn(ctx, session, res, machine)
			}
			return res
		})
		res, err := s.fleet.mcpOps.Do(ctx, mcpdedup.StoreOf(s.store()), machine, p, func(ctx context.Context) mcpdedup.Outcome {
			return s.fleet.mcpOps.RunCodeWrite(ctx, s.runCtx(), machine, p, run)
		})
		if !executed.Load() && err == nil && !res.IsError && p.Name() == assistantwire.ResourceLaneTool {
			res = s.sharedResources().RecheckLane(ctx, s.canonical(machine), p.SessionID(), res)
		} else if !executed.Load() && err == nil && (p.ExternalData() || exttools.TaintsTurn(s.ext, p.Name())) { // a replay hands this turn an external_data tool's first result (its receipt says so, or the tool still does): taint it as that call did (mcpCallWithOrigin), an aside's in its parent
			if parent, aside, err := s.asideAuthority(ctx, machine, session, p.Origin()); err == nil && aside && (p.Assistant() || p.Origin() == OriginAside) {
				session = parent
			}
			s.autonomyEngine().MarkExternalDataTurn(s.canonical(machine), session, exttools.ExternalDataReason, time.Now())
		}
		return res, true, err
	}
	if reply, ok, err := s.kernel.Answer(ctx, method, params); ok { // module node methods (kb.cli_put_doc)
		return reply, true, err
	}
	return nil, false, nil // a nil any, not a nil json.RawMessage in one: the passOn-to-hub fallback takes it (notify, #24499)
}

// FleetUp: the hub connection is (again) up: it gets every pending interaction, session list and the fleet again.
func (s *Service) FleetUp(ctx context.Context) {
	s.fleetUpReset(ctx, true)
}

func (s *Service) fleetUpReset(ctx context.Context, resetSent bool) {
	if !s.fleetOn() {
		return
	}
	s.fleetStart(ctx)
	defer s.boardFleetUp() // the pending cards are read: the board may have changed while the assistant was away
	s.fleet.sentMu.Lock()
	if resetSent {
		s.fleet.sidebar.Reset()
		s.fleet.sent.Reset()
	}
	s.fleet.sent.ResetArchived()
	s.fleet.sentMu.Unlock()
	s.tellPendingInteractions(ctx)
	// Reconnect reads only session reviews. Other phone cards still belong to their
	// active callers, including an ask_user started while the connection came up.
	s.pubMu.Lock()
	reviewInteractions, complete := s.sessionReviewInteractions(ctx)
	s.reconcilePhoneAsks(reviewInteractions, func(id string) bool { return complete && s.sessionReviewPossible(id) })
	s.pubMu.Unlock()
	s.seedFleetSessionViews(ctx)
	for _, m := range s.listFleetMachines(true) {
		s.publishSessions(m.ID)
	}
	s.fleetLive().LiveChanged(true)
}

// FleetEvent takes the hub's fleet.* events.
func (s *Service) FleetEvent(ctx context.Context, name string, params json.RawMessage) bool {
	switch name {
	case assistantwire.EventFleetSessionsResync:
		var p assistantwire.FleetSessionsResync
		if json.Unmarshal(params, &p) == nil && p.MachineID != "" {
			machine := string(p.MachineID)
			s.fleet.sentMu.Lock()
			s.fleet.sent.Forget(machine)
			s.fleet.sentMu.Unlock()
			s.publishSessions(machine)
		}
	case assistantwire.EventClients:
		var c assistantwire.Clients
		if json.Unmarshal(params, &c) == nil {
			s.fleet.mu.Lock()
			before := s.fleet.clients.Viewing
			wasOnline := s.fleet.clients.AppOnline
			s.fleet.clients = c
			s.fleet.mu.Unlock()
			for _, ref := range c.Viewing {
				s.cancelSessionRetirement(ref.MachineID, ref.SessionID)
				if !slices.Contains(before, ref) {
					s.recordSessionOpened(ctx, ref.MachineID, ref.SessionID)
				}
			}
			if c.AppOnline && !wasOnline {
				go s.ownerAppeared(context.WithoutCancel(ctx), "app_online", "")
			} else if !c.AppOnline && wasOnline {
				go s.moduleKernel(ctx).OwnerWordsProgress().Presence(time.Now().UTC(), "app_offline") // ownerwords/progress
			}
		}
	case assistantwire.EventMutes:
		var p assistantwire.FleetMutes
		if json.Unmarshal(params, &p) != nil || p.Mutes == nil {
			return true // not the mutes (a hub from before they came with the event): the ones handed over last stay
		}
		s.setMutes(*p.Mutes)
		for _, m := range s.listFleetMachines(true) {
			s.publishSessions(m.ID)
		}
		s.fleetLive().LiveChanged(false)
	case assistantwire.EventPins:
		var p assistantwire.FleetPins
		if json.Unmarshal(params, &p) != nil || p.Pins == nil {
			return true // an older hub's or empty: the ones handed over last stay
		}
		before := s.pinsNow().Sessions
		s.setPins(*p.Pins)
		// A pinned session counts for no space (spaceorder): each list is told again with its spaces in the new order
		// (only the ones that changed go out), so a pin or unpin moves spaces at once. Pinned spaces order nothing.
		if !slices.Equal(before, s.pinsNow().Sessions) {
			for _, m := range s.listFleetMachines(true) {
				s.publishSessions(m.ID)
			}
		}
	case assistantwire.EventDeletedSessions:
		var p assistantwire.FleetDeletedSessions
		if json.Unmarshal(params, &p) != nil || p.Deleted == nil {
			return true // an older hub's or empty: the ones handed over last stay
		}
		if s.setHubDeleted(*p.Deleted) {
			for _, m := range s.listFleetMachines(true) {
				s.publishSessions(m.ID)
			}
			s.refreshDirectionTree(false)
		}
	case assistantwire.EventSeen:
		var p assistantwire.FleetSeen
		if json.Unmarshal(params, &p) == nil && p.MachineID != "" && p.SessionID != "" {
			if m, ok := s.fleetMachine(string(p.MachineID)); ok {
				s.markSeen(ctx, m.ID, string(p.SessionID), p.ObservedAtTime())
			}
		}
	case assistantwire.EventInteractionSeen:
		var p assistantwire.FleetInteractionSeen
		if json.Unmarshal(params, &p) == nil && p.InteractionID != "" {
			s.markInteractionSeen(ctx, string(p.InteractionID))
		}
	case assistantwire.EventArtifactDraftSettled, assistantwire.EventArtifactStateSettled:
		// Settlement belongs to the manager's port, including work admitted before a live switch.
		if wp := s.origins.publishing; wp != nil {
			wp.OnHubEvent(name, params)
		}
	default:
		return false
	}
	return true
}
