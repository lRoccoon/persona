package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The channels are the assistant's (internal/assistant, channels*.go and feishu*.go; docs/extensions/channels.md): which
// conversation a channel talks to, following the turn and sending the answer back, what is asked there, the commands,
// the pushes and the sync mirror. This file is the hub's end of them on the bus:
//
//   - in: the owner's messages (channels.receive, feishu.message) and card presses (feishu.card_action) go to the
//     assistant (bots_chat.go, channels_extension.go); new and ended cards are told (interaction.announced,
//     interaction.ended); a conversation it follows has its items and the text it writes sent on (session.items,
//     session.delta) until it unfollows or disconnects;
//   - out: plain transport methods (app.call feishu.*, channels.*, interactions.resolve; device.call session.follow,
//     session.unfollow, session.send_once) the assistant asks for.
//
// The session lists' channels and the finished push a channel's turn skips are no longer drawn here: the manager's
// fleet reads them from the assistant's snapshot (ChannelsReport; internal/assistant/fleet_snapshot.go, fleet_push.go).

// channelNoted tells the assistant a channel's message went into a conversation through the apps' routes (a voice
// conversation's errand, POST …/messages with client_msg_id voice-…): the conversation shows where it came from.
func (h *Hub) channelNoted(id, machine, session string) {
	_ = h.notifyBus(h.sessionOwner(machine, session), assistantwire.EventChannelNoted, assistantwire.ChannelNoted{Channel: id, MachineID: machine, SessionID: session})
}

// ---- following a conversation for the assistant ----

// channelsDeviceCall answers the device methods of the channels' turns; false for the others.
func (h *Hub) channelsDeviceCall(ctx context.Context, m *Machine, p assistantwire.DeviceCall) (json.RawMessage, bool, error) {
	switch p.Method {
	case assistantwire.DeviceSessionSendOnce, assistantwire.DeviceAssistantAnswerAgain:
		var a map[string]any
		if err := json.Unmarshal(p.Params, &a); err != nil {
			return nil, true, err
		}
		if id, _ := a["client_msg_id"].(string); id == "" {
			return nil, true, errors.New("session.send_once needs client_msg_id")
		}
		manager, _ := callerOf(ctx)
		method := "session.send"
		if p.Method == assistantwire.DeviceAssistantAnswerAgain {
			method = p.Method
			if after, _ := a["answer_again_after"].(string); after == "" {
				return nil, true, errors.New("assistant.answer_again needs the transcript tail")
			}
		}
		out, err := h.sendOnce(ctx, m, method, a, manager)
		return out, true, err
	}
	return nil, false, nil
}

// sendOnce sends with the same once-only guard as the app (send.go): a message id is sent at most once, answered as its
// node answers (the thread a waiting Codex's first message began: larkxdm FirstMessage), or sent_before. A clarification
// proof is consumed only after that guard agrees to send, and is valid for its exact card, manager, destination, text and client_msg_id.
func (h *Hub) sendOnce(ctx context.Context, m *Machine, method string, p map[string]any, manager string) (json.RawMessage, error) {
	id, _ := p["client_msg_id"].(string)
	sid, _ := p["session_id"].(string)
	token, _ := p[assistantwire.ClarificationProofParam].(string)
	interactionID, _ := p[assistantwire.ClarificationInteractionParam].(string)
	delete(p, assistantwire.ClarificationProofParam)
	delete(p, assistantwire.ClarificationInteractionParam)
	if h.store != nil {
		if !h.quiesce.begin() {
			return nil, i18n.Err("hub-selfupdate.err_quiesced")
		}
		defer h.quiesce.end()
		state, err := h.store.ClaimSend(ctx, id, m.cfg.ID, sid)
		switch {
		case err != nil:
			return nil, err
		case state == sendDelivered: // sent before, nothing now
			return json.RawMessage(`{"sent_before":true}`), nil
		case state == sendSending || state == sendUnknown:
			return nil, &rpc.Error{Code: assistantwire.CodeChannelSendInDoubt, Message: i18n.T(i18n.From(ctx), "hub-assistant_channels.send_in_doubt"),
				Data: json.RawMessage(`{"delivered":"unknown"}`)}
		}
	}
	if token != "" {
		proof, err := h.takeClarificationProof(ctx, manager, token)
		if err == nil {
			text, _ := p["text"].(string)
			if !clarificationProofMatches(proof, interactionID, m.cfg.ID, sid, id, text) {
				err = errors.New("clarification proof does not match this message")
			}
		}
		if err != nil {
			if h.store != nil {
				// Validation happened before any node call: this is a definite failed
				// claim, never an uncertain delivery.
				if serr := h.store.SettleSend(context.WithoutCancel(ctx), id, ""); serr != nil {
					h.logf("channels: settle unverified clarification: %v", serr)
				}
			}
			return nil, err
		}
		ctx = withVerifiedClarification(ctx, proof.Text)
	}
	if method == assistantwire.DeviceAssistantAnswerAgain {
		p["once_id"] = id
		delete(p, "client_msg_id") // the persisted follow-up is Persona's message
	}
	out := json.RawMessage(`{}`)
	err := m.call(ctx, method, p, &out)
	if h.store != nil {
		if serr := h.store.SettleSend(context.WithoutCancel(ctx), id, sendOutcome(err)); serr != nil {
			h.logf("channels: settle send: %v", serr)
		}
	}
	return out, err
}

