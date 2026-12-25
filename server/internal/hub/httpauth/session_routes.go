package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/swarmhttp"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// SessionRoutesDeps binds the thirty-one conversation routes and the clear-session orchestration
// to the hub root. The root supplies machine resolution, the existing middleware, the session
// handlers that stay in the root and the node/manager calls; this file owns route registration,
// the screen query record, the empty-object validation, the clear flow and its error codes, at
// the same point in registerAPIRoutes as the old h.sessionRoutes registrar. Exported alias over the
// unexported record keeps the application layer at zero app-exported-record growth.
type SessionRoutesDeps = sessionRoutesDeps

type sessionRoutesDeps struct {
	// WithoutTerminalControls rejects extension/scoped terminal control characters before a
	// route runs.
	WithoutTerminalControls func(next http.HandlerFunc) http.HandlerFunc
	// WithClientOp applies the durable operation receipt for the named operation.
	WithClientOp func(kind string, next http.HandlerFunc) http.HandlerFunc
	// ExtensionReadable hides a space/unknown conversation from an extension token.
	ExtensionReadable func(next http.HandlerFunc) http.HandlerFunc
	// ExtensionControllable guards controls before they record receipts or forward.
	ExtensionControllable func(next http.HandlerFunc) http.HandlerFunc
	// WithTerminalAgentTarget limits the terminal entry point to a valid agent target.
	WithTerminalAgentTarget func(next http.HandlerFunc) http.HandlerFunc
	// PaneAddressFullOnly refuses a pane-addressed screen read from a non-full device.
	PaneAddressFullOnly func(next http.HandlerFunc) http.HandlerFunc
	// WithMachine runs fn after the root's unknown-machine and response-writer preparation,
	// handing it the narrow session machine adapter.
	WithMachine func(fn func(w http.ResponseWriter, r *http.Request, m SessionMachine)) http.HandlerFunc

	// ListSessions lists the manager's conversations.
	ListSessions http.HandlerFunc
	// StartSession starts a conversation.
	StartSession http.HandlerFunc
	// SessionItems reads one conversation's items.
	SessionItems http.HandlerFunc
	// SessionImage serves an item's image.
	SessionImage http.HandlerFunc
	// SessionVisualization serves an item's visualization.
	SessionVisualization http.HandlerFunc
	// SessionItemFull serves an item's full record.
	SessionItemFull http.HandlerFunc
	// SendMessage is the machine-bound message send shared by the two /messages routes.
	SendMessage http.HandlerFunc
	// BrowserAnnotationMessages is the browser annotation-message send.
	BrowserAnnotationMessages http.HandlerFunc
	// TerminalAgentCheck answers the terminal agent-target read.
	TerminalAgentCheck http.HandlerFunc
	// InterruptSession stops a conversation's agent.
	InterruptSession http.HandlerFunc
	// SessionFocus restores the configured model focus (restore_model.go).
	SessionFocus http.HandlerFunc
	// RewindSession rewinds a Claude conversation.
	RewindSession http.HandlerFunc
	// RestoreSessionModel restores the configured model after a refusal fallback.
	RestoreSessionModel http.HandlerFunc
	// ContinueInNewChat carries a conversation into a new chat.
	ContinueInNewChat http.HandlerFunc
	// ForkSession forks a conversation (the root keeps its fork/carry orchestration).
	ForkSession http.HandlerFunc
	// RenameSession renames a conversation.
	RenameSession http.HandlerFunc
	// DeleteSession deletes a conversation.
	DeleteSession http.HandlerFunc
	// SessionModes updates model, permission, effort and ultracode modes.
	SessionModes http.HandlerFunc
	// RenameSpace renames a workspace.
	RenameSpace http.HandlerFunc
	// SessionInfo reads one conversation's info.
	SessionInfo http.HandlerFunc

	// Proxy forwards a GET to the node and writes the raw answer.
	Proxy func(method string, params func(*http.Request) any) http.HandlerFunc
	// ProxyBody forwards a POST body (plus session_id) to the node.
	ProxyBody func(method string) http.HandlerFunc

	// CallErr maps a node/RPC failure through the root's error mapping.
	CallErr func(w http.ResponseWriter, r *http.Request, err error)

	// Principal reads the request credential's role from its context.
	Principal func(r *http.Request) Principal
	// ManualTitle asks the owning manager for the session's current manual title.
	ManualTitle func(ctx context.Context, machineID, sessionID string) (string, error)
	// InvalidateSession drops the cached session row after a clear.
	InvalidateSession func(machineID, sessionID string)
	// WriteRawJSON writes a node JSON answer verbatim.
	WriteRawJSON func(w http.ResponseWriter, out json.RawMessage)
}

