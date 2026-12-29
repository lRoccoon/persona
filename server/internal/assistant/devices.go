package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory/contextbudget"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/devicewire"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/turnresume"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// The assistant is the chief manager, and the user's computers are its (docs/server/machines.md "Who connects to computers"): its process
// connects them itself (internal/devices), the hub only relays to it. This file is how the bus connection (bus.go)
// takes the hub's devices.* calls and events to that layer, and how the assistant's own calls to a machine go to it
// directly instead of round the hub.

// Devices is the manager's own connections to the computers (internal/devices.Devices); a component names it from
// internal/assistant/ports.
type Devices = ports.Devices

// localDeviceCall is a device.call the manager answers itself: a node's method on a machine it has. The hub still
// answers what it holds (assistantwire.HubDeviceMethods: devices.list with the phone, the interactions, the sessions
// as the apps get them, following a conversation for a channel, a send under the apps' once-only guard).
func (b *BusHub) localDeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, bool, error) {
	d := b.opts.Devices
	if d == nil || p.Device == assistantwire.DeviceAll || assistantwire.HubDeviceMethods[p.Method] || !d.Has(p.Device) {
		return nil, false, nil
	}
	if p.Method == DeviceSessionModes && devicewire.ModeActorOf(ctx) == nil {
		ctx = devicewire.WithModeActor(ctx, devicewire.AssistantModeActor())
	}
	if p.ShareDelegation != nil {
		ctx = devicewire.WithShareDelegation(ctx, *p.ShareDelegation)
	}
	out, err := d.CallNode(ctx, p.Device, p.Method, p.Params)
	if errors.Is(err, devices.ErrNoMachine) {
		err = beforeNodeWrite(devicewire.SessionPolicyMethod(p.Method), err)
	}
	return out, true, err
}

// keepFromSnapshot hands the devices what the snapshot's profile says each node keeps listing.
func (b *BusHub) keepFromSnapshot(s Snapshot) {
	d := b.opts.Devices
	if d == nil || s.Profile == nil || s.Profile.Keep == nil {
		return
	}
	keep := map[string][]string{}
	for _, r := range s.Profile.Keep {
		keep[r.MachineID] = append(keep[r.MachineID], r.SessionID)
	}
	d.SetKeep(keep)
}

// NodeAnswer answers the requests of a node that are the assistant's own (devices.Options.Answer): which launcher and
// model a message the node sends a conversation by itself runs on (assistant.model), and the live snapshot before
// each message (assistant.context).
func (s *Service) nodeAnswer(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	if err := s.conversationParamsAvailable(ctx, machine, params); err != nil {
		return nil, true, err
	}
	var p struct {
		ContextParams
		MessageSourceKind string `json:"message_source_kind"`
	}
	switch method {
	case assistantwire.MethodDeploymentFailure:
		var failure assistantwire.DeploymentFailure
		if err := json.Unmarshal(params, &failure); err != nil {
			return nil, true, err
		}
		status, err := s.reportDeploymentFailure(ctx, machine, failure, time.Now().UTC())
		return map[string]string{"status": status}, true, err
	case assistantwire.DecisionRaiseMethod.Name:
		var p assistantwire.OutsideDecisionRaiseParams
		if err := json.Unmarshal(params, &p); err != nil {
			// The legacy decoder ignored cwd and used its original shape in JSON type errors.
			type legacyRaiseJSON = struct {
				Decision assistantwire.OutsideDecisionRequest `json:"decision"`
				Source   string                               `json:"source"`
			}
			var legacy legacyRaiseJSON
			if err := json.Unmarshal(params, &legacy); err != nil {
				return assistantwire.OutsideDecisionReply{Code: "invalid_decision", Error: err.Error()}, true, nil
			}
			p.Decision, p.Source = legacy.Decision, legacy.Source
		}
		if len(p.Decision.TypedAction) > 0 && !nodeActionEnvelope(params) {
			return assistantwire.OutsideDecisionReply{Code: "invalid_action", Error: errActionRequest.Error()}, true, nil
		}
		caller := &outsideCaller{key: "node:" + machine, kind: assistantwire.OutsideDecisionSourceKindScript, name: p.Source}
		rec, inserted, err := s.raiseOutsideDecision(ctx, caller, p.Decision)
		if err != nil {
			return outsideErrorReply(err), true, nil
		}
		return outsideReply(&rec, inserted), true, nil
	case assistantwire.DecisionGetMethod.Name, assistantwire.DecisionWithdrawMethod.Name:
		var p assistantwire.OutsideDecisionIDParams
		if err := json.Unmarshal(params, &p); err != nil || p.ID == "" {
			return assistantwire.OutsideDecisionReply{Code: "invalid_decision", Error: "a decision id is required"}, true, nil
		}
		caller := &outsideCaller{key: "node:" + machine, kind: assistantwire.OutsideDecisionSourceKindScript, name: machine}
		var rec acceptance.OutsideDecision
		var err error
		if method == assistantwire.DecisionGetMethod.Name {
			rec, err = s.outsideForCaller(ctx, caller, string(p.ID))
		} else {
			rec, err = s.withdrawOutsideDecision(ctx, caller, string(p.ID))
		}
		if err != nil {
			return outsideErrorReply(err), true, nil
		}
		return outsideReply(&rec, false), true, nil
	case models.NodeLaunchersPull: // a provider's secrets for this computer (models_launchers_scope.go): the connection's machine decides
		out, err := s.models().PullLauncher(ctx, machine, params)
		return out, true, err
	case models.NodeAgentsDefault: // what pi starts a new session on (models_launchers_scope.go agentsDefault)
		return s.models().AgentsDefault(ctx, machine), true, nil
	case "assistant.model":
		_ = json.Unmarshal(params, &p)
		allowed := s.assistantCaller(ctx, machine, p.SessionID)
		if !allowed {
			// The main conversation may still run on its confirmed computer after the
			// default computer changes. Only its kept external pick grants this scope.
			pick, kept := s.models().ModelPickOf(ctx, machine, p.SessionID)
			allowed = kept && proto.IsExternalLauncher(pick.Launcher) && s.externalScope(ctx, machine, p.SessionID)
		}
		if !allowed {
			return map[string]any{}, true, nil
		}
		out, err := s.SendParams(ctx, SendParams{MachineID: machine, SessionID: p.SessionID, Params: map[string]any{}})
		return out, true, err
	case assistantwire.DeviceAssistantResumeCheck:
		return map[string]any{"allowed": turnresume.CheckAllowed(ctx, s.turnResumeHost(), machine, params)}, true, nil
	case "assistant.context":
		_ = json.Unmarshal(params, &p)
		// The machine is the connection's, not anything in params. A guest conversation gets no snapshot: it is the
		// user's state (guest.go).
		if s.isGuest(ctx, machine, p.SessionID) {
			return map[string]any{}, true, nil
		}
		if !s.assistantCaller(ctx, machine, p.SessionID) {
			return ContextResult{}, true, nil
		}
		contextbudget.AuthorizedWithStanding(ctx, func(c context.Context) string { return s.standingMemorySection(c, machine, p.SessionID) })
		return s.Context(ctx, ContextParams{SessionID: p.SessionID, MachineID: machine, Cwd: p.Cwd, Ack: p.Ack, RecoveryID: p.RecoveryID, Checkpoint: p.Checkpoint, RecoveryOnly: p.RecoveryOnly, PrepareRecovery: p.PrepareRecovery, Query: kbtools.AutoInjectQuery(p.Query, p.MessageSourceKind, s.logf)}), true, nil
	}
	return nil, false, nil
}
