package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/swarmhttp"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// sessionRoutes are the conversations: the list, starting one, its items, and what the user does in it.
func (h *Hub) sessionRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/sessions", h.listSessions)
	api.HandleFunc("POST /api/v1/sessions", h.withoutTerminalControls(h.withClientOp("start", h.startSession)))
	// extensionReadable: an extension's token never reads a health-space conversation (extension_private.go).
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/items", h.extensionReadable(h.withMachine(h.sessionItems)))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/items/{iid}/image", h.extensionReadable(h.withMachine(h.sessionImage)))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/items/{iid}/visualization", h.extensionReadable(h.withMachine(h.sessionVisualization)))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/items/{iid}/full", h.extensionReadable(h.withMachine(h.sessionItemFull)))
	send := h.extensionControllable(h.withoutTerminalControls(h.withClientOp("message", h.withMachine(h.sendMessage))))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/messages", send)
	api.HandleFunc("POST /api/v1/machines/{mid}/sessions/{sid}/send", send)
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/annotation-messages", h.browserAnnotationMessages())
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/agent-messages", h.withTerminalAgentTarget(h.terminalAgentCheck))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/agent-messages", h.withTerminalAgentTarget(h.withClientOp("message", h.withMachine(h.sendMessage))))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/attach", h.proxyBody("session.attach"))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/interrupt", h.extensionControllable(h.withClientOp("interrupt", h.withMachine(h.interruptSession))))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/keys", h.withClientOp("keys", h.proxyBody("session.keys"))) // keys pressed twice are not undone (#12532)
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/focus", h.withMachine(h.sessionFocus))
	// #2436: rewind a Claude session to before one of its messages (rewind.go); a full device only, it restores files
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/rewind", h.withClientOp("rewind", h.withMachine(h.rewindSession)))
	// #2528: back to the configured model after a refusal fallback (restore_model.go); a full device only, a relay
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/restore-model", h.withClientOp("restore_model", h.withMachine(h.restoreSessionModel)))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/continue-in-new-chat", h.withClientOp("start", h.withMachine(h.continueInNewChat)))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/fork", h.withClientOp("fork", h.withMachine(h.forkSession))) // "Branch to new chat" (node/fork.go), a side chat with side (session_side.go)
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/close", h.withClientOp("close", h.proxyBody("session.close")))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/clear", h.withClientOp("clear", h.withMachine(h.clearSession)))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/queue", h.extensionControllable(h.withoutTerminalControls(h.proxyBody("session.queue.edit"))))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/queue/send-now", h.extensionControllable(h.withoutTerminalControls(h.withClientOp("send_now", h.proxyBody("session.queue.send_now"))))) // #6088, #12532
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/rename", h.extensionControllable(h.withoutTerminalControls(h.withClientOp("rename", h.withMachine(h.renameSession)))))
	api.HandleFunc("DELETE /api/v1/sessions/{mid}/{sid}", h.withMachine(h.deleteSession))
	// Model, permission, effort and the independent ultracode switch may each be left out (ultracode.go).
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/modes", h.withClientOp("modes", h.withMachine(h.sessionModes)))
	api.HandleFunc("POST /api/v1/machines/{mid}/spaces/{wid}/rename", h.withMachine(h.renameSpace))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/info", h.extensionReadable(h.withMachine(h.sessionInfo)))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/swarm", h.extensionReadable(h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		swarmhttp.Serve(w, r, m.cfg.ID, r.PathValue("sid"), m.call, readCallErr)
	})))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/screen/before", paneAddressFullOnly(h.proxyBody("session.screen.before")))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/screen", h.extensionReadable(paneAddressFullOnly(h.proxy("session.screen", func(r *http.Request) any {
		q := r.URL.Query()
		return map[string]any{"session_id": r.PathValue("sid"), "lines": atoi(q.Get("lines")), "source": q.Get("source"), "format": q.Get("format")}
	}))))
}

func (h *Hub) clearSession(w http.ResponseWriter, r *http.Request, m *Machine) {
	if principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, i18n.Err("rpc-errors.clear_forbidden"))
		return
	}
	body, ok := optionalObject(w, r, 4<<10)
	if !ok {
		return
	}
	if len(body) != 0 {
		writeErr(w, http.StatusBadRequest, i18n.Err("rpc-errors.clear_bad_request"))
		return
	}
	sid := r.PathValue("sid")
	p := devicewire.SessionClearParams{SessionID: wireids.SessionID(sid)}
	if row, ok := m.session(sid); ok {
		if row.Assistant || row.Archived || m.isAssistant(row) || row.ReadOnlyReason != "" {
			writeErrCode(w, http.StatusConflict, proto.CodeClearUnsupported, i18n.Err("rpc-errors.clear_unsupported"))
			return
		}
		if row.TitleManual || row.TitleSource == proto.TitleSourceManual {
			p.Title = row.Title
		}
	}
	// The manager can have a newer manual title even when the hub's cached row is also marked manual.
	ref := assistantwire.SessionRef{MachineID: m.cfg.ID, SessionID: sid}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	result, err := callAssistant(ctx, h.asstOf(h.sessionOwner(ref.MachineID, ref.SessionID)), assistantwire.AgentManualTitleMethod, ref)
	cancel()
	if err == nil && result.Title != "" {
		p.Title = result.Title
	}
	out, ok := h.carry(w, r, m, nodeproto.MethodSessionClear, p, 7*time.Minute, "rpc-errors.node_outdated", true) // a new session, from this one
	if ok {
		h.sessionCache.Invalidate(m.cfg.ID, sid)
		writeRawJSON(w, out)
	}
}