// SessionMachine is the narrow per-request view of a resolved machine the session routes need:
// its id, the manager-reported row, whether the row is the manager's own assistant, the node call
// for the swarm board and the session-clear carry. Exported alias over the unexported record.
type SessionMachine = sessionMachine

type sessionMachine struct {
	ID          string
	Session     func(id string) (proto.Session, bool)
	IsAssistant func(row proto.Session) bool
	Call        swarmhttp.CallFunc
	Carry       func(params devicewire.SessionClearParams) (json.RawMessage, bool)
}

// sessionScreenParams are the typed query parameters of GET /sessions/{mid}/{sid}/screen; the
// node decodes the same four fields the former untyped parameter map carried.
type sessionScreenParams struct {
	SessionID string `json:"session_id"`
	Lines     int    `json:"lines"`
	Source    string `json:"source"`
	Format    string `json:"format"`
}

// RegisterSessionRoutes mounts the thirty-one conversation routes on the protected app api mux,
// at the same registerAPIRoutes call point as the old h.sessionRoutes registrar.
func RegisterSessionRoutes(api *http.ServeMux, d SessionRoutesDeps) {
	api.HandleFunc("GET /api/v1/sessions", d.ListSessions)
	api.HandleFunc("POST /api/v1/sessions", d.WithoutTerminalControls(d.WithClientOp("start", d.StartSession)))
	// extensionReadable: an extension's token never reads a health-space conversation (extension_private.go).
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/items", d.ExtensionReadable(d.SessionItems))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/items/{iid}/image", d.ExtensionReadable(d.SessionImage))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/items/{iid}/visualization", d.ExtensionReadable(d.SessionVisualization))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/items/{iid}/full", d.ExtensionReadable(d.SessionItemFull))
	send := d.ExtensionControllable(d.WithoutTerminalControls(d.WithClientOp("message", d.SendMessage)))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/messages", send)
	api.HandleFunc("POST /api/v1/machines/{mid}/sessions/{sid}/send", send)
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/annotation-messages", d.BrowserAnnotationMessages)
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/agent-messages", d.WithTerminalAgentTarget(d.TerminalAgentCheck))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/agent-messages", d.WithTerminalAgentTarget(d.WithClientOp("message", d.SendMessage)))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/attach", d.ProxyBody("session.attach"))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/interrupt", d.ExtensionControllable(d.WithClientOp("interrupt", d.InterruptSession)))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/keys", d.WithClientOp("keys", d.ProxyBody("session.keys"))) // keys pressed twice are not undone (#12532)
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/focus", d.SessionFocus)
	// #2436: rewind a Claude session to before one of its messages (rewind.go); a full device only, it restores files
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/rewind", d.WithClientOp("rewind", d.RewindSession))
	// #2528: back to the configured model after a refusal fallback (restore_model.go); a full device only, a relay
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/restore-model", d.WithClientOp("restore_model", d.RestoreSessionModel))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/continue-in-new-chat", d.WithClientOp("start", d.ContinueInNewChat))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/fork", d.WithClientOp("fork", d.ForkSession)) // "Branch to new chat" (node/fork.go), a side chat with side (session_side.go)
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/close", d.WithClientOp("close", d.ProxyBody("session.close")))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/clear", d.WithClientOp("clear", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m SessionMachine) {
		sessionClear(w, r, m, d)
	})))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/queue", d.ExtensionControllable(d.WithoutTerminalControls(d.ProxyBody("session.queue.edit"))))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/queue/send-now", d.ExtensionControllable(d.WithoutTerminalControls(d.WithClientOp("send_now", d.ProxyBody("session.queue.send_now"))))) // #6088, #12532
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/rename", d.ExtensionControllable(d.WithoutTerminalControls(d.WithClientOp("rename", d.RenameSession))))
	api.HandleFunc("DELETE /api/v1/sessions/{mid}/{sid}", d.DeleteSession)
	// Model, permission, effort and the independent ultracode switch may each be left out (ultracode.go).
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/modes", d.WithClientOp("modes", d.SessionModes))
	api.HandleFunc("POST /api/v1/machines/{mid}/spaces/{wid}/rename", d.RenameSpace)
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/info", d.ExtensionReadable(d.SessionInfo))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/swarm", d.ExtensionReadable(d.WithMachine(func(w http.ResponseWriter, r *http.Request, m SessionMachine) {
		swarmhttp.Serve(w, r, m.ID, r.PathValue("sid"), m.Call, d.CallErr)
	})))
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/screen/before", d.PaneAddressFullOnly(d.ProxyBody("session.screen.before")))
	api.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/screen", d.ExtensionReadable(d.PaneAddressFullOnly(d.Proxy("session.screen", func(r *http.Request) any {
		q := r.URL.Query()
		return sessionScreenParams{SessionID: r.PathValue("sid"), Lines: atoi(q.Get("lines")), Source: q.Get("source"), Format: q.Get("format")}
	}))))
}

