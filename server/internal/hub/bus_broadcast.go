package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hubhealth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/memtrim"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// A manager may publish only its own event types and references. Nested objects are checked before recipient selection.

// managerMessageTypes lists the built-in manager events.
var managerMessageTypes = map[string]bool{
	// the assistant
	"saved_agent_searches": true, "assistant_feed": true, "assistant_saved_prompts": true, "assistant_starred": true, "assistant_message_reactions": true, "assistant_schedule": true, "assistant_view": true, "assistant_view_action": true,
	"assistant_view_block": true, "agents.triage": true, "direction_offer": true, "directions": true, "interaction_reanswered": true, "kb_selection": true, "launcher_health": true,
	"model_profile": true, "navigation": true, "task_plan": true, "todos": true, "workspace_board": true, "workspace_board_settings": true, "conversation_topics": true,
	"resources": true, "meeting_live": true, "urgent_call": true, "health_intake": true, "health_strength": true,
	"health_items": true, "assistant_pages": true, "assistant_labs_seen": true, "assistant_settings": true, "assistant_notifications": true, "assistant_watches": true,
	"timeline_highlights": true, "ui_placements_changed": true,
	"assistant_tray":        true, // a conversation's tray changed (assistant conversation_tray.go, #25810)
	"live_calls":            true, // the calls going on now changed (assistant live_calls.go, #21320)
	"spending_cap_exceeded": true, // the assistant's spending-cap limiter crossed a threshold (models/spending_cap.go)
	// its extensions' manager
	"agents": true, "agents.prefs": true, "inbox": true, "mail_accounts": true, "messaging": true,
	"extension_auth": true, "extension_operation": true, "extension_ui": true, "plugin_ui": true,
	"extension_upgrade": true, "plugin_upgrade": true, "subscription": true,
	"text_lookup_changed":       true,
	"code_intelligence_changed": true,
	// its devices
	"file_transfer":          true,
	"held_start":             true,
	"persona_session_filter": true, // the Persona-only session filter changed (devices persona_session_filter.go)
}

// hubMessageTypes reserves hub-owned events even when an extension declares the same name.
var hubMessageTypes = map[string]bool{
	"hello": true, "client_hello_ack": true, "pong": true, "notify": true, "push_grading": true, "lock_test": true, "error": true,
	"interaction": true, "interaction_resolved": true,
	"counts":   true, // a manager's counts view as it told it (counts_view.go): only the hub relays it
	"machines": true, "sessions": true, "sessions_delta": true, "sessions_list": true, "items": true, "revs": true,
	"conversation_deleted": true,
	"delta":                true, "live": true, proto.FeatureMessageSendState: true, proto.FeatureTodoSendState: true,
	"screen": true, "tool_call": true, "hook_event": true, "fs_changed": true, "desktops": true, "endpoints": true,
	"terminal": true, "terminal_control": true, "herdr_state": true, "herdr_focus": true, "herdr_end": true, "herdr_data": true,
	"terminal_output_auth": true, "terminal_replay": true, // same-machine terminal output (terminal_output.go, terminal_replay.go)
	"fleet": true, "liveactivity": true, "look": true, "personas": true, "managers": true, "hub_update": true,
	"mutes": true, "pins": true,
	"hub_restarting":                           true,
	"read_settings":                            true, // Manual mark as read (#7356): the hub's own switch (read_settings.go)
	"extension_ui_stream":                      true, // reserved targeted transport; never a manager broadcast
	"device_relay_call":                        true, // reserved targeted transport; never a manager broadcast
	"device_relay_cancel":                      true, // reserved targeted transport; never a manager broadcast
	"assistant_surface_stream":                 true, // hub-validated stream protocol 2 relay (surface_stream.go)
	string(extwire.EventWebBundleGrantRevoked): true,
	string(proto.BroadcastResyncEventType):     true,
}

type managerBroadcast struct {
	typ  string
	data []byte
}

func (h *Hub) relayBroadcastFrom(from string, message json.RawMessage) error {
	typ, out, err := h.rewriteManagerMessage(from, message)
	if err == nil {
		h.deliverManagerBroadcast(context.Background(), from, managerBroadcast{typ: typ, data: out})
	}
	return err
}

// busEvent checks the connection at admission. A replacement cannot withdraw
// an event the old connection already handed to its worker.
func (h *Hub) deliverManagerBroadcast(parent context.Context, from string, event managerBroadcast) {
	typ, out := event.typ, event.data
	switch typ {
	case assistantwire.UIPlacementChangedType:
		h.toFullWanting(assistantwire.CapabilityUIPlacementsV1, out)
		return
	case extensionOperationEvent:
		h.toWanting(extensionOperationsFeature, out)
		return
	case proto.FileTransferEvent:
		h.toFullWanting(proto.FileTransferEvent, out)
		return
	case proto.HeldStartEventType:
		h.toFullWanting(proto.FeatureAgentStartHold, out)
		return
	case "inbox": // before the apps hear it: the list they ask for then is fetched afresh (inbox_answers.go)
		h.inboxAnswers.changed(from)
	case string(assistantwire.FeedItemChanged):
		var feed assistantwire.FeedEvent
		if json.Unmarshal(out, &feed) == nil && feed.Item.Kind == assistantwire.FeedNotice &&
			strings.HasPrefix(feed.Item.ID, "assistant-reply-") {
			// Recovery's notice does not change the node transcript. Republish the settled projection to an open chat.
			go h.refreshSettledReplyProjection(feed.Conversation)
		}
	}
	var intake uint64 // the widget revision this event carries to the open apps (widget_wake.go)
	if (typ == "health_intake" || typ == "health_items") && h.live != nil {
		if owner, ok := h.defaultOwnerForBroadcast(parent); ok && from == owner {
			intake = h.live.intakeChanged()
		}
	}
	h.broadcastRaw(typ, out)
	if intake != 0 {
		h.live.intakeSent(intake)
	}
}