// forkSession is POST /api/v1/sessions/{mid}/{sid}/fork: "Branch to new chat" (node/fork.go), with `side` a side chat
// of the session (#19005, node/fork_side.go) and with `promote_side` that side made a chat of its own. Each carries the
// session's conversation into a new one, so its manager is asked first (forks); a new session the node makes (not a
// promotion: the side keeps its id) is the owner's start under way there until its end is reported with the id the
// node answered (none: refused; a timeout says nothing, as it may come still). A node without session_side would take
// a side request for a plain branch and drop the question: refused with 409 side_unsupported until it is updated.
func (h *Hub) forkSession(w http.ResponseWriter, r *http.Request, m *Machine) {
	p, ok := optionalObject(w, r, 32<<20)
	if !ok {
		return
	}
	p["session_id"] = r.PathValue("sid")
	// Resuming an offline session can take a while (shell + agent startup); a side also starts one.
	method, params, wait := "session.fork", any(p), 90*time.Second
	if promote, _ := p["promote_side"].(bool); promote { // a distinct method lets old nodes refuse it, not make a plain fork
		method, params, wait = "session.side_promote", map[string]any{"session_id": r.PathValue("sid")}, 30*time.Second
	} else if side, _ := p["side"].(bool); side && !m.takesSides() {
		writeErrCode(w, http.StatusConflict, "side_unsupported", i18n.Err("hub-session_side.node_outdated"))
		return
	}
	if out, ok := h.carry(w, r, m, method, params, wait, "", method == "session.fork"); ok {
		writeRawJSON(w, out)
	}
}

// carry calls m's node's method making a new session, from session sid once it may be carried (forks; none: a pane's
// agent; outdated: as callNode); starting (a branch, a cleared session, a pane's agent: the node makes it now) names
// that start to the manager, then reports its end under the session the node answered (its "session_id"). With neither
// a session nor a start, it is callNode.
func (h *Hub) carry(w http.ResponseWriter, r *http.Request, m *Machine, method string, params any, wait time.Duration, outdated string, starting bool) (json.RawMessage, bool) {
	end, ok := h.carrying(w, r, m, starting, false)
	err := errors.New("refused") // unless callNode reads the node's error
	if ok {
		var made assistantwire.AgentStartResult // the node's answer: {"session_id"}
		out, ok := h.callNode(w, r, m, method, params, wait, outdated, nil, func(e error) bool { err = e; return false })
		_ = json.Unmarshal(out, &made)
		return out, end(ok, made.SessionID, err)
	}
	return nil, false
}

// carrying asks forks before m's node is called from session sid (none: a pane's agent), naming the start (starting; first:
// a plain message to sid's waiting row) it makes a new session under; end reports that start's end with the session the
// node answered under (none: no result ID, no launcher's to count) and says ok.
func (h *Hub) carrying(w http.ResponseWriter, r *http.Request, m *Machine, starting, first bool) (end func(ok bool, id wireids.SessionID, err error) bool, asked bool) {
	start := map[bool]assistantwire.StartKey{true: assistantwire.StartKey(randomHex(8))}[starting]
	return func(ok bool, id wireids.SessionID, err error) bool {
		if starting {
			h.startEnded(h.sessionOwner(m.cfg.ID, r.PathValue("sid")), nil, assistantwire.StartEnded{MachineID: m.cfg.ID, OK: ok, Start: start,
				Result: &assistantwire.AgentStartResult{SessionID: id}}, map[bool]error{false: err}[ok])
		}
		return ok
	}, !starting && r.PathValue("sid") == "" || h.forks(w, r, m, start, first)
}

// forks: m's session sid may be carried into a new session, as its manager says (not a private-DM visitor's, nor one
// whose tree cannot be told, #33523), which notes start (one the hub makes now; "" none; first: AgentForksParams) as the
// owner's start under way; else, also while no manager can be asked, 409 visitor_session (w nil: none written, the caller
// goes on). An older manager, which keeps no visitor's tree from these (no agent_forks), is not asked.
func (h *Hub) forks(w http.ResponseWriter, r *http.Request, m *Machine, start assistantwire.StartKey, first bool) bool {
	ref := assistantwire.SessionRef{MachineID: m.cfg.ID, SessionID: r.PathValue("sid")}
	if conn, asks := h.startConnection(h.sessionOwner(ref.MachineID, ref.SessionID), assistantwire.CapabilityAgentForks); conn != nil && !asks {
		return true
	}
	res, err := callAssistant(r.Context(), h.asstOf(h.sessionOwner(ref.MachineID, ref.SessionID)), assistantwire.AgentForksMethod,
		assistantwire.AgentForksParams{SessionRef: ref, Start: start, FirstMessage: first})
	if (err != nil || !res.Forks) && w != nil {
		writeErrCode(w, http.StatusConflict, "visitor_session", i18n.Err("hub-session_side.visitor_session"))
	}
	return err == nil && res.Forks
}

// takesSides: the machine's node opens side chats (capability session_side), as its manager reported it; not before
// the manager reported the node at all (switchesLaunchers says why).
func (m *Machine) takesSides() bool {
	m.mu.Lock()
	reported := m.info.Protocol > 0 || m.info.Version != ""
	m.mu.Unlock()
	return reported && m.hasCapability(nodeproto.SessionSide)
}

// Only hub configuration can vouch for a launcher absent from the node's list.
// This stays shared with session.start, whose work path is already a hub concern.
func setWorkLauncherConfig(m *Machine, name string, params map[string]any) {
	for _, l := range m.cfg.Launchers {
		if l.Name == name {
			params["configured"] = true
			params["configured_agent"] = l.AgentType
			return
		}
	}
}