// sessionClear runs POST /api/v1/sessions/{mid}/{sid}/clear: only the owner's full device may
// clear, and the request body must be the empty object. It carries the node's session.clear
// after asking the manager for the current manual title, then drops the cached row and relays
// the node answer verbatim.
func sessionClear(w http.ResponseWriter, r *http.Request, m SessionMachine, d SessionRoutesDeps) {
	if d.Principal(r).Role != tokenRoleFull {
		writeErr(w, http.StatusForbidden, i18n.Err("rpc-errors.clear_forbidden"))
		return
	}
	if !emptySessionObject(w, r, 4<<10) {
		return
	}
	sid := r.PathValue("sid")
	p := devicewire.SessionClearParams{SessionID: wireids.SessionID(sid)}
	if row, ok := m.Session(sid); ok {
		if row.Assistant || row.Archived || m.IsAssistant(row) || row.ReadOnlyReason != "" {
			writeErrCode(w, http.StatusConflict, proto.CodeClearUnsupported, i18n.Err("rpc-errors.clear_unsupported"))
			return
		}
		if row.TitleManual || row.TitleSource == proto.TitleSourceManual {
			p.Title = row.Title
		}
	}
	// The manager can have a newer manual title even when the hub's cached row is also marked manual.
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	title, err := d.ManualTitle(ctx, m.ID, sid)
	cancel()
	if err == nil && title != "" {
		p.Title = title
	}
	out, ok := m.Carry(p)
	if ok {
		d.InvalidateSession(m.ID, sid)
		d.WriteRawJSON(w, out)
	}
}

// emptySessionObject accepts an empty body or the empty JSON object with the same strict object
// decoding and error mapping as the root's optionalObject, without keeping the decoded keys:
// clear only permits {}, so a present key is the clear_bad_request answer.
func emptySessionObject(w http.ResponseWriter, r *http.Request, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	tok, err := dec.Token()
	if errors.Is(err, io.EOF) {
		return true
	}
	if err != nil {
		writeBodyErr(w, err, err)
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		writeErr(w, http.StatusBadRequest, errors.New("request body must be a JSON object"))
		return false
	}
	keys := map[string]struct{}{}
	count := 0
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			writeBodyErr(w, err, err)
			return false
		}
		key, ok := ktok.(string)
		if !ok {
			writeErr(w, http.StatusBadRequest, errors.New("request body must be a JSON object"))
			return false
		}
		if !asciiSessionKey(key) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("request field %q must be ASCII", key))
			return false
		}
		lower := strings.ToLower(key)
		if _, dup := keys[lower]; dup {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("duplicate request field %q", lower))
			return false
		}
		keys[lower] = struct{}{}
		count++
		// RawMessage validates the value JSON without weakening the top-level key checks.
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			writeBodyErr(w, err, err)
			return false
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		if err != nil {
			writeBodyErr(w, err, err)
		} else {
			writeErr(w, http.StatusBadRequest, errors.New("request body must be a JSON object"))
		}
		return false
	}
	if count != 0 {
		writeErr(w, http.StatusBadRequest, i18n.Err("rpc-errors.clear_bad_request"))
		return false
	}
	return true
}

func asciiSessionKey(k string) bool {
	for i := 0; i < len(k); i++ {
		if k[i] >= 0x80 {
			return false
		}
	}
	return true
}

// ReactionHandler trusts only the authenticated principal. A full-role master
// credential can read but cannot speak for the owner.
func ReactionHandler(principal func(*http.Request) (string, bool), public func(string, string) bool, owner func(string, string) string, forward func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		role, registered := principal(r)
		m, s := r.PathValue("mid"), r.PathValue("sid")
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if role != tokenRoleFull && (role != tokenRoleReadOnly || !public(m, s)) {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		} else if !registered {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		forward(w, r, owner(m, s))
	}
}