// deliverBroadcastGap rotates the event log so reconnecting apps never resume across dropped
// frames, preserves inbox/health side effects, sends broadcast_resync, and silently closes
// real sockets with StatusGoingAway (1001) outside all locks so N/N-1 clients resync cleanly.
func (h *Hub) deliverBroadcastGap(parent context.Context, from string, dropped int64, inboxInv, healthInv bool) {
	if h.bus.broadcastGapLog.Allow(time.Now()) {
		h.logf("bus: [%s] ws.broadcast queue overflowed: dropped=%d; rotating event stream for resync", from, dropped)
	}
	if inboxInv {
		h.inboxAnswers.changed(from)
	}
	if healthInv && h.live != nil {
		if owner, ok := h.defaultOwnerForBroadcast(parent); ok && from == owner {
			h.live.intakeChanged()
		}
	}
	raw, err := json.Marshal(proto.NewBroadcastResyncEvent(from, dropped, "bus_broadcast_overflow"))
	if err != nil {
		return
	}
	var toClose []*client
	h.bus.audience.broadcast.Lock()
	h.mu.Lock()
	h.events = newEventLog()
	targets := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		targets = append(targets, c)
	}
	h.mu.Unlock()
	var legacy []byte
	for _, c := range targets {
		c.mu.Lock()
		if c.role != roleScoped {
			frame := raw
			if !c.canonical() {
				if legacy == nil {
					legacy = compat.ProjectJSON(raw, false)
				}
				frame = legacy
			}
			c.queueProjected(frame)
			if c.conn != nil {
				toClose = append(toClose, c)
			}
		}
		c.mu.Unlock()
	}
	h.bus.audience.broadcast.Unlock()
	for _, c := range toClose {
		if c.dropped.CompareAndSwap(false, true) {
			go c.conn.Close(websocket.StatusGoingAway, "broadcast resync")
		}
	}
}

// managerMaySend enforces declared extension events while accepting older reports without declarations.
func (h *Hub) managerMaySend(from, typ string) bool {
	if hubMessageTypes[typ] {
		return false
	}
	h.bus.mu.Lock()
	c := h.bus.current[from]
	h.bus.mu.Unlock()
	if c != nil && c.ident.Role == bus.RoleComponent {
		return h.componentMaySend(c, typ)
	}
	if managerMessageTypes[typ] {
		return true
	}
	if r := h.extReportOf(from); r != nil {
		if !r.EventsDeclared {
			return true
		}
		for _, a := range r.APIs {
			if slices.Contains(a.Events, typ) {
				return true
			}
		}
	}
	return false
}

func (h *Hub) componentMaySend(c *busConn, typ string) bool {
	if c == nil || hubMessageTypes[typ] || managerMessageTypes[typ] {
		return false
	}
	h.bus.mu.Lock()
	info := c.presence.component
	h.bus.mu.Unlock()
	return info != nil && slices.Contains(info.WSEvents, typ)
}

type managerMessageDecoder struct {
	refs      [][3]string
	refErr    error
	from, typ string
	in        *jsontext.Decoder
	out       *jsontext.Encoder
}

func (h *Hub) rewriteManagerMessage(from string, raw []byte) (string, []byte, error) {
	return h.rewriteMessageWith(from, raw, func(typ string) bool { return h.managerMaySend(from, typ) })
}

func (h *Hub) rewriteBusMessage(c *busConn, raw []byte) (string, []byte, error) {
	from := c.managerID()
	if c.ident.Role == bus.RoleComponent {
		return h.rewriteMessageWith(from, raw, func(typ string) bool { return h.componentMaySend(c, typ) })
	}
	return h.rewriteMessageWith(from, raw, func(typ string) bool { return h.managerMaySend(from, typ) })
}