// assistantSocketRoutesRelayed relays the assistant's WebSocket routes (assistantwire.SocketRoutes: a meeting's audio
// socket, docs/assistant/meeting-minutes.md "Audio from the phone") to its manager as the extensions' sockets are
// (relayToManager): over a relay stream, never as http.request, which cannot upgrade. Who asked goes in the hub's
// headers, the credential (Bearer or ?token=) stays here, revoking the device ends the socket (trackRelayed), and
// while the manager is away the upgrade is refused 503 assistant_offline. Full credentials only: the auth already
// refuses an answer-only device and an extension's token (no extwire.RouteScopes entry opens these), and so does this,
// before anything goes to the manager.
func (h *Hub) assistantSocketRoutesRelayed(api *http.ServeMux) {
	for _, pattern := range assistantwire.SocketRoutes {
		api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			p := principalOf(r.Context())
			a2a := pattern == assistantwire.A2ARPC || pattern == assistantwire.A2ACard
			if p.Role != roleFull && !(a2a && p.Role == roleScoped && slices.Contains(p.Scopes, assistantwire.ScopeA2A)) {
				writeErr(w, http.StatusForbidden, errors.New(http.StatusText(http.StatusForbidden)))
				return
			}
			h.relayToManager(w, r, false)
		})
	}
}

// assistantSockets matches assistantwire.SocketRoutes, as the API mux does.
var assistantSockets = sync.OnceValue(func() *http.ServeMux {
	mux := http.NewServeMux()
	for _, pattern := range assistantwire.SocketRoutes {
		mux.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
	}
	return mux
})

// isAssistantSocket says whether r is one of assistantwire.SocketRoutes: open for as long as a meeting records
// (longLived).
func isAssistantSocket(r *http.Request) bool {
	_, pattern := assistantSockets().Handler(r)
	return pattern != ""
}

// managerBotConflict identifies the managers sharing a bot, without exposing the bot's account ID to clients.
type managerBotConflict struct {
	Platform string   `json:"platform"`
	Managers []string `json:"managers"`
}

// managerBotConflicts compares the last reports of installed managers, including offline ones. Reports from
// removed managers and repeated identities within one manager cannot create a warning.
func (h *Hub) managerBotConflicts(roster []managerInfo) []managerBotConflict {
	groups := map[extwire.BotIdentity][]string{}
	for _, m := range roster {
		if m.Installing != nil {
			continue
		}
		r := h.extReportOf(m.ID)
		if r == nil {
			continue
		}
		for _, bot := range r.BotIdentities {
			bot.ID = strings.TrimSpace(bot.ID)
			if bot.ID == "" || (bot.Kind != "feishu" && bot.Kind != "wechat") {
				continue
			}
			if !slices.Contains(groups[bot], m.ID) {
				groups[bot] = append(groups[bot], m.ID)
			}
		}
	}
	var out []managerBotConflict
	for bot, ids := range groups {
		if len(ids) > 1 {
			slices.Sort(ids)
			out = append(out, managerBotConflict{Platform: bot.Kind, Managers: ids})
		}
	}
	slices.SortFunc(out, func(a, b managerBotConflict) int {
		if c := cmp.Compare(a.Platform, b.Platform); c != 0 {
			return c
		}
		return slices.Compare(a.Managers, b.Managers)
	})
	return slices.CompactFunc(out, func(a, b managerBotConflict) bool {
		return a.Platform == b.Platform && slices.Equal(a.Managers, b.Managers)
	})
}

type terminalAgentSendKey struct{}

func terminalAgentSend(ctx context.Context) bool {
	enabled, _ := ctx.Value(terminalAgentSendKey{}).(bool)
	return enabled
}

// withTerminalAgentTarget limits the terminal entry point before the receipt
// middleware can claim an operation. Use the manager's kept rows so an Agent
// on a disconnected computer still has an exact identity.
func (h *Hub) withTerminalAgentTarget(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !personSent(r.Context()) {
			writeCode(w, http.StatusForbidden, "full_device_required",
				i18n.T(h.requestLang(r), "agent-send.full_device_required"), map[string]any{"delivered": "none"})
			return
		}
		if r.Method == http.MethodPost && !clientOpUUID.MatchString(r.Header.Get("X-Persona-Op-Id")) {
			writeCode(w, http.StatusBadRequest, "operation_id_required",
				i18n.T(h.requestLang(r), "agent-send.invalid_id"), map[string]any{"delivered": "none"})
			return
		}
		m := h.localMachine(r.PathValue("mid"))
		if _, ok := h.terminalAgentTarget(m, r.PathValue("sid")); !ok {
			h.refuseTerminalAgent(w, r)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), terminalAgentSendKey{}, true)))
	}
}

func (h *Hub) terminalAgentTarget(m *Machine, id string) (proto.Session, bool) {
	if m == nil || id == "" || m.conversationDeleted(id) || h.isMainOn(m.cfg.ID, id) {
		return proto.Session{}, false
	}
	row, known := m.session(id)
	return row, known && !row.Archived && !row.Assistant && !m.isAssistant(row)
}

func (h *Hub) refuseTerminalAgent(w http.ResponseWriter, r *http.Request) {
	writeCode(w, http.StatusNotFound, "agent_target_required",
		i18n.T(h.requestLang(r), "agent-send.target_required"), map[string]any{"delivered": "none"})
}

func (h *Hub) terminalAgentCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]string{"machine_id": r.PathValue("mid"), "session_id": r.PathValue("sid")})
}
