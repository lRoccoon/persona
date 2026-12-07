package ownerwords

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// senderAsk bounds the look for a line's sender on the assistant's computer.
const senderAsk = 30 * time.Second

// nodeCaller is the host's call to a computer's node (platform.Base.Call).
type nodeCaller interface {
	Call(ctx context.Context, device, method string, params, out any) error
}

// The lines typed into the Agents' sessions on a computer (step 3 of #22393): the node reports each user line its
// Agents' transcripts gain (assistantwire.MethodOwnerLines, #22405), with what it saw of the sender, once the manager
// asks for them (NodeConfigureCall); the manager judges each with owner_messages' rule (source.ReportedLine) and keeps
// the owner's own, owner_typed, in the queue (channel terminal, evidence rule node_report).

// errNoQueue: the manager has no queue to keep the lines in (no database): the node keeps them and sends them again.
var errNoQueue = errors.New("owner words: no queue to keep the lines in")

// NodeLines takes a batch machine's node reported (params, an assistantwire.OwnerLinesRequest): every line is judged and
// the owner's typed ones kept, once each (their place keeps them). The node looked for a sender only on its own
// computer; the assistant's conversations, which type into Agents with agent_send, are on assistantMachine, so a typed
// line is also looked for there (sessions.senders) and kept only when that computer searched through and found none;
// when it could not, the batch fails and the node sends it again. It answers how many it took, every line, so the node
// lets them go; it fails, and the node sends the batch again, only when there is nowhere to keep them or the request
// cannot be read. A line the queue refuses is left out and logged, as at arrival.
func (w Words) NodeLines(ctx context.Context, machine, assistantMachine string, params json.RawMessage) (assistantwire.OwnerLinesResponse, error) {
	var req assistantwire.OwnerLinesRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return assistantwire.OwnerLinesResponse{}, fmt.Errorf("%s: %w", assistantwire.MethodOwnerLines, err)
	}
	if len(req.Lines) > assistantwire.OwnerLinesBatchMax {
		return assistantwire.OwnerLinesResponse{}, fmt.Errorf("%s: %d lines, at most %d", assistantwire.MethodOwnerLines, len(req.Lines), assistantwire.OwnerLinesBatchMax)
	}
	st := w.store()
	if st == nil {
		return assistantwire.OwnerLinesResponse{}, errNoQueue
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	var typed []assistantwire.OwnerLine
	for _, l := range req.Lines {
		if src, _, skip := source.ReportedLine(l); !skip && src == source.OwnerTyped && l.SessionID != "" && l.Item != "" && !l.At.IsZero() {
			typed = append(typed, l)
		}
	}
	sent, searched := w.sentFrom(ctx, machine, assistantMachine, typed)
	if !searched { // the node keeps the batch and sends it again: nothing is lost, nothing is kept unproven
		return assistantwire.OwnerLinesResponse{}, fmt.Errorf("%s: the assistant's computer could not be searched for senders", assistantwire.MethodOwnerLines)
	}
	for _, l := range typed {
		if sent[string(l.Item)] {
			continue // one of the assistant's conversations sent it (agent_send)
		}
		w.put(ctx, st, utteranceadapt.Record{At: l.At, Channel: string(modapi.OwnerUtteranceChannelTerminal),
			Source: string(modapi.OwnerUtteranceSourceOwnerTyped), Machine: machine, Session: l.SessionID.String(),
			Item: string(l.Item), TabTitle: l.Tab, Directory: l.Cwd, ConversationTitle: l.Title, Text: l.Text},
			modapi.OwnerUtteranceEvidence{Rule: modapi.OwnerUtteranceRuleNodeReport})
	}
	return assistantwire.OwnerLinesResponse{Taken: len(req.Lines)}, nil
}

// sentFrom asks the assistant's computer which of lines one of its sessions sent (by their items), and whether it
// searched through; a line too short to tell by its words is no one's. Nothing to ask (no line, or the lines arrived on
// the assistant's own computer, whose node looked already) is searched; a host or node that cannot be asked is not.
func (w Words) sentFrom(ctx context.Context, machine, assistantMachine string, lines []assistantwire.OwnerLine) (map[string]bool, bool) {
	var qs []proto.SenderQuery
	for _, l := range lines {
		if q, ok := proto.SenderQueryFor(string(l.Item), l.At, l.SessionID.String(), "", l.Text); ok {
			qs = append(qs, q)
		}
	}
	if len(qs) == 0 || assistantMachine == "" || assistantMachine == machine {
		return nil, true
	}
	caller, ok := w.host.(nodeCaller)
	if !ok {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, senderAsk)
	defer cancel()
	var res proto.SendersResult
	if err := caller.Call(ctx, assistantMachine, proto.MethodSessionsSenders, proto.SendersRequest{Lines: qs}, &res); err != nil {
		if !strings.Contains(err.Error(), "unknown method") {
			w.host.Logf("assistant: owner words: senders on %s: %v", assistantMachine, err)
		}
		return nil, false
	}
	sent := map[string]bool{}
	for _, m := range res.Senders {
		sent[m.Key] = true
	}
	return sent, res.Stats.Complete
}

// nodeAnnouncer is the devices' record of what a node said it can do.
type nodeAnnouncer interface {
	NodeAnnounced(id, capability string) bool
}

// NodeConfigureCall is a new connection's partial node.configure that asks machine's node for its Agents' lines
// (assistantwire.ManagerFeatureOwnerLines), when the node announced it can send them (nodeproto.OwnerLines) and the
// manager has a queue; none otherwise. nodes is the devices' layer.
func (w Words) NodeConfigureCall(machine string, nodes any) (devicewire.NodeCall, bool) {
	a, ok := nodes.(nodeAnnouncer)
	if !ok || w.store() == nil || !a.NodeAnnounced(machine, nodeproto.OwnerLines) {
		return devicewire.NodeCall{}, false
	}
	raw, err := json.Marshal(map[string][]string{"manager_features": {assistantwire.ManagerFeatureOwnerLines}})
	if err != nil {
		return devicewire.NodeCall{}, false
	}
	return devicewire.NodeCall{MachineID: machine, Method: "node.configure", Params: raw}, true
}