func (h *Hub) rewriteMessageWith(from string, raw []byte, allow func(string) bool) (string, []byte, error) {
	var buf bytes.Buffer
	buf.Grow(len(raw))
	// Match the previous Go decoder's replacement of invalid Unicode.
	opt := jsontext.AllowInvalidUTF8(true)
	d := managerMessageDecoder{from: from, in: jsontext.NewDecoder(bytes.NewBuffer(raw), opt), out: jsontext.NewEncoder(&buf, opt)}
	invalidType := errors.New("a message is a JSON object with a type")
	if d.in.PeekKind() != '{' {
		return "", nil, invalidType
	}
	if err := d.value(true, true); err != nil {
		var syntax *jsontext.SyntacticError
		if errors.As(err, &syntax) && errors.Is(err, jsontext.ErrDuplicateName) {
			err = fmt.Errorf("key %q twice in an object", clip(syntax.JSONPointer.LastToken(), 64))
		}
		return "", nil, fmt.Errorf("dropped: %w", err)
	}
	if _, err := d.in.ReadToken(); err != io.EOF {
		return "", nil, errors.New("dropped: more than one JSON value")
	}
	if d.typ == "" {
		return "", nil, invalidType
	}
	if !allow(d.typ) {
		return "", nil, fmt.Errorf("%q is not a manager's message: dropped", clip(d.typ, 64))
	}
	if d.typ == assistantwire.UIPlacementChangedType {
		if err := h.checkUIPlacementInvalidation(from, buf.Bytes()); err != nil {
			return "", nil, err
		}
	}
	for _, ref := range d.refs {
		if !h.ownsRef(from, ref[0], ref[1]) || !h.ownsRef(from, "", ref[2]) {
			d.refErr = errors.New("about another manager's machine, session or conversation")
			break
		}
	}
	if d.refErr != nil {
		return "", nil, fmt.Errorf("%q: %w: dropped", clip(d.typ, 64), d.refErr)
	}
	return d.typ, bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func (d *managerMessageDecoder) value(emit, root bool) error {
	t, err := d.token(emit)
	if err != nil {
		return err
	}
	switch t.Kind() {
	case '[':
		for d.in.PeekKind() != ']' {
			if err := d.value(emit, false); err != nil {
				return err
			}
		}
	case '{':
		var mid, sid, conv string
		for d.in.PeekKind() != '}' {
			key, err := d.in.ReadToken()
			if err != nil {
				return err
			}
			name := key.String()
			for _, canonical := range [...]string{"type", "machine_id", "session_id", "conversation", ManagerQuery} {
				if (canonical != ManagerQuery || root) && name != canonical && strings.EqualFold(name, canonical) {
					return fmt.Errorf("key %q is %q in another case", clip(name, 64), canonical)
				}
			}
			keep := emit && !(root && (name == ManagerQuery || name == "event_seq"))
			if keep {
				if err := d.out.WriteToken(key); err != nil {
					return err
				}
			}
			var ref *string
			switch name {
			case "machine_id":
				ref = &mid
			case "session_id":
				ref = &sid
			case "conversation":
				ref = &conv
			case "type":
				if root {
					ref = &d.typ
				}
			}
			if ref != nil && d.in.PeekKind() != '"' && d.in.PeekKind() != 'n' {
				if name != "type" && d.refErr == nil {
					d.refErr = fmt.Errorf("%s is not a string", name)
				}
				ref = nil
			}
			if ref == nil {
				if err := d.value(keep, false); err != nil {
					return err
				}
				continue
			}
			v, err := d.token(keep)
			if err != nil {
				return err
			}
			if v.Kind() == '"' {
				*ref = v.String()
			}
		}
		if mid != "" || sid != "" || conv != "" {
			d.refs = append(d.refs, [3]string{mid, sid, conv})
		}
		if root && (d.from != assistantwire.AssistantID || d.typ == string(assistantwire.SettingsChangedEventType)) {
			if err := d.out.WriteToken(jsontext.String(ManagerQuery)); err != nil {
				return err
			}
			if err := d.out.WriteToken(jsontext.String(d.from)); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = d.token(emit)
	return err
}

func (d *managerMessageDecoder) token(emit bool) (jsontext.Token, error) {
	t, err := d.in.ReadToken()
	if err == nil && emit {
		err = d.out.WriteToken(t)
	}
	return t, err
}

// relayHTTP adapts manager-owned routes to http.request and replaces caller metadata with the hub's authenticated values.

func init() { handleBusEvent(assistantwire.EventBroadcast, (*Hub).busBroadcast) }

// busHTTPLimit bounds a forwarded request's body (a message on the bus is at most 64 MiB, base64 included).
const busHTTPLimit = 32 << 20

// hopHeaders are not passed on either way: they are about one connection, not the request.
var hopHeaders = map[string]bool{"Connection": true, "Keep-Alive": true, "Te": true, "Trailer": true, "Transfer-Encoding": true,
	"Upgrade": true, "Proxy-Authorization": true, "Proxy-Connection": true, "Content-Length": true}

// strippedRelayHeaders are never forwarded from callers: only the authenticated hub supplies caller metadata,
// and hub credentials (Authorization, Cookie, CSRF tokens) never leave the hub boundary.
var strippedRelayHeaders = append([]string{
	"Authorization", "Cookie", "X-Persona-Csrf", compat.HeaderName("X-Persona-CSRF"),
	assistantwire.RoleHeader, assistantwire.ExtensionHeader, assistantwire.AdminHeader,
	assistantwire.DeviceNameHeader, assistantwire.DeviceIDHeader, assistantwire.ClientHeader, assistantwire.PersonHeader,
	assistantwire.UIPlacementHubHeader, assistantwire.HealthCatalogHeader, assistantwire.ConversationPinsHeader,
	extwire.HeaderVoiceOriginDevice, extwire.HeaderUIPlatform,
	"Traceparent", "Tracestate", causaltrace.HeaderLineageID,
}, assistantwire.ProjectTodoHeaders...)

// forwardHTTP passes r on to manager id as http.request and writes its answer.
func (h *Hub) forwardHTTP(w http.ResponseWriter, r *http.Request, id string) {
	h.relayHTTP(w, r, id, false, false)
}

func (h *Hub) forwardAdminHTTP(w http.ResponseWriter, r *http.Request, id string) {
	h.relayHTTP(w, r, id, false, true)
}

// forwardSend preserves an uncertain delivery outcome after dispatch.
func (h *Hub) forwardSend(w http.ResponseWriter, r *http.Request, id string) {
	h.relayHTTP(w, r, id, true, false)
}

// errSendInDoubt is what forwardSend answers when it can't tell whether the request was done.
var errSendInDoubt = i18n.Err("hub-bus_forward.send_in_doubt")

// readRelayed enforces the route limit on actual bytes and treats Content-Length as a hint.
func readRelayed(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	limit, size := relayLimit(r), r.ContentLength
	if size > limit {
		size = -1
	}
	return readRelayBytes(http.MaxBytesReader(w, r.Body, limit), size)
}

func relayLimit(r *http.Request) int64 {
	if isUIPlacementsRoute(r.Pattern) {
		return assistantwire.UIPlacementBodyMax
	}
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case assistantwire.StarredImportPath, assistantwire.StarredImportPreviewPath:
			return assistantwire.StarredImportBodyMax
		case assistantwire.AiSearchPath:
			return assistantwire.AiSearchBodyMax
		case assistantwire.ModelOverrideResetPath:
			return assistantwire.ModelOverrideResetBodyMax
		case assistantwire.ModelOverrideRestorePath:
			return assistantwire.ModelOverrideRestoreBodyMax
		case assistantwire.ModelSwitchAllPath:
			return assistantwire.ModelSwitchAllBodyMax
		}
	}
	return busHTTPLimit
}

var relayReservations = make(chan struct{}, 2)

func readRelayBytes(r io.Reader, size int64) ([]byte, error) {
	return bus.ReadRelayBytes(r, size, busHTTPLimit, &relayChunks, relayReservations)
}

func fillRelayBytes(src io.Reader, b []byte, offset int) ([]byte, error) {
	return bus.FillRelayBytes(src, b, offset, busHTTPLimit, &relayChunks, relayReservations)
}

func readRelayBlock(r io.Reader, b []byte) (int, error) { return bus.ReadRelayBlock(r, b) }

func encodedHTTPBody(req assistantwire.HTTPRequest, blocks *inlineRelayBody) any {
	if blocks != nil {
		return bus.EncodedHTTPBody(req, blocks.size, blocks.chunks)
	}
	return bus.EncodedHTTPBody(req, len(req.Body), nil)
}

// inlineRelayBody keeps legacy uploads in pooled, base64-triplet-aligned blocks.
type inlineRelayBody struct {
	blocks []*[bus.BodyChunk]byte
	size   int
}

const inlineBlock = bus.BodyChunk - bus.BodyChunk%3

func (b *inlineRelayBody) read(src io.Reader) error {
	for {
		block := relayChunks.Get().(*[bus.BodyChunk]byte)
		b.blocks = append(b.blocks, block)
		n, err := readRelayBlock(src, block[:inlineBlock])
		b.size += n
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (b *inlineRelayBody) chunks(yield func([]byte) bool) {
	left := b.size
	for _, block := range b.blocks {
		n := min(left, inlineBlock)
		if n == 0 || !yield(block[:n]) {
			return
		}
		left -= n
	}
}

func (b *inlineRelayBody) release() {
	for _, block := range b.blocks {
		relayChunks.Put(block)
	}
}

var smallRelayBodies = sync.Pool{New: func() any { return new([4096]byte) }}

func relayHTTPTimeout(pattern string) time.Duration {
	switch pattern {
	case assistantwire.RouteBackendWorkspacePrepare, assistantwire.RouteTaskBackendWorkspacePrepare:
		return assistantwire.BackendWorkspacePrepareTimeout(nodeproto.TaskWorkspaceMaxRepositories)
	case assistantwire.RouteRepoMirrorSync:
		return nodeproto.RepoMirrorEnsureSeconds*time.Second + time.Minute
	default:
		return 5 * time.Minute
	}
}

// readsBusReply covers in-place body handling and the writers that capture replies for a merge or a receipt.
func readsBusReply(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api/v1/assistant/search",
		r.Method == http.MethodPost && path == "/api/v1/assistant/conversations",
		r.Method == http.MethodPost && path == assistantwire.AiSearchPath,
		strings.HasPrefix(path, "/api/v1/inbox"), strings.HasPrefix(path, "/api/v1/translate"),
		strings.HasPrefix(path, "/api/v1/machines/") && strings.HasSuffix(path, "/deploy"):
		return true
	case r.Method == http.MethodDelete:
		if id, ok := strings.CutPrefix(path, "/api/v1/assistant/conversations/"); ok && id != "" && !strings.Contains(id, "/") {
			return true
		}
	}
	for {
		switch x := w.(type) {
		case *bufferedWriter, *clientOpWriter, *keptRecorder, *bufferedResponse:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = x.Unwrap()
		default:
			return false
		}
	}
}

func decodeBusReplyGzip(res *assistantwire.HTTPResponse, h http.Header) error {
	n, err := bus.DecodeBusReplyGzip(res, h)
	memtrim.AfterLarge(n)
	return err
}

func relayQuery(raw string) string { return bus.RelayQuery(raw, urlSignParam) }

func (h *Hub) relayHTTP(w http.ResponseWriter, r *http.Request, id string, send, admin bool) {
	if _, pinned := r.Context().Value(managerHTTPConnectionKey{}).(managerHTTPConnection); !pinned {
		turnDone, ok := h.waitHandoverHoldTurnHTTP(w, r, id, send)
		if !ok {
			return
		}
		defer turnDone()
		r = r.WithContext(rpc.WithAfterDispatched(r.Context(), turnDone))
	}
	large := r.Body != nil && r.Body != http.NoBody && r.ContentLength >= bodyStreamMin && r.ContentLength <= relayLimit(r) && r.Method != http.MethodDelete
	caller, direct := h.httpCaller(r.Context(), id, large)
	var body []byte
	var err error
	var legacy *inlineRelayBody
	switch {
	case direct:
	case large:
		legacy = new(inlineRelayBody)
		defer legacy.release()
		err = legacy.read(http.MaxBytesReader(w, r.Body, relayLimit(r)))
		defer memtrim.AfterLarge(legacy.size)
	case r.Body != nil && r.ContentLength > 0 && r.ContentLength < 4096:
		block := smallRelayBodies.Get().(*[4096]byte)
		defer smallRelayBodies.Put(block)
		src := http.MaxBytesReader(w, r.Body, relayLimit(r))
		body, err = fillRelayBytes(src, block[:r.ContentLength+1], 0)
		defer memtrim.AfterLarge(len(body))
	default:
		body, err = readRelayed(w, r)
		defer memtrim.AfterLarge(len(body))
	}
	if err != nil {
		writeBodyErr(w, err, err)
		return
	}
	hdr := assistantwire.CanonicalizeHeader(r.Header)
	acceptsClientGzip := acceptsGzip(hdr.Values("Accept-Encoding"))
	for name := range hopHeaders {
		hdr.Del(name)
	}
	for _, name := range strippedRelayHeaders {
		hdr.Del(name)
	}
	if isUIPlacementsRoute(r.Pattern) {
		hdr.Set(assistantwire.UIPlacementHubHeader, h.hubID())
	}
	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations" {
		r = h.withVerifiedVoiceOrigin(r)
	}
	ctx := r.Context()
	p := principalOf(ctx)
	set := func(key, value string) {
		if value != "" {
			hdr.Set(key, value)
		}
	}
	hdr.Set(assistantwire.RoleHeader, p.Role)
	if r.URL.Path == "/api/v1/assistant" && p.Role == roleFull && p.Extension == "" {
		hdr.Set(assistantwire.ConversationPinsHeader, "1") // The manager derives both pin capabilities from these routes.
	}
	if (r.Pattern == assistantwire.RouteHealthIntakeUI || r.Pattern == assistantwire.RouteHealthCatalogMedia) && p.Role == roleFull && p.Extension == "" {
		if owner, err := h.defaultOwnerOrErr(ctx); err == nil && owner == id {
			hdr.Set(assistantwire.HealthCatalogHeader, "1")
		}
	}
	set(assistantwire.DeviceNameHeader, p.Name)
	set(assistantwire.DeviceIDHeader, originDeviceID(ctx))
	if rc := requestClientOf(ctx); rc.Platform != "" {
		v := rc.Platform
		if rc.Version != "" {
			v += "/" + rc.Version
		}
		hdr.Set(assistantwire.ClientHeader, v)
	}
	if personSent(ctx) { // and whether a person's own app asks: what may change a held message (#10661)
		hdr.Set(assistantwire.PersonHeader, "1")
	}
	if admin {
		hdr.Set(assistantwire.AdminHeader, "1")
	}
	if p.Role == roleExtension {
		set(assistantwire.ExtensionHeader, p.Extension)
	}
	p.ptc.RelayHeaders(p.Manager, set)
	req := assistantwire.HTTPRequest{Method: r.Method, Path: r.URL.EscapedPath(), Query: relayQuery(r.URL.RawQuery), Header: hdr, Body: body, RouteScopes: p.Scopes, RouteScopesKnown: p.Role == roleScoped || p.Role == roleExtension}
	readReply := readsBusReply(w, r)
	// Check actual size too: an upload without a declared length may still go through http.request_streamed.
	// Body readers always get identity bytes, independently of the app's encoding negotiation.
	req.AcceptBodyGzip = !admin && !large && len(body) < bodyStreamMin && encodable(r) &&
		(readReply || acceptsClientGzip)
	req.ModeActor = modesActor(ctx)
	req.OwnerAnswer = devicewire.IsOwnerAnswer(ctx)
	req.ClarificationProof = clarificationRequestProof(ctx)
	req.HandoffApprover = handoffApproverOf(ctx) // only the resolve route's gate sets it (secret_handoff.go)
	req.SessionHandoff = assistantwire.SessionHandoffOf(ctx)
	if req.SessionHandoff == nil {
		req.Human = humanStartOf(ctx)
		req.ReplyInput = assistantwire.ReplyInputOf(ctx)
	}
	req.ShareTurnStartProof = shareTurnStartProofOf(ctx)
	req.SharePlanStartProof = sharePlanStartProofOf(ctx)
	if _, ok := ctx.Deadline(); !ok && !direct {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, relayHTTPTimeout(r.Pattern))
		defer cancel()
	}
	// Invalidate both sides of a write so readers cannot retain an in-flight result.
	changes := r.Method != http.MethodGet && r.Method != http.MethodHead
	if changes {
		h.inboxAnswers.changed(id)
	}
	var res assistantwire.HTTPResponse
	var bodyErr error
	if direct {
		err, bodyErr = h.relayUpload(ctx, caller, id, req, &res, w, r)
	} else {
		err = h.callBufferedHTTP(ctx, id, r.Pattern, req, legacy, &res)
	}
	if changes {
		h.inboxAnswers.changed(id)
	}
	if bodyErr != nil {
		writeBodyErr(w, bodyErr, bodyErr)
		return
	}
	if err != nil {
		writeOffline := func() {
			// Only delivery-aware forwarding distinguishes a dropped reply from non-dispatch.
			if op, ok := w.(*clientOpWriter); send && ok {
				op.managerNotDispatched = true
			}
			writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		}
		var coded *rpc.Error
		switch {
		case !send && errors.Is(r.Context().Err(), context.Canceled):
			// Only a caller cancel can mean 499. Sends retain their separate delivery states.
			w.WriteHeader(statusClientClosedRequest)
		case send && (errors.Is(err, rpc.ErrNotWritten) || errors.Is(err, rpc.ErrNotSent)):
			writeOffline()
		case send && (errors.Is(err, errBusDropped) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)):
			body := errorBody(http.StatusBadGateway, assistantwire.CodeAssistantInDoubt, errSendInDoubt)
			body["error"] = i18n.Localize(errSendInDoubt, h.requestLang(r))
			body["delivered"], body["retryable"] = "unknown", false
			writeErrorBody(w, http.StatusBadGateway, body)
		case errors.Is(err, bus.ErrHandoverHoldOverflow):
			w.Header().Set("Retry-After", bus.RetryAfterHandoverOverflow)
			writeOffline()
		case errors.Is(err, errBusOffline), errors.Is(err, bus.ErrHandoverHoldTimeout), errors.Is(err, bus.ErrHandoverAborted):
			writeOffline()
		case errors.As(err, &coded):
			writeErrCode(w, http.StatusBadGateway, coded.Code, err)
		default:
			writeErr(w, http.StatusBadGateway, err)
		}
		return
	}
	defer memtrim.AfterLarge(len(res.Body))
	res.Status = cmp.Or(res.Status, http.StatusOK)
	// Reject invalid manager statuses before any of its headers or body reach the client.
	if res.Status < http.StatusOK || res.Status > 599 {
		h.busSlog().Error(fmt.Sprintf("bus: [%s] http.request %s %s: answered HTTP status %d, the app gets 502", id, r.Method, loggedPath(r.URL.Path), res.Status),
			slog.String("event", "invalid_http_status"), slog.String("manager", id), slog.Int("status", res.Status))
		writeErr(w, http.StatusBadGateway, fmt.Errorf("the manager answered HTTP status %d", res.Status))
		return
	}
	replyHeader := res.CanonicalHeader()
	res.Header = replyHeader
	if readReply || !acceptsClientGzip {
		if err := decodeBusReplyGzip(&res, replyHeader); err != nil {
			if capture, ok := w.(*bufferedWriter); ok {
				capture.busDecodeFailed = true
			}
			writeErr(w, http.StatusBadGateway, fmt.Errorf("decode manager gzip response: %w", err))
			return
		}
	}
	if err := h.acceptConversationDeletionReply(id, r, body, res); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	h.observeConversationStartReply(id, r, res)
	if h.writeAssistantSearchReply(w, r, id, res) {
		return
	}
	w = h.relayConversationWriter(w, r, id)
	for name, v := range replyHeader {
		if !hopHeaders[name] {
			w.Header()[name] = v
		}
	}
	if signedURLOf(r.Context()) {
		w.Header().Set("Cache-Control", signedNoStoreHeader)
	}
	if res.Status >= http.StatusBadRequest && strings.HasPrefix(r.URL.Path, "/api/v1/machines/") && strings.HasSuffix(r.URL.Path, "/deploy") {
		res.Body = localizedDeploymentError(h.requestLang(r), res.Body)
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/inbox") || strings.HasPrefix(r.URL.Path, "/api/v1/translate") {
		if raw := inboxListRawOf(r); raw != nil && res.Status < http.StatusMultipleChoices {
			raw.kept = true // an inbox list: localized item by item as it is merged (inbox_forms.go)
		} else if localized := i18n.InboxJSON(h.requestLang(r), res.Body); !bytes.Equal(localized, res.Body) {
			res.Body = localized
			w.Header().Del("Content-Length")
		}
	}
	w.WriteHeader(res.Status)
	_, _ = w.Write(res.Body)
}

// relayConversationWriter applies deletion state only to the machine and session that answered.
func (h *Hub) relayConversationWriter(w http.ResponseWriter, r *http.Request, owner string) http.ResponseWriter {
	path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/assistant/conversations/")
	if !ok {
		return w
	}
	mid, sid := r.PathValue("mid"), r.PathValue("sid")
	var machines []*Machine
	if mid != "" && sid != "" {
		machines = []*Machine{h.localMachine(mid)}
	} else {
		var child string
		sid, child, _ = strings.Cut(path, "/")
		if sid == "" || r.Method == http.MethodDelete && child == "" {
			return w
		}
		if r.Method == http.MethodGet && child == "delete-preview" {
			machines = []*Machine{h.localMachine(r.URL.Query().Get("machine_id"))}
		} else {
			machines = h.machinesNow()
		}
	}
	for _, m := range machines {
		if m != nil && h.machineOwner(m.cfg.ID) == owner {
			if _, known := m.session(sid); known {
				return conversationWriter(w, m, sid)
			}
		}
	}
	return w
}

// busBroadcast is ws.broadcast from a manager. Runs on the connection's read loop, so it must not block.
func (h *Hub) busBroadcast(c *busConn, params json.RawMessage) {
	h.busBroadcastContext(context.Background(), c, params)
}

func (h *Hub) busBroadcastContext(ctx context.Context, c *busConn, params json.RawMessage) {
	var p struct {
		Message json.RawMessage `json:"message"`
	}
	err := json.Unmarshal(params, &p)
	if err == nil {
		var typ string
		var data []byte
		typ, data, err = h.rewriteBusMessage(c, p.Message)
		if err == nil {
			c.broadcasts.EnqueueTraced(typ, bus.BroadcastCoalesceKey(typ, data), data, int64(len(data)), rpc.CallerTrace(ctx), string(rpc.CallerLineage(ctx)))
			return
		}
	}
	h.busSlog().Error("bus: ws.broadcast decode failed", slog.String("event", "broadcast_error"), slog.String("manager", c.ident.ID), slog.Any("reason", err))
}

func (h *Hub) drainBroadcasts(c *busConn) {
	ctx := context.WithoutCancel(c.ctx)
	from := c.managerID()
	for {
		item, ok := c.broadcasts.Next()
		if !ok {
			return
		}
		if h.bus.onBroadcastDeliver != nil {
			h.bus.onBroadcastDeliver()
		}
		if item.IsGap() {
			h.deliverBroadcastGap(ctx, from, item.Dropped(), item.InboxInvalidated(), item.HealthInvalidated())
			continue
		}
		done := hubhealth.StartBroadcastSpan(h.hubID(), from, item.Type(), item.Trace(), item.Lineage())
		h.deliverManagerBroadcast(ctx, from, managerBroadcast{typ: item.Type(), data: item.Data()})
		done()
	}
}

// Install progress is feature-gated and transient.
const (
	extensionOperationEvent    = "extension_operation"
	extensionOperationsFeature = "extension_operations"
)

func (h *Hub) toWanting(feature string, b []byte) {
	h.sendToFeature(feature, false, b)
}

func (h *Hub) sendToFeature(feature string, full bool, b []byte) {
	h.bus.audience.broadcast.Lock()
	defer h.bus.audience.broadcast.Unlock()
	h.mu.Lock()
	var targets []*client
	for c := range h.clients {
		if (!full || c.role == roleFull) && c.wants(feature) {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	forms := map[i18n.Lang][]byte{}
	legacy := map[i18n.Lang][]byte{}
	for _, c := range targets {
		c.queueFeature(feature, b, forms, legacy)
	}
}

func (c *client) queueFeature(feature string, b []byte, forms, legacy map[i18n.Lang][]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.urlFeatures[feature] && !c.meta.features[feature] {
		return // a hello withdrew the feature after recipient selection
	}
	var lang i18n.Lang
	if feature == extensionOperationsFeature {
		lang = c.frameLangLocked()
		b = localizedOnce(forms, lang, b, i18n.ExtensionEvent)
	}
	if !c.canonical() {
		if legacy[lang] == nil {
			legacy[lang] = compat.ProjectJSON(b, false)
		}
		b = legacy[lang]
	}
	c.queueProjected(b)
}

// localizedOnce shares immutable frames across recipients of the same language.
func localizedOnce(forms map[i18n.Lang][]byte, l i18n.Lang, b []byte, localize func(i18n.Lang, []byte) []byte) []byte {
	if form, ok := forms[l]; ok {
		return form
	}
	form := localize(l, b)
	forms[l] = form
	return form
}

func (h *Hub) toFullWanting(feature string, b []byte) {
	h.sendToFeature(feature, true, b)
}

const envBusStats = "PERSONA_BUS_STATS"

type busStats struct {
	logf       func(string, ...any)
	generation atomic.Uint64
	mu         sync.Mutex
	rows       map[busStatsKey]trafficCount
	timer      *time.Timer
	stopped    bool
}

type busStatsKey struct {
	minute                time.Time
	manager, name, detail string
	kind                  rpc.FrameKind
	generation            uint64
	inbound               bool
}

func newBusStats(logf func(string, ...any)) *busStats {
	if os.Getenv(envBusStats) != "1" {
		return nil
	}
	return &busStats{logf: logf}
}

func (h *Hub) observeBus(c *busConn) {
	stats, manager := h.bus.stats, c.ident.ID
	var generation uint64
	if stats != nil {
		generation = stats.generation.Add(1)
	}
	c.peer.ObserveFrame = func(frame rpc.FrameObservation) {
		kindName, safeName := busStatsKindName(frame.Kind), busStatsName(frame)
		h.bus.counters.Record(frame.Inbound, kindName, safeName, frame.Bytes)
		telemetry.BusFrame(frame.Inbound, kindName, safeName, frame.Bytes)
		if stats != nil {
			stats.record(manager, generation, safeName, frame)
		}
	}
}

func (h *Hub) callHTTPEnvelope(ctx context.Context, caller buswire.Caller, route string, params, out any, defaultTimeout bool) error {
	const method = assistantwire.MethodHTTP
	if route != "" && h.bus.stats != nil {
		switch c := caller.(type) {
		case *busConn:
			return c.callWithFrameDetail(ctx, method, params, out, route)
		case managerBusCaller:
			if defaultTimeout {
				return h.callBusDetail(ctx, c.id, method, params, out, route)
			}
			return h.callBusAsIsDetail(ctx, c.id, method, params, out, route)
		}
	}
	return caller.Call(ctx, method, params, out)
}

func busStatsDeviceOp(ctx context.Context, method string) string {
	// Manager-originated device calls can carry arbitrary method names. Keep only known labels there.
	if _, fromManager := callerOf(ctx); !fromManager || devicewire.IsReadCallMethod(method) {
		return method
	}
	return ""
}

func busStatsKindName(k rpc.FrameKind) string {
	switch k {
	case rpc.FrameEvent:
		return "event"
	case rpc.FrameReply:
		return "reply"
	default:
		return "method"
	}
}

func busStatsName(f rpc.FrameObservation) string {
	name := cmp.Or(f.Name, "unknown")
	// A remote name is safe to log only when it is part of the hub's protocol.
	switch {
	case f.Kind == rpc.FrameEvent && f.Inbound:
		if busEvents[name] == nil && name != "rpc.cancel" && name != "rpc.lanes" {
			return "unknown"
		}
	case f.Kind == rpc.FrameRequest && f.Inbound, f.Kind == rpc.FrameReply && !f.Inbound:
		if busMethods[name] == nil && name != busHello && name != "rpc.lanes" {
			return "unknown"
		}
	}
	return name
}

func (s *busStats) record(manager string, generation uint64, name string, frame rpc.FrameObservation) {
	key := busStatsKey{manager: manager, generation: generation, inbound: frame.Inbound, kind: frame.Kind, name: name, detail: frame.Detail}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	now := time.Now().UTC()
	key.minute = now.Truncate(time.Minute)
	row := s.rows[key]
	row.count++
	row.bytes += int64(frame.Bytes)
	row.maxBytes = max(row.maxBytes, int64(frame.Bytes))
	putEntry(&s.rows, key, row)
	if s.timer == nil {
		s.schedule(now)
	}
}

// schedule arms a single timer for the next UTC minute. The caller holds mu.
func (s *busStats) schedule(now time.Time) {
	s.timer = time.AfterFunc(now.Truncate(time.Minute).Add(time.Minute).Sub(now), func() { s.flush(false) })
}

func (s *busStats) flush(stop bool) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.stopped = stop
	now := time.Now().UTC()
	minute := now.Truncate(time.Minute)
	var rows map[busStatsKey]trafficCount
	for key, row := range s.rows {
		if stop || key.minute.Before(minute) {
			putEntry(&rows, key, row)
			delete(s.rows, key)
		}
	}
	if len(s.rows) == 0 {
		s.rows = nil
	} else if !stop {
		s.schedule(now)
	}
	s.mu.Unlock()
	for key, row := range rows {
		s.logf("%s", hubhealth.FormatBusStatsRow(key.minute, key.manager, key.generation, key.inbound, busStatsKindName(key.kind), key.name, key.detail, row.count, row.bytes, row.maxBytes))
	}
}
